package main

// Vom Add-on berechneter Energiezähler „Energie gesamt“.
// Die Last zählt selbst nur in 10-Wh-Schritten und setzt beim Zurücksetzen auf 0.
// Das Add-on rechnet Spannung × Strom über die Zeit auf und speichert den Stand
// in /data, damit er Neustarts und Updates übersteht (für das Energie-Dashboard).

import (
	"encoding/json"
	"log"
	"os"
	"sync"
	"time"
)

type tracker struct {
	mu        sync.Mutex
	maxGap    time.Duration // größere Lücken werden nicht überbrückt
	last      time.Time
	lastPower float64
	wh        float64
}

func newTracker(maxGap time.Duration) *tracker { return &tracker{maxGap: maxGap} }

// add verarbeitet einen neuen Messwert (Trapezregel zwischen zwei Leistungswerten).
func (t *tracker) add(powerW float64, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.last.IsZero() {
		dt := now.Sub(t.last)
		if dt <= 0 {
			return
		}
		if dt <= t.maxGap {
			t.wh += (t.lastPower + powerW) / 2 * dt.Hours()
		}
	}
	t.last, t.lastPower = now, powerW
}

// kWh liefert den Zählerstand.
func (t *tracker) kWh() float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return round(t.wh/1000, 4)
}

// ---------------------------------------------------------------- Zählerstände sichern

type savedCounter struct {
	Wh float64 `json:"wh"`
}

// counterStore hält die Energiezähler über Neustarts hinweg (Datei in /data).
type counterStore struct {
	path     string
	trackers map[string]*tracker
}

func (cs *counterStore) load() {
	data, err := os.ReadFile(cs.path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("Zählerstände nicht lesbar (%v) – beginne bei 0", err)
		}
		return
	}
	var saved map[string]savedCounter
	if err := json.Unmarshal(data, &saved); err != nil {
		log.Printf("Zählerstände ungültig (%v) – beginne bei 0", err)
		return
	}
	for id, t := range cs.trackers {
		if s, ok := saved[id]; ok {
			t.wh = s.Wh
			log.Printf("Zählerstand %s: %.3f kWh", id, s.Wh/1000)
		}
	}
}

func (cs *counterStore) save() {
	if cs.path == "" {
		return
	}
	saved := map[string]savedCounter{}
	// bereits gespeicherte Geräte behalten, die gerade nicht konfiguriert sind
	if data, err := os.ReadFile(cs.path); err == nil {
		json.Unmarshal(data, &saved)
	}
	for id, t := range cs.trackers {
		t.mu.Lock()
		saved[id] = savedCounter{Wh: t.wh}
		t.mu.Unlock()
	}
	data, _ := json.MarshalIndent(saved, "", "  ")
	tmp := cs.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		log.Printf("Zählerstände nicht gespeichert: %v", err)
		return
	}
	if err := os.Rename(tmp, cs.path); err != nil {
		log.Printf("Zählerstände nicht gespeichert: %v", err)
	}
}
