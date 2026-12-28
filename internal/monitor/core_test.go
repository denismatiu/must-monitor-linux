package monitor

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const testWall = int64(1_800_000_000_000)

func ptr[T any](v T) *T { return &v }

func near(t *testing.T, what string, got, want, eps float64) {
	t.Helper()
	if !(math.Abs(got-want) <= eps) {
		t.Errorf("%s = %v, want %v ± %v", what, got, want, eps)
	}
}

func absent(t *testing.T, v Values, k string) {
	t.Helper()
	if x, ok := v[k]; ok {
		t.Errorf("%s = %v, want absent", k, x)
	}
}

// ---------- Modbus ----------

type fakePort struct {
	chunks  [][]byte // answer to the next request
	queue   [][]byte
	written [][]byte
}

func (p *fakePort) Close() error                       { return nil }
func (p *fakePort) SetReadTimeout(time.Duration) error { return nil }
func (p *fakePort) Write(b []byte) (int, error) {
	p.written = append(p.written, slices.Clone(b))
	p.queue = append(p.queue, p.chunks...)
	return len(b), nil
}
func (p *fakePort) Read(b []byte) (int, error) {
	if len(p.queue) == 0 {
		time.Sleep(time.Millisecond)
		return 0, nil
	}
	n := copy(b, p.queue[0])
	p.queue = p.queue[1:]
	return n, nil
}

func frame(slave byte, words ...uint16) []byte {
	b := []byte{slave, 3, byte(len(words) * 2)}
	for _, w := range words {
		b = append(b, byte(w>>8), byte(w))
	}
	c := crc16(b)
	return append(b, byte(c), byte(c>>8))
}

func TestCrc(t *testing.T) {
	if c := crc16([]byte{1, 3, 0, 0, 0, 10}); c != 0xCDC5 {
		t.Errorf("crc = %x", c)
	}
	if c := crc16(nil); c != 0xFFFF {
		t.Errorf("empty crc = %x", c)
	}
}

func TestReadHolding(t *testing.T) {
	// stale bytes from an earlier answer must be dropped
	p := &fakePort{chunks: [][]byte{frame(4, 0x1234, 0xFFFF)}, queue: [][]byte{{9, 9, 9}}}
	got, err := readHolding(p, 4, 25201, 2)
	if err != nil || !slices.Equal(got, []uint16{0x1234, 0xFFFF}) {
		t.Fatalf("got %v, %v", got, err)
	}
	want := []byte{4, 3, 0x62, 0x71, 0, 2}
	c := crc16(want)
	if want = append(want, byte(c), byte(c>>8)); !slices.Equal(p.written[0], want) {
		t.Errorf("request % x, want % x", p.written[0], want)
	}
	f := frame(4, 1, 2, 3)
	got, err = readHolding(&fakePort{chunks: [][]byte{f[:3], f[3:7], f[7:]}}, 4, 0, 3)
	if err != nil || !slices.Equal(got, []uint16{1, 2, 3}) {
		t.Errorf("split: %v, %v", got, err)
	}
}

func TestReadHoldingErrors(t *testing.T) {
	bad := frame(4, 1)
	bad[len(bad)-1]++
	for want, c := range map[string]struct {
		answer []byte
		count  int
	}{
		"crc": {bad, 1}, "header": {frame(5, 1), 1}, "exception code 2": {[]byte{4, 0x83, 2, 0, 0}, 5}, "timeout": {nil, 1},
	} {
		start := time.Now()
		_, err := readHolding(&fakePort{chunks: [][]byte{c.answer}}, 4, 0, c.count)
		if err == nil || !strings.Contains(err.Error(), want) || !isModbusErr(err) {
			t.Errorf("want %q, got %v", want, err)
		}
		if want != "timeout" && time.Since(start) > time.Second {
			t.Errorf("%s: should return fast", want)
		}
	}
}

// ---------- registers ----------

func TestRegValue(t *testing.T) {
	near(t, "unsigned", reg{scale: 1}.value(65485), 65485, 0)
	near(t, "signed", reg{scale: 1, signed: true}.value(65485), -51, 0)
	near(t, "min", reg{scale: 1, signed: true}.value(0x8000), -32768, 0)
	near(t, "scaled", reg{scale: 0.1, signed: true}.value(0xFFE7), -2.5, 1e-9)
}

