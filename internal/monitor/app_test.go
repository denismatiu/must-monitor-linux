package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	a, err := newApp(dir, filepath.Join(dir, "backup"), 30, demoOpener())
	if err != nil {
		t.Fatal(err)
	}
	a.device.dir = filepath.Join(dir, "no-sysfs")
	t.Cleanup(func() { a.lock.Close() })
	return a
}

func nowS() int64 { return time.Now().Unix() }

func loadRow(ts int64, load float64) Row {
	r := newRow(float64(ts))
	r[col("must_load_power_watts")] = load
	return r
}

func sysNow() int64 { return time.Now().UnixMilli() }

// ---------- state and storage ----------

func TestSampling(t *testing.T) {
	s := newState(sysNow, 7)
	for _, w := range []float64{-50, math.NaN(), -10, -80} {
		s.sample(Values{"must_load_power_watts": w})
	}
	r := s.takeRow()
	near(t, "avg", r[col("must_load_power_watts")], -140.0/3, 1e-9)
	near(t, "max", r[col("must_load_power_max_watts")], -10, 0)
	if !math.IsNaN(r[col("must_pv_power_watts")]) {
		t.Error("missing value must be NaN")
	}
	s.sample(Values{"must_load_power_watts": math.NaN()})
	if s.takeRow() != nil {
		t.Error("nothing sampled: no row")
	}
}

func TestRetention(t *testing.T) {
	s := newState(sysNow, 7)
	s.loadHistory([]Row{loadRow(nowS()-10, 1), loadRow(nowS()-8*86400, 1), loadRow(nowS()-20, 1)})
	if h := s.historySnapshot(); len(h) != 2 || h[0][0] > h[1][0] {
		t.Errorf("%v", h)
	}
	var rows []Row
	historyMax := s.maxRows()
	for i := range int64(historyMax + 100) {
		rows = append(rows, loadRow(nowS()-int64(historyMax)-100+i, 1))
	}
	s.loadHistory(rows)
	if h := s.historySnapshot(); len(h) != historyMax || h[0][0] != rows[100][0] {
		t.Errorf("%d rows", len(h))
	}
}

func TestHistoryStore(t *testing.T) {
	dir := t.TempDir()
	s := newState(sysNow, 7)
	st := newHistoryStore(dir, s)
	if rows, err := st.load(); rows != nil || err != nil {
		t.Error("missing file:", rows, err)
	}
	for i, load := range []float64{123.456, -5} {
		r := loadRow(nowS()-20+int64(i), load)
		s.addHistory(r)
		st.append(r)
	}
	rows, _ := newHistoryStore(dir, s).load()
	if len(rows) != 2 {
		t.Fatalf("%v", rows)
	}
	near(t, "load", rows[0][1], 123.46, 1e-9)
	near(t, "load", rows[1][1], -5, 0)
	if !math.IsNaN(rows[0][3]) {
		t.Error("empty cell must be NaN")
	}

	// power loss in the middle of a line: the next append must not glue onto it
	f := filepath.Join(dir, "history.csv")
	appendFile(f, fmt.Sprintf("%d,55", nowS()-5))
	st = newHistoryStore(dir, s)
	rows, _ = st.load()
	s.loadHistory(rows)
	r := loadRow(nowS(), 7)
	s.addHistory(r)
	st.append(r)
	if rows, _ = newHistoryStore(dir, s).load(); len(rows) != 3 || rows[2][1] != 7 {
		t.Errorf("after a cut line: %v", rows)
	}
}

