# Changelog

## 1.0.2
- Fix: „Last aktiv“ sprang bei ausgeschalteter Last alle paar Sekunden zwischen `an` und `aus`. Ursache: Die Strommessung der DL24 rauscht im Leerlauf um einige Milliampere. „Last aktiv“ ist jetzt erst ab 50 mA `an`

## 1.0.1
- „Laufzeit“ in Stunden statt Sekunden – bei mehrstündigen Kapazitätstests besser lesbar. Entitäts-ID bleibt, der bisherige Verlauf wird von Home Assistant umgerechnet

## 1.0.0
- Erste Version: Spannung, Strom, Leistung, Kapazität, Energie, Temperatur, Laufzeit und „Last aktiv“ der Atorch DL24 per Bluetooth, als eigenes Gerät per MQTT-Discovery (REST-API als Fallback)
- Energiezähler „Energie gesamt“ (kWh) vom Add-on: genauer als der 10-Wh-Zähler der Last, übersteht Zurücksetzen an der Last und Neustarts – nutzbar im Energie-Dashboard
- Tasten zum Zurücksetzen von Energie, Kapazität, Laufzeit oder allem; die Gerätetasten +, −, Setup und OK sind vorhanden, aber standardmäßig deaktiviert
- Die DL24 wird automatisch gefunden (`DL24_BLE`); ist sie aus, sucht das Add-on einmal pro Minute und meldet die Sensoren als „nicht verfügbar“
