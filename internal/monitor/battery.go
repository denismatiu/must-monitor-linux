package monitor

import (
	"math"
	"sync"
)

const (
	chargeEfficiency = 0.95
	reservePercent   = 10.0

	maxStepMs       = 60_000
	fullHoldMs      = 5 * 60_000
	restoreMaxAgeMs = 30 * 60_000
	drainWindowMs   = 10 * 60_000
	learnConfirm    = 3
)

type drainSample struct {
	uptime int64
	watts  float64
}

// Battery computes battery-derived values:
//   - must_battery_charge_power_watts / _current_amps: positive = charging. The register sign is
//     learned (no grid + no PV => discharging); on HBP18 negative = charging.
//   - must_battery_soc_energy_percent: state of charge by counting energy in/out, recalibrated to
//     100% when the battery sits full.
//   - must_battery_soc_percent: best available SoC (energy if known, else voltage).
//   - runtime / time to full, see estimates.
type Battery struct {
	settings *Store[Settings]
	persist  *Store[Persisted]

	mu             sync.Mutex // reset() comes from the web server, the rest from the poller
	soc            float64
	lastUptime     int64
	lastSave       int64
	fullSince      int64
	learnVotes     int
	learnCandidate int
	// recent discharge power (>= 0): includes the inverter's own consumption, unlike load
	drain []drainSample
}

func newBattery(s *Store[Settings], p *Store[Persisted]) *Battery {
	return &Battery{settings: s, persist: p, soc: math.NaN(), lastUptime: -1, lastSave: -1, fullSince: -1}
}

// apply adds charge power and SoC to v. uptime is monotonic ms (used for integration); wall is
// wall-clock ms, used only to decide whether a saved counter is fresh.
func (b *Battery) apply(v Values, uptime, wall int64, gridOn *bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	voltSoc, voltOk := v.num("must_battery_soc_estimate_percent")
	if p, ok := v.num("must_battery_power_watts"); ok {
		if b.settings.Get().BatterySignManual == 0 {
			b.learn(v, p, gridOn)
		}
		s := b.settings.Get()
		sign := float64(s.chargeSign())
		charge := p * sign
		v["must_battery_charge_power_watts"] = charge
		if a, ok := v.num("must_battery_current_amps"); ok {
			v["must_battery_charge_current_amps"] = a * sign
		}
		if voltOk {
			b.updateSoc(s, voltSoc, charge, v, uptime, wall)
		}
	}
	if !math.IsNaN(b.soc) {
		v["must_battery_soc_energy_percent"] = b.soc
		v["must_battery_soc_percent"] = b.soc
	} else if voltOk {
		v["must_battery_soc_percent"] = voltSoc
	}
}

// estimates adds runtime / time to full; call after the load value is final. If useOutage is set,
// outageDrain (the average since the grid went off) is used instead of the 10-minute window, so one
// kettle doesn't swing the estimate.
func (b *Battery) estimates(v Values, uptime int64, outageDrain float64, useOutage bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	capWh := float64(b.settings.Get().BatteryWh)
	charge, ok := v.num("must_battery_charge_power_watts")
	if !ok {
		return
	}
	b.drain = append(b.drain, drainSample{uptime, max(-charge, 0)})
	for uptime-b.drain[0].uptime > drainWindowMs {
		b.drain = b.drain[1:]
	}
	best, ok := v["must_battery_soc_percent"]
	if !ok {
		return
	}
	avg := outageDrain
	v["must_battery_runtime_basis"] = 1
	if !useOutage {
		sum := 0.0
		for _, d := range b.drain {
			sum += d.watts
		}
		avg = sum / float64(len(b.drain))
		v["must_battery_runtime_basis"] = 0
	}
	if charge < -10 && avg > 10 {
		v["must_battery_runtime_seconds"] = usableWh(best, capWh) / avg * 3600
		// Second opinion from the voltage-based SoC (voltage sags under load, so usually more pessimistic).
		if vs, ok := v.num("must_battery_soc_estimate_percent"); ok {
			v["must_battery_runtime_voltage_seconds"] = usableWh(vs, capWh) / avg * 3600
		}
	}
	if charge > 20 && best < 99.5 {
		v["must_battery_time_to_full_seconds"] = (100 - best) / 100 * capWh / (charge * chargeEfficiency) * 3600
	}
}

