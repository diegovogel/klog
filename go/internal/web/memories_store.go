package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// storeLookups are the queries of StoreMemoryRequest's exists rules. Each
// gets the value as Laravel binds it (a string, an int64, a bool or a
// float64; store.ChildExistsWithTrashed).
type storeLookups struct {
	child func(raw any) (bool, error) // exists:children,id (trashed children count)
	tag   func(raw any) (bool, error) // exists:tags,id,deleted_at,NULL
}

// storeMemory is POST /memories (routes/web.php, StoreMemoryRequest): the
// media[] files are typed by their contents, the form is validated, and
// memories.Create stores everything in one Write (D10), placed files
// removed when it fails. An upload id with no completed session of the
// user is firstOrFail's 404. Then back to the feed with the flash "Memory
// saved." (D11: flashed, never shown).
func (s *Server) storeMemory(w http.ResponseWriter, rq *Request) error {
	ctx := rq.R.Context()
	if err := s.sniffMedia(rq.Input); err != nil {
		return err
	}
	q := s.d.DB.Read()
	l := storeLookups{
		child: func(raw any) (bool, error) { return store.ChildExistsWithTrashed(ctx, q, raw) },
		tag:   func(raw any) (bool, error) { return store.TagExists(ctx, q, raw) },
	}
	in, err := parseStoreMemory(rq.Input, l, s.d.Config.Uploads.MaxFileSize, rq.Now)
	if err != nil {
		// Laravel flashes the base request's input. prepareForValidation
		// merged into the FormRequest's own copy of a form body, but into
		// the json() bag the two requests share for a JSON body.
		var ve *ValidationError
		if errors.As(err, &ve) && bodyKindOf(rq.R) != jsonBody {
			ve.Input = rq.Input
		}
		return err
	}
	in.UserID = rq.User.ID
	if _, err := memories.Create(ctx, s.memoriesDeps(), in); err != nil {
		if errors.Is(err, memories.ErrUploadNotFound) {
			return modelNotFoundNoKey("uploadSession")
		}
		return err
	}
	if err := rq.Session.Flash("success", "Memory saved."); err != nil {
		return err
	}
	return s.redirect(w, rq, "/")
}

// sniffMedia sets the type of each media[] file from its spooled contents
// (Symfony's getMimeType, finfo over the whole file), which the mimetypes
// rule then checks: the client's claim never decides (D28). A file the
// part limit refused has no contents and keeps no type.
func (s *Server) sniffMedia(in validate.Input) error {
	v, ok := in.Get("media")
	if !ok || v.Kind != validate.KindMap {
		return nil
	}
	for _, e := range v.Map.Entries() {
		f := e.Value.File
		if e.Value.Kind != validate.KindFile || f == nil || f.Err != nil || f.SpoolName == "" {
			continue
		}
		t, err := s.sniffSpooled(f)
		if err != nil {
			return err
		}
		f.Type = t
	}
	return nil
}

func (s *Server) sniffSpooled(f *validate.UploadedFile) (string, error) {
	fh, err := s.d.Data.Open("tmp/" + f.SpoolName)
	if err != nil {
		return "", fmt.Errorf("web: open spooled upload: %w", err)
	}
	defer fh.Close()
	t, err := media.Sniff(fh, f.Size)
	if err != nil {
		return "", fmt.Errorf("web: sniff spooled upload: %w", err)
	}
	return t, nil
}

// mediaMaxKiB is the max of each media[] file in KiB: the upload size cap,
// at most the 100 MB a single request can practically carry
// (StoreMemoryRequest's min(max_file_size / 1024, 102400)).
func mediaMaxKiB(maxFileSize int64) int64 { return min(maxFileSize/1024, 102400) }

