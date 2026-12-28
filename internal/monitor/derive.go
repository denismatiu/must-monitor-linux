package monitor

import (
	"maps"
	"math"
)

const (
	// maxPowerW: readings beyond this are glitches (e.g. wrap-around during grid switchover).
	maxPowerW      = 15_000
	maxCurrentA    = 500
	maxLoadPercent = 300

	workStateBypass       = 4
	workStateGridCharging = 6
)

// Deriver turns a raw register map into what the app publishes: glitch filtering, grid import,
// battery values, the load sign and outage averages.
type Deriver struct {
	battery *Battery
	outage  *Outage
	history func() []Row
}

func (d *Deriver) apply(raw Values, uptime, wall int64, gridOn *bool, gridSince int64) Values {
	v := maps.Clone(raw)
	sanitize(v)
	if x, ok := v["must_battery_voltage_volts"]; ok {
		v["must_battery_soc_estimate_percent"] = socEstimate(x)
	}
	gridImport(v)
	d.battery.apply(v, uptime, wall, gridOn)
	loadSign(v)
	drain, long := d.outage.apply(v, uptime, gridOn, gridSince, d.history)
	d.battery.estimates(v, uptime, drain, long)
	return v
}

func sanitize(v Values) {
	limit := func(k string, limit float64, clampNegative bool) {
		x, ok := v[k]
		if !ok {
			return
		}
		if math.Abs(x) > limit {
			v[k] = math.NaN()
		} else if clampNegative && x < 0 {
			v[k] = 0
		}
	}
	limit("must_load_power_watts", maxPowerW, false) // sign handled in loadSign
	limit("must_load_percent", maxLoadPercent, true)
	limit("must_inverter_power_watts", maxPowerW, false)
	limit("must_grid_power_watts", maxPowerW, false)
	limit("must_battery_power_watts", maxPowerW, false)
	limit("must_battery_current_amps", maxCurrentA, false)
	limit("must_pv_power_watts", maxPowerW, true)
}

func passThrough(v Values) bool {
	s, ok := v["must_work_state"]
	return ok && (s == workStateBypass || s == workStateGridCharging)
}

// gridImport: power taken from the grid = charger + load passed through. Measured on an HBP18 in Bypass:
//
//	load -526, inverter -1066, grid -541   and   load 0, inverter -1100, grid -1118.
//
// The inverter bridge runs backwards as the charger (negative inverter power); the grid register is
// the inverter's net figure (charger minus load), not the total, so it is not used for this.
func gridImport(v Values) {
	if !passThrough(v) {
		if g, ok := v.num("must_grid_power_watts"); ok {
			v["must_grid_import_watts"] = max(-g, 0)
		}
		return
	}
	inv := v.numOr("must_inverter_power_watts", 0)
	load := math.Abs(v.numOr("must_load_power_watts", 0))
	v["must_grid_import_watts"] = max(-inv, 0) + load
}

// loadSign: the load register is positive when the inverter feeds the load from the battery and
// negative when grid power passes through to it. Off-grid, small negatives only appear for a moment
// around switchover and are clamped to 0.
func loadSign(v Values) {
	v["must_load_power_unmeasured"] = 0
	load, ok := v.num("must_load_power_watts")
	if !ok {
		return
	}
	if passThrough(v) {
		v["must_load_power_watts"] = math.Abs(load)
		// Zero while current clearly flows means the unit doesn't report it: unknown, not 0 W.
		if load == 0 && v["must_load_current_amps"] > 0.3 {
			v["must_load_power_raw_watts"] = load
			v["must_load_power_watts"] = math.NaN()
			v["must_load_power_unmeasured"] = 1
		}
	} else if load < 0 {
		v["must_load_power_watts"] = 0
	}
}
