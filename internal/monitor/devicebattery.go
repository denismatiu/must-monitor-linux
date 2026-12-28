package monitor

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DeviceBattery watches the battery of the computer running the app (a laptop; desktops have none).
// Optionally warns in Telegram when it is low and not charging.
type DeviceBattery struct {
	settings *Store[Settings]
	state    *State
	notify   func(string)
	dir      string // /sys/class/power_supply
	alerted  bool
}

func sysAttr(dir, name string) string {
	b, _ := os.ReadFile(filepath.Join(dir, name))
	return strings.TrimSpace(string(b))
}

// readDeviceBattery returns ok = false if the computer has no battery of its own.
func readDeviceBattery(root string) (percent float64, plugged, ok bool) {
	dirs, _ := filepath.Glob(filepath.Join(root, "*"))
	hasMains, online := false, false
	status := ""
	for _, d := range dirs {
		switch sysAttr(d, "type") {
		case "Mains", "USB":
			hasMains = true
			online = online || sysAttr(d, "online") == "1"
		case "Battery":
			// scope=Device is the battery of a wireless mouse, keyboard…
			if ok || sysAttr(d, "scope") == "Device" || sysAttr(d, "present") == "0" {
				continue
			}
			if p, err := strconv.ParseFloat(sysAttr(d, "capacity"), 64); err == nil {
				percent, ok = p, true
				status = sysAttr(d, "status")
			}
		}
	}
	plugged = online
	if !hasMains {
		plugged = status != "Discharging"
	}
	return
}

func (d *DeviceBattery) update() {
	percent, plugged, ok := readDeviceBattery(d.dir)
	d.state.Set(func(l *Live) {
		l.DeviceBattery, l.DeviceCharging = nil, false
		if ok {
			l.DeviceBattery, l.DeviceCharging = &percent, plugged
		}
	})
	if ok {
		d.check(percent, plugged)
	}
}

func (d *DeviceBattery) check(percent float64, plugged bool) {
	s := d.settings.Get()
	threshold := float64(s.PhoneLowPercent)
	if !d.alerted && !plugged && percent <= threshold {
		d.alerted = true
		if s.PhoneLowAlert {
			d.notify(fmt.Sprintf(s.msg(
				"🪫 Батарея пристрою з Must Monitor: %.0f%%, не заряджається.\nСкоро вимкнеться — моніторинг і сповіщення зупиняться.",
				"🪫 Must Monitor device battery: %.0f%%, not charging.\nIt will shut down soon — monitoring and notifications will stop."), percent))
		}
	} else if d.alerted && (plugged || percent >= threshold+5) {
		d.alerted = false
		if s.PhoneLowAlert && plugged {
			d.notify(fmt.Sprintf(s.msg("🔌 Пристрій з Must Monitor знову заряджається (%.0f%%)", "🔌 Must Monitor device is charging again (%.0f%%)"), percent))
		}
	}
}
