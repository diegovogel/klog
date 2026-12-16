package web

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/validate"
)

// The view models (CONTRACTS part 4). Templates reference only these
// fields and methods. Trusted HTML is only ever sanitize.HTML.

// Page is what every page model embeds.
type Page struct {
	AppName, Title, Locale, CSRF string
	Assets                       AssetLinks
	Demo                         DemoView
	Flash                        FlashView
	Errors                       ErrorsView
	Old                          OldView
}

// AssetLinks gives the versioned address of an asset.
type AssetLinks interface{ URL(path string) string }

// DemoView is the demo banner's state.
type DemoView struct{ On bool }

// FlashView holds the flashed messages the layouts show.
type FlashView struct{ Status, Success, Error string }

// ErrorsView is the default error bag ($errors in Blade).
type ErrorsView struct{ e validate.Errors }

// Has is MessageBag::has: whether First finds a message.
func (v ErrorsView) Has(key string) bool { return v.First(key) != "" }

// First is MessageBag::first: the first message under key, or, when key
// is no key of the bag and holds a "*", the first message of the first key
// it matches (Str::is), keys in the order they were added. @error('tags.*')
// prints it.
func (v ErrorsView) First(key string) string {
	if !strings.Contains(key, "*") || v.e.Has(key) {
		return v.e.First(key)
	}
	for _, k := range v.e.Keys() {
		if strIs(key, k) {
			return v.e.First(k)
		}
	}
	return ""
}

func (v ErrorsView) Any() bool { return !v.e.Empty() }

// strIs is Str::is for one pattern: value matches when each "*" of the
// pattern stands for any run of bytes, newlines included. Its regex has
// the /u flag, so a value that is not valid UTF-8 matches no wildcard.
func strIs(pattern, value string) bool {
	if pattern == "*" || pattern == value {
		return true
	}
	if !utf8.ValidString(value) {
		return false
	}
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return false
	}
	if !strings.HasPrefix(value, parts[0]) {
		return false
	}
	value = value[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(value, p)
		if i < 0 {
			return false
		}
		value = value[i+len(p):]
	}
	return len(value) >= len(last) && strings.HasSuffix(value, last)
}

// OldView is the flashed old input (old() in Blade).
type OldView struct{ in validate.Input }

// Get is old($key) printed: "" for null, "1" for true, "" for false.
func (v OldView) Get(key string) string {
	val, ok := v.in.Get(key)
	if !ok {
		return ""
	}
	return scalarString(val)
}

// Truthy is old($key) in a PHP condition: a non-empty array is true, as
// are strings other than "" and "0".
func (v OldView) Truthy(key string) bool {
	val, ok := v.in.Get(key)
	return ok && phpTruthy(val)
}

// String is old($key) when it is a string, else "": the login form's
// is_string() guard, so a number or boolean from a JSON body prints nothing.
func (v OldView) String(key string) string {
	val, ok := v.in.Get(key)
	if !ok || val.Kind != validate.KindString {
		return ""
	}
	return val.Str
}

func (v OldView) Has(key string) bool {
	_, ok := v.in.Get(key)
	return ok
}

func scalarString(v validate.Value) string {
	switch v.Kind {
	case validate.KindString, validate.KindNumber:
		return v.Str
	case validate.KindBool:
		if v.Bool {
			return "1"
		}
	}
	return ""
}

// LoginPage is auth/login.
type LoginPage struct {
	Page
	DemoLoginAvailable      bool
	DemoEmail, DemoPassword string
}

// ChallengePage is auth/two-factor-challenge. Email is the email method
// (the code was mailed, and the page offers a resend); otherwise the code
// comes from an authenticator app. RememberDays is the remembered-device
// duration the checkbox names.
type ChallengePage struct {
	Page
	Email        bool
	RememberDays int
}

// AcceptInvitePage is auth/accept-invite: the invite's token, and its
// user's email and name (the name field's default).
type AcceptInvitePage struct {
	Page
	Token, Email, Name string
}

// OfflinePage is offline.
type OfflinePage struct{ Page }

// ErrorPage is an error view: errors/<status> or errors/fallback (Title is
// the status text there). Message is the exception message.
type ErrorPage struct {
	Code           int
	Title, Message string
}

// HealthPage is health-up.
type HealthPage struct {
	AppName    string
	Exception  bool
	RenderedMs int64
}

// page builds the Page of a request with a session: the CSRF token, the
// flashed messages, the default error bag and the old input.
func (s *Server) page(rq *Request, title string) Page {
	p := Page{
		AppName: s.d.Config.AppName,
		Title:   title,
		Locale:  "en",
		Assets:  s.manifest,
		Demo:    DemoView{On: s.d.Demo.On()},
	}
	if sess := rq.Session; sess != nil {
		p.CSRF = sess.Token()
		p.Flash = FlashView{Status: flashString(rq, "status"), Success: flashString(rq, "success"), Error: flashString(rq, "error")}
		p.Errors = ErrorsView{e: sess.Errors("default")}
		p.Old = OldView{in: sess.OldInput()}
	}
	return p
}

// flashString is session($key) for a flashed message, printed as Blade
// prints a scalar.
func flashString(rq *Request, key string) string {
	raw, ok := rq.Session.Get(key)
	if !ok {
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "1"
		}
	}
	return ""
}
