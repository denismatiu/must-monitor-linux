package monitor

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

const backupFileName = "must-monitor-backup.json"

// jsonNum encodes NaN as null.
type jsonNum float64

func (n jsonNum) MarshalJSON() ([]byte, error) {
	if x := float64(n); math.IsNaN(x) || math.IsInf(x, 0) {
		return []byte("null"), nil
	}
	return json.Marshal(float64(n))
}

// jsonRows encodes rows by hand, with 2 decimals (as in history.csv): there may be over a million
// numbers, too many for reflection on a slow machine.
func jsonRows(rows []Row) json.RawMessage {
	b := make([]byte, 0, 2+len(rows)*80)
	b = append(b, '[')
	for i, r := range rows {
		if i > 0 {
			b = append(b, ',')
		}
		for j, x := range r {
			b = append(b, "[,"[min(j, 1)])
			if math.IsNaN(x) || math.IsInf(x, 0) {
				b = append(b, "null"...)
			} else {
				b = strconv.AppendFloat(b, math.Round(x*100)/100, 'f', -1, 64)
			}
		}
		b = append(b, ']')
	}
	return append(b, ']')
}

// Backup exports and restores settings (incl. the Telegram token), the charge counter, grid events
// and history. The format is the same as in the Android app, so data can be moved both ways.
type Backup struct {
	app *App
	dir string // auto backups go here

	writing sync.Mutex // one auto backup at a time

	mu        sync.Mutex
	dirty     bool // something worth saving changed; the poller writes a backup soon after
	lastAuto  int64
	lastError string
}

type backupBattery struct {
	SocEnergy   *float64 `json:"socEnergy"`
	SocEnergyTs int64    `json:"socEnergyTs"`
}

func (b *Backup) export() ([]byte, error) {
	a := b.app
	type history struct {
		Keys []string        `json:"keys"`
		Rows json.RawMessage `json:"rows"`
	}
	o := struct {
		App      string         `json:"app"`
		Version  int            `json:"version"`
		Created  int64          `json:"created"`
		Settings Settings       `json:"settings"`
		Battery  *backupBattery `json:"battery,omitempty"`
		Events   [][2]any       `json:"events"`
		History  history        `json:"history"`
	}{
		App: "must-monitor", Version: 1, Created: a.clock.Now(), Settings: a.settings.Get(),
		Events:  eventsJson(a.events),
		History: history{append([]string{"ts"}, historyKeys...), jsonRows(a.state.historySnapshot())},
	}
	if p := a.persist.Get(); p.SocEnergy != nil {
		o.Battery = &backupBattery{p.SocEnergy, p.SocEnergyTs}
	}
	return json.Marshal(o)
}

type backupFile struct {
	App      string `json:"app"`
	Settings *struct {
		TgToken                *string  `json:"tgToken"`
		TgChatId               *string  `json:"tgChatId"`
		TgEnabled              *bool    `json:"tgEnabled"`
		TgLang                 *string  `json:"tgLang"`
		BatterySignManual      *int     `json:"batterySignManual"`
		BatterySignLearned     *int     `json:"batterySignLearned"`
		BatteryWh              *int     `json:"batteryWh"`
		BatteryFullVolts       *float64 `json:"batteryFullVolts"`
		PhoneLowAlert          *bool    `json:"phoneLowAlert"`
		PhoneLowPercent        *int     `json:"phoneLowPercent"`
		InverterOfflineAlert   *bool    `json:"inverterOfflineAlert"`
		FaultAlert             *bool    `json:"faultAlert"`
		BatteryLowAlert        *bool    `json:"batteryLowAlert"`
		BatteryLowPercent      *int     `json:"batteryLowPercent"`
		BatteryCriticalPercent *int     `json:"batteryCriticalPercent"`
		FloatAlert             *bool    `json:"floatAlert"`
		CpuHotAlert            *bool    `json:"cpuHotAlert"`
		PlanChannel            *string  `json:"planChannel"`
		PlanQueue              *string  `json:"planQueue"`
		PlanAlert              *bool    `json:"planAlert"`
		PlanWarnMinutes        *int     `json:"planWarnMinutes"`
		FloatAlertHours        *int     `json:"floatAlertHours"`
		Theme                  *string  `json:"theme"`
	} `json:"settings"`
	Battery *backupBattery `json:"battery"`
	Events  [][]any        `json:"events"`
	History *struct {
		Keys []string     `json:"keys"`
		Rows [][]*float64 `json:"rows"`
	} `json:"history"`
}

// setIf copies *src to dst if it is present and valid.
func setIf[T any](dst *T, src *T, valid func(T) bool) {
	if src != nil && (valid == nil || valid(*src)) {
		*dst = *src
	}
}

