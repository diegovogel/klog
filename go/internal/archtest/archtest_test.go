// Package archtest checks the architecture's rules with go/parser
// (architecture 1, 13.6): which internal package may import which, where the
// confined APIs may be called, that SQL lives in store, and that trusted
// markup stays sanitize.HTML.
package archtest

import (
	"fmt"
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
)

const module = "github.com/diegovogel/klog"

// moduleRoot is go/, two folders up from this package.
var moduleRoot = filepath.Join("..", "..")

// goFile is one parsed file of the module.
type goFile struct {
	path string // relative to go/
	pkg  string // top-level package folder under internal/, or "cmd/klog"
	test bool
	ast  *ast.File
	fset *token.FileSet
}

func parseModule(t *testing.T) []goFile {
	t.Helper()
	var files []goFile
	for _, top := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(moduleRoot, top), func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "testdata" || d.Name() == "vendor") {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") {
				return nil
			}
			rel, _ := filepath.Rel(moduleRoot, p)
			rel = filepath.ToSlash(rel)
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, p, nil, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			files = append(files, goFile{path: rel, pkg: packageOf(rel), test: strings.HasSuffix(p, "_test.go"), ast: f, fset: fset})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) == 0 {
		t.Fatal("no Go files found")
	}
	return files
}

// packageOf is the table's name for a file: internal/store/x.go is
// "store", parity/harness/x.go is "parity/harness". A nested package with a
// row of its own (ownRow) keeps its two-level name.
func packageOf(rel string) string {
	parts := strings.Split(rel, "/")
	if parts[0] == "internal" && len(parts) > 2 {
		if len(parts) > 3 && ownRow[parts[1]+"/"+parts[2]] {
			return parts[1] + "/" + parts[2]
		}
		return parts[1]
	}
	return parts[0] + "/" + parts[1]
}

// ownRow are the nested packages the import table gives a row of their own
// instead of counting them as their parent: web/static, the asset manifest
// and BinaryFileResponse port, which media (phase 6) serves files with and
// so must be importable without web (architecture 1).
var ownRow = map[string]bool{"web/static": true}

func imports(f goFile) []string {
	var out []string
	for _, imp := range f.ast.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		out = append(out, p)
	}
	return out
}

// internalImport is the table's package name of an import path inside the
// module, or "".
func internalImport(path string) string {
	rest, ok := strings.CutPrefix(path, module+"/internal/")
	if !ok {
		return ""
	}
	name, sub, _ := strings.Cut(rest, "/")
	if sub, _, _ = strings.Cut(sub, "/"); ownRow[name+"/"+sub] {
		return name + "/" + sub
	}
	return name
}

// rule is one row of the table in architecture section 1: either the only
// internal packages a package may import, or the ones it must not.
type rule struct {
	only []string
	not  []string
}

var table = map[string]rule{
	"config":    {only: []string{"secret", "cron"}},
	"cron":      {only: []string{}},
	"secret":    {only: []string{}},
	"sqlite":    {only: []string{}},
	"store":     {only: []string{"sqlite", "sanitize"}},
	"sanitize":  {only: []string{}},
	"validate":  {only: []string{}},
	"netguard":  {only: []string{}},
	"proc":      {only: []string{}},
	"demo":      {only: []string{"config"}},
	"session":   {only: []string{"store", "secret", "validate"}},
	"auth":      {not: []string{"web", "cli", "app", "seed", "importer", "media", "memories", "clippings", "jobs"}},
	"mail":      {only: []string{"store", "secret", "sanitize", "validate"}},
	"media":     {not: []string{"web", "cli", "app", "auth", "memories", "clippings", "seed", "importer"}},
	"memories":  {not: []string{"web", "cli", "app", "auth", "seed", "importer"}},
	"clippings": {not: []string{"web", "cli", "app", "auth", "memories", "seed", "importer"}},
	"jobs":      {only: []string{"store", "cron"}},
	"app":       {not: []string{"web", "cli", "importer", "testkit"}},
	"web":       {not: []string{"cli", "importer", "seed"}},
	// Only web's embedded trees, in its tests: Go refuses the cycle web
	// itself would make.
	"web/static": {only: []string{"web"}},
	"seed":       {not: []string{"web", "cli", "importer", "app"}},
	"importer":   {not: []string{"web", "cli", "seed", "app"}},
	"cli":        {},
	"testkit":    {not: []string{"cli", "importer"}},
	"storetest":  {not: []string{"web", "cli"}},
	"archtest":   {},
	"cmd/klog":   {only: []string{"cli"}},
}

