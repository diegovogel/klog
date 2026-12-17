package validate

import (
	"cmp"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// CompareLongToString is compare_longs_to_string: PHP 8's comparison of
// an int with a string, as numbers when the string is numeric, else as
// strings. Zero means PHP's == holds.
func CompareLongToString(l int64, s string) int {
	switch n := phpNumeric(s); {
	case n.isLong:
		return cmp.Compare(l, n.l)
	case n.ok:
		return cmp.Compare(float64(l), n.d)
	}
	return strings.Compare(strconv.FormatInt(l, 10), s)
}

// SmartStrcmp is zendi_smart_strcmp: PHP 8's comparison of two strings,
// as numbers when both are numeric strings (integers as integers), else
// as text. Zero means PHP's == holds.
func SmartStrcmp(a, b string) int {
	na, nb := phpNumeric(a), phpNumeric(b)
	if !na.ok || !nb.ok || na.oflow != 0 && na.oflow == nb.oflow && na.d-nb.d == 0 {
		return strings.Compare(a, b)
	}
	if na.isLong && nb.isLong {
		return cmp.Compare(na.l, nb.l)
	}
	da, db := na.d, nb.d
	switch {
	case na.isLong:
		if nb.oflow != 0 {
			return -nb.oflow
		}
		da = float64(na.l)
	case nb.isLong:
		if na.oflow != 0 {
			return na.oflow
		}
		db = float64(nb.l)
	case da == db && math.IsInf(da, 0):
		return strings.Compare(a, b)
	}
	return cmp.Compare(da, db)
}

// numeric is what is_numeric_string found in a string.
type numeric struct {
	ok, isLong bool
	l          int64
	d          float64
	oflow      int // an integer past int64's range: its sign
}

// phpNumericRE is PHP 8's numeric string: optional leading and trailing
// whitespace around a decimal integer or float, exponent allowed.
var phpNumericRE = regexp.MustCompile(`^[ \t\n\r\v\f]*([+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)[ \t\n\r\v\f]*$`)

// phpNumeric is is_numeric_string without errors allowed.
func phpNumeric(s string) numeric {
	m := phpNumericRE.FindStringSubmatch(s)
	if m == nil {
		return numeric{}
	}
	num := m[1]
	d, _ := strconv.ParseFloat(num, 64)
	if !strings.ContainsAny(num, ".eE") {
		if l, err := strconv.ParseInt(num, 10, 64); err == nil {
			return numeric{ok: true, isLong: true, l: l}
		}
		oflow := 1
		if num[0] == '-' {
			oflow = -1
		}
		return numeric{ok: true, d: d, oflow: oflow}
	}
	return numeric{ok: true, d: d}
}
