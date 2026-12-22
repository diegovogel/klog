package static

import (
	"io"
	"math"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// AssetCacheControl is the Cache-Control of an asset response as PHP sends
// it. AssetController sets "public, max-age=31536000, immutable", and
// Symfony's ResponseHeaderBag sorts the directives
// (computeCacheControlValue), so the wire value is this (assets.json).
const AssetCacheControl = "immutable, max-age=31536000, public"

// ContentType is the Content-Type of a file served by name: an asset path
// under css/ or js/ gets AssetManifest::contentType's value; any other name
// is a public file, with the type PHP's built-in server (the parity target
// that stands in for nginx) sends for its extension. An unknown extension is
// application/octet-stream.
func ContentType(name string) string {
	name = strings.TrimPrefix(name, "/")
	ext := path.Ext(name)
	if strings.HasPrefix(name, "css/") && ext == ".css" {
		return "text/css; charset=utf-8"
	}
	if strings.HasPrefix(name, "js/") && ext == ".js" {
		return "text/javascript; charset=utf-8"
	}
	switch ext {
	case ".js":
		return "application/javascript"
	case ".css":
		return "text/css; charset=UTF-8"
	case ".txt":
		return "text/plain; charset=UTF-8"
	case ".ico":
		return "image/vnd.microsoft.icon"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	}
	return "application/octet-stream"
}

// FileOptions are the headers the caller decides. An empty ContentType is
// application/octet-stream (BinaryFileResponse::prepare without a guess); an
// empty CacheControl or Disposition sends none; a zero ModTime sends no
// Last-Modified.
type FileOptions struct {
	ContentType, CacheControl, Disposition string
	ModTime                                time.Time
}

// rangeRE is BinaryFileResponse::prepare's pattern, case-insensitive.
var rangeRE = regexp.MustCompile(`(?i)^bytes=([0-9]*)-([0-9]*)$`)

// ServeContent is the port of Symfony's BinaryFileResponse as Laravel's
// response()->file() sends it (BinaryFileResponse::prepare and sendContent,
// Response::prepare), not http.ServeContent, which answers 304, multipart
// ranges and ranges on HEAD where PHP does not (architecture 9.4):
//
//   - never 304: nothing compares If-Modified-Since;
//   - Range is read only on GET, only when If-Range is absent or equals the
//     Last-Modified value, and only as one bytes=a-b, bytes=a- or bytes=-n;
//     a list, another unit or a malformed value is the full 200, and so is
//     any range of an empty file;
//   - HEAD sends the GET headers and no body, never a 206.
//
// size is the length of content.
func ServeContent(w http.ResponseWriter, r *http.Request, content io.ReadSeeker, size int64, o FileOptions) {
	h := w.Header()
	ct := o.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	// Response::prepare adds the charset to a text/ type that has none.
	if lower := strings.ToLower(ct); strings.HasPrefix(lower, "text/") && !strings.Contains(lower, "charset") {
		ct += "; charset=utf-8"
	}
	h.Set("Content-Type", ct)
	if o.CacheControl != "" {
		h.Set("Cache-Control", o.CacheControl)
	}
	if o.Disposition != "" {
		h.Set("Content-Disposition", o.Disposition)
	}
	lastModified := ""
	if !o.ModTime.IsZero() {
		lastModified = o.ModTime.UTC().Format(http.TimeFormat)
		h.Set("Last-Modified", lastModified)
	}
	h.Del("Transfer-Encoding")
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	if isMethodSafe(r.Method) {
		h.Set("Accept-Ranges", "bytes")
	} else {
		h.Set("Accept-Ranges", "none")
	}

	status := http.StatusOK
	offset, length := int64(0), size
	if rng := r.Header.Get("Range"); rng != "" && r.Method == http.MethodGet && size > 0 {
		ifRange, hasIfRange := r.Header["If-Range"]
		// hasValidIfRangeHeader: no ETag is set, so only the Last-Modified
		// value matches.
		if !hasIfRange || (lastModified != "" && len(ifRange) > 0 && ifRange[0] == lastModified) {
			if m := rangeRE.FindStringSubmatch(rng); m != nil && (m[1] != "" || m[2] != "") {
				var start, end int64
				if m[2] == "" {
					end = size - 1
				} else {
					end = phpInt(m[2])
				}
				if m[1] == "" {
					// A suffix longer than the file selects the whole file.
					start = max(0, size-end)
					end = size - 1
				} else {
					start = phpInt(m[1])
				}
				// Only an explicit end before the start makes the range invalid.
				if m[1] == "" || m[2] == "" || start <= end {
					end = min(end, size-1)
					if start < 0 || start > end {
						status = http.StatusRequestedRangeNotSatisfiable
						h.Set("Content-Length", "0")
						h.Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
					} else {
						status = http.StatusPartialContent
						offset, length = start, end-start+1
						h.Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10)+"/"+strconv.FormatInt(size, 10))
						h.Set("Content-Length", strconv.FormatInt(length, 10))
					}
				}
			}
		}
	}

	w.WriteHeader(status)
	if r.Method == http.MethodHead || status != http.StatusOK && status != http.StatusPartialContent || length <= 0 {
		return
	}
	if _, err := content.Seek(offset, io.SeekStart); err != nil {
		return
	}
	// A LimitedReader over an *os.File keeps the sendfile path open to the
	// writers' ReadFrom (architecture 5.2).
	_, _ = io.Copy(w, io.LimitReader(content, length))
}

// isMethodSafe is Symfony's Request::isMethodSafe.
func isMethodSafe(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// phpInt is PHP's (int) cast of a string of ASCII digits: a value past the
// int range saturates.
func phpInt(digits string) int64 {
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return math.MaxInt64
	}
	return n
}
