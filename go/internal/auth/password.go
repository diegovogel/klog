package auth

import (
	"bytes"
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
	// Cost is the cost a hash was made with.
	Cost(hash string) (int, bool)
}

// ErrNulByte is password_hash's ValueError for a NUL byte in the password.
var ErrNulByte = errors.New("Bcrypt password must not contain null character")

// ErrHashConfig is the hashed cast's refusal of a value that looks like a
// hash but does not fit the hashing config (a bcrypt cost above
// KLOG_BCRYPT_COST).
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

// phpDefaultCost is PHP_PASSWORD_BCRYPT_COST (12 since PHP 8.4): the cost
// password_get_info reports for a "$2y" hash whose cost does not parse.
const phpDefaultCost = 12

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
	if i := bytes.IndexByte(password, 0); i >= 0 {
		password = password[:i]
	}
	if len(password) > bcryptLimit {
		password = password[:bcryptLimit]
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), password) == nil
}

// Cost reads a hash's cost.
func (Bcrypt) Cost(hash string) (int, bool) {
	c, err := bcrypt.Cost([]byte(hash))
	return c, err == nil
}

// phpBcryptInfo is password_get_info for bcrypt: PHP calls a hash bcrypt
// when it is 60 bytes and starts "$2y" (php_password_bcrypt_valid), and
// reads its cost with sscanf("$2y$%ld$"), keeping the default when that
// does not parse.
func phpBcryptInfo(hash string) (cost int, ok bool) {
	if len(hash) != 60 || !strings.HasPrefix(hash, "$2y") {
		return 0, false
	}
	cost = phpDefaultCost
	if hash[3] != '$' {
		return cost, true
	}
	rest := strings.TrimLeft(hash[4:], " \t\n\v\f\r")
	sign := 1
	if rest != "" && (rest[0] == '+' || rest[0] == '-') {
		if rest[0] == '-' {
			sign = -1
		}
		rest = rest[1:]
	}
	n, digits := 0, 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' && n < 1<<20 {
		n = n*10 + int(rest[digits]-'0')
		digits++
	}
	if digits > 0 {
		cost = sign * n
	}
	return cost, true
}

// HashPassword is Hash::make at KLOG_BCRYPT_COST. A NUL byte is
// Laravel's "Bcrypt hashing not supported." (a 500 in a request), which
// unwraps to ErrNulByte.
func (s *Service) HashPassword(pw string) (string, error) {
	h, err := s.hash([]byte(pw))
	if errors.Is(err, ErrNulByte) {
		return "", notSupportedError{err}
	}
	return h, err
}

// castHashed is the users model's 'hashed' cast, which User::create and
// revokeSessions(['password' => ...]) go through: a value that
// password_get_info already calls bcrypt is stored as it is when its cost
// is at most the configured one, and refused when above; anything else is
// hashed.
func (s *Service) castHashed(pw string) (string, error) {
	if cost, ok := phpBcryptInfo(pw); ok {
		if cost > s.o.Cost {
			return "", ErrHashConfig
		}
		return pw, nil
	}
	return s.HashPassword(pw)
}

// CheckPassword is one bcrypt comparison of pw against the user's hash, as
// the login's Hash::check. An empty hash never matches. Laravel's check
// throws on a hash password_get_info does not call bcrypt ($2a$, $2b$, a
// broken value); Go writes only "$2y$" and compares the others as
// password_verify does (D23).
func (s *Service) CheckPassword(u store.User, pw string) bool {
	return s.checkHash(u.Password, pw)
}

// checkHash is Hash::check for any stored bcrypt hash (passwords and
// recovery codes).
func (s *Service) checkHash(hash, pw string) bool {
	if hash == "" {
		return false
	}
	return s.compare(hash, []byte(pw))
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
func (s *Service) spendOneHash(pw string) {
	if s.NeedsRehash(DummyHash) {
		_, _ = s.hash([]byte(dummyPassword))
		return
	}
	s.compare(DummyHash, []byte(pw))
}
