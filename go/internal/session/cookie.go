package session

import (
	"net/http"
	"time"
)

// cookie is StartSession::addCookieToResponse with config/session.php:
// path /, HttpOnly, SameSite Lax, an expiry one lifetime ahead (Symfony
// sends it as Expires and Max-Age).
func (s *Store) cookie(value string, now time.Time, https bool) *http.Cookie {
	return s.newCookie(CookieName, value, s.o.Lifetime, now, https)
}

// NewCookie is any other cookie the app sets (klog_remember,
// two_factor_remember): Laravel's CookieJar takes its defaults from
// config/session.php, so it has the session cookie's attributes. Path /,
// HttpOnly, SameSite Lax, no Domain, Secure by KLOG_SESSION_SECURE_COOKIE,
// and an expiry maxAge ahead, sent as Expires and Max-Age. A maxAge of 0
// is a cookie that lasts until the browser closes, with neither, as
// CookieJar::make writes for 0 minutes (two_factor_remember when the
// remember days read as 0).
func (s *Store) NewCookie(name, value string, maxAge time.Duration, https bool) *http.Cookie {
	return s.newCookie(name, value, maxAge, s.o.Now(), https)
}

func (s *Store) newCookie(name, value string, maxAge time.Duration, now time.Time, https bool) *http.Cookie {
	c := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		Secure:   s.secure(https),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	if maxAge != 0 {
		c.Expires, c.MaxAge = now.Add(maxAge).UTC(), int(maxAge/time.Second)
	}
	return c
}

// forgottenAge is how far in the past Symfony dates a cleared cookie's
// Expires: one year and one second (Cookie::__toString).
const forgottenAge = 31536001 * time.Second

// ForgetCookie is cookie()->forget(name): the attributes NewCookie gives,
// the value "deleted", an Expires in the past and Max-Age=0, as Symfony
// writes a cookie whose value is empty.
func (s *Store) ForgetCookie(name string, https bool) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    "deleted",
		Path:     "/",
		Expires:  s.o.Now().Add(-forgottenAge).UTC(),
		MaxAge:   -1, // net/http writes Max-Age=0
		Secure:   s.secure(https),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// secure is the Secure attribute for a response to a request that was
// (https) or was not HTTPS.
func (s *Store) secure(https bool) bool {
	switch s.o.Secure {
	case SecureAlways:
		return true
	case SecureNever:
		return false
	}
	return https
}
