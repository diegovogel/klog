package parity

import (
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// tests/Feature/ExampleTest.php: "the application redirects guests to login".
func TestFoundation_GuestOnHomeRedirectsToLogin(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c := app.NewClient(t)

	wantRedirect(t, c.Get("/"), "/login")
	for _, path := range []string{"/search", "/settings", "/memories/create"} {
		wantRedirect(t, c.Get(path), "/login")
	}
	login := c.Get("/login")
	wantStatus(t, login, 200)
	wantText(t, login, "Log in")
}

// SecurityHeaders is global middleware: pages, redirects and the 404 page
// all carry the same four headers.
func TestFoundation_SecurityHeaders(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c := app.NewClient(t)

	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
		"Permissions-Policy":     "camera=(self), microphone=(self), geolocation=()",
	}
	for path, status := range map[string]int{"/login": 200, "/": 302, "/no-such-page": 404} {
		r := c.Get(path)
		wantStatus(t, r, status)
		for name, value := range want {
			if got := r.Header.Get(name); got != value {
				t.Errorf("GET %s: %s = %q, want %q", path, name, got, value)
			}
		}
	}
}
