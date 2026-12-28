package monitor

import (
	"fmt"
	"math"
)

// Values maps a metric name to its value. NaN means "present but unknown".
type Values map[string]float64

// num returns a value only if it is there and is not NaN.
func (v Values) num(k string) (float64, bool) {
	x, ok := v[k]
	return x, ok && !math.IsNaN(x)
}

func (v Values) numOr(k string, def float64) float64 {
	if x, ok := v.num(k); ok {
		return x
	}
	return def
}

type reg struct {
	name   string
	addr   int
	scale  float64
	signed bool
}

func (r reg) value(raw uint16) float64 {
	if r.signed {
		return float64(int16(raw)) * r.scale
	}
	return float64(raw) * r.scale
}

// energyReg is a pair of registers: MWh, then 0.1 kWh.
type energyReg struct {
	name    string
	mwhAddr int
}

const (
	modbusSlave  = 4
	baudRate     = 19200
	batteryCells = 8

	invStart = 25201
	invCount = 75
	chgStart = 15201
	chgCount = 21
)

var inverterRegs = []reg{
	{"must_work_state", 25201, 1, false},
	{"must_battery_voltage_volts", 25205, 0.1, false},
	{"must_inverter_voltage_volts", 25206, 0.1, false},
	{"must_grid_voltage_volts", 25207, 0.1, false},
	{"must_bus_voltage_volts", 25208, 0.1, false},
	{"must_inverter_current_amps", 25210, 0.1, false},
	{"must_grid_current_amps", 25211, 0.1, false},
	{"must_load_current_amps", 25212, 0.1, false},
	{"must_inverter_power_watts", 25213, 1, true},
	{"must_grid_power_watts", 25214, 1, true},
	{"must_load_power_watts", 25215, 1, true},
	{"must_load_percent", 25216, 1, true},
	{"must_inverter_frequency_hertz", 25225, 0.01, false},
	{"must_grid_frequency_hertz", 25226, 0.01, false},
	{"must_ac_radiator_temp_celsius", 25233, 1, false},
	{"must_transformer_temp_celsius", 25234, 1, false},
	{"must_dc_radiator_temp_celsius", 25235, 1, false},
	{"must_battery_power_watts", 25273, 1, true},
	{"must_battery_current_amps", 25274, 1, true},
	{"must_fault_word_25261", 25261, 1, false},
	{"must_fault_word_25262", 25262, 1, false},
	{"must_fault_word_25263", 25263, 1, false},
	{"must_fault_word_25265", 25265, 1, false},
	{"must_fault_word_25266", 25266, 1, false},
}

var inverterEnergyRegs = []energyReg{
	{"must_battery_discharge_energy_kwh_total", 25247},
	{"must_grid_buy_energy_kwh_total", 25249},
	{"must_load_energy_kwh_total", 25253},
}

var chargerRegs = []reg{
	{"must_pv_charger_state", 15201, 1, false},
	{"must_pv_voltage_volts", 15205, 0.1, false},
	{"must_pv_charger_current_amps", 15207, 0.1, false},
	{"must_pv_power_watts", 15208, 1, false},
	{"must_pv_charger_temp_celsius", 15209, 1, false},
	{"must_fault_word_15213", 15213, 1, false},
	{"must_fault_word_15214", 15214, 1, false},
}

var chargerEnergyRegs = []energyReg{{"must_pv_energy_kwh_total", 15217}}

var workStates = map[int]string{
	0: "PowerOn", 1: "SelfTest", 2: "OffGrid", 3: "GridTie", 4: "Bypass", 5: "Stop", 6: "GridCharging",
}

func workStateName(ws int) string {
	if s, ok := workStates[ws]; ok {
		return s
	}
	return fmt.Sprintf("Unknown%d", ws)
}

// socCurve: LiFePO4 cell voltage -> state of charge, %.
var socCurve = [][2]float64{
	{2.50, 0}, {3.00, 10}, {3.20, 20}, {3.22, 30}, {3.25, 40},
	{3.26, 50}, {3.27, 60}, {3.30, 70}, {3.32, 80}, {3.35, 90}, {3.40, 100},
}

func socEstimate(batteryVolts float64) float64 {
	if math.IsNaN(batteryVolts) {
		return math.NaN()
	}
	cell := batteryVolts / batteryCells
	if cell <= socCurve[0][0] {
		return 0
	}
	for i := 1; i < len(socCurve); i++ {
		v0, s0 := socCurve[i-1][0], socCurve[i-1][1]
		v1, s1 := socCurve[i][0], socCurve[i][1]
		if cell <= v1 {
			return s0 + (cell-v0)/(v1-v0)*(s1-s0)
		}
	}
	return 100
}

func decodeRegs(regs []reg, energy []energyReg, start int, data []uint16, out Values) {
	for _, r := range regs {
		out[r.name] = r.value(data[r.addr-start])
	}
	for _, e := range energy {
		i := e.mwhAddr - start
		out[e.name] = float64(data[i])*1000 + float64(data[i+1])*0.1
	}
}
