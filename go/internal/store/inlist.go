package store

import (
	"fmt"
	"strings"
)

// inPlaceholder is what a constant holds where inList puts the list.
const inPlaceholder = "IN (?)"

// inList returns query with its one "IN (?)" widened to n placeholders,
// "IN (?, ?, ?)". The constant keeps the single placeholder, so it still
// prepares in TestQueries_Prepare. It is one of the two functions that
// assemble SQL (architecture 4.1), and only from a constant and n.
//
// It panics when n < 1 (SQL has no empty list, so a caller with nothing to
// look up runs no statement) or when query does not hold exactly one
// "IN (?)": both are programming errors, never input.
func inList(query string, n int) string {
	if n < 1 {
		panic(fmt.Sprintf("store: inList with %d values", n))
	}
	if c := strings.Count(query, inPlaceholder); c != 1 {
		panic(fmt.Sprintf("store: inList on a query with %d %q", c, inPlaceholder))
	}
	return strings.Replace(query, inPlaceholder, "IN (?"+strings.Repeat(", ?", n-1)+")", 1)
}

// int64Args turns ids into query arguments, after any leading ones.
func int64Args(ids []int64, leading ...any) []any {
	args := make([]any, 0, len(leading)+len(ids))
	args = append(args, leading...)
	for _, id := range ids {
		args = append(args, id)
	}
	return args
}
