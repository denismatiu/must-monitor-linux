// must-monitor watches a MUST inverter over USB and serves a web dashboard, Telegram notifications
// and Prometheus metrics. See README.md.
package main

import "must-monitor-linux/internal/monitor"

var version = "dev" // set by -ldflags "-X main.version=…"

func main() { monitor.Main(version) }
