package netguard

import (
	"net/netip"
	"strings"
)

// ValidURL is PHP's filter_var($s, FILTER_VALIDATE_URL), which the screenshot
// library asks before it gives a URL to the browser. It is narrower than what
// PHP's HTTP client sends: no byte outside a fixed ASCII list, and only host
// names of letters, digits and inner hyphens.
func ValidURL(s string) bool {
	for i := range len(s) {
		if !isAlnum(s[i]) && !strings.Contains("$-_.+!*'(),{}|\\^~[]`<>#%\";/?:@&=", s[i:i+1]) {
			return false
		}
	}
	p, ok := parseURL(s)
	if !ok || !p.hasScheme {
		return false
	}
	if scheme := asciiLower(p.scheme); scheme == "http" || scheme == "https" {
		if !p.hasHost || !validDomain(p.host) {
			return false
		}
	}
	if !p.hasHost && p.scheme != "mailto" && p.scheme != "news" && p.scheme != "file" {
		return false
	}
	return (!p.hasUser || validUserinfo(p.user)) && (!p.hasPass || validUserinfo(p.pass))
}

// validDomain is a bracketed IPv6 address or a host name.
func validDomain(host string) bool {
	if len(host) > 1 && host[0] == '[' && host[len(host)-1] == ']' {
		addr, err := netip.ParseAddr(host[1 : len(host)-1])
		return err == nil && addr.Is6() && addr.Zone() == ""
	}
	// One trailing dot does not count.
	name := strings.TrimSuffix(host, ".")
	if len(name) > 253 || !isAlnum(host[0]) {
		return false
	}
	label := 0
	for i := range len(name) {
		if name[i] == '.' {
			if i+1 < len(host) && host[i+1] == '.' || !isAlnum(host[i-1]) || i+1 >= len(host) || !isAlnum(host[i+1]) {
				return false
			}
			label = 0
			continue
		}
		// A hyphen may not end the host, though it may come before the
		// trailing dot.
		if label++; label > 63 || !isAlnum(name[i]) && (name[i] != '-' || i+1 == len(host)) {
			return false
		}
	}
	return true
}

func validUserinfo(s string) bool {
	for i := 0; i < len(s); i++ {
		switch {
		case isAlnum(s[i]) || strings.IndexByte("-._~!$&'()*+,;=:", s[i]) >= 0:
		// The first digit of an escape must be a decimal one.
		case isPercentTriplet(s, i) && isDigit(s[i+1]):
			i += 2
		default:
			return false
		}
	}
	return true
}
