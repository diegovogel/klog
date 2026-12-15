package store

import (
	"fmt"
	"time"
)

// TimeLayout is how Laravel stores a timestamp in SQLite ('Y-m-d H:i:s',
// UTC), kept for every domain table (architecture 4.2).
const TimeLayout = "2006-01-02 15:04:05"

// FormatTime is the stored form of t, in UTC.
func FormatTime(t time.Time) string { return t.UTC().Format(TimeLayout) }

// ParseTime reads a stored timestamp as UTC.
func ParseTime(s string) (time.Time, error) {
	t, err := time.ParseInLocation(TimeLayout, s, time.UTC)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: timestamp %q: %w", s, err)
	}
	return t, nil
}

// FormatDate is memory_date's stored form: midnight of the day, as the
// datetime cast in Memory.php writes a date.
func FormatDate(t time.Time) string { return t.Format("2006-01-02") + " 00:00:00" }
