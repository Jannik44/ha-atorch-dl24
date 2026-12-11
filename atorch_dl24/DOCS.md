# Atorch DL24

Liest die elektronische Last **Atorch DL24** (Bluetooth-Name `DL24_BLE`) über den Bluetooth-Adapter des Home-Assistant-Hosts aus und stellt sie als eigenes Gerät bereit. Ideal für Kapazitätstests von Akkus: Verlauf von Spannung, Strom und entnommener Kapazität direkt in Home Assistant.

## Entitäten

| Entität | Einheit |
|---|---|
| `sensor.atorch_<name>_voltage` – Spannung (Auflösung 0,1 V) | V |
| `sensor.atorch_<name>_current` – Strom | A |
| `sensor.atorch_<name>_power` – Leistung (Spannung × Strom) | W |
| `sensor.atorch_<name>_capacity` – Kapazität seit dem letzten Zurücksetzen | Ah |
| `sensor.atorch_<name>_energy` – Energie seit dem letzten Zurücksetzen (Zähler der Last, 10-Wh-Schritte) | Wh |
| `sensor.atorch_<name>_energy_total` – Energie gesamt (vom Add-on gezählt, siehe unten) | kWh |
| `sensor.atorch_<name>_temperature` – Temperatur des Kühlkörpers | °C |
| `sensor.atorch_<name>_runtime` – Laufzeit (siehe Eigenheiten) | h |
| `sensor.atorch_<name>_load` – Last aktiv (`an` ab 50 mA, sonst `aus`) | |
| `sensor.atorch_<name>_backlight` – Displaybeleuchtung (Diagnose) | s |
| `button.atorch_<name>_reset_energy` – Energie zurücksetzen | |
| `button.atorch_<name>_reset_capacity` – Kapazität zurücksetzen | |
| `button.atorch_<name>_reset_runtime` – Laufzeit zurücksetzen | |
| `button.atorch_<name>_reset_all` – Alle Zähler zurücksetzen | |
| `button.atorch_<name>_key_plus` / `_key_minus` / `_key_setup` / `_key_enter` – Gerätetasten (standardmäßig deaktiviert) | |

`<name>` ist `dl24`, wenn kein Name eingestellt ist (also z. B. `sensor.atorch_dl24_voltage`). Bei mehreren Lasten ohne Namen bekommen alle weiteren das Ende der MAC angehängt (`dl24_8d3c`). Mit Namen („Werkstatt“) wird daraus `sensor.atorch_werkstatt_voltage`.

## Einrichtung

1. Repository hinzufügen, **Atorch DL24** installieren und starten. Ohne weitere Einstellungen sucht das Add-on alle `DL24_BLE` in Reichweite.
2. Die Last einschalten. Das Gerät erscheint unter *Einstellungen → Geräte & Dienste → MQTT* als **Atorch DL24**.

### Optionen

```yaml
loads:                        # leer = automatisch suchen
  - mac: "00:00:00:C9:8D:3C"
    name: Werkstatt           # optional → sensor.atorch_werkstatt_*
interval: 2                   # Sendeintervall in Sekunden (1–60)
adapter: hci0                 # Bluetooth-Adapter des Hosts
# nur für einen externen MQTT-Broker:
# mqtt_host: 192.168.0.10
# mqtt_port: 1883
# mqtt_user: benutzer
# mqtt_password: geheim
debug: false                  # Rohdaten und Befehle ins Log
```

Die automatische Suche läuft nur beim Start. Ist die Last dann aus, wartet das Add-on und sucht jede Minute neu. Mit fester MAC startet das Add-on sofort und verbindet sich, sobald die Last eingeschaltet wird.

## Voraussetzungen

- Ein Bluetooth-Adapter **im Home-Assistant-Host** (eingebaut oder USB). Bluetooth-Proxys (ESPHome, Shelly) kann ein Add-on nicht nutzen.
- Die DL24 erlaubt nur **eine** Bluetooth-Verbindung. Solange das Add-on verbunden ist, kann sich die Handy-App nicht verbinden – für die App das Add-on kurz stoppen.
- Reichweite: Das eingebaute Modul ist schwach. Unter etwa −85 dBm wird die Verbindung unzuverlässig, dann hilft ein USB-Adapter an einem Verlängerungskabel.

## Betrieb

- Die DL24 sendet jede Sekunde ungefragt einen Bericht. Das Add-on hält die Verbindung und sendet alle `interval` Sekunden den neuesten Wert an Home Assistant.
- Reißt die Verbindung ab oder wird die Last ausgeschaltet, verbindet sich das Add-on neu: alle 5 s, bzw. jede Minute, wenn die Last gar nicht mehr gefunden wird. Gleiche Fehlermeldungen stehen höchstens alle 10 Minuten im Log.
- Nach 30 Sekunden ohne Bericht (bzw. 3 Intervallen) werden die Sensoren als „nicht verfügbar“ markiert.

## Wie die Werte nach Home Assistant kommen

- **MQTT (empfohlen):** Ist das Mosquitto-Add-on mit der MQTT-Integration eingerichtet, wird es automatisch genutzt. Die Last erscheint per MQTT-Discovery als Gerät mit Sensoren und Tasten.
- **Wenn MQTT fehlt:** Meldet der Supervisor beim Start keinen MQTT-Dienst (`Service not enabled`), fragt das Add-on 2 Minuten lang erneut. Danach nutzt es die REST-API und prüft alle 5 Minuten, ob MQTT verfügbar geworden ist. Läuft Mosquitto, ist aber nicht beim Supervisor angemeldet, hilft ein Neustart der Mosquitto-App.
- **Ohne MQTT:** Nur Sensoren über die REST-API, ohne eindeutige ID und **ohne Tasten**.

