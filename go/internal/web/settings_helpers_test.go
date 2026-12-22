package web_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// What the settings tests share. Each user's password is "password", as the
// factory's; ActingAs is actingAs with two_factor_confirmed.

const (
	settingsPage  = "/settings"
	setupPage     = "/settings/two-factor/authenticator/setup"
	enablePath    = "/settings/two-factor/enable"
	disablePath   = "/settings/two-factor/disable"
	codesPath     = "/settings/two-factor/recovery-codes"
	confirmPath   = "/settings/two-factor/authenticator/confirm"
	accountPath   = "/settings/account"
	passwordPath  = "/settings/password"
	logOutPath    = "/settings/log-out-other-devices"
	testTOTPKey   = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	savedCodesBox = "Save your recovery codes"
)

// settingsClient is a member and a client signed in as them.
func settingsClient(t *testing.T, a *testkit.App, opts ...testkit.UserOption) (store.User, *testkit.Client) {
	t.Helper()
	u := a.CreateUser(t, "sam@example.test", store.RoleMember, opts...)
	cl := a.Client(t)
	cl.ActingAs(u)
	return u, cl
}

func passwordForm(current, password string) url.Values {
	return url.Values{"current_password": {current}, "password": {password}, "password_confirmation": {password}}
}

// flashed is session($key) for the next request.
func flashed(t *testing.T, cl *testkit.Client, key string) string {
	t.Helper()
	raw, ok := cl.Session().Get(key)
	var v string
	if ok && json.Unmarshal(raw, &v) != nil {
		t.Fatalf("%s is not a string: %s", key, raw)
	}
	return v
}

var (
	recoveryBox = regexp.MustCompile(`(?s)<pre class="recovery-codes">(.*?)</pre>`)
	manualKey   = regexp.MustCompile(`<pre class="manual-key">([A-Z2-7]+)</pre>`)
)

// shownCodes are the recovery codes a page shows.
func shownCodes(t *testing.T, a *testkit.App, body string) []string {
	t.Helper()
	m := recoveryBox.FindStringSubmatch(body)
	if m == nil {
		return nil
	}
	codes := strings.Fields(m[1])
	a.Sensitive(codes...)
	return codes
}

// shownKey is the secret the setup page shows for typing in.
func shownKey(t *testing.T, a *testkit.App, body string) string {
	t.Helper()
	m := manualKey.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no key on the page:\n%s", body)
	}
	a.Sensitive(m[1])
	return m[1]
}

// openSetup puts the session as the password step leaves it, with secret
// as the one the setup page showed ("" for none).
func openSetup(t *testing.T, a *testkit.App, cl *testkit.Client, secret string) {
	t.Helper()
	sess := cl.Session()
	if err := sess.Put("totp_authorized_at", a.Clock().Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if secret != "" {
		sealed, err := a.Auth().SealForSession("session-pending-totp", sess.Binding(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		if err := sess.Put("pending_totp", sealed); err != nil {
			t.Fatal(err)
		}
	}
	commitSession(t, a, sess)
}

func commitSession(t *testing.T, a *testkit.App, sess *session.Session) {
	t.Helper()
	if err := a.Sessions().Commit(context.Background(), httptest.NewRecorder(), sess, false); err != nil {
		t.Fatal(err)
	}
}
