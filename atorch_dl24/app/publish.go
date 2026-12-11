package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

type sensorDef struct {
	Key, Name, Unit, DeviceClass, StateClass, Icon, Category string
	Precision                                                int
}

// sensors: Schlüssel bleiben fest (Entitäts-IDs), nur die Anzeigenamen dürfen sich ändern.
var sensors = []sensorDef{
	{"voltage", "Spannung", "V", "voltage", "measurement", "", "", 1},
	{"current", "Strom", "A", "current", "measurement", "", "", 3},
	{"power", "Leistung", "W", "power", "measurement", "", "", 1},
	{"capacity", "Kapazität", "Ah", "", "total_increasing", "mdi:battery-arrow-down-outline", "", 2},
	{"energy", "Energie", "Wh", "energy", "total_increasing", "", "", 0},
	{"temperature", "Temperatur", "°C", "temperature", "measurement", "", "", 0},
	{"runtime", "Laufzeit", "h", "duration", "measurement", "mdi:timer-outline", "", 2},
	{"load", "Last aktiv", "", "", "", "mdi:power", "", 0},
	// vom Add-on berechnet
	{"energy_total", "Energie gesamt", "kWh", "energy", "total_increasing", "mdi:counter", "", 3},
	{"backlight", "Displaybeleuchtung", "s", "", "", "mdi:brightness-6", "diagnostic", 0},
}

func onOff(b bool) string {
	if b {
		return "an"
	}
	return "aus"
}

// minLoadCurrent: Ab diesem Strom (A) gilt die Last als aktiv. Im Leerlauf rauscht die
// Strommessung der DL24 (gemessen bis 32 mA), „größer als 0“ würde ständig umschalten.
const minLoadCurrent = 0.05

func loadActive(v Values) bool { return v.Current >= minLoadCurrent }

// flatState liefert alle Werte als flaches JSON-Objekt (ein Schlüssel pro Sensor).
func flatState(v Values) map[string]any {
	return map[string]any{
		"voltage": v.Voltage, "current": v.Current, "power": v.Power,
		"capacity": v.Capacity, "energy": v.Energy, "temperature": v.Temperature,
		"runtime": round(float64(v.Runtime)/3600, 2), "load": onOff(loadActive(v)), "energy_total": v.EnergyTotal,
		"backlight": v.Backlight,
	}
}

const (
	baseTopic     = "atorch_dl24"
	statusTopic   = baseTopic + "/status" // Add-on online/offline (Last Will)
	commandTopics = baseTopic + "/+/command"
	haStatusTopic = "homeassistant/status"
)

func entityID(d Device, key string) string { return "sensor.atorch_" + d.Slug + "_" + key }
func buttonID(d Device, key string) string { return "button.atorch_" + d.Slug + "_" + key }
func stateTopic(d Device) string           { return baseTopic + "/" + d.ID + "/state" }
func availTopic(d Device) string           { return baseTopic + "/" + d.ID + "/availability" }
func commandTopic(d Device) string         { return baseTopic + "/" + d.ID + "/command" }

// deviceIDFromTopic: atorch_dl24/<id>/command → <id>
func deviceIDFromTopic(topic string) string {
	parts := strings.Split(topic, "/")
	if len(parts) != 3 || parts[0] != baseTopic || parts[2] != "command" {
		return ""
	}
	return parts[1]
}

// commandHandler wird aufgerufen, wenn in Home Assistant eine Taste gedrückt wurde.
type commandHandler func(deviceID, key string)

var httpClient = &http.Client{Timeout: 10 * time.Second}

// supervisorURL lässt sich für Tests überschreiben (DL24_SUPERVISOR_URL)
var supervisorURL = func() string {
	if u := os.Getenv("DL24_SUPERVISOR_URL"); u != "" {
		return u
	}
	return "http://supervisor"
}()

