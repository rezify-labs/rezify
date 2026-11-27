// Package quiethours decides whether a subscriber is in their quiet hours and when those
// end (spec 5.4 step 2). A window is wall-clock time in the subscriber's timezone, so it
// follows DST: "22:00 to 07:00" ends when the local clock shows 07:00.
package quiethours

import (
	"sync"
	"time"
	_ "time/tzdata" // the distroless image has no zoneinfo
)

// Window is quiet from Start to End, in minutes after local midnight. Start after End
// crosses midnight.
type Window struct {
	Start, End int
}

// Valid reports whether the window can be used: both in a day, and not empty.
func (w Window) Valid() bool {
	return w.Start >= 0 && w.Start < 1440 && w.End >= 0 && w.End < 1440 && w.Start != w.End
}

// in reports whether a wall-clock minute falls in the window.
func (w Window) in(m int) bool {
	if w.Start < w.End {
		return m >= w.Start && m < w.End
	}
	return m >= w.Start || m < w.End
}

// Due reports whether now falls in the window in loc and, if so, when it ends: the first
// whole minute, after now, at which the local clock is outside the window. Across a DST
// change that is when the clock first shows the end, or jumps past it, or falls back
// out of the window.
//
// Between two zone changes the local clock runs with real time, so the end within one
// zone period is exact arithmetic; at a change the clock jumps, and the walk continues
// from there. A day holds at most two changes, so the loop is short.
func Due(w Window, loc *time.Location, now time.Time) (time.Time, bool) {
	l := now.In(loc)
	if !w.in(l.Hour()*60 + l.Minute()) {
		return time.Time{}, false
	}
	t := now.Truncate(time.Minute) // offsets are whole minutes: this is the local minute too
	for range 8 {
		l = t.In(loc)
		m := l.Hour()*60 + l.Minute()
		if !w.in(m) {
			return t.UTC(), true
		}
		end := t.Add(time.Duration((w.End-m+1440)%1440) * time.Minute) // when this period's clock shows End
		_, next := l.ZoneBounds()
		if next.IsZero() || end.Before(next) {
			return end.UTC(), true
		}
		t = next // the clock jumps here: look again
	}
	return t.UTC(), true // not reached with real zone data
}

var locations sync.Map // name → *time.Location; a few hundred zones at most

// Location returns the named zone, loaded once per process. An empty or unknown name
// (the APIs refuse unknown ones) is UTC.
func Location(name string) *time.Location {
	if name == "" {
		return time.UTC
	}
	if l, ok := locations.Load(name); ok {
		return l.(*time.Location) //nolint:forcetypeassert // only *time.Location is stored
	}
	l, err := time.LoadLocation(name)
	if err != nil || name == "Local" {
		l = time.UTC
	}
	locations.Store(name, l)
	return l
}
