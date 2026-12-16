package auth_test

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
)

// FuzzRememberCookie: parsing never panics; a value is accepted only when
// encoding what it parsed gives the same bytes back; and a valid cookie
// with any one bit flipped is refused, by the parser or by the MAC.
func FuzzRememberCookie(f *testing.F) {
	svc := coreRememberService(coreRememberKey(f))
	good := svc.RememberValue(coreRememberUser)
	for _, seed := range []string{good, "", "1|", "42|" + strings.Repeat("A", 43), "0|x", "+1|AAAA", good + "\n"} {
		f.Add(seed, uint(0))
	}
	f.Fuzz(func(t *testing.T, v string, bit uint) {
		if id, mac, ok := svc.ParseRemember(v); ok {
			if again := strconv.FormatInt(id, 10) + "|" + base64.RawURLEncoding.EncodeToString(mac); again != v {
				t.Fatalf("accepted %q, which encodes back as %q", v, again)
			}
		}
		b := []byte(good)
		b[int(bit/8)%len(b)] ^= 1 << (bit % 8)
		flipped := string(b)
		id, mac, ok := svc.ParseRemember(flipped)
		if !ok {
			return
		}
		u := coreRememberUser
		u.ID = id
		if ok, _ := svc.RememberMatches(u, mac); ok {
			t.Fatalf("a one-bit change %q of %q still matches", flipped, good)
		}
	})
}
