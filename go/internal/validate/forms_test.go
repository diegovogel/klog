package validate

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The app's forms as validation.php runs them, rebuilt from this package's
// rules. The web package defines the real ones; this copy checks the rules
// themselves against PHP over the same submissions.

// The golden's database: users 1 (signed in) and 2, children 1, 2 and the
// soft-deleted 3, tags 1 and the soft-deleted 2.
func idIn(ids ...int64) func(Value) bool {
	return func(v Value) bool {
		// SQLite compares the INTEGER column with the bound text after
		// numeric affinity, so "+2" finds row 2.
		n, err := strconv.ParseInt(phpString(v), 10, 64)
		return err == nil && slicesContains(ids, n)
	}
}

func slicesContains(ids []int64, n int64) bool {
	for _, id := range ids {
		if id == n {
			return true
		}
	}
	return false
}

func emailFree(taken ...string) func(Value) bool {
	return func(v Value) bool {
		for _, t := range taken {
			if strings.EqualFold(phpString(v), t) {
				return false
			}
		}
		return true
	}
}

func alicePassword(v Value) bool { return v.Kind == KindString && v.Str == "correct-horse" }

var (
	mimeValues    = []string{"image/jpeg", "image/png", "image/gif", "image/webp", "image/heic", "image/heif", "image/avif", "video/quicktime", "video/mp4", "video/webm", "audio/mpeg", "audio/wav", "audio/mp4", "audio/webm"}
	mimeAccepted  = append(append([]string{}, mimeValues...), "audio/x-m4a", "audio/m4a", "audio/x-wav", "audio/wave", "audio/vnd.wave", "audio/mp3", "image/jpg")
	goldenClock   = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	passwordRules = func(v *Validator) { v.Field("password", Bail, Required, String, CurrentPassword(alicePassword)) }
)

type form struct {
	build func(v *Validator, in Input)
	after func(in Input, errs *Errors)
}

