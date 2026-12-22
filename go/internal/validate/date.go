package validate

import (
	"strconv"
	"strings"
	"time"
)

// PHP's date parser (timelib, behind strtotime, date_parse and Carbon::parse)
// accepts far more than this: relative words, month names, timezone names
// and abbreviations, week dates. This reads the forms a browser's date and
// datetime inputs send and the common numeric ones; any other string is
// treated as one PHP cannot read (see the package notes for the gap).

// parsedDate is a date string as date_parse reports it, with the moment it
// names (Carbon::parse in UTC, overflow carried as PHP carries it) and the
// offset it was written in, seconds east of UTC (Carbon keeps it).
type parsedDate struct {
	year, month, day int
	at               time.Time
	offset           int
}

// parseDate reads s, or reports false when it is not a supported form.
func parseDate(s string) (parsedDate, bool) {
	s = strings.Trim(s, " \t\n\r\v\f")
	p := dateScanner{s: s}
	y, m, d, ok := p.date()
	if !ok {
		return parsedDate{}, false
	}
	hour, minute, sec, nsec := 0, 0, 0, 0
	offset := 0
	if !p.done() {
		c, day := p.s[p.i], s[:p.i]
		switch {
		case c == 'T' || c == 't':
			p.i++
			start := p.i
			if hour, ok = p.num(1, 2); !ok || hour > 24 {
				return parsedDate{}, false
			}
			oneDigitHour := p.i-start == 1
			if p.peek(':') {
				if minute, sec, nsec, ok = p.minutesSeconds(); !ok {
					return parsedDate{}, false
				}
			}
			// timelib's T forms with a fraction need a two-digit hour.
			if clock, _, fraction := strings.Cut(p.s[start:p.i], "."); fraction &&
				(oneDigitHour || c == 'T' && !fractionAfterT(day, clock)) {
				return parsedDate{}, false
			}
		case c == ' ':
			for p.peek(' ') {
				p.i++
			}
			if hour, ok = p.num(1, 2); !ok || hour > 24 || !p.peek(':') {
				return parsedDate{}, false
			}
			if minute, sec, nsec, ok = p.minutesSeconds(); !ok {
				return parsedDate{}, false
			}
		default:
			return parsedDate{}, false
		}
		if offset, ok = p.zone(); !ok || !p.done() {
			return parsedDate{}, false
		}
	}
	at := time.Date(y, time.Month(m), d, hour, minute, sec, nsec, time.UTC).Add(-time.Duration(offset) * time.Second)
	return parsedDate{year: y, month: m, day: d, at: at, offset: offset}, true
}

// fractionAfterT reports whether timelib reads a fraction of a second after
// an upper case "T", for the date day and the time clock. Its WDDX and
// XML-RPC forms stop at the seconds: when one of them takes the date and
// the time, the fraction left over is an error. A dashed date needs two
// digits in each part, and the compact date refuses them.
func fractionAfterT(day, clock string) bool {
	twoDigits := len(clock) == len("15:04:05")
	switch {
	case len(day) > 4 && day[4] == '-':
		return len(day) == len("2006-01-02") && day[7] == '-' && twoDigits
	case len(day) == len("20060102") && allDigits(day):
		return !twoDigits
	}
	return true
}

type dateScanner struct {
	s string
	i int
}

func (p *dateScanner) done() bool { return p.i >= len(p.s) }

func (p *dateScanner) peek(c byte) bool { return p.i < len(p.s) && p.s[p.i] == c }

// num reads min to max digits.
func (p *dateScanner) num(min, max int) (int, bool) {
	start := p.i
	for p.i < len(p.s) && p.i-start < max && isDigit(p.s[p.i]) {
		p.i++
	}
	if p.i-start < min || (p.i < len(p.s) && isDigit(p.s[p.i])) {
		return 0, false
	}
	n, _ := strconv.Atoi(p.s[start:p.i])
	return n, true
}

