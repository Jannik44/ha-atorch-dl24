package main

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// Echter Bericht von Janniks DL24 (DL24_BLE), aufgenommen am 06.12.2026 bei 5 A Entladung.
// Die Prüfsumme (letztes Byte) ist bei diesem Gerät immer 0x23.
const testReport = "ff 55 01 02 00 00 89 00 13 88 00 00 30 00 00 00 00 00 00 64 00 00 00 00 00 2c 00 00 00 00 3c 00 00 00 00 23"

// Beispiel aus syssi/esphome-atorch-dl24 (mit gültiger Prüfsumme)
const testReportSyssi = "ff55010200011a00003c0004d40000002000006400000000002600590d363c00000000f0"

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDecodeReport(t *testing.T) {
	v, err := decodeReport(mustHex(t, testReport))
	if err != nil {
		t.Fatal(err)
	}
	want := Values{Voltage: 13.7, Current: 5.0, Power: 68.5, Capacity: 0.48, Energy: 0,
		Temperature: 44, Runtime: 0, Backlight: 60, ChecksumOK: false}
	if v != want {
		t.Fatalf("\nerhalten %+v\nerwartet %+v", v, want)
	}
}

func TestDecodeReportSyssi(t *testing.T) {
	v, err := decodeReport(mustHex(t, testReportSyssi))
	if err != nil {
		t.Fatal(err)
	}
	want := Values{Voltage: 28.2, Current: 0.06, Power: 1.69, Capacity: 12.36, Energy: 320,
		Temperature: 38, Runtime: 89*3600 + 13*60 + 54, Backlight: 60, ChecksumOK: true}
	if v != want {
		t.Fatalf("\nerhalten %+v\nerwartet %+v", v, want)
	}
}

func TestDecodeReportRejects(t *testing.T) {
	f := mustHex(t, testReport)
	f[3] = 0x03 // USB-Messgerät
	if _, err := decodeReport(f); err == nil {
		t.Fatal("USB-Bericht akzeptiert")
	}
	if _, err := decodeReport(f[:35]); err == nil {
		t.Fatal("zu kurzen Rahmen akzeptiert")
	}
}

func TestCommand(t *testing.T) {
	cases := []struct {
		dev, cmd byte
		want     string
	}{
		// Beispiele für Gerätetyp 0x01 aus dem Quelltext von syssi
		{0x01, 0x01, "ff55110101000000 0057"},
		{0x01, 0x05, "ff55110105000000 0053"},
		{0x01, 0x32, "ff55110132000000 0000"},
		// DC-Last
		{0x02, 0x01, "ff55110201000000 0050"},
		{0x02, 0x05, "ff55110205000000 005c"},
		{0x02, 0x32, "ff55110232000000 0001"},
	}
	for _, c := range cases {
		if got := command(c.dev, c.cmd, 0); !bytes.Equal(got, mustHex(t, c.want)) {
			t.Errorf("Befehl %02x/%02x: %x, erwartet %s", c.dev, c.cmd, got, c.want)
		}
	}
	// Wert mit Inhalt (Display-Helligkeit 1, Beispiel von syssi)
	if got := command(0x01, 0x21, 1); !bytes.Equal(got, mustHex(t, "ff5511012100000001 70")) {
		t.Errorf("Befehl mit Wert: %x", got)
	}
}

func TestDecodeReply(t *testing.T) {
	for in, want := range map[string]string{
		"ff55020101000040": "Befehl ausgeführt",
		"ff55020102000041": "Befehl fehlgeschlagen",
		"ff55020103000042": "Befehl nicht unterstützt",
	} {
		if got := decodeReply(mustHex(t, in)); got != want {
			t.Errorf("%s: %q, erwartet %q", in, got, want)
		}
	}
}

func TestAssembler(t *testing.T) {
	report := mustHex(t, testReport)
	reply := mustHex(t, "ff55020101000040")
	stream := append(append([]byte{0x00, 0x12}, report...), reply...) // Müll davor
	stream = append(stream, report[:10]...)                           // angefangener Rahmen

	// in 20-Byte-Stücken wie bei kleiner MTU
	var a assembler
	var frames [][]byte
	for i := 0; i < len(stream); i += 20 {
		frames = append(frames, a.push(stream[i:min(i+20, len(stream))])...)
	}
	if len(frames) != 2 || !bytes.Equal(frames[0], report) || !bytes.Equal(frames[1], reply) {
		t.Fatalf("Rahmen falsch zusammengesetzt: %x", frames)
	}
	// Rest des angefangenen Rahmens
	frames = a.push(report[10:])
	if len(frames) != 1 || !bytes.Equal(frames[0], report) {
		t.Fatalf("angefangener Rahmen nicht vervollständigt: %x", frames)
	}
	// FF am Ende einer Benachrichtigung, 55 am Anfang der nächsten
	a = assembler{}
	if f := a.push([]byte{0x01, 0xFF}); len(f) != 0 {
		t.Fatal("unerwarteter Rahmen")
	}
	if f := a.push(report[1:]); len(f) != 1 || !bytes.Equal(f[0], report) {
		t.Fatalf("über die Grenze geteilter Kopf nicht erkannt: %x", f)
	}
	// unbekannter Typ wird übersprungen
	a = assembler{}
	if f := a.push(append([]byte{0xFF, 0x55, 0x7F, 0x00}, report...)); len(f) != 1 || !bytes.Equal(f[0], report) {
		t.Fatalf("nach unbekanntem Typ nicht neu synchronisiert: %x", f)
	}
}

