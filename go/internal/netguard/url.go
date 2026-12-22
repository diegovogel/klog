package netguard

import (
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This is the URL handling of PHP's HTTP client, which decides where a request
// goes: parse_url and guzzlehttp/psr7. net/url differs from both (it rejects
// hosts they accept and escapes differently), so it only carries the result.

// urlParts is what PHP's parse_url returns; has* is isset().
type urlParts struct {
	scheme, user, pass, host, path, query, fragment string
	port                                            int

	hasScheme, hasUser, hasPass, hasHost, hasPort, hasPath, hasQuery, hasFragment bool
}

// parseURL ports php_url_parse_ex2 (ext/standard/url.c). Unlike PHP it leaves
// control characters in the parts.
func parseURL(s string) (urlParts, bool) {
	var p urlParts
	end := len(s)
	start := 0
	colon := strings.IndexByte(s, ':')

	slashes := func(at int) bool { return at+1 < end && s[at] == '/' && s[at+1] == '/' }

	// What follows the scheme check: a port, a host or only a path.
	const (
		tryPort = iota
		host
		path
	)
	var next int
	switch {
	case colon > 0:
		valid := true
		for i := range colon {
			if c := s[i]; !isAlnum(c) && c != '+' && c != '.' && c != '-' {
				valid = false
				break
			}
		}
		if !valid {
			switch {
			case colon+1 < end && colon < indexAnyOrLen(s, "?#"):
				next = tryPort
			case slashes(start):
				start += 2
				next = host
			default:
				next = path
			}
			break
		}
		if colon+1 == end {
			p.scheme, p.hasScheme = s[:colon], true
			return p, true
		}
		if s[colon+1] != '/' {
			// a.com:80 is a host and port; mailto:x is a scheme and path.
			i := colon + 1
			for i < end && isDigit(s[i]) {
				i++
			}
			if (i == end || s[i] == '/') && i-colon < 7 {
				next = tryPort
				break
			}
			p.scheme, p.hasScheme = s[:colon], true
			start, next = colon+1, path
			break
		}
		p.scheme, p.hasScheme = s[:colon], true
		if colon+2 < end && s[colon+2] == '/' {
			start, next = colon+3, host
			if strings.EqualFold(p.scheme, "file") && colon+3 < end && s[colon+3] == '/' {
				if colon+5 < end && s[colon+5] == ':' {
					start = colon + 4
				}
				next = path
			}
		} else {
			start, next = colon+1, path
		}
	case colon == 0:
		next = tryPort
	case slashes(start):
		start += 2
		next = host
	default:
		next = path
	}

	if next == tryPort {
		from := colon + 1
		i := from
		for i < end && i-from < 6 && isDigit(s[i]) {
			i++
		}
		switch {
		case i > from && i-from < 6 && (i == end || s[i] == '/'):
			port, ok := parsePort(s[from:i])
			if !ok {
				return urlParts{}, false
			}
			p.port, p.hasPort = port, true
			if slashes(start) {
				start += 2
			}
			next = host
		case i == from && i == end:
			return urlParts{}, false
		case slashes(start):
			start += 2
			next = host
		default:
			next = path
		}
	}

	if next == host {
		e := start + indexAnyOrLen(s[start:], "/?#")
		if at := strings.LastIndexByte(s[start:e], '@'); at >= 0 {
			info := s[start : start+at]
			p.user, p.hasUser = info, true
			if user, pass, ok := strings.Cut(info, ":"); ok {
				p.user, p.pass, p.hasPass = user, pass, true
			}
			start += at + 1
		}
		hostEnd := e
		if !(start < end && s[start] == '[' && e > 0 && s[e-1] == ']') {
			if i := strings.LastIndexByte(s[start:e], ':'); i >= 0 {
				hostEnd = start + i
				if !p.hasPort {
					switch digits := s[hostEnd+1 : e]; {
					case len(digits) > 5:
						return urlParts{}, false
					case len(digits) > 0:
						port, ok := parsePort(digits)
						if !ok {
							return urlParts{}, false
						}
						p.port, p.hasPort = port, true
					}
				}
			}
		}
		if hostEnd-start < 1 {
			return urlParts{}, false
		}
		p.host, p.hasHost = s[start:hostEnd], true
		if e == end {
			return p, true
		}
		start = e
	}

	rest := s[start:]
	if before, after, ok := strings.Cut(rest, "#"); ok {
		rest, p.fragment, p.hasFragment = before, after, true
	}
	if before, after, ok := strings.Cut(rest, "?"); ok {
		rest, p.query, p.hasQuery = before, after, true
	}
	if rest != "" || start == end {
		p.path, p.hasPath = rest, true
	}
	return p, true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isAlnum(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func indexAnyOrLen(s, chars string) int {
	if i := strings.IndexAny(s, chars); i >= 0 {
		return i
	}
	return len(s)
}

// parsePort is strtol over a port: space, a sign and digits, the rest ignored.
func parsePort(s string) (int, bool) {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	from := i
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	if i == from {
		return 0, false
	}
	n, err := strconv.Atoi(s[:i])
	return n, err == nil && n >= 0 && n <= 65535
}

// target is a GuzzleHttp\Psr7\Uri. port is -1 when there is none.
type target struct {
	scheme, userinfo, host string
	port                   int
	path, query, fragment  string
}

var defaultPorts = map[string]int{
	"http": 80, "https": 443, "ftp": 21, "gopher": 70, "nntp": 119, "news": 119,
	"telnet": 23, "tn3270": 23, "imap": 143, "pop": 110, "ldap": 389,
}

func (t *target) dropDefaultPort() {
	if p, ok := defaultPorts[t.scheme]; ok && p == t.port {
		t.port = -1
	}
}

// parseTarget is new Psr7\Uri($s).
func parseTarget(s string) (target, error) {
	parts, ok := psr7Parts(s)
	if !ok {
		return target{}, ErrBadURL
	}
	t := target{port: -1, scheme: asciiLower(parts.scheme), host: asciiLower(parts.host)}
	if !validHost(t.host) {
		return target{}, ErrBadURL
	}
	if parts.hasUser {
		t.userinfo = escapeComponent(parts.user, "")
	}
	if parts.hasPass {
		t.userinfo += ":" + escapeComponent(parts.pass, "")
	}
	if parts.hasPort {
		t.port = parts.port
	}
	t.path = escapeComponent(parts.path, ":@/")
	t.query = escapeComponent(parts.query, ":@/?")
	t.fragment = escapeComponent(parts.fragment, ":@/?")
	t.dropDefaultPort()
	return t, nil
}

// psr7Parts is Uri::parse.
func psr7Parts(s string) (urlParts, bool) {
	var p urlParts
	if s == "" {
		return p, true
	}
	if s[0] != '/' && s[0] != '?' && s[0] != '#' && !strings.Contains(s[:indexAnyOrLen(s, "/?#")], ":") {
		if before, after, ok := strings.Cut(s, "#"); ok {
			s, p.fragment = before, after
		}
		if before, after, ok := strings.Cut(s, "?"); ok {
			s, p.query = before, after
		}
		p.path = s
		return p, true
	}
	prefix, rest, ok := cutIPv6Prefix(s)
	if !ok || !utf8.ValidString(rest) {
		return p, false
	}
	// parse_url sees only the delimiters; everything else is encoded.
	encoded := prefix + encodeForParsing(rest)
	placeholder := ""
	if strings.HasPrefix(encoded, "/") {
		placeholder = "x:"
	}
	p, ok = parseURL(placeholder + encoded)
	if !ok {
		return p, false
	}
	if placeholder != "" {
		p.scheme, p.hasScheme = "", false
	}
	for _, v := range []*string{&p.scheme, &p.user, &p.pass, &p.host, &p.path, &p.query, &p.fragment} {
		*v = urlDecode(*v)
	}
	return p, true
}

// cutIPv6Prefix splits off "scheme://[...]", which must be followed by nothing,
// a port, a path, a query or a fragment.
func cutIPv6Prefix(s string) (prefix, rest string, ok bool) {
	i := 0
	for i < len(s) && (isAlnum(s[i]) || s[i] == '+' || s[i] == '.' || s[i] == '-') {
		i++
	}
	if i == 0 || !strings.HasPrefix(s[i:], "://[") {
		return "", s, true
	}
	from := i + len("://[")
	j := from
	for j < len(s) && s[j] > 0x20 && s[j] != 0x7F && !strings.ContainsRune("]/?#@", rune(s[j])) {
		j++
	}
	if j == from || j == len(s) || s[j] != ']' {
		return "", s, true
	}
	prefix, rest = s[:j+1], s[j+1:]
	after := rest
	if strings.HasPrefix(after, ":") {
		after = strings.TrimLeft(after[1:], "0123456789")
	}
	return prefix, rest, after == "" || strings.ContainsRune("/?#", rune(after[0]))
}

const hexDigits = "0123456789ABCDEF"

func writeEscaped(b *strings.Builder, c byte) {
	b.WriteByte('%')
	b.WriteByte(hexDigits[c>>4])
	b.WriteByte(hexDigits[c&15])
}

// encodeForParsing is urlencode() on every run without a delimiter.
func encodeForParsing(s string) string {
	var b strings.Builder
	for i := range len(s) {
		switch c := s[i]; {
		case isAlnum(c) || strings.IndexByte("-_.:/@?&=#", c) >= 0:
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			writeEscaped(&b, c)
		}
	}
	return b.String()
}

func isHex(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func isPercentTriplet(s string, i int) bool {
	return s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2])
}

// urlDecode is PHP's urldecode: a % that starts no escape stays.
func urlDecode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case isPercentTriplet(s, i):
			n, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b.WriteByte(byte(n))
			i += 2
		case s[i] == '+':
			b.WriteByte(' ')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// escapeComponent percent-encodes what a component may not hold: anything but
// the unreserved and sub-delimiter characters, those of extra, and escapes.
func escapeComponent(s, extra string) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if isAlnum(c) || strings.IndexByte("_-.~!$&'()*+,;=", c) >= 0 || strings.IndexByte(extra, c) >= 0 ||
			isPercentTriplet(s, i) {
			b.WriteByte(c)
			continue
		}
		writeEscaped(&b, c)
	}
	return b.String()
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// validHost is Uri::assertValidHost.
func validHost(h string) bool {
	for i := range len(h) {
		if h[i] <= 0x20 || h[i] == 0x7F || strings.IndexByte(`/?#@\`, h[i]) >= 0 {
			return false
		}
	}
	if strings.ContainsAny(h, "[]") {
		return h[0] == '[' && strings.IndexByte(h, ']') == len(h)-1
	}
	return !strings.Contains(h, ":")
}

func (t target) authority() string {
	a := t.host
	if t.userinfo != "" {
		a = t.userinfo + "@" + a
	}
	if t.port >= 0 {
		a += ":" + strconv.Itoa(t.port)
	}
	return a
}

func (t target) String() string {
	var b strings.Builder
	if t.scheme != "" {
		b.WriteString(t.scheme + ":")
	}
	authority, path := t.authority(), t.path
	if authority != "" || t.scheme == "file" {
		b.WriteString("//" + authority)
	}
	if authority != "" && path != "" && path[0] != '/' {
		path = "/" + path
	}
	b.WriteString(path)
	if t.query != "" {
		b.WriteString("?" + t.query)
	}
	if t.fragment != "" {
		b.WriteString("#" + t.fragment)
	}
	return b.String()
}

// resolveTarget is Psr7\UriResolver::resolve (RFC 3986 5.2).
func resolveTarget(base, ref target) target {
	switch {
	case ref.String() == "":
		return base
	case ref.scheme != "":
		ref.path = removeDotSegments(ref.path)
		return ref
	case ref.authority() != "":
		ref.scheme = base.scheme
		ref.dropDefaultPort()
		ref.path = removeDotSegments(ref.path)
		return ref
	}
	t := base
	t.fragment = ref.fragment
	if ref.path == "" {
		if ref.query != "" {
			t.query = ref.query
		}
		return t
	}
	path := ref.path
	if path[0] != '/' {
		if base.authority() != "" && base.path == "" {
			path = "/" + path
		} else if i := strings.LastIndexByte(base.path, '/'); i >= 0 {
			path = base.path[:i+1] + path
		}
	}
	t.path, t.query = removeDotSegments(path), ref.query
	return t
}

// removeDotSegments is UriResolver::removeDotSegments.
func removeDotSegments(path string) string {
	if path == "" || path == "/" {
		return path
	}
	var out []string
	var last string
	for segment := range strings.SplitSeq(path, "/") {
		switch last = segment; segment {
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		case ".":
		default:
			out = append(out, segment)
		}
	}
	joined := strings.Join(out, "/")
	switch {
	case path[0] == '/' && !strings.HasPrefix(joined, "/"):
		joined = "/" + joined
	case joined != "" && (last == "." || last == ".."):
		joined += "/"
	}
	return joined
}

// wirePath is the path as libcurl sends it: escapes in uppercase, and dot
// segments removed even when a dot is written %2E.
func wirePath(path string) string {
	b := []byte(path)
	for i := range b {
		if isPercentTriplet(path, i) {
			copy(b[i+1:i+3], strings.ToUpper(path[i+1:i+3]))
		}
	}
	rest := strings.TrimPrefix(string(b), "/")
	segments := strings.Split(rest, "/")
	out := make([]string, 0, len(segments))
	for i, segment := range segments {
		last := i == len(segments)-1
		switch strings.ReplaceAll(segment, "%2E", ".") {
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		case ".":
		default:
			out = append(out, segment)
			continue
		}
		if last {
			out = append(out, "")
		}
	}
	return "/" + strings.Join(out, "/")
}

// request is the URL net/http sends: the same bytes, without the fragment and
// the userinfo.
func (t target) request() (*url.URL, error) {
	path := wirePath(t.path)
	plain, err := url.PathUnescape(path)
	if err != nil {
		return nil, ErrBadURL
	}
	host := t.host
	if t.port >= 0 {
		host += ":" + strconv.Itoa(t.port)
	}
	return &url.URL{Scheme: t.scheme, Host: host, Path: plain, RawPath: path, RawQuery: t.query}, nil
}