// usableWh is the energy left above the reserve.
func usableWh(soc, capWh float64) float64 { return max(soc-reservePercent, 0) / 100 * capWh }

func (b *Battery) updateSoc(s Settings, voltSoc, charge float64, v Values, uptime, wall int64) {
	capWh := float64(s.BatteryWh)
	if math.IsNaN(b.soc) {
		// Voltage is only meaningful near rest: under charge it reads high, under load low.
		saved := b.persist.Get()
		age := wall - saved.SocEnergyTs
		switch {
		case saved.SocEnergy != nil && age >= 0 && age < restoreMaxAgeMs:
			b.soc = *saved.SocEnergy
		case math.Abs(charge) < capWh*0.02:
			b.soc = voltSoc
		case saved.SocEnergy != nil:
			b.soc = *saved.SocEnergy
		default:
			// Fresh install while charging or under load: voltage would give a wrong start
			// (e.g. 100% while charging). Wait for rest.
			return
		}
	} else if dt := uptime - b.lastUptime; dt >= 0 && dt <= maxStepMs {
		w := charge
		if w > 0 {
			w *= chargeEfficiency
		}
		b.soc += w * float64(dt) / 3_600_000 / capWh * 100
	}
	b.lastUptime = uptime

	// Full: voltage at the configured level and the charger has stopped pushing current.
	if volts, ok := v.num("must_battery_voltage_volts"); ok && volts >= s.BatteryFullVolts && math.Abs(charge) < capWh*0.02 {
		if b.fullSince < 0 {
			b.fullSince = uptime
		}
		if uptime-b.fullSince >= fullHoldMs {
			b.soc = 100
		}
	} else {
		b.fullSince = -1
	}
	b.soc = min(max(b.soc, 0), 100)

	if b.lastSave < 0 || uptime-b.lastSave >= 60_000 {
		soc := b.soc
		b.persist.Update(func(p *Persisted) { p.SocEnergy, p.SocEnergyTs = &soc, wall })
		b.lastSave = uptime
	}
}

// learn finds out which register sign means charging, only when the battery is surely discharging:
// no grid, PV readable and idle, real load.
func (b *Battery) learn(v Values, p float64, gridOn *bool) {
	pv, pvOk := v.num("must_pv_power_watts")
	load, loadOk := v.num("must_load_power_watts")
	if gridOn == nil || *gridOn || !pvOk || pv > 20 || !loadOk || load < 50 || math.Abs(p) < 30 {
		b.learnVotes = 0
		return
	}
	candidate := 1
	if p > 0 {
		candidate = -1
	}
	if candidate != b.learnCandidate {
		b.learnCandidate = candidate
		b.learnVotes = 0
	}
	b.learnVotes++
	if b.learnVotes >= learnConfirm && b.settings.Get().BatterySignLearned != candidate {
		b.settings.Update(func(s *Settings) { s.BatterySignLearned = candidate })
	}
}

// reset forgets the counter, so it is seeded again from voltage.
func (b *Battery) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forget()
	b.persist.Update(func(p *Persisted) { p.SocEnergy, p.SocEnergyTs = nil, 0 })
}

// restore replaces the saved counter; it is picked up on the next poll.
func (b *Battery) restore(soc float64, ts int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forget()
	b.persist.Update(func(p *Persisted) { p.SocEnergy, p.SocEnergyTs = &soc, ts })
}

func (b *Battery) forget() {
	b.soc = math.NaN()
	b.lastUptime, b.fullSince, b.lastSave = -1, -1, -1
}
