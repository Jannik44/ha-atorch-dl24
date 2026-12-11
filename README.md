<div align="center">

# ⚡ Atorch DL24 for Home Assistant

**Voltage, current, power, capacity, energy and temperature of your Atorch DL24 electronic load – via Bluetooth, right in Home Assistant.**

![Version](https://img.shields.io/badge/version-1.0.2-blue)
![Architectures](https://img.shields.io/badge/arch-aarch64%20%7C%20amd64-informational)
![Go](https://img.shields.io/badge/Go-1.23-00ADD8?logo=go&logoColor=white)
![Bluetooth LE](https://img.shields.io/badge/Bluetooth-LE-0082FC?logo=bluetooth&logoColor=white)
![MQTT Discovery](https://img.shields.io/badge/MQTT-Discovery-660066?logo=mqtt&logoColor=white)

[![Add repository to Home Assistant](https://my.home-assistant.io/badges/supervisor_add_addon_repository.svg)](https://my.home-assistant.io/redirect/supervisor_add_addon_repository/?repository_url=https%3A%2F%2Fgithub.com%2FJannik44%2Fha-atorch-dl24)

</div>

---

## 📊 Sensors & buttons

One device per load. `<name>` is `dl24` by default, or the configured name (e.g. `werkstatt`).

| | Entity | ID | Unit |
|:-:|---|---|:-:|
| ⚡ | Voltage | `sensor.atorch_<name>_voltage` | V |
| 🔌 | Current | `sensor.atorch_<name>_current` | A |
| 💡 | Power | `sensor.atorch_<name>_power` | W |
| 🪫 | Capacity since last reset | `sensor.atorch_<name>_capacity` | Ah |
| 🔋 | Energy since last reset *(device counter, 10 Wh steps)* | `sensor.atorch_<name>_energy` | Wh |
| 📈 | Energy total *(counted by the add-on, never resets)* | `sensor.atorch_<name>_energy_total` | kWh |
| 🌡️ | Temperature | `sensor.atorch_<name>_temperature` | °C |
| ⏱️ | Runtime | `sensor.atorch_<name>_runtime` | h |
| 🟢 | Load active (`an` from 50 mA, otherwise `aus`) | `sensor.atorch_<name>_load` | |
| 🔆 | Backlight *(diagnostic)* | `sensor.atorch_<name>_backlight` | s |
| 🔄 | Reset energy / capacity / runtime / all | `button.atorch_<name>_reset_*` | |
| 🎛️ | Device keys + / − / Setup / OK *(disabled by default)* | `button.atorch_<name>_key_*` | |

## ✨ Features

- **No extra hardware or cloud** – talks to the DL24's built-in Bluetooth module directly through the host's BlueZ
- **Live** – the DL24 pushes a reading every second; the add-on sends it to HA every 2 s (configurable)
- **Capacity tests in HA** – voltage curve, Ah and Wh with history and long-term statistics
- **Accurate energy counter** – the add-on integrates every reading, finer than the device's 10 Wh steps and kept across resets and restarts
- **Reset buttons** – reset energy, capacity or runtime from Home Assistant
- **Finds the load automatically** and reconnects when it is switched on again
- **MQTT discovery** with REST API fallback
- **Small & fast** – a single static Go binary, no Python, no runtime dependencies

## 🚀 Installation

1. Click the button above **or** add it manually:
   *Settings → Add-ons → Add-on Store → ⋮ → Repositories* →
   enter `https://github.com/Jannik44/ha-atorch-dl24`
2. Select **Atorch DL24** in the store and install it
   *(the add-on is built on your HA device the first time – this takes a few minutes)*
3. Switch on the load and hit **Start**

> 💡 Set up the **Mosquitto broker** add-on and the **MQTT** integration – the add-on uses them automatically. Without MQTT there are sensors only, no buttons.

> ⚠️ The add-on needs a Bluetooth adapter **in the Home Assistant host** (built-in or USB). ESPHome or Shelly Bluetooth proxies can't be used by add-ons.

## ⚙️ Configuration

```yaml
loads:                  # empty = find every "DL24_BLE" automatically
  - mac: "00:00:00:C9:8D:3C"
    name: Werkstatt     # optional → sensor.atorch_werkstatt_*
interval: 2             # send interval in seconds
adapter: hci0           # Bluetooth adapter of the host
# optional, only for an external MQTT broker:
# mqtt_host: 192.168.0.10
# mqtt_port: 1883
# mqtt_user: user
# mqtt_password: secret
debug: false            # raw frames and commands in the log
```

## 🔧 How it works

```
┌────────────────────┐  D-Bus  ┌──────────┐   BLE   ┌─────────────────────┐
│      HA add-on     │ ──────► │  BlueZ   │ ──────► │     Atorch DL24     │
│    atorch_dl24     │ ◄────── │  (host)  │ ◄────── │      DL24_BLE       │
└─────────┬──────────┘         └──────────┘ FF 55 … └─────────────────────┘
          │ MQTT discovery / REST API
          ▼
┌────────────────────┐
│   Home Assistant   │
└────────────────────┘
```

The add-on connects, subscribes to characteristic `ffe1` and receives a 36-byte report (`FF 55 01 02 …`) every second.
Button presses are sent as 10-byte commands (`FF 55 11 02 <cmd> …`) to `ffe2`; the load's reply ends up in the log.
If the load is switched off, its sensors become *unavailable* after 30 s and the add-on looks for it again every minute.

## 🧩 Quirks

| | |
|---|---|
| Checksum | Some DL24 always send the same checksum byte – the add-on doesn't enforce it |
| Runtime | The tested DL24 only reports full hours (minutes and seconds are always 0) |
| Voltage | Only 0.1 V resolution over Bluetooth |
| Idle current | With the load off, the current reading jitters by a few mA (up to 32 mA seen) – "load active" ignores anything below 50 mA |
| One connection | While the add-on is connected, the phone app can't connect – stop the add-on to use the app |

## 🩺 Troubleshooting

| Log message | Cause |
|---|---|
| `Bluetooth-Adapter hci0 nicht gefunden` | No Bluetooth adapter in the host, or a different name – check *Settings → System → Hardware* |
| `Keine DL24 gefunden` / `nicht gefunden` | Load switched off, out of range or connected to the phone app |
| `Verbindung fehlgeschlagen` | Weak signal – move the adapter closer or use a USB adapter on an extension cable |
| `Kein MQTT verfügbar … Service not enabled` | Mosquitto runs but isn't registered with the Supervisor – restart the **Mosquitto broker** app |

## 🛠️ Development

Read the load once on any Linux machine with BlueZ (without Home Assistant):

```bash
cd atorch_dl24/app && go run . -once -options /dev/null
```

Without a load in reach: `-simulate` generates a simulated 5 A discharge (the buttons work on it, too).
Useful flags: `-mac`, `-adapter hci1`, `-interval`, `-json`, `-debug`, `-state`.

Protocol based on [syssi/esphome-atorch-dl24](https://github.com/syssi/esphome-atorch-dl24).

More details (German): [atorch_dl24/DOCS.md](atorch_dl24/DOCS.md)

## 📄 License

[PolyForm Noncommercial 1.0.0](LICENSE) – free for private and other non-commercial use. Commercial use (e.g. selling it, or using it in a commercial product or service) requires my written permission – please [open an issue](https://github.com/Jannik44/ha-atorch-dl24/issues) to ask.