// date reads Y-m-d (an optional '+' first, which needs a two-digit month
// and day, as timelib's signed form does; it has no slashed one), Y/m/d, YYYYMMDD, d-m-Y, d.m.Y,
// or m/d/Y with a two- or four-digit year.
func (p *dateScanner) date() (y, m, d int, ok bool) {
	save := p.i
	minDigits := 1
	if p.peek('+') {
		p.i++
		minDigits = 2
	}
	if y, ok = p.num(4, 4); ok && (p.peek('-') || p.peek('/')) {
		sep := p.s[p.i]
		if sep == '/' && minDigits == 2 {
			return 0, 0, 0, false
		}
		p.i++
		if m, ok = p.num(minDigits, 2); ok && m <= 12 && p.peek(sep) {
			p.i++
			if d, ok = p.num(minDigits, 2); ok && d <= 31 {
				return y, m, d, true
			}
		}
		return 0, 0, 0, false
	}
	p.i = save
	// YYYYMMDD.
	if len(p.s)-p.i >= 8 && (len(p.s)-p.i == 8 || !isDigit(p.s[p.i+8])) && allDigits(p.s[p.i:p.i+8]) {
		y, _ = strconv.Atoi(p.s[p.i : p.i+4])
		m, _ = strconv.Atoi(p.s[p.i+4 : p.i+6])
		d, _ = strconv.Atoi(p.s[p.i+6 : p.i+8])
		p.i += 8
		return y, m, d, m <= 12 && d <= 31
	}
	// d-m-Y and d.m.Y.
	if d, ok = p.num(1, 2); ok && d <= 31 && (p.peek('-') || p.peek('.')) {
		sep := p.s[p.i]
		p.i++
		if m, ok = p.num(1, 2); ok && m <= 12 && p.peek(sep) {
			p.i++
			if y, ok = p.num(4, 4); ok {
				return y, m, d, true
			}
		}
		return 0, 0, 0, false
	}
	p.i = save
	if m, ok = p.num(1, 2); !ok || m < 1 || m > 12 || !p.peek('/') {
		return 0, 0, 0, false
	}
	p.i++
	if d, ok = p.num(1, 2); !ok || d > 31 || !p.peek('/') {
		return 0, 0, 0, false
	}
	p.i++
	start := p.i
	for p.i < len(p.s) && isDigit(p.s[p.i]) {
		p.i++
	}
	switch p.i - start {
	case 4:
		y, _ = strconv.Atoi(p.s[start:p.i])
	case 2:
		y, _ = strconv.Atoi(p.s[start:p.i])
		if y < 70 {
			y += 2000
		} else {
			y += 1900
		}
	default:
		return 0, 0, 0, false
	}
	return y, m, d, true
}

// minutesSeconds reads ":MM", then optionally ":SS" and a fraction.
func (p *dateScanner) minutesSeconds() (minute, sec, nsec int, ok bool) {
	p.i++
	if minute, ok = p.num(1, 2); !ok || minute > 59 {
		return 0, 0, 0, false
	}
	if !p.peek(':') {
		return minute, 0, 0, true
	}
	p.i++
	if sec, ok = p.num(1, 2); !ok || sec > 60 {
		return 0, 0, 0, false
	}
	if p.peek('.') {
		p.i++
		start := p.i
		for p.i < len(p.s) && isDigit(p.s[p.i]) {
			p.i++
		}
		frac := p.s[start:p.i]
		if frac == "" {
			return 0, 0, 0, false
		}
		if len(frac) > 9 {
			frac = frac[:9]
		}
		nsec, _ = strconv.Atoi(frac + strings.Repeat("0", 9-len(frac)))
	}
	return minute, sec, nsec, true
}

// zone reads an optional "Z", "UTC", "+HH:MM", "+HHMM" or "+HH", each
// after optional spaces, and returns the offset east of UTC in seconds.
// Minutes above 59 are refused, as timelib refuses them.
func (p *dateScanner) zone() (int, bool) {
	if p.done() {
		return 0, true
	}
	rest := strings.TrimLeft(p.s[p.i:], " ")
	p.i = len(p.s) - len(rest)
	switch {
	case rest == "":
		return 0, true
	case rest == "Z" || rest == "z":
		p.i = len(p.s)
		return 0, true
	case strings.EqualFold(rest, "UTC"):
		p.i = len(p.s)
		return 0, true
	case rest[0] == '+' || rest[0] == '-':
		sign := 1
		if rest[0] == '-' {
			sign = -1
		}
		p.i++
		start := p.i
		for p.i < len(p.s) && isDigit(p.s[p.i]) {
			p.i++
		}
		digits := p.s[start:p.i]
		h, m := 0, 0
		switch len(digits) {
		case 1, 2:
			h, _ = strconv.Atoi(digits)
			if p.peek(':') {
				p.i++
				var ok bool
				if m, ok = p.num(2, 2); !ok {
					return 0, false
				}
			}
		case 4:
			h, _ = strconv.Atoi(digits[:2])
			m, _ = strconv.Atoi(digits[2:])
		default:
			return 0, false
		}
		if m > 59 {
			return 0, false
		}
		return sign * (h*3600 + m*60), true
	}
	return 0, false
}

