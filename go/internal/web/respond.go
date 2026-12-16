package web

import (
	"bytes"
	"cmp"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/diegovogel/klog/internal/validate"
	"github.com/diegovogel/klog/internal/web/static"
)

// render executes a page into a buffer, then writes it (3.2).
func (s *Server) render(w http.ResponseWriter, _ *Request, status int, page string, data any) error {
	body, err := s.views.Bytes(page, data)
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache, private")
	w.WriteHeader(status)
	_, err = w.Write(body)
	return err
}

// redirect is a 302 to a path. PHP sends absolute URLs from the request
// host; the parity client compares paths (2.8).
func (s *Server) redirect(w http.ResponseWriter, _ *Request, to string) error {
	if !isLocalPath(to) {
		return fmt.Errorf("web: redirect target %q is not a path", to)
	}
	h := w.Header()
	h.Set("Location", to)
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache, private")
	w.WriteHeader(http.StatusFound)
	// Symfony's RedirectResponse body.
	e := html.EscapeString(to)
	_, err := fmt.Fprintf(w, `<!DOCTYPE html>
<html>
    <head>
        <meta charset="UTF-8" />
        <meta http-equiv="refresh" content="0;url='%[1]s'" />

        <title>Redirecting to %[1]s</title>
    </head>
    <body>
        Redirecting to <a href="%[1]s">%[1]s</a>.
    </body>
</html>`, e)
	return err
}

// redirectIntended is redirect()->intended($default): it pulls url.intended
// from the session and redirects there, else to def. Go stores the intended
// URL as a path (stepAuth), so anything else falls back to def rather than
// becoming a 500.
func (s *Server) redirectIntended(w http.ResponseWriter, rq *Request, def string) error {
	to := def
	if rq.Session != nil {
		if u := rq.Session.PullIntendedURL(); isLocalPath(u) {
			to = u
		}
	}
	return s.redirect(w, rq, to)
}

