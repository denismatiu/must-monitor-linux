package monitor

import "math"

// dataHoleS: a hole this long in history means monitoring was not running.
const dataHoleS = 600

// downsample averages rows into buckets of stepS seconds; peaks and flags take the maximum. The time
// of a bucket is its last row, as for ordinary rows, which cover the time before them.
func downsample(rows []Row, stepS int64) []Row {
	var out []Row
	var acc Row
	var cnt []int
	key := int64(-1)
	flush := func() {
		if acc == nil {
			return
		}
		for i, c := range histCols {
			if !c.max && cnt[i] > 0 {
				acc[i+1] /= float64(cnt[i])
			}
		}
		out = append(out, acc)
	}
	for _, r := range rows {
		if k := int64(r[0]) / stepS; k != key {
			flush()
			key, acc, cnt = k, newRow(0), make([]int, len(histCols))
		}
		acc[0] = r[0]
		for i, c := range histCols {
			x := r[i+1]
			switch {
			case math.IsNaN(x):
				continue
			case cnt[i] == 0:
				acc[i+1] = x
			case c.max:
				acc[i+1] = max(acc[i+1], x)
			default:
				acc[i+1] += x
			}
			cnt[i]++
		}
	}
	flush()
	return out
}

// PeriodStats are totals over measured time only.
type PeriodStats struct {
	LoadWh float64  `json:"loadWh"`
	LoadS  float64  `json:"loadS"` // time the load was known
	PvWh   float64  `json:"pvWh"`
	PvS    float64  `json:"pvS"`
	PeakW  *float64 `json:"peakW"`
}

// periodStats is time-weighted: each row is the average since the previous one, so energy = P*dt.
func periodStats(rows []Row) PeriodStats {
	var s PeriodStats
	iL, iM, iP := col("must_load_power_watts"), col("must_load_power_max_watts"), col("must_pv_power_watts")
	for k := 1; k < len(rows); k++ {
		r := rows[k]
		peak := r[iM]
		if math.IsNaN(peak) {
			peak = r[iL]
		}
		if !math.IsNaN(peak) && (s.PeakW == nil || peak > *s.PeakW) {
			s.PeakW = &peak
		}
		dt := r[0] - rows[k-1][0]
		if dt > historyGapS {
			continue
		}
		if !math.IsNaN(r[iL]) {
			s.LoadWh += r[iL] * dt / 3600
			s.LoadS += dt
		}
		if !math.IsNaN(r[iP]) {
			s.PvWh += r[iP] * dt / 3600
			s.PvS += dt
		}
	}
	return s
}

func dataHoles(rows []Row) [][2]float64 {
	out := [][2]float64{}
	for k := 1; k < len(rows); k++ {
		if rows[k][0]-rows[k-1][0] > dataHoleS {
			out = append(out, [2]float64{rows[k-1][0], rows[k][0]})
		}
	}
	return out
}
