package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// CreatePage is memories/create and its six components. The old values
// are what the Blade views print for the flashed input (D59): a string
// field prints only a string, a list field takes only an array, and of
// that only its string and integer elements.
type CreatePage struct {
	Page
	TitleValue, DateValue, ContentValue string
	// LatestDate is data-latest-memory-date, "" when no live memory has a
	// date PHP finds truthy.
	LatestDate  string
	Children    []ChildOption
	NewChildren []string
	Tags        []TagOption // the datalist: every live tag by name
	TagPills    []TagOption // one per old tags[] value that names a live tag
	NewTags     []string
	Upload      UploadView
}

// ChildOption is one checkbox of the child selector.
type ChildOption struct {
	ID      int64
	Name    string
	Checked bool
}

// TagOption is a live tag, as a datalist option or a pill.
type TagOption struct {
	ID   int64
	Name string
}

// UploadView is the media upload component's settings.
type UploadView struct {
	Max                             int
	MaxFileSize                     int64
	ImageMaxDimension, ImageQuality int
	InitURL, ChunkURL, CancelURL    string
	URLCheckURL, Accept             string
	Formats                         []FormatGroup
}

// FormatGroup is one media type of the "Accepted formats" hint:
// ucfirst of the type, its labels joined by ", ", and whether it is the
// last group (no separator follows it).
type FormatGroup struct {
	Type, Labels string
	Last         bool
}

// maxMediaFiles is the cap on a memory's media: media[] files and upload
// ids together (StoreMemoryRequest, the media-upload component's max).
const maxMediaFiles = 20

// createMemory is GET /memories/create (routes/web.php):
// Memory::max('memory_date'), the children and tags by name, and the old
// input of a failed store.
func (s *Server) createMemory(w http.ResponseWriter, rq *Request) error {
	ctx := rq.R.Context()
	q := s.d.DB.Read()
	latest, err := store.LatestMemoryDate(ctx, q)
	if err != nil {
		return err
	}
	children, err := store.ChildrenByName(ctx, q)
	if err != nil {
		return err
	}
	tags, err := store.TagsByName(ctx, q)
	if err != nil {
		return err
	}

	// title="New Memory – {{ config('app.name') }}" is a component
	// attribute, escaped there and again by the layout (as the feed's).
	page := CreatePage{Page: s.page(rq, "New Memory – "+sanitize.Escape(s.d.Config.AppName).String())}
	if latest.Valid {
		// @if($latestMemoryDate): Carbon::parse(...)->format('Y-m-d').
		t, present, ok := validate.LatestMemoryDate(latest.V, rq.Now)
		if !ok {
			return fmt.Errorf("web: the latest memory_date %q does not parse", latest.V)
		}
		if present {
			page.LatestDate = t.Format("2006-01-02")
		}
	}

	old := page.Old.in
	page.TitleValue = page.Old.String("title")
	page.ContentValue = page.Old.String("content")
	// old('memory_date', now()->format('Y-m-d')): an old value wins even
	// when it is null.
	if page.Old.Has("memory_date") {
		page.DateValue = page.Old.String("memory_date")
	} else {
		page.DateValue = rq.Now.UTC().Format("2006-01-02")
	}

	selectedChildren := oldScalars(old, "children")
	for _, c := range children {
		page.Children = append(page.Children, ChildOption{ID: c.ID, Name: c.Name, Checked: looseContains(selectedChildren, c.ID)})
	}
	page.NewChildren = scalarTexts(oldScalars(old, "new_children"))

	for _, t := range tags {
		page.Tags = append(page.Tags, TagOption{ID: t.ID, Name: t.Name})
	}
	// $tags->firstWhere('id', $tagId) for each old tags[] value, in order.
	for _, v := range oldScalars(old, "tags") {
		for _, t := range page.Tags {
			if looseEqualsID(t.ID, v) {
				page.TagPills = append(page.TagPills, t)
				break
			}
		}
	}
	page.NewTags = scalarTexts(oldScalars(old, "new_tags"))

	page.Upload, err = s.uploadView()
	if err != nil {
		return err
	}
	return s.render(w, rq, http.StatusOK, "memories/create", page)
}