func TestImports_FollowTheTable(t *testing.T) {
	for _, f := range parseModule(t) {
		r, ok := table[f.pkg]
		if !ok {
			t.Errorf("%s: package %q is not in architecture section 1", f.path, f.pkg)
			continue
		}
		for _, imp := range imports(f) {
			name := internalImport(imp)
			if name == "" || name == f.pkg {
				continue
			}
			if f.test && (name == "testkit" || name == "storetest") {
				continue
			}
			if r.only != nil && !slices.Contains(r.only, name) {
				t.Errorf("%s imports %s; %s may import only %v", f.path, name, f.pkg, r.only)
			}
			if slices.Contains(r.not, name) {
				t.Errorf("%s imports %s, which %s must not import", f.path, name, f.pkg)
			}
		}
	}
}

// TestImports_WebStaticHasItsOwnRow: media (phase 6) serves files with
// web/static, so the table names it apart from web (architecture 1).
func TestImports_WebStaticHasItsOwnRow(t *testing.T) {
	static := internalImport(module + "/internal/web/static")
	if static != "web/static" || packageOf("internal/web/static/manifest.go") != "web/static" {
		t.Errorf("web/static is counted as %q", static)
	}
	if got := internalImport(module + "/internal/web/assets"); got != "web" {
		t.Errorf("web/assets is counted as %q, want web", got)
	}
	if slices.Contains(table["media"].not, static) || !slices.Contains(table["media"].not, "web") {
		t.Error("media must be able to import web/static and not web")
	}
}

func TestArchtest_TestFilesOnly(t *testing.T) {
	for _, f := range parseModule(t) {
		if f.pkg == "archtest" && !f.test {
			t.Errorf("%s: archtest holds _test.go files only", f.path)
		}
	}
}

// TestImports_TestSupportOnlyInTests: testkit is imported only by _test.go
// files; storetest also by store's own tests only.
func TestImports_TestSupportOnlyInTests(t *testing.T) {
	for _, f := range parseModule(t) {
		for _, imp := range imports(f) {
			if internalImport(imp) == "testkit" && !f.test && f.pkg != "testkit" {
				t.Errorf("%s imports testkit outside a _test.go file", f.path)
			}
			if internalImport(imp) == "storetest" && !f.test && f.pkg != "storetest" {
				t.Errorf("%s imports storetest outside a _test.go file", f.path)
			}
		}
	}
}

// confined are standard library imports only some packages may use
// (architecture 9.1: the clock and randomness are seams; programs run
// through proc).
var confined = map[string][]string{
	"os/exec":      {"proc"},
	"database/sql": {"sqlite", "store", "importer", "storetest", "testkit"},
	"crypto/rand":  {"app"},
	"math/rand":    {"app"},
	"math/rand/v2": {"app", "seed"}, // seed: a fixed seed, for made-up rows
}

// confinedCalls are package-level functions only some packages may call,
// keyed by import path and name.
var confinedCalls = map[string][]string{
	"time.Now":                  {"app"},
	"time.Since":                {"app"},
	"time.Until":                {"app", "netguard"}, // netguard shares a dial's real deadline between addresses
	"os.Getenv":                 {"cmd/klog", "cli"},
	"os.Environ":                {"cmd/klog", "cli"},
	"os.LookupEnv":              {"cmd/klog", "cli"},
	"os.ExpandEnv":              {"cmd/klog", "cli"},
	"syscall.Getenv":            {"cmd/klog", "cli"},
	"syscall.Environ":           {"cmd/klog", "cli"},
	"os.StartProcess":           {"proc"},
	"syscall.Exec":              {"proc"},
	"syscall.ForkExec":          {"proc"},
	"syscall.StartProcess":      {"proc"},
	"net/http.Get":              {"netguard", "mail"},
	"net/http.Head":             {"netguard", "mail"},
	"net/http.Post":             {"netguard", "mail"},
	"net/http.PostForm":         {"netguard", "mail"},
	"net/http.DefaultClient":    {"netguard", "mail"},
	"net/http.DefaultTransport": {"netguard", "mail"},
	"net.Dial":                  {"netguard", "mail"},
	"net.DialTimeout":           {"netguard", "mail"},
}

// forbiddenCalls are package-level functions some packages must not call:
// the path-based os file functions in the packages that reach the data
// folder only through its *os.Root (architecture 9.1, 9.2).
var forbiddenCalls = func() map[string][]string {
	rooted := []string{"web", "web/static", "memories", "media", "clippings", "jobs", "auth", "session", "mail"}
	m := map[string][]string{}
	for _, fn := range []string{"Open", "Create", "OpenFile", "Remove", "RemoveAll", "Rename", "WriteFile", "MkdirAll", "Mkdir", "ReadFile", "Link", "Symlink", "Chmod", "Truncate", "ReadDir", "Lstat", "Stat"} {
		m["os."+fn] = rooted
	}
	return m
}()

