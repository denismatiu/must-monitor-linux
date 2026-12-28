package monitor

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFaultTable(t *testing.T) {
	for id, want := range map[string]string{
		"25261.0": "01", "25261.6": "07", "25261.9": "11", "25261.10": "21", "25261.15": "26",
		"25262.0": "27", "25262.4": "41", "25262.12": "56", "25262.14": "58", "25265.4": "67", "25265.10": "76",
	} {
		if x, ok := faultById(id); !ok || x.Code != want {
			t.Errorf("%s: code %q, want %q", id, x.Code, want)
		}
	}
	for _, w := range faultWords {
		found := false
		for _, r := range append(inverterRegs, chargerRegs...) {
			found = found || r.name == w.metric() && r.addr == w.addr
		}
		if !found {
			t.Errorf("%d is not read", w.addr)
		}
		for _, x := range w.bits {
			if x.Text.Uk == "" || x.Text.En == "" || (x.Hint.Uk == "") != (x.Hint.En == "") {
				t.Errorf("%d: missing text %+v", w.addr, x)
			}
		}
	}
	if x, ok := faultById("25263.3"); !ok || x.Level != levelError || !strings.Contains(x.Text.En, "25263, bit 3") {
		t.Errorf("unknown bit: %+v", x)
	}
	for _, bad := range []string{"", "1.1", "25261.16", "25261.-1", "x"} {
		if _, ok := faultById(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestFaultWatcher(t *testing.T) {
	settings, _ := openStore("", defaultSettings())
	settings.Update(func(s *Settings) { s.TgLang = "en" })
	persist, _ := openStore("", Persisted{})
	now, msgs := int64(1_000_000_000), []string(nil)
	watcher := func() *FaultWatcher {
		return &FaultWatcher{settings, persist, func(m string) { msgs = append(msgs, m) }, func() int64 { return now }, map[string]int{}}
	}
	w := watcher()
	poll := func(n int, v Values) {
		for range n {
			now += 5000
			w.update(v)
		}
	}
	overload, clear := Values{"must_fault_word_25265": 1 << 4}, Values{"must_fault_word_25265": 0}

	poll(2, overload)
	poll(1, clear)
	poll(2, overload)
	if len(msgs) != 0 || len(persist.Get().Faults) != 0 {
		t.Fatalf("a short flag must be ignored: %v", msgs)
	}
	poll(5, overload)
	if len(msgs) != 1 || !strings.Contains(msgs[0], "67 — Overload") || !strings.Contains(msgs[0], "Switch off") {
		t.Fatalf("start: %q", msgs)
	}
	w = watcher() // restart while active: no second message
	poll(5, overload)
	poll(5, Values{}) // the register was not read: nothing changes
	if len(msgs) != 1 || persist.Get().Faults[0].End != 0 {
		t.Fatalf("restart: %q", msgs)
	}
	poll(3, clear)
	if len(msgs) != 2 || !strings.Contains(msgs[1], "Cleared: 67") || persist.Get().Faults[0].End != now {
		t.Fatalf("end: %q", msgs)
	}
	poll(3, overload) // again within half an hour: only in the journal
	poll(3, clear)
	if len(msgs) != 2 || len(persist.Get().Faults) != 2 {
		t.Fatalf("repeat: %q", msgs)
	}
	now += faultRepeatMs
	poll(3, overload)
	if len(msgs) != 3 {
		t.Fatalf("later: %q", msgs)
	}
	settings.Update(func(s *Settings) { s.FaultAlert = false })
	poll(3, Values{"must_fault_word_25261": 1, "must_fault_word_15213": 1 << 5}) // the second is normal at night
	if len(msgs) != 3 || len(persist.Get().Faults) != 4 {
		t.Fatalf("alerts off: %q %v", msgs, persist.Get().Faults)
	}
	settings.Update(func(s *Settings) { s.FaultAlert = true })
	poll(300, Values{"must_fault_word_15213": 1 << 5})
	if len(msgs) != 3 {
		t.Fatalf("night: %q", msgs)
	}
}

func TestInverterApi(t *testing.T) {
	a := newTestApp(t)
	_, j := call(t, a, "GET", "/api/inverter", "")
	if j["settingsError"] != "port not open" || len(j["settings"].([]any)) != 0 {
		t.Fatalf("before the port is open: %v", j)
	}
	if err := a.pollOnce(0); err != nil {
		t.Fatal(err)
	}
	a.invSettings.tried = time.Time{}
	_, j = call(t, a, "GET", "/api/inverter", "")
	by := map[string]map[string]any{}
	for _, x := range j["settings"].([]any) {
		m := x.(map[string]any)
		by[m["program"].(string)] = m
	}
	if j["settingsError"] != nil || len(by) != len(invSettings) {
		t.Fatalf("settings: %v", j)
	}
	if x := by["17"]; x["value"] != 28.2 || x["changed"] != true {
		t.Errorf("17: %v", x)
	}
	if x := by["19"]; x["value"] != 22.4 || x["changed"] != false {
		t.Errorf("19: %v", x)
	}
	if x := by["01"]; x["option"].(map[string]any)["name"] != "UTI" || x["changed"] != false {
		t.Errorf("01: %v", x)
	}
	// the inverter went silent: keep showing what was read
	a.inverter.open = func() (Port, string, error) { return nil, "", errors.New("gone") }
	a.inverter.close()
	a.invSettings.tried = time.Time{}
	if _, j = call(t, a, "GET", "/api/inverter", ""); j["settingsError"] == nil || len(j["settings"].([]any)) != len(invSettings) {
		t.Errorf("after disconnect: %v", j)
	}
	if code, _ := call(t, a, "GET", "/api/inverter", "", "Host", "evil.com"); code != 403 {
		t.Error("guard")
	}
	if code, s := call(t, a, "POST", "/api/settings", "faultAlert=0"); code != 200 || s["faultAlert"] != false {
		t.Error("faultAlert setting")
	}
}
