package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/validate"
)

// The uploads routes (UploadController, InitUploadRequest,
// StoreChunkRequest, CancelUploadRequest; architecture 9.3). media.Uploads
// does the work; these handlers validate and answer as Laravel does.

// Answers of the chunk route that are not validation errors of its form.
const (
	msgChunksExceedSize   = "The uploaded chunks exceed the file's size."
	msgUnsupportedContent = "The file must be a supported image, video, or audio format."
)

// errNotYourUpload is a FormRequest whose authorize() is false: the session
// is another user's.
var errNotYourUpload = &HTTPError{Status: http.StatusForbidden, Message: "This action is unauthorized."}

// initUpload is POST /uploads/init: a session for a file the browser will
// send in chunks, answered 201 with its id.
func (s *Server) initUpload(w http.ResponseWriter, rq *Request) error {
	prepared := prepareInitUpload(rq.Input)
	// merge() writes into the json() bag the base request shares only for
	// a JSON body, so only then does the flashed old input see it
	// (storeMemory).
	if bodyKindOf(rq.R) == jsonBody {
		rq.Input = prepared
	}
	in, err := parseInitUpload(prepared, s.d.Config.Uploads.MaxFileSize)
	if err != nil {
		return err
	}
	in.UserID = rq.User.ID
	id, err := s.d.Uploads.Init(rq.R.Context(), in)
	if err != nil {
		return err
	}
	return s.json(w, http.StatusCreated, jsonObject{{"upload_id", id}})
}

// prepareInitUpload is InitUploadRequest::prepareForValidation: a mime
// type that is not a string (or null) is left for the rules; an empty one
// with a non-empty string filename is the type of the filename's extension
// (iOS's Files app reports none), when that is a supported one; a
// non-empty one is normalized (codec parameters and aliases).
func prepareInitUpload(in validate.Input) validate.Input {
	mimeValue, ok := in.Get("mime_type")
	if ok && mimeValue.Kind != validate.KindNull && mimeValue.Kind != validate.KindString {
		return in
	}
	mime, isString := "", ok && mimeValue.Kind == validate.KindString
	if isString {
		mime = mimeValue.Str
	}
	if name, ok := in.Get("original_filename"); mime == "" && ok && name.Kind == validate.KindString && name.Str != "" {
		t, found := media.FromExtension(pathExtension(name.Str))
		mime, isString = t.Value, found
	}
	if !isString || mime == "" {
		return in
	}
	out := in.Clone()
	out.Set("mime_type", validate.StringValue(media.Normalize(mime)))
	return out
}

// pathExtension is pathinfo($path, PATHINFO_EXTENSION): what follows the
// last "." of the base name (php_basename: after the last "/", trailing
// slashes ignored); "" without one.
func pathExtension(path string) string {
	path = strings.TrimRight(path, "/")
	base := path[strings.LastIndexByte(path, '/')+1:]
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		return base[i+1:]
	}
	return ""
}

// parseInitUpload is InitUploadRequest's rules and messages over the
// prepared input, then the validated values.
func parseInitUpload(in validate.Input, maxFileSize int64) (media.InitInput, error) {
	var values []string
	for _, t := range media.Types() {
		values = append(values, t.Value)
	}
	v := validate.New(in)
	v.Field("original_filename", validate.Required, validate.String, validate.Max(255))
	v.Field("mime_type", validate.Required, validate.String, validate.In(values...))
	v.Field("total_size", validate.Required, validate.Integer, validate.Min(1), validate.Max(maxFileSize))
	v.Field("total_chunks", validate.Required, validate.Integer, validate.Min(1), validate.Max(500))
	v.Messages(map[string]string{
		"mime_type.in":   "The file type is not supported.",
		"total_size.max": fmt.Sprintf("Each file must be %d MB or smaller.", maxFileSize/1024/1024),
	})
	if errs := v.Errors(); !errs.Empty() {
		return media.InitInput{}, &ValidationError{Bag: "default", Errors: errs}
	}
	out := media.InitInput{}
	out.OriginalFilename, _ = in.String("original_filename")
	out.MimeType, _ = in.String("mime_type")
	var err error
	if out.TotalSize, err = validatedInt(in, "total_size"); err != nil {
		return media.InitInput{}, err
	}
	if out.TotalChunks, err = validatedInt(in, "total_chunks"); err != nil {
		return media.InitInput{}, err
	}
	return out, nil
}