// noDotImport are packages whose confined functions a dot import would hide
// from TestConfinement.
var noDotImport = []string{"time", "os", "syscall", "net", "net/http", "os/exec", "crypto/rand", "math/rand", "math/rand/v2"}

// testSupport are the packages only tests import; they are not production
// code (storetest's crash check starts a child process with the test
// binary's environment).
var testSupport = []string{"testkit", "storetest", "archtest"}

// TestConfinement checks the API confinement of architecture 1, 7 and 13 in
// production code. Tests may use the wall clock and the environment.
func TestConfinement(t *testing.T) {
	for _, f := range parseModule(t) {
		if f.test || slices.Contains(testSupport, f.pkg) {
			continue
		}
		names := map[string]string{} // local name to import path
		for _, imp := range f.ast.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if allowed, ok := confined[p]; ok && !slices.Contains(allowed, f.pkg) {
				t.Errorf("%s imports %s; only %v may", f.path, p, allowed)
			}
			local := p[strings.LastIndex(p, "/")+1:]
			if p == "math/rand/v2" {
				local = "rand"
			}
			if imp.Name != nil {
				local = imp.Name.Name
			}
			if local == "." && slices.Contains(noDotImport, p) {
				t.Errorf("%s dot-imports %s; import it by name", f.path, p)
			}
			names[local] = p
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "Reveal" && !slices.Contains([]string{"secret", "mail", "app"}, f.pkg) {
				t.Errorf("%s: Reveal at %v; only secret, mail and app may reveal a secret", f.path, f.fset.Position(sel.Pos()))
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			p, ok := names[x.Name]
			if !ok {
				return true
			}
			full := p + "." + sel.Sel.Name
			if allowed, ok := confinedCalls[full]; ok && !slices.Contains(allowed, f.pkg) {
				t.Errorf("%s: %s at %v; only %v may", f.path, full, f.fset.Position(sel.Pos()), allowed)
			}
			if banned, ok := forbiddenCalls[full]; ok && slices.Contains(banned, f.pkg) {
				t.Errorf("%s: %s at %v; %s reaches files through the data folder's *os.Root", f.path, full, f.fset.Position(sel.Pos()), f.pkg)
			}
			return true
		})
	}
}

// trustedTypes are html/template's types that skip escaping. Production code
// may name only HTML, and only in sanitize, where sanitize.HTML.Template is
// the one conversion (architecture 3.3).
var trustedTypes = []string{"HTML", "HTMLAttr", "JS", "JSStr", "CSS", "URL", "Srcset"}

func TestTrustedHTML_OnlyInSanitize(t *testing.T) {
	for _, f := range parseModule(t) {
		if f.test || slices.Contains(testSupport, f.pkg) {
			continue
		}
		local := ""
		for _, imp := range f.ast.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "html/template" {
				local = "template"
				if imp.Name != nil {
					local = imp.Name.Name
				}
			}
		}
		if local == "" {
			continue
		}
		if local == "." || local == "_" {
			t.Errorf("%s imports html/template as %q; import it by name", f.path, local)
			continue
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != local || !slices.Contains(trustedTypes, sel.Sel.Name) {
				return true
			}
			if sel.Sel.Name != "HTML" || f.pkg != "sanitize" {
				t.Errorf("%s: template.%s at %v; trusted markup is sanitize.HTML, converted only by its Template method",
					f.path, sel.Sel.Name, f.fset.Position(sel.Pos()))
			}
			return true
		})
	}
}

var sqlRE = regexp.MustCompile(`(?is)^\s*(SELECT|INSERT|UPDATE|DELETE|REPLACE|CREATE|DROP|ALTER|PRAGMA|VACUUM|WITH|BEGIN|COMMIT|ROLLBACK)\s`)

// sqlAllowed are the packages whose production code may hold SQL: store
// (every statement of the app), and the importer, which reads Laravel's
// schema and is deleted after cutover. storetest and testkit are test
// support.
var sqlAllowed = []string{"store", "importer", "storetest", "testkit"}

// TestSQL_OnlyInStore: SQL text appears only in the allowed packages, and in
// store only as a constant, so TestQueries_Prepare sees every statement.
func TestSQL_OnlyInStore(t *testing.T) {
	for _, f := range parseModule(t) {
		if f.test {
			continue
		}
		inConst := map[*ast.BasicLit]bool{}
		for _, d := range f.ast.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
				ast.Inspect(g, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok {
						inConst[lit] = true
					}
					return true
				})
			}
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil || !sqlRE.MatchString(s) {
				return true
			}
			pos := f.fset.Position(lit.Pos())
			switch {
			case !slices.Contains(sqlAllowed, f.pkg):
				t.Errorf("%s: SQL outside store at %v: %.40q", f.path, pos, s)
			case f.pkg == "store" && !inConst[lit]:
				t.Errorf("%s: store SQL that is not a constant at %v: %.40q", f.path, pos, s)
			}
			return true
		})
	}
}

