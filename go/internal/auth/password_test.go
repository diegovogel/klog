package auth_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"

	"golang.org/x/crypto/bcrypt"
)

// coreGstr is a golden string: a JSON string, or {"b64": ...} for bytes
// that are not UTF-8 (go/tools/golden/php/lib.php).
type coreGstr string

func (g *coreGstr) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		err := json.Unmarshal(b, &s)
		*g = coreGstr(s)
		return err
	}
	var o struct {
		B64 string `json:"b64"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(o.B64)
	*g = coreGstr(raw)
	return err
}

type coreError struct {
	Class   string `json:"class"`
	Message string `json:"message"`
}

type bcryptGolden struct {
	Hashes []struct {
		Name     string          `json:"name"`
		Password coreGstr        `json:"password"`
		Cost     int             `json:"cost"`
		Hash     string          `json:"hash"`
		Verify   map[string]bool `json:"verify"`
	} `json:"hashes"`
	Verify []struct {
		Name           string          `json:"name"`
		Password       coreGstr        `json:"password"`
		Hash           string          `json:"hash"`
		PasswordVerify bool            `json:"password_verify"`
		LaravelCheck   json.RawMessage `json:"laravel_check"`
		InfoAlgoName   string          `json:"info_algo_name"`
	} `json:"verify"`
	NeedsRehash []struct {
		Hash        string `json:"hash"`
		Cost        int    `json:"cost"`
		NeedsRehash bool   `json:"needs_rehash"`
	} `json:"needs_rehash"`
	Nul struct {
		PasswordHash struct{ Error coreError } `json:"password_hash"`
		LaravelMake  struct{ Error coreError } `json:"laravel_make"`
	} `json:"nul"`
	NulPositions []struct {
		Password    coreGstr                  `json:"password"`
		LaravelMake struct{ Error coreError } `json:"laravel_make"`
	} `json:"nul_positions"`
}

func loadBcryptGolden(t *testing.T) bcryptGolden {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "bcrypt.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Data bcryptGolden `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&file); err != nil {
		t.Fatal(err)
	}
	if len(file.Data.Hashes) == 0 || len(file.Data.Verify) == 0 || len(file.Data.NeedsRehash) == 0 || len(file.Data.NulPositions) == 0 {
		t.Fatal("bcrypt.json has an empty section")
	}
	return file.Data
}

// questions are the candidates bcrypt.json asks password_verify about for
// each hash.
func questions(pw string) map[string]string {
	cut := func(n int) string { return pw[:min(n, len(pw))] }
	return map[string]string{"password": pw, "first_72": cut(72), "first_71": cut(71), "plus_byte": pw + "x"}
}

// TestPassword_MatchesPHP checks Compare and Hash against bcrypt.json. The
// cut at 72 bytes does not depend on the cost, so every question is asked
// at cost 4 and only the password itself at 10 and 12 (under the race
// detector one cost-12 comparison takes seconds); the cases run in
// parallel.
func TestPassword_MatchesPHP(t *testing.T) {
	g := loadBcryptGolden(t)
	h := auth.Bcrypt{}
	e := coreSetup(t)
	for _, c := range g.Hashes {
		t.Run(fmt.Sprintf("hash %s at %d", c.Name, c.Cost), func(t *testing.T) {
			t.Parallel()
			pw := string(c.Password)
			asked := questions(pw)
			if c.Cost != 4 {
				asked = map[string]string{"password": pw}
			}
			for q, candidate := range asked {
				if got := h.Compare(c.Hash, []byte(candidate)); got != c.Verify[q] {
					t.Errorf("%s: Compare = %v, PHP %v", q, got, c.Verify[q])
				}
			}
			if cost, err := bcrypt.Cost([]byte(c.Hash)); err != nil || cost != c.Cost {
				t.Errorf("cost = %d, %v; want %d", cost, err, c.Cost)
			}
			if c.Cost != 4 {
				return
			}
			// A Go hash answers every question as PHP's does (the golden's
			// own random-salt cross-check).
			mine, err := h.Hash([]byte(pw), 4)
			if err != nil || !strings.HasPrefix(mine, "$2y$04$") || len(mine) != 60 {
				t.Fatalf("Hash = %q, %v", mine, err)
			}
			for q, candidate := range asked {
				if got := h.Compare(mine, []byte(candidate)); got != c.Verify[q] {
					t.Errorf("Go hash, %s: Compare = %v, PHP %v", q, got, c.Verify[q])
				}
			}
		})
	}
	for _, c := range g.Verify {
		t.Run("verify "+c.Name, func(t *testing.T) {
			t.Parallel()
			got := h.Compare(c.Hash, []byte(c.Password))
			if got != c.PasswordVerify {
				t.Errorf("Compare = %v, password_verify %v", got, c.PasswordVerify)
			}
			// CheckPassword is Laravel's Hash::check where it answers; where
			// Laravel throws (a hash password_get_info does not call bcrypt)
			// Go answers as password_verify does (D52). The cost-12 case is
			// left out to spare a second slow comparison.
			want := c.PasswordVerify
			var laravel bool
			if json.Unmarshal(c.LaravelCheck, &laravel) == nil {
				want = laravel
			}
			if cost, _ := bcrypt.Cost([]byte(c.Hash)); cost == 12 {
				return
			}
			if got := e.svc.CheckPassword(context.Background(), store.User{Password: c.Hash}, string(c.Password)); got != want {
				t.Errorf("CheckPassword = %v, want %v", got, want)
			}
		})
	}
}