var forms = map[string]form{
	"login": {build: func(v *Validator, _ Input) {
		v.Field("email", Required, String, Email)
		v.Field("password", Required, String)
		v.Field("remember", Sometimes)
	}},
	"invites.accept": {build: func(v *Validator, _ Input) {
		v.Field("name", Required, String, Max(255))
		v.Field("password", Required, Confirmed, Password(8))
	}},
	"two-factor.verify": {build: func(v *Validator, _ Input) {
		v.Field("code", Required, String)
		v.Field("recovery", Sometimes, Boolean)
		v.Field("remember", Sometimes, Boolean)
	}},
	"url-check": {build: func(v *Validator, _ Input) {
		v.Field("url", Required, URL("http", "https"), Max(2048))
	}},
	"uploads.init": {build: func(v *Validator, _ Input) {
		v.Field("original_filename", Required, String, Max(255))
		v.Field("mime_type", Required, String, In(mimeValues...))
		v.Field("total_size", Required, Integer, Min(1), Max(524288000))
		v.Field("total_chunks", Required, Integer, Min(1), Max(500))
		v.Messages(map[string]string{
			"mime_type.in":   "The file type is not supported.",
			"total_size.max": "Each file must be 500 MB or smaller.",
		})
	}},
	"uploads.chunk": {build: func(v *Validator, _ Input) {
		v.Field("chunk", Required, File, Max(2048))
		v.Field("chunk_index", Required, Integer, Min(0), Max(2))
	}},
	"search":      {build: searchForm},
	"search json": {build: searchForm},
	"memories.store": {
		build: func(v *Validator, _ Input) {
			v.Field("title", Nullable, String, Max(255))
			v.Field("memory_date", Bail, Required, DateFormat("Y-m-d"), BeforeOrEqual("today"))
			v.Field("content", Nullable, String, Max(65535))
			v.Field("clippings", Nullable, Array)
			v.Field("clippings.*", Required, URL("http", "https"), Max(2048))
			v.Field("media", Nullable, Array, Max(20))
			v.Field("media.*", File, MimeTypes(mimeAccepted...), Max(102400))
			v.Field("uploads", Nullable, Array, Max(20))
			v.Field("uploads.*", Required, UUID)
			v.Field("children", Nullable, Array)
			v.Field("children.*", Required, Integer, Exists(idIn(1, 2, 3)))
			v.Field("new_children", Nullable, Array)
			v.Field("new_children.*", Required, String, Max(100))
			v.Field("tags", Nullable, Array)
			v.Field("tags.*", Required, Integer, Exists(idIn(1)))
			v.Field("new_tags", Nullable, Array)
			v.Field("new_tags.*", Required, String, Max(100))
			v.Messages(map[string]string{
				"clippings.*.required": "Each clipping must have a URL.",
				"clippings.*.url":      "Each clipping must be a valid URL.",
				"clippings.*.max":      "Each URL must be 2048 characters or fewer.",
				"media.max":            "You may upload a maximum of 20 files.",
				"media.*.mimetypes":    "Each file must be a supported image, video, or audio format.",
				"media.*.max":          "Each file must be 100 MB or smaller.",
			})
		},
		// PHP counts count($this->file('media')) and
		// count($this->input('uploads')), each only when it is an array:
		// the entries of media that hold a file, and the entries of
		// uploads that hold anything but files.
		after: func(in Input, errs *Errors) {
			count := 0
			if v, ok := in.Get("media"); ok && v.Kind == KindMap {
				for _, e := range v.Map.Entries() {
					if holdsFile(e.Value) {
						count++
					}
				}
			}
			if v, ok := in.Get("uploads"); ok && v.Kind == KindMap {
				for _, e := range v.Map.Entries() {
					if !onlyFiles(e.Value) {
						count++
					}
				}
			}
			if count > 20 {
				errs.Add("media", "You may upload a maximum of 20 files.")
			}
		},
	},
	"settings.account.update": {build: func(v *Validator, in Input) {
		email, ok := in.Get("email")
		v.Field("name", Required, String, Max(255))
		free := emailFree("bob@example.com")
		same := ok && email.Kind == KindString && email.Str == "alice@example.com"
		v.Field("email", Required, Email, Max(255), Unique(func(val Value) bool { return same || free(val) }))
		v.Field("current_password", Bail, RequiredIf(!(ok && email.Kind == KindString && email.Str == "alice@example.com")), Nullable, String, CurrentPassword(alicePassword))
		v.Messages(map[string]string{
			"current_password.required":         "Your current password is required to change your email address.",
			"current_password.current_password": "That is not your current password.",
		})
	}},
	"settings.password.update": {build: func(v *Validator, _ Input) {
		v.Field("current_password", Bail, Required, String, CurrentPassword(alicePassword))
		v.Field("password", Required, Confirmed, Password(8))
		v.Messages(map[string]string{"current_password.current_password": "That is not your current password."})
	}},
	"settings.log-out-other-devices": {build: func(v *Validator, _ Input) {
		passwordRules(v)
		v.Messages(map[string]string{"password.current_password": "That is not your current password."})
	}},
	"two-factor.enable": {build: func(v *Validator, _ Input) {
		v.Field("method", Required, In("email", "authenticator"))
		passwordRules(v)
	}},
	"two-factor.disable":        {build: func(v *Validator, _ Input) { passwordRules(v) }},
	"two-factor.recovery-codes": {build: func(v *Validator, _ Input) { passwordRules(v) }},
	"two-factor.authenticator.confirm": {build: func(v *Validator, _ Input) {
		v.Field("code", Required, String, Size(6))
	}},
	"settings.maintainer-email.update": {build: func(v *Validator, _ Input) {
		v.Field("maintainer_email", Nullable, Email, Max(255))
	}},
	"settings.two-factor-expiration.update": {build: func(v *Validator, _ Input) {
		v.Field("remember_days", Required, Integer, Min(1), Max(365))
	}},
	"settings.users.invite": {build: func(v *Validator, _ Input) {
		v.Field("name", Required, String, Max(255))
		v.Field("email", Required, Email, Max(255), Unique(emailFree("alice@example.com", "bob@example.com")))
		v.Field("role", Required, In("admin", "member"))
	}},
	"settings.users.role.update": {build: func(v *Validator, _ Input) {
		v.Field("role", Required, In("admin", "member"))
	}},
}

func searchForm(v *Validator, in Input) {
	v.Field("q", Nullable, String, Max(200))
	v.Field("types", Nullable, Array)
	v.Field("types.*", String, In("photo", "video", "audio", "webclip", "text"))
	v.Field("from", Bail, Nullable, DateFormat("Y-m-d"))
	to := []Rule{Bail, Nullable, DateFormat("Y-m-d")}
	day := New(in)
	day.Field("from", DateFormat("Y-m-d"))
	if !day.Fails() {
		to = append(to, AfterOrEqual("from"))
	}
	v.Field("to", to...)
	v.Field("children", Nullable, Array)
	v.Field("children.*", Integer, Exists(idIn(1, 2, 3)))
	v.Field("user_id", Nullable, Integer, Exists(idIn(1, 2)))
}

// holdsFile reports whether v is a file or an array with a file in it.
func holdsFile(v Value) bool {
	switch v.Kind {
	case KindFile:
		return true
	case KindMap:
		for _, e := range v.Map.Entries() {
			if holdsFile(e.Value) {
				return true
			}
		}
	}
	return false
}

// onlyFiles reports whether v is a file or a non-empty array of files only,
// so that $request->input() does not see it.
func onlyFiles(v Value) bool {
	switch v.Kind {
	case KindFile:
		return true
	case KindMap:
		if v.Map.Len() == 0 {
			return false
		}
		for _, e := range v.Map.Entries() {
			if !onlyFiles(e.Value) {
				return false
			}
		}
		return true
	}
	return false
}

