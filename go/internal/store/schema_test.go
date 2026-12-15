package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

type column struct {
	Name    string  `json:"name"`
	Type    string  `json:"type"`
	NotNull int     `json:"notnull"`
	Default *string `json:"dflt_value"`
	PK      int     `json:"pk"`
}

type index struct {
	Name    string   `json:"name"`
	Unique  int      `json:"unique"`
	Origin  string   `json:"origin"`
	Partial int      `json:"partial"`
	Columns []string `json:"columns"`
}

type foreignKey struct {
	ID       int    `json:"id"`
	Seq      int    `json:"seq"`
	Table    string `json:"table"`
	From     string `json:"from"`
	To       string `json:"to"`
	OnUpdate string `json:"on_update"`
	OnDelete string `json:"on_delete"`
	Match    string `json:"match"`
}

type table struct {
	Columns     []column     `json:"columns"`
	Indexes     []index      `json:"indexes"`
	ForeignKeys []foreignKey `json:"foreign_keys"`
}

type masterRow struct {
	Type    string  `json:"type"`
	Name    string  `json:"name"`
	TblName string  `json:"tbl_name"`
	SQL     *string `json:"sql"`
}

type laravelSchema struct {
	Data struct {
		Migrations []string         `json:"migrations"`
		Master     []masterRow      `json:"master"`
		Tables     map[string]table `json:"tables"`
	} `json:"data"`
}

// The listed differences between Laravel's final schema and Go's
// (go-port.md, "Data import"). Everything else must match exactly.
var (
	// Laravel framework tables Go has no use for.
	laravelOnlyTables = []string{"cache", "cache_locks", "failed_jobs", "job_batches", "migrations", "password_reset_tokens"}
	// Go's own tables; sessions and jobs replace Laravel's tables of the same
	// name with a different layout.
	goOnlyTables = []string{"jobs", "kv", "schema_versions", "sessions"}
	// The storage disk is always the private data folder in Go.
	droppedColumns = map[string][]string{"media": {"disk"}, "upload_sessions": {"disk"}}
)

// goType is the declared type Go uses for a Laravel column type: timestamps
// and dates are TEXT (Laravel declares datetime and date, which SQLite
// stores as TEXT anyway).
func goType(laravel string) string {
	switch strings.ToLower(laravel) {
	case "datetime", "date":
		return "TEXT"
	}
	return laravel
}

func loadLaravelSchema(t *testing.T) laravelSchema {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s laravelSchema
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func readTable(ctx context.Context, q store.Querier, name string) (table, error) {
	var tb table
	rows, err := q.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?)`, name)
	if err != nil {
		return tb, err
	}
	for rows.Next() {
		var c column
		var def sql.Null[string]
		if err := rows.Scan(&c.Name, &c.Type, &c.NotNull, &def, &c.PK); err != nil {
			return tb, err
		}
		if def.Valid {
			c.Default = &def.V
		}
		tb.Columns = append(tb.Columns, c)
	}
	if err := rows.Close(); err != nil {
		return tb, err
	}
	rows, err = q.QueryContext(ctx, `SELECT name, "unique", origin, partial FROM pragma_index_list(?)`, name)
	if err != nil {
		return tb, err
	}
	for rows.Next() {
		var ix index
		if err := rows.Scan(&ix.Name, &ix.Unique, &ix.Origin, &ix.Partial); err != nil {
			return tb, err
		}
		tb.Indexes = append(tb.Indexes, ix)
	}
	if err := rows.Close(); err != nil {
		return tb, err
	}
	for i := range tb.Indexes {
		rows, err := q.QueryContext(ctx, `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, tb.Indexes[i].Name)
		if err != nil {
			return tb, err
		}
		for rows.Next() {
			var c sql.Null[string]
			if err := rows.Scan(&c); err != nil {
				return tb, err
			}
			tb.Indexes[i].Columns = append(tb.Indexes[i].Columns, c.V)
		}
		if err := rows.Close(); err != nil {
			return tb, err
		}
	}
	sort.Slice(tb.Indexes, func(i, j int) bool { return tb.Indexes[i].Name < tb.Indexes[j].Name })
	rows, err = q.QueryContext(ctx, `SELECT id, seq, "table", "from", "to", on_update, on_delete, "match" FROM pragma_foreign_key_list(?)`, name)
	if err != nil {
		return tb, err
	}
	for rows.Next() {
		var fk foreignKey
		if err := rows.Scan(&fk.ID, &fk.Seq, &fk.Table, &fk.From, &fk.To, &fk.OnUpdate, &fk.OnDelete, &fk.Match); err != nil {
			return tb, err
		}
		tb.ForeignKeys = append(tb.ForeignKeys, fk)
	}
	return tb, rows.Close()
}

func normalize(tb table, name string) table {
	var cols []column
	for _, c := range tb.Columns {
		if slices.Contains(droppedColumns[name], c.Name) {
			continue
		}
		c.Type = strings.ToUpper(goType(c.Type))
		cols = append(cols, c)
	}
	tb.Columns = cols
	if tb.Indexes == nil {
		tb.Indexes = []index{}
	}
	if tb.ForeignKeys == nil {
		tb.ForeignKeys = []foreignKey{}
	}
	sort.Slice(tb.Indexes, func(i, j int) bool { return tb.Indexes[i].Name < tb.Indexes[j].Name })
	return tb
}

