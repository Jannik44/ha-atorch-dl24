package main

// Bluetooth LE über BlueZ (D-Bus). Im Add-on über host_dbus erreichbar,
// lokal einfach über den System-Bus des Rechners.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	bluez        = "org.bluez"
	ifAdapter    = "org.bluez.Adapter1"
	ifDevice     = "org.bluez.Device1"
	ifGattChar   = "org.bluez.GattCharacteristic1"
	ifProps      = "org.freedesktop.DBus.Properties"
	ifObjManager = "org.freedesktop.DBus.ObjectManager"
	uuidNotify   = "0000ffe1-0000-1000-8000-00805f9b34fb"
	uuidWrite    = "0000ffe2-0000-1000-8000-00805f9b34fb"
)

const (
	callTimeout    = 10 * time.Second
	connectTimeout = 30 * time.Second
	// so lange ohne Bericht gilt die Verbindung als abgerissen (das Gerät sendet jede Sekunde)
	silenceTimeout = 10 * time.Second
)

// isDL24 erkennt die BLE-Seite der DL24 am Namen („DL24_BLE“). Die gleichnamige
// klassische Bluetooth-Schnittstelle „DL24_SPP“ wird ausgelassen.
func isDL24(name string) bool {
	return strings.HasPrefix(strings.ToUpper(name), "DL24") && !strings.HasSuffix(strings.ToUpper(name), "_SPP")
}

// call ruft eine BlueZ-Methode mit Zeitlimit auf, damit ein hängendes Gerät
// (z. B. am Rand der Reichweite) das Add-on nicht blockiert.
func call(o dbus.BusObject, d time.Duration, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return o.CallWithContext(ctx, method, 0, args...)
}

// active enthält die Geräte, mit denen gerade eine eigene Verbindung besteht.
var active sync.Map

// shuttingDown verhindert beim Beenden neue Verbindungen.
var shuttingDown atomic.Bool

// DisconnectAll trennt alle eigenen Verbindungen (beim Beenden des Add-ons), sonst
// bliebe die Last verbunden und für App und Add-on blockiert.
func DisconnectAll() {
	shuttingDown.Store(true)
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return
	}
	defer conn.Close()
	var wg sync.WaitGroup
	active.Range(func(k, _ any) bool {
		path := k.(dbus.ObjectPath)
		wg.Add(1)
		go func() {
			defer wg.Done()
			log.Printf("Trenne %s", path)
			dev := conn.Object(bluez, path)
			if err := call(dev, callTimeout, ifDevice+".Disconnect").Err; err != nil {
				log.Printf("Trennen %s: %v", path, err)
			}
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
				if v, err := dev.GetProperty(ifDevice + ".Connected"); err != nil || v.Value() == false {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		}()
		return true
	})
	wg.Wait()
}

type managedObjects map[dbus.ObjectPath]map[string]map[string]dbus.Variant

type bleReader struct {
	adapter string // z. B. hci0
	debug   bool
}

func devPath(adapter, mac string) dbus.ObjectPath {
	return dbus.ObjectPath("/org/bluez/" + adapter + "/dev_" + strings.ReplaceAll(strings.ToUpper(mac), ":", "_"))
}

func getObjects(conn *dbus.Conn) (managedObjects, error) {
	var objs managedObjects
	err := call(conn.Object(bluez, "/"), callTimeout, ifObjManager+".GetManagedObjects").Store(&objs)
	return objs, err
}

type foundDevice struct{ MAC, Name string }

