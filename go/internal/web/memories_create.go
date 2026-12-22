package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	// OldClippings are the addresses typed before a failed store, which
	// web-clippings.js makes rows again.
	OldClippings []string
	Upload       UploadView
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
	// Finished are the uploads of a failed store that media-upload.js lists
	// again, and Gone says that an old id named none (D147).
	Finished []store.UploadSession
	Gone     bool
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
	for _, v := range oldScalars(old, "clippings") {
		if v.Kind == validate.KindString && !validate.Blank(v) {
			page.OldClippings = append(page.OldClippings, v.Str)
		}
	}

	page.Upload, err = s.uploadView()
	if err != nil {
		return err
	}
	page.Upload.Finished, page.Upload.Gone, err = finishedUploads(ctx, q, rq.User.ID, old)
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
	var errs []error
	path := func(name string, params ...any) string {
		p, err := s.routePath(name, params...)
		errs = append(errs, err)
		return p
	}
	u.InitURL = path("uploads.init")
	u.ChunkURL = path("uploads.chunk", "__ID__")
	u.CancelURL = path("uploads.cancel", "__ID__")
	u.URLCheckURL = path("url-check")
	if err := errors.Join(errs...); err != nil {
		return UploadView{}, err
	}
	return u, nil
}

// finishedUploads is UploadSession::finishedFor over old('uploads'): the
// user's completed sessions the old ids name, each once and in the ids'
// order. gone says that an id named none: an upload that is gone, unfinished
// or another user's, which look the same.
func finishedUploads(ctx context.Context, q store.Querier, userID int64, old validate.Input) (sessions []store.UploadSession, gone bool, err error) {
	v, ok := old.Get("uploads")
	if !ok || v.Kind != validate.KindMap {
		return nil, false, nil
	}
	var ids []string
	seen := map[string]bool{}
	for _, e := range v.Map.Entries() {
		if id := e.Value.Str; e.Value.Kind == validate.KindString && id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, false, nil
	}
	// Matched here, not in SQL, however many ids the request carried.
	finished, err := store.CompletedUploadsForUser(ctx, q, userID)
	if err != nil {
		return nil, false, err
	}
	byID := make(map[string]store.UploadSession, len(finished))
	for _, u := range finished {
		byID[u.ID] = u
	}
	for _, id := range ids {
		if u, ok := byID[id]; ok {
			sessions = append(sessions, u)
		} else {
			gone = true
		}
	}
	return sessions, gone, nil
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
		} else if _, isInt := validate.PHPInt(e.Value); isInt {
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
// an int compares as an int, a string as compare_longs_to_string does.
func looseEqualsID(id int64, v validate.Value) bool {
	if n, ok := validate.PHPInt(v); ok {
		return n == id
	}
	return v.Kind == validate.KindString && validate.CompareLongToString(id, v.Str) == 0
}
