package monitor

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed web/index.html
var indexHtml []byte

const (
	maxFormBytes   = 1 << 20
	maxBackupBytes = 64 << 20
)

func (a *App) handler() http.Handler {
	mux := http.NewServeMux()
	index := func(w http.ResponseWriter, r *http.Request) { write(w, 200, "text/html; charset=utf-8", indexHtml) }
	mux.HandleFunc("/{$}", index)
	mux.HandleFunc("/index.html", index)
	// view: open unless the whole site is behind the password. private: behind it whenever one is set.
	view := func(path string, h http.HandlerFunc) { mux.HandleFunc(path, a.auth.need(false, h)) }
	private := func(path string, h http.HandlerFunc) { mux.HandleFunc(path, a.auth.need(true, h)) }
	view("/metrics", func(w http.ResponseWriter, r *http.Request) {
		write(w, 200, "text/plain; version=0.0.4; charset=utf-8", []byte(a.metrics()))
	})
	view("/api/state", func(w http.ResponseWriter, r *http.Request) { writeJson(w, a.stateJson()) })
	view("/api/history", func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseFloat(r.URL.Query().Get("since"), 64)
		until, err := strconv.ParseFloat(r.URL.Query().Get("until"), 64)
		if err != nil {
			until = math.Inf(1)
		}
		if step, _ := strconv.ParseInt(r.URL.Query().Get("step"), 10, 64); step > 0 {
			writeJson(w, a.historySummaryJson(since, until, step))
			return
		}
		writeJson(w, a.historyJson(since))
	})
	view("/api/events", func(w http.ResponseWriter, r *http.Request) {
		l := a.state.Get()
		writeJson(w, map[string]any{"gridOn": l.GridOn, "gridSince": l.GridSince, "events": eventsJson(a.events)})
	})
	view("/api/inverter", a.guard(func(w http.ResponseWriter, r *http.Request) { writeJson(w, a.inverterJson()) }))
	private("/api/raw", a.guard(a.rawApi))
	private("/api/settings", a.guard(a.settingsApi))
	private("/api/telegram/test", a.guard(postOnly(a.telegramTest)))
	private("/api/telegram/detect", a.guard(postOnly(a.telegramDetect)))
	view("/api/plan", a.guard(func(w http.ResponseWriter, r *http.Request) { writeJson(w, a.plan.json()) }))
	private("/api/plan/refresh", a.guard(postOnly(a.planRefresh)))
	private("/api/system", a.guard(a.systemApi))
	private("/api/backup", a.guard(a.backupApi))
	private("/api/restore", a.guard(postOnly(a.restoreApi)))
	mux.HandleFunc("/api/auth", a.guard(a.auth.statusApi))
	mux.HandleFunc("/api/auth/login", a.guard(postOnly(a.auth.loginApi)))
	mux.HandleFunc("/api/auth/logout", a.guard(postOnly(a.auth.logoutApi)))
	mux.HandleFunc("/api/auth/password", a.guard(postOnly(a.auth.passwordApi)))
	return mux
}

func write(w http.ResponseWriter, status int, mime string, body []byte) {
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(body)
}

func writeStatusJson(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		status, data = 500, []byte(`{"error":"internal error"}`)
	}
	write(w, status, "application/json; charset=utf-8", data)
}

func writeJson(w http.ResponseWriter, v any) { writeStatusJson(w, 200, v) }

func jsonError(w http.ResponseWriter, status int, msg string) {
	writeStatusJson(w, status, map[string]string{"error": msg})
}

// guard protects sensitive endpoints. The server has no login, so at least stop other websites from
// driving it through a browser on the LAN:
//   - POSTs must carry X-Must-Monitor: 1. A cross-site page can't add a custom header without a CORS
//     preflight, and we never answer preflights.
//   - Host must be an IP / localhost / a local name, which defeats DNS rebinding.
func (a *App) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case !localHost(r.Host) && !a.knownHost(r.Host):
			jsonError(w, 403, "open the dashboard by IP address or a local name, or allow this name with -host")
		case r.Method == http.MethodPost && r.Header.Get("X-Must-Monitor") != "1":
			jsonError(w, 403, "missing X-Must-Monitor header")
		case r.Method != http.MethodPost && r.Method != http.MethodGet && r.Method != http.MethodHead:
			jsonError(w, 405, "method not allowed")
		default:
			next(w, r)
		}
	}
}

func postOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			jsonError(w, 405, "POST only")
			return
		}
		next(w, r)
	}
}

var (
	ipv4Re        = regexp.MustCompile(`^\d{1,3}(\.\d{1,3}){3}$`)
	chatIdRe      = regexp.MustCompile(`^-?\d{1,20}$|^@[A-Za-z0-9_]{4,64}$`)
	localSuffixes = []string{".local", ".lan", ".home", ".internal", ".home.arpa", ".localdomain"}
)

// knownHost: names allowed with -host, for access through a domain.
func (a *App) knownHost(h string) bool {
	host, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(h)), ":")
	return host != "" && slices.Contains(a.hosts, host)
}

func localHost(h string) bool {
	h = strings.ToLower(strings.TrimSpace(h))
	if h == "" || strings.HasPrefix(h, "[") { // HTTP/1.0 clients; IPv6 literal
		return true
	}
	host, _, _ := strings.Cut(h, ":")
	return !strings.Contains(host, ".") || ipv4Re.MatchString(host) ||
		slices.ContainsFunc(localSuffixes, func(s string) bool { return strings.HasSuffix(host, s) })
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (a *App) settingsJson() map[string]any {
	s := a.settings.Get()
	tgErr, tgSent := a.telegram.status()
	backupLast, backupErr := a.backup.status()
	hint := ""
	if len(s.TgToken) > 4 {
		hint = s.TgToken[len(s.TgToken)-4:]
	}
	return map[string]any{
		"enabled": s.TgEnabled, "chatId": s.TgChatId, "tokenSet": s.TgToken != "", "tokenHint": hint,
		"lastError": orNull(tgErr), "lastSent": tgSent,
		"batterySign": s.BatterySignManual, "batterySignLearned": s.BatterySignLearned,
		"batteryWh": s.BatteryWh, "batteryFullVolts": s.BatteryFullVolts,
		"phoneLowAlert": s.PhoneLowAlert, "phoneLowPercent": s.PhoneLowPercent,
		"inverterOfflineAlert": s.InverterOfflineAlert, "faultAlert": s.FaultAlert,
		"batteryLowAlert": s.BatteryLowAlert, "batteryLowPercent": s.BatteryLowPercent, "batteryCriticalPercent": s.BatteryCriticalPercent,
		"floatAlert": s.FloatAlert, "floatAlertHours": s.FloatAlertHours, "cpuHotAlert": s.CpuHotAlert,
		"planChannel": s.PlanChannel, "planQueue": s.PlanQueue, "planAlert": s.PlanAlert, "planWarnMinutes": s.PlanWarnMinutes,
		"tgLang": s.TgLang, "theme": s.Theme,
		"backupLast": backupLast, "backupError": orNull(backupErr), "backupDir": a.backup.dir,
	}
}

func parseForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		jsonError(w, 400, err.Error())
		return false
	}
	return true
}