func TestPassword_RehashOnlyWhenCostOrPrefixDiffers(t *testing.T) {
	g := loadBcryptGolden(t)
	services := map[int]*auth.Service{}
	for _, c := range g.NeedsRehash {
		svc, ok := services[c.Cost]
		if !ok {
			svc = auth.New(auth.Options{Now: time.Now, Rand: bytes.NewReader(nil), Cost: c.Cost})
			services[c.Cost] = svc
		}
		if got := svc.NeedsRehash(c.Hash); got != c.NeedsRehash {
			t.Errorf("NeedsRehash(%q) at cost %d = %v, PHP %v", c.Hash, c.Cost, got, c.NeedsRehash)
		}
	}
}

func TestPassword_NulByteRefused(t *testing.T) {
	g := loadBcryptGolden(t)
	if g.Nul.PasswordHash.Error.Message != auth.ErrNulByte.Error() {
		t.Fatalf("ErrNulByte = %q, PHP %q", auth.ErrNulByte, g.Nul.PasswordHash.Error.Message)
	}
	svc := auth.New(auth.Options{Now: time.Now, Rand: bytes.NewReader(nil), Cost: 4})
	for _, c := range g.NulPositions {
		if _, err := (auth.Bcrypt{}).Hash([]byte(c.Password), 4); !errors.Is(err, auth.ErrNulByte) {
			t.Errorf("Hash(%q): %v, want ErrNulByte", c.Password, err)
		}
		_, err := svc.HashPassword(context.Background(), string(c.Password))
		if err == nil || err.Error() != c.LaravelMake.Error.Message || !errors.Is(err, auth.ErrNulByte) {
			t.Errorf("HashPassword(%q): %v, want Laravel's %q", c.Password, err, c.LaravelMake.Error.Message)
		}
	}
}

func TestPassword_LongPasswordCutAt72(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	long := strings.Repeat("0123456789", 10)
	if err := e.svc.ResetPassword(context.Background(), u.ID, long); err != nil {
		t.Fatalf("a 100-byte password: %v", err)
	}
	got := coreRead(t, e, u.ID)
	for candidate, want := range map[string]bool{long: true, long[:72]: true, long[:72] + "different tail": true, long[:71]: false} {
		if e.svc.CheckPassword(context.Background(), got, candidate) != want {
			t.Errorf("CheckPassword(%d bytes) = %v, want %v", len(candidate), !want, want)
		}
	}
}

// coreHasher records the calls the Service makes and can hold each one
// until released.
type coreHasher struct {
	mu       sync.Mutex
	calls    []string
	inside   atomic.Int32
	maxSeen  atomic.Int32
	hold     chan struct{} // nil: return at once
	compareR bool
}

func (h *coreHasher) enter(call string) {
	h.mu.Lock()
	h.calls = append(h.calls, call)
	h.mu.Unlock()
	n := h.inside.Add(1)
	for {
		m := h.maxSeen.Load()
		if n <= m || h.maxSeen.CompareAndSwap(m, n) {
			break
		}
	}
	if h.hold != nil {
		<-h.hold
	}
	h.inside.Add(-1)
}

func (h *coreHasher) Hash(pw []byte, cost int) (string, error) {
	h.enter(fmt.Sprintf("hash %s %d", pw, cost))
	return "$2y$04$" + strings.Repeat("h", 53), nil
}

func (h *coreHasher) Compare(hash string, pw []byte) bool {
	h.enter("compare " + hash + " " + string(pw))
	return h.compareR
}

func TestBcrypt_SlotsBounded(t *testing.T) {
	h := &coreHasher{hold: make(chan struct{})}
	svc := auth.New(auth.Options{Now: time.Now, Rand: bytes.NewReader(nil), Cost: 4, Hasher: h, BcryptSlots: 2})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc.CheckPassword(context.Background(), store.User{Password: "$2y$04$x"}, "pw")
		}()
	}
	// Two calls get a slot; the third waits for one.
	deadline := time.Now().Add(5 * time.Second)
	for h.inside.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if n := h.inside.Load(); n != 2 {
		t.Fatalf("%d compares running with 2 slots", n)
	}
	for range 3 {
		h.hold <- struct{}{}
	}
	wg.Wait()
	if m := h.maxSeen.Load(); m != 2 {
		t.Fatalf("at most %d compares ran at once, want 2", m)
	}
	if len(h.calls) != 3 {
		t.Fatalf("calls = %v", h.calls)
	}
}