## Energie gesamt

Die Last zählt die Energie nur in 10-Wh-Schritten und setzt den Zähler beim Zurücksetzen auf 0. Das Add-on rechnet deshalb selbst Spannung × Strom über die Zeit auf (mit jedem Bericht, also jede Sekunde) und speichert den Stand jede Minute und beim Beenden in `/data/counters.json`. Der Zähler läuft nur weiter, setzt sich nie zurück und eignet sich für das Energie-Dashboard (z. B. als *Einzelnes Gerät*). Lücken über 30 s, etwa wenn die Last aus ist, werden nicht geschätzt.

## Tasten

Die Tasten senden Befehle an die Last, die auch die Handy-App kennt:

| Taste | Befehl |
|---|---|
| Energie zurücksetzen | `FF 55 11 02 01 00 00 00 00 50` |
| Kapazität zurücksetzen | `FF 55 11 02 02 00 00 00 00 51` |
| Laufzeit zurücksetzen | `FF 55 11 02 03 00 00 00 00 52` |
| Alle Zähler zurücksetzen | `FF 55 11 02 05 00 00 00 00 5C` |
| Taste + / − | Befehl `0x11` / `0x12` |
| Taste Setup / OK | Befehl `0x31` / `0x32` |

Die Gerätetasten bedienen das Display wie von Hand. Je nach Bildschirm ändern sie den Sollstrom oder schalten die Last ein und aus. Sie sind deshalb standardmäßig deaktiviert und lassen sich unter *Gerät → Konfiguration* einschalten. Die Antwort der Last („Befehl ausgeführt“ / „nicht unterstützt“) steht im Log.

Einen Befehl zum direkten Setzen des Stroms oder zum Ein- und Ausschalten kennt das Protokoll nicht.

## Protokoll

- Dienst `FFE0`, Berichte als Benachrichtigung auf `FFE1`, Befehle ohne Bestätigung an `FFE2`.
- Bericht (36 Byte, jede Sekunde): `FF 55 01 02`, dann big-endian: Spannung 3 Byte × 0,1 V, Strom 3 Byte × 1 mA, Kapazität 3 Byte × 0,01 Ah, Energie 4 Byte × 10 Wh, Temperatur `[24..25]` °C, Laufzeit `[26..27]` h, `[28]` min, `[29]` s, Displaybeleuchtung `[30]` s, Prüfsumme `[35]`.
- Prüfsumme: Summe der Bytes ab `[2]` bis vor die Prüfsumme, XOR `0x44`.
- Befehl (10 Byte): `FF 55 11 02 <Befehl> <Wert 4 Byte> <Prüfsumme>`, Antwort (8 Byte): `FF 55 02 01 <01 ok | 02 fehlgeschlagen | 03 nicht unterstützt> 00 00 <Prüfsumme>`.
- Ein Bericht kann bei kleiner MTU auf mehrere Benachrichtigungen verteilt sein. Das Add-on setzt die Rahmen am Kopf `FF 55` wieder zusammen.

Grundlage: [syssi/esphome-atorch-dl24](https://github.com/syssi/esphome-atorch-dl24).

## Bekannte Eigenheiten der Hardware

- **Prüfsumme:** Manche DL24 senden immer dasselbe Prüfsummenbyte (bei der getesteten Last `0x23`). Das Add-on prüft sie deshalb nicht. Eine Abweichung steht einmal pro Start im Log.
- **Laufzeit nur in vollen Stunden:** Die getestete DL24 meldet in den Minuten- und Sekundenfeldern immer 0. Die Laufzeit springt dann stündlich (0 h → 1 h → 2 h …). Bei Geräten, die Minuten und Sekunden senden, ist sie genauer (Anzeige auf 0,01 h).
- **Strom im Leerlauf:** Auch bei ausgeschalteter Last meldet die DL24 ein paar Milliampere (beobachtet bis 32 mA). „Last aktiv“ wird deshalb erst ab 50 mA `an`; Entladungen mit weniger Strom gelten als `aus`. Der Sensor „Strom“ zeigt den Wert unverändert.
- **Spannung:** nur 0,1 V Auflösung über Bluetooth, auch wenn das Display mehr Stellen zeigt.
- **Energie:** 10-Wh-Schritte, für kurze Tests deshalb besser „Energie gesamt“ oder die Kapazität nehmen.
- **`DL24_SPP`:** Die Last meldet sich zusätzlich als klassisches Bluetooth-Gerät. Das Add-on nutzt nur die BLE-Seite `DL24_BLE`.
- **Verwandte Geräte:** DL24P, DL24M und andere Atorch-Lasten mit Gerätetyp `0x02` sollten genauso funktionieren, getestet ist nur die DL24. Messgeräte für AC (`0x01`) und USB (`0x03`) werden nicht unterstützt.

## Entwicklung

```bash
cd atorch_dl24/app
go run . -once -options /dev/null          # einen Bericht lesen und ausgeben
go run . -simulate -options opts.json      # ohne Gerät, mit eigenem MQTT-Broker in opts.json
```

Weitere Schalter: `-mac`, `-adapter`, `-interval`, `-json`, `-debug`, `-state`.