func (a *App) settingsApi(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJson(w, a.settingsJson())
		return
	}
	if !parseForm(w, r) {
		return
	}
	// Validate everything first, so a request is applied either fully or not at all.
	var apply []func(*Settings)
	bad := func(uk, en string) { jsonError(w, 400, pick(r.Form.Get("lang"), uk, en)) }
	field := func(k string) (string, bool) { return strings.TrimSpace(r.Form.Get(k)), r.Form.Has(k) }

	if v, _ := field("token"); v != "" {
		if !validToken(v) {
			bad("невірний формат токена", "invalid token format")
			return
		}
		apply = append(apply, func(s *Settings) { s.TgToken = v })
	}
	if v, _ := field("clearToken"); v == "1" {
		apply = append(apply, func(s *Settings) { s.TgToken = "" })
	}
	if v, ok := field("chatId"); ok {
		if v != "" && !chatIdRe.MatchString(v) {
			bad("chat id — це число (напр. 123456789 або -100…) або @назва_каналу", "chat id is a number (e.g. 123456789 or -100…) or @channel_name")
			return
		}
		apply = append(apply, func(s *Settings) { s.TgChatId = v })
	}
	if v, ok := field("batterySign"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || !validSign(n) {
			bad("невірний напрям", "invalid direction")
			return
		}
		apply = append(apply, func(s *Settings) { s.BatterySignManual = n })
	}
	if v, ok := field("batteryWh"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || !validWh(n) {
			bad("ємність має бути 100–100000 Wh", "capacity must be 100–100000 Wh")
			return
		}
		apply = append(apply, func(s *Settings) { s.BatteryWh = n })
	}
	if v, ok := field("batteryFullVolts"); ok {
		x, err := strconv.ParseFloat(strings.Replace(v, ",", ".", 1), 64)
		if err != nil || !validFullVolts(x) {
			bad("напруга повного заряду має бути 10–70 V", "full-charge voltage must be 10–70 V")
			return
		}
		apply = append(apply, func(s *Settings) { s.BatteryFullVolts = x })
	}
	if v, ok := field("tgLang"); ok {
		if !validLang(v) {
			bad("невірна мова", "invalid language")
			return
		}
		apply = append(apply, func(s *Settings) { s.TgLang = v })
	}
	if v, ok := field("theme"); ok {
		if !validTheme(v) {
			bad("невірна тема", "invalid theme")
			return
		}
		apply = append(apply, func(s *Settings) { s.Theme = v })
	}
	if v, ok := field("phoneLowPercent"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || !validLowPercent(n) {
			bad("поріг має бути 1–90%", "threshold must be 1–90%")
			return
		}
		apply = append(apply, func(s *Settings) { s.PhoneLowPercent = n })
	}
	if v, ok := field("enabled"); ok {
		apply = append(apply, func(s *Settings) { s.TgEnabled = v == "1" })
	}
	if v, ok := field("phoneLowAlert"); ok {
		apply = append(apply, func(s *Settings) { s.PhoneLowAlert = v == "1" })
	}
	low, okLow := field("batteryLowPercent")
	crit, okCrit := field("batteryCriticalPercent")
	if okLow || okCrit {
		cur := a.settings.Get()
		nLow, nCrit, err := cur.BatteryLowPercent, cur.BatteryCriticalPercent, error(nil)
		if okLow {
			nLow, err = strconv.Atoi(low)
		}
		if okCrit && err == nil {
			nCrit, err = strconv.Atoi(crit)
		}
		if err != nil || !validLowPercent(nLow) || !validLowPercent(nCrit) || nCrit >= nLow {
			bad("пороги батареї мають бути 1–90%, другий нижчий за перший", "battery thresholds must be 1–90%, the second below the first")
			return
		}
		apply = append(apply, func(s *Settings) { s.BatteryLowPercent, s.BatteryCriticalPercent = nLow, nCrit })
	}
	if v, ok := field("floatAlertHours"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || !validFloatHours(n) {
			bad("тривалість має бути 1–48 год", "the duration must be 1–48 h")
			return
		}
		apply = append(apply, func(s *Settings) { s.FloatAlertHours = n })
	}
	if v, ok := field("batteryLowAlert"); ok {
		apply = append(apply, func(s *Settings) { s.BatteryLowAlert = v == "1" })
	}
	if v, ok := field("planChannel"); ok {
		name, valid := planChannel(v)
		if !valid {
			bad("назва каналу — це @назва або посилання t.me/назва", "the channel is @name or a t.me/name link")
			return
		}
		apply = append(apply, func(s *Settings) { s.PlanChannel = name })
	}
	if v, ok := field("planQueue"); ok {
		v = strings.Replace(v, ",", ".", 1)
		if !validPlanQueue(v) {
			bad("підчерга — це число, напр. 1.2", "the queue is a number, e.g. 1.2")
			return
		}
		apply = append(apply, func(s *Settings) { s.PlanQueue = v })
	}
	if v, ok := field("planWarnMinutes"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || !validPlanWarn(n) {
			bad("попередження: 0–720 хв", "the warning: 0–720 min")
			return
		}
		apply = append(apply, func(s *Settings) { s.PlanWarnMinutes = n })
	}
	if v, ok := field("planAlert"); ok {
		apply = append(apply, func(s *Settings) { s.PlanAlert = v == "1" })
	}
	if v, ok := field("cpuHotAlert"); ok {
		apply = append(apply, func(s *Settings) { s.CpuHotAlert = v == "1" })
	}
	if v, ok := field("floatAlert"); ok {
		apply = append(apply, func(s *Settings) { s.FloatAlert = v == "1" })
	}
	if v, ok := field("faultAlert"); ok {
		apply = append(apply, func(s *Settings) { s.FaultAlert = v == "1" })
	}
	if v, ok := field("inverterOfflineAlert"); ok {
		apply = append(apply, func(s *Settings) { s.InverterOfflineAlert = v == "1" })
	}

	if len(apply) > 0 {
		err := a.settings.Update(func(s *Settings) {
			for _, f := range apply {
				f(s)
			}
		})
		if err != nil {
			jsonError(w, 500, err.Error())
			return
		}
	}
	if v, _ := field("socReset"); v == "1" {
		a.battery.reset()
	}
	a.backup.markDirty()
	writeJson(w, a.settingsJson())
}

