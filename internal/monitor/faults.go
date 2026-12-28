package monitor

import (
	"fmt"
	"log"
	"slices"
	"strings"
)

const (
	faultConfirmPolls = 3 // switching between grid and battery may raise a flag for a moment
	faultRepeatMs     = 30 * 60_000
	faultsKeep        = 200
)

const (
	levelError   = "error"
	levelWarning = "warning"
	levelInfo    = "info" // normal in everyday use: shown while active, but no alert and no journal
)

// text is a phrase in both languages.
type text struct {
	Uk string `json:"uk"`
	En string `json:"en"`
}

func (t text) in(lang string) string { return pick(lang, t.Uk, t.En) }

type fault struct {
	Id    string `json:"id"`   // register.bit
	Code  string `json:"code"` // as on the inverter's screen; "" if the manual has no code
	Level string `json:"level"`
	Text  text   `json:"text"`
	Hint  text   `json:"hint"` // what the manual advises
}

type faultWord struct {
	addr  int
	level string
	bits  []fault
}

func (w faultWord) metric() string { return fmt.Sprintf("must_fault_word_%d", w.addr) }

func f(code, uk, en string) fault { return fault{Code: code, Text: text{uk, en}} }

func (x fault) hint(uk, en string) fault { x.Hint = text{uk, en}; return x }
func (x fault) info() fault              { x.Level = levelInfo; return x }

