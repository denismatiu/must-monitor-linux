# must-monitor for Linux

Monitor a MUST inverter from a Linux computer over its USB cable. No vendor Wi-Fi dongle, no cloud: one binary with a web dashboard. It only reads from the inverter and never changes its settings.

![Dashboard](docs/dashboard.png)

- **Dashboard** on your home network: battery, load, PV, grid, charts for any period, outage log. Ukrainian and English.
- **Telegram** notifications when grid power goes out and comes back, about inverter faults and a low battery.
- **Planned outages** from your power company's public Telegram channel, with a warning in advance.
- **Inverter page**: active faults, a journal of past ones, and the inverter's settings next to the factory values.
- **History** for 30 days, stored locally (`-keep-days`, up to 90), with hourly backups.
- **Optional** password, HTTPS and access through your own domain.
- **Prometheus** metrics at `/metrics`.

| Inverter page | On a phone |
| --- | --- |
| <img src="docs/inverter.png" alt="Inverter page" width="560"> | <img src="docs/phone.png" alt="Dashboard on a phone" width="220"> |

## Try it without an inverter

```sh
make demo
```

Open http://localhost:8080/. The simulated grid goes off after 2 minutes, then toggles every 5 minutes. Demo data is temporary and is deleted on exit.

## Install

On the Linux machine (systemd, Go):

```sh
make build
sudo ./deploy/install.sh
```

The dashboard is at `http://ADDRESS:8080/`. Run the same again to update; data is kept.

## Supported inverters

HBP18 (HBP1800) is tested; PV18 / PV1800, PH1800, EP1800 are expected to work. Connection: Modbus RTU, 19200 8N1, slave 4, through a CH340, CP210x, PL2303 or FTDI adapter.

## Documentation

- [Installation](docs/install.md): service, options, moving from the phone, inverter not found
- [Using the dashboard](docs/usage.md): periods, inverter page, password
- [HTTPS, firewall and domain](docs/https.md): nginx, Cloudflare
- [HTTP API](docs/api.md)
- [Development](docs/development.md)

This is the Linux version of the Android app `must-monitor`, with the same dashboard, API and backup format.

## License

[Apache License 2.0](LICENSE)
