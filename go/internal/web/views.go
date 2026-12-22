package web

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Views holds the parsed templates (3.2): every partial (see isPartial) in
// one base set, and each other file as a page
// parsed into its own clone of it, named by its path without ".tmpl".
type Views struct {
	base  *template.Template
	pages map[string]*template.Template
}

// NewViews parses every template of fsys with funcs.
func NewViews(fsys fs.FS, funcs template.FuncMap) (*Views, error) {
	base := template.New("").Funcs(funcs)
	var pages []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".tmpl" {
			return err
		}
		if isPartial(p) {
			return parseInto(fsys, base, p)
		}
		pages = append(pages, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	v := &Views{base: base, pages: map[string]*template.Template{}}
	for _, p := range pages {
		set, err := base.Clone()
		if err != nil {
			return nil, err
		}
		if err := parseInto(fsys, set, p); err != nil {
			return nil, err
		}
		v.pages[strings.TrimSuffix(p, ".tmpl")] = set
	}
	return v, nil
}

// isPartial reports whether a template is a partial: components/ (Blade
// components and layouts), vendor/ (package views a page includes, such as
// the paginator's links()) or settings/partials/ (@include views).
func isPartial(p string) bool {
	return strings.HasPrefix(p, "components/") || strings.HasPrefix(p, "vendor/") || strings.HasPrefix(p, "settings/partials/")
}

func parseInto(fsys fs.FS, set *template.Template, p string) error {
	b, err := fs.ReadFile(fsys, p)
	if err != nil {
		return err
	}
	if _, err := set.New(strings.TrimSuffix(p, ".tmpl")).Parse(string(b)); err != nil {
		return fmt.Errorf("web: template %s: %w", p, err)
	}
	return nil
}

// Has reports whether name is a page.
func (v *Views) Has(name string) bool {
	_, ok := v.pages[name]
	return ok
}

// Bytes executes a page, or a template of the base set such as a layout,
// into a buffer.
func (v *Views) Bytes(name string, data any) ([]byte, error) {
	set, ok := v.pages[name]
	if !ok {
		if v.base.Lookup(name) == nil {
			return nil, fmt.Errorf("web: no template %q", name)
		}
		// Executing the shared base set would let html/template escape it
		// for this call only; a clone keeps the base reusable.
		var err error
		if set, err = v.base.Clone(); err != nil {
			return nil, err
		}
	}
	var buf bytes.Buffer
	if err := set.ExecuteTemplate(&buf, name, data); err != nil {
		return nil, fmt.Errorf("web: rendering %s: %w", name, err)
	}
	return buf.Bytes(), nil
}

// funcs is the closed list of template functions; its keys and types are
// exactly those of templates.Funcs() (TestTemplateFuncs_MatchContract).
func (s *Server) funcs() template.FuncMap {
	return template.FuncMap{
		"route":      s.routePath,
		"old":        tmplOld,
		"oldList":    tmplOldList,
		"hasError":   func(errors any, key string) bool { return errorsOf(errors).Has(key) },
		"firstError": func(errors any, key string) string { return errorsOf(errors).First(key) },
		"errorsFor":  tmplErrorsFor,
		"plural":     tmplPlural,
		"ucfirst":    tmplUcfirst,
		"dateYMD":    func(t time.Time) string { return t.UTC().Format("2006-01-02") },
		"dateMJY":    func(t time.Time) string { return t.UTC().Format("Jan 2, 2006") },
		"contains":   slices.Contains[[]string],
	}
}

// routePath is route() as a path: the row's pattern with each wildcard
// replaced, in order, by a parameter encoded as Laravel encodes it.
// RouteUrlGenerator::encodeParameter escapes only % ? # in a parameter,
// then the whole URI is rawurlencoded and its dontEncode list decoded back,
// so a parameter keeps / @ : ; , = + ! * | & as they are and has every
// other byte but A-Z a-z 0-9 - _ . ~ as %XX.
func (s *Server) routePath(name string, params ...any) (string, error) {
	r, ok := s.byName[name]
	if !ok {
		return "", fmt.Errorf("web: route [%s] not defined", name)
	}
	p := strings.TrimSuffix(r.Pattern, "{$}")
	for {
		i := strings.IndexByte(p, '{')
		if i < 0 {
			break
		}
		j := strings.IndexByte(p[i:], '}')
		if len(params) == 0 {
			return "", fmt.Errorf("web: route [%s] is missing a parameter for %s", name, p[i:i+j+1])
		}
		v := routeEncode(fmt.Sprint(params[0]))
		params = params[1:]
		p = p[:i] + v + p[i+j+1:]
	}
	return p, nil
}

func errorsOf(v any) ErrorsView {
	e, _ := v.(ErrorsView)
	return e
}

// tmplOld is old(key, fallback): the flashed value when the key was
// flashed, else the fallback.
func tmplOld(old any, key string, fallback ...string) string {
	if o, ok := old.(OldView); ok && o.Has(key) {
		return o.Get(key)
	}
	if len(fallback) > 0 {
		return fallback[0]
	}
	return ""
}

// tmplOldList is old(key, $list) for an array field.
func tmplOldList(old any, key string, fallback []string) []string {
	o, ok := old.(OldView)
	if !ok || !o.Has(key) {
		return fallback
	}
	v, _ := o.in.Get(key)
	if v.Map == nil {
		return nil
	}
	var out []string
	for _, e := range v.Map.Entries() {
		out = append(out, scalarString(e.Value))
	}
	return out
}

func tmplErrorsFor(errors any, keys ...string) []string {
	e := errorsOf(errors)
	var out []string
	for _, k := range keys {
		if e.Has(k) {
			out = append(out, k)
		}
	}
	return out
}

// tmplPlural is Str::plural for the regular English nouns the views use.
func tmplPlural(word string, n int) string {
	if n == 1 || word == "" {
		return word
	}
	lower := strings.ToLower(word)
	switch {
	case strings.HasSuffix(lower, "y") && len(lower) > 1 && !strings.ContainsRune("aeiou", rune(lower[len(lower)-2])):
		return word[:len(word)-1] + "ies"
	case strings.HasSuffix(lower, "s"), strings.HasSuffix(lower, "x"), strings.HasSuffix(lower, "ch"), strings.HasSuffix(lower, "sh"):
		return word + "es"
	}
	return word + "s"
}

// tmplUcfirst is PHP's ucfirst: the first byte, if an ASCII letter.
func tmplUcfirst(s string) string {
	if s == "" || s[0] >= 0x80 {
		return s
	}
	return string(unicode.ToUpper(rune(s[0]))) + s[1:]
}

// routeEncode is what RouteUrlGenerator makes of one string parameter:
// encodeParameter, then strtr(rawurlencode($uri), $dontEncode).
func routeEncode(v string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("-_.~/@:;,=+!*|&", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}