func TestDecodeRegs(t *testing.T) {
	data := make([]uint16, invCount)
	data[25247-invStart], data[25248-invStart] = 3, 25
	data[25205-invStart] = 512
	data[25214-invStart] = 0xFF00
	out := Values{}
	decodeRegs(inverterRegs, inverterEnergyRegs, invStart, data, out) // also: no address is out of range
	near(t, "energy", out["must_battery_discharge_energy_kwh_total"], 3002.5, 1e-9)
	near(t, "volts", out["must_battery_voltage_volts"], 51.2, 1e-9)
	near(t, "grid", out["must_grid_power_watts"], -256, 0)
	decodeRegs(chargerRegs, chargerEnergyRegs, chgStart, make([]uint16, chgCount), out)
	if want := len(inverterRegs) + len(inverterEnergyRegs) + len(chargerRegs) + len(chargerEnergyRegs); len(out) != want {
		t.Errorf("%d values, want %d: duplicate names?", len(out), want)
	}
}

func TestSocEstimate(t *testing.T) {
	for v, want := range map[float64]float64{0: 0, 20: 0, 22: 5, 24: 10, 8 * 3.26: 50, 27.2: 100, 30: 100} {
		near(t, "soc", socEstimate(v), want, 1e-9)
	}
	if !math.IsNaN(socEstimate(math.NaN())) {
		t.Error("NaN volts must give NaN")
	}
	prev := -1.0
	for v := 18.0; v < 30; v += 0.05 {
		if s := socEstimate(v); s < prev {
			t.Fatalf("not monotonic at %v", v)
		} else {
			prev = s
		}
	}
}

// ---------- battery / derive ----------

type rig struct {
	*Deriver
	settings *Store[Settings]
	persist  *Store[Persisted]
}

func newRig() *rig {
	s, p := &Store[Settings]{v: defaultSettings()}, &Store[Persisted]{}
	return &rig{&Deriver{newBattery(s, p), newOutage(), func() []Row { return nil }}, s, p}
}

func (r *rig) saved(soc float64, ts int64) {
	r.persist.Update(func(p *Persisted) { p.SocEnergy, p.SocEnergyTs = &soc, ts })
}

func (r *rig) at(raw Values, uptime int64, grid bool) Values {
	return r.apply(raw, uptime, testWall, &grid, 0)
}

func raw(batteryW float64, over ...Values) Values {
	v := Values{
		"must_battery_power_watts": batteryW, "must_battery_voltage_volts": 26, "must_battery_current_amps": batteryW / 26,
		"must_load_power_watts": 300, "must_grid_power_watts": 0, "must_work_state": 2, "must_pv_power_watts": 0,
	}
	for _, o := range over {
		for k, x := range o {
			v[k] = x
		}
	}
	return v
}

func volts(v float64) Values { return Values{"must_battery_voltage_volts": v} }

// real HBP18 registers in Bypass while charging from the grid
func bypass(over ...Values) Values {
	return raw(-988, append([]Values{{
		"must_work_state": 4, "must_load_power_watts": -526, "must_load_current_amps": 2.3,
		"must_grid_power_watts": -541, "must_inverter_power_watts": -1066,
		"must_battery_current_amps": -36, "must_battery_voltage_volts": 27.4, "must_grid_voltage_volts": 229,
	}}, over...)...)
}

func TestChargeSign(t *testing.T) {
	r := newRig()
	near(t, "default", r.at(raw(-800), 0, true)["must_battery_charge_power_watts"], 800, 0)
	r.settings.Update(func(s *Settings) { s.BatterySignManual = 1 })
	near(t, "manual", r.at(raw(-800), 0, true)["must_battery_charge_power_watts"], -800, 0)
}

func TestLearnsSign(t *testing.T) {
	r := newRig()
	learned := func() int { return r.settings.Get().BatterySignLearned }
	noPv := raw(441)
	delete(noPv, "must_pv_power_watts")
	for i := range int64(5) {
		r.at(noPv, i*5000, false)
		r.at(raw(441), i*5000, true)
	}
	if learned() != 0 {
		t.Error("must not learn without PV data or with the grid on")
	}
	r.settings.Update(func(s *Settings) { s.BatterySignLearned = 1 })
	r.at(raw(441), 0, false)
	r.at(raw(441), 5000, false)
	if learned() != 1 {
		t.Error("needs 3 votes")
	}
	r.at(raw(441), 10_000, false)
	if learned() != -1 {
		t.Error("discharge must be learned as -1")
	}
}

