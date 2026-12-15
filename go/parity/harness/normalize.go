package harness

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

var digitsRE = regexp.MustCompile(`[0-9]`)

// NormalizeRows makes rows from Instance.Rows comparable across instances.
// It keeps every column but replaces the digits of timestamps (`*_at`
// columns), which differ by when each side wrote them. Each timestamp must
// first be a UTC time between from and to, so a writer that stores another
// clock, zone or format still fails.
func NormalizeRows(t testing.TB, rows []map[string]any, from, to time.Time) []map[string]string {
	t.Helper()
	out := make([]map[string]string, len(rows))
	for i, row := range rows {
		out[i] = map[string]string{}
		for k, v := range row {
			s := "NULL"
			if v != nil {
				s = fmt.Sprint(v)
			}
			if strings.HasSuffix(k, "_at") && v != nil {
				if err := stampWithin(s, from, to); err != nil {
					t.Errorf("row %d, %s: %v", i, k, err)
				}
				s = digitsRE.ReplaceAllString(s, "N")
			}
			out[i][k] = s
		}
	}
	return out
}

// stampWithin checks a stored timestamp: Laravel's format, read as UTC,
// between from and to.
func stampWithin(stamp string, from, to time.Time) error {
	at, err := time.ParseInLocation(time.DateTime, stamp, time.UTC)
	if err != nil {
		return fmt.Errorf("%q is not a Y-m-d H:i:s timestamp", stamp)
	}
	if at.Before(from) || at.After(to) {
		return fmt.Errorf("%s is outside the test (%s to %s UTC)", stamp, from.Format(time.DateTime), to.Format(time.DateTime))
	}
	return nil
}
