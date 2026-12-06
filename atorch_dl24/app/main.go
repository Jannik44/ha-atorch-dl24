package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type LoadOption struct {
	MAC  string `json:"mac"`
	Name string `json:"name"`
}

type Options struct {
	Loads        []LoadOption `json:"loads"`
	Interval     int          `json:"interval"`
	Adapter      string       `json:"adapter"`
	MQTTHost     string       `json:"mqtt_host"`
	MQTTPort     int          `json:"mqtt_port"`
	MQTTUser     string       `json:"mqtt_user"`
	MQTTPassword string       `json:"mqtt_password"`
	Debug        bool         `json:"debug"`
}

// Device beschreibt ein Gerät in Home Assistant (eine elektronische Last).
type Device struct {
	ID    string // eindeutig: MAC ohne Doppelpunkte
	Slug  string // Teil der Entitäts-ID: sensor.atorch_<slug>_voltage
	Name  string
	MAC   string
	Model string
}

func loadOptions(path string) Options {
	o := Options{Adapter: "hci0", Interval: 2, MQTTPort: 1883}
	data, err := os.ReadFile(path)
	if err != nil {
		log.Printf("Keine Optionen unter %s (%v), nutze Standardwerte", path, err)
		return o
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &o); err != nil {
			log.Fatalf("Optionen ungültig: %v", err)
		}
	}
	if o.Adapter == "" {
		o.Adapter = "hci0"
	}
	if o.Interval < 1 {
		o.Interval = 2
	}
	if o.MQTTPort == 0 {
		o.MQTTPort = 1883
	}
	return o
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	s = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss").Replace(strings.ToLower(s))
	return strings.Trim(nonSlug.ReplaceAllString(s, "_"), "_")
}

// newDevice: Name aus den Optionen; ohne Namen heißt die erste Last „dl24“
// (sensor.atorch_dl24_voltage), weitere bekommen das Ende der MAC angehängt.
func newDevice(mac, name string, index int) Device {
	mac = strings.ToUpper(strings.TrimSpace(mac))
	id := strings.ToLower(strings.ReplaceAll(mac, ":", ""))
	d := Device{ID: id, MAC: mac, Model: "DL24 (elektronische Last)"}
	if d.Slug = slugify(name); d.Slug != "" {
		d.Name = "Atorch " + name
		return d
	}
	d.Slug, d.Name = "dl24", "Atorch DL24"
	if index > 0 && len(id) >= 4 {
		d.Slug += "_" + id[len(id)-4:]
		d.Name += " " + strings.ToUpper(id[len(id)-4:])
	}
	return d
}

// Publisher stellt die Werte in Home Assistant bereit.
type Publisher interface {
	Publish(d Device, v Values) error
	SetAvailable(d Device, ok bool)
	Name() string
}

func fmtDuration(s int) string {
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
}

func summary(v Values) string {
	return fmt.Sprintf("%.1f V | %.3f A | %.1f W | %.2f Ah | %.0f Wh | %d °C | %s",
		v.Voltage, v.Current, v.Power, v.Capacity, v.Energy, v.Temperature, fmtDuration(v.Runtime))
}

func printValues(v Values) {
	fmt.Printf("Spannung:     %.1f V\n", v.Voltage)
	fmt.Printf("Strom:        %.3f A  (Last %s)\n", v.Current, onOff(v.Current > 0))
	fmt.Printf("Leistung:     %.2f W\n", v.Power)
	fmt.Printf("Kapazität:    %.2f Ah\n", v.Capacity)
	fmt.Printf("Energie:      %.0f Wh\n", v.Energy)
	fmt.Printf("Temperatur:   %d °C\n", v.Temperature)
	fmt.Printf("Laufzeit:     %s\n", fmtDuration(v.Runtime))
	fmt.Printf("Display:      %d s\n", v.Backlight)
	fmt.Printf("Prüfsumme:    %s\n", map[bool]string{true: "ok", false: "abweichend (bei manchen DL24 normal)"}[v.ChecksumOK])
}