func TestEnergySoc(t *testing.T) {
	r := newRig()
	r.saved(80, testWall)
	var v Values
	for i := range int64(361) { // 600 W for 30 min = 300 Wh = 10% of 3 kWh
		v = r.at(raw(600), i*5000, false)
	}
	near(t, "discharge", v["must_battery_soc_energy_percent"], 70, 0.01)

	r = newRig()
	r.saved(10, testWall)
	for i := range int64(721) { // 1 h at 1000 W * 0.95
		v = r.at(raw(-1000, volts(25)), i*5000, true)
	}
	near(t, "charge", v["must_battery_soc_energy_percent"], 41.667, 0.05)

	r = newRig()
	r.saved(80, testWall)
	r.at(raw(600), 0, false)
	near(t, "gap", r.at(raw(600), 600_000, false)["must_battery_soc_energy_percent"], 80, 1e-9)
}

func TestRecalibratesWhenFull(t *testing.T) {
	r := newRig()
	r.saved(60, testWall)
	var v Values
	for i := range int64(13) {
		v = r.at(raw(-20, volts(27.2)), i*30_000, true)
		if i == 8 && v["must_battery_soc_energy_percent"] > 70 {
			t.Error("full after 4 min: too early")
		}
	}
	near(t, "soc", v["must_battery_soc_energy_percent"], 100, 0)
}

func TestSocSeed(t *testing.T) {
	const k = "must_battery_soc_energy_percent"
	r := newRig()
	r.saved(42, testWall-60_000)
	near(t, "fresh counter", r.at(raw(0), 0, false)[k], 42, 0)
	r = newRig()
	r.saved(42, testWall-3*3600_000)
	v := r.at(raw(0), 0, false)
	near(t, "stale at rest", v[k], v["must_battery_soc_estimate_percent"], 0)
	r = newRig()
	r.saved(74.5, testWall-15*3600_000)
	near(t, "stale while charging", r.at(raw(-900, volts(28.3)), 0, true)[k], 74.5, 0.01)
	// fresh install while charging: voltage says 100%, so wait for rest
	r = newRig()
	absent(t, r.at(bypass(), 0, true), k)
	if _, ok := r.at(raw(-10, volts(26.6)), 5000, true)[k]; !ok {
		t.Error("should start at rest")
	}
	r.battery.reset()
	if r.persist.Get().SocEnergy != nil {
		t.Error("reset must drop the saved counter")
	}
}

func TestEstimates(t *testing.T) {
	r := newRig()
	r.saved(60, testWall)
	v := r.at(raw(143, Values{"must_load_power_watts": 100}), 0, false)
	near(t, "runtime by drain, not load", v["must_battery_runtime_seconds"], 0.5*3000/143*3600, 60)
	near(t, "by voltage", v["must_battery_runtime_voltage_seconds"], (v["must_battery_soc_estimate_percent"]-10)/100*3000/143*3600, 60)
	absent(t, v, "must_battery_time_to_full_seconds")

	r = newRig()
	r.saved(50, testWall)
	v = r.at(raw(-950, volts(26.5)), 0, true)
	near(t, "time to full", v["must_battery_time_to_full_seconds"], 1500/(950*0.95)*3600, 60)
	absent(t, v, "must_battery_runtime_seconds")
	absent(t, v, "must_battery_runtime_voltage_seconds")

	v = Values{"must_battery_soc_percent": 60, "must_battery_charge_power_watts": -1000}
	newRig().battery.estimates(v, 0, 250, true)
	near(t, "outage average", v["must_battery_runtime_seconds"], 0.5*3000/250*3600, 1)
	near(t, "basis", v["must_battery_runtime_basis"], 1, 0)
}