// The forms whose prepareForValidation changes the input, so the golden's
// input is not just the cleaned submission.
var preparedForms = map[string]bool{"uploads.init": true, "memories.store": true}

type goldenForm struct {
	Source string `json:"source"`
	Bag    string `json:"bag"`
	Cases  []struct {
		Name   string            `json:"name"`
		Raw    json.RawMessage   `json:"raw"`
		JSON   bool              `json:"json"`
		Method string            `json:"method"`
		Input  json.RawMessage   `json:"input"`
		Errors []json.RawMessage `json:"errors"`
	} `json:"cases"`
}

func TestValidationForms_SameAsPHP(t *testing.T) {
	var g struct {
		Messages json.RawMessage       `json:"messages"`
		Forms    map[string]goldenForm `json:"forms"`
	}
	loadGolden(t, "validation.json", &g)
	for route := range forms {
		if _, ok := g.Forms[route]; !ok {
			t.Errorf("%s: not in the golden", route)
		}
	}
	for route, gf := range g.Forms {
		f, ok := forms[route]
		if !ok {
			t.Errorf("%s (%s): no form here", route, gf.Source)
			continue
		}
		for _, c := range gf.Cases {
			in := pairsFromGolden(t, c.Input)
			if !preparedForms[route] && !c.JSON {
				raw := pairsFromGolden(t, c.Raw)
				cleaned := Clean(raw)
				if got, want, ok := sameAsGolden(t, cleaned.WithoutFiles(), mustJSON(t, phpView(in.WithoutFiles()))); !ok {
					t.Errorf("%s %s: cleaned input\n got %s\nwant %s", route, c.Name, got, want)
				}
			}
			v := New(in)
			v.Clock(goldenClock)
			f.build(v, in)
			errs := v.Errors()
			if f.after != nil {
				f.after(in, &errs)
			}
			var want Errors
			for _, raw := range c.Errors {
				var pair [2]json.RawMessage
				if err := json.Unmarshal(raw, &pair); err != nil {
					t.Fatal(err)
				}
				var key gstr
				var msgs []gstr
				if err := json.Unmarshal(pair[0], &key); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(pair[1], &msgs); err != nil {
					t.Fatal(err)
				}
				for _, m := range msgs {
					want.Add(key.s, m.s)
				}
			}
			gotJSON, _ := json.Marshal(errs)
			wantJSON, _ := json.Marshal(want)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("%s %s:\n got %s\nwant %s\ninput %.300s", route, c.Name, gotJSON, wantJSON, c.Input)
			}
		}
	}
}

func mustJSON(t testing.TB, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestValidationMessages_SameAsPHP(t *testing.T) {
	var g struct {
		Messages []struct {
			Rule      string            `json:"rule"`
			Attribute string            `json:"attribute"`
			Params    map[string]string `json:"params"`
			Message   string            `json:"message"`
		} `json:"messages"`
		Forms json.RawMessage `json:"forms"`
	}
	loadGolden(t, "validation.json", &g)
	seen := map[string]bool{}
	for _, m := range g.Messages {
		seen[m.Rule] = true
		if got := Message(m.Rule, m.Attribute, m.Params); got != m.Message {
			t.Errorf("Message(%q, %q, %v) = %q, PHP %q", m.Rule, m.Attribute, m.Params, got, m.Message)
		}
	}
	for key := range lang {
		if !seen[key] {
			t.Errorf("lang key %q is not in Laravel's lang file", key)
		}
	}
	if len(seen) != len(lang) {
		t.Errorf("Laravel has %d lines, lang %d", len(seen), len(lang))
	}
	if got := Message("no_such_rule", "x", nil); got != "validation.no_such_rule" {
		t.Errorf("missing line: %q", got)
	}
}

// TestParseJSONLimit counts every value and stops past the limit.
func TestParseJSONLimit(t *testing.T) {
	for _, c := range []struct {
		body   string
		max    int
		values int
		ok     bool
		keys   int
	}{
		{`{"a":[1,2,{"b":null}],"c":"x"}`, 7, 7, true, 2},
		{`{"a":[1,2,{"b":null}],"c":"x"}`, 6, 7, false, 0},
		{`[1,2,3`, 10, 4, true, 0},
		{`[1,2,3`, 2, 3, false, 0},
		{``, 0, 0, true, 0},
	} {
		in, values, ok := ParseJSONLimit([]byte(c.body), c.max)
		if values != c.values || ok != c.ok || in.Len() != c.keys {
			t.Errorf("ParseJSONLimit(%q, %d) = %d keys, %d values, %v; want %d, %d, %v", c.body, c.max, in.Len(), values, ok, c.keys, c.values, c.ok)
		}
	}
}