// queryMethods are the database/sql calls whose query argument TestSQL_StoreQueriesAreConstants
// checks, with that argument's index.
var queryMethods = map[string]int{
	"Exec": 0, "Query": 0, "QueryRow": 0, "Prepare": 0,
	"ExecContext": 1, "QueryContext": 1, "QueryRowContext": 1, "PrepareContext": 1,
}

// queryBuilders are the only functions in store that assemble SQL, from
// constant fragments (architecture 4.1).
var queryBuilders = []string{"searchSQL", "inList"}

// queryExempt are store functions whose query argument is not a constant
// on purpose, with the reason.
var queryExempt = map[string]string{
	"prepareSchema": "applies the embedded schema files, which TestSchema_MatchesLaravel checks",
}

// TestSQL_StoreQueriesAreConstants: in store, the query argument of every
// Exec, Query, QueryRow and Prepare call (and their Context forms) is a
// package-level constant, a call to searchSQL or inList, a function that
// returns only constants, or a parameter of a function every caller of which
// passes one of those (architecture 4.1). A store constant holding SQL is
// named ...SQL, so TestQueries_Prepare prepares it.
func TestSQL_StoreQueriesAreConstants(t *testing.T) {
	var files []goFile
	for _, f := range parseModule(t) {
		if f.pkg == "store" && !f.test {
			files = append(files, f)
		}
	}
	consts := map[string]bool{}
	funcs := map[string]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.ast.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				if d.Tok != token.CONST {
					continue
				}
				for _, spec := range d.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, name := range vs.Names {
						consts[name.Name] = true
						if i >= len(vs.Values) {
							continue
						}
						lit, ok := vs.Values[i].(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							continue
						}
						if v, _ := strconv.Unquote(lit.Value); sqlRE.MatchString(v) && !strings.HasSuffix(name.Name, "SQL") {
							t.Errorf("%s: constant %s holds SQL but its name does not end in SQL, so TestQueries_Prepare skips it", f.path, name.Name)
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil {
					funcs[d.Name.Name] = d
				}
			}
		}
	}
	// returnsConst: every return statement's first result is a constant
	// (countSQL picking a table's count statement).
	returnsConst := map[string]bool{}
	for name, fn := range funcs {
		if fn.Body == nil {
			continue
		}
		ok, n := true, 0
		ast.Inspect(fn.Body, func(nd ast.Node) bool {
			if _, isLit := nd.(*ast.FuncLit); isLit {
				return false
			}
			r, isRet := nd.(*ast.ReturnStmt)
			if !isRet {
				return true
			}
			n++
			if len(r.Results) == 0 {
				ok = false
				return false
			}
			// An empty string goes with an error return.
			switch first := r.Results[0].(type) {
			case *ast.Ident:
				ok = ok && consts[first.Name]
			case *ast.BasicLit:
				ok = ok && first.Value == `""`
			default:
				ok = false
			}
			return true
		})
		returnsConst[name] = ok && n > 0
	}

	type site struct {
		f    goFile
		fn   *ast.FuncDecl
		call *ast.CallExpr
		arg  int
	}
	// wrappers maps a function to the index of the parameter it passes on
	// as a query; their callers are checked like the database calls.
	wrappers := map[string]int{}
	paramIndex := func(fn *ast.FuncDecl, name string) int {
		i := 0
		for _, field := range fn.Type.Params.List {
			for _, n := range field.Names {
				if n.Name == name {
					return i
				}
				i++
			}
			if len(field.Names) == 0 {
				i++
			}
		}
		return -1
	}
	localFromConstFunc := func(fn *ast.FuncDecl, name string) bool {
		ok, seen := true, false
		ast.Inspect(fn.Body, func(nd ast.Node) bool {
			as, isAssign := nd.(*ast.AssignStmt)
			if !isAssign {
				return true
			}
			for i, lhs := range as.Lhs {
				id, isIdent := lhs.(*ast.Ident)
				if !isIdent || id.Name != name {
					continue
				}
				seen = true
				var rhs ast.Expr
				if len(as.Rhs) == len(as.Lhs) {
					rhs = as.Rhs[i]
				} else if i == 0 && len(as.Rhs) == 1 {
					rhs = as.Rhs[0]
				}
				call, isCall := rhs.(*ast.CallExpr)
				callee, isIdent := func() (*ast.Ident, bool) {
					if !isCall {
						return nil, false
					}
					c, ok := call.Fun.(*ast.Ident)
					return c, ok
				}()
				if !isIdent || !returnsConst[callee.Name] {
					ok = false
				}
			}
			return true
		})
		return ok && seen
	}
	var check func(s site) string
	check = func(s site) string {
		if s.arg >= len(s.call.Args) {
			return ""
		}
		switch a := s.call.Args[s.arg].(type) {
		case *ast.Ident:
			if consts[a.Name] {
				return ""
			}
			if s.fn != nil {
				if _, ok := queryMethods[s.fn.Name.Name]; ok && s.fn.Recv != nil && paramIndex(s.fn, a.Name) >= 0 {
					return "" // a Querier method passing its own query on: its callers are checked
				}
				if i := paramIndex(s.fn, a.Name); i >= 0 {
					wrappers[s.fn.Name.Name] = i
					return ""
				}
				if localFromConstFunc(s.fn, a.Name) {
					return ""
				}
			}
		case *ast.CallExpr:
			if id, ok := a.Fun.(*ast.Ident); ok && (slices.Contains(queryBuilders, id.Name) || returnsConst[id.Name]) {
				return ""
			}
		}
		if s.fn != nil {
			if _, ok := queryExempt[s.fn.Name.Name]; ok {
				return ""
			}
		}
		return fmt.Sprintf("%s: query argument at %v is not a constant, searchSQL, inList or a parameter fed only constants",
			s.f.path, s.f.fset.Position(s.call.Args[s.arg].Pos()))
	}
	collect := func(match func(call *ast.CallExpr) (int, bool)) []site {
		var out []site
		for _, f := range files {
			for _, d := range f.ast.Decls {
				fn, _ := d.(*ast.FuncDecl)
				ast.Inspect(d, func(nd ast.Node) bool {
					call, ok := nd.(*ast.CallExpr)
					if !ok {
						return true
					}
					if arg, ok := match(call); ok {
						out = append(out, site{f: f, fn: fn, call: call, arg: arg})
					}
					return true
				})
			}
		}
		return out
	}
	var problems []string
	for _, s := range collect(func(call *ast.CallExpr) (int, bool) {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return 0, false
		}
		i, ok := queryMethods[sel.Sel.Name]
		return i, ok
	}) {
		if p := check(s); p != "" {
			problems = append(problems, p)
		}
	}
	for checked := map[string]bool{}; len(checked) < len(wrappers); {
		for name, idx := range wrappers {
			if checked[name] {
				continue
			}
			checked[name] = true
			for _, s := range collect(func(call *ast.CallExpr) (int, bool) {
				id, ok := call.Fun.(*ast.Ident)
				return idx, ok && id.Name == name
			}) {
				if p := check(s); p != "" {
					problems = append(problems, p)
				}
			}
		}
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// nestedPackages are the folders allowed one level deeper, under their
// parent package, which the import table counts them as (but for ownRow):
// web's embedded files (templates, assets, public) and its file-serving
// helpers (static).
// go:embed cannot reach outside a package's folder, so each embedded tree
// is its own package beside the files it embeds.
var nestedPackages = map[string][]string{
	"web": {"static", "templates", "assets", "public"},
}

// TestPackages_OneLevelUnderInternal: every application package is a
// folder directly under internal/ (architecture 1, 18), but for
// nestedPackages. packageOf folds a deeper folder into its parent, so one
// would escape the import table.
func TestPackages_OneLevelUnderInternal(t *testing.T) {
	for _, f := range parseModule(t) {
		parts := strings.Split(f.path, "/")
		if parts[0] != "internal" || len(parts) <= 3 {
			continue
		}
		if len(parts) == 4 && slices.Contains(nestedPackages[parts[1]], parts[2]) {
			continue
		}
		t.Errorf("%s: packages sit one level under internal/, not in internal/%s", f.path, strings.Join(parts[1:len(parts)-1], "/"))
	}
}

// TestRoutes_LiteralsOnlyInRoutesFile: production code writes a web.Route
// literal only in internal/web/routes.go, so the table is one file
// (architecture 2.1, 2.9). Tests add rows of their own.
func TestRoutes_LiteralsOnlyInRoutesFile(t *testing.T) {
	isRoute := func(f goFile, e ast.Expr) bool {
		switch e := e.(type) {
		case *ast.Ident:
			return f.path == "internal/web/"+filepath.Base(f.path) && e.Name == "Route"
		case *ast.SelectorExpr:
			x, ok := e.X.(*ast.Ident)
			return ok && x.Name == "web" && e.Sel.Name == "Route"
		}
		return false
	}
	for _, f := range parseModule(t) {
		if f.test || f.path == "internal/web/routes.go" {
			continue
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || lit.Type == nil {
				return true
			}
			typ := lit.Type
			if arr, ok := typ.(*ast.ArrayType); ok {
				typ = arr.Elt
			}
			if isRoute(f, typ) {
				t.Errorf("%s: a Route literal at %v; the route table lives in internal/web/routes.go", f.path, f.fset.Position(lit.Pos()))
			}
			return true
		})
	}
}