// parseStoreMemory is StoreMemoryRequest over the cleaned input:
// prepareForValidation, the rules (D67: memory_date is a Y-m-d no later
// than today), the after hook, then the validated values as the route
// reads them. A list field that is null (sent empty) means none (D44). A
// lookup error is returned as it is, never as a validation message.
func parseStoreMemory(in validate.Input, l storeLookups, maxFileSize int64, now time.Time) (memories.CreateInput, error) {
	in = prepareStoreMemory(in)
	var lookupErr error
	exists := func(check func(any) (bool, error)) func(validate.Value) bool {
		return func(v validate.Value) bool {
			raw, ok := boundValue(v)
			if !ok {
				return false
			}
			found, err := check(raw)
			if err != nil {
				lookupErr = errors.Join(lookupErr, err)
				return false
			}
			return found
		}
	}
	maxKiB := mediaMaxKiB(maxFileSize)
	v := validate.New(in)
	v.Clock(now)
	v.Field("title", validate.Nullable, validate.String, validate.Max(255))
	v.Field("memory_date", validate.Bail, validate.Required, validate.DateFormat("Y-m-d"), validate.BeforeOrEqual("today"))
	v.Field("content", validate.Nullable, validate.String, validate.Max(65535))
	v.Field("clippings", validate.Nullable, validate.Array)
	v.Field("clippings.*", validate.Required, validate.URL("http", "https"), validate.Max(2048))
	v.Field("media", validate.Nullable, validate.Array, validate.Max(maxMediaFiles))
	v.Field("media.*", validate.File, validate.MimeTypes(media.AcceptedValues()...), validate.Max(maxKiB))
	v.Field("uploads", validate.Nullable, validate.Array, validate.Max(maxMediaFiles))
	v.Field("uploads.*", validate.Required, validate.UUID)
	v.Field("children", validate.Nullable, validate.Array)
	v.Field("children.*", validate.Required, validate.Integer, validate.Exists(exists(l.child)))
	v.Field("new_children", validate.Nullable, validate.Array)
	v.Field("new_children.*", validate.Required, validate.String, validate.Max(100))
	v.Field("tags", validate.Nullable, validate.Array)
	v.Field("tags.*", validate.Required, validate.Integer, validate.Exists(exists(l.tag)))
	v.Field("new_tags", validate.Nullable, validate.Array)
	v.Field("new_tags.*", validate.Required, validate.String, validate.Max(100))
	v.Messages(map[string]string{
		"clippings.*.required": "Each clipping must have a URL.",
		"clippings.*.url":      "Each clipping must be a valid URL.",
		"clippings.*.max":      "Each URL must be 2048 characters or fewer.",
		"media.max":            "You may upload a maximum of 20 files.",
		"media.*.mimetypes":    "Each file must be a supported image, video, or audio format.",
		"media.*.max":          fmt.Sprintf("Each file must be %d MB or smaller.", maxKiB/1024),
	})
	errs := v.Errors()
	if lookupErr != nil {
		return memories.CreateInput{}, lookupErr
	}
	if mediaCount(in) > maxMediaFiles {
		errs.Add("media", "You may upload a maximum of 20 files.")
	}
	if !errs.Empty() {
		return memories.CreateInput{}, &ValidationError{Bag: "default", Errors: errs, Input: in}
	}

	out := memories.CreateInput{
		Title:       optionalText(in, "title"),
		Content:     optionalText(in, "content"),
		Uploads:     listStrings(in, "uploads"),
		Clippings:   listStrings(in, "clippings"),
		NewChildren: listStrings(in, "new_children"),
		NewTags:     listStrings(in, "new_tags"),
	}
	out.MemoryDate, _ = in.String("memory_date")
	for _, e := range listEntries(in, "media") {
		if f := e.File; e.Kind == validate.KindFile && f != nil {
			out.Files = append(out.Files, memories.FileRef{
				Spooled: "tmp/" + f.SpoolName, ClientName: f.ClientName, ClientType: f.ClientType, Detected: f.Type, Size: f.Size,
			})
		}
	}
	var err error
	if out.ChildIDs, err = listInts(in, "children"); err != nil {
		return memories.CreateInput{}, err
	}
	if out.TagIDs, err = listInts(in, "tags"); err != nil {
		return memories.CreateInput{}, err
	}
	return out, nil
}

