package harness

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/secret"
)

// goWriter writes the Go app's schema. Its tables have the shape of
// Laravel's (plan, ground rule 6), so the rows are those phpWriter writes,
// through the same sqlite3 runner; the difference is the two-factor columns,
// which the Go app seals with its own key (secret.Box, "k1:") instead of
// Laravel's encrypter.
type goWriter struct {
	sql *phpWriter // the sqlite3 runner, the INSERT builder and CreateMemory
	box *secret.Box
}

// newGoWriter writes to the Go database at dbPath, sealing with the Go
// app's KLOG_SECRET (standard base64 of 32 bytes). repo is the PHP
// checkout whose code checks a memory fixture's values (phpWriter.appView).
func newGoWriter(dbPath, klogSecret, repo string) (*goWriter, error) {
	key, err := secret.ParseKey(secret.New(klogSecret))
	if err != nil {
		return nil, fmt.Errorf("the Go fixture writer's KLOG_SECRET: %w", err)
	}
	box, err := secret.NewBox(rand.Reader, key)
	if err != nil {
		return nil, err
	}
	run, err := newPHPWriter(dbPath, "", repo)
	if err != nil {
		return nil, err
	}
	return &goWriter{sql: run, box: box}, nil
}

// Exec runs SQL and returns what it printed.
func (w *goWriter) Exec(sql string) (string, error) { return w.sql.Exec(sql) }

// Rows runs a query and returns its rows as column maps.
func (w *goWriter) Rows(query string) ([]map[string]any, error) { return w.sql.Rows(query) }

// CreateMemory writes the rows phpWriter writes. The memory tables, their
// search index row included, have the same shape and the same stored values
// on both targets (TestGoWriter_WritesMemories checks the Go app reads them
// as its own), and the values are still checked by the PHP app's code, which
// the Go form matches (TestMemories_FixtureWriterMatchesForm).
func (w *goWriter) CreateMemory(m Memory) (int64, error) { return w.sql.CreateMemory(m) }

// CreateUser inserts a user and returns its id. The row is the one
// phpWriter writes, with the same PHP $2y$ hash (Go verifies it as is);
// recovery codes are sealed after the insert, since the AAD
// "users.two_factor_recovery_codes:<id>" needs the id.
func (w *goWriter) CreateUser(u User) (int64, error) {
	if u.Email == "" {
		return 0, fmt.Errorf("CreateUser: Email is required")
	}
	if u.Password == "" {
		u.Password = "password"
	}
	if u.Role == "" {
		u.Role = "member"
	}
	if u.Name == "" {
		u.Name = "Test User"
	}
	if u.TwoFactor != "" && u.TwoFactor != "email" {
		return 0, fmt.Errorf("CreateUser: TwoFactor %q: only \"email\" is supported", u.TwoFactor)
	}
	hash, err := bcryptHash(u.Password, BcryptCost)
	if err != nil {
		return 0, err
	}
	var codes []byte
	if len(u.RecoveryCodes) > 0 {
		hashes := make([]string, len(u.RecoveryCodes))
		for i, c := range u.RecoveryCodes {
			if hashes[i], err = bcryptHash(strings.ToUpper(c), BcryptCost); err != nil {
				return 0, err
			}
		}
		if codes, err = json.Marshal(hashes); err != nil {
			return 0, err
		}
	}
	now := time.Now()
	row := map[string]any{
		"name": u.Name, "email": u.Email, "password": hash,
		"role": u.Role, "created_at": now, "updated_at": now,
	}
	if u.TwoFactor != "" {
		row["two_factor_method"] = u.TwoFactor
		row["two_factor_confirmed_at"] = now
	}
	if u.Deactivated {
		row["deactivated_at"] = now
		row["session_invalidated_at"] = now
	}
	id, err := w.sql.insert("users", row)
	if err != nil || codes == nil {
		return id, err
	}
	sealed, err := w.box.Seal(codes, "users.two_factor_recovery_codes:"+strconv.FormatInt(id, 10))
	if err != nil {
		return 0, err
	}
	v, err := lit(sealed)
	if err != nil {
		return 0, err
	}
	if _, err := w.sql.run(fmt.Sprintf("UPDATE users SET two_factor_recovery_codes = %s WHERE id = %d;", v, id)); err != nil {
		return 0, err
	}
	return id, nil
}

// CreateMedia inserts a media row of a memory or a clipping, mediable_type
// "memory" or "web_clipping" (plan, "Data import").
func (w *goWriter) CreateMedia(m Media) (int64, error) {
	if m.ClippingID != 0 {
		return w.sql.insertMedia(m, "web_clipping")
	}
	return w.sql.insertMedia(m, "memory")
}