// load ist eine elektronische Last mit ihrem letzten Messwert.
type load struct {
	dev       Device
	tr        *tracker
	cmds      chan []byte
	connected atomic.Bool
	crcNoted  atomic.Bool // abweichende Prüfsumme schon gemeldet
	sim       *simulator

	mu        sync.Mutex
	latest    Values
	latestAt  time.Time
	published time.Time
	lastOK    time.Time
	offline   bool
	lastLog   time.Time
}

func (l *load) sample(v Values, now time.Time) {
	l.tr.add(v.Power, now)
	l.mu.Lock()
	l.latest, l.latestAt = v, now
	l.mu.Unlock()
}

func (l *load) get() (Values, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.latest, l.latestAt
}

// handleFrame verarbeitet einen Rahmen der Last (Bericht oder Antwort auf einen Befehl).
func (l *load) handleFrame(f []byte) {
	switch f[2] {
	case msgReport:
		v, err := decodeReport(f)
		if err != nil {
			log.Printf("%s: %v", l.dev.Name, err)
			return
		}
		if !v.ChecksumOK && !l.crcNoted.Swap(true) {
			log.Printf("%s: Prüfsumme weicht ab (erwartet %02x, erhalten %02x) – bei manchen DL24 normal, wird ignoriert",
				l.dev.Name, checksum(f), f[35])
		}
		l.sample(v, time.Now())
	case msgReply:
		log.Printf("%s: %s", l.dev.Name, decodeReply(f))
	}
}

// errLogger schreibt wiederholte gleiche Fehler höchstens alle 10 Minuten ins Log
// (eine ausgeschaltete Last würde das Log sonst fluten).
type errLogger struct {
	last   string
	lastAt time.Time
}

func (e *errLogger) log(name string, err error) {
	msg := err.Error()
	if msg == e.last && time.Since(e.lastAt) < 10*time.Minute {
		return
	}
	e.last, e.lastAt = msg, time.Now()
	log.Printf("%s: %v", name, err)
}

