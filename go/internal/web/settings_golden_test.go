package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/validate"
)

type settingsCase struct {
	Name  string          `json:"name"`
	User  string          `json:"user"`
	Path  string          `json:"path"`
	Main  json.RawMessage `json:"main"`
	State struct {
		Success       string                         `json:"success"`
		Error         string                         `json:"error"`
		RecoveryCodes []string                       `json:"recovery_codes"`
		Errors        map[string]map[string][]string `json:"errors"`
		Old           map[string]any                 `json:"old"`
		Setup         bool                           `json:"setup"`
		EnvMaintainer string                         `json:"env_maintainer"`
		Settings      map[string]string              `json:"settings"`
	} `json:"state"`
}

// settingsGoldenUser is one row of the users table the cases were recorded
// against, in the order they were made.
type settingsGoldenUser struct {
	ID          int64                 `json:"id"`
	Kind        string                `json:"kind"`
	Name        string                `json:"name"`
	Email       string                `json:"email"`
	Role        store.UserRole        `json:"role"`
	Method      store.TwoFactorMethod `json:"method"`
	Codes       int                   `json:"codes"`
	Deactivated bool                  `json:"deactivated"`
	Invite      string                `json:"invite"`
}

// The secret of settings_page.php's stand-in for the authenticator add-on.
const goldenTOTPSecret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"

var (
	qrWrapper = regexp.MustCompile(`(?s)<div class="qr-code-wrapper">.*?</div>`)
	// The screenshots section is Go's own (planned difference 2):
	// TestSettings_ScreenshotsSection holds it to its texts.
	screenshotsSection = regexp.MustCompile(`(?s)<section class="settings-section" data-screenshots-section>.*?</section>`)
)

// Planned difference 10 (D114): the maintainer field's hint names the Go
// app's setting.
const (
	phpMaintainerHint = `A <code>MAINTAINER_EMAIL</code> env var is set`
	goMaintainerHint  = `A <code>KLOG_MAINTAINER_EMAIL</code> env var is set`
)

// normalizeSettings makes Blade's and Go's pages comparable: PHP's absolute
// URLs become paths, the QR code and the screenshots section are cut out, white
// space is read as normalizeHTML reads it, and entities become the characters
// they stand for.
func normalizeSettings(s string) string {
	s = strings.ReplaceAll(s, `"http://localhost/`, `"/`)
	s = qrWrapper.ReplaceAllString(s, `<div class="qr-code-wrapper"></div>`)
	s = screenshotsSection.ReplaceAllString(s, `<section data-screenshots-section></section>`)
	return html.UnescapeString(strings.ReplaceAll(normalizeHTML(s), " >", ">"))
}

func mainElement(body string) string {
	from := strings.Index(body, `<main class="layout__main">`)
	to := strings.LastIndex(body, "</main>")
	if from < 0 || to < from {
		return ""
	}
	return body[from:to]
}

