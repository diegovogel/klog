package session

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/diegovogel/klog/internal/validate"
)

// Session keys, as Laravel names them.
const (
	keyErrors      = "errors"        // ViewErrorBag (withErrors)
	keyOldInput    = "_old_input"    // Store::flashInput
	keyPreviousURL = "_previous.url" // Store::setPreviousUrl
	keyIntendedURL = "url.intended"  // Redirector::guest, intended()
)

// Session is one request's view of a session row.
type Session struct {
	UserID      int64 // 0 for a guest
	AuthEpoch   int64
	TwoFactorOK bool
	CreatedAt   time.Time
	LastSeenAt  time.Time

	id     string // the cookie value
	hash   []byte // its SHA-256, the row key
	token  string
	data   data
	loaded bool // a row exists: loaded, inserted by Login or saved by Commit
}

// ID is the cookie value, for test clients that sign a session in
// directly.
func (s *Session) ID() string { return s.id }

// Binding names the session, to tie a sealed value to it: the CSRF token.
// Migrate keeps it, so the value opens under the new ID too; Login and
// Invalidate, which start another session, replace it.
func (s *Session) Binding() string { return s.token }

// Token is the CSRF token: 40 characters from [A-Za-z0-9].
func (s *Session) Token() string { return s.token }

// Get is Store::get: any attribute, flashed ones included.
func (s *Session) Get(key string) (json.RawMessage, bool) {
	v, ok := s.data.Attrs[key]
	return v, ok
}

// Put is Store::put.
func (s *Session) Put(key string, v any) error { return s.data.put(key, v) }

// Pull is Store::pull: Get, then Forget.
func (s *Session) Pull(key string) (json.RawMessage, bool) {
	v, ok := s.data.Attrs[key]
	delete(s.data.Attrs, key)
	return v, ok
}

// Forget is Store::forget.
func (s *Session) Forget(key string) { delete(s.data.Attrs, key) }

// Flash is Store::flash: the value is readable on the next request (and,
// through Get, in this one).
func (s *Session) Flash(key string, v any) error {
	if err := s.data.put(key, v); err != nil {
		return err
	}
	s.data.FlashNew = addUnique(s.data.FlashNew, key)
	s.data.FlashOld = remove(s.data.FlashOld, key)
	return nil
}

// Now is Store::now: a flash for this request only.
func (s *Session) Now(key string, v any) error {
	if err := s.data.put(key, v); err != nil {
		return err
	}
	s.data.FlashOld = addUnique(s.data.FlashOld, key)
	return nil
}

// Flashed is a value the previous request flashed (or Now set in this
// one): session('status') on the page a redirect lands on.
func (s *Session) Flashed(key string) (json.RawMessage, bool) {
	if !slices.Contains(s.data.FlashOld, key) {
		return nil, false
	}
	return s.Get(key)
}

// Reflash is Store::reflash: keep all of the previous request's flash for
// one more request.
func (s *Session) Reflash() {
	s.data.FlashNew = addUnique(s.data.FlashNew, s.data.FlashOld...)
	s.data.FlashOld = nil
}

// Keep is Store::keep: keep these flashed keys for one more request.
func (s *Session) Keep(keys ...string) {
	s.data.FlashNew = addUnique(s.data.FlashNew, keys...)
	s.data.FlashOld = remove(s.data.FlashOld, keys...)
}

// bag is one named error bag of the stored ViewErrorBag.
type bag struct {
	Bag    string          `json:"bag"`
	Errors validate.Errors `json:"errors"`
}

func (s *Session) bags() []bag {
	raw, ok := s.data.Attrs[keyErrors]
	if !ok {
		return nil
	}
	var bags []bag
	if err := json.Unmarshal(raw, &bags); err != nil {
		return nil
	}
	return bags
}

// FlashErrors is RedirectResponse::withErrors: the bag is put into the
// session's ViewErrorBag, replacing a bag of the same name and keeping the
// others (those of the previous request included), and the whole bag is
// flashed.
func (s *Session) FlashErrors(name string, e validate.Errors) {
	bags := s.bags()
	i := slices.IndexFunc(bags, func(b bag) bool { return b.Bag == name })
	if i < 0 {
		bags = append(bags, bag{Bag: name, Errors: e})
	} else {
		bags[i].Errors = e
	}
	must(s.Flash(keyErrors, bags))
}

// Errors is the named bag of the session's ViewErrorBag, empty when there
// is none (ShareErrorsFromSession).
func (s *Session) Errors(name string) validate.Errors {
	for _, b := range s.bags() {
		if b.Bag == name {
			return b.Errors
		}
	}
	return validate.Errors{}
}

// FlashInput is Store::flashInput. The caller leaves out the fields
// Laravel's dontFlash names.
func (s *Session) FlashInput(in validate.Input) {
	must(s.Flash(keyOldInput, in))
}

// OldInput is the flashed input (Store::getOldInput), empty when there is
// none.
func (s *Session) OldInput() validate.Input {
	var in validate.Input
	if raw, ok := s.data.Attrs[keyOldInput]; ok {
		if err := json.Unmarshal(raw, &in); err != nil {
			return validate.Input{}
		}
	}
	return in
}

// Str is an attribute that is a string, "" when there is none.
func (s *Session) Str(key string) string {
	var v string
	if raw, ok := s.data.Attrs[key]; ok {
		_ = json.Unmarshal(raw, &v)
	}
	return v
}

func (s *Session) putStr(key, v string) { must(s.data.put(key, v)) }

// must panics on an encoding error of a value that always encodes (a
// string, validate.Errors, validate.Input).
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// PreviousURL is Store::previousUrl, "" when unset.
func (s *Session) PreviousURL() string { return s.Str(keyPreviousURL) }

// SetPreviousURL is Store::setPreviousUrl.
func (s *Session) SetPreviousURL(u string) { s.putStr(keyPreviousURL, u) }

// IntendedURL is the URL a guest asked for before the login redirect.
func (s *Session) IntendedURL() string { return s.Str(keyIntendedURL) }

// SetIntendedURL is Redirector::setIntendedUrl.
func (s *Session) SetIntendedURL(u string) { s.putStr(keyIntendedURL, u) }

// PullIntendedURL reads and forgets the intended URL, as
// Redirector::intended pulls it.
func (s *Session) PullIntendedURL() string {
	u := s.Str(keyIntendedURL)
	s.Forget(keyIntendedURL)
	return u
}
