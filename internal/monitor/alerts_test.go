package monitor

import (
	"strings"
	"testing"
	"time"
)

func TestLowBattery(t *testing.T) {
	settings, _ := openStore("", defaultSettings())
	settings.Update(func(s *Settings) { s.TgLang = "en" })
	persist, _ := openStore("", Persisted{})
	var msgs []string
	w := &LowBatteryWatcher{settings: settings, persist: persist, notify: func(m string) { msgs = append(msgs, m) }}
	on, off := true, false
	poll := func(n int, soc, volts, charge float64, grid *bool) {
		for range n {
			w.update(Values{"must_battery_soc_percent": soc, "must_battery_voltage_volts": volts, "must_battery_charge_power_watts": charge,
				"must_battery_runtime_seconds": 4800, "must_load_power_watts": 400}, grid)
		}
	}
	want := func(step string, n int, part string) {
		t.Helper()
		if len(msgs) != n || (part != "" && !strings.Contains(msgs[n-1], part)) {
			t.Fatalf("%s: %q", step, msgs)
		}
	}
	poll(9, 25, 26, -400, &on)
	poll(9, 25, 26, -400, nil)
	poll(9, 31, 26, -400, &off)
	poll(9, 25, 26, 300, &off) // the sun is charging it
	poll(2, 29, 26, -400, &off)
	want("nothing yet", 0, "")
	poll(9, 29, 26, -400, &off)
	want("low", 1, "getting low: ~29% · 26.0 V\n⏳ Estimated runtime: 1 h 20 min\n⚡ Load 400 W")
	w = &LowBatteryWatcher{settings: settings, persist: persist, notify: w.notify} // restart
	poll(9, 28, 26, -400, &off)
	want("once", 1, "")
	poll(9, 15, 25, -400, &off)
	want("critical", 2, "almost empty: ~15%")
	poll(9, 16, 25, -400, &off)
	want("critical once", 2, "")
	poll(1, 16, 26, 500, &on)
	poll(3, 16, 25, -400, &off) // the next outage starts with a low battery
	want("next outage", 3, "getting low")
	poll(1, 50, 26, 500, &on)
	poll(11, 50, 23.9, -400, &off)
	want("a short sag", 3, "")
	poll(2, 50, 23.9, -400, &off)
	want("voltage", 4, "although the counter says ~50%")
	poll(20, 50, 23.9, -400, &off)
	want("voltage once", 4, "")
	poll(1, 50, 26, 0, &on)
	settings.Update(func(s *Settings) { s.BatteryLowAlert = false })
	poll(20, 10, 23, -400, &off)
	want("off", 4, "")
}

func TestFloatWatcher(t *testing.T) {
	a := newTestApp(t)
	if err := a.pollOnce(0); err != nil { // opens the port; bulk 28.2, float 27.0
		t.Fatal(err)
	}
	now, msgs := int64(1_000_000_000_000), []string(nil)
	w := &FloatWatcher{settings: a.settings, persist: a.persist, inverter: a.invSettings, notify: func(m string) { msgs = append(msgs, m) }, now: func() int64 { return now }}
	on, off := true, false
	run := func(d time.Duration, volts, charge float64, grid *bool) {
		for range d / (30 * time.Second) {
			now += 30_000
			w.update(Values{"must_battery_voltage_volts": volts, "must_battery_charge_power_watts": charge}, grid)
		}
	}
	run(5*time.Hour, 28.2, 3, &on)
	if len(msgs) != 0 {
		t.Fatal("must be off by default")
	}
	a.settings.Update(func(s *Settings) { s.FloatAlert = true })
	run(5*time.Hour, 28.2, 900, &on) // still charging
	run(5*time.Hour, 27.0, 3, &on)   // float
	run(5*time.Hour, 28.2, 3, &off)
	run(2*time.Hour, 28.2, 3, &on)
	now += 10 * 60_000 // not observed
	run(2*time.Hour, 28.2, 3, &on)
	run(30*time.Second, 27.5, 3, &on) // one odd reading
	if len(msgs) != 0 {
		t.Fatalf("too early: %q", msgs)
	}
	run(65*time.Minute, 28.2, 3, &on)
	if len(msgs) != 1 || !strings.Contains(msgs[0], "3 год 0 хв стоїть під напругою 28.2 V") || !strings.Contains(msgs[0], "(27.0 V)") {
		t.Fatalf("alert: %q", msgs)
	}
	run(20*time.Hour, 28.2, 3, &on)
	if len(msgs) != 1 {
		t.Fatalf("at most once a day: %q", msgs)
	}
	a.settings.Update(func(s *Settings) { s.TgLang = "en" })
	run(5*time.Hour, 28.2, 3, &on)
	if len(msgs) != 2 || strings.Contains(msgs[1], "%!") {
		t.Fatalf("next day: %q", msgs)
	}
}

func TestAlertSettings(t *testing.T) {
	a := newTestApp(t)
	for body, code := range map[string]int{
		"batteryLowPercent=40&batteryCriticalPercent=20": 200, "batteryLowPercent=20&batteryCriticalPercent=20": 400,
		"batteryCriticalPercent=95": 400, "batteryLowPercent=x": 400, "floatAlertHours=0": 400, "floatAlertHours=6&floatAlert=1": 200,
	} {
		if c, j := call(t, a, "POST", "/api/settings", body); c != code {
			t.Errorf("%s: %d %v", body, c, j)
		}
	}
	if s := a.settings.Get(); s.BatteryLowPercent != 40 || s.BatteryCriticalPercent != 20 || !s.FloatAlert || s.FloatAlertHours != 6 {
		t.Errorf("%+v", s)
	}
}

func TestHotCpu(t *testing.T) {
	settings, _ := openStore("", defaultSettings())
	settings.Update(func(s *Settings) { s.TgLang = "en" })
	var msgs []string
	w := &HotCpuWatcher{settings: settings, notify: func(m string) { msgs = append(msgs, m) }}
	up := int64(0)
	poll := func(n int, temp float64) {
		for range n {
			up += 5000
			w.update(&temp, up)
		}
	}
	want := func(step string, n int, part string) {
		t.Helper()
		if len(msgs) != n || (part != "" && !strings.Contains(msgs[n-1], part)) {
			t.Fatalf("%s: %q", step, msgs)
		}
	}
	poll(20, 89.9)
	poll(2, 95)
	poll(1, 88)
	poll(2, 95)
	w.update(nil, up)
	want("a short peak", 0, "")
	poll(3, 90)
	want("hot", 1, "overheating: 90 °C")
	poll(100, 95)
	poll(10, 85)
	poll(10, 92)
	want("once", 1, "")
	poll(3, 97)
	want("very hot", 2, "critically hot: 97 °C")
	poll(10, 91)
	want("no step back", 2, "")
	poll(360, 91)
	want("reminder", 3, "overheating: 91 °C")
	poll(10, 79)
	want("cooled", 4, "cooled down: 79 °C")
	poll(3, 91)
	want("again", 5, "overheating")
	settings.Update(func(s *Settings) { s.CpuHotAlert = false })
	poll(500, 99)
	want("off", 5, "")
}
