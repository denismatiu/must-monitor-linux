package monitor

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	planEvery       = 10 * time.Minute
	planMaxPages    = 6
	planKeepDays    = 2
	defaultPlanWarn = 60
)

// OutagePlan reads the schedule of planned outages from a public Telegram channel, through the
// channel's web preview (t.me/s/NAME): no bot and no account are needed.
type OutagePlan struct {
	settings *Store[Settings]
	data     *Store[PlanData]
	notify   func(string)
	now      func() int64
	gridOn   func() *bool
	base     string
	client   *http.Client
	loc      *time.Location
	wake     chan struct{}

	refreshing sync.Mutex
	mu         sync.Mutex
	lastError  string
}

// PlanData is what was read, kept so that a restart does not repeat notifications.
type PlanData struct {
	Channel   string     `json:"channel"`
	CheckedAt int64      `json:"checkedAt"`
	Posts     []PlanPost `json:"posts"` // by id; replaced as a whole, never modified in place
	// the last post that looks like a schedule but could not be read, 0 = none
	Unread     int   `json:"unread,omitempty"`
	UnreadAt   int64 `json:"unreadAt,omitempty"`
	UnreadSent int   `json:"unreadSent,omitempty"` // the last one the user was told about
	// what the user was already told: date -> periods, for SentFor = "channel queue"
	SentFor  string            `json:"sentFor,omitempty"`
	Sent     map[string]string `json:"sent,omitempty"`
	WarnedAt int64             `json:"warnedAt,omitempty"` // start of the outage last warned about
}

// PlanPost is one schedule: minutes of the day without power for each queue it lists.
type PlanPost struct {
	Id     int                 `json:"id"`
	At     int64               `json:"at"`
	Date   string              `json:"date"` // 2026-01-31
	Queues map[string][][2]int `json:"queues"`
}

func newOutagePlan(s *Store[Settings], dir string, now func() int64, notify func(string), gridOn func() *bool) (*OutagePlan, error) {
	data, err := openStore(filepath.Join(dir, "plan.json"), PlanData{})
	return &OutagePlan{settings: s, data: data, notify: notify, now: now, gridOn: gridOn, base: "https://t.me/s/",
		client: &http.Client{Timeout: 20 * time.Second}, loc: kyiv(), wake: make(chan struct{}, 1)}, err
}

func kyiv() *time.Location {
	for _, n := range []string{"Europe/Kyiv", "Europe/Kiev"} {
		if l, err := time.LoadLocation(n); err == nil {
			return l
		}
	}
	return time.Local
}

// ---------- reading posts ----------

type channelPost struct {
	id   int
	at   int64
	text string
}

var (
	planChannelRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,31}$`)
	planQueueRe   = regexp.MustCompile(`^\d{1,2}(\.\d)?$`)

	postSplitRe = regexp.MustCompile(`<div class="tgme_widget_message_wrap`)
	postIdRe    = regexp.MustCompile(`data-post="[^"/]+/(\d+)"`)
	postTimeRe  = regexp.MustCompile(`<time datetime="([^"]+)"`)
	postTextRe  = regexp.MustCompile(`(?s)js-message_text"[^>]*>(.*?)</div>`)
	brRe        = regexp.MustCompile(`<br\s*/?>`)
	tagRe       = regexp.MustCompile(`<[^>]*>`)

	planLineRe  = regexp.MustCompile(`(?i)^[^\p{L}\d]*(?:(?:під)?черг[аи]|груп[аи])\s*№?\s*(\d{1,2}(?:\.\d)?)\s*\.?\s*[:–—-]\s*(.*)$`)
	planRangeRe = regexp.MustCompile(`(\d{1,2})[:.](\d\d)\s*(?:[–—-]|до)\s*(\d{1,2})[:.](\d\d)`)
	planNoneRe  = regexp.MustCompile(`(?i)немає|без (?:від|ви)|не (?:ви|від)`)
	planTopicRe = regexp.MustCompile(`(?i)ГПВ|погодинн`)
	planHoursRe = regexp.MustCompile(`(?i)години відсутності`)
	planOffRe   = regexp.MustCompile(`(?i)скасован|відмінен|не (?:буд\S+ )?застосов`)
	planDateRe  = regexp.MustCompile(`(\d{1,2})\.(\d{1,2})(?:\.(20\d\d))?(?:[^\d:]|$)`)
	planWordRe  = regexp.MustCompile(`(?i)(\d{1,2})\s+(січня|лютого|березня|квітня|травня|червня|липня|серпня|вересня|жовтня|листопада|грудня)`)
	planMonths  = []string{"січня", "лютого", "березня", "квітня", "травня", "червня", "липня", "серпня", "вересня", "жовтня", "листопада", "грудня"}
)

