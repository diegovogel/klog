package harness

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// Maintenance turns the instance's maintenance mode on or off, as the demo
// reset and a deploy do: `artisan down --retry=5` and `artisan up` on PHP,
// `klog maintenance on|off` on Go (architecture 8.4). It then checks that
// the marker is where that target keeps it, inside the instance folder, and
// that PHP wrote nothing into the checkout.
func (i *Instance) Maintenance(t testing.TB, on bool) {
	t.Helper()
	marker := filepath.Join(i.Root, "data", "maintenance")
	var checkout string
	if i.Target == TargetPHP {
		marker = filepath.Join(i.Root, "storage", "framework", "down")
		checkout = filepath.Join(i.tpl.repo, "storage", "framework", "down")
	}
	checkoutBefore := exists(checkout)

	if on {
		i.command(t, "down", "--retry=5")
	} else {
		i.command(t, "up")
	}

	if got := exists(marker); got != on {
		t.Fatalf("maintenance %v: %s exists = %v", on, marker, got)
	}
	if checkout != "" && exists(checkout) && !checkoutBefore {
		t.Fatalf("artisan wrote %s in the checkout", checkout)
	}
}

func exists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// XSRFHeader is the X-XSRF-TOKEN value stock Laravel accepts for token: the
// value of its XSRF-TOKEN cookie, the token behind the cookie's prefix
// (CookieValuePrefix::create), encrypted with the app key. The app's own
// CSRF middleware no longer reads that header (D33), and a test sends it to
// show the token is refused even in the one format stock Laravel decrypts.
// The Go app has no such format, so there the token goes as it is.
func (i *Instance) XSRFHeader(t testing.TB, token string) string {
	t.Helper()
	if i.Target != TargetPHP {
		return token
	}
	key, err := parseAppKey(i.tpl.appKey)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha1.New, key)
	mac.Write([]byte("XSRF-TOKEN" + "v2"))
	value, err := LaravelEncrypt(i.tpl.appKey, hex.EncodeToString(mac.Sum(nil))+"|"+token)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
