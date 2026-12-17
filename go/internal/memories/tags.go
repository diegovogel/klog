package memories

import (
	"context"
	"time"

	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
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
// numeric strings are equal when their numbers are.
func looseEqual(a, b string) bool { return validate.SmartStrcmp(a, b) == 0 }