// planChannel takes a channel as people write it: name, @name or a t.me link.
func planChannel(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for _, p := range []string{"https://", "http://", "t.me/", "telegram.me/", "s/", "@"} {
		s = strings.TrimPrefix(s, p)
	}
	s, _, _ = strings.Cut(s, "/")
	s, _, _ = strings.Cut(s, "?")
	return s, s == "" || planChannelRe.MatchString(s)
}

func validPlanQueue(s string) bool { return s == "" || planQueueRe.MatchString(s) }
func validPlanWarn(n int) bool     { return n >= 0 && n <= 720 }

func plainText(s string) string {
	s = html.UnescapeString(tagRe.ReplaceAllString(brRe.ReplaceAllString(s, "\n"), ""))
	return strings.ReplaceAll(s, "\u00a0", " ")
}

func parseChannel(page string) []channelPost {
	var out []channelPost
	for _, b := range postSplitRe.Split(page, -1)[1:] {
		id, tm := postIdRe.FindStringSubmatch(b), postTimeRe.FindStringSubmatch(b)
		if id == nil || tm == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, tm[1])
		if err != nil {
			continue
		}
		p := channelPost{at: at.UnixMilli()}
		p.id, _ = strconv.Atoi(id[1])
		if x := postTextRe.FindStringSubmatch(b); x != nil {
			p.text = plainText(x[1])
		}
		out = append(out, p)
	}
	return out
}

// planDate finds the day a schedule is for. The year may be missing: then the nearest one is meant.
func planDate(head string, at time.Time) (string, bool) {
	d, m, y := 0, 0, 0
	if x := planDateRe.FindStringSubmatch(head); x != nil {
		d, _ = strconv.Atoi(x[1])
		m, _ = strconv.Atoi(x[2])
		y, _ = strconv.Atoi(x[3])
	} else if x := planWordRe.FindStringSubmatch(head); x != nil {
		d, _ = strconv.Atoi(x[1])
		m = slices.Index(planMonths, strings.ToLower(x[2])) + 1
	}
	if y == 0 {
		y = at.Year()
		if at.Month() == time.December && m == 1 {
			y++
		} else if at.Month() == time.January && m == 12 {
			y--
		}
	}
	day := time.Date(y, time.Month(m), d, 0, 0, 0, 0, at.Location())
	if d == 0 || m == 0 || day.Day() != d || int(day.Month()) != m || day.Sub(at).Abs() > 8*24*time.Hour {
		return "", false
	}
	return day.Format(time.DateOnly), true
}

// parsePlan reads a schedule. looksLike without a result means a schedule we failed to understand:
// the user must be told, not shown an old one as if nothing had happened.
func parsePlan(p channelPost, loc *time.Location) (plan *PlanPost, looksLike bool) {
	queues, head, broken := map[string][][2]int{}, "", false
	for line := range strings.Lines(p.text) {
		m := planLineRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			if len(queues) == 0 {
				head += line
			}
			continue
		}
		var list [][2]int
		for _, r := range planRangeRe.FindAllStringSubmatch(m[2], -1) {
			var n [4]int
			for i := range n {
				n[i], _ = strconv.Atoi(r[i+1])
			}
			a, b := n[0]*60+n[1], n[2]*60+n[3]
			if n[1] > 59 || n[3] > 59 || a >= 1440 || b > 1440 || a == b {
				broken = true
				continue
			}
			if b < a {
				b += 1440 // over midnight
			}
			list = append(list, [2]int{a, b})
		}
		if len(list) == 0 && !planNoneRe.MatchString(m[2]) {
			broken = true
		}
		queues[m[1]] = append(queues[m[1]], list...)
	}
	topic := planTopicRe.MatchString(head)
	if len(queues) == 0 {
		_, dated := planDate(head, time.UnixMilli(p.at).In(loc))
		return nil, topic && (planHoursRe.MatchString(head) || dated && planOffRe.MatchString(head))
	}
	date, ok := planDate(head, time.UnixMilli(p.at).In(loc))
	if broken || !ok {
		return nil, topic || len(queues) > 1
	}
	return &PlanPost{p.id, p.at, date, queues}, true
}