// TestRouter_MuxOnlyInRouterFile: the ServeMux is built and given its
// patterns only in internal/web/router.go (architecture 2.9), so every
// pattern comes from the route table. Production code never uses the
// default mux. go/parser has no types, so the server's mux field is
// checked by name: outside router.go it is only assigned from buildMux or
// asked Handler and ServeHTTP (2.2 steps 9 and 10), so no alias of it can
// reach Handle.
func TestRouter_MuxOnlyInRouterFile(t *testing.T) {
	for _, f := range parseModule(t) {
		if f.test {
			continue
		}
		local := ""
		for _, imp := range f.ast.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "net/http" {
				local = "http"
				if imp.Name != nil {
					local = imp.Name.Name
				}
			}
		}
		inRouter := f.path == "internal/web/router.go"
		allowed := map[*ast.SelectorExpr]bool{}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if inner, ok := n.X.(*ast.SelectorExpr); ok && (n.Sel.Name == "Handler" || n.Sel.Name == "ServeHTTP") {
					allowed[inner] = true
				}
			case *ast.AssignStmt:
				if len(n.Lhs) == 1 && len(n.Rhs) == 1 {
					if call, ok := n.Rhs[0].(*ast.CallExpr); ok && strings.HasSuffix(exprName(call.Fun), ".buildMux") {
						if lhs, ok := n.Lhs[0].(*ast.SelectorExpr); ok {
							allowed[lhs] = true
						}
					}
				}
			}
			return true
		})
		ast.Inspect(f.ast, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pos := f.fset.Position(sel.Pos())
			if x, ok := sel.X.(*ast.Ident); ok && local != "" && x.Name == local {
				switch sel.Sel.Name {
				case "Handle", "HandleFunc", "DefaultServeMux":
					t.Errorf("%s: http.%s at %v; routes go through the table and router.go's mux", f.path, sel.Sel.Name, pos)
				case "NewServeMux":
					if !inRouter {
						t.Errorf("%s: http.NewServeMux at %v; only internal/web/router.go builds the mux", f.path, pos)
					}
				}
				return true
			}
			if inRouter {
				return true
			}
			if sel.Sel.Name == "mux" && !allowed[sel] {
				t.Errorf("%s: %s at %v; outside router.go the mux is only asked Handler and ServeHTTP", f.path, exprName(sel), pos)
			}
			if (sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc") && strings.Contains(strings.ToLower(exprName(sel.X)), "mux") {
				t.Errorf("%s: %s.%s at %v; only internal/web/router.go registers patterns", f.path, exprName(sel.X), sel.Sel.Name, pos)
			}
			return true
		})
	}
}