// faultWords: each bit of these registers is one fault. The codes and texts are from the manual of
// the 1212/2024/3024 series; the bits follow the order of its tables. The bit order comes from the
// esphome-must-inverter project and has not been seen with a real fault on this inverter.
var faultWords = []faultWord{
	{25261, levelError, []fault{
		f("01", "Вентилятор заблоковано (інвертор вимкнений)", "Fan is locked when inverter is off").hint("Замініть вентилятор", "Replace the fan"),
		f("02", "Перегрів трансформатора", "Inverter transformer over temperature").hint("Перевірте, чи не перекрито потік повітря і чи не зависока температура в приміщенні", "Check that the air flow is not blocked and the room is not too hot"),
		f("03", "Напруга батареї зависока", "Battery voltage is too high").hint("Припиніть заряджання батареї", "Stop charging the battery"),
		f("04", "Напруга батареї занизька", "Battery voltage is too low").hint("Зарядіть батарею", "Charge the battery"),
		f("05", "Коротке замикання на виході", "Output short circuited").hint("Перевірте проводку й від'єднайте несправне навантаження", "Check the wiring and remove the abnormal load"),
		f("06", "Вихідна напруга зависока", "Inverter output voltage is high").hint("Зменште навантаження", "Reduce the connected load"),
		f("07", "Перевантаження: час вийшов", "Overload time out").hint("Вимкніть частину приладів", "Switch off some equipment"),
		f("08", "Напруга шини зависока", "Inverter bus voltage is too high"),
		f("09", "Збій плавного пуску шини", "Bus soft start failed"),
		f("11", "Відмова головного реле", "Main relay failed"),
		f("21", "Помилка датчика вихідної напруги", "Inverter output voltage sensor error"),
		f("22", "Помилка датчика напруги мережі", "Inverter grid voltage sensor error"),
		f("23", "Помилка датчика вихідного струму", "Inverter output current sensor error"),
		f("24", "Помилка датчика струму мережі", "Inverter grid current sensor error"),
		f("25", "Помилка датчика струму навантаження", "Inverter load current sensor error"),
		f("26", "Перевищення струму мережі", "Inverter grid over current error"),
	}},
	{25262, levelError, []fault{
		f("27", "Перегрів радіатора", "Inverter radiator over temperature").hint("Перевірте, чи не перекрито потік повітря", "Check that the air flow is not blocked"),
		f("31", "Сонячний контролер: не той клас напруги батареї", "Solar charger battery voltage class error"),
		f("32", "Сонячний контролер: помилка датчика струму", "Solar charger current sensor error"),
		f("33", "Сонячний контролер: струм не регулюється", "Solar charger current is uncontrollable"),
		f("41", "Напруга мережі занизька", "Inverter grid voltage is low"),
		f("42", "Напруга мережі зависока", "Inverter grid voltage is high"),
		f("43", "Частота мережі занизька", "Inverter grid under frequency"),
		f("44", "Частота мережі зависока", "Inverter grid over frequency"),
		f("51", "Захист від надструму", "Inverter over current protection error").hint("Перезапустіть інвертор", "Restart the unit"),
		f("52", "Напруга шини занизька", "Inverter bus voltage is too low").hint("Перезапустіть інвертор", "Restart the unit"),
		f("53", "Збій плавного пуску", "Inverter soft start failed"),
		f("55", "Постійна напруга на виході", "Over DC voltage in AC output").hint("Перезапустіть інвертор", "Restart the unit"),
		f("56", "Батарея не під'єднана", "Battery connection is open").hint("Перевірте автомат і запобіжник батареї", "Check the battery breaker and fuse"),
		f("57", "Помилка датчика керування струмом", "Inverter control current sensor error"),
		f("58", "Вихідна напруга занизька", "Inverter output voltage is too low").hint("Зменште навантаження", "Reduce the connected load"),
	}},
	{25263, levelError, nil},
	{25265, levelWarning, []fault{
		f("61", "Вентилятор заблоковано", "Fan is locked when inverter is on"),
		f("62", "Вентилятор 2 заблоковано", "Fan 2 is locked when inverter is on"),
		f("63", "Батарею перезаряджено", "Battery is over-charged"),
		f("64", "Низький заряд батареї", "Low battery").hint("Зменште навантаження", "Reduce the connected load"),
		f("67", "Перевантаження", "Overload").hint("Вимкніть частину приладів", "Switch off some equipment"),
		f("70", "Вихідну потужність обмежено", "Output power derating"),
		f("72", "Заряд від сонця зупинено: низький заряд батареї", "Solar charger stops due to low battery"),
		f("73", "Заряд від сонця зупинено: зависока напруга панелей", "Solar charger stops due to high PV voltage"),
		f("74", "Заряд від сонця зупинено: перевантаження", "Solar charger stops due to over load"),
		f("75", "Перегрів сонячного контролера", "Solar charger over temperature"),
		f("76", "Немає зв'язку із сонячним контролером", "PV charger communication error"),
	}},
	{25266, levelWarning, nil},
	{15213, levelError, []fault{
		f("", "Сонячний контролер: апаратний захист", "Solar charger: hardware protection"),
		f("", "Сонячний контролер: надструм", "Solar charger: over current"),
		f("", "Сонячний контролер: помилка датчика струму", "Solar charger: current sensor error"),
		f("", "Сонячний контролер: перегрів", "Solar charger: over temperature"),
		f("", "Сонячний контролер: напруга панелей зависока", "Solar charger: PV voltage is too high"),
		f("", "Напруга сонячних панелей занизька: ніч або панелі не під'єднані", "Solar panel voltage is too low: night, or no panels connected").info(),
		f("", "Сонячний контролер: напруга батареї зависока", "Solar charger: battery voltage is too high"),
		f("", "Сонячний контролер: напруга батареї занизька", "Solar charger: battery voltage is too low"),
		f("", "Сонячний контролер: струм не регулюється", "Solar charger: current is uncontrollable"),
		f("", "Сонячний контролер: помилка параметрів", "Solar charger: parameter error"),
	}},
	{15214, levelWarning, []fault{
		f("", "Сонячний контролер: помилка вентилятора", "Solar charger: fan error"),
	}},
}

// bit describes a set bit, also one that is not documented.
func (w faultWord) bit(n int) fault {
	x := fault{}
	if n < len(w.bits) {
		x = w.bits[n]
	} else {
		x.Text = text{fmt.Sprintf("Невідомий код (регістр %d, біт %d)", w.addr, n), fmt.Sprintf("Unknown code (register %d, bit %d)", w.addr, n)}
	}
	if x.Level == "" {
		x.Level = w.level
	}
	x.Id = fmt.Sprintf("%d.%d", w.addr, n)
	return x
}

// activeFaults decodes the fault registers of one poll.
func activeFaults(v Values) []fault {
	out := []fault{}
	for _, w := range faultWords {
		raw, _ := v.num(w.metric())
		for n := range 16 {
			if uint16(raw)>>n&1 == 1 {
				out = append(out, w.bit(n))
			}
		}
	}
	return out
}

