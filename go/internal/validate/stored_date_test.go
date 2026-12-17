package validate

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"
)

// memoryDatesGolden is testdata/golden/memory_dates.json; the delete side
// belongs to internal/store and internal/cli.
type memoryDatesGolden struct {
	Today string `json:"today"`
	Store []struct {
		In              gstr     `json:"in"`
		AfterMiddleware gstr     `json:"after_middleware"`
		Origins         []string `json:"origins"`
		Errors          []string `json:"errors"`
		Stored          *struct {
			Value  json.RawMessage `json:"value"`
			Typeof string          `json:"typeof"`
		} `json:"stored"`
	} `json:"store"`
	Read []struct {
		Written *string `json:"written"`
		Stored  struct {
			Value  json.RawMessage `json:"value"`
			Typeof string          `json:"typeof"`
		} `json:"stored"`
		ToDateString json.RawMessage `json:"to_date_string"`
		Card         json.RawMessage `json:"card"`
		DeleteLine   json.RawMessage `json:"delete_line"`
		CreateForm   json.RawMessage `json:"create_form"`
	} `json:"read"`
	DeleteMemories json.RawMessage `json:"delete_memories"`
	Delete         json.RawMessage `json:"delete"`
}

// readerResult is one reader's answer in the golden: a string, null, or
// {"error": class, "message": ...} where PHP threw.
type readerResult struct {
	value  string
	null   bool
	thrown bool
}

func decodeReader(t *testing.T, raw json.RawMessage) readerResult {
	t.Helper()
	if string(raw) == "null" {
		return readerResult{null: true}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return readerResult{value: s}
	}
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &e); err != nil || e.Error == "" {
		t.Fatalf("reader result %s is neither a string, null nor an error", raw)
	}
	return readerResult{thrown: true}
}

func loadMemoryDates(t *testing.T) (memoryDatesGolden, time.Time) {
	t.Helper()
	var g memoryDatesGolden
	loadGolden(t, "memory_dates.json", &g)
	now, err := time.Parse(time.DateTime, g.Today)
	if err != nil {
		t.Fatalf("today %q: %v", g.Today, err)
	}
	return g, now
}

const (
	dateFormatMessage = "The memory date field must match the format Y-m-d."
	requiredMessage   = "The memory date field is required."
	todayMessage      = "The memory date field must be a date before or equal to today."
)

// Every memory_date the rule accepts is stored as PHP stored it, and every
// value date_format:Y-m-d (or required) refuses never reaches the cast.
func TestStoredDateTime_Golden(t *testing.T) {
	g, _ := loadMemoryDates(t)
	stored, refused, d67 := 0, 0, 0
	for _, c := range g.Store {
		got, ok := StoredDateTime(c.In.s)
		switch {
		case len(c.Errors) == 0:
			if c.Stored == nil || c.Stored.Typeof != "text" {
				t.Fatalf("%q: accepted but stored %+v", c.In.s, c.Stored)
			}
			var want string
			if err := json.Unmarshal(c.Stored.Value, &want); err != nil {
				t.Fatalf("%q: stored value %s: %v", c.In.s, c.Stored.Value, err)
			}
			if !ok || got != want {
				t.Errorf("StoredDateTime(%q) = %q, %v; PHP stored %q", c.In.s, got, ok, want)
			}
			stored++
		case slices.Equal(c.Errors, []string{todayMessage}):
			// Refused only for being in the future: the format is fine, so
			// the cast would store it like any other Y-m-d.
			if !ok || got != c.In.s+" 00:00:00" {
				t.Errorf("StoredDateTime(%q) = %q, %v; want the value at midnight", c.In.s, got, ok)
			}
		case slices.Equal(c.Errors, []string{dateFormatMessage}) || slices.Equal(c.Errors, []string{requiredMessage}):
			if ok {
				t.Errorf("StoredDateTime(%q) = %q; PHP's rule refuses it with %q", c.In.s, got, c.Errors[0])
			}
			refused++
			if slices.Contains(c.Origins, "d67") || slices.Contains(c.Origins, "d60") {
				d67++
			}
		default:
			t.Errorf("%q: unexpected errors %q", c.In.s, c.Errors)
		}
	}
	if stored < 5 || refused < 30 || d67 < 8 {
		t.Errorf("golden too small: %d stored, %d refused, %d of D60 and D67", stored, refused, d67)
	}
}

