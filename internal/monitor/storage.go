package monitor

import (
	"bytes"
	"errors"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// HistoryStore keeps history as CSV, in the same format as the Android app. Rows are appended; the
// file is rewritten (trimmed to the retention window) periodically.
type HistoryStore struct {
	mu           sync.Mutex
	path         string
	state        *State
	needsRewrite bool
	appended     int
}

// legacyGlitchW: old Android versions could write load glitches of 65485 W and averages including one.
const legacyGlitchW = 10_000

var historyHeader = "ts," + strings.Join(historyKeys, ",")

func newHistoryStore(dir string, st *State) *HistoryStore {
	return &HistoryStore{path: filepath.Join(dir, "history.csv"), state: st}
}

func (h *HistoryStore) load() ([]Row, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	data, err := os.ReadFile(h.path)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(data) == 0) {
		h.needsRewrite = true
		return nil, nil
	}
	if err != nil {
		h.needsRewrite = true
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	cols := strings.Split(lines[0], ",")
	// No final newline = the last line was cut off by a power loss; appending would glue onto it.
	h.needsRewrite = lines[0] != historyHeader || !bytes.HasSuffix(data, []byte("\n"))
	idx := make([]int, len(historyKeys))
	for i, k := range historyKeys {
		idx[i] = slices.Index(cols, k)
	}
	cutoff := float64(h.state.now()-h.state.retentionMs) / 1000
	var rows []Row
	for _, line := range lines[1:] {
		p := strings.Split(line, ",")
		ts, err := strconv.ParseFloat(p[0], 64)
		if err != nil || !(ts >= cutoff) || len(p) != len(cols) {
			continue
		}
		r := newRow(ts)
		for i, j := range idx {
			if j < 0 {
				continue
			}
			x, err := strconv.ParseFloat(p[j], 64)
			isLoad := strings.HasPrefix(historyKeys[i], "must_load_power") && strings.HasSuffix(historyKeys[i], "_watts")
			if err != nil || (isLoad && x > legacyGlitchW) {
				continue
			}
			r[i+1] = x
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// append saves a row that has already been added to the State.
func (h *HistoryStore) append(r Row) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.appended++
	if h.needsRewrite || h.appended >= 360 {
		h.rewrite()
		return
	}
	if err := appendFile(h.path, csvLine(r)); err != nil {
		log.Printf("history: %v", err)
		h.needsRewrite = true
	}
}

// rewriteFromState writes the whole in-memory history (after a restore merged rows into it).
func (h *HistoryStore) rewriteFromState() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rewrite()
}

func (h *HistoryStore) rewrite() {
	var b strings.Builder
	b.WriteString(historyHeader + "\n")
	for _, r := range h.state.historySnapshot() {
		b.WriteString(csvLine(r))
	}
	err := writeAtomically(h.path, []byte(b.String()))
	h.needsRewrite = err != nil
	h.appended = 0
	if err != nil {
		log.Printf("history: %v", err)
	}
}

func csvLine(r Row) string {
	b := strconv.AppendInt(nil, int64(r[0]), 10)
	for _, x := range r[1:] {
		b = append(b, ',')
		if !math.IsNaN(x) {
			b = strconv.AppendFloat(b, x, 'f', 2, 64)
		}
	}
	return string(append(b, '\n'))
}

// GridEvent is a grid transition.
type GridEvent struct {
	Ts int64 // ms
	On bool
}

const eventsKeep = 2000

// EventLog keeps grid on/off transitions as "ts_ms,1|0" lines.
type EventLog struct {
	mu     sync.Mutex
	path   string
	events []GridEvent
}

func openEventLog(dir string) (*EventLog, error) {
	l := &EventLog{path: filepath.Join(dir, "events.csv")}
	data, err := os.ReadFile(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		ts, on, _ := strings.Cut(line, ",")
		if t, err := strconv.ParseInt(ts, 10, 64); err == nil {
			l.events = append(l.events, GridEvent{t, on == "1"})
		}
	}
	if len(l.events) > eventsKeep || (len(data) > 0 && data[len(data)-1] != '\n') {
		l.rewrite()
	}
	return l, nil
}

func eventLine(e GridEvent) string {
	if e.On {
		return strconv.FormatInt(e.Ts, 10) + ",1\n"
	}
	return strconv.FormatInt(e.Ts, 10) + ",0\n"
}

// rewrite drops the oldest events beyond eventsKeep and saves the rest.
func (l *EventLog) rewrite() {
	l.events = slices.Clone(l.events[max(len(l.events)-eventsKeep, 0):])
	var b strings.Builder
	for _, e := range l.events {
		b.WriteString(eventLine(e))
	}
	if err := writeAtomically(l.path, []byte(b.String())); err != nil {
		log.Printf("events: %v", err)
	}
}

func (l *EventLog) add(ts int64, on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := GridEvent{ts, on}
	l.events = append(l.events, e)
	if len(l.events) > 2*eventsKeep {
		l.rewrite()
	} else if err := appendFile(l.path, eventLine(e)); err != nil {
		log.Printf("events: %v", err)
	}
}

func (l *EventLog) snapshot() []GridEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// merge adds events that are not there yet (by timestamp). Returns how many were added.
func (l *EventLog) merge(list []GridEvent) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	have := map[int64]bool{}
	for _, e := range l.events {
		have[e.Ts] = true
	}
	n := 0
	for _, e := range list {
		if !have[e.Ts] {
			have[e.Ts] = true
			l.events = append(l.events, e)
			n++
		}
	}
	if n > 0 {
		slices.SortStableFunc(l.events, func(a, b GridEvent) int { return int(a.Ts - b.Ts) })
		l.rewrite()
	}
	return n
}
