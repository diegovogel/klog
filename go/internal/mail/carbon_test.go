package mail

import (
	"testing"
	"time"
)

type goldenDates struct {
	Cases []struct {
		Now           string `json:"now"`
		Modifier      string `json:"modifier"`
		Time          string `json:"time"`
		DiffForHumans string `json:"diff_for_humans"`
		DayDateTime   string `json:"day_date_time"`
	} `json:"cases"`
	Clock []struct {
		Time        string `json:"time"`
		DayDateTime string `json:"day_date_time"`
	} `json:"clock"`
}

func TestCarbon_DiffForHumans(t *testing.T) {
	var g goldenDates
	loadGolden(t, "dates.json", &g)
	if len(g.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range g.Cases {
		now, err := time.Parse("2006-01-02 15:04:05.000000", c.Now)
		if err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.DateTime, c.Time)
		if err != nil {
			t.Fatal(err)
		}
		if got := DiffForHumans(at, now); got != c.DiffForHumans {
			t.Errorf("now %s, %s (%s): %q, want %q", c.Now, c.Modifier, c.Time, got, c.DiffForHumans)
		}
	}
}

func TestCarbon_DayDateTime(t *testing.T) {
	var g goldenDates
	loadGolden(t, "dates.json", &g)
	if len(g.Clock) == 0 {
		t.Fatal("no clock cases")
	}
	check := func(at, want string) {
		t.Helper()
		tm, err := time.Parse(time.DateTime, at)
		if err != nil {
			t.Fatal(err)
		}
		if got := DayDateTime(tm); got != want {
			t.Errorf("%s: %q, want %q", at, got, want)
		}
	}
	for _, c := range g.Cases {
		check(c.Time, c.DayDateTime)
	}
	for _, c := range g.Clock {
		check(c.Time, c.DayDateTime)
	}
}

// TestCarbon_UTCAndMicroseconds: a time in another zone prints in UTC, as
// the app's timezone is UTC, and nanoseconds below PHP's microseconds never
// change the phrase.
func TestCarbon_UTCAndMicroseconds(t *testing.T) {
	at := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if got := DayDateTime(at.In(time.FixedZone("x", -5*3600))); got != "Fri, Dec 18, 2026 12:00 PM" {
		t.Errorf("DayDateTime in another zone: %q", got)
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 999, time.UTC) // 999 ns, under a microsecond
	if got := DiffForHumans(at, now); got != "2 days from now" {
		t.Errorf("sub-microsecond now: %q", got)
	}
}
