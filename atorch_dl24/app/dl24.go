package main

// Atorch-Protokoll der elektronischen Last DL24 (siehe DOCS.md).
//
// Das Gerät schickt jede Sekunde ungefragt einen Bericht über FFE1:
//
//	FF 55 01 02 <Spannung 3> <Strom 3> <Kapazität 3> <Energie 4> … <Temp 2> <h 2> <m 1> <s 1> <Licht 1> … <Prüfsumme>
//
// Befehle (10 Byte) gehen an FFE2: FF 55 11 02 <Befehl> <Wert 4 Byte BE> <Prüfsumme>.
// Antworten (8 Byte): FF 55 02 01 <Status> 00 00 <Prüfsumme>.

import (
	"bytes"
	"errors"
	"fmt"
	"math"
)

const (
	msgReport  = 0x01
	msgReply   = 0x02
	msgCommand = 0x11

	devDC = 0x02 // Gerätetyp DC-Last (DL24)

	reportLen = 36
	replyLen  = 8
	cmdLen    = 10
)

var magic = []byte{0xFF, 0x55}

// Values sind die Messwerte eines Berichts plus die vom Add-on berechneten Werte.
type Values struct {
	Voltage     float64 `json:"voltage"`     // V (Auflösung 0,1 V)
	Current     float64 `json:"current"`     // A (Auflösung 1 mA)
	Power       float64 `json:"power"`       // W, berechnet aus V × A
	Capacity    float64 `json:"capacity"`    // Ah seit dem letzten Zurücksetzen
	Energy      float64 `json:"energy"`      // Wh seit dem letzten Zurücksetzen (10-Wh-Schritte)
	Temperature int     `json:"temperature"` // °C
	Runtime     int     `json:"runtime"`     // s
	Backlight   int     `json:"backlight"`   // s bis das Display dunkel wird
	ChecksumOK  bool    `json:"checksum_ok"`
	// vom Add-on berechnet
	EnergyTotal float64 `json:"energy_total"` // kWh, Zähler über Neustarts hinweg
}

func u16(b []byte) int { return int(b[0])<<8 | int(b[1]) }
func u24(b []byte) int { return int(b[0])<<16 | int(b[1])<<8 | int(b[2]) }
func u32(b []byte) int { return int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3]) }

// checksum: Summe ab dem Nachrichtentyp bis vor die Prüfsumme, XOR 0x44.
func checksum(f []byte) byte {
	var s byte
	for _, b := range f[2 : len(f)-1] {
		s += b
	}
	return s ^ 0x44
}

func round(v float64, n int) float64 {
	p := math.Pow(10, float64(n))
	return math.Round(v*p) / p
}

// decodeReport dekodiert einen 36-Byte-Bericht einer DC-Last.
// Die Prüfsumme wird nur vermerkt, nicht erzwungen: manche DL24 senden immer
// denselben Wert (bei Janniks Gerät konstant 0x23).
func decodeReport(f []byte) (Values, error) {
	if len(f) != reportLen || !bytes.HasPrefix(f, magic) || f[2] != msgReport {
		return Values{}, errors.New("kein Bericht")
	}
	if f[3] != devDC {
		return Values{}, fmt.Errorf("Gerätetyp 0x%02x wird nicht unterstützt (nur DC-Last 0x02)", f[3])
	}
	v := Values{
		Voltage:     round(float64(u24(f[4:]))*0.1, 1),
		Current:     round(float64(u24(f[7:]))*0.001, 3),
		Capacity:    round(float64(u24(f[10:]))*0.01, 2),
		Energy:      float64(u32(f[13:]) * 10),
		Temperature: u16(f[24:]),
		Runtime:     u16(f[26:])*3600 + int(f[28])*60 + int(f[29]),
		Backlight:   int(f[30]),
		ChecksumOK:  checksum(f) == f[35],
	}
	v.Power = round(v.Voltage*v.Current, 2)
	return v, nil
}

// decodeReply liefert den Text zu einer Antwort auf einen Befehl.
func decodeReply(f []byte) string {
	if len(f) != replyLen || f[2] != msgReply || f[3] != 0x01 {
		return fmt.Sprintf("unbekannte Antwort %x", f)
	}
	switch f[4] {
	case 0x01:
		return "Befehl ausgeführt"
	case 0x02:
		return "Befehl fehlgeschlagen"
	case 0x03:
		return "Befehl nicht unterstützt"
	}
	return fmt.Sprintf("unbekannter Status 0x%02x", f[4])
}

// command baut einen Befehlsrahmen.
func command(devType, cmd byte, value uint32) []byte {
	f := []byte{0xFF, 0x55, msgCommand, devType, cmd,
		byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value), 0}
	f[cmdLen-1] = checksum(f)
	return f
}

// buttonDef beschreibt eine Taste in Home Assistant.
type buttonDef struct {
	Key, Name, Icon string
	Cmd             byte
	Enabled         bool // standardmäßig aktiviert
}

// Die Gerätetasten (+, −, Setup, OK) bedienen das Display wie von Hand und können
// die Last ein- oder ausschalten; sie sind deshalb standardmäßig deaktiviert.
var buttons = []buttonDef{
	{"reset_energy", "Energie zurücksetzen", "mdi:lightning-bolt-outline", 0x01, true},
	{"reset_capacity", "Kapazität zurücksetzen", "mdi:battery-sync-outline", 0x02, true},
	{"reset_runtime", "Laufzeit zurücksetzen", "mdi:timer-refresh-outline", 0x03, true},
	{"reset_all", "Alle Zähler zurücksetzen", "mdi:restore", 0x05, true},
	{"key_plus", "Taste +", "mdi:plus-box-outline", 0x11, false},
	{"key_minus", "Taste −", "mdi:minus-box-outline", 0x12, false},
	{"key_setup", "Taste Setup", "mdi:cog-outline", 0x31, false},
	{"key_enter", "Taste OK", "mdi:checkbox-marked-circle-outline", 0x32, false},
}

func buttonByKey(key string) (buttonDef, bool) {
	for _, b := range buttons {
		if b.Key == key {
			return b, true
		}
	}
	return buttonDef{}, false
}

// assembler setzt Rahmen aus BLE-Benachrichtigungen zusammen (ein Bericht kann bei
// kleiner MTU auf mehrere Benachrichtigungen verteilt sein).
type assembler struct{ buf []byte }

func frameLen(msgType byte) int {
	switch msgType {
	case msgReport:
		return reportLen
	case msgReply:
		return replyLen
	}
	return 0
}

// push nimmt eine Benachrichtigung auf und liefert alle vollständigen Rahmen.
func (a *assembler) push(d []byte) (frames [][]byte) {
	a.buf = append(a.buf, d...)
	for {
		i := bytes.Index(a.buf, magic)
		if i < 0 {
			// ein einzelnes FF am Ende könnte der Anfang des nächsten Rahmens sein
			if n := len(a.buf); n > 0 && a.buf[n-1] == 0xFF {
				a.buf = a.buf[n-1:]
			} else {
				a.buf = a.buf[:0]
			}
			return
		}
		a.buf = a.buf[i:]
		if len(a.buf) < 3 {
			return
		}
		n := frameLen(a.buf[2])
		if n == 0 { // unbekannter Typ: hinter dem Kopf neu synchronisieren
			a.buf = a.buf[2:]
			continue
		}
		if len(a.buf) < n {
			return
		}
		frames = append(frames, bytes.Clone(a.buf[:n]))
		a.buf = a.buf[n:]
	}
}