// uploadView is the media-upload component's data attributes.
func (s *Server) uploadView() (UploadView, error) {
	u := UploadView{
		Max:               maxMediaFiles,
		MaxFileSize:       s.d.Config.Uploads.MaxFileSize,
		ImageMaxDimension: s.d.Config.Media.ImageMaxDimension,
		ImageQuality:      s.d.Config.Media.ImageQuality,
		Accept:            media.AcceptAttribute(),
	}
	groups := media.LabelsByMediaType()
	for i, g := range groups {
		u.Formats = append(u.Formats, FormatGroup{Type: tmplUcfirst(g.Type), Labels: strings.Join(g.Labels, ", "), Last: i == len(groups)-1})
	}
	var err error
	for _, r := range []struct {
		dst    *string
		name   string
		params []any
	}{
		{&u.InitURL, "uploads.init", nil},
		{&u.ChunkURL, "uploads.chunk", []any{"__ID__"}},
		{&u.CancelURL, "uploads.cancel", []any{"__ID__"}},
		{&u.URLCheckURL, "url-check", nil},
	} {
		if *r.dst, err = s.routePath(r.name, r.params...); err != nil {
			return UploadView{}, err
		}
	}
	return u, nil
}

// oldScalars is the components' $scalars(old($key, [])): the old value
// when it is an array, keeping only its string and integer elements
// (array_filter with is_string || is_int), in order.
func oldScalars(old validate.Input, key string) []validate.Value {
	v, ok := old.Get(key)
	if !ok || v.Kind != validate.KindMap {
		return nil
	}
	var out []validate.Value
	for _, e := range v.Map.Entries() {
		if e.Value.Kind == validate.KindString {
			out = append(out, e.Value)
		} else if _, isInt := phpInt(e.Value); isInt {
			out = append(out, e.Value)
		}
	}
	return out
}

// scalarTexts prints each value as Blade's {{ }} does: a JSON int as
// json_decode gave it, so -0 prints as 0.
func scalarTexts(vals []validate.Value) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		out = append(out, validate.PHPString(v))
	}
	return out
}

// phpInt reports whether v is a PHP int: a JSON number json_decode gives
// as an int (no fraction or exponent, within int64).
func phpInt(v validate.Value) (int64, bool) {
	if v.Kind != validate.KindNumber || strings.ContainsAny(v.Str, ".eE") {
		return 0, false
	}
	n, err := strconv.ParseInt(v.Str, 10, 64)
	return n, err == nil
}

// looseContains is in_array($id, $list) with PHP's loose ==.
func looseContains(list []validate.Value, id int64) bool {
	for _, v := range list {
		if looseEqualsID(id, v) {
			return true
		}
	}
	return false
}

// looseEqualsID is PHP 8's $id == $v for an int id and a string or int v:
// an int compares as an int; a numeric string (whitespace around it
// allowed) as a number, an int when it is one and fits, else a float; any
// other string as a string, which a decimal id never equals.
func looseEqualsID(id int64, v validate.Value) bool {
	if n, ok := phpInt(v); ok {
		return n == id
	}
	if v.Kind != validate.KindString {
		return false
	}
	s := strings.Trim(v.Str, " \t\n\r\v\f")
	if !numericString(s) {
		return false
	}
	if !strings.ContainsAny(s, ".eE") {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n == id
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	return err == nil && f == float64(id)
}

// numericString is PHP's numeric-string syntax once the surrounding
// whitespace is trimmed: an optional sign, digits with an optional point
// (at least one digit in all), an optional exponent.
func numericString(s string) bool {
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		k := j
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
		}
		if k == j {
			return false
		}
		i = k
	}
	return i == len(s)
}