func TestHistoryCorruptAndOldHeader(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "history.csv")
	s := newState(sysNow, 7)
	line := func(ts int64, load string) string {
		return fmt.Sprintf("%d,%s%s", ts, load, strings.Repeat(",1", len(historyKeys)-1))
	}
	os.WriteFile(f, []byte(strings.Join([]string{historyHeader, line(nowS()-5, "65485"), "garbage", "", "abc,1,2",
		line(nowS()-4, "10"), line(nowS()-8*86400, "10"), fmt.Sprintf("%d,1,2", nowS())}, "\n")), 0o600)
	rows, _ := newHistoryStore(dir, s).load()
	if len(rows) != 2 || !math.IsNaN(rows[0][1]) || rows[0][2] != 1 || rows[1][1] != 10 {
		t.Errorf("%v", rows)
	}

	os.WriteFile(f, []byte(fmt.Sprintf("ts,%s,%s,legacy\n%d,7,9,99\n", historyKeys[2], historyKeys[0], nowS()-5)), 0o600)
	st := newHistoryStore(dir, s)
	rows, _ = st.load()
	if len(rows) != 1 || rows[0][1] != 9 || rows[0][3] != 7 {
		t.Fatalf("remap: %v", rows)
	}
	s.loadHistory(rows)
	r := loadRow(nowS(), 1)
	s.addHistory(r)
	st.append(r)
	data, _ := os.ReadFile(f)
	if l := strings.Split(strings.TrimSpace(string(data)), "\n"); len(l) != 3 || l[0] != historyHeader {
		t.Errorf("not rewritten: %q", l)
	}
}

func TestEventLog(t *testing.T) {
	dir := t.TempDir()
	l, _ := openEventLog(dir)
	l.add(1000, true)
	l.add(2000, false)
	appendFile(l.path, "bad\n,\n3000,1")
	l, _ = openEventLog(dir)
	l.add(4000, false)
	l, _ = openEventLog(dir)
	if want := []GridEvent{{1000, true}, {2000, false}, {3000, true}, {4000, false}}; !slices.Equal(l.snapshot(), want) {
		t.Errorf("%v", l.snapshot())
	}
	for i := range int64(4101) {
		l.add(i, i%2 == 0)
	}
	if n := len(l.snapshot()); n > 2*eventsKeep {
		t.Error(n)
	}
	l, _ = openEventLog(dir)
	if n := len(l.snapshot()); n > eventsKeep {
		t.Error(n)
	}
}

func TestStoreKeepsBrokenFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(p, []byte(`{"batteryWh": 50`), 0o600)
	s, err := openStore(p, defaultSettings())
	if err == nil || s.Get().BatteryWh != 3000 {
		t.Error("want an error and defaults")
	}
	if err := s.Update(func(s *Settings) { s.BatteryWh = 5000 }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p + ".bad"); err != nil {
		t.Error("the broken file must be kept")
	}
	if s, err = openStore(p, defaultSettings()); err != nil || s.Get().BatteryWh != 5000 || !s.Get().TgEnabled {
		t.Error("not saved", err)
	}
}

func TestSecondInstanceIsRefused(t *testing.T) {
	a := newTestApp(t)
	if _, err := newApp(filepath.Dir(a.store.path), "", 30, demoOpener()); err == nil {
		t.Error("the data directory is in use")
	}
}

// ---------- backup ----------