// knownDevices listet alle BlueZ-Geräte des Adapters, die eine DL24 sind (bzw. die angegebene MAC haben).
func (r *bleReader) knownDevices(objs managedObjects, mac string) []foundDevice {
	prefix := "/org/bluez/" + r.adapter + "/dev_"
	var out []foundDevice
	for path, ifs := range objs {
		dev, ok := ifs[ifDevice]
		if !ok || !strings.HasPrefix(string(path), prefix) {
			continue
		}
		addr, _ := dev["Address"].Value().(string)
		name, _ := dev["Name"].Value().(string)
		if (mac != "" && strings.EqualFold(addr, mac)) || (mac == "" && isDL24(name)) {
			out = append(out, foundDevice{strings.ToUpper(addr), name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MAC < out[j].MAC })
	return out
}

func (r *bleReader) checkAdapter(conn *dbus.Conn) (managedObjects, error) {
	objs, err := getObjects(conn)
	if err != nil {
		return nil, fmt.Errorf("BlueZ nicht erreichbar: %w", err)
	}
	if _, ok := objs[dbus.ObjectPath("/org/bluez/"+r.adapter)]; !ok {
		return nil, fmt.Errorf("Bluetooth-Adapter %s nicht gefunden", r.adapter)
	}
	return objs, nil
}

// scan lässt BlueZ bis zu d lang suchen und bricht ab, sobald done() true liefert.
// Nur Bluetooth LE, damit die klassische „DL24_SPP“-Seite nicht stört.
func (r *bleReader) scan(conn *dbus.Conn, d time.Duration, done func(managedObjects) bool) {
	adapter := conn.Object(bluez, dbus.ObjectPath("/org/bluez/"+r.adapter))
	filter := map[string]dbus.Variant{"Transport": dbus.MakeVariant("le")}
	if err := call(adapter, callTimeout, ifAdapter+".SetDiscoveryFilter", filter).Err; err != nil && r.debug {
		log.Printf("SetDiscoveryFilter: %v", err)
	}
	if err := call(adapter, callTimeout, ifAdapter+".StartDiscovery").Err; err != nil {
		if r.debug {
			log.Printf("StartDiscovery: %v (läuft evtl. schon)", err)
		}
	} else {
		defer call(adapter, callTimeout, ifAdapter+".StopDiscovery")
	}
	for end := time.Now().Add(d); time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
		if objs, err := getObjects(conn); err == nil && done != nil && done(objs) {
			return
		}
	}
}

// Discover sucht alle DL24 in Reichweite.
func (r *bleReader) Discover(d time.Duration) ([]foundDevice, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("D-Bus: %w", err)
	}
	defer conn.Close()
	if _, err := r.checkAdapter(conn); err != nil {
		return nil, err
	}
	r.scan(conn, d, nil)
	objs, err := getObjects(conn)
	if err != nil {
		return nil, err
	}
	return r.knownDevices(objs, ""), nil
}

// errNotFound: Gerät nicht in Reichweite (ausgeschaltet?). Dann wird seltener gesucht.
var errNotFound = errors.New("nicht gefunden (ausgeschaltet, außer Reichweite oder anderweitig verbunden?)")

// locate stellt sicher, dass BlueZ die Last kennt; ein nicht gepairtes Gerät
// verschwindet nach dem Trennen aus BlueZ, deshalb wird bei Bedarf kurz gescannt.
func (r *bleReader) locate(conn *dbus.Conn, mac string) error {
	objs, err := r.checkAdapter(conn)
	if err != nil {
		return err
	}
	if len(r.knownDevices(objs, mac)) > 0 {
		return nil
	}
	found := false
	r.scan(conn, 15*time.Second, func(o managedObjects) bool {
		found = len(r.knownDevices(o, mac)) > 0
		return found
	})
	if !found {
		return errNotFound
	}
	return nil
}

