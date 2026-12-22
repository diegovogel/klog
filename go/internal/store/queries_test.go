package store

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
)

// TestQueries_Prepare prepares every SQL constant of the package (a const
// whose name ends in SQL) against the migrated schema, so a typo or a
// renamed column fails here instead of on the first request that runs it.
func TestQueries_Prepare(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "klog.sqlite"), sqlite.Default, Options{Migrate: true, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	n := 0
	for _, c := range sqlConstants(t) {
		stmt, err := db.w.PrepareContext(ctx, c.query)
		if err != nil {
			t.Errorf("%s: %s does not prepare: %v", c.file, c.name, err)
			continue
		}
		stmt.Close()
		n++
	}
	if n < 30 {
		t.Fatalf("prepared only %d statements: the scan is broken", n)
	}
}

type sqlConstant struct {
	file, name, query string
}

// sqlConstants are the package's SQL constants: every const whose name ends
// in SQL (archtest requires that name of every constant holding SQL).
func sqlConstants(t *testing.T) []sqlConstant {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []sqlConstant
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if !strings.HasSuffix(name.Name, "SQL") {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok {
						t.Errorf("%s: %s is not a single string literal", p, name.Name)
						continue
					}
					query, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, sqlConstant{file: p, name: name.Name, query: query})
				}
			}
		}
	}
	return out
}

// softDeleteTables are the tables with deleted_at (architecture 4.2).
var softDeleteTables = []string{"memories", "media", "tags", "children", "web_clippings"}

// TestQueries_SoftDelete: a statement that reads a soft-deleted table (FROM
// or JOIN, in a SELECT or in a subquery of any statement) filters out its
// trashed rows with deleted_at IS NULL, unless the constant's name ends in
// WithTrashed (architecture 4.2). The table a DELETE removes from is a
// target, not a read. When a statement reads several such tables, each
// filter names its table or alias.
func TestQueries_SoftDelete(t *testing.T) {
	n := 0
	for _, c := range sqlConstants(t) {
		read, unfiltered := softDeleteReads(c.query)
		if len(read) == 0 {
			continue
		}
		n++
		if strings.HasSuffix(c.name, "WithTrashedSQL") {
			continue
		}
		for _, name := range unfiltered {
			t.Errorf("%s: %s reads %s without %s.deleted_at IS NULL; filter it or name the constant ...WithTrashedSQL",
				c.file, c.name, name, name)
		}
	}
	if n == 0 {
		t.Fatal("no statement reads a soft-deleted table: the scan is broken")
	}
}

// softDeleteReads are the soft-deleted tables query reads, by name or
// alias, and those of them it does not filter on deleted_at.
func softDeleteReads(query string) (read, unfiltered []string) {
	for _, table := range softDeleteTables {
		re := regexp.MustCompile(`(?i)\b(DELETE\s+)?(FROM|JOIN)\s+"?` + table + `\b"?(?:\s+(?:AS\s+)?("?[a-z_]+"?))?`)
		for _, m := range re.FindAllStringSubmatch(query, -1) {
			if m[1] != "" {
				continue
			}
			name := table
			if alias := strings.Trim(m[3], `"`); alias != "" && !slices.Contains(sqlWords, strings.ToUpper(alias)) {
				name = alias
			}
			read = append(read, name)
		}
	}
	for _, name := range read {
		filter := `(?i)\b"?` + regexp.QuoteMeta(name) + `"?\."?deleted_at"?\s+IS\s+NULL\b`
		if len(read) == 1 {
			filter = `(?i)(\b"?` + regexp.QuoteMeta(name) + `"?\.)?"?\bdeleted_at"?\s+IS\s+NULL\b`
		}
		if !regexp.MustCompile(filter).MatchString(query) {
			unfiltered = append(unfiltered, name)
		}
	}
	return read, unfiltered
}

// TestSearchSQL_EveryShapePrepares: the statements searchSQL assembles are
// not constants, so the two checks above never see them. Every combination
// of filters prepares against the schema, takes as many arguments as
// searchArgs gives, and reads no trashed row.
func TestSearchSQL_EveryShapePrepares(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "klog.sqlite"), sqlite.Default, Options{Migrate: true, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	user := int64(1)
	types := [][]string{nil, {"text"}, {"webclip"}, {"photo"}, {"video"}, {"audio"}, {"audio", "audio", "text", "webclip", "photo", "video"}}
	n := 0
	for _, match := range []string{"", "a*"} {
		for _, ts := range types {
			for _, from := range []string{"", "2026-01-01 00:00:00"} {
				for _, to := range []string{"", "2026-01-31 23:59:59"} {
					for _, children := range [][]int64{nil, {1}, {1, 2, 2}} {
						for _, uid := range []*int64{nil, &user} {
							f := SearchFilters{Match: match, Types: ts, From: from, To: to, Children: children, UserID: uid}
							for _, count := range []bool{true, false} {
								query := searchSQL(f, count)
								args := searchArgs(f)
								if !count {
									args = append(args, 10, 0)
								}
								if got := strings.Count(query, "?"); got != len(args) {
									t.Fatalf("%+v: %d placeholders, %d arguments:\n%s", f, got, len(args), query)
								}
								rows, err := db.r.QueryContext(ctx, query, args...)
								if err != nil {
									t.Fatalf("%+v: %v:\n%s", f, err, query)
								}
								for rows.Next() {
								}
								if err := errors.Join(rows.Err(), rows.Close()); err != nil {
									t.Fatalf("%+v: %v:\n%s", f, err, query)
								}
								if _, unfiltered := softDeleteReads(query); len(unfiltered) != 0 {
									t.Fatalf("%+v: reads %v unfiltered:\n%s", f, unfiltered, query)
								}
								n++
							}
						}
					}
				}
			}
		}
	}
	if n < 600 {
		t.Fatalf("only %d shapes", n)
	}
}

// sqlWords follow a table name without being an alias.
var sqlWords = []string{"WHERE", "ORDER", "GROUP", "LIMIT", "ON", "JOIN", "LEFT", "INNER", "CROSS", "USING", "SET", "VALUES", "UNION", "HAVING", "WINDOW", "EXCEPT", "INTERSECT", "RETURNING"}