// TestSchema_MatchesLaravel compares the migrated Go schema with Laravel's
// final schema, generated from PHP (testdata/golden/schema.json): same
// tables, columns, defaults, nullability, indexes and foreign keys, apart
// from the listed differences.
func TestSchema_MatchesLaravel(t *testing.T) {
	want := loadLaravelSchema(t)
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()

	rows, err := db.Read().QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var goTables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		goTables = append(goTables, n)
	}
	rows.Close()

	var wantTables []string
	for name := range want.Data.Tables {
		if !slices.Contains(laravelOnlyTables, name) && !slices.Contains(goOnlyTables, name) {
			wantTables = append(wantTables, name)
		}
	}
	wantTables = append(wantTables, goOnlyTables...)
	slices.Sort(wantTables)
	if !slices.Equal(goTables, wantTables) {
		t.Fatalf("tables\n got %v\nwant %v", goTables, wantTables)
	}

	for _, name := range goTables {
		if slices.Contains(goOnlyTables, name) || name == "sqlite_sequence" {
			continue
		}
		got, err := readTable(ctx, db.Read(), name)
		if err != nil {
			t.Fatal(err)
		}
		g, w := normalize(got, name), normalize(want.Data.Tables[name], name)
		if !reflect.DeepEqual(g, w) {
			gj, _ := json.MarshalIndent(g, "", " ")
			wj, _ := json.MarshalIndent(w, "", " ")
			t.Errorf("table %s differs from Laravel\n got %s\nwant %s", name, gj, wj)
		}
	}
	compareDDL(t, ctx, db.Read(), want.Data.Master)
	for name, cols := range droppedColumns {
		for _, c := range cols {
			found := slices.ContainsFunc(want.Data.Tables[name].Columns, func(lc column) bool { return lc.Name == c })
			if !found {
				t.Errorf("listed difference %s.%s is no longer in Laravel's schema: remove it", name, c)
			}
		}
	}
}

var (
	whitespace = regexp.MustCompile(`\s+`)
	// A column Laravel declares datetime or date; Go declares it TEXT.
	timeColumn = regexp.MustCompile(`("[a-z_]+") (?:datetime|date)\b`)
)

// normalizeDDL applies the listed differences to Laravel's CREATE statement
// and collapses whitespace, so what is left must equal Go's statement: the
// pragmas miss a tokenizer option, a COLLATE or a CHECK constraint.
func normalizeDDL(sql, table string, laravel bool) string {
	if laravel {
		sql = timeColumn.ReplaceAllString(sql, "$1 TEXT")
		for _, c := range droppedColumns[table] {
			sql = regexp.MustCompile(`, "`+regexp.QuoteMeta(c)+`" [^,]*`).ReplaceAllString(sql, "")
		}
	}
	return strings.TrimSpace(whitespace.ReplaceAllString(sql, " "))
}

// compareDDL holds every table and index Go shares with Laravel, FTS5's
// shadow tables included, to Laravel's own CREATE statement from
// sqlite_master, and refuses a Go object Laravel does not have unless it is
// one of Go's own tables.
func compareDDL(t *testing.T, ctx context.Context, q store.Querier, master []masterRow) {
	t.Helper()
	rows, err := q.QueryContext(ctx, `SELECT type, name, tbl_name, sql FROM sqlite_schema WHERE name NOT LIKE 'sqlite_autoindex_%'`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]masterRow{}
	for rows.Next() {
		var r masterRow
		var sql sql.Null[string]
		if err := rows.Scan(&r.Type, &r.Name, &r.TblName, &sql); err != nil {
			t.Fatal(err)
		}
		if sql.Valid {
			r.SQL = &sql.V
		}
		got[r.Type+" "+r.Name] = r
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	text := func(p *string) string {
		if p == nil {
			return "<NULL>"
		}
		return *p
	}
	shared := map[string]bool{}
	for _, w := range master {
		if slices.Contains(laravelOnlyTables, w.TblName) || slices.Contains(goOnlyTables, w.TblName) ||
			strings.HasPrefix(w.Name, "sqlite_autoindex_") {
			continue
		}
		key := w.Type + " " + w.Name
		shared[key] = true
		g, ok := got[key]
		if !ok {
			t.Errorf("%s: in Laravel's schema, not in Go's", key)
			continue
		}
		if g.TblName != w.TblName {
			t.Errorf("%s: on table %s, Laravel's is on %s", key, g.TblName, w.TblName)
		}
		if gs, ws := normalizeDDL(text(g.SQL), w.TblName, false), normalizeDDL(text(w.SQL), w.TblName, true); gs != ws {
			t.Errorf("%s differs from Laravel's DDL\n got %s\nwant %s", key, gs, ws)
		}
	}
	for key, g := range got {
		if !shared[key] && !slices.Contains(goOnlyTables, g.TblName) {
			t.Errorf("%s: in Go's schema, not in Laravel's and not one of Go's own tables", key)
		}
	}
}

// The importer refuses a Laravel database that lacks any of these
// migrations; the list must stay Laravel's.
func TestSchema_LaravelMigrationsListed(t *testing.T) {
	want := loadLaravelSchema(t)
	if !slices.Equal(store.LaravelMigrations, want.Data.Migrations) {
		t.Fatalf("store.LaravelMigrations differs from schema.json:\n got %v\nwant %v", store.LaravelMigrations, want.Data.Migrations)
	}
}

func TestMigrations_Contiguous(t *testing.T) {
	ms, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range ms {
		if m.Version != i+1 || m.SQL == "" || m.Name == "" {
			t.Fatalf("migration %d: version %d name %q", i, m.Version, m.Name)
		}
	}
	if store.LatestVersion() != len(ms) {
		t.Fatalf("LatestVersion %d, %d files", store.LatestVersion(), len(ms))
	}
}
