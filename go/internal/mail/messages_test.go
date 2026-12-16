package mail

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

type goldenAddress struct {
	Address string `json:"address"`
	Name    string `json:"name"`
}

type goldenMail struct {
	To      []goldenAddress `json:"to"`
	CC      []goldenAddress `json:"cc"`
	BCC     []goldenAddress `json:"bcc"`
	Subject string          `json:"subject"`
	HTML    gstr            `json:"html"`
	HasText bool            `json:"has_text"`
}

type goldenMails struct {
	TwoFactorCode []struct {
		Name string `json:"name"`
		Code string `json:"code"`
		goldenMail
	} `json:"two_factor_code"`
	UserInvited []struct {
		Case      string `json:"case"`
		Now       string `json:"now"`
		Name      string `json:"name"`
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
		goldenMail
	} `json:"user_invited"`
}

// goldenSite is the site mail.php renders with: APP_NAME Klog, APP_URL
// http://localhost.
func goldenSite(t *testing.T) Site {
	t.Helper()
	u, err := url.Parse("http://localhost")
	if err != nil {
		t.Fatal(err)
	}
	return Site{AppName: "Klog", URL: u, From: Address{Name: "Klog", Email: "klog@example.com"}}
}

// canonicalHTML folds the spellings of the two characters PHP's
// htmlspecialchars and html/template escape differently: an apostrophe
// (&#039; and &#39;) and a double quote (&quot; and &#34;).
func canonicalHTML(s string) string {
	return strings.NewReplacer("&#039;", "&#39;", "&apos;", "&#39;", "&quot;", "&#34;").Replace(s)
}

// checkEnvelope compares the parts of a message PHP's golden records
// besides the body: one recipient, no copies, the subject, HTML only.
func checkEnvelope(t *testing.T, m Message, g goldenMail) {
	t.Helper()
	if len(g.To) != 1 || len(g.CC) != 0 || len(g.BCC) != 0 || g.HasText {
		t.Fatalf("golden is not one HTML mail to one recipient: %+v", g)
	}
	if got := (goldenAddress{Address: m.To.Email, Name: m.To.Name}); got != g.To[0] {
		t.Errorf("to = %+v, want %+v", got, g.To[0])
	}
	if m.Subject != g.Subject {
		t.Errorf("subject = %q, want %q", m.Subject, g.Subject)
	}
	if canonicalHTML(m.HTML) != canonicalHTML(g.HTML.s) {
		t.Errorf("html differs\n got: %q\nwant: %q", m.HTML, g.HTML.s)
	}
}

func TestMail_TwoFactorCodeMatchesPHP(t *testing.T) {
	var g goldenMails
	loadGolden(t, "mail.json", &g)
	if len(g.TwoFactorCode) == 0 {
		t.Fatal("no two_factor_code cases")
	}
	for _, c := range g.TwoFactorCode {
		t.Run(c.Name, func(t *testing.T) {
			m, err := TwoFactorCode(goldenSite(t), Address{Name: c.Name, Email: c.To[0].Address}, c.Code, 10)
			if err != nil {
				t.Fatal(err)
			}
			checkEnvelope(t, m, c.goldenMail)
		})
	}
}

func TestMail_UserInvitedMatchesPHP(t *testing.T) {
	var g goldenMails
	loadGolden(t, "mail.json", &g)
	if len(g.UserInvited) == 0 {
		t.Fatal("no user_invited cases")
	}
	for _, c := range g.UserInvited {
		t.Run(c.Case, func(t *testing.T) {
			now, err := time.Parse("2006-01-02 15:04:05.000000", c.Now)
			if err != nil {
				t.Fatal(err)
			}
			expires, err := time.Parse(time.DateTime, c.ExpiresAt)
			if err != nil {
				t.Fatal(err)
			}
			m, err := UserInvited(goldenSite(t), c.To[0].Address, c.Name, "http://localhost/invites/"+c.Token, expires, now)
			if err != nil {
				t.Fatal(err)
			}
			checkEnvelope(t, m, c.goldenMail)
		})
	}
}

// TestMail_Recipients: the code mail goes to the user's name and address
// (Mail::to($user)), the invite to the bare address (Mail::to($user->email)),
// and both carry the site's sender.
func TestMail_Recipients(t *testing.T) {
	site := goldenSite(t)
	code, err := TwoFactorCode(site, Address{Name: "Ada", Email: "ada@example.com"}, "012345", 10)
	if err != nil {
		t.Fatal(err)
	}
	if code.To != (Address{Name: "Ada", Email: "ada@example.com"}) || code.From != site.From {
		t.Errorf("code mail: to %+v from %+v", code.To, code.From)
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	invite, err := UserInvited(site, "grace@example.com", "Grace", "http://localhost/invites/x", now.Add(48*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if invite.To != (Address{Email: "grace@example.com"}) || invite.From != site.From {
		t.Errorf("invite mail: to %+v from %+v", invite.To, invite.From)
	}
}

// TestMail_EscapesEveryField: a value with markup prints as text in each
// field of both messages, and a script URL never reaches an href.
func TestMail_EscapesEveryField(t *testing.T) {
	site := goldenSite(t)
	site.AppName = `<i>App</i>`
	evil := `<script>x</script>`
	code, err := TwoFactorCode(site, Address{Email: "a@example.com"}, evil, 10)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	invite, err := UserInvited(site, "a@example.com", evil, "javascript:alert(1)", now, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []Message{code, invite} {
		if strings.Contains(m.HTML, "<script>") || strings.Contains(m.HTML, "<i>") || strings.Contains(m.HTML, `href="javascript:`) {
			t.Errorf("unescaped value in %q", m.HTML)
		}
	}
}