// restore applies a backup: settings are replaced, history and events are merged with what is
// already there. Returns how many events and history rows were added.
func (b *Backup) restore(data []byte) (events, rows int, err error) {
	var o backupFile
	if err := json.Unmarshal(data, &o); err != nil {
		return 0, 0, err
	}
	if o.App != "must-monitor" {
		return 0, 0, errors.New("not a Must Monitor backup")
	}
	a := b.app
	if s := o.Settings; s != nil {
		err := a.settings.Update(func(d *Settings) {
			setIf(&d.TgToken, s.TgToken, func(t string) bool { return t == "" || validToken(t) })
			setIf(&d.TgChatId, s.TgChatId, nil)
			setIf(&d.TgEnabled, s.TgEnabled, nil)
			setIf(&d.TgLang, s.TgLang, validLang)
			setIf(&d.BatterySignManual, s.BatterySignManual, validSign)
			setIf(&d.BatterySignLearned, s.BatterySignLearned, validSign)
			setIf(&d.BatteryWh, s.BatteryWh, validWh)
			setIf(&d.BatteryFullVolts, s.BatteryFullVolts, validFullVolts)
			setIf(&d.PhoneLowAlert, s.PhoneLowAlert, nil)
			setIf(&d.PhoneLowPercent, s.PhoneLowPercent, validLowPercent)
			setIf(&d.InverterOfflineAlert, s.InverterOfflineAlert, nil)
			setIf(&d.FaultAlert, s.FaultAlert, nil)
			setIf(&d.BatteryLowAlert, s.BatteryLowAlert, nil)
			setIf(&d.BatteryLowPercent, s.BatteryLowPercent, validLowPercent)
			setIf(&d.BatteryCriticalPercent, s.BatteryCriticalPercent, validLowPercent)
			setIf(&d.FloatAlert, s.FloatAlert, nil)
			setIf(&d.CpuHotAlert, s.CpuHotAlert, nil)
			setIf(&d.PlanChannel, s.PlanChannel, func(c string) bool { return c == "" || planChannelRe.MatchString(c) })
			setIf(&d.PlanQueue, s.PlanQueue, validPlanQueue)
			setIf(&d.PlanAlert, s.PlanAlert, nil)
			setIf(&d.PlanWarnMinutes, s.PlanWarnMinutes, validPlanWarn)
			setIf(&d.FloatAlertHours, s.FloatAlertHours, validFloatHours)
			setIf(&d.Theme, s.Theme, validTheme)
		})
		if err != nil {
			return 0, 0, err
		}
	}
	// Battery counter: only if newer than ours (or we have none).
	if c := o.Battery; c != nil && c.SocEnergy != nil && *c.SocEnergy >= 0 && *c.SocEnergy <= 100 {
		if cur := a.persist.Get(); cur.SocEnergy == nil || c.SocEnergyTs > cur.SocEnergyTs {
			a.battery.restore(*c.SocEnergy, c.SocEnergyTs)
		}
	}
	var list []GridEvent
	for _, e := range o.Events {
		if len(e) < 2 {
			continue
		}
		ts, ok := e[0].(float64)
		on, ok2 := e[1].(bool)
		if ok && ok2 && ts > 0 {
			list = append(list, GridEvent{int64(ts), on})
		}
	}
	events = a.events.merge(list)
	if h := o.History; h != nil {
		var imported []Row
		for _, r := range h.Rows {
			if len(r) == 0 || r[0] == nil {
				continue
			}
			row := newRow(*r[0])
			for j := 1; j < min(len(r), len(h.Keys)); j++ {
				if i := col(h.Keys[j]); i > 0 && r[j] != nil {
					row[i] = *r[j]
				}
			}
			imported = append(imported, row)
		}
		rows = a.state.mergeHistory(imported)
		a.store.rewriteFromState()
	}
	b.markDirty()
	return events, rows, nil
}

func (b *Backup) markDirty() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dirty = true
}

func (b *Backup) takeDirty() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := b.dirty
	b.dirty = false
	return d
}

func (b *Backup) status() (last int64, lastError string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastAuto, b.lastError
}

func (b *Backup) writeAuto() {
	b.writing.Lock()
	defer b.writing.Unlock()
	data, err := b.export()
	if err == nil {
		err = os.MkdirAll(b.dir, 0o700)
	}
	if err == nil {
		err = writeAtomically(filepath.Join(b.dir, backupFileName), data)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.lastError = err.Error()
		return
	}
	b.lastAuto, b.lastError = b.app.clock.Now(), ""
}