// exprName is a selector chain as written (s.mux), or "".
func exprName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return exprName(e.X) + "." + e.Sel.Name
	}
	return ""
}

// TestDemo_Usages: demo mode is one value, demo.Policy (architecture 15).
// Only app builds it and only app and web hold it; config's Demo block is
// read only by config, demo and app, which hands it to demo.New.
func TestDemo_Usages(t *testing.T) {
	holders := []string{"demo", "app", "web"}
	readers := []string{"config", "demo", "app"}
	for _, f := range parseModule(t) {
		if f.test || slices.Contains(testSupport, f.pkg) {
			continue
		}
		local := ""
		for _, imp := range f.ast.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == module+"/internal/demo" {
				local = "demo"
				if imp.Name != nil {
					local = imp.Name.Name
				}
				if !slices.Contains(holders, f.pkg) {
					t.Errorf("%s imports demo; only %v hold the policy", f.path, holders)
				}
			}
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pos := f.fset.Position(sel.Pos())
			if x, ok := sel.X.(*ast.Ident); ok && local != "" && x.Name == local && sel.Sel.Name == "New" && f.pkg != "app" {
				t.Errorf("%s: demo.New at %v; only app builds the policy", f.path, pos)
			}
			if sel.Sel.Name != "Demo" || slices.Contains(readers, f.pkg) {
				return true
			}
			name := exprName(sel.X)
			last := strings.ToLower(name[strings.LastIndex(name, ".")+1:])
			if last == "config" || last == "cfg" {
				t.Errorf("%s: %s.Demo at %v; ask demo.Policy instead", f.path, name, pos)
			}
			return true
		})
	}
}

