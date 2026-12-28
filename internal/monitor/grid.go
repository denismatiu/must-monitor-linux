package monitor

import (
	"fmt"
	"strings"
	"time"
)

const (
	gridOnVolts      = 170.0
	gridOffVolts     = 150.0
	gridConfirmPolls = 3
	// gridGapMs: after a longer pause in observations we don't know when a change really happened.
	gridGapMs      = 2 * 60_000
	offlineAlertMs = 3 * 60_000
)

// GridChange describes a confirmed transition.
type GridChange struct {
	On        bool
	At        int64
	PrevSince int64
	// UnseenSince > 0 if the grid was not observed between that time and the change
	UnseenSince int64
	Values      Values
}

// GridWatcher tracks whether the grid is present. Uses hysteresis and requires several consecutive
// polls to confirm a change, so voltage dips don't produce spam.
type GridWatcher struct {
	state    *State
	persist  *Store[Persisted]
	onChange func(GridChange)
	// onStartedOff: the very first observation found the grid already off
	onStartedOff func(at int64)
	now          func() int64

	pending       int
	pendingSince  int64
	lastSeen      int64
	lastSeenSaved int64
	gapFrom       int64
}

func newGridWatcher(st *State, p *Store[Persisted], now func() int64, onChange func(GridChange)) *GridWatcher {
	saved := p.Get()
	st.Set(func(l *Live) { l.GridOn, l.GridSince = saved.GridOn, saved.GridSince })
	return &GridWatcher{state: st, persist: p, onChange: onChange, now: now,
		lastSeen: saved.GridLastSeen, lastSeenSaved: saved.GridLastSeen}
}

// update is called after each successful poll.
func (g *GridWatcher) update(v Values) {
	volts, ok := v.num("must_grid_voltage_volts")
	if !ok {
		return
	}
	now := g.now()
	if g.lastSeen > 0 && now-g.lastSeen > gridGapMs {
		g.gapFrom = g.lastSeen
	}
	g.lastSeen = now
	if now-g.lastSeenSaved >= 60_000 {
		g.persist.Update(func(p *Persisted) { p.GridLastSeen = now })
		g.lastSeenSaved = now
	}
	live := g.state.Get()
	if live.GridOn == nil {
		on := volts > (gridOnVolts+gridOffVolts)/2
		g.commit(on, now)
		if !on && g.onStartedOff != nil {
			g.onStartedOff(now)
		}
		return
	}
	cur := *live.GridOn
	seen := volts > gridOnVolts
	if cur {
		seen = volts >= gridOffVolts
	}
	if seen == cur {
		g.pending, g.gapFrom = 0, 0
		return
	}
	if g.pending == 0 {
		g.pendingSince = now
	}
	g.pending++
	if g.pending < gridConfirmPolls {
		return
	}
	c := GridChange{seen, g.pendingSince, live.GridSince, g.gapFrom, v}
	g.pending, g.gapFrom = 0, 0
	g.commit(seen, c.At)
	g.onChange(c)
}

func (g *GridWatcher) commit(on bool, since int64) {
	g.state.Set(func(l *Live) { l.GridOn, l.GridSince = &on, since })
	g.persist.Update(func(p *Persisted) { p.GridOn, p.GridSince = &on, since })
}

func fmtTime(ms int64) string { return time.UnixMilli(ms).Format("15:04, 02.01") }

