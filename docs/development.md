# Development

**The inverter is read-only.** The program must never write to it: only Modbus function 3 (read) is used, and `readonly_test.go` checks that.

```sh
make test    # go vet and tests
make demo    # simulated inverter, http://localhost:8080/
make dist    # packages for amd64, arm64 and armv7
```

`cmd/must-monitor` is only the entry point; the program is in `internal/monitor`:

| File | What it does |
| --- | --- |
| `cli.go` | Command line, start and stop |
| `app.go` | Wiring and the 5-second polling loop |
| `inverter.go`, `modbus.go`, `registers.go` | Serial port, protocol, register map |
| `derive.go`, `battery.go`, `outage.go` | Charge counter, runtime estimates, grid import, outage averages |
| `grid.go`, `telegram.go` | Outage detection, messages, delivery queue |
| `state.go`, `storage.go`, `summary.go`, `settings.go`, `backup.go`, `clock.go` | Live state, history, settings, backup, wrong-clock handling |
| `invsettings.go`, `faults.go`, `alerts.go` | Inverter settings (view only), fault journal, battery and charge alerts |
| `plan.go` | Planned outages from a Telegram channel |
| `web.go`, `auth.go`, `web/index.html` | HTTP API, password, dashboard (one file, no dependencies) |
| `system.go`, `devicebattery.go`, `files.go` | The computer itself, its battery, safe file writes |
| `demo.go` | Simulated inverter |

Pushing a `v*` tag makes GitHub Actions build binaries for amd64, arm64 and armv7 and attach them to a release.
