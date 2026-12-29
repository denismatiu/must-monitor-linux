# Using the dashboard

## Choosing a period

As in Grafana: the period button opens exact from / to times and quick ranges; ◀ ▶ move by half a period, − zooms out. Drag across a chart with the mouse to zoom in, double-click to zoom out.

## Inverter page

**Inverter** at the top of the dashboard shows active faults and warnings, a journal of past ones, and the inverter's own settings next to the factory values. Everything is read-only: the program cannot change inverter settings. New faults are also sent to Telegram (Settings → Telegram).

The registers are not in the manual; they come from [esphome-must-inverter](https://github.com/vladyspavlov/esphome-must-inverter) and were checked against a 3024. Which bit means which fault has not been verified with a real fault.

## This computer

Settings → This computer shows CPU load and temperature, memory and disk of the computer running the program (`/api/system`).

Telegram gets a message when the processor reaches 90 °C and 97 °C, every 30 minutes while it stays hot, and when it cools below 80 °C (Settings → Telegram).

Optional: switch the computer off at 100 °C, for an old laptop without a working fan. As root, in the `deploy` directory:

```sh
install -m 755 overheat-guard.sh /usr/local/sbin/overheat-guard
install -m 644 overheat-guard.service /etc/systemd/system/ && systemctl daemon-reload && systemctl enable --now overheat-guard
```

## Password (optional)

Settings → Access. It can protect only the settings (anyone on the network may still view) or the whole site; `/metrics` and the API are covered too. A login lasts 90 days per browser. Without [HTTPS](https.md) the password travels over the network in plain text, so use one you don't use elsewhere.

Forgotten password: `sudo rm /var/lib/must-monitor/auth.json && sudo systemctl restart must-monitor`.

## Appearance

Settings → Appearance: the theme is shared by all browsers, **Effects** are set per device. "Auto" turns off blur and animations on slow computers and old browsers.