// gridMessage is the Telegram text about a transition.
func gridMessage(s Settings, c GridChange, approx bool) string {
	v := c.Values
	at := fmtTime(c.At)
	if approx {
		at = "≈" + at
	}
	var b strings.Builder
	if c.UnseenSince > 0 {
		// After a monitoring gap the change happened somewhere inside it: no exact time or duration.
		since := fmtTime(c.UnseenSince)
		if c.On {
			b.WriteString(s.msg("🟢 Світло є (помічено о ", "🟢 Grid is on (noticed at "))
		} else {
			b.WriteString(s.msg("🔴 Світла немає (помічено о ", "🔴 Grid is off (noticed at "))
		}
		b.WriteString(at + ")\n⚠️ " + s.msg(
			"Моніторинг не бачив інвертор з "+since+" — коли саме це сталося, невідомо",
			"Monitoring could not see the inverter since "+since+" — the exact time is unknown"))
	} else {
		if c.On {
			b.WriteString(s.msg("🟢 Світло з'явилось о ", "🟢 Grid is back at ") + at)
		} else {
			b.WriteString(s.msg("🔴 Світло зникло о ", "🔴 Grid lost at ") + at)
		}
		if c.PrevSince >= 1 && c.PrevSince < c.At {
			if c.On {
				b.WriteString(s.msg("\nНе було: ", "\nWas out for: "))
			} else {
				b.WriteString(s.msg("\nБуло: ", "\nWas on for: "))
			}
			b.WriteString(fmtDuration(s, c.At-c.PrevSince))
		}
	}

	soc, socOk := v.num("must_battery_soc_percent")
	var bat []string
	if socOk {
		bat = append(bat, fmt.Sprintf("~%.0f%%", soc))
	}
	if x, ok := v.num("must_battery_voltage_volts"); ok {
		bat = append(bat, fmt.Sprintf("%.1f V", x))
	}
	if len(bat) > 0 {
		b.WriteString("\n🔋 " + strings.Join(bat, " · "))
	}

	if c.On {
		// What the outage cost (averages since the grid went off).
		var used []string
		if x, ok := v.num("must_outage_soc_used_percent"); ok && x >= 0.5 {
			used = append(used, fmt.Sprintf("%.0f%%", x))
		}
		if x, ok := v.num("must_outage_energy_wh"); ok && x >= 10 {
			used = append(used, fmt.Sprintf("%.2f kWh", x/1000))
		}
		if len(used) > 0 {
			b.WriteString(s.msg("\n📉 Витрачено: ", "\n📉 Used: ") + strings.Join(used, " · "))
		}
		if x, ok := v.num("must_outage_load_avg_watts"); ok {
			fmt.Fprintf(&b, s.msg("\n⚡ Сер. навантаження: %.0f W", "\n⚡ Avg load: %.0f W"), x)
		}
		return b.String()
	}

	load, loadOk := v.num("must_load_power_watts")
	if loadOk {
		fmt.Fprintf(&b, s.msg("\n⚡ Навантаження %.0f W", "\n⚡ Load %.0f W"), load)
	}
	// The battery gives more than the load takes: the inverter consumes power itself.
	drain := max(load, -v.numOr("must_battery_charge_power_watts", 0))
	if socOk && drain > 10 {
		left := func(soc float64) string {
			return fmtDuration(s, int64(usableWh(soc, float64(s.BatteryWh))/drain*3_600_000))
		}
		b.WriteString(s.msg("\n⏳ Вистачить приблизно на ", "\n⏳ Estimated runtime: ") + left(soc))
		// Second opinion by voltage, when the main one is energy-counted.
		vs, vOk := v.num("must_battery_soc_estimate_percent")
		if _, eOk := v.num("must_battery_soc_energy_percent"); vOk && eOk {
			b.WriteString(s.msg(" (за напругою ≈ ", " (by voltage ≈ ") + left(vs) + ")")
		}
	}
	return b.String()
}

func fmtDuration(s Settings, ms int64) string {
	m := max(ms/60_000, 0)
	d, h, mm := m/1440, m%1440/60, m%60
	switch {
	case d > 0:
		return fmt.Sprintf(s.msg("%d д %d год %d хв", "%d d %d h %d min"), d, h, mm)
	case h > 0:
		return fmt.Sprintf(s.msg("%d год %d хв", "%d h %d min"), h, mm)
	}
	return fmt.Sprintf(s.msg("%d хв", "%d min"), mm)
}

// LinkWatcher warns when the inverter stops answering for a while (switched off, USB unplugged):
// while it is silent, grid notifications cannot work either.
type LinkWatcher struct {
	settings     *Store[Settings]
	notify       func(string)
	now          func() int64
	alertedSince int64
}

// update is called every iteration with the time of the last successful read (0 = never).
func (w *LinkWatcher) update(lastOk int64) {
	if lastOk == 0 {
		return
	}
	s := w.settings.Get()
	silent := w.now()-lastOk >= offlineAlertMs
	switch {
	case w.alertedSince == 0 && silent:
		w.alertedSince = lastOk
		if s.InverterOfflineAlert {
			since := fmtTime(lastOk)
			w.notify(s.msg(
				"⚠️ Інвертор не відповідає з "+since+"\nВимкнений або від'єднано USB. Поки зв'язку немає, сповіщень про світло не буде.",
				"⚠️ Inverter not responding since "+since+"\nSwitched off or USB unplugged. No grid notifications until it is back."))
		}
	case w.alertedSince != 0 && !silent:
		if s.InverterOfflineAlert {
			w.notify(s.msg("✅ Зв'язок з інвертором відновлено (не було ", "✅ Inverter is responding again (silent for ") +
				fmtDuration(s, lastOk-w.alertedSince) + ")")
		}
		w.alertedSince = 0
	}
}
