package netguard

import (
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This is guzzlehttp/guzzle's CookieJar and SetCookie as PHP's client uses
// them: cookies last for one request and its redirects. net/http/cookiejar
// reads values, defaults the path and matches domains differently, so a site
// that sets a cookie and redirects would answer Go with another page.

const (
	maxSetCookieLength  = 8190
	maxSetCookies       = 50
	maxSentCookies      = 150
	maxCookieHeaderSize = 8190
)

// phpSpace is what SetCookie trims.
const phpSpace = " \n\r\t\x00\x0B"

type cookie struct {
	name, value, domain, path string

	hostOnly, secure, httpOnly, discard bool

	// expires tells two cookies apart: the Expires time, or the Max-Age.
	expires string
	expired bool
}

type cookieJar []cookie

// parseCookie is SetCookie::fromString.
func parseCookie(header string) cookie {
	c := cookie{path: "/"}
	pieces := strings.Split(header, ";")
	for i := range pieces {
		pieces[i] = strings.Trim(pieces[i], phpSpace)
	}
	if !strings.Contains(pieces[0], "=") {
		return cookie{}
	}
	var maxAge *int64
	var expires *int64
	for i, piece := range pieces {
		// array_filter drops what PHP reads as false.
		if piece == "" || piece == "0" {
			continue
		}
		key, value, hasValue := strings.Cut(piece, "=")
		key, value = strings.Trim(key, phpSpace), strings.Trim(value, phpSpace)
		if i == 0 {
			c.name, c.value = key, value
			continue
		}
		set := !hasValue || (value != "" && value != "0")
		// An attribute with no value is true, which as a string is "1".
		text := value
		if !hasValue {
			text = "1"
		}
		switch asciiLower(key) {
		case "domain":
			c.domain = text
		case "path":
			c.path = text
		case "max-age":
			if n, ok := cookieNumber(value); hasValue && ok {
				maxAge = &n
			}
		case "expires":
			expires = nil
			if at, ok := cookieTime(text); hasValue && ok {
				expires = &at
			}
		case "secure":
			c.secure = c.secure || set
		case "discard":
			c.discard = c.discard || set
		case "httponly":
			c.httpOnly = c.httpOnly || set
		}
	}
	switch {
	// Max-Age counts only without an Expires, or with one of 0.
	case maxAge != nil && (expires == nil || *expires == 0):
		c.expires, c.expired = "a"+strconv.FormatInt(*maxAge, 10), *maxAge <= 0
	case expires != nil:
		past := *expires < 1<<40 && time.Until(time.Unix(*expires+1, 0)) <= 0
		c.expires, c.expired = strconv.FormatInt(*expires, 10), past || (maxAge != nil && *maxAge <= 0)
	}
	return c
}

// cookieNumber is is_numeric and the (int) of the value.
func cookieNumber(s string) (int64, bool) {
	if strings.Trim(s, "0123456789+-.eE") != "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return int64(max(min(f, 1<<62), -1<<62)), true
}

// cookieTime reads an Expires value: a number, or the dates servers send, as
// PHP's strtotime reads them. strtotime reads more (relative words and other
// free forms), and a cookie with such a date is kept (register D95).
func cookieTime(s string) (int64, bool) {
	if n, ok := cookieNumber(s); ok {
		return n, true
	}
	if m := cookieDate.FindStringSubmatch(s); m != nil {
		return cookieDateTime(m)
	}
	for _, layout := range []string{time.ANSIC, time.RFC3339, time.DateTime, time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Unix(), true
		}
	}
	return 0, false
}

// cookieDate is day, month and year in that order, with spaces or dashes: the
// weekday, the time and the zone are each optional.
var cookieDate = regexp.MustCompile(`(?i)^(?:[a-z]+,?\s*)?(\d{1,2})[ -]+([a-z]+)[ -]+(\d{4}|\d{2})` +
	`(?:\s+(\d{1,2}):(\d{1,2})(?::(\d{1,2}))?)?(?:\s*[a-z]{1,4})?(?:\s*([+-])(\d\d):?(\d\d))?$`)