// validatedInt is the integer a field the integer rule passed holds: what
// filter_var read, or a JSON number's integer value.
func validatedInt(in validate.Input, key string) (int64, error) {
	v, _ := in.Get(key)
	if n, ok := validate.FilterInt(v); ok {
		return n, nil
	}
	if n, ok := validate.PHPInt(v); ok {
		return n, nil
	}
	return 0, fmt.Errorf("web: validated %s value %q is not an integer", key, validate.PHPString(v))
}

// storeChunk is POST /uploads/{uploadSession}/chunk: the session must be
// the user's (403), the chunk a file of at most the chunk size and its
// index one of the session's (422); then media.Uploads.StoreChunk.
func (s *Server) storeChunk(w http.ResponseWriter, rq *Request) error {
	session := rq.Upload
	if session.UserID != rq.User.ID {
		return errNotYourUpload
	}
	v := validate.New(rq.Input)
	v.Field("chunk", validate.Required, validate.File, validate.Max(s.d.Config.Uploads.ChunkSize/1024))
	v.Field("chunk_index", validate.Required, validate.Integer, validate.Min(0), validate.Max(session.TotalChunks-1))
	if errs := v.Errors(); !errs.Empty() {
		return &ValidationError{Bag: "default", Errors: errs}
	}
	// (int) of the validated index (D74): "+1" and "-0" are 1 and 0.
	index, err := validatedInt(rq.Input, "chunk_index")
	if err != nil {
		return err
	}
	chunk, _ := rq.Input.Get("chunk")
	res, err := s.d.Uploads.StoreChunk(rq.R.Context(), media.ChunkInput{
		Session: *session, Index: index, Spooled: spoolPath(chunk.File), Size: chunk.File.Size,
	})
	switch {
	case errors.Is(err, media.ErrUploadComplete):
		return s.json(w, http.StatusConflict, jsonObject{{"error", "Upload already complete."}})
	case errors.Is(err, media.ErrChunksExceedSize):
		return chunkError(msgChunksExceedSize)
	case errors.Is(err, media.ErrUnsupportedUpload):
		return chunkError(msgUnsupportedContent)
	case errors.Is(err, media.ErrUploadGone):
		return modelNotFoundNoKey("uploadSession")
	case err != nil:
		return err
	}
	return s.json(w, http.StatusOK, jsonObject{
		{"received", res.Received}, {"total", res.Total}, {"complete", res.Complete}, {"upload_id", res.ID},
	})
}

// chunkError is ValidationException::withMessages(['chunk' => msg]).
func chunkError(msg string) error {
	var errs validate.Errors
	errs.Add("chunk", msg)
	return &ValidationError{Bag: "default", Errors: errs}
}

// cancelUpload is DELETE /uploads/{uploadSession}: the session must be the
// user's (403); then media.Uploads.Cancel, answered 204 with no body. A row
// an attach took meanwhile is the 404 naming no id (D9).
func (s *Server) cancelUpload(w http.ResponseWriter, rq *Request) error {
	if rq.Upload.UserID != rq.User.ID {
		return errNotYourUpload
	}
	err := s.d.Uploads.Cancel(rq.R.Context(), *rq.Upload)
	if errors.Is(err, media.ErrUploadGone) {
		return modelNotFoundNoKey("uploadSession")
	}
	if err != nil {
		return err
	}
	// response()->json([], 204): Symfony's prepare drops the body and its
	// Content-Type for an empty status.
	w.Header().Set("Cache-Control", "no-cache, private")
	w.WriteHeader(http.StatusNoContent)
	return nil
}
