package store

import "context"

// Statement observation for the query-count tests (architecture 4.2:
// LoadCardData and the feed run a fixed number of statements).

type observerKey struct{}

// ObserveStatements returns a context under which every statement run
// through a Tx or the Querier of DB.Read calls fn with its query text, before
// it runs. An observer already on ctx is called too, after fn. fn may be
// called from several goroutines at once when the context is shared.
func ObserveStatements(ctx context.Context, fn func(query string)) context.Context {
	if prev, ok := ctx.Value(observerKey{}).(func(string)); ok {
		inner := fn
		fn = func(query string) {
			inner(query)
			prev(query)
		}
	}
	return context.WithValue(ctx, observerKey{}, fn)
}

// observe reports query to the context's observer, if it has one.
func observe(ctx context.Context, query string) {
	if fn, ok := ctx.Value(observerKey{}).(func(string)); ok {
		fn(query)
	}
}
