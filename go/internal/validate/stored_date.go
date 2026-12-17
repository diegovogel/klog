package validate

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// memories.memory_date as Eloquent's datetime cast writes and reads it
// (Model::fromDateTime and asDateTime, app timezone UTC), pinned by
// testdata/golden/memory_dates.json.

// StoredDateTime is the text the cast stores for a memory_date that passed
// StoreMemoryRequest's rule (bail, required, date_format:Y-m-d,
// before_or_equal:today): asDateTime reads Y-m-d at midnight and
// fromDateTime writes it as Y-m-d H:i:s, so the value gains " 00:00:00".
// D67 is fixed in PHP, so no other form reaches the cast (D60, which stored
// the timelib forms by their own rules, is retired with it); ok is false for
// anything date_format:Y-m-d refuses.
func StoredDateTime(s string) (string, bool) {
	if !dateFormatMatches("Y-m-d", s) {
		return "", false
	}
	return s + " 00:00:00", true
}

// ParseStoredDateTime is asDateTime over a stored memory_date: the moment the
// memory card (toDateString, format('M j, Y')) and memory:delete's output
// line (format('Y-m-d')) print. Every value the app writes is Y-m-d H:i:s;
// the other branches are for rows written past the cast (a hand edit, an
// imported row), in asDateTime's order:
//
//   - a value SQLite reads as a number is a Unix timestamp (Laravel declared
//     the column `date`, so PHP's database holds such a value as an INTEGER
//     or REAL, and PHP sees a number);
//   - ^\d{4}-\d{1,2}-\d{1,2}$ is Y-m-d at midnight, out-of-range parts
//     carried over (2026-02-30 is March 2); PCRE's $ also matches before a
//     final newline, which createFromFormat then refuses as trailing data;
//   - Y-m-d H:i:s as createFromFormat reads it, carrying over likewise
//     (2026-13-01 00:00:00 is 2027-01-01, 24:00:00 the next day);
//   - anything else is Carbon::parse: "" is now, the relative words of
//     relativeDate, and the forms parseDate reads, in their own offset.
//
// ok is false where PHP throws (the card is a 500 then), and also for the
// timelib forms parseDate does not read (month names, signed years and the
// like): only a hand-edited row holds one. A NULL memory_date never gets
// here; the caller handles it (D63).
func ParseStoredDateTime(s string, now time.Time) (time.Time, bool) {
	if f, ok := sqliteNumber(s); ok {
		return fromTimestamp(f)
	}
	if y, m, d, ok := standardDate(s); ok {
		if strings.HasSuffix(s, "\n") {
			return time.Time{}, false
		}
		return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC), true
	}
	if t, ok := createFromFormatDateTime(s); ok {
		return t, true
	}
	return carbonParse(s, now)
}

// LatestMemoryDate is the create form's data-latest-memory-date:
// Carbon::parse(Memory::max('memory_date')), printed only when the max is
// PHP-truthy. present is false when it is not ("", or a number equal to 0,
// which PHP's database holds as INTEGER 0); ok is false where Carbon::parse
// throws (the page is a 500). It differs from ParseStoredDateTime in having
// no createFromFormat step, so a Y-m-d H:i:s whose parts are out of range
// (2026-13-01 00:00:00) fails here where the card carries it over.
//
// Carbon::parse of a number formats the timestamp as Y-m-d\TH:i:s.uP and
// parses that text again, which fails for a year past 9999, so ok is false
// there. For some such timestamps PHP does not throw but reads a nonsense
// year near 2000 instead; that is not ported (only a hand edit could store
// one).
func LatestMemoryDate(maxDate string, now time.Time) (t time.Time, present, ok bool) {
	if f, isNumber := sqliteNumber(maxDate); isNumber {
		if f == 0 {
			return time.Time{}, false, true
		}
		t, ok = fromTimestamp(f)
		return t, true, ok && t.Year() <= 9999
	}
	if maxDate == "" {
		return time.Time{}, false, true
	}
	t, ok = carbonParse(maxDate, now)
	return t, true, ok
}