func TestTracker(t *testing.T) {
	tr := newTracker(30 * time.Second)
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	// eine Stunde lang 68 W, jede Sekunde ein Wert
	for i := 0; i <= 3600; i++ {
		tr.add(68, t0.Add(time.Duration(i)*time.Second))
	}
	if got := tr.kWh(); got != 0.068 {
		t.Fatalf("nach 1 h bei 68 W: %v kWh, erwartet 0,068", got)
	}
	// Lücke über maxGap wird nicht mitgezählt
	tr.add(68, t0.Add(2*time.Hour))
	if got := tr.kWh(); got != 0.068 {
		t.Fatalf("Lücke mitgezählt: %v kWh", got)
	}
}

func TestNewDevice(t *testing.T) {
	d := newDevice("00:00:00:c9:8d:3c", "", 0)
	if d.Slug != "dl24" || d.ID != "000000c98d3c" || d.Name != "Atorch DL24" || d.MAC != "00:00:00:C9:8D:3C" {
		t.Fatalf("erste Last: %+v", d)
	}
	if d := newDevice("00:00:00:C9:8D:3C", "", 1); d.Slug != "dl24_8d3c" {
		t.Fatalf("zweite Last: %+v", d)
	}
	if d := newDevice("00:00:00:C9:8D:3C", "Last Werkstatt", 0); d.Slug != "last_werkstatt" || d.Name != "Atorch Last Werkstatt" {
		t.Fatalf("mit Name: %+v", d)
	}
	if entityID(newDevice("00:00:00:C9:8D:3C", "", 0), "voltage") != "sensor.atorch_dl24_voltage" {
		t.Fatal("Entitäts-ID")
	}
}

func TestIsDL24(t *testing.T) {
	for name, want := range map[string]bool{"DL24_BLE": true, "DL24_SPP": false, "ECO-WORTHY 0B_DF6A": false, "": false} {
		if isDL24(name) != want {
			t.Errorf("%q: %v", name, !want)
		}
	}
}

func TestDiscovery(t *testing.T) {
	d := newDevice("00:00:00:C9:8D:3C", "", 0)
	cfgs := discoveryConfigs(d)
	if len(cfgs) != len(sensors)+len(buttons) {
		t.Fatalf("%d Konfigurationen", len(cfgs))
	}
	b := cfgs["homeassistant/button/atorch_000000c98d3c/reset_all/config"]
	if b == nil || b["command_topic"] != "atorch_dl24/000000c98d3c/command" || b["payload_press"] != "reset_all" {
		t.Fatalf("Taste: %v", b)
	}
	if k := cfgs["homeassistant/button/atorch_000000c98d3c/key_enter/config"]; k["enabled_by_default"] != false {
		t.Fatal("Gerätetaste OK sollte standardmäßig deaktiviert sein")
	}
	s := cfgs["homeassistant/sensor/atorch_000000c98d3c/energy_total/config"]
	if s["state_class"] != "total_increasing" || s["default_entity_id"] != "sensor.atorch_dl24_energy_total" {
		t.Fatalf("Sensor: %v", s)
	}
	if id := deviceIDFromTopic(commandTopic(d)); id != d.ID {
		t.Fatalf("Topic → ID: %q", id)
	}
	if deviceIDFromTopic("atorch_dl24/status") != "" {
		t.Fatal("Status-Topic als Befehl erkannt")
	}
	if r := flatState(Values{Runtime: 4059})["runtime"]; r != 1.13 {
		t.Fatalf("Laufzeit in Stunden: %v", r)
	}
	st := flatState(Values{Current: 5})
	// 3 mA, 5 mA und 32 mA: Leerlaufrauschen der echten DL24 (Verlauf vom 08.–11.12.2026)
	for current, want := range map[float64]string{0: "aus", 0.003: "aus", 0.005: "aus", 0.032: "aus", 0.05: "an", 0.184: "an", 5: "an"} {
		if got := flatState(Values{Current: current})["load"]; got != want {
			t.Errorf("Last aktiv bei %v A: %v, erwartet %s", current, got, want)
		}
	}
	for _, s := range sensors {
		if _, ok := st[s.Key]; !ok {
			t.Errorf("Sensor %s fehlt im Zustand", s.Key)
		}
	}
}

func TestSimulator(t *testing.T) {
	s := newSimulator()
	for range 3600 {
		s.step()
	}
	v := s.step()
	if v.Current != 5 || v.Capacity < 4.99 || v.Capacity > 5.01 || v.Energy < 60 || v.Runtime != 3601 {
		t.Fatalf("nach 1 h: %+v", v)
	}
	s.press(0x05)
	s.press(0x32) // Last aus
	if v := s.step(); v.Capacity != 0 || v.Energy != 0 || v.Runtime != 0 || v.Current != 0 {
		t.Fatalf("nach Zurücksetzen und Ausschalten: %+v", v)
	}
}