func main() {
	optsPath := flag.String("options", "/data/options.json", "Pfad zur Optionsdatei")
	statePath := flag.String("state", "/data/counters.json", "Datei für den Energiezähler")
	once := flag.Bool("once", false, "Einen Bericht lesen, ausgeben und beenden (Test)")
	asJSON := flag.Bool("json", false, "Mit -once: Ausgabe als JSON")
	macs := flag.String("mac", "", "MAC-Adresse(n) der Lasten, kommagetrennt (überschreibt die Option)")
	adapter := flag.String("adapter", "", "Bluetooth-Adapter, z. B. hci0 (überschreibt die Option)")
	interval := flag.Int("interval", 0, "Sendeintervall in s (überschreibt die Option)")
	debug := flag.Bool("debug", false, "Rohdaten ins Log schreiben")
	simulate := flag.Bool("simulate", false, "Entwicklung: kein Bluetooth, eine simulierte Last")
	flag.Parse()
	log.SetFlags(log.LstdFlags)

	o := loadOptions(*optsPath)
	if *macs != "" {
		o.Loads = nil
		for _, m := range strings.Split(*macs, ",") {
			o.Loads = append(o.Loads, LoadOption{MAC: m})
		}
	}
	if *adapter != "" {
		o.Adapter = *adapter
	}
	if *interval > 0 {
		o.Interval = *interval
	}
	o.Debug = o.Debug || *debug
	r := &bleReader{adapter: o.Adapter, debug: o.Debug}

	// Beim Stoppen (SIGTERM vom Supervisor) Zählerstand sichern und Verbindungen trennen
	var store atomic.Pointer[counterStore]
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		s := <-sigs
		log.Printf("%v empfangen – beende", s)
		if cs := store.Load(); cs != nil {
			cs.save()
		}
		DisconnectAll()
		os.Exit(0)
	}()

	// Lasten festlegen: aus den Optionen oder automatisch alle „DL24…“ in Reichweite
	var devs []Device
	if *simulate && len(o.Loads) == 0 {
		devs = []Device{newDevice("00:00:00:00:00:24", "", 0)}
	}
	for len(devs) == 0 {
		if len(o.Loads) > 0 {
			for i, l := range o.Loads {
				devs = append(devs, newDevice(l.MAC, l.Name, i))
			}
			break
		}
		log.Printf("Suche DL24 über %s …", o.Adapter)
		found, err := r.Discover(15 * time.Second)
		if err != nil {
			log.Printf("Suche fehlgeschlagen: %v", err)
		}
		for i, f := range found {
			log.Printf("Gefunden: %s (%s)", f.Name, f.MAC)
			devs = append(devs, newDevice(f.MAC, "", i))
		}
		if len(devs) == 0 {
			if *once {
				log.Fatal("Keine DL24 gefunden")
			}
			log.Printf("Keine DL24 gefunden (ausgeschaltet?) – neuer Versuch in 60s")
			time.Sleep(60 * time.Second)
		}
	}
	for _, d := range devs {
		log.Printf("Last: %s (%s) → sensor.atorch_%s_*", d.Name, d.MAC, d.Slug)
	}

	if *once {
		os.Exit(readOnce(r, devs, *simulate, *asJSON))
	}

	loads := make([]*load, len(devs))
	byID := map[string]*load{}
	cs := &counterStore{path: *statePath, trackers: map[string]*tracker{}}
	for i, d := range devs {
		loads[i] = &load{dev: d, tr: newTracker(30 * time.Second), cmds: make(chan []byte, 4)}
		if *simulate {
			loads[i].sim = newSimulator()
		}
		byID[d.ID] = loads[i]
		cs.trackers[d.ID] = loads[i].tr
	}
	cs.load()
	store.Store(cs)

	onCommand := func(id, key string) {
		l, ok := byID[id]
		b, known := buttonByKey(key)
		if !ok || !known {
			log.Printf("Unbekannter Befehl %q für %s", key, id)
			return
		}
		log.Printf("%s: Taste „%s“", l.dev.Name, b.Name)
		if l.sim != nil {
			l.sim.press(b.Cmd)
			return
		}
		if !l.connected.Load() {
			log.Printf("%s: nicht verbunden – Taste ignoriert", l.dev.Name)
			return
		}
		select {
		case l.cmds <- command(devDC, b.Cmd, 0):
		default:
			log.Printf("%s: zu viele Befehle auf einmal – Taste ignoriert", l.dev.Name)
		}
	}

	var pub Publisher
	for {
		var err error
		if pub, err = newPublisher(o, onCommand); err == nil {
			break
		}
		log.Printf("Kein Weg zu Home Assistant: %v – neuer Versuch in 30s", err)
		time.Sleep(30 * time.Second)
	}
	log.Printf("Veröffentliche über %s, alle %ds", pub.Name(), o.Interval)

	// Verbindungen: die Last sendet jede Sekunde einen Bericht
	for i, l := range loads {
		go func(l *load, delay time.Duration) {
			time.Sleep(delay) // gleichzeitiger Verbindungsaufbau scheitert oft
			if l.sim != nil {
				for {
					l.sample(l.sim.step(), time.Now())
					time.Sleep(time.Second)
				}
			}
			var el errLogger
			for !shuttingDown.Load() {
				err := r.Stream(context.Background(), l.dev.MAC, l.cmds,
					func(f []byte) { l.handleFrame(f) },
					func(ok bool) {
						l.connected.Store(ok)
						if ok {
							el = errLogger{}
							log.Printf("%s: verbunden", l.dev.Name)
						}
					})
				el.log(l.dev.Name, err)
				wait := 5 * time.Second
				if err == errNotFound {
					wait = time.Minute // ausgeschaltet: seltener suchen
				}
				time.Sleep(wait)
			}
		}(l, time.Duration(i)*3*time.Second)
	}

	// Nach so langer Zeit ohne Bericht werden die Sensoren als „nicht verfügbar“ markiert
	staleAfter := time.Duration(max(3*o.Interval, 30)) * time.Second
	start := time.Now()
	for _, l := range loads {
		l.lastOK = start
	}
	lastSave := time.Now()
	tick := time.NewTicker(time.Duration(o.Interval) * time.Second)
	defer tick.Stop()
	for range tick.C {
		now := time.Now()
		for _, l := range loads {
			v, at := l.get()
			if at.IsZero() || !at.After(l.published) {
				if !l.offline && now.Sub(l.lastOK) > staleAfter {
					l.offline = true
					pub.SetAvailable(l.dev, false)
				}
				continue
			}
			l.published, l.lastOK = at, at
			if l.offline {
				l.offline = false
				pub.SetAvailable(l.dev, true)
			}
			v.EnergyTotal = l.tr.kWh()
			if now.Sub(l.lastLog) >= time.Minute {
				l.lastLog = now
				log.Printf("%s: %s", l.dev.Name, summary(v))
			}
			if err := pub.Publish(l.dev, v); err != nil {
				log.Printf("Fehler beim Veröffentlichen: %v", err)
			}
		}
		if time.Since(lastSave) >= time.Minute {
			cs.save()
			lastSave = time.Now()
		}
	}
}