// sqliteNumber is the number SQLite's NUMERIC affinity makes of s, as PHP
// then receives it: optional whitespace (space, \t, \n, \v, \f, \r), an
// optional sign, digits with an optional fraction or a fraction alone, an
// optional exponent, optional whitespace. Hexadecimal is not a number.
func sqliteNumber(s string) (float64, bool) {
	space := func(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') }
	i, n := 0, len(s)
	for i < n && space(s[i]) {
		i++
	}
	for n > i && space(s[n-1]) {
		n--
	}
	text := s[i:n]
	if i < n && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := 0
	for i < n && isDigit(s[i]) {
		i, digits = i+1, digits+1
	}
	if i < n && s[i] == '.' {
		i++
		for i < n && isDigit(s[i]) {
			i, digits = i+1, digits+1
		}
	}
	if digits == 0 {
		return 0, false
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		exp := 0
		for i < n && isDigit(s[i]) {
			i, exp = i+1, exp+1
		}
		if exp == 0 {
			return 0, false
		}
	}
	if i != n {
		return 0, false
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	return f, true
}

// fromTimestamp is Carbon::createFromTimestamp($number, 'UTC'): Carbon
// writes the number with number_format($number, 6), which rounds half up
// to six places first (phpRound6), and splits it into seconds and
// microseconds, both with the number's sign. An infinite
// number, or one whose seconds do not fit in an int64, gives no time
// (Carbon reads INF as 0 and throws on some large values; neither is
// ported, as only a hand edit could store one).
func fromTimestamp(f float64) (time.Time, bool) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return time.Time{}, false
	}
	text := strconv.FormatFloat(math.Abs(phpRound6(f)), 'f', 6, 64)
	whole, frac, _ := strings.Cut(text, ".")
	sec, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	micro, _ := strconv.ParseInt(frac, 10, 64)
	if f < 0 {
		sec, micro = -sec, -micro
	}
	return time.Unix(sec, micro*1000).UTC(), true
}

// phpRound6 is _php_math_round(v, 6, PHP_ROUND_HALF_UP), which
// number_format applies before printing: it rounds the decimal value v
// appears to be, so 86399.9999995 (a double just below that decimal) still
// rounds up, where printing the double alone would round down.
func phpRound6(v float64) float64 {
	if math.IsInf(v, 0) || math.IsNaN(v) || v == 0 {
		return v
	}
	const e = 1e6
	var t, t2 float64
	if v >= 0 {
		t = math.Floor(v * e)
		t2 = t + 1
	} else {
		t = math.Ceil(v * e)
		t2 = t - 1
	}
	if t2/e == v {
		t = t2
	}
	if math.Abs(t) >= 1e16 {
		return v
	}
	if math.Abs(v) >= math.Abs((t+math.Copysign(0.5, t))/e) {
		t += math.Copysign(1, t)
	}
	return t / e
}

// standardDate is Laravel's isStandardDateFormat,
// /^(\d{4})-(\d{1,2})-(\d{1,2})$/, with the parts it captured.
func standardDate(s string) (y, m, d int, ok bool) {
	body := strings.TrimSuffix(s, "\n")
	p := dateScanner{s: body}
	if y, ok = p.num(4, 4); !ok || !p.peek('-') {
		return 0, 0, 0, false
	}
	p.i++
	if m, ok = p.num(1, 2); !ok || !p.peek('-') {
		return 0, 0, 0, false
	}
	p.i++
	if d, ok = p.num(1, 2); !ok || !p.done() {
		return 0, 0, 0, false
	}
	return y, m, d, true
}

// createFromFormatDateTime is Carbon::createFromFormat('Y-m-d H:i:s', $s)
// as asDateTime calls it: Y is one to four digits, m, d and H one or two, i
// and s exactly two, nothing before or after; parts out of range carry over.
func createFromFormatDateTime(s string) (time.Time, bool) {
	p := dateScanner{s: s}
	var parts [6]int
	for k, f := range []struct {
		min, max int
		sep      byte
	}{{1, 4, '-'}, {1, 2, '-'}, {1, 2, ' '}, {1, 2, ':'}, {2, 2, ':'}, {2, 2, 0}} {
		start := p.i
		for p.i < len(p.s) && p.i-start < f.max && isDigit(p.s[p.i]) {
			p.i++
		}
		if p.i-start < f.min {
			return time.Time{}, false
		}
		parts[k], _ = strconv.Atoi(p.s[start:p.i])
		if f.sep != 0 {
			if !p.peek(f.sep) {
				return time.Time{}, false
			}
			p.i++
		}
	}
	if !p.done() {
		return time.Time{}, false
	}
	return time.Date(parts[0], time.Month(parts[1]), parts[2], parts[3], parts[4], parts[5], 0, time.UTC), true
}

// carbonParse is Carbon::parse($s) in UTC for the forms this package reads.
func carbonParse(s string, now time.Time) (time.Time, bool) {
	if s == "" {
		return now.UTC(), true
	}
	if t, ok := relativeDate(s, now); ok {
		return t, true
	}
	d, ok := parseDate(s)
	if !ok {
		return time.Time{}, false
	}
	if d.offset == 0 {
		return d.at, true
	}
	return d.at.In(time.FixedZone("", d.offset)), true
}

// PHPYear is PHP's date format "Y" of t: at least four digits, with a "-"
// before a year BCE ("-0001").
func PHPYear(t time.Time) string {
	if y := t.Year(); y < 0 {
		return fmt.Sprintf("-%04d", -y)
	}
	return fmt.Sprintf("%04d", t.Year())
}