// prepareSettings puts a case's state in the client's session, as the request
// before it would have left it.
func prepareSettings(t *testing.T, a *testkit.App, cl *testkit.Client, c settingsCase) {
	t.Helper()
	sess := cl.Session()
	flash := func(key string, v any) {
		if err := sess.Flash(key, v); err != nil {
			t.Fatal(err)
		}
	}
	seal := func(label, plain string) string {
		sealed, err := a.Auth().SealForSession(label, sess.Binding(), []byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	if c.State.Success != "" {
		flash("success", c.State.Success)
	}
	if c.State.Error != "" {
		flash("error", c.State.Error)
	}
	if c.State.RecoveryCodes != nil {
		b, err := json.Marshal(c.State.RecoveryCodes)
		if err != nil {
			t.Fatal(err)
		}
		flash("recovery_codes", seal("session-recovery-codes", string(b)))
	}
	for bag, messages := range c.State.Errors {
		var e validate.Errors
		for key, list := range messages {
			for _, m := range list {
				e.Add(key, m)
			}
		}
		sess.FlashErrors(bag, e)
	}
	if c.State.Old != nil {
		q := url.Values{}
		for k, v := range c.State.Old {
			if list, ok := v.([]any); ok {
				q.Set(k+"[0]", fmt.Sprint(list[0]))
				continue
			}
			q.Set(k, fmt.Sprint(v))
		}
		in, _ := validate.ParseSymfonyQuery(q.Encode(), validate.DefaultLimits)
		sess.FlashInput(in)
	}
	if c.State.Setup {
		if err := sess.Put("totp_authorized_at", a.Clock().Now().Unix()); err != nil {
			t.Fatal(err)
		}
		if err := sess.Put("pending_totp", seal("session-pending-totp", goldenTOTPSecret)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Sessions().Commit(context.Background(), httptest.NewRecorder(), sess, false); err != nil {
		t.Fatal(err)
	}
}

// settingsGoldenApp is an app holding the golden's users, and them by kind.
func settingsGoldenApp(t *testing.T, rows []settingsGoldenUser, env string) (*testkit.App, map[string]store.User) {
	t.Helper()
	a := testkit.New(t, testkit.WithEnv("KLOG_MAINTAINER_EMAIL="+env))
	users := map[string]store.User{}
	for _, row := range rows {
		opts := []testkit.UserOption{testkit.Name(row.Name)}
		if row.Method != "" {
			codes := make([]string, row.Codes)
			for i := range codes {
				codes[i] = fmt.Sprintf("GOLD%d-CODE%d", i, i)
			}
			opts = append(opts, testkit.TwoFactor(row.Method), testkit.RecoveryCodes(codes...))
		}
		if row.Deactivated {
			opts = append(opts, testkit.Deactivated())
		}
		u := a.CreateUser(t, row.Email, row.Role, opts...)
		// The forms' addresses carry the ids.
		if u.ID != row.ID {
			t.Fatalf("%s has id %d, the golden's has %d", row.Kind, u.ID, row.ID)
		}
		switch row.Invite {
		case "pending":
			a.CreateInvite(t, u.ID)
		case "expired":
			a.CreateInvite(t, u.ID, testkit.InviteExpired())
		case "accepted":
			a.CreateInvite(t, u.ID, testkit.InviteAccepted())
		}
		users[row.Kind] = u
	}
	return a, users
}

// putSettings replaces the app_settings rows with the case's.
func putSettings(t *testing.T, a *testkit.App, settings map[string]string) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.ExecContext(tx.Context(), "DELETE FROM app_settings"); err != nil {
			return err
		}
		for k, v := range settings {
			if err := store.SetSetting(tx.Context(), tx, k, store.NewText(v), a.Clock().Now()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestSettings_PageGolden: every case of settings_page.json shows PHP's page.
func TestSettings_PageGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "settings_page.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Data struct {
			Users []settingsGoldenUser `json:"users"`
			Cases []settingsCase       `json:"cases"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Data.Cases) < 31 {
		t.Fatalf("%d cases", len(g.Data.Cases))
	}

	// MAINTAINER_EMAIL is the server's configuration, so each value of it
	// has an app of its own.
	apps := map[string]*testkit.App{}
	users := map[string]map[string]store.User{}
	for _, c := range g.Data.Cases {
		env := c.State.EnvMaintainer
		if apps[env] == nil {
			apps[env], users[env] = settingsGoldenApp(t, g.Data.Users, env)
		}
		t.Run(c.Name, func(t *testing.T) {
			a, u := apps[env], users[env][c.User]
			putSettings(t, a, c.State.Settings)
			cl := a.Client(t)
			cl.ActingAs(u)
			prepareSettings(t, a, cl, c)
			body := cl.Get(c.Path).Status(200).Text()
			token := cl.Session().Token()
			want := goldenText(t, c.Main)
			if admin := u.Role == store.RoleAdmin; screenshotsSection.MatchString(want) != admin ||
				screenshotsSection.MatchString(body) != admin {
				t.Errorf("the screenshots section belongs to an admin's page (%v) on both sides", admin)
			}
			got := normalizeSettings(strings.ReplaceAll(mainElement(body), token, "golden-csrf"))
			if admin := u.Role == store.RoleAdmin; strings.Contains(want, phpMaintainerHint) !=
				(admin && c.State.EnvMaintainer != "") {
				t.Error("PHP's maintainer hint belongs to an admin's page with the variable set")
			}
			want = normalizeSettings(strings.Replace(want, phpMaintainerHint, goMaintainerHint, 1))
			if got != want {
				i := 0
				for i < len(got) && i < len(want) && got[i] == want[i] {
					i++
				}
				from := max(i-160, 0)
				t.Errorf("the page differs at %d:\ngot  %q\nwant %q", i,
					got[from:min(i+160, len(got))], want[from:min(i+160, len(want))])
			}
		})
	}
}