func (a *App) telegramTest(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	s := a.settings.Get()
	token, chat := strings.TrimSpace(r.Form.Get("token")), strings.TrimSpace(r.Form.Get("chatId"))
	if token == "" {
		token = s.TgToken
	}
	if chat == "" {
		chat = s.TgChatId
	}
	if token == "" || chat == "" {
		jsonError(w, 400, pick(r.Form.Get("lang"), "потрібні токен і chat id", "token and chat id are required"))
		return
	}
	grid := s.msg("стан мережі ще невідомий", "grid state not known yet")
	if on := a.state.Get().GridOn; on != nil && *on {
		grid = s.msg("світло є", "grid is on")
	} else if on != nil {
		grid = s.msg("світла немає", "grid is off")
	}
	text := s.msg("✅ Must Monitor: тестове повідомлення (", "✅ Must Monitor: test message (") + grid + ")"
	if err := a.telegram.send(r.Context(), token, chat, text); err != nil {
		jsonError(w, 400, err.Error())
		return
	}
	writeJson(w, map[string]bool{"ok": true})
}

func (a *App) telegramDetect(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	token := strings.TrimSpace(r.Form.Get("token"))
	if token == "" {
		token = a.settings.Get().TgToken
	}
	if token == "" {
		jsonError(w, 400, pick(r.Form.Get("lang"), "спочатку вкажіть токен", "enter the token first"))
		return
	}
	chats, err := a.telegram.detectChats(r.Context(), token)
	if err != nil {
		jsonError(w, 400, err.Error())
		return
	}
	writeJson(w, map[string]any{"chats": chats})
}

func (a *App) backupApi(w http.ResponseWriter, r *http.Request) {
	data, err := a.backup.export()
	if err != nil {
		jsonError(w, 500, err.Error())
		return
	}
	day := time.UnixMilli(a.clock.Now()).Format("2006-01-02")
	w.Header().Set("Content-Disposition", `attachment; filename="must-monitor-backup-`+day+`.json"`)
	write(w, 200, "application/json; charset=utf-8", data)
}

func (a *App) restoreApi(w http.ResponseWriter, r *http.Request) {
	lang := r.URL.Query().Get("lang")
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBackupBytes))
	if err == nil && len(data) == 0 {
		jsonError(w, 400, pick(lang, "порожній файл", "empty file"))
		return
	}
	var events, rows int
	if err == nil {
		events, rows, err = a.backup.restore(data)
	}
	if err != nil {
		jsonError(w, 400, pick(lang, "не вдалося відновити: ", "restore failed: ")+err.Error())
		return
	}
	writeJson(w, map[string]any{"ok": true, "events": events, "rows": rows})
}

func (a *App) rawApi(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	addr, err := strconv.Atoi(q.Get("addr"))
	if err != nil {
		jsonError(w, 400, "addr required")
		return
	}
	count := 1
	if q.Has("count") {
		count, _ = strconv.Atoi(q.Get("count"))
	}
	if addr < 0 || count < 1 || count > 125 || addr+count > 65536 {
		jsonError(w, 400, "addr must be 0..65535, count 1..125")
		return
	}
	data, err := a.inverter.raw(addr, count)
	if err != nil {
		jsonError(w, 502, err.Error())
		return
	}
	out := map[string]uint16{}
	for i, x := range data {
		out[strconv.Itoa(addr+i)] = x
	}
	writeJson(w, out)
}

func eventsJson(l *EventLog) [][2]any {
	out := [][2]any{}
	for _, e := range l.snapshot() {
		out = append(out, [2]any{e.Ts, e.On})
	}
	return out
}

