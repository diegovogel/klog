package memories

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
)

// FindOrCreateTag is Tag::findOrCreateByName: the name is trimmed (PHP's
// trim) and keyed by its Slug; a tag with that slug, trashed or not, is
// reused, and a trashed one restored, which reindexes every live memory
// pivoted to it (D21); else a tag is created with the trimmed name. Reusing
// a live tag runs no search-index statement. Names that slug to "" share
// one tag (D27).
func FindOrCreateTag(ctx context.Context, tx *store.Tx, name string, now time.Time) (store.Tag, error) {
	name = sanitize.Trim(name)
	slug := Slug(name)
	tag, ok, err := store.TagBySlugWithTrashed(ctx, tx, slug)
	if err != nil {
		return store.Tag{}, err
	}
	if !ok {
		return store.CreateTag(ctx, tx, name, slug, now)
	}
	if tag.DeletedAt.Valid {
		if err := store.RestoreTag(ctx, tx, tag.ID, now); err != nil {
			return store.Tag{}, err
		}
		tag.DeletedAt = store.Text{}
		tag.UpdatedAt = store.NewText(store.FormatTime(now))
	}
	return tag, nil
}

// SyncTagNames is Memory::syncTagNames: each name, empty ones included,
// goes through FindOrCreateTag, then the memory's tags become exactly those
// (store.SyncTags, which reindexes the memory).
func SyncTagNames(ctx context.Context, tx *store.Tx, memoryID int64, names []string, now time.Time) error {
	ids := make([]int64, 0, len(names))
	for _, name := range names {
		tag, err := FindOrCreateTag(ctx, tx, name, now)
		if err != nil {
			return err
		}
		ids = append(ids, tag.ID)
	}
	return store.SyncTags(ctx, tx, memoryID, ids, now)
}

// AttachTagNames is Memory::attachTagNames: the names are trimmed, the
// PHP-falsy ones ("" and "0") dropped and the repeats removed (Collection
// unique, which compares loosely: see uniqueLoose), then each goes through
// FindOrCreateTag and the tags not attached yet are attached
// (store.AttachTagsWithoutDetaching, which reindexes the memory).
func AttachTagNames(ctx context.Context, tx *store.Tx, memoryID int64, names []string, now time.Time) error {
	var kept []string
	for _, name := range names {
		if name = sanitize.Trim(name); name != "" && name != "0" {
			kept = append(kept, name)
		}
	}
	var ids []int64
	for _, name := range uniqueLoose(kept) {
		tag, err := FindOrCreateTag(ctx, tx, name, now)
		if err != nil {
			return err
		}
		ids = append(ids, tag.ID)
	}
	return store.AttachTagsWithoutDetaching(ctx, tx, memoryID, ids, now)
}

// uniqueLoose is Collection::unique() on strings (array_unique with
// SORT_REGULAR) for every list whose values PHP's == compares
// transitively: it keeps the first of the values == calls equal. Two
// numeric strings are compared as numbers there, so "10", "1e1" and "10.0"
// are one value.
//
// It differs from PHP when numeric and non-numeric strings mix so that ==
// stops being transitive: array_unique sorts with zend_compare and drops
// only equal neighbours, so equal values the sort leaves apart both
// survive. PHP keeps all of ["10", "1a", "1e1"]; this keeps ["10", "1a"].
// Only numeric-looking tag names reach that, and no caller passes them
// (DemoSeeder's fixed word lists and tests).
func uniqueLoose(values []string) []string {
	var out []string
	for _, v := range values {
		dup := false
		for _, k := range out {
			if looseEqual(k, v) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, v)
		}
	}
	return out
}

// looseEqual is PHP 8's == between two strings (zendi_smart_str_equals):
// numeric strings are equal when their numbers are, integers compared as
// integers; two integers that overflow to the same side, and two doubles
// that are the same infinity, are compared as text.
func looseEqual(a, b string) bool {
	if a == b {
		return true
	}
	ia, fa, intA, overA, okA := phpNumeric(a)
	ib, fb, intB, overB, okB := phpNumeric(b)
	if !okA || !okB {
		return false
	}
	if overA != 0 && overA == overB && fa == fb {
		return false
	}
	switch {
	case intA && intB:
		return ia == ib
	case intA:
		if overB != 0 {
			return false
		}
		fa = float64(ia)
	case intB:
		if overA != 0 {
			return false
		}
		fb = float64(ib)
	case fa == fb && math.IsInf(fa, 0):
		return false
	}
	return fa == fb
}

// phpNumeric is is_numeric_string_ex with allow_errors false: leading
// whitespace (space, \t, \n, \r, \v, \f), an optional sign, digits with an
// optional fraction or a fraction alone, an optional exponent, trailing
// whitespace. An integer without fraction or exponent that fits an int64 is
// an integer; one that does not is a double with overflow -1 or 1, its
// sign.
func phpNumeric(s string) (i int64, f float64, isInt bool, overflow int, ok bool) {
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' }
	digit := func(c byte) bool { return '0' <= c && c <= '9' }
	start, end := 0, len(s)
	for start < end && space(s[start]) {
		start++
	}
	for end > start && space(s[end-1]) {
		end--
	}
	t := s[start:end]
	p := 0
	if p < len(t) && (t[p] == '+' || t[p] == '-') {
		p++
	}
	digits, integral := 0, true
	for p < len(t) && digit(t[p]) {
		p, digits = p+1, digits+1
	}
	if p < len(t) && t[p] == '.' {
		integral = false
		p++
		for p < len(t) && digit(t[p]) {
			p, digits = p+1, digits+1
		}
	}
	if digits == 0 {
		return 0, 0, false, 0, false
	}
	if p < len(t) && (t[p] == 'e' || t[p] == 'E') {
		q := p + 1
		if q < len(t) && (t[q] == '+' || t[q] == '-') {
			q++
		}
		if q < len(t) && digit(t[q]) {
			integral = false
			for q < len(t) && digit(t[q]) {
				q++
			}
			p = q
		}
	}
	if p != len(t) {
		return 0, 0, false, 0, false
	}
	f, _ = strconv.ParseFloat(strings.TrimPrefix(t, "+"), 64)
	if integral {
		if n, err := strconv.ParseInt(t, 10, 64); err == nil {
			return n, f, true, 0, true
		}
		overflow = 1
		if t[0] == '-' {
			overflow = -1
		}
	}
	return 0, f, false, overflow, true
}
