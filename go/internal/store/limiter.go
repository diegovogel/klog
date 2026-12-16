package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The rate limiter (architecture 11), a port of Illuminate\Cache\RateLimiter
// on Laravel's database cache store, kept in the kv table: a counter under
// the key and, under key + ":timer", the Unix second the window ends. Both
// are added with the window's expiry by the first hit and read as absent
// once expired, so nothing is cached in memory and a fixture or a restart
// sees every counter.

// incrementKVSQL is DatabaseStore::increment: the value goes up by one and
// the row keeps its expiry. The caller has just added the row, so it is
// live.
const incrementKVSQL = `UPDATE kv SET value = CAST(value AS INTEGER) + 1 WHERE key = ? RETURNING value`

// Decision is what Attempt decided. Remaining is RateLimiter::retriesLeft
// after the hit (X-RateLimit-Remaining); RetryAfter is availableIn, the
// time left in the window (Retry-After on a 429).
type Decision struct {
	Allowed    bool
	Remaining  int
	RetryAfter time.Duration
}

// Attempt is ThrottleRequests::handleRequest for one limit, in the caller's
// short transaction: a blocked key is not counted, an allowed one is hit
// before the guarded work runs (reserve before work).
func Attempt(ctx context.Context, tx *Tx, key string, max int, decay time.Duration, now time.Time) (Decision, error) {
	blocked, retry, err := TooManyAttempts(ctx, tx, key, max, now)
	if err != nil {
		return Decision{}, err
	}
	if blocked {
		return Decision{Allowed: false, Remaining: 0, RetryAfter: retry}, nil
	}
	hits, err := Hit(ctx, tx, key, decay, now)
	if err != nil {
		return Decision{}, err
	}
	retry, err = availableIn(ctx, tx, key, now)
	if err != nil {
		return Decision{}, err
	}
	return Decision{Allowed: true, Remaining: max0(max - hits), RetryAfter: retry}, nil
}

// TooManyAttempts is RateLimiter::tooManyAttempts, read-only: the key has
// max hits or more and its window is still open. It also returns
// availableIn. Laravel additionally forgets a counter whose timer is gone;
// both rows are added by one hit with the same expiry, so that state does
// not occur here and the reader needs no write.
func TooManyAttempts(ctx context.Context, q Querier, key string, max int, now time.Time) (bool, time.Duration, error) {
	key, err := cleanLimiterKey(key)
	if err != nil {
		return false, 0, err
	}
	attempts, err := counter(ctx, q, key, now)
	if err != nil {
		return false, 0, err
	}
	if attempts < max {
		return false, 0, nil
	}
	_, live, err := GetKV(ctx, q, key+":timer", now)
	if err != nil || !live {
		return false, 0, err
	}
	retry, err := availableInClean(ctx, q, key, now)
	return true, retry, err
}

// Hit is RateLimiter::hit (increment): it opens the window on the first
// hit and returns the hits in the window, this one included.
func Hit(ctx context.Context, tx *Tx, key string, decay time.Duration, now time.Time) (int, error) {
	key, err := cleanLimiterKey(key)
	if err != nil {
		return 0, err
	}
	seconds := int64(decay / time.Second)
	expires := time.Unix(now.Unix()+seconds, 0)
	if _, err := AddKV(ctx, tx, key+":timer", strconv.FormatInt(now.Unix()+seconds, 10), expires, now); err != nil {
		return 0, err
	}
	added, err := AddKV(ctx, tx, key, "0", expires, now)
	if err != nil {
		return 0, err
	}
	var hits int
	if err := tx.QueryRowContext(ctx, incrementKVSQL, key).Scan(&hits); err != nil {
		return 0, fmt.Errorf("store: limiter hit %q: %w", key, err)
	}
	if !added && hits == 1 {
		if err := PutKV(ctx, tx, key, "1", expires); err != nil {
			return 0, err
		}
	}
	return hits, nil
}

// ClearAttempts is RateLimiter::clear: the counter and its timer go.
func ClearAttempts(ctx context.Context, tx *Tx, key string) error {
	key, err := cleanLimiterKey(key)
	if err != nil {
		return err
	}
	if err := DeleteKV(ctx, tx, key); err != nil {
		return err
	}
	return DeleteKV(ctx, tx, key+":timer")
}

// availableIn is RateLimiter::availableIn for a key not yet cleaned.
func availableIn(ctx context.Context, q Querier, key string, now time.Time) (time.Duration, error) {
	key, err := cleanLimiterKey(key)
	if err != nil {
		return 0, err
	}
	return availableInClean(ctx, q, key, now)
}

func availableInClean(ctx context.Context, q Querier, key string, now time.Time) (time.Duration, error) {
	v, ok, err := GetKV(ctx, q, key+":timer", now)
	if err != nil || !ok {
		return 0, err
	}
	at, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("store: limiter timer %q holds %q", key, v)
	}
	return time.Duration(max0(int(at-now.Unix()))) * time.Second, nil
}

// counter is RateLimiter::attempts: the live count, 0 when absent.
func counter(ctx context.Context, q Querier, key string, now time.Time) (int, error) {
	v, ok, err := GetKV(ctx, q, key, now)
	if err != nil || !ok {
		return 0, err
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("store: limiter counter %q holds %q", key, v)
	}
	return n, nil
}

func max0(n int) int { return max(n, 0) }

// cleanLimiterKey is RateLimiter::cleanRateLimiterKey,
// preg_replace('/&([a-z])[a-z]+;/i', '$1', htmlentities($key)), for the
// keys the app makes: sha1 hex, IP addresses, "two_factor_challenge:<id>"
// and the login key, which Str::transliterate makes ASCII. In ASCII,
// htmlentities changes only & < > and the quotes; the named ones collapse
// to their first letter and the apostrophe stays &#039;. A key with other
// bytes would need htmlentities' whole table, so it is refused instead of
// stored under a key PHP would not use.
func cleanLimiterKey(key string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(key); i++ {
		switch c := key[i]; {
		case c >= 0x80:
			return "", fmt.Errorf("store: limiter key %q is not ASCII", key)
		case c == '&':
			b.WriteByte('a')
		case c == '<':
			b.WriteByte('l')
		case c == '>':
			b.WriteByte('g')
		case c == '"':
			b.WriteByte('q')
		case c == '\'':
			b.WriteString("&#039;")
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), nil
}
