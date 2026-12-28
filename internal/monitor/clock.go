package monitor

import (
	"sync"
	"time"
)

// clockFloorMs is 2026-01-01T00:00:00Z: anything earlier is certainly an unset clock.
const clockFloorMs = 1_767_225_600_000

// Clock is a wall clock that survives machines booting with a wrong date (no RTC, as on a Raspberry
// Pi, and no internet during an outage). If the system time is earlier than the last time known to
// be correct, time is "last known good + uptime" until the system clock catches up (NTP).
type Clock struct {
	persist *Store[Persisted]
	wall    func() int64
	start   time.Time

	mu         sync.Mutex
	approx     bool
	anchorWall int64
}

func newClock(p *Store[Persisted]) *Clock {
	return newClockAt(p, func() int64 { return time.Now().UnixMilli() })
}

func newClockAt(p *Store[Persisted], wall func() int64) *Clock {
	c := &Clock{persist: p, wall: wall, start: time.Now()}
	if floor := max(p.Get().ClockLastGood, clockFloorMs); wall() < floor {
		c.approx, c.anchorWall = true, floor
	}
	return c
}

// Uptime is monotonic ms since start; wall clock changes don't affect it.
func (c *Clock) Uptime() int64 { return time.Since(c.start).Milliseconds() }

func (c *Clock) Now() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.wall()
	if c.approx && w >= c.anchorWall {
		c.approx = false
	}
	if c.approx {
		return c.anchorWall + c.Uptime()
	}
	return w
}

func (c *Clock) Approximate() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.approx
}

// Save remembers the current time as known-good (call periodically).
func (c *Clock) Save() {
	if now := c.Now(); !c.Approximate() {
		c.persist.Update(func(p *Persisted) { p.ClockLastGood = now })
	}
}