// ---------- the schedule of one queue ----------

type span = [2]int64 // ms

func joinSpans(l []span) []span {
	slices.SortFunc(l, func(a, b span) int { return int((a[0] - b[0]) / 1000) })
	var out []span
	for _, s := range l {
		if n := len(out); n > 0 && s[0] <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], s[1])
		} else if s[1] > s[0] {
			out = append(out, s)
		}
	}
	return out
}

// planDay puts together all posts about one day. A post that lists every queue replaces the schedule,
// but it leaves out the hours that have already passed; a post with a few queues only adds hours to
// theirs. The wording ("additional hours") is used for both, so only the number of queues tells.
func planDay(posts []PlanPost, date, queue string, loc *time.Location) (known bool, spans []span) {
	most := 0
	for _, p := range posts {
		most = max(most, len(p.Queues))
	}
	day, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil {
		return false, nil
	}
	for _, p := range posts {
		mine, listed := p.Queues[queue]
		if p.Date != date || !listed {
			continue
		}
		var add []span
		for _, m := range mine {
			at := func(min int) int64 {
				return time.Date(day.Year(), day.Month(), day.Day(), 0, min, 0, 0, loc).UnixMilli()
			}
			add = append(add, span{at(m[0]), at(m[1])})
		}
		if len(p.Queues)*4 >= most*3 {
			for i := range spans {
				spans[i][1] = min(spans[i][1], p.At)
			}
			known = true
		}
		spans = joinSpans(append(spans, add...))
		known = known || len(spans) > 0
	}
	return known, spans
}

func (o *OutagePlan) dates() []string { // yesterday, today, tomorrow
	t := time.UnixMilli(o.now()).In(o.loc)
	out := make([]string, 3)
	for i := range out {
		out[i] = time.Date(t.Year(), t.Month(), t.Day()+i-1, 12, 0, 0, 0, o.loc).Format(time.DateOnly)
	}
	return out
}

// upcoming joins the days: 22:00-24:00 and 00:00-02:00 are one outage.
func (o *OutagePlan) upcoming(posts []PlanPost, queue string) []span {
	var all []span
	for _, d := range o.dates() {
		_, l := planDay(posts, d, queue, o.loc)
		all = append(all, l...)
	}
	all = joinSpans(all)
	now := o.now()
	return slices.DeleteFunc(all, func(s span) bool { return s[1] <= now })
}

// spanTexts: as in the schedule itself, the end of the day is 24:00.
func (o *OutagePlan) spanTexts(l []span) []string {
	out := []string{}
	for _, s := range l {
		a, b := time.UnixMilli(s[0]).In(o.loc), time.UnixMilli(s[1]).In(o.loc).Format("15:04")
		if b == "00:00" {
			b = "24:00"
		}
		out = append(out, a.Format("15:04")+"–"+b)
	}
	return out
}

// ---------- fetching ----------