// readOnce liest von jeder Last einen Bericht und gibt ihn aus (Test ohne Home Assistant).
func readOnce(r *bleReader, devs []Device, simulate, asJSON bool) int {
	code := 0
	for _, d := range devs {
		var v Values
		var err error
		if simulate {
			v = newSimulator().step()
		} else {
			v, err = readReport(r, d)
		}
		if err != nil {
			log.Printf("%s: %v", d.Name, err)
			code = 1
			continue
		}
		fmt.Printf("\n== %s (%s)\n", d.Name, d.MAC)
		if asJSON {
			out, _ := json.MarshalIndent(v, "", "  ")
			fmt.Println(string(out))
		} else {
			printValues(v)
		}
	}
	return code
}

// readReport verbindet sich, wartet auf den ersten Bericht und trennt wieder.
func readReport(r *bleReader, d Device) (Values, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var v Values
	got := false
	err := r.Stream(ctx, d.MAC, nil, func(f []byte) {
		if got || f[2] != msgReport {
			return
		}
		var derr error
		if v, derr = decodeReport(f); derr == nil {
			got = true
			cancel()
		}
	}, func(bool) {})
	if got {
		return v, nil
	}
	if err == nil {
		err = fmt.Errorf("kein Bericht empfangen")
	}
	return v, err
}

// Wie oft beim Start nach MQTT gefragt wird, bevor auf die REST-API ausgewichen wird
// (der Supervisor meldet den MQTT-Dienst z. B. direkt nach einem Neustart noch nicht).
const (
	mqttStartAttempts = 8
	mqttStartDelay    = 15 * time.Second
	mqttRecheck       = 5 * time.Minute
)