func (a *App) stateJson() map[string]any {
	l := a.state.Get()
	s := a.settings.Get()
	var workState, socSource any
	if ws, ok := l.Values["must_work_state"]; ok {
		workState = workStateName(int(ws))
	}
	if _, ok := l.Values["must_battery_soc_energy_percent"]; ok {
		socSource = "energy"
	} else if _, ok := l.Values["must_battery_soc_estimate_percent"]; ok {
		socSource = "voltage"
	}
	faults, _ := a.faultsJson()
	values := map[string]jsonNum{}
	for k, x := range l.Values {
		values[k] = jsonNum(x)
	}
	return map[string]any{
		"now": a.clock.Now(), "clockApproximate": a.clock.Approximate(),
		"online": a.state.online(l), "lastOk": l.LastOk,
		"lastError": orNull(l.LastError), "chargerError": orNull(l.ChargerError), "device": orNull(l.Device),
		"batteryWh": s.BatteryWh, "gridOn": l.GridOn, "gridSince": l.GridSince,
		"socSource": socSource, "socReservePercent": reservePercent, "theme": s.Theme,
		"deviceBattery": l.DeviceBattery, "deviceCharging": l.DeviceCharging,
		"startupErrors": a.startupErrors, "workState": workState, "values": values,
		"faults": faults,
	}
}

func (a *App) historyJson(since float64) map[string]any {
	return map[string]any{
		"keys": append([]string{"ts"}, historyKeys...), "retentionSeconds": a.state.retentionMs / 1000,
		"rows": jsonRows(a.state.historySince(since)),
	}
}

// historySummaryJson serves long periods and past ones (since < ts <= until): rows averaged over stepS, with the totals and data holes
// computed from the full data, so the browser doesn't have to load all of it.
func (a *App) historySummaryJson(since, until float64, stepS int64) map[string]any {
	all := a.state.historySnapshot()
	i := sort.Search(len(all), func(i int) bool { return all[i][0] > since })
	j := sort.Search(len(all), func(i int) bool { return all[i][0] > until })
	rows := all[i:max(i, j)]
	out := map[string]any{
		"keys": append([]string{"ts"}, historyKeys...), "retentionSeconds": a.state.retentionMs / 1000,
		"step": stepS, "rows": jsonRows(downsample(rows, stepS)), "stats": periodStats(rows), "holes": dataHoles(rows),
		"first": nil,
	}
	if len(all) > 0 {
		out["first"] = all[0][0]
	}
	return out
}

func fmtMetric(v float64) string {
	if v == math.Floor(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', 3, 64)
}

func (a *App) metrics() string {
	var b strings.Builder
	metric := func(name, help, kind string, v float64) {
		if help != "" {
			fmt.Fprintf(&b, "# HELP %s %s\n", name, help)
		}
		fmt.Fprintf(&b, "# TYPE %s %s\n%s %s\n", name, kind, name, fmtMetric(v))
	}
	b01 := func(x bool) float64 {
		if x {
			return 1
		}
		return 0
	}
	l := a.state.Get()
	online := a.state.online(l)
	metric("must_up", "1 if the inverter answered within the last 30s", "gauge", b01(online))
	metric("must_last_success_timestamp_seconds", "Unix time of the last successful inverter read", "gauge", float64(l.LastOk/1000))
	if l.GridOn != nil {
		metric("must_grid_present", "1 if grid voltage is present (debounced)", "gauge", b01(*l.GridOn))
	}
	if l.DeviceBattery != nil {
		metric("must_device_battery_percent", "Battery of the computer running the app", "gauge", *l.DeviceBattery)
		metric("must_device_charging", "", "gauge", b01(l.DeviceCharging))
	}
	if !online {
		return b.String()
	}
	for _, k := range slices.Sorted(maps.Keys(l.Values)) {
		x, ok := l.Values.num(k)
		if !ok {
			continue
		}
		kind := "gauge"
		if strings.HasSuffix(k, "_total") {
			kind = "counter"
		}
		metric(k, "", kind, x)
	}
	if ws, ok := l.Values["must_work_state"]; ok {
		fmt.Fprintf(&b, "# TYPE must_work_state_info gauge\nmust_work_state_info{state=%q} 1\n", workStateName(int(ws)))
	}
	return b.String()
}
