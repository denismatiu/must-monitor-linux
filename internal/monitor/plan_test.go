package monitor

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func planAt(s string) int64 {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, kyiv())
	if err != nil {
		panic(err)
	}
	return t.UnixMilli()
}

// fullPlan lists 12 queues; 3.1 gets hours, the others something else.
func fullPlan(head, hours string) string {
	s := head + "\n\nГодини відсутності електроенергії:\n\n"
	for q := 1; q <= 6; q++ {
		for _, sub := range []string{"1", "2"} {
			h := "01:00-02:00."
			if q == 3 && sub == "1" {
				h = hours
			}
			s += fmt.Sprintf("Підчерга %d.%s – %s\n", q, sub, h)
		}
	}
	return s + "\nПеревірити свою чергу ГПВ можна на сайті.\n"
}

func TestParsePlan(t *testing.T) {
	at := planAt("2026-12-30 20:00")
	for _, c := range []struct {
		text, date, queue, want string // want "" = not read
		looksLike               bool
	}{
		{"Графік ГПВ на 31.12.2026 р. (оновлено з 09:15)\nПідчерга 3.1 – 08:00-11:00; 17:00-19:30.", "2026-12-31", "3.1", "[[480 660] [1020 1170]]", true},
		{"Графік ГПВ на 1 січня (з 17:30)\nПідчерга 4.2. - 9:00 - 10:00", "2027-01-01", "4.2", "[[540 600]]", true},
		{"ГПВ 31.12.2026\nПідчерга 2.1 – вимкнень немає.\nПідчерга 2.2 – 22:00-24:00", "2026-12-31", "2.1", "[]", true},
		{"ГПВ 31.12.2026\nПідчерга 5.2 – без відключень.", "2026-12-31", "5.2", "[]", true},
		{"Погодинні відключення 31.12\nЧерга 3: з 08:00 до 11:00", "2026-12-31", "3", "[[480 660]]", true},
		{"ГПВ на 31 грудня (оновлено з 21:45).\nПідчерга 3.1 – 22:00-24:00.", "2026-12-31", "3.1", "[[1320 1440]]", true},
		{"ГПВ 31.12.2026\nПідчерга 3.1 – зранку", "", "", "", true},
		{"ГПВ 31.12.2026\nПідчерга 3.1 – 08:00-25:00", "", "", "", true},
		{"ГПВ\nПідчерга 3.1 – 08:00-11:00", "", "", "", true}, // no date
		{"ГПВ 31.12.2025\nПідчерга 3.1 – 08:00-11:00", "", "", "", true},
		{"ГПВ на 31.12.2026: години відсутності електроенергії на зображенні", "", "", "", true},
		{"31.12.2026 графіки погодинних відключень скасовано", "", "", "", true},
		{"Чому змінюється прив’язка черг ГПВ до адрес?", "", "", "", false},
		{"30 грудня з 08:00 ремонтні роботи до 19:00", "", "", "", false},
	} {
		p, like := parsePlan(channelPost{1, at, plainText(c.text)}, kyiv())
		got, date := "", ""
		if p != nil {
			got, date = strings.ReplaceAll(fmt.Sprint(p.Queues[c.queue]), "[] ", "[]"), p.Date
		}
		if got != c.want || date != c.date || like != c.looksLike {
			t.Errorf("%q: %s %s %v", c.text, date, got, like)
		}
	}
	for in, want := range map[string]string{"@some_channel": "some_channel", "https://t.me/s/some_channel?before=5": "some_channel", "t.me/some_channel/12": "some_channel", "": "", "a b": "!", "../x": "!", "https://evil.example/x": "!"} {
		if got, ok := planChannel(in); ok != (want != "!") || ok && got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
}

// fakeChannel serves posts like t.me/s/NAME, newest page first, three posts per page.
type fakeChannel struct {
	posts    []channelPost
	fail     bool
	requests int
}

func (f *fakeChannel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests++
	if f.fail {
		w.WriteHeader(502)
		return
	}
	before := 1 << 30
	fmt.Sscan(r.URL.Query().Get("before"), &before)
	var page []channelPost
	for _, p := range f.posts {
		if p.id < before {
			page = append(page, p)
		}
	}
	for _, p := range page[max(len(page)-3, 0):] {
		text := strings.ReplaceAll(strings.ReplaceAll(html.EscapeString(p.text), "\n", "<br/>"), " – ", "\u00a0– <b>") + "</b>"
		fmt.Fprintf(w, `<div class="tgme_widget_message_wrap js-widget_message_wrap"><div class="tgme_widget_message" data-post="chan/%d"><div class="tgme_widget_message_text js-message_text" dir="auto">%s</div><time datetime="%s" class="time">x</time></div></div>`,
			p.id, text, time.UnixMilli(p.at).UTC().Format(time.RFC3339))
	}
}

func TestOutagePlan(t *testing.T) {
	ch := &fakeChannel{}
	srv := httptest.NewServer(ch)
	defer srv.Close()
	settings, _ := openStore("", defaultSettings())
	settings.Update(func(s *Settings) { s.TgLang, s.PlanChannel, s.PlanQueue = "en", "chan", "3.1" })
	var msgs []string
	now, on, dir := planAt("2026-12-29 09:00"), true, t.TempDir()
	open := func() *OutagePlan {
		o, err := newOutagePlan(settings, dir, func() int64 { return now }, func(m string) { msgs = append(msgs, m) }, func() *bool { return &on })
		if err != nil {
			t.Fatal(err)
		}
		o.base = srv.URL + "/s/"
		return o
	}
	o := open()
	post := func(when, text string) {
		now = planAt(when)
		ch.posts = append(ch.posts, channelPost{len(ch.posts) + 1, now, text})
		if err := o.refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	day := func(i int, want string) {
		t.Helper()
		d := o.json()["days"].([]any)[i].(map[string]any)
		got := "unknown"
		if d["known"] == true {
			got = strings.Join(d["texts"].([]string), " ")
		}
		if got != want {
			t.Errorf("day %d: %q, want %q", i, got, want)
		}
	}
	said := func(n int, part string) {
		t.Helper()
		if len(msgs) != n || n > 0 && !strings.Contains(msgs[n-1], part) {
			t.Fatalf("messages: %q", msgs)
		}
	}

	ch.posts = []channelPost{
		{1, planAt("2026-12-27 19:00"), fullPlan("ГПВ 28.12.2026", "16:00-19:00.")},
		{2, planAt("2026-12-28 19:00"), fullPlan("ГПВ 29.12.2026", "06:00-08:00; 14:00-17:00.")},
		{3, planAt("2026-12-28 20:00"), "Новини"}, {4, planAt("2026-12-28 21:00"), "Новини"}, {5, planAt("2026-12-29 08:00"), ""},
	}
	post("2026-12-29 09:00", "Черги ГПВ: чому вони змінюються")
	day(0, "06:00–08:00 14:00–17:00") // found on an older page
	day(1, "unknown")
	said(0, "") // the first schedule is not news

	post("2026-12-29 11:00", "ГПВ на 29 грудня\nДодаткові години відсутності:\nПідчерга 3.1 – 20:00-22:00\nПідчерга 5.2 – 20:00-22:00")
	day(0, "06:00–08:00 14:00–17:00 20:00–22:00")
	said(1, "The schedule for 29.12 has changed (3.1):\n06:00–08:00, 14:00–17:00, 20:00–22:00\nWas: 06:00–08:00, 14:00–17:00")
	post("2026-12-29 11:30", "ГПВ на 29 грудня\nПідчерга 1.1 – 20:00-22:00")
	said(1, "")
	post("2026-12-29 12:00", fullPlan("Оновлено ГПВ на 29.12.2026 (з 12:00). Додаткові години", "14:00-18:00."))
	day(0, "06:00–08:00 14:00–18:00") // the past is kept, the rest is replaced
	said(2, "14:00–18:00")

	o.warn()
	said(2, "")
	now = planAt("2026-12-29 13:10")
	o = open() // restart
	o.warn()
	said(3, "starts at 14:00 (in 50 min).\nPower should be back at 18:00, after 4 h 0 min.")
	o.warn()
	if err := o.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	said(3, "")

	post("2026-12-29 19:00", fullPlan("ГПВ 30.12.2026", "вимкнень немає."))
	day(1, "")
	said(4, "Outage schedule for 30.12 (3.1):\nno outages")
	post("2026-12-29 21:00", fullPlan("ГПВ 30.12.2026", "00:00-02:00; 22:00-24:00."))
	said(5, "Was: no outages")
	post("2026-12-30 19:00", fullPlan("ГПВ 31.12.2026", "00:00-03:00."))
	if n := o.json()["next"].([]span); len(n) != 1 || n[0] != (span{planAt("2026-12-30 22:00"), planAt("2026-12-31 03:00")}) {
		t.Errorf("over midnight: %v", n)
	}
	said(6, "31.12")

	on, now = false, planAt("2026-12-30 21:30")
	o.warn()
	said(6, "") // already dark
	post("2026-12-30 21:40", "ГПВ 31.12.2026: години відсутності електроенергії на зображенні")
	if u := o.json()["unread"]; u != fmt.Sprintf("https://t.me/chan/%d", len(ch.posts)) {
		t.Errorf("unread: %v", u)
	}
	said(7, fmt.Sprintf("could not be read. Check it yourself:\nhttps://t.me/chan/%d", len(ch.posts)))
	if o.refresh(context.Background()) != nil {
		t.Fatal("refresh")
	}
	said(7, "") // once
	day(1, "00:00–03:00")
	post("2026-12-30 21:50", fullPlan("ГПВ 31.12.2026", "00:00-03:00."))
	said(7, "") // the same schedule again
	if u := o.json()["unread"]; u != nil {
		t.Errorf("still unread: %v", u)
	}

	ch.fail, ch.requests = true, 0
	if o.refresh(context.Background()) == nil || o.json()["error"] == nil || ch.requests != 1 {
		t.Error("failure not reported")
	}
	day(1, "00:00–03:00") // the last known schedule stays
	ch.fail, ch.posts = false, nil
	if err := o.refresh(context.Background()); err != errNoPreview {
		t.Errorf("empty channel: %v", err)
	}
	settings.Update(func(s *Settings) { s.PlanChannel = "" })
	if o.refresh(context.Background()) != nil || o.json()["enabled"] != false {
		t.Error("not off")
	}
}

func TestPlanSettings(t *testing.T) {
	a := newTestApp(t)
	for body, code := range map[string]int{"planChannel=a+b": 400, "planQueue=x": 400, "planWarnMinutes=721": 400,
		"planChannel=https://t.me/some_channel&planQueue=3,1&planWarnMinutes=30&planAlert=0": 200} {
		if c, j := call(t, a, "POST", "/api/settings", body); c != code {
			t.Errorf("%s: %d %v", body, c, j)
		}
	}
	if s := a.settings.Get(); s.PlanChannel != "some_channel" || s.PlanQueue != "3.1" || s.PlanWarnMinutes != 30 || s.PlanAlert {
		t.Errorf("%+v", s)
	}
	if c, j := call(t, a, "GET", "/api/plan", ""); c != 200 || j["enabled"] != true || len(j["days"].([]any)) != 2 {
		t.Errorf("%d %v", c, j)
	}
}
