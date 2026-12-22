package seed_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The columns demo_seed.php reads, in its queries' words.
var goldenQueries = map[string]string{
	"users": `SELECT id, name, email, role, email_verified_at, remember_token, created_at, updated_at,
two_factor_method, deactivated_at, session_invalidated_at, session_epoch FROM users ORDER BY id`,
	"children": `SELECT id, name, created_at, updated_at, deleted_at FROM children ORDER BY id`,
	"memories": `SELECT id, user_id, title, content, memory_date, created_at, updated_at, deleted_at
FROM memories ORDER BY id`,
	"media": `SELECT id, mediable_type, mediable_id, filename, original_filename, mime_type, size, path, type,
metadata, "order", created_at, updated_at, deleted_at, captured_at, processing_status FROM media ORDER BY id`,
	"web_clippings": `SELECT id, memory_id, url, title, content, fetch_attempts, screenshot_attempts,
created_at, updated_at, deleted_at FROM web_clippings ORDER BY id`,
	"tags":         `SELECT id, name, slug, created_at, updated_at, deleted_at FROM tags ORDER BY id`,
	"memory_tag":   `SELECT id, memory_id, tag_id, created_at, updated_at FROM memory_tag ORDER BY id`,
	"child_memory": `SELECT id, child_id, memory_id, created_at, updated_at FROM child_memory ORDER BY id`,
	"app_settings": `SELECT id, key, value, created_at, updated_at FROM app_settings ORDER BY id`,
	"memories_fts": `SELECT rowid, title, content, tag_names, clipping_urls FROM memories_fts ORDER BY rowid`,
}

// dump is a query's rows as the golden's JSON reads them.
func dump(t *testing.T, a *testkit.App, query string) []map[string]any {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		row := map[string]any{}
		for i, c := range columns {
			switch v := values[i].(type) {
			case int64:
				row[c] = float64(v)
			case []byte:
				row[c] = string(v)
			default:
				row[c] = v
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func TestDemo_SameAsPHP(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "demo_seed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ Data map[string]map[string]any }
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Data) != 2 {
		t.Fatalf("%d cases", len(file.Data))
	}
	for email, want := range file.Data {
		t.Run(email, func(t *testing.T) {
			a := testkit.New(t, testkit.WithDemo(), testkit.WithEnv("KLOG_DEMO_EMAIL="+email))
			demoSeed(t, a, email)
			got := map[string]any{}
			for table, query := range goldenQueries {
				rows := dump(t, a, query)
				if table == "media" {
					for _, m := range rows {
						uuid, _ := m["filename"].(string)
						if !uuidRE.MatchString(uuid) {
							t.Fatalf("filename %q is no UUID", uuid)
						}
						f, err := a.Data.Open("media/" + m["path"].(string))
						if err != nil {
							t.Fatal(err)
						}
						h := sha256.New()
						if _, err := io.Copy(h, f); err != nil {
							t.Fatal(err)
						}
						f.Close()
						m["sha256"] = hex.EncodeToString(h.Sum(nil))
						m["filename"] = "UUID"
						m["path"] = strings.Replace(m["path"].(string), uuid, "UUID", 1)
					}
				}
				list := make([]any, len(rows))
				for i, r := range rows {
					list[i] = r
				}
				got[table] = list
			}
			demo, ok, err := store.UserByEmail(context.Background(), a.Store.Read(), email)
			if err != nil || !ok {
				t.Fatalf("demo account: %v %v", ok, err)
			}
			got["demo_password_opens"] = auth.Bcrypt{}.Compare(demo.Password, []byte("demo1234"))
			if len(want) != len(got) {
				t.Errorf("PHP has %d entries, Go %d", len(want), len(got))
			}
			for key, w := range want {
				if reflect.DeepEqual(got[key], w) {
					continue
				}
				g, p := got[key], w
				if gl, ok := g.([]any); ok {
					pl := p.([]any)
					for i := range min(len(gl), len(pl)) {
						if !reflect.DeepEqual(gl[i], pl[i]) {
							g, p = gl[i], pl[i]
							break
						}
					}
					if len(gl) != len(pl) {
						t.Errorf("%s: %d rows, PHP %d", key, len(gl), len(pl))
					}
				}
				t.Errorf("%s:\n Go  %v\n PHP %v", key, g, p)
			}
		})
	}
}