func TestGlitches(t *testing.T) {
	v := Values{"must_load_power_watts": 99999, "must_inverter_power_watts": -120, "must_battery_power_watts": 32000, "must_load_percent": 65000}
	sanitize(v)
	near(t, "ok value", v["must_inverter_power_watts"], -120, 0)
	for _, k := range []string{"must_load_power_watts", "must_battery_power_watts", "must_load_percent"} {
		if !math.IsNaN(v[k]) {
			t.Errorf("%s = %v", k, v[k])
		}
	}
	v = newRig().at(raw(99999), 0, false)
	absent(t, v, "must_battery_charge_power_watts")
	absent(t, v, "must_battery_soc_energy_percent")
	near(t, "soc", v["must_battery_soc_percent"], v["must_battery_soc_estimate_percent"], 0)
}

func TestLoadAndGridImport(t *testing.T) {
	r := newRig()
	v := r.at(bypass(), 0, true)
	near(t, "bypass load", v["must_load_power_watts"], 526, 0)
	near(t, "import", v["must_grid_import_watts"], 1066+526, 0)
	v = r.at(bypass(Values{"must_load_power_watts": 0, "must_load_current_amps": 0, "must_inverter_power_watts": -1100, "must_grid_power_watts": -1118}), 0, true)
	near(t, "charger only", v["must_grid_import_watts"], 1100, 0)
	v = r.at(bypass(Values{"must_load_power_watts": 0}), 0, true)
	if !math.IsNaN(v["must_load_power_watts"]) || v["must_load_power_unmeasured"] != 1 {
		t.Error("0 W with current must be unmeasured")
	}
	v = r.at(raw(0, Values{"must_load_power_watts": -51}), 0, false)
	near(t, "switchover", v["must_load_power_watts"], 0, 0)
	near(t, "negated", r.at(raw(0, Values{"must_grid_power_watts": -858}), 0, true)["must_grid_import_watts"], 858, 0)
	near(t, "never negative", r.at(raw(0, Values{"must_grid_power_watts": 22}), 0, true)["must_grid_import_watts"], 0, 0)
}

// ---------- outage ----------

func outageValues(load, charge, soc float64) Values {
	return Values{"must_load_power_watts": load, "must_battery_charge_power_watts": charge,
		"must_battery_soc_percent": soc, "must_battery_soc_energy_percent": soc}
}

func TestOutageAverages(t *testing.T) {
	none := func() []Row { return nil }
	off, on := ptr(false), ptr(true)
	o := newOutage()
	v := outageValues(300, -400, 80)
	o.apply(v, 0, on, testWall, none)
	absent(t, v, "must_outage_load_avg_watts")
	var drain float64
	var long bool
	for i := range 241 { // 10 min at 100 W, then 10 min at 500 W
		load := 100.0
		if i >= 120 {
			load = 500
		}
		v = outageValues(load, -(load + 50), 80-float64(i)*0.1)
		drain, long = o.apply(v, int64(i)*5000, off, testWall, none)
		if i == 60 && long {
			t.Error("5 min is too short to use the average")
		}
	}
	if !long {
		t.Error("20 min must be long enough")
	}
	near(t, "load", v["must_outage_load_avg_watts"], 300, 5)
	near(t, "drain", drain, 350, 5)
	near(t, "soc used", v["must_outage_soc_used_percent"], 24, 0.01)
	near(t, "energy", v["must_outage_energy_wh"], 350.0*20/60, 3)

	o.apply(outageValues(0, 300, 80), 1_300_000, on, testWall, none)
	v = outageValues(100, -150, 80)
	o.apply(v, 1_400_000, off, testWall+3_600_000, none)
	absent(t, v, "must_outage_load_avg_watts")
	near(t, "new outage", v["must_outage_soc_used_percent"], 0, 0)
}

func TestOutageSeedsFromHistory(t *testing.T) {
	s0 := float64(testWall / 1000)
	row := func(ts, load, charge, soc float64) Row {
		r := newRow(ts)
		r[col("must_load_power_watts")], r[col("must_battery_charge_power_watts")], r[col("must_battery_soc_energy_percent")] = load, charge, soc
		return r
	}
	rows := []Row{row(s0-30, 900, 500, 60)}
	for i := range 41 {
		rows = append(rows, row(s0+float64(i)*30, 200, -260, 90-float64(i)*0.25))
	}
	v := outageValues(200, -260, 79)
	drain, long := newOutage().apply(v, 0, ptr(false), testWall, func() []Row { return rows })
	if !long {
		t.Error("20 min of history must count")
	}
	near(t, "load", v["must_outage_load_avg_watts"], 200, 0.01)
	near(t, "drain", drain, 260, 0.01)
	near(t, "soc used", v["must_outage_soc_used_percent"], 11, 0.01)
}

