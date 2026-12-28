# HTTP API

Same as in the Android app: `/api/state`, `/api/history?since=TS`, `/api/events`, `/api/settings`, `/api/telegram/test`, `/api/telegram/detect`, `/api/raw`, `/api/backup`, `/api/restore`, `/metrics`. In addition, `/api/inverter` returns inverter settings and faults, and `/api/history?since=TS&until=TS&step=SECONDS` returns rows averaged over `step`, with totals and data holes for the period. POSTs need the header `X-Must-Monitor: 1`:

```sh
curl -H 'X-Must-Monitor: 1' -d batteryWh=3000 http://localhost:8080/api/settings
```

With a password set, requests need the login cookie; see [Password](usage.md#password-optional).
