package mail

import (
	"strconv"
	"time"
)

// DiffForHumans is Carbon 3's $t->diffForHumans() with now as the other
// time, in English and the app's timezone (UTC), as the invite mail prints
// its expiry: the largest non-zero unit of PHP's DateTime::diff (years,
// months, weeks, days, hours, minutes, seconds), floored, then "ago" or
// "from now". Below one second it prints "0 seconds" (no rounding option and
// no NO_ZERO_DIFF in Laravel's default). Both times are cut to microseconds,
// as PHP keeps them.
func DiffForHumans(t, now time.Time) string {
	d := phpDiff(t, now)
	unit, count := "second", 0
	for _, u := range []struct {
		name  string
		value int
	}{
		{"year", d.y}, {"month", d.m}, {"week", d.d / 7}, {"day", d.d % 7},
		{"hour", d.h}, {"minute", d.i}, {"second", d.s},
	} {
		if u.value > 0 {
			unit, count = u.name, u.value
			break
		}
	}
	text := strconv.Itoa(count) + " " + unit
	if count != 1 {
		text += "s"
	}
	// DateTime::diff($this, $now) is inverted when now is earlier: t is in
	// the future.
	if d.invert {
		return text + " from now"
	}
	return text + " ago"
}

// DayDateTime is Carbon's toDayDateTimeString(), "D, M j, Y g:i A", in UTC:
// "Fri, Dec 18, 2026 12:01 PM".
func DayDateTime(t time.Time) string {
	return t.UTC().Format("Mon, Jan 2, 2006 3:04 PM")
}

// interval is the fields of PHP's DateInterval that Carbon reads.
type interval struct {
	y, m, d, h, i, s, us int
	invert               bool
}

// phpDiff ports timelib_diff (PHP's DateTime::diff, $from->diff($to)) for
// two UTC times: field-wise differences of the later minus the earlier time,
// then timelib_do_rel_normalize, which carries microseconds, seconds,
// minutes and hours upward and borrows a negative day count from the
// calendar months around the base time.
func phpDiff(from, to time.Time) interval {
	one, two := fieldsOf(from), fieldsOf(to)
	var rt interval
	if less(two, one) {
		one, two = two, one
		rt.invert = true
	}
	rt.y = two.y - one.y
	rt.m = two.m - one.m
	rt.d = two.d - one.d
	rt.h = two.h - one.h
	rt.i = two.i - one.i
	rt.s = two.s - one.s
	rt.us = two.us - one.us

	base := two
	if rt.invert {
		base = one
	}
	if rt.us < 0 {
		rt.us += 1000000
		rt.s--
	}
	rangeLimit(0, 60, 60, &rt.s, &rt.i)
	rangeLimit(0, 60, 60, &rt.i, &rt.h)
	rangeLimit(0, 24, 24, &rt.h, &rt.d)
	rangeLimit(0, 12, 12, &rt.m, &rt.y)
	daysRelative(base.y, base.m, &rt.m, &rt.d, rt.invert)
	rangeLimit(0, 12, 12, &rt.m, &rt.y)
	return rt
}

type fields struct{ y, m, d, h, i, s, us int }

func fieldsOf(t time.Time) fields {
	t = t.UTC()
	return fields{t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond() / 1000}
}

func less(a, b fields) bool {
	for _, p := range [][2]int{{a.y, b.y}, {a.m, b.m}, {a.d, b.d}, {a.h, b.h}, {a.i, b.i}, {a.s, b.s}, {a.us, b.us}} {
		if p[0] != p[1] {
			return p[0] < p[1]
		}
	}
	return false
}

// rangeLimit is timelib's do_range_limit: brings *a into [start, end) and
// carries the difference into *b.
func rangeLimit(start, end, adj int, a, b *int) {
	if *a < start {
		n := (start-*a-1)/adj + 1
		*b -= n
		*a += adj * n
	}
	if *a >= end {
		*b += *a / adj
		*a -= adj * (*a / adj)
	}
}

// daysRelative is timelib's do_range_limit_days_relative: a negative day
// count borrows whole months. Not inverted, the base is the later time and
// the borrowed months run backward from the one before it; inverted, the base
// is the earlier time and they run forward from its own month.
func daysRelative(baseY, baseM int, m, d *int, invert bool) {
	year, month := baseY, baseM
	for *d < 0 {
		if !invert {
			month--
			if month < 1 {
				month += 12
				year--
			}
			*d += daysIn(year, month)
		} else {
			*d += daysIn(year, month)
			month++
			if month > 12 {
				month -= 12
				year++
			}
		}
		*m--
	}
}

func daysIn(year, month int) int {
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}
