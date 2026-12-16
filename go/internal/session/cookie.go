package session

import (
	"net/http"
	"time"
)

// cookie is StartSession::addCookieToResponse with config/session.php:
// path /, HttpOnly, SameSite Lax, an expiry one lifetime ahead (Symfony
// sends it as Expires and Max-Age).
func (s *Store) cookie(value string, now time.Time, https bool) *http.Cookie {
	secure := https
	switch s.o.Secure {
	case SecureAlways:
		secure = true
	case SecureNever:
		secure = false
	}
	return &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		Expires:  now.Add(s.o.Lifetime).UTC(),
		MaxAge:   int(s.o.Lifetime / time.Second),
		Secure:   secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}