// ---------- grid ----------

type gridRig struct {
	*GridWatcher
	at     int64
	events []GridChange
}

func newGridRig(p Persisted) *gridRig {
	r := &gridRig{at: testWall}
	now := func() int64 { return r.at }
	r.GridWatcher = newGridWatcher(newState(now, 7), &Store[Persisted]{v: p}, now, func(c GridChange) { r.events = append(r.events, c) })
	return r
}

func (r *gridRig) feed(volts ...float64) {
	for _, v := range volts {
		r.update(Values{"must_grid_voltage_volts": v})
		r.at += 5000
	}
}

func TestGridWatcher(t *testing.T) {
	r := newGridRig(Persisted{})
	r.feed(225)
	if on := r.persist.Get().GridOn; on == nil || !*on || len(r.events) != 0 {
		t.Error("the first reading sets the state silently")
	}

	since := testWall - 3600_000
	r = newGridRig(Persisted{GridOn: ptr(true), GridSince: since})
	r.feed(0, 0, 225, 0, 0)
	if len(r.events) != 0 {
		t.Error("dips must be ignored")
	}
	r.feed(0)
	if len(r.events) != 1 {
		t.Fatalf("events: %v", r.events)
	}
	if e := r.events[0]; e.On || e.At != testWall+15_000 || e.PrevSince != since || e.UnseenSince != 0 {
		t.Errorf("event %+v", e)
	}
	if l := r.state.Get(); *l.GridOn || l.GridSince != testWall+15_000 || *r.persist.Get().GridOn {
		t.Error("state not updated")
	}

	r = newGridRig(Persisted{GridOn: ptr(false)})
	r.feed(160, 160, 160, 160)
	if len(r.events) != 0 {
		t.Error("160 V while off: stays off")
	}
	r.feed(180, 180, 180, 155, 155, 155, 155)
	if len(r.events) != 1 || !r.events[0].On {
		t.Errorf("hysteresis: %v", r.events)
	}
}

func TestGridGap(t *testing.T) {
	r := newGridRig(Persisted{GridOn: ptr(false), GridSince: testWall - 7200_000, GridLastSeen: testWall})
	r.feed(0)
	r.at = testWall + 15*3600_000
	r.feed(228, 228, 228)
	if len(r.events) != 1 || r.events[0].UnseenSince != testWall {
		t.Fatalf("events: %+v", r.events)
	}
	if m := gridMessage(defaultSettings(), r.events[0], false); !strings.Contains(m, "помічено") || strings.Contains(m, "Не було") {
		t.Error(m)
	}
	// unchanged state after the gap clears it
	r = newGridRig(Persisted{GridOn: ptr(true), GridLastSeen: testWall - 3600_000})
	r.feed(225, 0, 0, 0)
	if len(r.events) != 1 || r.events[0].UnseenSince != 0 {
		t.Errorf("events: %+v", r.events)
	}
}

func TestGridMessages(t *testing.T) {
	check := func(m string, want, not []string) {
		t.Helper()
		for _, s := range want {
			if !strings.Contains(m, s) {
				t.Errorf("no %q in %q", s, m)
			}
		}
		for _, s := range not {
			if strings.Contains(m, s) {
				t.Errorf("unexpected %q in %q", s, m)
			}
		}
	}
	s := defaultSettings()
	check(gridMessage(s, GridChange{At: testWall, PrevSince: testWall - 7200_000, Values: Values{"must_load_power_watts": math.NaN()}}, false),
		[]string{"Було: 2 год 0 хв"}, []string{"NaN", "🔋"})
	check(gridMessage(s, GridChange{On: true, At: testWall, Values: Values{"must_battery_soc_percent": 55.4, "must_battery_voltage_volts": 26.1,
		"must_outage_soc_used_percent": 12, "must_outage_energy_wh": 360, "must_outage_load_avg_watts": 240}}, true),
		[]string{"≈", "~55% · 26.1 V", "Витрачено: 12% · 0.36 kWh", "Сер. навантаження: 240 W"}, []string{"Не було"})
	s.TgLang = "en"
	check(gridMessage(s, GridChange{At: testWall, PrevSince: testWall - 90*60_000, Values: Values{"must_battery_soc_percent": 80,
		"must_load_power_watts": 300, "must_battery_charge_power_watts": -350, "must_battery_soc_energy_percent": 80, "must_battery_soc_estimate_percent": 45}}, false),
		[]string{"🔴 Grid lost at ", "Was on for: 1 h 30 min", "Load 300 W", "runtime: 6 h 0 min (by voltage ≈ 3 h 0 min)"}, []string{"Світло"})
}

