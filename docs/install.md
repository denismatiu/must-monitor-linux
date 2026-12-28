# Installation

## Service

You need systemd. Build on the machine itself (`make build`; Go version in `go.mod`), or make a package elsewhere, copy it over and unpack:

```sh
make dist ARCHS=amd64   # arm64 or arm for Raspberry Pi; the result is in dist/
```

Then, on the Linux machine:

```sh
sudo ./deploy/install.sh   # in an unpacked package: sudo ./install.sh
```

It creates the `must-monitor` user, installs the binary, the service and a udev rule, and starts the service at every boot. Run it again to update; data is kept.

```sh
systemctl status must-monitor
journalctl -u must-monitor -f
```

To run it without installing, your user needs access to the serial port: `sudo usermod -aG dialout $USER` (`uucp` on Arch), then log in again.

## Options

Put extra options in `/etc/default/must-monitor`, then `sudo systemctl restart must-monitor`:

```sh
MUST_MONITOR_ARGS="-port /dev/ttyUSB1 -listen :8090"
```

| Option | Meaning |
| --- | --- |
| `-port` | Serial port. By default the USB adapter is found by its chip (CH340, CP210x, PL2303, FTDI). If you have several such devices (an Arduino, a Zigbee stick…), set it: otherwise they are tried in turn. A stable name is in `/dev/serial/by-path/`. |
| `-listen` | Dashboard address, default `:8080`. `127.0.0.1:8080` makes it available on this computer only. |
| `-data` | Data directory, default `/var/lib/must-monitor` for the service, `~/.local/state/must-monitor` otherwise. |
| `-backup-dir` | Hourly backup directory, default `backup` in the data directory. The service can write only to its data directory, so another place needs `ReadWritePaths=` in `systemctl edit must-monitor`. |
| `-keep-days` | How many days of history to keep, 1–90, default 30. |
| `-host` | Domain names the dashboard may be opened by, comma-separated. See [HTTPS and domain](https.md). |
| `-demo` | Simulated inverter. |

## Moving from the phone

1. On the phone's dashboard: Settings → Backup → **Download backup**.
2. On the new dashboard: Settings → Backup → **Restore from file…**.

Settings (including Telegram), the charge counter, history and outages are carried over. Afterwards turn off notifications on the phone, or you will get them twice if both keep running.

## If the inverter is not found

- `ls /dev/ttyUSB*` shows nothing, and `dmesg` mentions `brltty`: on Ubuntu and Debian this Braille display service takes over CH340 cables. If you don't use a Braille display: `sudo apt remove brltty`, then replug the cable.
- `Permission denied`: see the group note above.
- `timeout: got 0 of 155 bytes`: the port opens but nothing answers. Check that it is the inverter's cable (`-port`).
- To explore registers: `http://localhost:8080/api/raw?addr=25201&count=10`.

## Good to know

- **Sleep.** Monitoring stops while the computer is suspended. Disable automatic sleep: `sudo systemctl mask sleep.target suspend.target`.
- **Power.** Power the computer and the router from the inverter output, so they keep working during outages.
- **No login by default.** Anyone on your network can open the dashboard and change settings, unless you set a password. Keep it on a trusted LAN or behind a VPN. If a firewall is on, open the port, e.g. `sudo ufw allow from 192.168.0.0/16 to any port 8080 proto tcp`.
- **Backups contain the Telegram bot token** in plain text. Don't share them.
- **Laptop battery.** On a laptop its own battery is shown in the header, with an optional low-battery alert. In the API this is still called `phone…` / `deviceBattery`, for compatibility with the Android app.