func (o *OutagePlan) fetch(ctx context.Context, channel string, before int) ([]channelPost, error) {
	u := o.base + channel
	if before > 0 {
		u += "?before=" + strconv.Itoa(before)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("t.me: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return parseChannel(string(body)), err
}

var errNoPreview = errors.New("no public posts") // translated by the page

func (o *OutagePlan) refresh(ctx context.Context) error {
	o.refreshing.Lock()
	defer o.refreshing.Unlock()
	s := o.settings.Get()
	if s.PlanChannel == "" {
		return nil
	}
	err := o.read(ctx, s.PlanChannel)
	o.mu.Lock()
	old := o.lastError
	o.lastError = ""
	if err != nil {
		o.lastError = err.Error()
	}
	o.mu.Unlock()
	if err != nil {
		if old != err.Error() {
			log.Printf("outage schedule: %v", err)
		}
		return err
	}
	o.tell()
	return nil
}

func (o *OutagePlan) read(ctx context.Context, channel string) error {
	d := o.data.Get()
	if d.Channel != channel {
		d = PlanData{Channel: channel}
	}
	dates := o.dates()
	// Today's schedule is usually posted yesterday evening. Later only what is new is needed.
	day, _ := time.ParseInLocation(time.DateOnly, dates[0], o.loc)
	from := max(day.UnixMilli(), d.CheckedAt-3600_000)
	var raw []channelPost
	for before, n := 0, 0; n < planMaxPages; n++ {
		page, err := o.fetch(ctx, channel, before)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		raw = append(raw, page...)
		first := slices.MinFunc(page, func(a, b channelPost) int { return a.id - b.id })
		if first.at < from || first.id <= 1 || (before > 0 && first.id >= before) {
			break
		}
		before = first.id
	}
	if len(raw) == 0 {
		return errNoPreview
	}
	oldest, _ := time.ParseInLocation(time.DateOnly, dates[1], o.loc)
	keep := oldest.AddDate(0, 0, -planKeepDays).Format(time.DateOnly)
	byId := map[int]PlanPost{}
	for _, p := range d.Posts {
		byId[p.Id] = p
	}
	unread, unreadAt := d.Unread, d.UnreadAt
	for _, r := range raw {
		p, looksLike := parsePlan(r, o.loc)
		if p != nil { // also when the post was edited
			byId[p.Id] = *p
			if r.id == unread {
				unread = 0
			}
		} else if looksLike && r.id >= unread {
			unread, unreadAt = r.id, r.at
		}
	}
	posts := slices.SortedFunc(maps.Values(byId), func(a, b PlanPost) int { return a.Id - b.Id })
	posts = slices.DeleteFunc(posts, func(p PlanPost) bool { return p.Date < keep })
	if n := len(posts); n > 0 && posts[n-1].Id > unread || o.now()-unreadAt > 36*3600_000 {
		unread = 0 // a newer one was read, or it is about a day that has passed
	}
	return o.data.Update(func(x *PlanData) {
		if x.Channel != channel {
			*x = PlanData{Channel: channel}
		}
		x.Posts, x.CheckedAt, x.Unread, x.UnreadAt = posts, o.now(), unread, unreadAt
	})
}

// run works until ctx is cancelled.
func (o *OutagePlan) run(ctx context.Context) {
	var last time.Time
	for ctx.Err() == nil {
		if last.IsZero() || time.Since(last) >= planEvery {
			last = time.Now()
			o.refresh(ctx)
		}
		o.warn()
		select {
		case <-o.wake:
			last = time.Time{}
		case <-time.After(30 * time.Second):
		case <-ctx.Done():
		}
	}
}

// ---------- notifications ----------

// tell reports a new or changed schedule for today and tomorrow. The first schedule after the
// channel or the queue is set is not news: the user is looking at it.
func (o *OutagePlan) tell() {
	s, d := o.settings.Get(), o.data.Get()
	if s.PlanQueue == "" || d.Channel != s.PlanChannel {
		return
	}
	key := s.PlanChannel + " " + s.PlanQueue
	sent, first := map[string]string{}, d.SentFor != key
	dates, now := o.dates(), o.now()
	changed := first
	for _, date := range dates[1:] {
		old, was := d.Sent[date]
		if was && !first {
			sent[date] = old
		}
		known, spans := planDay(d.Posts, date, s.PlanQueue, o.loc)
		if !known {
			continue
		}
		text := strings.Join(o.spanTexts(spans), ", ")
		if !first && was && old == text {
			continue
		}
		sent[date], changed = text, true
		over := len(spans) > 0 && spans[len(spans)-1][1] <= now
		if first || !s.PlanAlert || over && !was {
			continue
		}
		none := s.msg("відключень немає", "no outages")
		if text == "" {
			text = none
		}
		if old == "" {
			old = none
		}
		day := date[8:] + "." + date[5:7]
		if was {
			o.notify(fmt.Sprintf(s.msg("🔄 Графік на %s змінено (%s):\n%s\nБуло: %s", "🔄 The schedule for %s has changed (%s):\n%s\nWas: %s"), day, s.PlanQueue, text, old))
		} else {
			o.notify(fmt.Sprintf(s.msg("📅 Графік відключень на %s (%s):\n%s", "📅 Outage schedule for %s (%s):\n%s"), day, s.PlanQueue, text))
		}
	}
	if d.Unread > d.UnreadSent {
		changed = true
		if !first && s.PlanAlert {
			o.notify(fmt.Sprintf(s.msg("⚠️ У каналі новий допис про графік відключень, але прочитати його не вдалося. Перевірте самі:\n%s",
				"⚠️ The channel has a new post about the outage schedule, but it could not be read. Check it yourself:\n%s"),
				o.postLink(s.PlanChannel, d.Unread)))
		}
	}
	if changed {
		o.data.Update(func(x *PlanData) { x.SentFor, x.Sent, x.UnreadSent = key, sent, max(x.UnreadSent, d.Unread) })
	}
}

func (o *OutagePlan) postLink(channel string, id int) string {
	return "https://t.me/" + channel + "/" + strconv.Itoa(id)
}

// warn reminds about the next planned outage some time before it.
func (o *OutagePlan) warn() {
	s, d := o.settings.Get(), o.data.Get()
	if s.PlanWarnMinutes == 0 || s.PlanQueue == "" || s.PlanChannel == "" || d.Channel != s.PlanChannel {
		return
	}
	if on := o.gridOn(); on == nil || !*on {
		return
	}
	now := o.now()
	for _, p := range o.upcoming(d.Posts, s.PlanQueue) {
		left := p[0] - now
		if left <= 0 {
			continue
		}
		if left > int64(s.PlanWarnMinutes)*60_000 || p[0] == d.WarnedAt {
			return
		}
		o.data.Update(func(x *PlanData) { x.WarnedAt = p[0] })
		at := func(ms int64) string { return time.UnixMilli(ms).In(o.loc).Format("15:04") }
		o.notify(fmt.Sprintf(s.msg("⏰ О %s за графіком вимкнуть світло (через %s).\nМає з'явитися о %s, тривалість %s.",
			"⏰ A planned outage starts at %s (in %s).\nPower should be back at %s, after %s."),
			at(p[0]), fmtDuration(s, left+59_999), at(p[1]), fmtDuration(s, p[1]-p[0])))
		return
	}
}

// ---------- web ----------

func (o *OutagePlan) json() map[string]any {
	s, d := o.settings.Get(), o.data.Get()
	if s.PlanChannel == "" || s.PlanQueue == "" {
		return map[string]any{"enabled": false}
	}
	o.mu.Lock()
	lastError := o.lastError
	o.mu.Unlock()
	if d.Channel != s.PlanChannel {
		d = PlanData{}
	}
	days, queues, most := []any{}, []string{}, 0
	for _, date := range o.dates()[1:] {
		known, spans := planDay(d.Posts, date, s.PlanQueue, o.loc)
		if spans == nil {
			spans = []span{}
		}
		days = append(days, map[string]any{"date": date, "known": known, "periods": spans, "texts": o.spanTexts(spans)})
	}
	for _, p := range d.Posts {
		if len(p.Queues) >= most {
			most, queues = len(p.Queues), slices.Sorted(maps.Keys(p.Queues))
		}
	}
	next := o.upcoming(d.Posts, s.PlanQueue)
	if next == nil {
		next = []span{}
	}
	link, unread := "https://t.me/"+s.PlanChannel, any(nil)
	if d.Unread > 0 {
		unread = o.postLink(s.PlanChannel, d.Unread)
	}
	return map[string]any{"enabled": true, "channel": s.PlanChannel, "queue": s.PlanQueue, "url": link, "checkedAt": d.CheckedAt,
		"error": orNull(lastError), "unread": unread, "days": days, "next": next, "queues": queues}
}

func (a *App) planRefresh(w http.ResponseWriter, r *http.Request) {
	if err := a.plan.refresh(r.Context()); err != nil {
		jsonError(w, 502, err.Error())
		return
	}
	writeJson(w, a.plan.json())
}
