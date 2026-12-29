package monitor

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const (
	pollInterval    = 5 * time.Second
	historyEveryMs  = 30_000
	backupEveryMs   = 3_600_000
	clockEveryMs    = 60_000
	listenRetry     = 30 * time.Second
	maxModbusErrors = 3 // in a row, then the port is reopened
)

// App ties the parts together.
type App struct {
	settings      *Store[Settings]
	persist       *Store[Persisted]
	clock         *Clock
	state         *State
	battery       *Battery
	deriver       *Deriver
	events        *EventLog
	store         *HistoryStore
	telegram      *Telegram
	grid          *GridWatcher
	link          *LinkWatcher
	device        *DeviceBattery
	inverter      *Inverter
	invSettings   *InverterSettings
	faults        *FaultWatcher
	low           *LowBatteryWatcher
	float         *FloatWatcher
	auth          *Auth
	system        *SystemStats
	hot           *HotCpuWatcher
	plan          *OutagePlan
	hosts         []string // domain names the dashboard may be opened by
	backup        *Backup
	startupErrors map[string]string // read-only after newApp

	lock *os.File
}

func newApp(dir, backupDir string, keepDays int, open Opener) (*App, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// Two instances writing the same files would corrupt them.
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("another must-monitor is already using " + dir)
	}

	a := &App{lock: lock, startupErrors: map[string]string{}}
	// A broken file must not stop monitoring: note the error and go on with what we have.
	note := func(name string, err error) {
		if err != nil {
			log.Printf("%s: %v", name, err)
			a.startupErrors[name] = err.Error()
		}
	}
	a.settings, err = openStore(filepath.Join(dir, "settings.json"), defaultSettings())
	note("settings", err)
	a.persist, err = openStore(filepath.Join(dir, "state.json"), Persisted{})
	note("state", err)
	a.clock = newClock(a.persist)
	a.state = newState(a.clock.Now, keepDays)
	a.events, err = openEventLog(dir)
	note("events", err)
	a.store = newHistoryStore(dir, a.state)
	rows, err := a.store.load()
	note("history", err)
	a.state.loadHistory(rows)
	a.battery = newBattery(a.settings, a.persist)
	a.deriver = &Deriver{a.battery, newOutage(), a.state.historySnapshot}
	a.telegram = newTelegram(a.settings, dir, a.clock.Now)
	a.grid = newGridWatcher(a.state, a.persist, a.clock.Now, a.onGridChange)
	a.grid.onStartedOff = func(at int64) { a.events.add(at, false) } // else the outage would have an end but no start
	a.link = &LinkWatcher{settings: a.settings, notify: a.telegram.enqueue, now: a.clock.Now}
	a.device = &DeviceBattery{settings: a.settings, state: a.state, notify: a.telegram.enqueue, dir: "/sys/class/power_supply"}
	a.inverter = &Inverter{open: open, state: a.state}
	a.invSettings = &InverterSettings{inverter: a.inverter, now: a.clock.Now}
	a.faults = &FaultWatcher{a.settings, a.persist, a.telegram.enqueue, a.clock.Now, map[string]int{}}
	a.low = &LowBatteryWatcher{settings: a.settings, persist: a.persist, notify: a.telegram.enqueue}
	a.float = &FloatWatcher{settings: a.settings, persist: a.persist, inverter: a.invSettings, notify: a.telegram.enqueue, now: a.clock.Now}
	a.auth, err = openAuth(filepath.Join(dir, "auth.json"), a.clock.Now)
	note("auth", err)
	a.system = &SystemStats{proc: "/proc", sys: "/sys", disk: dir}
	a.plan, err = newOutagePlan(a.settings, dir, a.clock.Now, a.telegram.enqueue, func() *bool { return a.state.Get().GridOn })
	note("plan", err)
	a.hot = &HotCpuWatcher{settings: a.settings, notify: a.telegram.enqueue}
	a.backup = &Backup{app: a, dir: backupDir}
	return a, nil
}

