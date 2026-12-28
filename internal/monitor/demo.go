package monitor

import (
	"math"
	"time"
)

// Demo mode: a simulated inverter behind the same Modbus code, so everything can be tried without
// hardware. The grid goes off 2 minutes after start, then toggles every 5 minutes.
type demoPort struct {
	start time.Time
	reply []byte
}

func demoOpener() Opener {
	start := time.Now()
	return func() (Port, string, error) { return &demoPort{start: start}, "DEMO", nil }
}

func (p *demoPort) Close() error                       { return nil }
func (p *demoPort) SetReadTimeout(time.Duration) error { return nil }

func (p *demoPort) Read(b []byte) (int, error) {
	n := copy(b, p.reply)
	p.reply = p.reply[n:]
	return n, nil
}

func (p *demoPort) Write(req []byte) (int, error) {
	addr, count := int(req[2])<<8|int(req[3]), int(req[4])<<8|int(req[5])
	regs := demoRegisters(time.Now(), demoGridOn(time.Since(p.start)))
	p.reply = []byte{req[0], 3, byte(count * 2)}
	for i := range count {
		x := regs[addr+i]
		p.reply = append(p.reply, byte(x>>8), byte(x))
	}
	crc := crc16(p.reply)
	p.reply = append(p.reply, byte(crc), byte(crc>>8))
	return len(req), nil
}

func demoGridOn(up time.Duration) bool {
	return up < 2*time.Minute || int((up-2*time.Minute)/(5*time.Minute))%2 == 1
}

// demoFlow returns plausible load, PV and battery (positive = charging) power at a moment.
func demoFlow(t time.Time, gridOn bool) (load, pv, charge float64) {
	s := float64(t.Unix())
	load = 260 + 60*math.Sin(s/700) + 25*math.Sin(s/37)
	if t.Unix()/600%7 == 0 {
		load += 900 // a kettle now and then
	}
	hour := float64(t.Hour()) + float64(t.Minute())/60
	pv = max(0, 650*math.Sin((hour-7)/11*math.Pi)) * (0.85 + 0.15*math.Sin(s/300))
	if hour < 7 || hour > 18 {
		pv = 0
	}
	if gridOn {
		return load, pv, 420 + pv
	}
	return load, pv, pv - load*1.12 - 30
}

func demoRegisters(t time.Time, gridOn bool) map[int]uint16 {
	load, pv, charge := demoFlow(t, gridOn)
	s16 := func(x float64) uint16 { return uint16(int16(math.Round(x))) }
	volts := 26.2 + charge/1500
	r := map[int]uint16{
		25201: 2, 25205: uint16(volts * 10), 25206: 2300, 25208: 3800,
		25212: uint16(load / 230 * 10), 25213: s16(load * 1.05), 25215: s16(load), 25216: s16(load / 18),
		25225: 5000, 25233: 38, 25234: 45, 25235: 36,
		25247: 0, 25248: 3120, 25249: 1, 25250: 4210, 25253: 1, 25254: 6650,
		25273: s16(-charge), 25274: s16(-charge / volts), // negative = charging, as on HBP18
		15201: 2, 15205: uint16(pv / 6 * 0.8), 15207: uint16(pv / volts * 10), 15208: uint16(pv), 15209: 33,
		15217: 0, 15218: 2480,
		// made-up settings
		10103: 270, 10104: 282, 10108: 600, 20102: 2300, 20103: 5000, 20109: 3, 20111: 2, 20118: 230,
		20119: 270, 20125: 600, 20127: 224, 20128: 300, 20143: 2,
	}
	if pv == 0 {
		r[15213] = 1 << 5 // PV voltage is too low
	}
	if gridOn {
		bridge := charge - pv
		r[25201] = 4
		r[25207] = uint16(2290 + 40*math.Sin(float64(t.Unix())/200))
		r[25226] = 5000
		r[25213], r[25214], r[25215] = s16(-bridge), s16(load-bridge), s16(-load)
	}
	return r
}

// seedDemo fills the whole retention period with history: a couple of outages a day, and one hole.
func seedDemo(a *App) {
	now := a.clock.Now()
	hour := int64(3600_000)
	days := a.state.retentionMs / (24 * hour)
	var outages [][2]int64
	for d := days - 1; d >= 0; d-- {
		end := now - d*24*hour
		if d%5 != 4 { // some days are quiet
			outages = append(outages, [2]int64{end - 17*hour, end - (15-d%3)*hour})
		}
		outages = append(outages, [2]int64{end - 7*hour, end - 5*hour})
	}
	soc := 88.0
	var rows []Row
	next := 0
	for ts := now - days*24*hour + hour; ts < now-30_000; ts += 30_000 {
		if t := now - ts; t > 60*hour && t < 68*hour {
			continue // the computer was off
		}
		for next < len(outages) && ts >= outages[next][1] {
			next++
		}
		gridOn := next == len(outages) || ts < outages[next][0]
		t := time.UnixMilli(ts)
		load, pv, charge := demoFlow(t, gridOn)
		if soc >= 100 && charge > 0 {
			charge = 0
		}
		soc = max(min(soc+charge*30/3600/3000*100, 100), 12)
		r := newRow(float64(ts / 1000))
		set := func(k string, x float64) { r[col(k)] = x }
		volts := 26.2 + charge/1500
		set("must_load_power_watts", load)
		set("must_load_power_max_watts", load*1.2)
		set("must_pv_power_watts", pv)
		set("must_battery_power_watts", -charge)
		set("must_battery_charge_power_watts", charge)
		set("must_battery_charge_current_amps", charge/volts)
		set("must_battery_voltage_volts", volts)
		set("must_grid_voltage_volts", 0)
		set("must_grid_import_watts", 0)
		if gridOn {
			set("must_grid_voltage_volts", 229+4*math.Sin(float64(ts)/200_000))
			set("must_grid_import_watts", load+max(charge-pv, 0))
		}
		set("must_battery_soc_estimate_percent", socEstimate(volts))
		set("must_battery_soc_energy_percent", soc)
		set("must_load_power_unmeasured", 0)
		rows = append(rows, r)
	}
	a.state.loadHistory(rows)
	a.store.rewriteFromState()
	for _, o := range outages {
		a.events.add(o[0], false)
		a.events.add(o[1], true)
	}
	a.persist.Update(func(p *Persisted) {
		p.Faults = []FaultEvent{{Id: "25265.4", Start: now - 50*hour, End: now - 50*hour + 95_000}, {Id: "25261.6", Start: now - 27*hour, End: now - 27*hour + 240_000}}
	})
	a.battery.restore(min(soc, 82), now)
	since := outages[len(outages)-1][1]
	on := true
	a.persist.Update(func(p *Persisted) { p.GridOn, p.GridSince, p.GridLastSeen = &on, since, now })
	a.grid = newGridWatcher(a.state, a.persist, a.clock.Now, a.onGridChange)
}