// isLocalPath is the targets redirect accepts: a path, never a
// scheme-relative URL.
func isLocalPath(to string) bool {
	return strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "//") && !strings.HasPrefix(to, `/\`)
}

// back is back(): the same-origin Referer, else the session's previous
// URL, else "/" (UrlGenerator::previous after DropForeignReferer, D22).
func (s *Server) back(w http.ResponseWriter, rq *Request) error {
	return s.redirect(w, rq, s.previous(rq))
}

// previous is UrlGenerator::previous as a path.
func (s *Server) previous(rq *Request) string {
	if ref := rq.R.Header.Get("Referer"); ref != "" {
		if p, ok := s.sameOriginPath(rq, ref); ok {
			return p
		}
	}
	if rq.Session != nil {
		if p := rq.Session.PreviousURL(); strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") {
			return p
		}
	}
	return "/"
}

var refererRejected = regexp.MustCompile(`[\\\x00-\x20\x7F]`)

// sameOriginPath is DropForeignReferer::isSameOrigin: an absolute http(s)
// URL without userinfo, backslash, whitespace or control characters, with
// the request's scheme, host and port. It returns the URL's path and query.
func (s *Server) sameOriginPath(rq *Request, ref string) (string, bool) {
	if refererRejected.MatchString(ref) {
		return "", false
	}
	u, err := url.Parse(ref)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || u.Opaque != "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	port := u.Port()
	if port == "" {
		port = defaultPort(scheme)
	}
	reqScheme := "http"
	if rq.HTTPS {
		reqScheme = "https"
	}
	reqHost, reqPort := splitHostHeader(rq.R.Host)
	if reqPort == "" {
		reqPort = defaultPort(reqScheme)
	}
	// Both hosts keep an IPv6 literal's brackets, as parse_url's host and
	// Symfony's getHost do; u.Hostname() would drop them.
	refHost, _ := splitHostHeader(u.Host)
	refPort, err1 := strconv.Atoi(port)
	wantPort, err2 := strconv.Atoi(reqPort)
	if scheme != reqScheme || refHost != reqHost || err1 != nil || err2 != nil || refPort != wantPort {
		return "", false
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if strings.HasPrefix(p, "//") {
		p = "/." + p
	}
	if u.RawQuery != "" || u.ForceQuery {
		p += "?" + u.RawQuery
	}
	return p, true
}

func defaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}

// splitHostHeader is Symfony's getHost (lowercased, port removed) and the
// Host header's port.
func splitHostHeader(host string) (string, string) {
	h, p := host, ""
	if strings.HasPrefix(host, "[") {
		if i := strings.LastIndex(host, "]"); i >= 0 {
			h = host[:i+1]
			p = strings.TrimPrefix(host[i+1:], ":")
		}
	} else if i := strings.LastIndexByte(host, ':'); i >= 0 {
		h, p = host[:i], host[i+1:]
	}
	return strings.ToLower(h), p
}

// json writes a body already encoded as PHP's json_encode would.
func (s *Server) json(w http.ResponseWriter, status int, v any) error {
	var b bytes.Buffer
	if err := encodePHPJSON(&b, v); err != nil {
		return err
	}
	s.writeJSON(w, status, b.Bytes())
	return nil
}

// jsonField is one key of an ordered JSON object.
type jsonField struct {
	Key   string
	Value any
}

// jsonObject keeps its keys in order, as a PHP array does.
type jsonObject []jsonField

// encodePHPJSON is json_encode with the default flags for the value shapes
// handlers send.
func encodePHPJSON(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case string:
		writePHPString(b, x, true)
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case []string:
		b.WriteString("[")
		for i, s := range x {
			if i > 0 {
				b.WriteString(",")
			}
			writePHPString(b, s, true)
		}
		b.WriteString("]")
	case []any:
		b.WriteString("[")
		for i, e := range x {
			if i > 0 {
				b.WriteString(",")
			}
			if err := encodePHPJSON(b, e); err != nil {
				return err
			}
		}
		b.WriteString("]")
	case jsonObject:
		if len(x) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteString("{")
		for i, f := range x {
			if i > 0 {
				b.WriteString(",")
			}
			writePHPString(b, f.Key, true)
			b.WriteString(":")
			if err := encodePHPJSON(b, f.Value); err != nil {
				return err
			}
		}
		b.WriteString("}")
	case validate.Errors:
		writeErrorsJSON(b, x)
	default:
		return fmt.Errorf("web: no PHP JSON encoding for %T", v)
	}
	return nil
}

// commitWriter runs StartSession's work before the first byte of a row's
// response leaves (5.2): the drain of an unread body (2.5 step 4), the
// previous URL, the session save and its cookie. A failure there replaces
// the response.
type commitWriter struct {
	inner   http.ResponseWriter
	s       *Server
	rq      *Request
	hooked  bool
	swallow bool
}

func (c *commitWriter) Header() http.Header         { return c.inner.Header() }
func (c *commitWriter) Unwrap() http.ResponseWriter { return c.inner }

func (c *commitWriter) WriteHeader(code int) {
	if !c.hooked {
		c.hooked = true
		if !c.beforeHeaders() {
			c.swallow = true
			return
		}
	}
	if !c.swallow {
		c.inner.WriteHeader(code)
	}
}

// ensureHooked sends the implied 200 through the commit hook before the
// first write or flush.
func (c *commitWriter) ensureHooked() {
	if !c.hooked {
		c.WriteHeader(http.StatusOK)
	}
}

func (c *commitWriter) Write(p []byte) (int, error) {
	c.ensureHooked()
	if c.swallow {
		return len(p), nil
	}
	return c.inner.Write(p)
}

func (c *commitWriter) ReadFrom(r io.Reader) (int64, error) {
	c.ensureHooked()
	if c.swallow {
		return io.Copy(io.Discard, r)
	}
	if rf, ok := c.inner.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{c.inner}, r)
}

// FlushError sends the headers through the commit hook first, so a handler
// that flushes before writing still saves its session.
func (c *commitWriter) FlushError() error {
	c.ensureHooked()
	if c.swallow {
		return nil
	}
	return http.NewResponseController(c.inner).Flush()
}

func (c *commitWriter) beforeHeaders() bool {
	s, rq := c.s, c.rq
	if s.drainUnread(rq.st) {
		s.tooLarge(c.inner, rq, msgPostTooLarge)
		return false
	}
	if rq.Session == nil || rq.st.noSession {
		return true
	}
	if storesCurrentURL(rq.R) {
		rq.Session.SetPreviousURL(currentURL(rq))
	}
	if err := s.d.Sessions.Commit(rq.R.Context(), c.inner, rq.Session, rq.HTTPS); err != nil {
		s.logError(rq, err)
		h := c.inner.Header()
		clear(h)
		setSecurityHeaders(h)
		s.respondError(c.inner, rq, http.StatusInternalServerError, "Server Error", nil)
		return false
	}
	return true
}

// storesCurrentURL is StartSession::storeCurrentUrl's condition for a
// matched row: GET, not ajax(), not prefetch().
func storesCurrentURL(r *http.Request) bool {
	if r.Method != http.MethodGet || r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		return false
	}
	for _, h := range []string{"X-Moz", "Purpose", "Sec-Purpose"} {
		if strings.EqualFold(r.Header.Get(h), "prefetch") {
			return false
		}
	}
	return true
}

// currentURL is Request::fullUrl as a path: the raw path without trailing
// slashes, and the query string normalized as Symfony's
// normalizeQueryString does (parsed, keys sorted, rebuilt RFC 3986).
func currentURL(rq *Request) string {
	p := strings.TrimRight(rq.st.rawPath, "/")
	if p == "" {
		p = "/"
	}
	if q := normalizeQuery(rq.R.URL.RawQuery); q != "" {
		return p + "?" + q
	}
	return p
}

func normalizeQuery(raw string) string {
	if raw == "" {
		return ""
	}
	in, _ := validate.ParseSymfonyQuery(raw, validate.DefaultLimits)
	entries := in.Entries()
	slices.SortStableFunc(entries, func(a, b validate.Entry) int { return phpKeyCompare(a.Key, b.Key) })
	var parts []string
	for _, e := range entries {
		parts = buildQuery(parts, rawURLEncode(e.Key), e.Value)
	}
	return strings.Join(parts, "&")
}

// phpKeyCompare is ksort's order of PHP array keys
// (php_array_key_compare_unstable_i): two integer keys compare as numbers,
// two string keys as zendi_smart_strcmp (as numbers when both are numeric
// strings), and an integer with a string as zend_compare (as numbers when the
// string is numeric, else as strings).
func phpKeyCompare(a, b string) int {
	ai, aInt := arrayIntKey(a)
	bi, bInt := arrayIntKey(b)
	switch {
	case aInt && bInt:
		return cmp.Compare(ai, bi)
	case aInt:
		return compareLongToString(ai, b)
	case bInt:
		return -compareLongToString(bi, a)
	}
	return smartStrcmp(a, b)
}

// arrayIntKey reports whether PHP stores s as an integer array key: a
// canonical decimal integer in range.
func arrayIntKey(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && strconv.FormatInt(n, 10) == s
}

// compare_longs_to_string.
func compareLongToString(l int64, s string) int {
	switch n := phpNumeric(s); {
	case n.isLong:
		return cmp.Compare(l, n.l)
	case n.ok:
		return cmp.Compare(float64(l), n.d)
	}
	return strings.Compare(strconv.FormatInt(l, 10), s)
}

// zendi_smart_strcmp.
func smartStrcmp(a, b string) int {
	na, nb := phpNumeric(a), phpNumeric(b)
	if !na.ok || !nb.ok || na.oflow != 0 && na.oflow == nb.oflow && na.d-nb.d == 0 {
		return strings.Compare(a, b)
	}
	if na.isLong && nb.isLong {
		return cmp.Compare(na.l, nb.l)
	}
	da, db := na.d, nb.d
	switch {
	case na.isLong:
		if nb.oflow != 0 {
			return -nb.oflow
		}
		da = float64(na.l)
	case nb.isLong:
		if na.oflow != 0 {
			return na.oflow
		}
		db = float64(nb.l)
	case da == db && math.IsInf(da, 0):
		return strings.Compare(a, b)
	}
	return cmp.Compare(da, db)
}

// numeric is what is_numeric_string found in a string.
type numeric struct {
	ok, isLong bool
	l          int64
	d          float64
	oflow      int // an integer past int64's range: its sign
}

// phpNumericRE is PHP 8's numeric string: optional leading and trailing
// whitespace around a decimal integer or float, exponent allowed.
var phpNumericRE = regexp.MustCompile(`^[ \t\n\r\v\f]*([+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)[ \t\n\r\v\f]*$`)

// phpNumeric is is_numeric_string without errors allowed.
func phpNumeric(s string) numeric {
	m := phpNumericRE.FindStringSubmatch(s)
	if m == nil {
		return numeric{}
	}
	num := m[1]
	d, _ := strconv.ParseFloat(num, 64)
	if !strings.ContainsAny(num, ".eE") {
		if l, err := strconv.ParseInt(num, 10, 64); err == nil {
			return numeric{ok: true, isLong: true, l: l}
		}
		oflow := 1
		if num[0] == '-' {
			oflow = -1
		}
		return numeric{ok: true, d: d, oflow: oflow}
	}
	return numeric{ok: true, d: d}
}

// buildQuery is http_build_query with PHP_QUERY_RFC3986.
func buildQuery(parts []string, key string, v validate.Value) []string {
	switch v.Kind {
	case validate.KindNull, validate.KindFile:
		return parts
	case validate.KindBool:
		if v.Bool {
			return append(parts, key+"=1")
		}
		return append(parts, key+"=0")
	case validate.KindMap:
		for _, e := range v.Map.Entries() {
			parts = buildQuery(parts, key+"%5B"+rawURLEncode(e.Key)+"%5D", e.Value)
		}
		return parts
	}
	return append(parts, key+"="+rawURLEncode(v.Str))
}

// rawURLEncode is PHP's rawurlencode.
func rawURLEncode(s string) string { return static.RawURLEncode(s, "") }

// ExpectsJSON is Laravel's expectsJson(): (ajax and not pjax and accepts
// any content type) or wantsJson.
func ExpectsJSON(r *http.Request) bool {
	acceptable := acceptableContentTypes(r.Header.Get("Accept"))
	ajax := r.Header.Get("X-Requested-With") == "XMLHttpRequest"
	pjax := r.Header.Get("X-PJAX")
	anyType := len(acceptable) == 0 || acceptable[0] == "*/*" || acceptable[0] == "*"
	return (ajax && (pjax == "" || pjax == "0") && anyType) || wantsJSON(acceptable)
}

func wantsJSON(acceptable []string) bool {
	if len(acceptable) == 0 {
		return false
	}
	first := strings.ToLower(acceptable[0])
	return strings.Contains(first, "/json") || strings.Contains(first, "+json")
}

type acceptItem struct {
	key     string
	quality float64
	index   int
}

// acceptableContentTypes is Request::getAcceptableContentTypes: the
// canonical keys of AcceptHeader::fromString, sorted by quality, then by
// position.
func acceptableContentTypes(header string) []string {
	var items []acceptItem
	pos := map[string]int{}
	index := 0
	for _, raw := range splitHeader(strings.TrimSpace(header), ',') {
		segs := splitHeader(raw, ';')
		if len(segs) == 0 {
			continue
		}
		value, _, _ := splitAttr(segs[0])
		quality := 1.0
		var names []string
		attrs := map[string]string{}
		for _, seg := range segs[1:] {
			name, val, ok := splitAttr(seg)
			name = strings.ToLower(name)
			if !ok {
				val = "1"
			}
			if name == "q" {
				quality = phpFloat(val)
				continue
			}
			if _, seen := attrs[name]; !seen {
				names = append(names, name)
			}
			attrs[name] = val
		}
		slices.Sort(names)
		key := value
		for _, n := range names {
			v := attrs[n]
			if strings.ContainsAny(v, " \t\r\n\v\f;,=") {
				v = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
			}
			key += ";" + n + "=" + v
		}
		it := acceptItem{key: key, quality: quality, index: index}
		index++
		if i, ok := pos[key]; ok {
			items[i] = it
			continue
		}
		pos[key] = len(items)
		items = append(items, it)
	}
	slices.SortStableFunc(items, func(a, b acceptItem) int {
		switch {
		case a.quality > b.quality:
			return -1
		case a.quality < b.quality:
			return 1
		}
		return a.index - b.index
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.key
	}
	return out
}

// splitHeader splits on sep outside quoted strings and trims each piece,
// dropping empty ones (HeaderUtils::split for one separator).
func splitHeader(s string, sep byte) []string {
	var out []string
	start, quoted := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case !quoted && c == sep:
			if p := strings.TrimSpace(s[start:i]); p != "" {
				out = append(out, p)
			}
			start = i + 1
		}
	}
	if p := strings.TrimSpace(s[start:]); p != "" {
		out = append(out, p)
	}
	return out
}

// splitAttr splits name=value at the first unquoted "=", unquoting both.
func splitAttr(s string) (string, string, bool) {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case !quoted && c == '=':
			return unquote(strings.TrimSpace(s[:i])), unquote(strings.TrimSpace(s[i+1:])), true
		}
	}
	return unquote(s), "", false
}

var unquoteRE = regexp.MustCompile(`\\(.)|"`)

func unquote(s string) string { return unquoteRE.ReplaceAllString(s, "$1") }

var floatPrefix = regexp.MustCompile(`^[ \t\n\r\v\f]*[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?`)

// phpFloat is PHP's (float) cast of a string: its leading number, else 0.
func phpFloat(s string) float64 {
	m := floatPrefix.FindString(s)
	f, _ := strconv.ParseFloat(strings.TrimSpace(m), 64)
	return f
}
