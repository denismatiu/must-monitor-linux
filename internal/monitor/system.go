package monitor

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// SystemStats reads the state of the computer itself. Nothing is stored: it is read when the page asks.
type SystemStats struct {
	proc, sys, disk string // "/proc", "/sys", the data directory

	mu       sync.Mutex
	last     cpuTimes
	lastAt   time.Time
	lastBusy *float64
}

type cpuTimes struct{ busy, total float64 }

// cpuSensors: names of processor temperature sensors in hwmon, and of thermal zones.
var cpuSensors = []string{"k10temp", "coretemp", "zenpower", "k8temp", "cpu_thermal", "cpu-thermal", "x86_pkg_temp", "soc_thermal", "acpitz"}

func (s *SystemStats) cpuTemp() *float64 {
	best, rank := (*float64)(nil), len(cpuSensors)
	try := func(name, value string) {
		r := slices.Index(cpuSensors, name)
		x, err := strconv.ParseFloat(value, 64)
		if r < 0 || r >= rank || err != nil || x < 1000 || x > 150_000 {
			return
		}
		x /= 1000
		best, rank = &x, r
	}
	dirs, _ := filepath.Glob(filepath.Join(s.sys, "class/hwmon/hwmon*"))
	for _, d := range dirs {
		try(sysAttr(d, "name"), sysAttr(d, "temp1_input"))
	}
	dirs, _ = filepath.Glob(filepath.Join(s.sys, "class/thermal/thermal_zone*"))
	for _, d := range dirs {
		try(sysAttr(d, "type"), sysAttr(d, "temp"))
	}
	return best
}

func (s *SystemStats) cpuTimes() (t cpuTimes, ok bool) {
	line, _, _ := strings.Cut(sysAttr(s.proc, "stat"), "\n")
	f := strings.Fields(line)
	if len(f) < 5 || f[0] != "cpu" {
		return t, false
	}
	for i, x := range f[1:min(len(f), 9)] { // user nice system idle iowait irq softirq steal
		n, _ := strconv.ParseFloat(x, 64)
		t.total += n
		if i != 3 && i != 4 {
			t.busy += n
		}
	}
	return t, true
}

// cpuPercent is the load since the previous call, or over a short moment if that was long ago.
func (s *SystemStats) cpuPercent() *float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	age := time.Since(s.lastAt)
	if s.lastBusy != nil && age < time.Second {
		return s.lastBusy // several browsers at once
	}
	if s.lastAt.IsZero() || age > 30*time.Second {
		t, ok := s.cpuTimes()
		if !ok {
			return nil
		}
		s.last = t
		time.Sleep(500 * time.Millisecond)
	}
	t, ok := s.cpuTimes()
	if !ok || t.total <= s.last.total {
		return nil
	}
	x := max(0, (t.busy-s.last.busy)/(t.total-s.last.total)*100)
	s.last, s.lastAt, s.lastBusy = t, time.Now(), &x
	return &x
}

type usage struct {
	Used    float64 `json:"used"` // bytes
	Total   float64 `json:"total"`
	Percent float64 `json:"percent"`
}

func (s *SystemStats) memory() *usage {
	kb := map[string]float64{}
	for line := range strings.Lines(sysAttr(s.proc, "meminfo")) {
		if f := strings.Fields(line); len(f) >= 2 {
			kb[strings.TrimSuffix(f[0], ":")], _ = strconv.ParseFloat(f[1], 64)
		}
	}
	total, avail := kb["MemTotal"], kb["MemAvailable"]
	if total <= 0 || avail <= 0 {
		return nil
	}
	return &usage{(total - avail) * 1024, total * 1024, (total - avail) / total * 100}
}

func (s *SystemStats) diskUsage() *usage {
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.disk, &st); err != nil || st.Blocks == 0 {
		return nil
	}
	block := float64(st.Bsize)
	used, avail := float64(st.Blocks-st.Bfree)*block, float64(st.Bavail)*block
	return &usage{used, float64(st.Blocks) * block, used / max(used+avail, 1) * 100} // as df: without root's reserve
}

func (s *SystemStats) json() map[string]any {
	first := func(name string) any {
		f := strings.Fields(sysAttr(s.proc, name))
		if len(f) == 0 {
			return nil
		}
		x, err := strconv.ParseFloat(f[0], 64)
		if err != nil {
			return nil
		}
		return x
	}
	host, _ := os.Hostname()
	return map[string]any{
		"host": host, "cores": runtime.NumCPU(), "version": version,
		"cpuPercent": s.cpuPercent(), "cpuTemp": s.cpuTemp(), "memory": s.memory(), "disk": s.diskUsage(),
		"load": first("loadavg"), "uptime": first("uptime"),
	}
}

func (a *App) systemApi(w http.ResponseWriter, r *http.Request) { writeJson(w, a.system.json()) }