func supervisorGet(path string, out any) error {
	token := os.Getenv("SUPERVISOR_TOKEN")
	if token == "" {
		return errors.New("SUPERVISOR_TOKEN nicht gesetzt")
	}
	req, _ := http.NewRequest("GET", supervisorURL+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("supervisor %s: HTTP %d %s", path, resp.StatusCode, bytes.TrimSpace(body))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// ---------------------------------------------------------------- MQTT

type mqttCfg struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	SSL      bool   `json:"ssl"`
}

func mqttConfig(o Options) (mqttCfg, error) {
	if o.MQTTHost != "" {
		return mqttCfg{Host: o.MQTTHost, Port: o.MQTTPort, Username: o.MQTTUser, Password: o.MQTTPassword}, nil
	}
	var resp struct {
		Data mqttCfg `json:"data"`
	}
	if err := supervisorGet("/services/mqtt", &resp); err != nil {
		return mqttCfg{}, err
	}
	if resp.Data.Host == "" {
		return mqttCfg{}, errors.New("MQTT-Dienst liefert keinen Host")
	}
	return resp.Data, nil
}

type devState struct {
	dev       Device
	announced bool
	available bool
}

type mqttPublisher struct {
	client mqtt.Client
	broker string

	mu      sync.Mutex
	devices map[string]*devState
}

func newMQTTPublisher(cfg mqttCfg, onCommand commandHandler) (*mqttPublisher, error) {
	scheme := "tcp"
	if cfg.SSL {
		scheme = "ssl"
	}
	broker := fmt.Sprintf("%s://%s:%d", scheme, cfg.Host, cfg.Port)
	p := &mqttPublisher{broker: broker, devices: map[string]*devState{}}

	opts := mqtt.NewClientOptions().
		AddBroker(broker).
		SetClientID("atorch-dl24-addon").
		SetUsername(cfg.Username).
		SetPassword(cfg.Password).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(10*time.Second).
		SetWill(statusTopic, "offline", 1, true)
	opts.OnConnect = func(c mqtt.Client) {
		log.Printf("MQTT verbunden (%s)", broker)
		c.Publish(statusTopic, 1, true, "online")
		p.announceAll()
		// Discovery erneut senden, wenn Home Assistant neu startet
		c.Subscribe(haStatusTopic, 1, func(_ mqtt.Client, m mqtt.Message) {
			if string(m.Payload()) == "online" {
				p.announceAll()
			}
		})
		// Tasten aus Home Assistant (nicht „retained“, sonst würden alte Befehle wiederholt)
		c.Subscribe(commandTopics, 1, func(_ mqtt.Client, m mqtt.Message) {
			if m.Retained() {
				return
			}
			if id := deviceIDFromTopic(m.Topic()); id != "" && onCommand != nil {
				onCommand(id, strings.TrimSpace(string(m.Payload())))
			}
		})
	}
	opts.OnConnectionLost = func(_ mqtt.Client, err error) {
		log.Printf("MQTT Verbindung verloren: %v", err)
	}

	p.client = mqtt.NewClient(opts)
	t := p.client.Connect()
	if !t.WaitTimeout(15 * time.Second) {
		log.Printf("MQTT noch nicht verbunden, versuche es im Hintergrund weiter")
	} else if t.Error() != nil {
		return nil, t.Error()
	}
	return p, nil
}

func (p *mqttPublisher) Name() string { return "MQTT " + p.broker }

func availPayload(ok bool) string {
	if ok {
		return "online"
	}
	return "offline"
}

func (p *mqttPublisher) announceAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ds := range p.devices {
		p.announce(ds)
	}
}

// discoveryConfigs liefert Topic → Discovery-Konfiguration für alle Entitäten eines Geräts.
func discoveryConfigs(d Device) map[string]map[string]any {
	device := map[string]any{
		"identifiers":  []string{"atorch_" + d.ID},
		"name":         d.Name,
		"manufacturer": "Atorch",
		"model":        d.Model,
	}
	if d.MAC != "" {
		device["connections"] = [][]string{{"bluetooth", strings.ToLower(d.MAC)}}
	}
	availability := []map[string]string{{"topic": statusTopic}, {"topic": availTopic(d)}}
	base := func(key, name, entity string) map[string]any {
		return map[string]any{
			"name":              name,
			"unique_id":         "atorch_" + d.ID + "_" + key,
			"default_entity_id": entity,
			"availability":      availability,
			"availability_mode": "all",
			"device":            device,
		}
	}
	out := map[string]map[string]any{}
	for _, s := range sensors {
		cfg := base(s.Key, s.Name, entityID(d, s.Key))
		cfg["state_topic"] = stateTopic(d)
		cfg["value_template"] = "{{ value_json." + s.Key + " }}"
		if s.Unit != "" {
			cfg["unit_of_measurement"] = s.Unit
			cfg["suggested_display_precision"] = s.Precision
		}
		for k, val := range map[string]string{
			"device_class": s.DeviceClass, "state_class": s.StateClass,
			"icon": s.Icon, "entity_category": s.Category,
		} {
			if val != "" {
				cfg[k] = val
			}
		}
		out[fmt.Sprintf("homeassistant/sensor/atorch_%s/%s/config", d.ID, s.Key)] = cfg
	}
	for _, b := range buttons {
		cfg := base(b.Key, b.Name, buttonID(d, b.Key))
		cfg["command_topic"] = commandTopic(d)
		cfg["payload_press"] = b.Key
		cfg["icon"] = b.Icon
		cfg["entity_category"] = "config"
		if !b.Enabled {
			cfg["enabled_by_default"] = false
		}
		out[fmt.Sprintf("homeassistant/button/atorch_%s/%s/config", d.ID, b.Key)] = cfg
	}
	return out
}