// cookieDateTime is the time of a cookieDate match. A zone's name other than
// an offset is read as UTC, as the servers that send one mean.
func cookieDateTime(m []string) (int64, bool) {
	month := time.January
	for ; month <= time.December; month++ {
		name := month.String()
		if strings.EqualFold(m[2], name) || strings.EqualFold(m[2], name[:3]) ||
			(month == time.September && strings.EqualFold(m[2], "Sept")) {
			break
		}
	}
	var n [10]int
	for _, i := range []int{1, 3, 4, 5, 6, 8, 9} {
		n[i], _ = strconv.Atoi(m[i])
	}
	day, year, hour, minute, second := n[1], n[3], n[4], n[5], n[6]
	if month > time.December || day < 1 || day > 31 || hour > 24 || minute > 59 || second > 60 {
		return 0, false
	}
	if len(m[3]) == 2 {
		if year += 1900; year < 1970 {
			year += 100
		}
	}
	offset := int64(n[8]*3600 + n[9]*60)
	if m[7] == "-" {
		offset = -offset
	}
	return time.Date(year, month, day, hour, minute, second, 0, time.UTC).Unix() - offset, true
}

// extract is CookieJar::extractCookies for the response to t.
func (j *cookieJar) extract(t target, headers []string) {
	accepted := 0
	for _, header := range headers {
		if len(header) > maxSetCookieLength {
			continue
		}
		c := parseCookie(header)
		if c.domain == "" || (strings.HasSuffix(c.domain, ".") && strings.Trim(c.domain, ".") != "") {
			c.domain, c.hostOnly = t.host, true
		}
		if !strings.HasPrefix(c.path, "/") {
			c.path = "/"
			if i := strings.LastIndexByte(t.path, '/'); i > 0 && strings.HasPrefix(t.path, "/") {
				c.path = t.path[:i]
			}
		}
		if !c.matchesDomain(t.host) {
			continue
		}
		if j.set(c) {
			if accepted++; accepted == maxSetCookies {
				return
			}
		}
	}
}

// set is CookieJar::setCookie.
func (j *cookieJar) set(c cookie) bool {
	if c.name == "" {
		return false
	}
	invalidName := strings.ContainsFunc(c.name, func(r rune) bool {
		return r <= 0x20 || r == 0x7F || strings.ContainsRune(`"(),/:;<=>?@\{}`, r)
	})
	if invalidName || strings.TrimLeft(strings.Trim(c.domain, phpSpace), ".") == "" {
		if c.value == "" {
			j.remove(c)
		}
		return false
	}
	if c.expired {
		j.remove(c)
		return false
	}
	for i := 0; i < len(*j); i++ {
		old := (*j)[i]
		if old.path != c.path || old.domain != c.domain || old.hostOnly != c.hostOnly || old.name != c.name {
			continue
		}
		if old == c {
			return false
		}
		*j = slices.Delete(*j, i, i+1)
		i--
	}
	*j = append(*j, c)
	return true
}

func (j *cookieJar) remove(c cookie) {
	*j = slices.DeleteFunc(*j, func(old cookie) bool {
		return old.name == c.name && old.path == c.path && old.hostOnly == c.hostOnly &&
			asciiLower(strings.TrimPrefix(old.domain, ".")) == asciiLower(strings.TrimPrefix(c.domain, "."))
	})
}

// header is the Cookie field for a request to t, "" for none.
func (j cookieJar) header(t target) string {
	path := t.path
	if path == "" {
		path = "/"
	}
	var values []string
	size := len("Cookie: ")
	for _, c := range j {
		if !c.matchesPath(path) || !c.matchesDomain(t.host) || (c.secure && t.scheme != "https") {
			continue
		}
		size += len(c.name) + 1 + len(c.value)
		if len(values) > 0 {
			size += len("; ")
		}
		if size > maxCookieHeaderSize {
			break
		}
		values = append(values, c.name+"="+c.value)
		if len(values) == maxSentCookies {
			break
		}
	}
	return strings.Join(values, "; ")
}

func (c cookie) matchesPath(path string) bool {
	if c.path == "/" || c.path == path {
		return true
	}
	rest, ok := strings.CutPrefix(path, c.path)
	return ok && (strings.HasSuffix(c.path, "/") || strings.HasPrefix(rest, "/"))
}

func (c cookie) matchesDomain(host string) bool {
	host = asciiLower(host)
	domain := asciiLower(c.domain)
	if c.hostOnly {
		return host == domain
	}
	domain = strings.TrimPrefix(domain, ".")
	switch {
	case domain == "":
		return false
	case host == domain:
		return true
	case strings.Contains(domain, "%") || isNumericHost(domain):
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	return strings.HasSuffix(host, "."+domain)
}

// isNumericHost is SetCookie::isIpAddressOrNumericHost.
func isNumericHost(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if a, err := netip.ParseAddr(host); err == nil && a.Zone() == "" {
		return true
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	return numericIPv4Shape(strings.TrimRight(host, "."))
}
