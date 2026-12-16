package mail

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"time"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

// pages are the messages, each parsed with the layout (PHP's two mail
// views are whole documents with the same head and footer; the layout holds
// those, each page the body between them).
var pages = func() map[string]*template.Template {
	layout := template.Must(template.ParseFS(templateFS, "templates/layout.tmpl"))
	out := map[string]*template.Template{}
	for _, name := range []string{"two-factor-code", "user-invited"} {
		set := template.Must(layout.Clone())
		out[name] = template.Must(set.ParseFS(templateFS, "templates/"+name+".tmpl"))
	}
	return out
}()

func render(name string, data any) (string, error) {
	var b bytes.Buffer
	if err := pages[name].ExecuteTemplate(&b, "layout", data); err != nil {
		return "", fmt.Errorf("mail: rendering %s: %w", name, err)
	}
	return b.String(), nil
}

// siteURL is KLOG_URL as the footer prints it (config('app.url')).
func (s Site) siteURL() string {
	if s.URL == nil {
		return ""
	}
	return s.URL.String()
}

// TwoFactorCode is TwoFactorCodeMail: the 6-digit code, sent to the user's
// name and address (Mail::to($user)). The subject separates the app name
// with U+2014, as PHP's.
func TwoFactorCode(site Site, to Address, code string, ttlMinutes int) (Message, error) {
	html, err := render("two-factor-code", struct {
		AppName, URL, Code string
		Minutes            int
	}{site.AppName, site.siteURL(), code, ttlMinutes})
	if err != nil {
		return Message{}, err
	}
	return Message{From: site.From, To: to, Subject: site.AppName + " \u2014 Your verification code", HTML: html}, nil
}

// UserInvited is the UserInvited mailable, sent to the bare address
// (Mail::to($user->email)). name is the invitee's name, acceptURL the
// absolute /invites/{token} link, and the expiry prints as Carbon's
// diffForHumans from now and toDayDateTimeString.
func UserInvited(site Site, to string, name, acceptURL string, expiresAt, now time.Time) (Message, error) {
	html, err := render("user-invited", struct {
		AppName, URL, Name, AcceptURL, ExpiresIn, ExpiresAt string
	}{site.AppName, site.siteURL(), name, acceptURL, DiffForHumans(expiresAt, now), DayDateTime(expiresAt)})
	if err != nil {
		return Message{}, err
	}
	return Message{From: site.From, To: Address{Email: to}, Subject: "You've been invited to " + site.AppName, HTML: html}, nil
}