// What the card, the delete command and the create form make of every
// stored value in the golden, hand edits included.
func TestParseStoredDateTime_Golden(t *testing.T) {
	g, now := loadMemoryDates(t)
	checked := 0
	for _, r := range g.Read {
		toDate := decodeReader(t, r.ToDateString)
		card := decodeReader(t, r.Card)
		line := decodeReader(t, r.DeleteLine)
		form := decodeReader(t, r.CreateForm)
		if r.Written == nil {
			// A NULL memory_date: every reader throws on null and the
			// create form prints nothing; the callers handle it (D63).
			if !toDate.thrown || !card.thrown || !line.thrown || !form.null {
				t.Errorf("NULL row: PHP's readers changed: %s %s %s %s", r.ToDateString, r.Card, r.DeleteLine, r.CreateForm)
			}
			continue
		}
		written := *r.Written
		checked++
		storedText(t, written, r.Stored.Value, r.Stored.Typeof)

		got, ok := ParseStoredDateTime(written, now)
		if toDate.thrown != card.thrown || card.thrown != line.thrown {
			t.Fatalf("%q: PHP's asDateTime readers disagree", written)
		}
		if toDate.thrown {
			if ok {
				t.Errorf("ParseStoredDateTime(%q) = %v; PHP throws", written, got)
			}
		} else {
			if !ok {
				t.Errorf("ParseStoredDateTime(%q) failed; PHP reads %q", written, toDate.value)
				continue
			}
			for _, c := range []struct{ name, layout, want string }{
				{"toDateString", time.DateOnly, toDate.value},
				{"format('M j, Y')", "Jan 2, 2006", card.value},
				{"format('Y-m-d')", time.DateOnly, line.value},
			} {
				if s := got.Format(c.layout); s != c.want {
					t.Errorf("%q: %s = %q, PHP %q", written, c.name, s, c.want)
				}
			}
		}

		at, present, ok := LatestMemoryDate(written, now)
		switch {
		case form.null:
			if present {
				t.Errorf("LatestMemoryDate(%q) present; PHP's max is falsy", written)
			}
		case form.thrown:
			if !present || ok {
				t.Errorf("LatestMemoryDate(%q) = %v, %v, %v; Carbon::parse throws", written, at, present, ok)
			}
		case !present || !ok:
			t.Errorf("LatestMemoryDate(%q) = %v, %v; PHP prints %q", written, present, ok, form.value)
		case at.Format(time.DateOnly) != form.value:
			t.Errorf("LatestMemoryDate(%q) = %q, PHP %q", written, at.Format(time.DateOnly), form.value)
		}
	}
	if checked < 20 {
		t.Errorf("only %d read rows", checked)
	}
}

// storedText checks that a read row's written text is what SQLite kept in
// PHP's NUMERIC column: a number exactly when sqliteNumber reads one, so the
// numeric branch sees what PHP saw.
func storedText(t *testing.T, written string, value json.RawMessage, typeof string) {
	t.Helper()
	f, isNumber := sqliteNumber(written)
	switch typeof {
	case "integer", "real":
		want, err := strconv.ParseFloat(string(value), 64)
		if err != nil || !isNumber || f != want {
			t.Errorf("%q: SQLite stored the %s %s, sqliteNumber gives %v, %v", written, typeof, value, f, isNumber)
		}
	case "text":
		if isNumber {
			t.Errorf("%q: SQLite kept text, sqliteNumber reads %v", written, f)
		}
	default:
		t.Errorf("%q: stored as %s", written, typeof)
	}
}

