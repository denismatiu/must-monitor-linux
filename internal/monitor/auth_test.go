package monitor

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// browser keeps the cookie between calls.
type browser struct {
	t      *testing.T
	a      *App
	ip     string
	cookie string
}

func (b *browser) do(method, path, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host, r.RemoteAddr = "192.168.1.5:8080", b.ip+":1234"
	if method == "POST" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-Must-Monitor", "1")
	}
	if b.cookie != "" {
		r.Header.Set("Cookie", authCookie+"="+b.cookie)
	}
	w := httptest.NewRecorder()
	b.a.handler().ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if !c.HttpOnly || c.SameSite == 0 {
			b.t.Errorf("weak cookie %v", c)
		}
		b.cookie = c.Value
	}
	return w.Code, w.Body.String()
}

func (b *browser) want(code int, method, path, body string) {
	b.t.Helper()
	if c, s := b.do(method, path, body); c != code {
		b.t.Errorf("%s %s %s: %d %.120s, want %d", method, path, body, c, s, code)
	}
}

func TestAuth(t *testing.T) {
	a := newTestApp(t)
	me, other := &browser{t: t, a: a, ip: "10.0.0.1"}, &browser{t: t, a: a, ip: "10.0.0.2"}
	viewer := []string{"/api/state", "/api/history", "/api/events", "/api/inverter", "/metrics"}
	private := []string{"/api/settings", "/api/backup", "/api/system"}
	all := func(b *browser, code int, paths []string) {
		t.Helper()
		for _, p := range paths {
			b.want(code, "GET", p, "")
		}
	}
	all(other, 200, append(viewer, private...)) // no password by default
	me.want(400, "POST", "/api/auth/password", "scope=settings")
	me.want(400, "POST", "/api/auth/password", "new=short&scope=settings")
	me.want(400, "POST", "/api/auth/password", "new=long-enough&scope=x")
	me.want(200, "POST", "/api/auth/password", "new=long-enough&scope=settings")
	all(me, 200, append(viewer, private...))
	all(other, 200, viewer)
	all(other, 401, private)
	for _, p := range []string{"/api/settings", "/api/telegram/test", "/api/telegram/detect", "/api/restore", "/api/raw?addr=1"} {
		other.want(401, "POST", p, "theme=xmas")
	}
	other.want(200, "GET", "/", "") // the page itself has no data
	other.want(200, "GET", "/api/auth", "")
	other.want(403, "POST", "/api/auth/password", "new=hijacked-1&scope=all")
	me.want(403, "POST", "/api/auth/password", "new=hijacked-1&scope=all") // logged in is not enough

	me.want(200, "POST", "/api/auth/password", "current=long-enough&scope=all")
	all(other, 401, append(viewer, private...))
	other.want(403, "POST", "/api/auth/login", "password=nope")
	other.want(200, "POST", "/api/auth/login", "password=long-enough")
	all(other, 200, append(viewer, private...))

	// survives a restart, without the password or the cookie in the file
	path := a.auth.store.path
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "long-enough") || strings.Contains(string(data), other.cookie) {
		t.Error("secrets in the file")
	}
	var err error
	if a.auth, err = openAuth(path, a.clock.Now); err != nil {
		t.Fatal(err)
	}
	all(other, 200, private)

	me.want(200, "POST", "/api/auth/password", "current=long-enough&new=another-one&scope=all")
	all(me, 200, private)
	all(other, 401, private) // a new password logs out the others
	me.want(200, "POST", "/api/auth/logout", "")
	all(me, 401, private)

	stranger := &browser{t: t, a: a, ip: "10.0.0.9"}
	for range maxFails {
		stranger.want(403, "POST", "/api/auth/login", "password=guess")
	}
	stranger.want(429, "POST", "/api/auth/login", "password=another-one")
	me.want(200, "POST", "/api/auth/login", "password=another-one") // the others are not affected
	me.want(200, "POST", "/api/auth/password", "current=another-one&remove=1")
	all(stranger, 200, append(viewer, private...))
}

func TestBehindProxy(t *testing.T) {
	for _, c := range []struct {
		remote, realIP, proto, ip string
		https                     bool
	}{
		{"127.0.0.1:5000", "192.168.0.7", "https", "192.168.0.7", true},
		{"[::1]:5000", "192.168.0.7", "http", "192.168.0.7", false},
		{"127.0.0.1:5000", "", "", "127.0.0.1", false},
		{"127.0.0.1:5000", "junk", "", "127.0.0.1", false},
		{"192.168.0.9:5000", "192.168.0.7", "https", "192.168.0.9", false}, // forged
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		r.Header.Set("X-Real-IP", c.realIP)
		r.Header.Set("X-Forwarded-Proto", c.proto)
		if clientIP(r) != c.ip || overHttps(r) != c.https {
			t.Errorf("%+v: %s %v", c, clientIP(r), overHttps(r))
		}
	}
}

func TestBrokenAuthStaysLocked(t *testing.T) {
	a := newTestApp(t)
	p := filepath.Join(t.TempDir(), "auth.json")
	os.WriteFile(p, []byte(`{"hash": "x`), 0o600)
	for range 2 { // also after another restart
		var err error
		if a.auth, err = openAuth(p, a.clock.Now); err == nil {
			t.Fatal("no error")
		}
		b := &browser{t: t, a: a, ip: "10.0.0.1"}
		b.want(401, "GET", "/api/state", "")
		b.want(403, "POST", "/api/auth/login", "password=")
	}
}

func init() { authIterations = 1000 }
