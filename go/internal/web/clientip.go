package web

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// stepClientIP is 2.6: the client IP and whether the request is HTTPS.
func (s *Server) stepClientIP(_ http.ResponseWriter, rq *Request) error {
	rq.ClientIP, rq.HTTPS = s.clientIP(rq.R)
	return nil
}

func (s *Server) trustedProxy(a netip.Addr) bool {
	a = a.Unmap()
	return slices.ContainsFunc(s.d.Config.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(a) })
}

// clientIP ports Symfony's Request::getClientIp (getClientIps with
// normalizeAndFilterClientIps) and isSecure for a trusted peer.
func (s *Server) clientIP(r *http.Request) (netip.Addr, bool) {
	https := r.TLS != nil
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || !s.trustedProxy(peer) {
		return peer, https
	}
	if proto := strings.TrimSpace(strings.SplitN(r.Header.Get("X-Forwarded-Proto"), ",", 2)[0]); proto != "" {
		switch strings.ToLower(proto) {
		case "https", "on", "ssl", "1":
			https = true
		}
	}
	var chain []string
	if v := r.Header.Values("X-Forwarded-For"); len(v) > 0 {
		for _, e := range strings.Split(strings.Join(v, ","), ",") {
			chain = append(chain, strings.TrimSpace(e))
		}
	}
	chain = append(chain, peer.String())
	var untrusted []netip.Addr
	var firstTrusted netip.Addr
	for _, e := range chain {
		if i := strings.IndexByte(e, '.'); i > 0 {
			if j := strings.IndexByte(e, ':'); j > 0 {
				e = e[:j]
			}
		} else if strings.HasPrefix(e, "[") {
			if j := strings.IndexByte(e[1:], ']'); j >= 0 {
				e = e[1 : j+1]
			} else if len(e) >= 2 {
				e = e[1 : len(e)-1]
			}
		}
		a, err := netip.ParseAddr(e)
		if err != nil || a.Zone() != "" {
			continue
		}
		if s.trustedProxy(a) {
			if !firstTrusted.IsValid() {
				firstTrusted = a
			}
			continue
		}
		untrusted = append(untrusted, a)
	}
	if len(untrusted) > 0 {
		return untrusted[len(untrusted)-1], https
	}
	return firstTrusted, https
}
