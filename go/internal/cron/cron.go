// Package cron reads five-field cron expressions and says whether a minute
// is one they name, as the library Laravel's scheduler uses does
// (dragonmantank/cron-expression), over a smaller grammar (D133): numbers of
// one or two digits, *, ranges, lists, steps after * or a range, and the @
// aliases.
package cron

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Schedule is a parsed expression.
type Schedule struct {
	minute, hour, dom, month uint64 // bit n set: value n matches
	dow                      uint8  // bit n set: time.Weekday n matches
	domStar, dowStar         bool   // the whole field is "*"
}

type field struct {
	name     string
	min, max int
}

var fields = [5]field{{"minute", 0, 59}, {"hour", 0, 23}, {"day of month", 1, 31}, {"month", 1, 12}, {"day of week", 0, 7}}

// aliases are matched against the whole expression, in any case and with no
// space around it, as the library does.
var aliases = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *", "@weekly": "0 0 * * 0",
	"@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

// Parse reads expr.
func Parse(expr string) (Schedule, error) {
	var s Schedule
	if five, ok := aliases[strings.ToLower(expr)]; ok {
		expr = five
	}
	// PCRE's \s without /u, which the library splits on.
	parts := strings.FieldsFunc(expr, func(r rune) bool { return strings.ContainsRune(" \t\n\r\f\v", r) })
	if len(parts) != len(fields) {
		return s, fmt.Errorf("want five fields, got %q", expr)
	}
	for i, p := range parts {
		var set uint64
		for item := range strings.SplitSeq(p, ",") {
			m, err := parseItem(fields[i], item)
			if err != nil {
				return Schedule{}, fmt.Errorf("%s field: %w", fields[i].name, err)
			}
			if i == 4 {
				s.dow |= weekdays(item, m)
			}
			set |= m
		}
		switch i {
		case 0:
			s.minute = set
		case 1:
			s.hour = set
		case 2:
			s.dom, s.domStar = set, p == "*"
		case 3:
			s.month = set
		case 4:
			s.dowStar = p == "*"
		}
	}
	return s, nil
}

// weekdays turns one item's values, 0 to 7, into days. The library reads an
// item whose text holds a "7" with Sunday as 7, any other with Sunday as 0,
// so "0-5/7" never names a day.
func weekdays(item string, m uint64) uint8 {
	sunday := 0
	if strings.Contains(item, "7") {
		sunday = 7
	}
	var days uint8
	for d := range 7 {
		v := d
		if d == 0 {
			v = sunday
		}
		if m&(1<<v) != 0 {
			days |= 1 << d
		}
	}
	return days
}

// number reads one or two ASCII digits.
func number(s string) (int, error) {
	n := 0
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int(c-'0')
	}
	if s == "" || len(s) > 2 {
		return 0, errors.New("not a number of one or two digits")
	}
	return n, nil
}

// parseItem is the values one list item names.
func parseItem(f field, item string) (uint64, error) {
	bad := func(why string) (uint64, error) { return 0, fmt.Errorf("%q: %s", item, why) }
	rng, stepText, hasStep := strings.Cut(item, "/")
	step := 1
	if hasStep {
		n, err := number(stepText)
		if err != nil || stepText[0] == '0' || n > f.max {
			return bad(fmt.Sprintf("want a step from 1 to %d", f.max))
		}
		step = n
	}
	lo, hi := f.min, f.max
	if rng != "*" {
		a, b, isRange := strings.Cut(rng, "-")
		if !isRange {
			if hasStep {
				return bad("a step needs * or a range")
			}
			b = a
		}
		x, errX := number(a)
		y, errY := number(b)
		if errX != nil || errY != nil || x > y || x < f.min || y > f.max {
			return bad(fmt.Sprintf("want *, a number or a range within %d-%d", f.min, f.max))
		}
		// The library turns such a weekday range into another one.
		if f.max == 7 && isRange && (x == 7 || y == 0) {
			return bad("a day of week range cannot start at 7 or end at 0")
		}
		lo, hi = x, y
	}
	var m uint64
	for v := lo; v <= hi; v += step {
		m |= 1 << v
	}
	return m, nil
}

// Match reports whether the minute of t, read in UTC, is one s names. When
// neither day field is *, either one matching is enough.
func (s Schedule) Match(t time.Time) bool {
	t = t.UTC()
	if s.minute&(1<<t.Minute()) == 0 || s.hour&(1<<t.Hour()) == 0 || s.month&(1<<int(t.Month())) == 0 {
		return false
	}
	dom := s.dom&(1<<t.Day()) != 0
	dow := s.dow&(1<<int(t.Weekday())) != 0
	if !s.domStar && !s.dowStar {
		return dom || dow
	}
	return dom && dow
}