func faultById(id string) (fault, bool) {
	var addr, n int
	if _, err := fmt.Sscanf(id, "%d.%d", &addr, &n); err != nil || n < 0 || n > 15 {
		return fault{}, false
	}
	for _, w := range faultWords {
		if w.addr == addr {
			return w.bit(n), true
		}
	}
	return fault{}, false
}

// FaultEvent is a journal entry; End = 0 while the fault lasts.
type FaultEvent struct {
	Id       string `json:"id"`
	Start    int64  `json:"start"`
	End      int64  `json:"end,omitempty"`
	Notified bool   `json:"notified,omitempty"`
}

// FaultWatcher keeps the journal of faults and sends alerts.
type FaultWatcher struct {
	settings *Store[Settings]
	persist  *Store[Persisted]
	notify   func(string)
	now      func() int64
	pending  map[string]int // polls in a row that contradict the journal
}

// update is called after each successful poll. A register that was not read changes nothing.
func (w *FaultWatcher) update(v Values) {
	active := map[string]bool{}
	for _, x := range activeFaults(v) {
		active[x.Id] = x.Level != levelInfo
	}
	journal := w.persist.Get().Faults
	open := map[string]bool{}
	for _, e := range journal {
		if e.End == 0 {
			open[e.Id] = true
		}
	}
	var started, ended []string
	for _, word := range faultWords {
		if _, ok := v.num(word.metric()); !ok {
			continue
		}
		for n := range 16 {
			id := fmt.Sprintf("%d.%d", word.addr, n)
			if active[id] == open[id] {
				delete(w.pending, id)
				continue
			}
			w.pending[id]++
			if w.pending[id] < faultConfirmPolls {
				continue
			}
			delete(w.pending, id)
			if active[id] {
				started = append(started, id)
			} else {
				ended = append(ended, id)
			}
		}
	}
	if len(started)+len(ended) == 0 {
		return
	}

	now, s := w.now(), w.settings.Get()
	journal = slices.Clone(journal) // readers may hold the old one
	var msgs []string
	for _, id := range ended {
		x, _ := faultById(id)
		for i := range journal {
			if e := &journal[i]; e.Id == id && e.End == 0 {
				e.End = now
				log.Printf("inverter fault ended: %s %s", x.Code, x.Text.En)
				if e.Notified {
					msgs = append(msgs, "✅ "+s.msg("Минулося: ", "Cleared: ")+x.title(s.TgLang)+
						s.msg("\nТривало: ", "\nLasted: ")+fmtDuration(s, now-e.Start))
				}
			}
		}
	}
	for _, id := range started {
		x, _ := faultById(id)
		log.Printf("inverter fault: %s %s", x.Code, x.Text.En)
		// A fault that comes and goes must not flood the chat.
		recent := slices.ContainsFunc(journal, func(e FaultEvent) bool { return e.Id == id && e.Notified && now-e.Start < faultRepeatMs })
		e := FaultEvent{Id: id, Start: now, Notified: s.FaultAlert && !recent}
		journal = append(journal, e)
		if e.Notified {
			m := s.msg("⚠️ Попередження інвертора ", "⚠️ Inverter warning ")
			if x.Level == levelError {
				m = s.msg("🛑 Помилка інвертора ", "🛑 Inverter fault ")
			}
			m += fmtTime(now) + "\n" + x.title(s.TgLang)
			if h := x.Hint.in(s.TgLang); h != "" {
				m += "\n👉 " + h
			}
			msgs = append(msgs, m)
		}
	}
	journal = journal[max(0, len(journal)-faultsKeep):]
	w.persist.Update(func(p *Persisted) { p.Faults = journal })
	if len(msgs) > 0 {
		w.notify(strings.Join(msgs, "\n\n"))
	}
}

func (x fault) title(lang string) string {
	if x.Code == "" {
		return x.Text.in(lang)
	}
	return x.Code + " — " + x.Text.in(lang)
}

// faultsJson: what is active now, and the journal, newest first.
func (a *App) faultsJson() (active []fault, journal []map[string]any) {
	l := a.state.Get()
	active, journal = []fault{}, []map[string]any{}
	if a.state.online(l) {
		active = activeFaults(l.Values)
	}
	for _, e := range slices.Backward(a.persist.Get().Faults) {
		if x, ok := faultById(e.Id); ok {
			journal = append(journal, map[string]any{"fault": x, "start": e.Start, "end": e.End})
		}
	}
	return
}
