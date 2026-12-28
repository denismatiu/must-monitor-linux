package monitor

import (
	"math"
	"slices"
	"sort"
	"sync"
)

// Row is one history point: unix seconds, then one value per historyKeys (NaN = no data).
type Row []float64

const (
	defaultKeepDays = 30
	maxKeepDays     = 90
	rowsPerDay      = 24 * 3600 / 30
	onlineMs        = 30_000
)

type histCol struct {
	name, src string
	max       bool // peak instead of average
}

var histCols = []histCol{
	{"must_load_power_watts", "must_load_power_watts", false},
	{"must_load_power_max_watts", "must_load_power_watts", true},
	{"must_pv_power_watts", "must_pv_power_watts", false},
	{"must_battery_power_watts", "must_battery_power_watts", false},
	{"must_battery_charge_power_watts", "must_battery_charge_power_watts", false},
	{"must_battery_charge_current_amps", "must_battery_charge_current_amps", false},
	{"must_battery_voltage_volts", "must_battery_voltage_volts", false},
	{"must_grid_voltage_volts", "must_grid_voltage_volts", false},
	{"must_battery_soc_estimate_percent", "must_battery_soc_estimate_percent", false},
	{"must_battery_soc_energy_percent", "must_battery_soc_energy_percent", false},
	{"must_grid_import_watts", "must_grid_import_watts", false},
	{"must_load_power_unmeasured", "must_load_power_unmeasured", true},
}

var historyKeys = func() (k []string) {
	for _, c := range histCols {
		k = append(k, c.name)
	}
	return
}()

// col is the index of a history key in a Row.
func col(key string) int { return slices.Index(historyKeys, key) + 1 }

func newRow(ts float64) Row {
	r := make(Row, len(histCols)+1)
	for i := range r {
		r[i] = math.NaN()
	}
	r[0] = ts
	return r
}

// Live is the current state shown by the API. Values is never modified after being published.
type Live struct {
	Values       Values
	LastOk       int64
	LastError    string
	ChargerError string
	Device       string
	GridOn       *bool // nil until the first reading ever
	GridSince    int64
	// battery of the computer running the app; nil if it has none
	DeviceBattery  *float64
	DeviceCharging bool
}

type State struct {
	now func() int64
	// how long history is kept
	retentionMs int64

	mu   sync.RWMutex
	live Live

	histMu  sync.Mutex
	acc     []float64
	cnt     []int
	history []Row
}

func newState(now func() int64, keepDays int) *State {
	return &State{now: now, retentionMs: int64(keepDays) * 24 * 3600_000, acc: make([]float64, len(histCols)), cnt: make([]int, len(histCols))}
}

func (s *State) Get() Live {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.live
}

func (s *State) Set(f func(*Live)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.live)
}

func (s *State) online(l Live) bool { return s.now()-l.LastOk < onlineMs }

// sample adds a poll to the history row being collected.
func (s *State) sample(v Values) {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	for i, c := range histCols {
		x, ok := v.num(c.src)
		if !ok {
			continue
		}
		switch {
		case s.cnt[i] == 0:
			s.acc[i] = x
		case c.max:
			s.acc[i] = max(s.acc[i], x)
		default:
			s.acc[i] += x
		}
		s.cnt[i]++
	}
}

// takeRow builds a row from the samples collected so far and resets them; nil if there were none.
func (s *State) takeRow() Row {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	row := newRow(float64(s.now() / 1000))
	empty := true
	for i, c := range histCols {
		if s.cnt[i] > 0 {
			empty = false
			row[i+1] = s.acc[i]
			if !c.max {
				row[i+1] /= float64(s.cnt[i])
			}
		}
		s.acc[i], s.cnt[i] = 0, 0
	}
	if empty {
		return nil
	}
	return row
}

func (s *State) addHistory(r Row) {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	s.history = append(s.history, r)
	s.trim()
}

func (s *State) loadHistory(rows []Row) {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	s.history = slices.Clone(rows)
	s.sortTrim()
}

func (s *State) sortTrim() {
	slices.SortStableFunc(s.history, func(a, b Row) int { return int(a[0] - b[0]) })
	s.trim()
}

// maxRows leaves a little headroom for clock jumps.
func (s *State) maxRows() int { return int(s.retentionMs/(24*3600_000))*rowsPerDay + 900 }

func (s *State) trim() {
	cutoff := float64(s.now()-s.retentionMs) / 1000
	n := max(len(s.history)-s.maxRows(), 0)
	for n < len(s.history) && s.history[n][0] < cutoff {
		n++
	}
	s.history = s.history[n:]
}

func (s *State) historySnapshot() []Row {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	return slices.Clone(s.history)
}

func (s *State) historySince(ts float64) []Row {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	i := sort.Search(len(s.history), func(i int) bool { return s.history[i][0] > ts })
	return slices.Clone(s.history[i:])
}

// mergeHistory adds rows that are not there yet (by timestamp). Returns how many were kept.
func (s *State) mergeHistory(rows []Row) int {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	have := make(map[int64]bool, len(s.history))
	for _, r := range s.history {
		have[int64(r[0])] = true
	}
	added := map[*float64]bool{}
	for _, r := range rows {
		if ts := int64(r[0]); !have[ts] {
			have[ts] = true
			added[&r[0]] = true
			s.history = append(s.history, r)
		}
	}
	s.sortTrim()
	n := 0
	for _, r := range s.history {
		if added[&r[0]] {
			n++
		}
	}
	return n
}
