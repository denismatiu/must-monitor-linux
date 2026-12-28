package monitor

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// spyPort records the function code of every request.
type spyPort struct {
	Port
	t *testing.T
	n int
}

func (p *spyPort) Write(b []byte) (int, error) {
	p.n++
	if len(b) != 8 || b[1] != 3 {
		p.t.Errorf("not a read request: % x", b)
	}
	return p.Port.Write(b)
}

// The inverter's settings must never be changed: only "read holding registers" may be sent to it.
func TestNeverWritesToInverter(t *testing.T) {
	a := newTestApp(t)
	open := a.inverter.open
	spy := &spyPort{t: t}
	a.inverter.open = func() (Port, string, error) {
		p, d, err := open()
		spy.Port = p
		return spy, d, err
	}
	if err := a.pollOnce(0); err != nil {
		t.Fatal(err)
	}
	a.invSettings.tried = time.Time{}
	call(t, a, "GET", "/api/inverter", "")
	call(t, a, "POST", "/api/inverter", "17=28.0")
	call(t, a, "GET", "/api/raw?addr=20101&count=2", "")
	call(t, a, "POST", "/api/raw?addr=20101&count=2&value=1", "value=1")
	if spy.n < 6 {
		t.Errorf("only %d requests seen", spy.n)
	}

	// and the port is written to in one place only
	writes := 0
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, _ := os.ReadFile(f)
		writes += len(regexp.MustCompile(`(?:\bp|\bport)\.Write\(`).FindAll(src, -1))
	}
	if writes != 1 {
		t.Errorf("%d places write to the port, want 1 (readHolding)", writes)
	}
}