// Forms of hand-edited rows the golden does not hold, checked against PHP
// 8.5.13 (Laravel's asDateTime with Carbon 3, app timezone UTC, now frozen
// at 2026-01-15 12:00:00) with the value as PHP's database hands it over:
// a number for what SQLite reads as one. card is what asDateTime gives
// (ParseStoredDateTime) and form what the create form's Carbon::parse of
// the max gives (LatestMemoryDate): "" where PHP throws, "-" where the max
// is falsy and nothing is printed, and "gap" where PHP reads a timelib form
// parseDate does not (99-01-01 is 1999 there), which Go refuses.
func TestParseStoredDateTime_HandEditedForms(t *testing.T) {
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	const layout = "2006-01-02 15:04:05.000000 -07:00"
	for _, c := range []struct{ in, card, form string }{
		{"-1.5", "1969-12-31 23:59:58.500000 +00:00", "1969-12-31 23:59:58.500000 +00:00"},
		{"-0.5", "1969-12-31 23:59:59.500000 +00:00", "1969-12-31 23:59:59.500000 +00:00"},
		{"1700000000.25", "2023-11-14 22:13:20.250000 +00:00", "2023-11-14 22:13:20.250000 +00:00"},
		{" 12", "1970-01-01 00:00:12.000000 +00:00", "1970-01-01 00:00:12.000000 +00:00"},
		{"+5", "1970-01-01 00:00:05.000000 +00:00", "1970-01-01 00:00:05.000000 +00:00"},
		{".5", "1970-01-01 00:00:00.500000 +00:00", "1970-01-01 00:00:00.500000 +00:00"},
		{"5.", "1970-01-01 00:00:05.000000 +00:00", "1970-01-01 00:00:05.000000 +00:00"},
		{"3e0", "1970-01-01 00:00:03.000000 +00:00", "1970-01-01 00:00:03.000000 +00:00"},
		{"2026-01-14 99:99:99", "2026-01-18 04:40:39.000000 +00:00", ""},
		{"2026-01-32 00:00:00", "2026-02-01 00:00:00.000000 +00:00", ""},
		{"2026-01-14 23:59:60", "2026-01-15 00:00:00.000000 +00:00", "2026-01-15 00:00:00.000000 +00:00"},
		{"99-01-01 00:00:00", "0099-01-01 00:00:00.000000 +00:00", "gap"},
		{"2026-00-00", "2025-11-30 00:00:00.000000 +00:00", "2025-11-30 00:00:00.000000 +00:00"},
		{"2026-01-14 1:00:00", "2026-01-14 01:00:00.000000 +00:00", "2026-01-14 01:00:00.000000 +00:00"},
		{"2026-01-14  10:00:00", "2026-01-14 10:00:00.000000 +00:00", "2026-01-14 10:00:00.000000 +00:00"},
		{"2026-01-14T02:00:00+05:00", "2026-01-14 02:00:00.000000 +05:00", "2026-01-14 02:00:00.000000 +05:00"},
		{"2026-01-14 10:00:00 +0530", "2026-01-14 10:00:00.000000 +05:30", "2026-01-14 10:00:00.000000 +05:30"},
		{"today", "2026-01-15 00:00:00.000000 +00:00", "2026-01-15 00:00:00.000000 +00:00"},
		{"yesterday", "2026-01-14 00:00:00.000000 +00:00", "2026-01-14 00:00:00.000000 +00:00"},
		{"", "2026-01-15 12:00:00.000000 +00:00", "-"},
		{"2026-01-14\n", "", "2026-01-14 00:00:00.000000 +00:00"},
		{"2026-01-14 100:00:00", "", ""},
		{"02026-01-14 00:00:00", "", ""},
		{"0x1A", "", ""},
		{"  ", "", ""},
		{"86399.9999995", "1970-01-02 00:00:00.000000 +00:00", "1970-01-02 00:00:00.000000 +00:00"},
		{"-0.0000005", "1969-12-31 23:59:59.999999 +00:00", "1969-12-31 23:59:59.999999 +00:00"},
		{"today\t", "2026-01-15 00:00:00.000000 +00:00", "2026-01-15 00:00:00.000000 +00:00"},
		{"\u00a0today", "2026-01-15 00:00:00.000000 +00:00", "2026-01-15 00:00:00.000000 +00:00"},
		{"today\u3000", "", ""},
		{"\u0085today", "", ""},
		{"+2026-01-14", "2026-01-14 00:00:00.000000 +00:00", "2026-01-14 00:00:00.000000 +00:00"},
		{"+2026-1-14", "", ""},
		{"+2026-0-14", "", ""},
		{"+2026-1-14 00:05:0", "", ""},
		{"2826-01-14 10:00:00 +05:59", "2826-01-14 10:00:00.000000 +05:59", "2826-01-14 10:00:00.000000 +05:59"},
		{"2826-01-14 10:00:00 +05:60", "", ""},
		{"2826-01-14 10:00:00 +0599", "", ""},
		{"2026-01-14 10:00:00 -05:60", "", ""},
		{"2026-01-14T00:00:00.5", "2026-01-14 00:00:00.500000 +00:00", "2026-01-14 00:00:00.500000 +00:00"},
		{"2026-01-14T0:00:00", "2026-01-14 00:00:00.000000 +00:00", "2026-01-14 00:00:00.000000 +00:00"},
		{"2026-01-14T0:00:00.5", "", ""},
		{"2026-01-14T0:00:00.5+05:30", "", ""},
		{"253402300799", "9999-12-31 23:59:59.000000 +00:00", "9999-12-31 23:59:59.000000 +00:00"},
		{"253402300800", "10000-01-01 00:00:00.000000 +00:00", ""},
		{"253402300799.9999995", "10000-01-01 00:00:00.000000 +00:00", ""},
		{"353402300800", "13168-11-15 09:46:40.000000 +00:00", ""},
		{"0", "1970-01-01 00:00:00.000000 +00:00", "-"},
		{"0.0", "1970-01-01 00:00:00.000000 +00:00", "-"},
	} {
		got, ok := ParseStoredDateTime(c.in, now)
		if c.card == "" {
			if ok {
				t.Errorf("ParseStoredDateTime(%q) = %v; PHP throws", c.in, got)
			}
		} else if s := got.Format(layout); !ok || s != c.card {
			t.Errorf("ParseStoredDateTime(%q) = %q, %v; PHP %q", c.in, s, ok, c.card)
		}

		at, present, ok := LatestMemoryDate(c.in, now)
		switch c.form {
		case "-":
			if present {
				t.Errorf("LatestMemoryDate(%q) present; PHP's max is falsy", c.in)
			}
		case "", "gap":
			if !present || ok {
				t.Errorf("LatestMemoryDate(%q) = %v, %v, %v; want a failure", c.in, at, present, ok)
			}
		default:
			if s := at.Format(layout); !present || !ok || s != c.form {
				t.Errorf("LatestMemoryDate(%q) = %q, %v, %v; PHP %q", c.in, s, present, ok, c.form)
			}
		}
	}
}