// TestPackageNames: one lowercase noun, none of the banned names.
func TestPackageNames(t *testing.T) {
	banned := []string{"util", "utils", "common", "helpers", "models", "services", "base", "core"}
	for _, f := range parseModule(t) {
		name := strings.TrimSuffix(f.ast.Name.Name, "_test")
		if slices.Contains(banned, name) || strings.ToLower(name) != name || strings.Contains(name, "_") {
			t.Errorf("%s: package name %q", f.path, f.ast.Name.Name)
		}
	}
}

// epochWriteRE matches a statement that writes users.session_epoch.
var epochWriteRE = regexp.MustCompile(`(?is)^\s*(UPDATE|INSERT|REPLACE)\b.*\bsession_epoch\b`)

// epochWriters are the only SQL constants that write users.session_epoch:
// the revocation's UPDATE and the importer's copy of Laravel's users.
var epochWriters = []string{"revokeUserSQL", "importUserSQL"}

// TestArch_OneEpochWriter: the session epoch has one writer (architecture
// 5.3). Only auth (auth.Revoke) and store itself name store.RevokeUser, and
// the only statements that write session_epoch are epochWriters, so a
// revocation can never move the epoch without session_invalidated_at, nor a
// second path bump it on its own.
func TestArch_OneEpochWriter(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range parseModule(t) {
		storeName := ""
		for _, imp := range f.ast.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == module+"/internal/store" {
				storeName = "store"
				if imp.Name != nil {
					storeName = imp.Name.Name
				}
			}
		}
		constName := map[*ast.BasicLit]string{}
		for _, d := range f.ast.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, v := range vs.Values {
					if lit, ok := v.(*ast.BasicLit); ok && i < len(vs.Names) {
						constName[lit] = vs.Names[i].Name
					}
				}
			}
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				x, ok := n.X.(*ast.Ident)
				if ok && storeName != "" && x.Name == storeName && n.Sel.Name == "RevokeUser" && f.pkg != "auth" && f.pkg != "store" {
					t.Errorf("%s: store.RevokeUser at %v; only auth.Revoke moves the session epoch", f.path, f.fset.Position(n.Pos()))
				}
			case *ast.BasicLit:
				if n.Kind != token.STRING || f.test {
					return true
				}
				s, err := strconv.Unquote(n.Value)
				if err != nil || !epochWriteRE.MatchString(s) {
					return true
				}
				name := constName[n]
				if f.pkg != "store" || !slices.Contains(epochWriters, name) {
					t.Errorf("%s: a statement writing session_epoch at %v (%q); only %v may", f.path, f.fset.Position(n.Pos()), name, epochWriters)
					return true
				}
				seen[name] = true
			}
			return true
		})
	}
	for _, name := range epochWriters {
		if !seen[name] {
			t.Errorf("store has no constant %s writing session_epoch: the check is out of date", name)
		}
	}
}

// memoryWriteRE finds the statements that write a table the search index
// depends on: the verb, the table written (with any schema prefix and any
// quoting), then the rest of the statement (for the SET list of an UPDATE).
var memoryWriteRE = regexp.MustCompile("(?is)\\b(INSERT(?:\\s+OR\\s+\\w+)?\\s+INTO|REPLACE\\s+INTO|DELETE\\s+FROM|UPDATE(?:\\s+OR\\s+\\w+)?)" +
	"\\s+(?:[\"`\\[]?\\w+[\"`\\]]?\\.)?[\"`\\[]?(memories_fts|memories|memory_tag|child_memory|web_clippings|tags)\\b[\"`\\]]?([^;]*)")

// indexColumns are, per table written by an UPDATE, the columns whose
// change moves the index; an UPDATE of any other column of web_clippings
// (the content fetch) or tags is free. Every write to the other tables
// counts.
var indexColumns = map[string]*regexp.Regexp{
	"web_clippings": regexp.MustCompile("(?is)\\bSET\\b.*[\"`\\[]?\\b(url|deleted_at|memory_id)\\b[\"`\\]]?\\s*="),
	"tags":          regexp.MustCompile("(?is)\\bSET\\b.*[\"`\\[]?\\b(name|deleted_at)\\b[\"`\\]]?\\s*="),
}

// upsertRE marks an INSERT that may overwrite an existing row.
var upsertRE = regexp.MustCompile(`(?i)\bOR\s+REPLACE\b|\bON\s+CONFLICT\b`)

// memoryWrite is one statement of a string literal that moves the index.
type memoryWrite struct{ verb, table string }

