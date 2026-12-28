package monitor

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"
)

// Optional password. Without one everything is open, as before.

const (
	scopeSettings = "settings" // anyone may look, only settings need the password
	scopeAll      = "all"

	authCookie = "must_session"

	sessionMs   = 90 * 24 * 3600_000
	maxSessions = 30
	maxFails    = 5
	failPause   = time.Minute
	minPassword = 8
	maxPassword = 200
)

// authIterations: about half a second on a very old CPU. Tests use fewer.
var authIterations = 200_000

type session struct {
	Hash    string `json:"hash"` // of the cookie: a leaked file must not let anyone in
	Expires int64  `json:"expires"`
}

type authData struct {
	Salt       []byte    `json:"salt,omitempty"`
	Hash       []byte    `json:"hash,omitempty"`
	Iterations int       `json:"iterations,omitempty"`
	Scope      string    `json:"scope,omitempty"`
	Sessions   []session `json:"sessions,omitempty"` // replaced as a whole, never modified in place
}

type loginFails struct {
	n     int
	until time.Time
}

type Auth struct {
	store  *Store[authData]
	broken bool // the file can't be read: stay locked rather than silently open up
	now    func() int64

	mu    sync.Mutex // one password check at a time: they are slow on purpose
	fails map[string]loginFails
}

func openAuth(path string, now func() int64) (*Auth, error) {
	a := &Auth{store: &Store[authData]{path: path}, now: now, fails: map[string]loginFails{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return a, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &a.store.v)
	}
	a.broken = err != nil
	return a, err
}

func (a *Auth) enabled() bool { return a.broken || len(a.store.Get().Hash) > 0 }

func (a *Auth) scope() string {
	if s := a.store.Get().Scope; !a.broken && s == scopeSettings {
		return s
	}
	return scopeAll
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return base64.RawStdEncoding.EncodeToString(h[:])
}

func (a *Auth) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(authCookie)
	if err != nil || a.broken {
		return false
	}
	h, now := tokenHash(c.Value), a.now()
	return slices.ContainsFunc(a.store.Get().Sessions, func(s session) bool { return s.Hash == h && s.Expires > now })
}

// need wraps a handler that requires the password: always, or only if the whole site is protected.
func (a *Auth) need(always bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.enabled() && (always || a.scope() == scopeAll) && !a.loggedIn(r) {
			jsonError(w, 401, "login required")
			return
		}
		next(w, r)
	}
}