// announce sendet die Discovery-Konfiguration eines Geräts. Aufruf nur mit p.mu gesperrt.
func (p *mqttPublisher) announce(ds *devState) {
	for topic, cfg := range discoveryConfigs(ds.dev) {
		b, _ := json.Marshal(cfg)
		p.client.Publish(topic, 1, true, b)
	}
	p.client.Publish(availTopic(ds.dev), 1, true, availPayload(ds.available))
	ds.announced = true
}

func (p *mqttPublisher) devState(d Device) *devState {
	ds, ok := p.devices[d.ID]
	if !ok {
		ds = &devState{dev: d, available: true}
		p.devices[d.ID] = ds
	}
	return ds
}

func (p *mqttPublisher) SetAvailable(d Device, ok bool) {
	p.mu.Lock()
	p.devState(d).available = ok
	p.mu.Unlock()
	p.client.Publish(availTopic(d), 1, true, availPayload(ok))
	log.Printf("%s: Sensoren %s", d.Name, map[bool]string{true: "wieder verfügbar", false: "als nicht verfügbar markiert"}[ok])
}

func (p *mqttPublisher) Publish(d Device, v Values) error {
	p.mu.Lock()
	ds := p.devState(d)
	if !ds.announced {
		p.announce(ds)
	}
	p.mu.Unlock()

	b, _ := json.Marshal(flatState(v))
	t := p.client.Publish(stateTopic(d), 1, true, b)
	if !t.WaitTimeout(10 * time.Second) {
		return errors.New("MQTT Publish Timeout")
	}
	return t.Error()
}

// ---------------------------------------------------------------- REST

// restPublisher legt nur Sensoren an; Tasten gibt es ohne MQTT nicht.
type restPublisher struct {
	token   string
	created map[string]bool // per REST angelegte Entitäts-IDs
}

func newRESTPublisher() (*restPublisher, error) {
	token := os.Getenv("SUPERVISOR_TOKEN")
	if token == "" {
		return nil, errors.New("SUPERVISOR_TOKEN nicht gesetzt")
	}
	return &restPublisher{token: token, created: map[string]bool{}}, nil
}

func (p *restPublisher) Name() string              { return "Home Assistant REST-API (ohne Tasten)" }
func (p *restPublisher) SetAvailable(Device, bool) {}

func (p *restPublisher) post(entity string, body any) error {
	p.created[entity] = true
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", supervisorURL+"/core/api/states/"+entity, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		return fmt.Errorf("%s: HTTP %d", entity, resp.StatusCode)
	}
	return nil
}

func (p *restPublisher) Publish(d Device, v Values) error {
	vals := flatState(v)
	for _, s := range sensors {
		attrs := map[string]any{"friendly_name": d.Name + " " + s.Name}
		for k, val := range map[string]string{
			"unit_of_measurement": s.Unit, "device_class": s.DeviceClass,
			"state_class": s.StateClass, "icon": s.Icon,
		} {
			if val != "" {
				attrs[k] = val
			}
		}
		if err := p.post(entityID(d, s.Key), map[string]any{"state": vals[s.Key], "attributes": attrs}); err != nil {
			return err
		}
	}
	return nil
}

// removeStates löscht alle per REST angelegten Zustände wieder (beim Wechsel zu MQTT),
// sonst bekämen die MQTT-Entitäten ein „_2“ an die Entitäts-ID angehängt.
func (p *restPublisher) removeStates() {
	n := 0
	for entity := range p.created {
		req, _ := http.NewRequest("DELETE", supervisorURL+"/core/api/states/"+entity, nil)
		req.Header.Set("Authorization", "Bearer "+p.token)
		resp, err := httpClient.Do(req)
		if err != nil {
			log.Printf("%s nicht entfernt: %v", entity, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == 200 || resp.StatusCode == 404 {
			n++
		}
	}
	log.Printf("%d per REST angelegte Zustände entfernt", n)
	p.created = map[string]bool{}
}
