# Using the dashboard

## Choosing a period

As in Grafana: the period button opens exact from / to times and quick ranges; ◀ ▶ move by half a period, − zooms out. Drag across a chart with the mouse to zoom in, double-click to zoom out.

## Inverter page

**Inverter** at the top of the dashboard shows active faults and warnings, a journal of past ones, and the inverter's own settings next to the factory values. Everything is read-only: the program cannot change inverter settings. New faults are also sent to Telegram (Settings → Telegram).

The registers are not in the manual; they come from [esphome-must-inverter](https://github.com/vladyspavlov/esphome-must-inverter) and were checked against a 3024. Which bit means which fault has not been verified with a real fault.

## Outage schedule

Settings → Outage schedule: enter the public Telegram channel where your power company posts its schedules (`@name` or a `t.me/name` link) and your queue, e.g. `1.2`. The overview then shows planned outages for today and tomorrow and the time until the next one. Optional Telegram messages: about a new or changed schedule, and some time before each outage.

The channel is read through its web preview every 10 minutes; no bot or Telegram login is needed. It must be public and post schedules as text, one line per queue, under a date:

```
Години відсутності електроенергії 31.12.2026:
Підчерга 1.1 – 08:00-11:00; 17:00-20:00.
Підчерга 1.2 – вимкнень немає.
```

A post that lists all queues replaces the schedule for that day (hours that have passed are kept); a post with only a few of them adds hours. A schedule that cannot be read, such as a picture, is reported on the page and in Telegram, with a link. This was checked with one company's channel; others may use another format.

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
