package monitor

import "math"

const (
	// outageMinSpanMs: runtime switches from the 10-minute window to the outage average after this.
	outageMinSpanMs   = 10 * 60_000
	outageMinReportMs = 60_000
	historyGapS       = 95
)

// Outage averages load, battery drain, energy and charge used since the grid went off. After a
// restart in the middle of an outage the part already in history is counted too.
type Outage struct {
	key        int64
	lastUptime int64
	loadWs     float64
	loadMs     int64
	drainWs    float64
	drainMs    int64
	socStart   float64
}

func newOutage() *Outage {
	o := &Outage{}
	o.reset()
	return o
}

func (o *Outage) reset() { *o = Outage{lastUptime: -1, socStart: math.NaN()} }

func (o *Outage) addLoad(w float64, ms int64) {
	o.loadWs += w * float64(ms) / 1000
	o.loadMs += ms
}

func (o *Outage) addDrain(w float64, ms int64) {
	o.drainWs += max(w, 0) * float64(ms) / 1000
	o.drainMs += ms
}

// apply publishes the averages into v while the grid is off. gridSince is when it went off (wall ms).
// Returns the average drain, W, and whether the outage is long enough to use it.
func (o *Outage) apply(v Values, uptime int64, gridOn *bool, gridSince int64, history func() []Row) (float64, bool) {
	if gridOn == nil || *gridOn || gridSince <= 0 {
		if o.key != 0 {
			o.reset()
		}
		return 0, false
	}
	soc, socOk := v.num("must_battery_soc_percent")
	if o.key != gridSince {
		o.reset()
		o.key = gridSince
		_, energy := v["must_battery_soc_energy_percent"]
		o.seed(history(), float64(gridSince)/1000, energy)
		if math.IsNaN(o.socStart) && socOk {
			o.socStart = soc
		}
	} else if dt := uptime - o.lastUptime; o.lastUptime >= 0 && dt >= 1 && dt <= maxStepMs {
		if x, ok := v.num("must_load_power_watts"); ok {
			o.addLoad(x, dt)
		}
		if x, ok := v.num("must_battery_charge_power_watts"); ok {
			o.addDrain(-x, dt)
		}
	}
	o.lastUptime = uptime

	if o.loadMs >= outageMinReportMs {
		v["must_outage_load_avg_watts"] = o.loadWs / (float64(o.loadMs) / 1000)
	}
	if o.drainMs >= outageMinReportMs {
		v["must_outage_drain_avg_watts"] = o.drainWs / (float64(o.drainMs) / 1000)
		v["must_outage_energy_wh"] = o.drainWs / 3600
	}
	if socOk && !math.IsNaN(o.socStart) {
		v["must_outage_soc_used_percent"] = o.socStart - soc
	}
	if o.drainMs >= outageMinSpanMs {
		return o.drainWs / (float64(o.drainMs) / 1000), true
	}
	return 0, false
}

// seed counts history rows: 30 s averages, each covering the time since the previous row.
func (o *Outage) seed(rows []Row, fromS float64, energySoc bool) {
	iL, iC := col("must_load_power_watts"), col("must_battery_charge_power_watts")
	iS := col("must_battery_soc_estimate_percent")
	if energySoc {
		iS = col("must_battery_soc_energy_percent")
	}
	prev := math.NaN()
	for _, r := range rows {
		if r[0] < fromS {
			continue
		}
		if math.IsNaN(o.socStart) {
			o.socStart = r[iS]
		}
		if r[0]-prev <= historyGapS { // false for the first row (NaN)
			ms := int64((r[0] - prev) * 1000)
			if !math.IsNaN(r[iL]) {
				o.addLoad(r[iL], ms)
			}
			if !math.IsNaN(r[iC]) {
				o.addDrain(-r[iC], ms)
			}
		}
		prev = r[0]
	}
}