func TestLinkWatcher(t *testing.T) {
	var msgs []string
	now := testWall
	w := &LinkWatcher{settings: &Store[Settings]{v: defaultSettings()}, notify: func(s string) { msgs = append(msgs, s) }, now: func() int64 { return now }}
	w.update(0)
	w.update(testWall)
	now += 60_000
	w.update(testWall)
	if len(msgs) != 0 {
		t.Error("too early")
	}
	now += 3 * 60_000
	w.update(testWall)
	w.update(testWall)
	if len(msgs) != 1 {
		t.Fatalf("want one alert: %q", msgs)
	}
	w.update(now)
	if len(msgs) != 2 || !strings.HasPrefix(msgs[1], "✅") {
		t.Errorf("%q", msgs)
	}
}

// ---------- clock ----------

func TestClock(t *testing.T) {
	good := int64(clockFloorMs + 1_000_000)
	wall := int64(1000) // 1970: no RTC
	p := &Store[Persisted]{v: Persisted{ClockLastGood: good}}
	c := newClockAt(p, func() int64 { return wall })
	if n := c.Now(); !c.Approximate() || n < good || n > good+5000 {
		t.Errorf("now = %d", n)
	}
	c.Save()
	if p.Get().ClockLastGood != good {
		t.Error("an approximate time must not be saved")
	}
	wall = good + 60_000
	if c.Now() != wall || c.Approximate() {
		t.Error("must follow the system clock after sync")
	}
	c.Save()
	if p.Get().ClockLastGood != wall {
		t.Error("not saved")
	}
}

// ---------- sysfs ----------

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, s := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadDeviceBattery(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"AC/type": "Mains", "AC/online": "0", "mouse/type": "Battery", "mouse/scope": "Device", "mouse/capacity": "5"})
	if _, _, ok := readDeviceBattery(dir); ok {
		t.Error("a mouse is not the computer's battery")
	}
	writeFiles(t, dir, map[string]string{"BAT0/type": "Battery", "BAT0/capacity": "73", "BAT0/status": "Discharging"})
	if p, plugged, ok := readDeviceBattery(dir); p != 73 || plugged || !ok {
		t.Error(p, plugged, ok)
	}
	writeFiles(t, dir, map[string]string{"AC/online": "1"})
	if _, plugged, _ := readDeviceBattery(dir); !plugged {
		t.Error("AC online = plugged")
	}
}

func TestFindSerialPorts(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(root, "class/tty"), 0o755)
	for tty, id := range map[string][2]string{"ttyUSB0": {"0403", "6001"}, "ttyUSB1": {"1a86", "7523"}, "ttyUSB2": {"dead", "beef"}} {
		usb := "devices/usb-" + tty
		writeFiles(t, root, map[string]string{usb + "/idVendor": id[0], usb + "/idProduct": id[1], usb + "/if0/" + tty + "/tty/" + tty + "/dev": ""})
		node := filepath.Join(root, usb, "if0", tty)
		os.Symlink(node, filepath.Join(node, "tty", tty, "device"))
		os.Symlink(filepath.Join(node, "tty", tty), filepath.Join(root, "class/tty", tty))
	}
	got := findSerialPorts(root)
	if len(got) != 2 || got[0].path != "/dev/ttyUSB1" || got[1].path != "/dev/ttyUSB0" || !strings.HasPrefix(got[0].desc, "CH340 1a86:7523") {
		t.Errorf("%+v", got)
	}
}