// prepareStoreMemory is prepareForValidation: an array of clippings loses
// its blank rows (filled()) and is renumbered from 0 (array_values); any
// other clippings value is left for the rules.
func prepareStoreMemory(in validate.Input) validate.Input {
	v, ok := in.Get("clippings")
	if !ok || v.Kind != validate.KindMap {
		return in
	}
	var kept validate.Input
	for _, e := range v.Map.Entries() {
		if filled(e.Value) {
			kept.Set(strconv.Itoa(kept.Len()), e.Value)
		}
	}
	out := in.Clone()
	out.Set("clippings", validate.MapValue(kept))
	return out
}

// filled is Laravel's filled(): not null, not a string PHP's trim() leaves
// empty, not an empty array. A number, a bool and a file are filled.
func filled(v validate.Value) bool {
	switch v.Kind {
	case validate.KindNull:
		return false
	case validate.KindString:
		return strings.Trim(v.Str, " \n\r\t\v\x00") != ""
	case validate.KindMap:
		return v.Map != nil && v.Map.Len() > 0
	}
	return true
}

// mediaCount is the after hook's count($this->file('media')) +
// count($this->input('uploads')), each only for an array: the entries of
// media holding a file, and the entries of uploads holding anything but
// files.
func mediaCount(in validate.Input) int {
	n := 0
	for _, e := range listEntries(in, "media") {
		if holdsFile(e) {
			n++
		}
	}
	for _, e := range listEntries(in, "uploads") {
		if !onlyFiles(e) {
			n++
		}
	}
	return n
}

// holdsFile reports whether v is a file or an array with a file in it.
func holdsFile(v validate.Value) bool {
	switch v.Kind {
	case validate.KindFile:
		return true
	case validate.KindMap:
		for _, e := range v.Map.Entries() {
			if holdsFile(e.Value) {
				return true
			}
		}
	}
	return false
}

// onlyFiles reports whether v is a file or a non-empty array of files
// only, which $request->input() does not see.
func onlyFiles(v validate.Value) bool {
	switch v.Kind {
	case validate.KindFile:
		return true
	case validate.KindMap:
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

// boundValue is a validated value as Laravel binds it to the exists
// query: a string as itself, a bool, a JSON number as the int or float
// json_decode made of it. An array never gets here (the integer rule
// stopped it).
func boundValue(v validate.Value) (any, bool) {
	switch v.Kind {
	case validate.KindString:
		return v.Str, true
	case validate.KindBool:
		return v.Bool, true
	case validate.KindNumber:
		if n, ok := phpInt(v); ok {
			return n, true
		}
		f, err := strconv.ParseFloat(v.Str, 64)
		return f, err == nil
	}
	return nil, false
}

// optionalText is a validated nullable string field: NULL unless it is a
// string.
func optionalText(in validate.Input, key string) store.Text {
	if v, ok := in.Get(key); ok && v.Kind == validate.KindString {
		return store.NewText(v.Str)
	}
	return store.Text{}
}

// listEntries is the values of an array field in order; none when the
// field is absent or null.
func listEntries(in validate.Input, key string) []validate.Value {
	v, ok := in.Get(key)
	if !ok || v.Kind != validate.KindMap {
		return nil
	}
	entries := v.Map.Entries()
	out := make([]validate.Value, len(entries))
	for i, e := range entries {
		out[i] = e.Value
	}
	return out
}

// listStrings is a validated list of strings.
func listStrings(in validate.Input, key string) []string {
	var out []string
	for _, v := range listEntries(in, key) {
		out = append(out, v.Str)
	}
	return out
}

// listInts is (int) of each value of a validated integer list. The
// integer rule passed, so each is [+-]digits once " \t\r\v\n" is trimmed
// from its string form (filter_var's FILTER_VALIDATE_INT).
func listInts(in validate.Input, key string) ([]int64, error) {
	var out []int64
	for _, v := range listEntries(in, key) {
		s := strings.TrimPrefix(strings.Trim(validate.PHPString(v), " \t\r\v\n"), "+")
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("web: validated %s value %q is not an integer: %w", key, s, err)
		}
		out = append(out, n)
	}
	return out, nil
}
