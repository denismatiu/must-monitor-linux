package monitor

import (
	"fmt"
	"math"
)

const (
	lowConfirmPolls  = 3
	voltConfirmPolls = 12 // a minute: the voltage sags for a moment when a big load starts
	// A LiFePO4 cell under 3.0 V is nearly empty, whatever the energy counter says (it is wrong if
	// the capacity in the settings is).
	emptyVolts = 3.0 * batteryCells

	floatIdleWatts   = 100 // a full battery takes almost nothing
	floatRepeatMs    = 24 * 3600_000
	floatRecheckMs   = 3600_000
	floatGraceMs     = 60_000
	defaultLowPct    = 30
	defaultCritPct   = 15
	defaultFloatHour = 3
)

// LowBatteryWatcher warns when the inverter's battery runs low during an outage: once at each of two levels.
type LowBatteryWatcher struct {
	settings *Store[Settings]
	persist  *Store[Persisted]
	notify   func(string)

	pending, voltPolls int
}

func (w *LowBatteryWatcher) setLevel(n int) {
	if w.persist.Get().LowLevel != n {
		w.persist.Update(func(p *Persisted) { p.LowLevel = n })
	}
}

func (w *LowBatteryWatcher) update(v Values, gridOn *bool) {
	s := w.settings.Get()
	if gridOn == nil || *gridOn {
		w.pending, w.voltPolls = 0, 0
		if gridOn != nil {
			w.setLevel(0)
		}
		return
	}
	charge, ok := v.num("must_battery_charge_power_watts")
	if !s.BatteryLowAlert || !ok || charge > -10 {
		w.pending, w.voltPolls = 0, 0
		return
	}
	soc := v.numOr("must_battery_soc_percent", 100)
	volts := v.numOr("must_battery_voltage_volts", math.Inf(1))
	if volts <= emptyVolts {
		w.voltPolls++
	} else {
		w.voltPolls = 0
	}
	byVolts := w.voltPolls >= voltConfirmPolls && soc > float64(s.BatteryCriticalPercent)
	want := 0
	switch {
	case byVolts || soc <= float64(s.BatteryCriticalPercent):
		want = 2
	case soc <= float64(s.BatteryLowPercent):
		want = 1
	}
	level := w.persist.Get().LowLevel
	if want <= level {
		w.pending = 0
		if want == 0 && soc > float64(s.BatteryLowPercent)+5 && volts > emptyVolts+0.8 { // recharged by the sun
			w.setLevel(0)
		}
		return
	}
	if w.pending++; w.pending < lowConfirmPolls && !byVolts {
		return
	}
	w.pending = 0
	w.setLevel(want)
	w.notify(lowBatteryMessage(s, v, want, byVolts))
}

func lowBatteryMessage(s Settings, v Values, level int, byVolts bool) string {
	soc := v.numOr("must_battery_soc_percent", 0)
	m := s.msg("🪫 Батарея сідає: ~%.0f%%", "🪫 Battery is getting low: ~%.0f%%")
	if level == 2 {
		m = s.msg("🚨 Батарея майже розряджена: ~%.0f%%", "🚨 Battery is almost empty: ~%.0f%%")
	}
	if byVolts {
		m = s.msg("🚨 Батарея майже розряджена: напруга дуже низька, хоча лічильник показує ~%.0f%%",
			"🚨 Battery is almost empty: the voltage is very low, although the counter says ~%.0f%%")
	}
	out := fmt.Sprintf(m, soc)
	if x, ok := v.num("must_battery_voltage_volts"); ok {
		out += fmt.Sprintf(" · %.1f V", x)
	}
	if x, ok := v.num("must_battery_runtime_seconds"); ok && !byVolts {
		out += s.msg("\n⏳ Вистачить приблизно на ", "\n⏳ Estimated runtime: ") + fmtDuration(s, int64(x*1000))
	}
	if x, ok := v.num("must_load_power_watts"); ok {
		out += fmt.Sprintf(s.msg("\n⚡ Навантаження %.0f W", "\n⚡ Load %.0f W"), x)
	}
	return out
}

