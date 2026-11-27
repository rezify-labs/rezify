package quiethours

import (
	"testing"
	"time"
)

func at(t *testing.T, loc, s string) time.Time {
	t.Helper()
	l, err := time.LoadLocation(loc)
	if err != nil {
		t.Fatal(err)
	}
	v, err := time.ParseInLocation("2006-01-02 15:04", s, l)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestValid(t *testing.T) {
	for w, ok := range map[Window]bool{
		{Start: 22 * 60, End: 7 * 60}: true,
		{Start: 0, End: 1439}:         true,
		{Start: 60, End: 60}:          false,
		{Start: -1, End: 60}:          false,
		{Start: 60, End: 1440}:        false,
	} {
		if w.Valid() != ok {
			t.Errorf("%+v Valid = %v", w, !ok)
		}
	}
}

func TestDue(t *testing.T) {
	night := Window{Start: 22 * 60, End: 7 * 60}  // crosses midnight
	lunch := Window{Start: 12 * 60, End: 13 * 60} // same day
	for _, c := range []struct {
		name string
		w    Window
		loc  string
		now  string
		due  string // local; "" means not in the window
	}{
		{"before a night window", night, "Asia/Dhaka", "2026-11-27 21:59", ""},
		{"at its start", night, "Asia/Dhaka", "2026-11-27 22:00", "2026-11-28 07:00"},
		{"before midnight", night, "Asia/Dhaka", "2026-11-27 23:30", "2026-11-28 07:00"},
		{"after midnight", night, "Asia/Dhaka", "2026-11-28 03:00", "2026-11-28 07:00"},
		{"at its end", night, "Asia/Dhaka", "2026-11-28 07:00", ""},
		{"a same-day window", lunch, "Europe/London", "2026-06-01 12:30", "2026-06-01 13:00"},
		{"after a same-day window", lunch, "Europe/London", "2026-06-01 13:00", ""},
		{"a half-hour zone", night, "Asia/Kolkata", "2026-01-01 23:00", "2026-01-02 07:00"},
		{"a year boundary", night, "Pacific/Auckland", "2026-12-31 23:59", "2027-01-01 07:00"},
	} {
		now := at(t, c.loc, c.now)
		due, held := Due(c.w, now.Location(), now.UTC())
		if c.due == "" {
			if held {
				t.Errorf("%s: held until %v", c.name, due)
			}
			continue
		}
		if want := at(t, c.loc, c.due); !held || !due.Equal(want) {
			t.Errorf("%s: due %v (held %v), want %v", c.name, due.In(want.Location()), held, want)
		}
	}
}

// Across a DST change the window is in wall-clock time: it ends when the local clock
// shows the end, and a local end that does not exist moves forward with the clock.
func TestDueAcrossDST(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	// 2026-03-08: 02:00 EST becomes 03:00 EDT. Quiet 22:00 to 07:00 ends at 07:00 EDT.
	now := time.Date(2026, 3, 7, 23, 0, 0, 0, ny)
	due, held := Due(Window{Start: 22 * 60, End: 7 * 60}, ny, now.UTC())
	if !held || !due.Equal(time.Date(2026, 3, 8, 11, 0, 0, 0, time.UTC)) {
		t.Errorf("spring forward: due %v, want 07:00 EDT (11:00 UTC)", due)
	}
	if d := due.Sub(now); d != 7*time.Hour {
		t.Errorf("spring forward: held %v, want 7h (the night is an hour shorter)", d)
	}
	// An end inside the gap (02:30 does not exist that night): the clock jumps from 02:00
	// EST past it to 03:00 EDT, and the window ends then.
	due, held = Due(Window{Start: 0, End: 150}, ny, time.Date(2026, 3, 8, 1, 0, 0, 0, ny).UTC())
	if !held || !due.Equal(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)) {
		t.Errorf("end in the gap: due %v, want 03:00 EDT (07:00 UTC)", due)
	}
	// East of UTC too (Go resolves gap times the other way there): Berlin, 2026-03-29,
	// 02:00 CET becomes 03:00 CEST; quiet 01:00 to 02:15 ends at 03:00 CEST.
	berlin, _ := time.LoadLocation("Europe/Berlin")
	due, held = Due(Window{Start: 60, End: 135}, berlin, time.Date(2026, 3, 29, 1, 1, 0, 0, berlin).UTC())
	if !held || !due.Equal(time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC)) {
		t.Errorf("Berlin gap: due %v, want 03:00 CEST (01:00 UTC)", due)
	}
	// A repeated hour can end the window early: quiet 01:30 to 02:30 on the fall-back
	// night, when 02:00 EDT becomes 01:00 EST, ends at that change.
	due, held = Due(Window{Start: 90, End: 150}, ny, time.Date(2026, 11, 1, 1, 40, 0, 0, ny).UTC())
	if !held || !due.Equal(time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)) {
		t.Errorf("leaves the window at fall back: due %v, want 01:00 EST (06:00 UTC)", due)
	}
	// 2026-11-01: 02:00 EDT becomes 01:00 EST. The night is an hour longer.
	now = time.Date(2026, 10, 31, 23, 0, 0, 0, ny)
	due, held = Due(Window{Start: 22 * 60, End: 7 * 60}, ny, now.UTC())
	if !held || !due.Equal(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("fall back: due %v, want 07:00 EST (12:00 UTC)", due)
	}
	// While 01:00-02:00 repeats, a window ending at 01:30 ends at its first occurrence.
	due, held = Due(Window{Start: 0, End: 90}, ny, time.Date(2026, 11, 1, 0, 30, 0, 0, ny).UTC())
	if !held || !due.Equal(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) {
		t.Errorf("end in the repeat: due %v, want 01:30 EDT (05:30 UTC)", due)
	}
}

// Whatever the zone and time, a held send is due after now, within a day and an hour,
// and on a whole minute; at the due time it is no longer in the window.
func TestDueProperties(t *testing.T) {
	zones := []string{"UTC", "Asia/Dhaka", "America/New_York", "Europe/London", "Europe/Berlin", "Australia/Sydney",
		"Australia/Lord_Howe", "Pacific/Chatham", "America/St_Johns", "Africa/Cairo", "Asia/Beirut", "America/Santiago"}
	windows := []Window{{22 * 60, 7 * 60}, {0, 1}, {1439, 0}, {60, 1380}, {150, 180}, {90, 150}, {60, 135}, {23 * 60, 30}, {120, 180}}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, z := range zones {
		loc, _ := time.LoadLocation(z)
		for _, w := range windows {
			for now := start; now.Before(start.AddDate(1, 0, 0)); now = now.Add(13 * time.Minute) {
				due, held := Due(w, loc, now)
				if !held {
					continue
				}
				if !due.After(now) || due.Sub(now) > 25*time.Hour || due.Second() != 0 || due.Location() != time.UTC {
					t.Fatalf("%s %+v at %v: due %v", z, w, now, due)
				}
				if _, again := Due(w, loc, due); again {
					t.Fatalf("%s %+v at %v: still in the window at its due time %v", z, w, now, due.In(loc))
				}
				// Not late: a minute before the due time the clock is still in the window.
				if before := due.Add(-time.Minute); before.After(now) {
					if _, quiet := Due(w, loc, before); !quiet {
						t.Fatalf("%s %+v at %v: due %v, but the window ended by %v", z, w, now, due.In(loc), before.In(loc))
					}
				}
			}
		}
	}
}
