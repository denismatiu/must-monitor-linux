package monitor

import (
	"math"
	"slices"
	"sync"
	"time"
)

// Settings of the inverter itself ("programs" in its manual). They are only ever read: there is no
// code here that writes to the inverter.

type invOption struct {
	raw  uint16
	name string // as on the inverter's screen
	text text
}

type invSetting struct {
	program string // number in the manual, "" if it has none
	addr    int
	text    text
	scale   float64 // for numbers
	unit    string
	def     []float64 // factory values for the 3 kW model (raw option value for options)
	options []invOption
	guess   bool // the address was matched by value only
}

// The addresses are from the ha-must-inverter / esphome-must-inverter projects and were compared
// with the values of a real 3024.
var invSettings = []invSetting{
	{program: "01", addr: 20109, text: text{"Пріоритет живлення", "Output source priority"}, def: []float64{3}, options: []invOption{
		{1, "SBU", text{"сонце, батарея, мережа", "solar, battery, utility"}},
		{2, "SUB", text{"сонце, мережа, батарея", "solar, utility, battery"}},
		{3, "UTI", text{"спершу мережа", "utility first"}},
		{4, "SOL", text{"спершу сонце", "solar first"}}}},
	{program: "02", addr: 20111, text: text{"Допустима напруга мережі", "AC input voltage range"}, def: []float64{2}, options: []invOption{
		{0, "VDE", text{"184–253 В", "184–253 V"}}, {1, "UPS", text{"170–280 В", "170–280 V"}},
		{2, "APL", text{"90–280 В", "90–280 V"}}, {3, "GEN", text{"генератор", "generator"}}}},
	{program: "03", addr: 20102, text: text{"Вихідна напруга", "Output voltage"}, scale: 0.1, unit: "V", def: []float64{230}},
	{program: "04", addr: 20103, text: text{"Вихідна частота", "Output frequency"}, scale: 0.01, unit: "Hz", def: []float64{50}},
	{program: "05", addr: 20112, text: text{"Куди спершу йде сонце", "Solar supply priority"}, def: []float64{0}, options: []invOption{
		{0, "LBU", text{"у навантаження", "to the loads"}}, {1, "BLU", text{"у батарею", "to the battery"}}}},
	{program: "10", addr: 20143, text: text{"Джерело заряду батареї", "Charger source priority"}, def: []float64{2}, options: []invOption{
		{0, "CSO", text{"спершу сонце", "solar first"}}, {2, "SNU", text{"сонце і мережа", "solar and utility"}},
		{3, "OSO", text{"лише сонце", "only solar"}}}},
	{program: "11", addr: 10108, text: text{"Макс. струм заряду від сонця", "Max solar charging current"}, scale: 0.1, unit: "A", def: []float64{60}},
	{program: "13", addr: 20125, text: text{"Макс. струм заряду від мережі", "Max utility charging current"}, scale: 0.1, unit: "A", def: []float64{60}},
	{program: "17", addr: 10104, text: text{"Напруга основного заряду", "Bulk charging voltage"}, scale: 0.1, unit: "V", def: []float64{28.4}},
	// The manual contradicts itself: 27.0 in the text, 27.6 in the picture.
	{program: "18", addr: 10103, text: text{"Напруга підтримання", "Floating charging voltage"}, scale: 0.1, unit: "V", def: []float64{27.0, 27.6}},
	{program: "19", addr: 20127, text: text{"Відключення при розряді батареї", "Low battery cut-off voltage"}, scale: 0.1, unit: "V", def: []float64{22.4}},
	{program: "20", addr: 20118, text: text{"SBU: перейти на мережу, коли батарея нижче", "SBU: switch to utility below"}, scale: 0.1, unit: "V", def: []float64{23.0}},
	{program: "21", addr: 20119, text: text{"SBU: повернутися на батарею, коли вище", "SBU: back to battery above"}, scale: 0.1, unit: "V", def: []float64{27.0}},
	{program: "30", addr: 10118, text: text{"Вирівнювання батареї", "Battery equalization"}, def: []float64{0}, guess: true, options: []invOption{
		{0, "EdS", text{"вимкнене", "disabled"}}, {1, "EEN", text{"увімкнене", "enabled"}}}},
	{addr: 20128, text: text{"Захист від високої напруги батареї", "Battery high voltage limit"}, scale: 0.1, unit: "V"},
}

var invSettingBlocks = [][2]int{{10101, 24}, {20101, 44}}

const invSettingsFresh = 30 * time.Second

// InverterSettings reads them on demand and remembers the last answer.
type InverterSettings struct {
	inverter *Inverter
	now      func() int64

	mu     sync.Mutex
	regs   map[int]uint16
	readAt int64     // wall clock, for display
	tried  time.Time // successful or not: opening the page many times must not slow down polling
	err    string
}

func (s *InverterSettings) get() (regs map[int]uint16, readAt int64, errText string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tried.IsZero() || time.Since(s.tried) > invSettingsFresh {
		regs, err := map[int]uint16{}, error(nil)
		for _, b := range invSettingBlocks {
			var data []uint16
			if data, err = s.inverter.raw(b[0], b[1]); err != nil {
				break
			}
			for i, x := range data {
				regs[b[0]+i] = x
			}
		}
		s.tried, s.err = time.Now(), ""
		if err != nil {
			s.err = err.Error()
		} else {
			s.regs, s.readAt = regs, s.now()
		}
	}
	return s.regs, s.readAt, s.err
}

func (x invSetting) json(raw uint16) map[string]any {
	out := map[string]any{
		"program": x.program, "register": x.addr, "raw": raw, "text": x.text, "unit": x.unit,
		"guess": x.guess, "value": nil, "option": nil, "default": nil, "changed": false,
	}
	if x.options != nil {
		opt := func(raw uint16) any {
			i := slices.IndexFunc(x.options, func(o invOption) bool { return o.raw == raw })
			if i < 0 {
				return map[string]any{"name": "?", "text": text{"невідоме значення", "unknown value"}}
			}
			return map[string]any{"name": x.options[i].name, "text": x.options[i].text}
		}
		out["option"] = opt(raw)
		if len(x.def) > 0 {
			out["default"] = opt(uint16(x.def[0]))
			out["changed"] = float64(raw) != x.def[0]
		}
		return out
	}
	v := math.Round(float64(raw)*x.scale*100) / 100
	out["value"] = v
	if len(x.def) > 0 {
		out["default"] = x.def
		out["changed"] = !slices.ContainsFunc(x.def, func(d float64) bool { return math.Abs(d-v) < 0.001 })
	}
	return out
}

func (a *App) inverterJson() map[string]any {
	regs, readAt, errText := a.invSettings.get()
	list := []map[string]any{}
	if regs != nil {
		for _, x := range invSettings {
			list = append(list, x.json(regs[x.addr]))
		}
	}
	active, journal := a.faultsJson()
	l := a.state.Get()
	return map[string]any{
		"online": a.state.online(l), "device": orNull(l.Device),
		"settings": list, "settingsRead": readAt, "settingsError": orNull(errText),
		"faults": active, "journal": journal,
	}
}