// FloatWatcher (optional) warns when a full battery is held at the bulk voltage for hours instead of
// being switched to the lower float voltage. It only reads the inverter's settings to know both.
type FloatWatcher struct {
	settings *Store[Settings]
	persist  *Store[Persisted]
	inverter *InverterSettings
	notify   func(string)
	now      func() int64

	bulk, float         float64
	checked             int64
	since, last, highAt int64
}

func (w *FloatWatcher) update(v Values, gridOn *bool) {
	s, now := w.settings.Get(), w.now()
	volts, ok := v.num("must_battery_voltage_volts")
	charge, ok2 := v.num("must_battery_charge_power_watts")
	if !s.FloatAlert || !ok || !ok2 || gridOn == nil || !*gridOn {
		w.since = 0
		return
	}
	if w.checked == 0 || now-w.checked > floatRecheckMs || now < w.checked {
		w.checked = now
		if regs, _, err := w.inverter.get(); err == "" {
			w.bulk, w.float = float64(regs[10104])/10, float64(regs[10103])/10
		}
	}
	if w.float < 10 || w.bulk-w.float < 0.3 {
		w.since = 0 // unknown, or the same voltage: nothing to tell apart
		return
	}
	if now-w.last > gridGapMs {
		w.since = 0 // not observed for a while
	}
	w.last = now
	if volts > (w.bulk+w.float)/2 && math.Abs(charge) < floatIdleWatts {
		w.highAt = now
		if w.since == 0 {
			w.since = now
		}
	} else if now-w.highAt > floatGraceMs {
		w.since = 0
	}
	if w.since == 0 || now-w.since < int64(s.FloatAlertHours)*3600_000 || now-w.persist.Get().FloatAlertAt < floatRepeatMs {
		return
	}
	w.persist.Update(func(p *Persisted) { p.FloatAlertAt = now })
	w.notify(fmt.Sprintf(s.msg(
		"🔋 Батарея повна, але вже %s стоїть під напругою %.1f V.\nІнвертор не перейшов у підтримання (%.1f V). Для LiFePO4 це пришвидшує старіння: перевірте програми 17 і 18 на інверторі.",
		"🔋 The battery is full, but for %s it has been held at %.1f V.\nThe inverter did not switch to float (%.1f V). This ages LiFePO4 faster: check programs 17 and 18 on the inverter."),
		fmtDuration(s, now-w.since), volts, w.float))
}

const (
	hotCelsius      = 90.0
	veryHotCelsius  = 97.0
	cooledCelsius   = 80.0
	hotConfirmPolls = 3
	hotRepeatMs     = 30 * 60_000
)

// HotCpuWatcher warns when the processor of the computer running the program overheats: at each of
// two levels, again while it stays hot, and when it has cooled down.
type HotCpuWatcher struct {
	settings *Store[Settings]
	notify   func(string)

	pending, level int
	sentAt         int64
}

// update is called every iteration, whether or not the inverter answers.
func (w *HotCpuWatcher) update(temp *float64, uptime int64) {
	s := w.settings.Get()
	if temp == nil || !s.CpuHotAlert {
		w.pending, w.level = 0, 0
		return
	}
	want := 0
	switch {
	case *temp >= veryHotCelsius:
		want = 2
	case *temp >= hotCelsius:
		want = 1
	}
	if w.level > 0 && *temp < cooledCelsius {
		w.pending, w.level = 0, 0
		w.notify(fmt.Sprintf(s.msg("✅ Процесор комп'ютера з моніторингом охолов: %.0f °C", "✅ The monitoring computer's processor has cooled down: %.0f °C"), *temp))
		return
	}
	if want == 0 || (want <= w.level && uptime-w.sentAt < hotRepeatMs) {
		w.pending = 0
		return
	}
	if w.pending++; w.pending < hotConfirmPolls {
		return
	}
	w.pending, w.level, w.sentAt = 0, max(w.level, want), uptime
	m := s.msg("🌡 Процесор комп'ютера з моніторингом перегрівається: %.0f °C", "🌡 The monitoring computer's processor is overheating: %.0f °C")
	if want == 2 {
		m = s.msg("🔥 Процесор комп'ютера з моніторингом критично гарячий: %.0f °C. Комп'ютер може вимкнутися, і сповіщень не буде.",
			"🔥 The monitoring computer's processor is critically hot: %.0f °C. The computer may switch off, and notifications will stop.")
	}
	w.notify(fmt.Sprintf(m, *temp))
}