// newPublisher: MQTT (eigene Optionen oder Supervisor-MQTT-Dienst). Ist MQTT auch
// nach mehreren Versuchen nicht verfügbar, wird vorerst die Home Assistant REST-API
// genutzt und regelmäßig geprüft, ob MQTT verfügbar geworden ist.
func newPublisher(o Options, onCommand commandHandler) (Publisher, error) {
	var err error
	for attempt := 1; attempt <= mqttStartAttempts; attempt++ {
		var cfg mqttCfg
		if cfg, err = mqttConfig(o); err == nil {
			return newMQTTPublisher(cfg, onCommand)
		}
		if os.Getenv("SUPERVISOR_TOKEN") == "" {
			break // ohne Supervisor (lokaler Test) gibt es keinen Grund zu warten
		}
		if attempt < mqttStartAttempts {
			log.Printf("Kein MQTT verfügbar (%v) – Versuch %d/%d, nächster in %s",
				err, attempt, mqttStartAttempts, mqttStartDelay)
			time.Sleep(mqttStartDelay)
		}
	}
	rest, rerr := newRESTPublisher()
	if rerr != nil {
		return nil, fmt.Errorf("weder MQTT (%v) noch REST-API (%v)", err, rerr)
	}
	log.Printf("Kein MQTT verfügbar (%v) – nutze vorerst die Home Assistant REST-API (ohne Tasten), prüfe alle %s erneut. "+
		"Tipp: Mosquitto-App neu starten, damit sie sich wieder beim Supervisor anmeldet", err, mqttRecheck)
	return &fallbackPublisher{o: o, onCommand: onCommand, rest: rest, nextCheck: time.Now().Add(mqttRecheck)}, nil
}

// fallbackPublisher veröffentlicht über REST und wechselt zu MQTT, sobald es verfügbar ist.
type fallbackPublisher struct {
	o         Options
	onCommand commandHandler
	rest      *restPublisher
	mqtt      Publisher
	nextCheck time.Time
}

func (f *fallbackPublisher) current() Publisher {
	if f.mqtt != nil {
		return f.mqtt
	}
	if time.Now().After(f.nextCheck) {
		f.nextCheck = time.Now().Add(mqttRecheck)
		if cfg, err := mqttConfig(f.o); err == nil {
			if p, err := newMQTTPublisher(cfg, f.onCommand); err == nil {
				log.Printf("MQTT ist jetzt verfügbar – wechsle von der REST-API zu %s", p.Name())
				f.rest.removeStates()
				f.mqtt = p
				return p
			} else {
				log.Printf("MQTT-Verbindung fehlgeschlagen: %v – bleibe bei der REST-API", err)
			}
		}
	}
	return f.rest
}

func (f *fallbackPublisher) Name() string                     { return f.current().Name() }
func (f *fallbackPublisher) Publish(d Device, v Values) error { return f.current().Publish(d, v) }
func (f *fallbackPublisher) SetAvailable(d Device, ok bool)   { f.current().SetAvailable(d, ok) }

// ---------------------------------------------------------------- Simulation

// simulator liefert plausible Testwerte: Entladung eines 12-V-Akkus mit 5 A
// (Entwicklung ohne Gerät, siehe -simulate). Die Tasten wirken auf die Zähler,
// „OK“ schaltet die Last ein und aus.
type simulator struct {
	mu      sync.Mutex
	on      bool
	ah, wh  float64
	runtime int
}

func newSimulator() *simulator { return &simulator{on: true} }

func (s *simulator) step() Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := float64(time.Now().UnixMilli()%60000) / 60000
	v := Values{Voltage: round(13.3-0.1*math.Sin(2*math.Pi*t), 1), Temperature: 38, Backlight: 60, ChecksumOK: true}
	if s.on {
		v.Current = 5.0
		v.Temperature = 44
		s.runtime++
		s.ah += v.Current / 3600
		s.wh += v.Voltage * v.Current / 3600
	}
	v.Power = round(v.Voltage*v.Current, 2)
	v.Capacity = round(s.ah, 2)
	v.Energy = math.Floor(s.wh/10) * 10
	v.Runtime = s.runtime
	return v
}

func (s *simulator) press(cmd byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch cmd {
	case 0x01:
		s.wh = 0
	case 0x02:
		s.ah = 0
	case 0x03:
		s.runtime = 0
	case 0x05:
		s.wh, s.ah, s.runtime = 0, 0, 0
	case 0x32:
		s.on = !s.on
	}
}
