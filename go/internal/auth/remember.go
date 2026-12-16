package auth

import (
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// RememberCookie is the remember-me cookie (architecture 5.1). Its value
// is "<user id>|<base64url HMAC-SHA256(k_remember, id, remember_token,
// password hash)>": a new password or a cycled token voids it, and neither
// is ever sent to the browser.
const RememberCookie = "klog_remember"

// RememberMaxAge is Laravel's recaller lifetime, 576000 minutes.
const RememberMaxAge = 400 * 24 * time.Hour

// DeviceCookie is the remembered-device cookie of two-factor: a random
// token whose sha256 hex is a two_factor_remembered_devices row. The
// challenge sets it, and logout, the user-active kick and the password
// change forget it, so the name lives here rather than in one of them.
const DeviceCookie = "two_factor_remember"

// macSize is the length of an HMAC-SHA256.
const macSize = 32

// RememberValue is the cookie value for u under the current key. u must be
// the row as stored after the login's Write (its remember_token and
// password hash).
func (s *Service) RememberValue(u store.User) string {
	mac := rememberMAC(s.o.RememberKeys[0], u)
	return strconv.FormatInt(u.ID, 10) + "|" + base64.RawURLEncoding.EncodeToString(mac)
}

func rememberMAC(key []byte, u store.User) []byte {
	return secret.MAC(key, strconv.FormatInt(u.ID, 10), u.RememberToken.V, u.Password)
}

// ParseRemember checks the cookie's syntax only. It accepts exactly the
// values RememberValue can write: a positive id in canonical decimal, one
// "|", and an unpadded base64url MAC of 32 bytes in canonical form.
func (s *Service) ParseRemember(v string) (userID int64, mac []byte, ok bool) {
	idPart, macPart, found := strings.Cut(v, "|")
	if !found {
		return 0, nil, false
	}
	id, err := strconv.ParseInt(idPart, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != idPart {
		return 0, nil, false
	}
	mac, err = base64.RawURLEncoding.Strict().DecodeString(macPart)
	// The decoder skips CR and LF even when strict, so the value must also
	// be what encoding the MAC gives back.
	if err != nil || len(mac) != macSize || base64.RawURLEncoding.EncodeToString(mac) != macPart {
		return 0, nil, false
	}
	return id, mac, true
}

// RememberMatches checks a parsed cookie's MAC against u under each
// configured key. A user whose stored remember_token is empty is refused
// before anything is computed, as EloquentUserProvider::retrieveByToken
// does (PHP's truthiness: NULL, "" and "0"). previousKey reports a match
// under an older secret, so the caller re-issues the cookie under the
// current one.
func (s *Service) RememberMatches(u store.User, mac []byte) (ok, previousKey bool) {
	if tokenEmpty(u.RememberToken) {
		return false, false
	}
	for i, key := range s.o.RememberKeys {
		if secret.MACEqual(rememberMAC(key, u), mac) {
			return true, i > 0
		}
	}
	return false, false
}

// tokenEmpty is PHP's empty() on a remember_token: NULL, "" or "0".
func tokenEmpty(t store.Text) bool {
	return !t.Valid || t.V == "" || t.V == "0"
}