// memoryWrites lists the statements in s that write what the search index
// depends on. A plain INSERT into tags is free (a new tag is pivoted to
// nothing), and so is an UPDATE of tags or web_clippings that sets none of
// the indexed columns.
func memoryWrites(s string) []memoryWrite {
	var out []memoryWrite
	for _, m := range memoryWriteRE.FindAllStringSubmatch(s, -1) {
		verb, table, rest := strings.ToUpper(strings.Fields(m[1])[0]), strings.ToLower(m[2]), m[3]
		if verb == "INSERT" && table == "tags" && !upsertRE.MatchString(m[0]) {
			continue
		}
		if re, ok := indexColumns[table]; ok && verb == "UPDATE" && !re.MatchString(rest) {
			continue
		}
		out = append(out, memoryWrite{verb, table})
	}
	return out
}

func TestArch_MemoryWritesClassifier(t *testing.T) {
	for _, c := range []struct {
		sql   string
		table string // "" when the statement is free
	}{
		{`UPDATE memories SET title = ? WHERE id = ?`, "memories"},
		{`UPDATE web_clippings SET url = ?`, "web_clippings"},
		{`UPDATE web_clippings SET "url" = ?`, "web_clippings"},
		{"UPDATE web_clippings SET `memory_id` = ?", "web_clippings"},
		{`UPDATE web_clippings SET title = ?, fetch_attempts = ? WHERE id = ?`, ""},
		{`UPDATE tags SET "deleted_at" = ?`, "tags"},
		{`UPDATE tags SET [name] = ?`, "tags"},
		{`UPDATE tags SET updated_at = ? WHERE id = ?`, ""},
		{`INSERT INTO tags (name, slug) VALUES (?, ?)`, ""},
		{`INSERT OR REPLACE INTO tags (id, name, slug) VALUES (?, ?, ?)`, "tags"},
		{`INSERT INTO tags (name, slug) VALUES (?, ?) ON CONFLICT (slug) DO UPDATE SET name = excluded.name`, "tags"},
		{`REPLACE INTO tags (id, name) VALUES (?, ?)`, "tags"},
		{`DELETE FROM main.memories WHERE id = ?`, "memories"},
		{`DELETE FROM "main"."memories" WHERE id = ?`, "memories"},
		{"DELETE FROM `memory_tag` WHERE memory_id = ?", "memory_tag"},
		{`INSERT INTO [child_memory] (child_id, memory_id) VALUES (?, ?)`, "child_memory"},
		{`DELETE FROM memories_fts`, "memories_fts"},
		{`SELECT id FROM memories`, ""},
		{`UPDATE media SET deleted_at = ?`, ""},
	} {
		got := memoryWrites(c.sql)
		switch {
		case c.table == "" && len(got) != 0:
			t.Errorf("%s: counted as a write of %s, want free", c.sql, got[0].table)
		case c.table != "" && (len(got) != 1 || got[0].table != c.table):
			t.Errorf("%s: %v, want one write of %s", c.sql, got, c.table)
		}
	}
}

// memoryWritersFile is the one file that may write them (architecture 4.5).
const memoryWritersFile = "internal/store/memories.go"

// TestArch_MemoryWritesOnlyInStoreMemories: only store/memories.go holds
// SQL that writes memories, memory_tag, child_memory, memories_fts,
// web_clippings (a new row, a delete, or an update of url, deleted_at or
// memory_id) or tags (a delete, or an update of name or deleted_at), so
// every change the search index depends on goes through a mutator that
// reindexes in the same transaction. The importer's import*SQL constants
// in store/imports.go are the one exception (architecture 4.5), and they
// may not write memories_fts: the importer rebuilds the index with
// store.RebuildSearchIndex, never copies Laravel's rows. An INSERT
// into tags is free: a new tag is pivoted to nothing. Test files may write
// anything, to build drift on purpose.
func TestArch_MemoryWritesOnlyInStoreMemories(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range parseModule(t) {
		if f.test {
			continue
		}
		constName := map[*ast.BasicLit]string{}
		for _, d := range f.ast.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, v := range vs.Values {
					if lit, ok := v.(*ast.BasicLit); ok && i < len(vs.Names) {
						constName[lit] = vs.Names[i].Name
					}
				}
			}
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for _, w := range memoryWrites(s) {
				verb, table := w.verb, w.table
				name := constName[lit]
				switch {
				case f.path == memoryWritersFile:
					seen[table] = true
				case f.path == "internal/store/imports.go" && strings.HasPrefix(name, "import") && table != "memories_fts":
				default:
					t.Errorf("%s: %s %s at %v (%q); only %s may write it, so the search index stays in step",
						f.path, verb, table, f.fset.Position(lit.Pos()), name, memoryWritersFile)
				}
			}
			return true
		})
	}
	for _, table := range []string{"memories", "memory_tag", "child_memory", "memories_fts", "web_clippings", "tags"} {
		if !seen[table] {
			t.Errorf("%s writes no %s: the check is out of date", memoryWritersFile, table)
		}
	}
}