// proxied: the request came through a web server on this computer (deploy/nginx.conf). Its headers
// must not be believed when they come from anywhere else.
func proxied(r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func clientIP(r *http.Request) string {
	if ip := net.ParseIP(r.Header.Get("X-Real-IP")); ip != nil && proxied(r) {
		return ip.String()
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}

func overHttps(r *http.Request) bool {
	return proxied(r) && r.Header.Get("X-Forwarded-Proto") == "https"
}

// check verifies the password; pause is true if this address has failed too often.
func (a *Auth) check(r *http.Request, password string) (ok, pause bool) {
	ip := clientIP(r)
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.fails[ip]
	if f.n >= maxFails {
		if time.Now().Before(f.until) {
			return false, true
		}
		f = loginFails{}
	}
	d := a.store.Get()
	if !a.broken && len(d.Hash) > 0 && len(password) <= maxPassword {
		h, err := pbkdf2.Key(sha256.New, password, d.Salt, d.Iterations, len(d.Hash))
		ok = err == nil && subtle.ConstantTimeCompare(h, d.Hash) == 1
	}
	if ok {
		delete(a.fails, ip)
		return true, false
	}
	if len(a.fails) > 1000 {
		a.fails = map[string]loginFails{}
	}
	a.fails[ip] = loginFails{f.n + 1, time.Now().Add(failPause)}
	log.Printf("wrong dashboard password from %s", ip)
	return false, false
}

func (a *Auth) newSession(w http.ResponseWriter, r *http.Request, others []session) []session {
	token := rand.Text() + rand.Text()
	http.SetCookie(w, &http.Cookie{Name: authCookie, Value: token, Path: "/", MaxAge: sessionMs / 1000, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: overHttps(r)})
	now := a.now()
	out := slices.DeleteFunc(slices.Clone(others), func(s session) bool { return s.Expires <= now })
	out = append(out, session{tokenHash(token), now + sessionMs})
	return out[max(0, len(out)-maxSessions):]
}

func (a *Auth) statusApi(w http.ResponseWriter, r *http.Request) {
	scope := a.scope()
	if !a.enabled() {
		scope = scopeSettings // what the form offers first
	}
	writeJson(w, map[string]any{"enabled": a.enabled(), "scope": scope, "loggedIn": a.loggedIn(r), "broken": a.broken})
}

func (a *Auth) refuse(w http.ResponseWriter, r *http.Request, pause bool) {
	lang := r.Form.Get("lang")
	if pause {
		jsonError(w, 429, pick(lang, "забагато спроб, зачекайте хвилину", "too many attempts, wait a minute"))
		return
	}
	jsonError(w, 403, pick(lang, "невірний пароль", "wrong password"))
}

func (a *Auth) loginApi(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	if ok, pause := a.check(r, r.PostForm.Get("password")); !ok {
		a.refuse(w, r, pause)
		return
	}
	a.store.Update(func(d *authData) { d.Sessions = a.newSession(w, r, d.Sessions) })
	writeJson(w, map[string]bool{"ok": true})
}

func (a *Auth) logoutApi(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(authCookie); err == nil {
		h := tokenHash(c.Value)
		a.store.Update(func(d *authData) {
			d.Sessions = slices.DeleteFunc(slices.Clone(d.Sessions), func(s session) bool { return s.Hash == h })
		})
	}
	http.SetCookie(w, &http.Cookie{Name: authCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: overHttps(r)})
	writeJson(w, map[string]bool{"ok": true})
}

// passwordApi sets, changes or (remove=1) removes the password, or changes only the scope.
// With a password set, the current one is required even when logged in.
func (a *Auth) passwordApi(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	f, lang := r.PostForm, r.PostForm.Get("lang")
	password, scope, remove := f.Get("new"), f.Get("scope"), f.Get("remove") == "1"
	if a.enabled() {
		if ok, pause := a.check(r, f.Get("current")); !ok {
			a.refuse(w, r, pause)
			return
		}
	} else if password == "" {
		jsonError(w, 400, pick(lang, "вкажіть пароль", "enter a password"))
		return
	}
	if scope != scopeSettings && scope != scopeAll && !remove {
		jsonError(w, 400, "scope must be settings or all")
		return
	}
	if password != "" && (len([]rune(password)) < minPassword || len(password) > maxPassword) {
		jsonError(w, 400, pick(lang, "пароль має бути не коротший за 8 символів", "the password must be at least 8 characters"))
		return
	}
	var salt, hash []byte
	if password != "" && !remove {
		salt = make([]byte, 16)
		rand.Read(salt)
		var err error
		if hash, err = pbkdf2.Key(sha256.New, password, salt, authIterations, 32); err != nil {
			jsonError(w, 500, err.Error())
			return
		}
	}
	err := a.store.Update(func(d *authData) {
		switch {
		case remove:
			*d = authData{}
		case hash != nil: // a new password logs out every other browser
			*d = authData{Salt: salt, Hash: hash, Iterations: authIterations, Scope: scope, Sessions: a.newSession(w, r, nil)}
		default:
			d.Scope = scope
		}
	})
	if err != nil {
		jsonError(w, 500, err.Error())
		return
	}
	log.Printf("dashboard password: %s", map[bool]string{true: "removed", false: "changed"}[remove])
	writeJson(w, map[string]bool{"ok": true})
}
