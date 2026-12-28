package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	tgRetry    = 30 * time.Second
	tgMaxAgeMs = 24 * 3600_000
)

var tokenRe = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)

func validToken(s string) bool { return tokenRe.MatchString(s) }

// TelegramError is an answer from the Bot API other than "ok".
type TelegramError struct {
	code int
	msg  string
}

func (e *TelegramError) Error() string { return e.msg }

type tgMsg struct {
	created int64
	text    string
}

// Telegram sends messages through the Bot API. Messages are queued and retried, because when the
// power goes out the internet often goes with it. The queue is kept in a file, so a restart in the
// middle of an outage doesn't lose messages; a message leaves the queue only once it is dealt with.
type Telegram struct {
	settings *Store[Settings]
	now      func() int64
	path     string
	api      string
	client   *http.Client
	retry    time.Duration
	wake     chan struct{}

	mu        sync.Mutex
	queue     []tgMsg
	lastError string
	lastSent  int64
}

func newTelegram(s *Store[Settings], dir string, now func() int64) *Telegram {
	t := &Telegram{
		settings: s, now: now, path: filepath.Join(dir, "telegram-queue.txt"),
		api: "https://api.telegram.org", client: &http.Client{Timeout: 20 * time.Second},
		retry: tgRetry, wake: make(chan struct{}, 1),
	}
	t.load()
	return t
}

// One message per line: "<created ms>\t<text with \ and newline escaped>".
var (
	tgEscape   = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
	tgUnescape = strings.NewReplacer(`\\`, `\`, `\n`, "\n")
)

func (t *Telegram) load() {
	data, err := os.ReadFile(t.path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		ts, text, ok := strings.Cut(line, "\t")
		created, err := strconv.ParseInt(ts, 10, 64)
		if ok && err == nil {
			t.queue = append(t.queue, tgMsg{created, tgUnescape.Replace(text)})
		}
	}
}

// persist saves the queue; t.mu must be held.
func (t *Telegram) persist() {
	if len(t.queue) == 0 {
		os.Remove(t.path)
		return
	}
	var b strings.Builder
	for _, m := range t.queue {
		fmt.Fprintf(&b, "%d\t%s\n", m.created, tgEscape.Replace(m.text))
	}
	if err := writeAtomically(t.path, []byte(b.String())); err != nil {
		log.Printf("telegram queue: %v", err)
	}
}

func (t *Telegram) enqueue(text string) {
	t.mu.Lock()
	t.queue = append(t.queue, tgMsg{t.now(), text})
	t.persist()
	t.mu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *Telegram) head() (tgMsg, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.queue) == 0 {
		return tgMsg{}, false
	}
	return t.queue[0], true
}

func (t *Telegram) pop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.queue = t.queue[1:]
	t.persist()
}

func (t *Telegram) run(ctx context.Context) {
	for ctx.Err() == nil {
		m, ok := t.head()
		if !ok {
			select {
			case <-t.wake:
			case <-ctx.Done():
			}
			continue
		}
		s := t.settings.Get()
		if !s.telegramReady() || t.now()-m.created > tgMaxAgeMs {
			t.pop()
			continue
		}
		err := t.send(ctx, s.TgToken, s.TgChatId, m.text)
		var te *TelegramError
		if err == nil {
			t.pop()
		} else if errors.As(err, &te) && te.code != 429 && te.code >= 400 && te.code < 500 {
			// bad token / chat id: retrying won't help
			log.Printf("telegram: message dropped: %v", err)
			t.pop()
		} else {
			select {
			case <-time.After(t.retry):
			case <-ctx.Done():
			}
		}
	}
}

func (t *Telegram) status() (lastError string, lastSent int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastError, t.lastSent
}

func (t *Telegram) send(ctx context.Context, token, chatId, text string) error {
	err := t.call(ctx, token, "sendMessage", url.Values{"chat_id": {chatId}, "text": {text}}, nil)
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		t.lastError = err.Error()
		return err
	}
	t.lastError, t.lastSent = "", t.now()
	return nil
}

type tgChat struct {
	Id        json.Number `json:"id"`
	Title     string      `json:"title"`
	FirstName string      `json:"first_name"`
	LastName  string      `json:"last_name"`
	Username  string      `json:"username"`
}

func (c tgChat) name() string {
	for _, s := range []string{c.Title, c.FirstName + " " + c.LastName, c.Username} {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

// ChatInfo is a chat that recently wrote to the bot.
type ChatInfo struct {
	Id    string `json:"id"`
	Title string `json:"title"`
}

func (t *Telegram) detectChats(ctx context.Context, token string) ([]ChatInfo, error) {
	type withChat struct {
		Chat *tgChat `json:"chat"`
	}
	var updates []struct {
		Message       withChat `json:"message"`
		ChannelPost   withChat `json:"channel_post"`
		MyChatMember  withChat `json:"my_chat_member"`
		EditedMessage withChat `json:"edited_message"`
	}
	if err := t.call(ctx, token, "getUpdates", nil, &updates); err != nil {
		return nil, err
	}
	out := []ChatInfo{}
	seen := map[string]int{}
	for _, u := range updates {
		for _, w := range []withChat{u.Message, u.ChannelPost, u.MyChatMember, u.EditedMessage} {
			if w.Chat == nil {
				continue
			}
			info := ChatInfo{w.Chat.Id.String(), w.Chat.name()}
			if i, ok := seen[info.Id]; ok {
				out[i] = info
				continue
			}
			seen[info.Id] = len(out)
			out = append(out, info)
		}
	}
	return out, nil
}

func (t *Telegram) call(ctx context.Context, token, method string, form url.Values, result any) error {
	if !validToken(token) {
		return &TelegramError{400, "invalid token format / невірний формат токена"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.api+"/bot"+token+"/"+method, strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("bad request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := t.client.Do(req)
	if err != nil {
		// url.Error prints the URL, which contains the bot token: keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	var j struct {
		Ok          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	json.Unmarshal(body, &j)
	if resp.StatusCode/100 != 2 || !j.Ok {
		if j.Description == "" {
			j.Description = "HTTP " + strconv.Itoa(resp.StatusCode)
		}
		return &TelegramError{resp.StatusCode, j.Description}
	}
	if result != nil {
		return json.Unmarshal(j.Result, result)
	}
	return nil
}