func TestRestoreMerges(t *testing.T) {
	a := newTestApp(t)
	now := nowS()
	a.state.loadHistory([]Row{loadRow(now-60, 300), loadRow(now-30, 310)})
	a.events.add(now*1000-50_000, true)
	// as written by the Android app; keys in another order and an unknown column
	data := fmt.Sprintf(`{"app":"must-monitor","version":1,"settings":{"tgToken":"1:abc","batteryWh":5120,"batteryFullVolts":27.5,"theme":"nope","tgLang":"en"},
		"battery":{"socEnergy":61.5,"socEnergyTs":%d},"events":[[%d,false],[%d,true]],
		"history":{"keys":["ts","unknown_col","must_load_power_watts"],"rows":[[%d,1,200],[%d,1,null],[%d,1,200]]}}`,
		now*1000, now*1000-100_000, now*1000-50_000, now-120, now-90, now-60)
	events, rows, err := a.backup.restore([]byte(data))
	if err != nil || events != 1 || rows != 2 {
		t.Fatal(events, rows, err)
	}
	h := a.state.historySnapshot()
	if len(h) != 4 || h[0][1] != 200 || !math.IsNaN(h[1][1]) || h[2][1] != 300 {
		t.Errorf("%v", h)
	}
	if rows, _ := newHistoryStore(filepath.Dir(a.store.path), a.state).load(); len(rows) != 4 {
		t.Error("not saved to disk")
	}
	s := a.settings.Get()
	if s.TgToken != "1:abc" || s.BatteryWh != 5120 || s.TgLang != "en" || s.Theme != "off" || !s.TgEnabled {
		t.Errorf("%+v", s)
	}
	if soc := a.persist.Get().SocEnergy; soc == nil || *soc != 61.5 {
		t.Error("counter not restored")
	}
	if _, _, err := a.backup.restore([]byte(`{"app":"other"}`)); err == nil {
		t.Error("foreign file accepted")
	}
}

func TestBackupRoundTrip(t *testing.T) {
	a := newTestApp(t)
	seedDemo(a)
	a.backup.writeAuto()
	if _, e := a.backup.status(); e != "" {
		t.Fatal(e)
	}
	p := filepath.Join(a.backup.dir, backupFileName)
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Error("the backup has the bot token: must be private")
	}
	data, _ := os.ReadFile(p)
	b := newTestApp(t)
	events, rows, err := b.backup.restore(data)
	if err != nil || events != len(a.events.snapshot()) || rows != len(a.state.historySnapshot()) {
		t.Error(events, rows, err)
	}
}

// ---------- telegram ----------

