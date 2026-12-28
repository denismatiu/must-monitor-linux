package monitor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSystemStats(t *testing.T) {
	dir := t.TempDir()
	put := func(p, s string) {
		t.Helper()
		p = filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// values of an old laptop
	put("sys/class/hwmon/hwmon0/name", "ACAD\n")
	put("sys/class/hwmon/hwmon2/name", "k10temp\n")
	put("sys/class/hwmon/hwmon2/temp1_input", "68375\n")
	put("sys/class/hwmon/hwmon3/name", "radeon\n")
	put("sys/class/hwmon/hwmon3/temp1_input", "70000\n")
	put("sys/class/thermal/thermal_zone0/type", "acpitz\n")
	put("sys/class/thermal/thermal_zone0/temp", "40000\n")
	put("proc/meminfo", "MemTotal:        1731220 kB\nMemFree:          276160 kB\nMemAvailable:    1167212 kB\n")
	put("proc/loadavg", "0.39 0.25 0.20 1/183 5008\n")
	put("proc/uptime", "3972.22 7088.82\n")
	put("proc/stat", "cpu  1000 0 500 8000 500 0 0 0 0 0\ncpu0 1 1 1 1\n")
	s := &SystemStats{proc: dir + "/proc", sys: dir + "/sys", disk: dir}
	if x := s.cpuTemp(); x == nil || *x != 68.375 {
		t.Errorf("temperature %v", x)
	}
	m := s.memory()
	near(t, "memory", m.Percent, 32.58, 0.01)
	if d := s.diskUsage(); d == nil || d.Total <= 0 || d.Percent < 0 || d.Percent > 100 {
		t.Errorf("disk %+v", d)
	}
	if s.cpuPercent() != nil { // the counters did not move
		t.Error("cpu without progress")
	}
	put("proc/stat", "cpu  1020 0 510 8060 510 0 0 0 0 0\n")
	s.last = cpuTimes{1500, 10000}
	now, _ := s.cpuTimes()
	near(t, "cpu", (now.busy-s.last.busy)/(now.total-s.last.total)*100, 30, 1e-9)
	if j := s.json(); j["load"] != 0.39 || j["uptime"] != 3972.22 {
		t.Errorf("%v", j)
	}

	none := &SystemStats{proc: dir + "/x", sys: dir + "/x", disk: dir + "/x"} // nothing readable: nulls, no crash
	if none.cpuTemp() != nil || none.memory() != nil || none.diskUsage() != nil || none.cpuPercent() != nil {
		t.Error("made-up values")
	}
	if code, j := call(t, newTestApp(t), "GET", "/api/system", ""); code != 200 || j["disk"] == nil {
		t.Errorf("api: %d %v", code, j)
	}
}