// CarbonDate is Carbon::parse on a value the date rule passed: a string in
// the offset it names, a JSON number as a Unix timestamp in UTC.
func CarbonDate(v Value) (time.Time, bool) {
	if v.Kind == KindNumber {
		ts, ok := numberTimestamp(v)
		return time.Unix(ts, 0).UTC(), ok
	}
	d, ok := parseDate(phpString(v))
	if !ok {
		return time.Time{}, false
	}
	return d.at.In(time.FixedZone("", d.offset)), true
}

// validDate is Laravel's date rule for a string: strtotime() reads it and
// date_parse()'s year, month and day pass checkdate().
func validDate(s string) bool {
	d, ok := parseDate(s)
	if !ok {
		return false
	}
	if d.year < 1 || d.year > 32767 || d.month < 1 || d.month > 12 || d.day < 1 {
		return false
	}
	return d.day <= daysIn(d.year, d.month)
}

func daysIn(y, m int) int {
	return time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// relativeDate is what strtotime() and Carbon::parse make of the few
// relative words a rule parameter uses, at now (UTC).
func relativeDate(s string, now time.Time) (time.Time, bool) {
	now = now.UTC()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	// timelib skips ASCII whitespace and a no-break space around the word,
	// not every Unicode space.
	switch strings.ToLower(strings.Trim(s, " \t\n\v\f\r\u00a0")) {
	case "now":
		return now, true
	case "today", "midnight":
		return midnight, true
	case "tomorrow":
		return midnight.AddDate(0, 0, 1), true
	case "yesterday":
		return midnight.AddDate(0, 0, -1), true
	}
	return time.Time{}, false
}

// dateFormatMatches is Laravel's date_format rule for one format:
// DateTime::createFromFormat('!'.$format, $value) succeeds and formatting the
// result gives the value back. It knows the format characters Y, y, m, n,
// d, j, H, G, i and s and a backslash escape; any other letter panics, as a
// programming error.
func dateFormatMatches(format, value string) bool {
	y, mo, d, h, mi, s := 1970, 1, 1, 0, 0, 0
	p := dateScanner{s: value}
	for i := 0; i < len(format); i++ {
		c := format[i]
		var n int
		ok := true
		switch c {
		case 'Y':
			start := p.i
			for p.i < len(p.s) && p.i-start < 4 && isDigit(p.s[p.i]) {
				p.i++
			}
			if p.i == start {
				return false
			}
			n, _ = strconv.Atoi(p.s[start:p.i])
			y = n
		case 'y':
			if n, ok = p.num(2, 2); ok {
				if n < 70 {
					y = 2000 + n
				} else {
					y = 1900 + n
				}
			}
		case 'm', 'n':
			n, ok = p.num(1, 2)
			mo = n
		case 'd', 'j':
			n, ok = p.num(1, 2)
			d = n
		case 'H', 'G':
			n, ok = p.num(1, 2)
			h = n
		case 'i':
			n, ok = p.num(2, 2)
			mi = n
		case 's':
			n, ok = p.num(2, 2)
			s = n
		case '\\':
			i++
			if i >= len(format) || !p.peek(format[i]) {
				return false
			}
			p.i++
		default:
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				panic("validate: date_format character " + string(c) + " is not supported")
			}
			if !p.peek(c) {
				return false
			}
			p.i++
		}
		if !ok {
			return false
		}
	}
	if !p.done() {
		return false
	}
	t := time.Date(y, time.Month(mo), d, h, mi, s, 0, time.UTC)
	return formatDate(format, t) == value
}

func formatDate(format string, t time.Time) string {
	var b strings.Builder
	for i := 0; i < len(format); i++ {
		switch c := format[i]; c {
		case 'Y':
			y := t.Year()
			if y < 0 {
				b.WriteString("-")
				y = -y
			}
			b.WriteString(pad(y, 4))
		case 'y':
			b.WriteString(pad(t.Year()%100, 2))
		case 'm':
			b.WriteString(pad(int(t.Month()), 2))
		case 'n':
			b.WriteString(strconv.Itoa(int(t.Month())))
		case 'd':
			b.WriteString(pad(t.Day(), 2))
		case 'j':
			b.WriteString(strconv.Itoa(t.Day()))
		case 'H':
			b.WriteString(pad(t.Hour(), 2))
		case 'G':
			b.WriteString(strconv.Itoa(t.Hour()))
		case 'i':
			b.WriteString(pad(t.Minute(), 2))
		case 's':
			b.WriteString(pad(t.Second(), 2))
		case '\\':
			i++
			if i < len(format) {
				b.WriteByte(format[i])
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func pad(n, width int) string {
	s := strconv.Itoa(n)
	for len(s) < width {
		s = "0" + s
	}
	return s
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}
