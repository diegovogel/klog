package auth_test

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// coreRememberService is a Service that only encodes and checks remember
// cookies, under keys.
func coreRememberService(keys ...[]byte) *auth.Service {
	return auth.New(auth.Options{Now: time.Now, Rand: bytes.NewReader(nil), RememberKeys: keys})
}

func coreRememberKey(t testing.TB) []byte { return coreKey(t).Subkey(secret.LabelRemember) }

var coreRememberUser = store.User{ID: 42, Password: "$2y$04$" + strings.Repeat("p", 53), RememberToken: store.NewText(strings.Repeat("t", 60))}

func TestRemember_RoundTrip(t *testing.T) {
	svc := coreRememberService(coreRememberKey(t))
	v := svc.RememberValue(coreRememberUser)
	if !strings.HasPrefix(v, "42|") || len(v) != len("42|")+43 {
		t.Fatalf("cookie = %q", v)
	}
	id, mac, ok := svc.ParseRemember(v)
	if !ok || id != 42 {
		t.Fatalf("ParseRemember = %d, %v", id, ok)
	}
	if ok, previous := svc.RememberMatches(coreRememberUser, mac); !ok || previous {
		t.Fatalf("RememberMatches = %v, %v", ok, previous)
	}
}

func TestRemember_VoidedByTokenPasswordOrUser(t *testing.T) {
	svc := coreRememberService(coreRememberKey(t))
	_, mac, _ := svc.ParseRemember(svc.RememberValue(coreRememberUser))
	for name, u := range map[string]store.User{
		"cycled token":  {ID: 42, Password: coreRememberUser.Password, RememberToken: store.NewText("other")},
		"new password":  {ID: 42, Password: "$2y$04$other", RememberToken: coreRememberUser.RememberToken},
		"another user":  {ID: 43, Password: coreRememberUser.Password, RememberToken: coreRememberUser.RememberToken},
		"same, matches": coreRememberUser,
	} {
		ok, _ := svc.RememberMatches(u, mac)
		if ok != (name == "same, matches") {
			t.Errorf("%s: RememberMatches = %v", name, ok)
		}
	}
}

func TestRemember_PreviousKeyAccepted(t *testing.T) {
	old, current := coreRememberKey(t), coreRememberKey(t)
	issued := coreRememberService(old).RememberValue(coreRememberUser)
	_, mac, _ := coreRememberService(old).ParseRemember(issued)

	rotated := coreRememberService(current, old)
	if ok, previous := rotated.RememberMatches(coreRememberUser, mac); !ok || !previous {
		t.Fatalf("a cookie under the previous key: %v, %v; want accepted under a previous key", ok, previous)
	}
	reissued := rotated.RememberValue(coreRememberUser)
	_, mac2, _ := rotated.ParseRemember(reissued)
	if ok, previous := rotated.RememberMatches(coreRememberUser, mac2); reissued == issued || !ok || previous {
		t.Fatalf("re-issued cookie: %v, %v", ok, previous)
	}
	if ok, _ := coreRememberService(current).RememberMatches(coreRememberUser, mac); ok {
		t.Fatal("a cookie under a key no longer configured was accepted")
	}
}

// TestRemember_EmptyStoredTokenRefused: retrieveByToken refuses a user
// whose remember_token PHP calls falsy, even with a MAC computed over it.
func TestRemember_EmptyStoredTokenRefused(t *testing.T) {
	svc := coreRememberService(coreRememberKey(t))
	for _, tok := range []store.Text{{}, store.NewText(""), store.NewText("0")} {
		u := store.User{ID: 42, Password: coreRememberUser.Password, RememberToken: tok}
		_, mac, ok := svc.ParseRemember(svc.RememberValue(u))
		if !ok {
			t.Fatal("cookie does not parse")
		}
		if ok, _ := svc.RememberMatches(u, mac); ok {
			t.Errorf("stored token %+v: accepted", tok)
		}
	}
}

func TestRemember_ParseRefusesNonCanonical(t *testing.T) {
	svc := coreRememberService(coreRememberKey(t))
	good := svc.RememberValue(coreRememberUser)
	_, macPart, _ := strings.Cut(good, "|")
	for _, v := range []string{
		"", "42", "42|", "|" + macPart, "0|" + macPart, "-1|" + macPart, "+42|" + macPart, "042|" + macPart,
		" 42|" + macPart, "42 |" + macPart, "42|" + macPart + "=", "42|" + macPart + "\n", "42|" + macPart[:42],
		"42|" + macPart + "A", "42|" + strings.ReplaceAll(macPart, "-", "+"), "42|" + macPart + "|x",
		"9223372036854775808|" + macPart, "42|" + strings.Repeat("A", 44),
	} {
		if v == good {
			continue
		}
		if id, _, ok := svc.ParseRemember(v); ok {
			t.Errorf("ParseRemember(%q) accepted id %d", v, id)
		}
	}
	if _, _, ok := svc.ParseRemember(strconv.FormatInt(1<<62, 10) + "|" + macPart); !ok {
		t.Error("a large id was refused")
	}
}