func (a *App) onGridChange(c GridChange) {
	log.Printf("grid on: %v (since %s)", c.On, fmtTime(c.At))
	a.events.add(c.At, c.On)
	a.telegram.enqueue(gridMessage(a.settings.Get(), c, a.clock.Approximate()))
}

// run works until ctx is cancelled.
func (a *App) run(ctx context.Context, listen string) {
	var wg sync.WaitGroup
	wg.Go(func() { a.telegram.run(ctx) })
	wg.Go(func() { a.plan.run(ctx) })
	wg.Go(func() { a.serve(ctx, listen) })
	a.poller(ctx, &wg)
	wg.Wait()
	a.inverter.close()
	a.lock.Close()
}

// serve runs the web server; a busy port must not stop monitoring, so it keeps trying.
func (a *App) serve(ctx context.Context, listen string) {
	srv := &http.Server{Handler: a.handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	for ctx.Err() == nil {
		ln, err := net.Listen("tcp", listen)
		if err == nil {
			log.Printf("dashboard: %s", dashboardUrl(ln.Addr()))
			err = srv.Serve(ln)
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("web server: %v; retrying in %v", err, listenRetry)
		sleep(ctx, listenRetry)
	}
}

func dashboardUrl(addr net.Addr) string {
	t, ok := addr.(*net.TCPAddr)
	if !ok || !t.IP.IsUnspecified() {
		return "http://" + addr.String() + "/"
	}
	return fmt.Sprintf("http://localhost:%d/ (and this computer's network address)", t.Port)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

func (a *App) poller(ctx context.Context, wg *sync.WaitGroup) {
	modbusErrors := 0
	lastHistory, lastClock := a.clock.Uptime(), int64(0)
	// first auto backup ~2 minutes after start (so it contains data), then hourly
	lastBackup := a.clock.Uptime() - backupEveryMs + 120_000
	for ctx.Err() == nil {
		up := a.clock.Uptime()
		if err := a.pollOnce(up); err == nil {
			modbusErrors = 0
		} else {
			if a.state.Get().LastError != err.Error() {
				log.Printf("inverter: %v", err)
			}
			a.state.Set(func(l *Live) { l.LastError = err.Error() })
			modbusErrors++
			// An I/O error means the cable is gone: reopen at once. Timeouts may be temporary.
			if !isModbusErr(err) || modbusErrors >= maxModbusErrors {
				a.inverter.close()
				modbusErrors = 0
			}
		}
		a.device.update()
		a.hot.update(a.system.cpuTemp(), up)
		a.link.update(a.state.Get().LastOk)

		if up-lastHistory >= historyEveryMs {
			if r := a.state.takeRow(); r != nil {
				a.state.addHistory(r)
				a.store.append(r)
			}
			lastHistory = up
		}
		// hourly, and shortly after settings change
		if up-lastBackup >= backupEveryMs || (up-lastBackup >= 60_000 && a.backup.takeDirty()) {
			a.backup.takeDirty()
			wg.Go(a.backup.writeAuto) // may take seconds on a slow machine: must not delay polls
			lastBackup = up
		}
		if up-lastClock >= clockEveryMs {
			a.clock.Save()
			lastClock = up
		}
		sleep(ctx, pollInterval)
	}
}

func (a *App) pollOnce(up int64) error {
	raw, err := a.inverter.poll()
	if err != nil {
		return err
	}
	l := a.state.Get()
	if l.LastError != "" || l.LastOk == 0 {
		log.Printf("inverter: reading from %s", l.Device)
	}
	v := a.deriver.apply(raw, up, a.clock.Now(), l.GridOn, l.GridSince)
	a.state.Set(func(l *Live) { l.Values, l.LastOk, l.LastError = v, a.clock.Now(), "" })
	a.state.sample(v)
	a.grid.update(v)
	a.faults.update(v)
	gridOn := a.state.Get().GridOn
	a.low.update(v, gridOn)
	a.float.update(v, gridOn)
	return nil
}
