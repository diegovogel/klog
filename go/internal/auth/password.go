package auth

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"github.com/diegovogel/klog/internal/store"
	"golang.org/x/crypto/bcrypt"
)

// Hasher is bcrypt as PHP runs it (architecture 5.6). Tests swap in a
// recorder through Options.Hasher.
type Hasher interface {
	// Hash is password_hash: a "$2y$" hash of the first 72 bytes (PHP cuts
	// silently). Its only error is ErrNulByte.
	Hash(password []byte, cost int) (string, error)
	// Compare is password_verify: the password counts up to its first NUL
	// and its first 72 bytes.
	Compare(hash string, password []byte) bool
}

// ErrNulByte is password_hash's ValueError for a NUL byte in the password.
var ErrNulByte = errors.New("Bcrypt password must not contain null character")

// ErrHashConfig is the hashed cast's refusal of a value that looks like a
// hash but does not fit the hashing config (a bcrypt cost above
// KLOG_BCRYPT_COST, or an argon2 hash).
var ErrHashConfig = errors.New("Could not verify the hashed value's configuration.")

// notSupportedError is Laravel's BcryptHasher::make turning
// password_hash's ValueError into RuntimeException("Bcrypt hashing not
// supported."). It unwraps to ErrNulByte.
type notSupportedError struct{ err error }

func (e notSupportedError) Error() string { return "Bcrypt hashing not supported." }
func (e notSupportedError) Unwrap() error { return e.err }

// DummyHash is TimingSafeUserProvider::DUMMY_HASH: an unknown email is
// compared against it when the configured cost is 12.
const DummyHash = "$2y$12$VgFDhC3F6UNR3oaBrUaSzuGWYMny/nWn7mOSkNf8l7qEWDi3d1VyS"

// dummyPassword is what an unknown email hashes once when the cost is not
// 12: a fixed value, never the submitted password.
const dummyPassword = "timing-safe-dummy-password"

// bcryptLimit is how many bytes of a password bcrypt reads.
const bcryptLimit = 72

// Bcrypt is the production Hasher, over golang.org/x/crypto/bcrypt.
type Bcrypt struct{}

// Hash refuses a NUL anywhere (PHP checks before it cuts), cuts to 72
// bytes, which x/crypto would refuse, and writes the "$2y$" prefix PHP
// writes (D23); the two prefixes name the same algorithm.
func (Bcrypt) Hash(password []byte, cost int) (string, error) {
	if bytes.IndexByte(password, 0) >= 0 {
		return "", ErrNulByte
	}
	if len(password) > bcryptLimit {
		password = password[:bcryptLimit]
	}
	h, err := bcrypt.GenerateFromPassword(password, cost)
	if err != nil {
		return "", err
	}
	return "$2y$" + strings.TrimPrefix(string(h), "$2a$"), nil
}

// Compare reads the password as C does, up to its first NUL, and at most
// 72 bytes of it. x/crypto accepts the $2a$, $2b$, $2x$ and $2y$ prefixes,
// as password_verify does.
func (Bcrypt) Compare(hash string, password []byte) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), passwordVerifyInput(password)) == nil
}

// passwordVerifyInput is what password_verify reads of a password: up to
// its first NUL (C reads it as a string), then at most 72 bytes.
func passwordVerifyInput(password []byte) []byte {
	if i := bytes.IndexByte(password, 0); i >= 0 {
		password = password[:i]
	}
	if len(password) > bcryptLimit {
		password = password[:bcryptLimit]
	}
	return password
}

// phpBcryptInfo is password_get_info for bcrypt as PHP 8.5 answers it
// (bcrypt.json "needs_rehash" and "hashed_cast"): a hash is bcrypt only when
// it is 60 bytes of "$2y$", two digits whose value is a bcrypt cost (4 to
// 31), "$" and 53 bytes it does not check. Anything else has no algorithm,
// so the hashed cast hashes it and password_needs_rehash says yes.
func phpBcryptInfo(hash string) (cost int, ok bool) {
	if len(hash) != 60 || !strings.HasPrefix(hash, "$2y$") || hash[6] != '$' {
		return 0, false
	}
	tens, ones := hash[4], hash[5]
	if tens < '0' || tens > '9' || ones < '0' || ones > '9' {
		return 0, false
	}
	cost = int(tens-'0')*10 + int(ones-'0')
	if cost < 4 || cost > 31 {
		return 0, false
	}
	return cost, true
}

// phpArgon2 reports whether password_get_info calls a value argon2: the
// text from its second byte to the next "$" is argon2i or argon2id (its
// first byte is not checked).
func phpArgon2(v string) bool {
	if len(v) < 3 {
		return false
	}
	ident, _, found := strings.Cut(v[1:], "$")
	return found && (ident == "argon2i" || ident == "argon2id")
}

// HashPassword is Hash::make at KLOG_BCRYPT_COST. A NUL byte is
// Laravel's "Bcrypt hashing not supported." (a 500 in a request), which
// unwraps to ErrNulByte.
func (s *Service) HashPassword(ctx context.Context, pw string) (string, error) {
	h, err := s.hash(ctx, []byte(pw))
	if errors.Is(err, ErrNulByte) {
		return "", notSupportedError{err}
	}
	return h, err
}

// castHashed is the users model's 'hashed' cast, which User::create and
// revokeSessions(['password' => ...]) go through: a value that
// password_get_info already calls bcrypt is stored as it is when its cost
// is at most the configured one, and refused when above; one it calls
// argon2 is refused (Hash::verifyConfiguration wants bcrypt); anything else
// is hashed.
func (s *Service) castHashed(ctx context.Context, pw string) (string, error) {
	if cost, ok := phpBcryptInfo(pw); ok {
		if cost > s.o.Cost {
			return "", ErrHashConfig
		}
		return pw, nil
	}
	if phpArgon2(pw) {
		return "", ErrHashConfig
	}
	return s.HashPassword(ctx, pw)
}

// CheckPassword is one bcrypt comparison of pw against the user's hash, as
// the login's Hash::check. An empty hash never matches, nor does any hash
// once ctx has ended. Laravel's check throws on a hash password_get_info
// does not call bcrypt ($2a$, $2b$, a broken value); Go compares those as
// password_verify does (D52), and writes only "$2y$" (D23).
func (s *Service) CheckPassword(ctx context.Context, u store.User, pw string) bool {
	return s.checkHash(ctx, u.Password, pw)
}

// checkHash is Hash::check for any stored bcrypt hash (passwords and
// recovery codes).
func (s *Service) checkHash(ctx context.Context, hash, pw string) bool {
	if hash == "" {
		return false
	}
	return s.compare(ctx, hash, []byte(pw))
}

// NeedsRehash is password_needs_rehash at KLOG_BCRYPT_COST: true unless
// the hash is PHP's bcrypt at exactly that cost.
func (s *Service) NeedsRehash(hash string) bool {
	cost, ok := phpBcryptInfo(hash)
	return !ok || cost != s.o.Cost
}

// spendOneHash costs an unknown email what a known one costs
// (TimingSafeUserProvider::spendOneHash): a comparison against DummyHash
// when the configured cost is 12, otherwise one hash of a fixed value at
// the configured cost.
func (s *Service) spendOneHash(ctx context.Context, pw string) {
	if s.NeedsRehash(DummyHash) {
		_, _ = s.hash(ctx, []byte(dummyPassword))
		return
	}
	s.compare(ctx, DummyHash, []byte(pw))
}