// Stream verbindet sich, abonniert die Berichte und ruft onFrame für jeden
// vollständigen Rahmen auf, bis ctx endet oder die Verbindung abreißt.
// Befehle aus cmds werden an die Last geschrieben. onConnected meldet,
// ob gerade eine Verbindung besteht (für Tasten in Home Assistant).
func (r *bleReader) Stream(ctx context.Context, mac string, cmds <-chan []byte,
	onFrame func([]byte), onConnected func(bool)) (retErr error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Errorf("D-Bus: %w", err)
	}
	defer conn.Close()

	if err := r.locate(conn, mac); err != nil {
		return err
	}
	path := devPath(r.adapter, mac)
	dev := conn.Object(bluez, path)

	// Hält schon ein anderer Prozess auf diesem Rechner die Verbindung, wird sie
	// mitbenutzt. Scheitert das Lesen dabei, wird getrennt, damit eine hängende
	// Verbindung beim nächsten Mal neu aufgebaut wird.
	if v, err := dev.GetProperty(ifDevice + ".Connected"); err == nil && v.Value() == true {
		log.Printf("%s ist bereits verbunden – Verbindung wird mitbenutzt", mac)
		defer func() {
			if retErr != nil {
				call(dev, callTimeout, ifDevice+".Disconnect")
			}
		}()
	} else {
		if shuttingDown.Load() {
			return errors.New("Add-on wird beendet")
		}
		active.Store(path, true)
		defer func() {
			call(dev, callTimeout, ifDevice+".Disconnect")
			active.Delete(path)
		}()
		for attempt := 1; ; attempt++ {
			err = call(dev, connectTimeout, ifDevice+".Connect").Err
			if err == nil {
				break
			}
			if attempt == 2 {
				return fmt.Errorf("Verbindung fehlgeschlagen (Handy-App verbunden?): %w", err)
			}
			time.Sleep(2 * time.Second)
		}
	}

	resolved := false
	for i := 0; i < 50 && !resolved; i++ {
		if v, err := dev.GetProperty(ifDevice + ".ServicesResolved"); err == nil && v.Value() == true {
			resolved = true
		} else {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if !resolved {
		return errors.New("GATT-Dienste nicht aufgelöst")
	}

	objs, err := getObjects(conn)
	if err != nil {
		return err
	}
	var rxPath, txPath dbus.ObjectPath
	for p, ifs := range objs {
		ch, ok := ifs[ifGattChar]
		if !ok || !strings.HasPrefix(string(p), string(path)+"/") {
			continue
		}
		switch uuid, _ := ch["UUID"].Value().(string); uuid {
		case uuidNotify:
			rxPath = p
		case uuidWrite:
			txPath = p
		}
	}
	if rxPath == "" {
		return errors.New("Charakteristik ffe1 nicht gefunden – keine Atorch-Last?")
	}
	if txPath == "" { // manche Geräte nehmen Befehle direkt auf ffe1 an
		txPath = rxPath
	}

	// Benachrichtigungen von ffe1 und Verbindungsstatus des Geräts abonnieren
	for _, p := range []dbus.ObjectPath{rxPath, path} {
		if err := conn.AddMatchSignal(dbus.WithMatchObjectPath(p),
			dbus.WithMatchInterface(ifProps), dbus.WithMatchMember("PropertiesChanged")); err != nil {
			return err
		}
	}
	sig := make(chan *dbus.Signal, 256)
	conn.Signal(sig)

	rx, tx := conn.Object(bluez, rxPath), conn.Object(bluez, txPath)
	if r.debug {
		log.Printf("verbunden, RX %s, TX %s", rxPath, txPath)
	}
	if err := call(rx, callTimeout, ifGattChar+".StartNotify").Err; err != nil {
		return fmt.Errorf("StartNotify: %w", err)
	}
	defer call(rx, callTimeout, ifGattChar+".StopNotify")
	onConnected(true)
	defer onConnected(false)

	var asm assembler
	watch := time.NewTicker(time.Second)
	defer watch.Stop()
	lastFrame := time.Now()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case cmd := <-cmds:
			opts := map[string]dbus.Variant{"type": dbus.MakeVariant("command")} // ohne Bestätigung
			if r.debug {
				log.Printf("TX %x", cmd)
			}
			if err := call(tx, callTimeout, ifGattChar+".WriteValue", cmd, opts).Err; err != nil {
				log.Printf("Befehl %x nicht gesendet: %v", cmd, err)
			}
		case s := <-sig:
			if s.Path == path { // Verbindungsstatus
				if len(s.Body) >= 2 {
					changed, _ := s.Body[1].(map[string]dbus.Variant)
					if c, ok := changed["Connected"]; ok && c.Value() == false {
						return errors.New("Verbindung abgerissen")
					}
				}
				continue
			}
			if s.Path != rxPath || len(s.Body) < 2 {
				continue
			}
			changed, _ := s.Body[1].(map[string]dbus.Variant)
			d, ok := changed["Value"].Value().([]byte)
			if !ok {
				continue
			}
			if r.debug {
				log.Printf("RX %x", d)
			}
			for _, f := range asm.push(d) {
				lastFrame = time.Now()
				onFrame(f)
			}
		case <-watch.C:
			if time.Since(lastFrame) > silenceTimeout {
				return fmt.Errorf("keine Daten mehr (%s ohne Bericht)", silenceTimeout)
			}
		}
	}
}