func TestTelegramQueue(t *testing.T) {
	var got []string
	codes := []int{502, 200, 400, 200}
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+" "+r.FormValue("chat_id")+" "+r.FormValue("text"))
		w.WriteHeader(codes[0])
		fmt.Fprintf(w, `{"ok":%v,"description":"d"}`, codes[0] == 200)
		if codes = codes[1:]; len(codes) == 0 {
			close(done)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	s := &Store[Settings]{v: defaultSettings()}
	s.Update(func(s *Settings) { s.TgToken, s.TgChatId = "1:x", "42" })
	tg := newTelegram(s, dir, sysNow)
	tg.enqueue("a\\n\nb")
	tg.enqueue("dropped")
	tg.enqueue("c")

	// a restart keeps the queue; 502 is retried, 400 is not
	tg = newTelegram(s, dir, sysNow)
	tg.api, tg.retry = srv.URL, time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { tg.run(ctx); close(stopped) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("not sent")
	}
	for i := 0; i < 200; i++ {
		if _, ok := tg.head(); !ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-stopped
	pre := "/bot1:x/sendMessage 42 "
	if want := []string{pre + "a\\n\nb", pre + "a\\n\nb", pre + "dropped", pre + "c"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if _, err := os.Stat(tg.path); err == nil {
		t.Error("the queue file must be gone")
	}
}

func TestTelegramErrorHidesToken(t *testing.T) {
	tg := newTelegram(&Store[Settings]{}, t.TempDir(), sysNow)
	tg.api = "http://127.0.0.1:1"
	err := tg.send(context.Background(), "123:SECRET", "1", "x")
	if last, _ := tg.status(); err == nil || strings.Contains(err.Error()+last, "SECRET") {
		t.Errorf("%v / %v", err, last)
	}
}

func TestDetectChats(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"result":[{"message":{"chat":{"id":7,"first_name":"A","last_name":"B"}}},
			{"my_chat_member":{"chat":{"id":-1001234567890,"title":"G"}}},{"message":{"chat":{"id":7,"username":"u"}}}]}`)
	}))
	defer srv.Close()
	tg := newTelegram(&Store[Settings]{}, t.TempDir(), sysNow)
	tg.api = srv.URL
	got, err := tg.detectChats(context.Background(), "1:x")
	if want := []ChatInfo{{"7", "u"}, {"-1001234567890", "G"}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v", got, err)
	}
}

// ---------- web ----------

func call(t *testing.T, a *App, method, target, body string, headers ...string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Host = "192.168.1.5:8080"
	if method == "POST" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-Must-Monitor", "1")
	}
	for i := 0; i < len(headers); i += 2 {
		if headers[i] == "Host" {
			r.Host = headers[i+1]
		}
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	var j map[string]any
	json.Unmarshal(w.Body.Bytes(), &j)
	return w.Code, j
}

func TestFirstStartDuringOutage(t *testing.T) {
	for _, volts := range []float64{0, 230} {
		a := newTestApp(t)
		a.grid.update(Values{"must_grid_voltage_volts": volts})
		for range gridConfirmPolls {
			a.grid.update(Values{"must_grid_voltage_volts": 230.0})
		}
		var got []bool
		for _, e := range a.events.events {
			got = append(got, e.On)
		}
		want := []bool{false, true} // the outage has both ends
		if volts > 0 {
			want = nil
		}
		if !slices.Equal(got, want) {
			t.Errorf("first seen %v V: events %v, want %v", volts, got, want)
		}
	}
}

func TestAllowedDomain(t *testing.T) {
	a := newTestApp(t)
	a.hosts = []string{"must.example.com"}
	for host, code := range map[string]int{"must.example.com": 200, "MUST.example.com:8443": 200, "192.168.1.5": 200,
		"example.com": 403, "x.must.example.com": 403, "must.example.com.evil.com": 403} {
		if c, _ := call(t, a, "GET", "/api/auth", "", "Host", host); c != code {
			t.Errorf("%s: %d, want %d", host, c, code)
		}
	}
}

func TestWebGuard(t *testing.T) {
	a := newTestApp(t)
	for _, c := range []struct {
		method, path string
		headers      []string
		want         int
	}{
		{"GET", "/api/settings", nil, 200},
		{"GET", "/api/settings", []string{"Host", "evil.com"}, 403},
		{"GET", "/api/backup", []string{"Host", "evil.com:8080"}, 403},
		{"GET", "/api/settings", []string{"Host", "server.lan:8080"}, 200},
		{"GET", "/api/settings", []string{"Host", "[fe80::1]:8080"}, 200},
		{"GET", "/api/state", []string{"Host", "evil.com"}, 200},
		{"POST", "/api/settings", []string{"X-Must-Monitor", ""}, 403},
		{"POST", "/api/restore", []string{"X-Must-Monitor", ""}, 403},
		{"OPTIONS", "/api/settings", nil, 405},
		{"GET", "/api/telegram/test", nil, 405},
		{"GET", "/api/restore", nil, 405},
		{"GET", "/nope", nil, 404},
	} {
		if code, _ := call(t, a, c.method, c.path, "", c.headers...); code != c.want {
			t.Errorf("%s %s %v: %d, want %d", c.method, c.path, c.headers, code, c.want)
		}
	}
}

func TestSettingsApi(t *testing.T) {
	a := newTestApp(t)
	code, j := call(t, a, "POST", "/api/settings", url.Values{"token": {"12:abcdefgh"}, "chatId": {"-1005"}, "batteryWh": {"5000"},
		"batteryFullVolts": {"27,4"}, "enabled": {"0"}}.Encode())
	if code != 200 || j["tokenHint"] != "efgh" || j["batteryWh"] != 5000.0 || j["batteryFullVolts"] != 27.4 || j["enabled"] != false {
		t.Errorf("%d %v", code, j)
	}
	if s := fmt.Sprint(j); strings.Contains(s, "12:abcdefgh") {
		t.Error("the token must not be returned")
	}
	// one bad field: nothing is applied
	code, j = call(t, a, "POST", "/api/settings", "batteryWh=4000&batteryFullVolts=NaN&lang=en")
	if code != 400 || j["error"] != "full-charge voltage must be 10–70 V" || a.settings.Get().BatteryWh != 5000 {
		t.Errorf("%d %v", code, j)
	}
}

func TestPollToApi(t *testing.T) {
	a := newTestApp(t)
	if err := a.pollOnce(0); err != nil {
		t.Fatal(err)
	}
	_, j := call(t, a, "GET", "/api/state", "")
	if j["online"] != true || j["gridOn"] != true || j["workState"] != "Bypass" || j["device"] != "DEMO" || j["lastError"] != nil {
		t.Errorf("%v", j)
	}
	if v := j["values"].(map[string]any); v["must_load_power_watts"].(float64) <= 0 || v["must_battery_charge_power_watts"].(float64) <= 0 {
		t.Errorf("%v", v)
	}
	if m := a.metrics(); !strings.Contains(m, "\nmust_up 1\n") || !strings.Contains(m, `must_work_state_info{state="Bypass"} 1`) || strings.Contains(m, "NaN") {
		t.Error(m)
	}
	a.state.addHistory(a.state.takeRow())
	_, j = call(t, a, "GET", "/api/history?since=0", "")
	if rows := j["rows"].([]any); len(rows) != 1 || len(rows[0].([]any)) != len(j["keys"].([]any)) {
		t.Errorf("%v", j)
	}
	if code, j := call(t, a, "GET", "/api/raw?addr=25205&count=2", ""); code != 200 || len(j) != 2 {
		t.Errorf("raw: %d %v", code, j)
	}
	if code, _ := call(t, a, "GET", "/api/raw?addr=65535&count=2", ""); code != 400 {
		t.Error("raw range not checked")
	}
}

func TestSummary(t *testing.T) {
	var rows []Row
	for i := range int64(40) { // 20 min: 100 W, then 300 W; then an hour's hole and one more row
		load := 100.0
		if i >= 20 {
			load = 300
		}
		r := loadRow(6000+i*30, load)
		r[col("must_load_power_max_watts")] = load + float64(i)
		rows = append(rows, r)
	}
	rows = append(rows, loadRow(6000+39*30+3600, 50))
	d := downsample(rows, 600)
	if len(d) != 3 || d[0][0] != 6000+19*30 || d[0][1] != 100 || d[1][1] != 300 || d[1][2] != 339 || !math.IsNaN(d[0][3]) {
		t.Errorf("%v", d)
	}
	s := periodStats(rows)
	near(t, "covered", s.LoadS, 39*30, 0)
	near(t, "energy", s.LoadWh, (19*100.0+20*300)*30/3600, 1e-9)
	near(t, "peak", *s.PeakW, 339, 0)
	if h := dataHoles(rows); len(h) != 1 || h[0] != [2]float64{6000 + 39*30, 6000 + 39*30 + 3600} {
		t.Errorf("%v", h)
	}

	a := newTestApp(t)
	seedDemo(a)
	_, j := call(t, a, "GET", "/api/history?since=0&step=1800", "")
	n := len(j["rows"].([]any))
	from := nowS() - 10*86400
	_, w := call(t, a, "GET", fmt.Sprintf("/api/history?since=%d&until=%d&step=1", from, from+3600), "")
	if rows := w["rows"].([]any); len(rows) != 120 || rows[119].([]any)[0].(float64) > float64(from+3600) {
		t.Errorf("window: %d rows", len(rows))
	}
	if _, w = call(t, a, "GET", "/api/history?since=2000&until=1000&step=1", ""); len(w["rows"].([]any)) != 0 {
		t.Error("reversed window must be empty")
	}
	if n < 1300 || n > 1450 || len(j["holes"].([]any)) != 1 || j["stats"].(map[string]any)["loadWh"].(float64) <= 0 {
		t.Errorf("%d rows, holes %v, stats %v", n, j["holes"], j["stats"])
	}
}
