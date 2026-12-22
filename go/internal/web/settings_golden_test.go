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
	} `json:"state"`
}

// The secret of settings_page.php's stand-in for the authenticator add-on.
const goldenTOTPSecret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"

var qrWrapper = regexp.MustCompile(`(?s)<div class="qr-code-wrapper">.*?</div>`)

// normalizeSettings makes Blade's and Go's pages comparable: PHP's absolute
// URLs become paths, the QR code is cut out (each app draws its own), white
// space is read as normalizeHTML reads it, and entities become the characters
// they stand for.
func normalizeSettings(s string) string {
	s = strings.ReplaceAll(s, `"http://localhost/`, `"/`)
	s = qrWrapper.ReplaceAllString(s, `<div class="qr-code-wrapper"></div>`)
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

// TestSettings_PageGolden: every case of settings_page.json shows PHP's page.
func TestSettings_PageGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "settings_page.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Data struct {
			Cases []settingsCase `json:"cases"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Data.Cases) < 16 {
		t.Fatalf("%d cases", len(g.Data.Cases))
	}

	a := testkit.New(t)
	users := map[string]store.User{}
	for kind, u := range map[string]struct {
		method store.TwoFactorMethod
		codes  int
	}{"off": {}, "email": {store.TwoFactorEmail, 8}, "one-code": {store.TwoFactorEmail, 1}, "authenticator": {store.TwoFactorAuthenticator, 2}} {
		opts := []testkit.UserOption{testkit.Name("Golden " + kind)}
		if u.method != "" {
			codes := make([]string, u.codes)
			for i := range codes {
				codes[i] = fmt.Sprintf("GOLD%d-CODE%d", i, i)
			}
			opts = append(opts, testkit.TwoFactor(u.method), testkit.RecoveryCodes(codes...))
		}
		users[kind] = a.CreateUser(t, kind+"@example.test", store.RoleMember, opts...)
	}

	for _, c := range g.Data.Cases {
		t.Run(c.Name, func(t *testing.T) {
			cl := a.Client(t)
			cl.ActingAs(users[c.User])
			prepareSettings(t, a, cl, c)
			body := cl.Get(c.Path).Status(200).Text()
			token := cl.Session().Token()
			got := normalizeSettings(strings.ReplaceAll(mainElement(body), token, "golden-csrf"))
			want := normalizeSettings(goldenText(t, c.Main))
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
