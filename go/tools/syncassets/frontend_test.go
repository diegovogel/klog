package main

// Ports of tests/Feature/FrontendSourceTest.php, run over the copies the Go
// binary embeds (internal/web/assets, templates and public), which
// TestAssets_SameAsPHP keeps equal to the PHP tree. The files are served as
// they are, with no bundler, so these checks catch what a bundler used to.

import (
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/web/assets"
	"github.com/diegovogel/klog/internal/web/public"
	"github.com/diegovogel/klog/internal/web/templates"
)

// PCRE's \s (no /u flag) also matches the vertical tab, which Go's \s does
// not; \w is ASCII in both.
const pcreSpace = `[\t\n\v\f\r ]`

// The three patterns of importSpecifiers() in FrontendSourceTest.php, without
// the look-behind (?<![\w$.]), the look-ahead (?![\w$]) and the back
// reference \1, which RE2 lacks: findSpecifiers checks the look-arounds by
// hand, and the specifier is one alternative per quote character, which is
// what ([\'"`])([^\'"`\n]+)\1 accepts, since the body holds no quote.
var (
	bindings  = `[\w$*{},\t\n\v\f\r ]+?`
	specifier = `(?:'([^'"` + "`" + `\n]+)'|"([^'"` + "`" + `\n]+)"|` + "`" + `([^'"` + "`" + `\n]+)` + "`" + `)`

	importPatterns = []struct {
		re        *regexp.Regexp
		keyword   string
		lookahead bool
	}{
		{regexp.MustCompile(`import` + pcreSpace + `*(?:` + bindings + pcreSpace + `*from` + pcreSpace + `*)?` + specifier), "import", true},
		{regexp.MustCompile(`export` + pcreSpace + `*` + bindings + pcreSpace + `*from` + pcreSpace + `*` + specifier), "export", true},
		{regexp.MustCompile(`import` + pcreSpace + `*\(` + pcreSpace + `*` + specifier), "import", false},
	}
)

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// importSpecifiers is the port of the PHP helper: every specifier the three
// patterns find, in the order of their offsets, one per offset.
func importSpecifiers(source string) []string {
	found := map[int]string{}
	for _, p := range importPatterns {
		pos := 0
		for pos <= len(source) {
			loc := p.re.FindStringSubmatchIndex(source[pos:])
			if loc == nil {
				break
			}
			start := pos + loc[0]
			if start > 0 {
				if c := source[start-1]; isWordByte(c) || c == '$' || c == '.' {
					pos = start + 1
					continue
				}
			}
			if after := start + len(p.keyword); p.lookahead && after < len(source) && (isWordByte(source[after]) || source[after] == '$') {
				pos = start + 1
				continue
			}
			for g := 1; g <= 3; g++ {
				if loc[2*g] >= 0 {
					found[pos+loc[2*g]] = source[pos+loc[2*g] : pos+loc[2*g+1]]
				}
			}
			pos += loc[1]
		}
	}
	offsets := make([]int, 0, len(found))
	for o := range found {
		offsets = append(offsets, o)
	}
	slices.Sort(offsets)
	out := []string{}
	for _, o := range offsets {
		out = append(out, found[o])
	}
	return out
}

// frontendFiles lists the files under dir of the embedded assets with the
// given extension (File::allFiles skips dotfiles).
func frontendFiles(t *testing.T, dir, ext string) []string {
	t.Helper()
	var out []string
	err := fs.WalkDir(assets.FS, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() && path.Ext(p) == "."+ext {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("no .%s files under %s", ext, dir)
	}
	return out
}

func readAsset(t *testing.T, fsys fs.FS, p string) string {
	t.Helper()
	b, err := fs.ReadFile(fsys, p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func isFile(fsys fs.FS, p string) bool {
	info, err := fs.Stat(fsys, p)
	return err == nil && info.Mode().IsRegular()
}

func TestFrontendSource_ScriptImports_FindsEveryFormOfImport(t *testing.T) {
	cases := []struct {
		name, source string
		want         []string
	}{
		{"side-effect import", "import './a.js'", []string{"./a.js"}},
		{"named import", "import { post, del } from './http.js'", []string{"./http.js"}},
		{"default and namespace imports", "import a from \"./a.js\"\nimport * as b from './b.js'", []string{"./a.js", "./b.js"}},
		{"import over several lines", "import {\n    post,\n    del,\n} from './http'\n", []string{"./http"}},
		{"import without spaces", "import{a}from'./a.js';import'./b.js'", []string{"./a.js", "./b.js"}},
		{"import after another statement", "const x = 1; import './late'", []string{"./late"}},
		{"re-exports", "export * from './a.js'\nexport {\n    b,\n} from './b.js'", []string{"./a.js", "./b.js"}},
		{"import() call", "const a = await import('./a.js')\nimport(\n    \"./b.js\"\n)", []string{"./a.js", "./b.js"}},
		{"import() call with a template literal", "import(`./components/tag-input`)", []string{"./components/tag-input"}},
		{"bare specifier", "import axios from 'axios'", []string{"axios"}},
		{"no imports", "export const important = 'import'\nexport function get (url) { return fetch(url) }\nconst text = \"imports nothing from here\"", []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := importSpecifiers(c.source); !slices.Equal(got, c.want) {
				t.Errorf("importSpecifiers(%q) = %q, want %q", c.source, got, c.want)
			}
		})
	}
}

func TestFrontendSource_ScriptImports_UsesRelativeSpecifiersThatEndInJsAndPointAtAFile(t *testing.T) {
	checked := 0
	for _, file := range frontendFiles(t, "js", "js") {
		for _, spec := range importSpecifiers(readAsset(t, assets.FS, file)) {
			label := file + " imports " + spec
			if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
				t.Errorf("%s (not relative)", label)
			}
			if !strings.HasSuffix(spec, ".js") {
				t.Errorf("%s (no .js extension)", label)
			}
			if !isFile(assets.FS, path.Join(path.Dir(file), spec)) {
				t.Errorf("%s (file not found)", label)
			}
			checked++
		}
	}
	if checked < 14 {
		t.Errorf("checked %d imports, want at least 14", checked)
	}
}

func TestFrontendSource_ScriptImports_ImportsEveryComponentFromTheEntryScript(t *testing.T) {
	entry := readAsset(t, assets.FS, "js/app.js")
	components, err := fs.ReadDir(assets.FS, "js/components")
	if err != nil {
		t.Fatal(err)
	}
	if len(components) == 0 {
		t.Fatal("no components")
	}
	for _, c := range components {
		if c.IsDir() || strings.HasPrefix(c.Name(), ".") {
			continue
		}
		if want := "import './components/" + c.Name() + "'"; !strings.Contains(entry, want) {
			t.Errorf("js/app.js lacks %q", want)
		}
	}
}

var cssImportRE = regexp.MustCompile(`@import` + pcreSpace + `+(?:url\(` + pcreSpace + `*)?['"]?([^'"\t\n\v\f\r );]+)`)

func TestFrontendSource_StylesheetImports_PointsEveryImportAtAFile(t *testing.T) {
	checked := 0
	for _, file := range frontendFiles(t, "css", "css") {
		for _, m := range cssImportRE.FindAllStringSubmatch(readAsset(t, assets.FS, file), -1) {
			if !isFile(assets.FS, path.Join(path.Dir(file), m[1])) {
				t.Errorf("%s imports %s (file not found)", file, m[1])
			}
			checked++
		}
	}
	if checked < 17 {
		t.Errorf("checked %d imports, want at least 17", checked)
	}
}

func TestFrontendSource_StylesheetImports_ImportsEveryStylesheetFromTheEntryStylesheet(t *testing.T) {
	entry := readAsset(t, assets.FS, "css/app.css")
	for _, file := range frontendFiles(t, "css", "css") {
		rel := strings.TrimPrefix(file, "css/")
		if rel == "app.css" {
			continue
		}
		if want := `@import "` + rel + `";`; !strings.Contains(entry, want) {
			t.Errorf("css/app.css lacks %q", want)
		}
	}
}

var prefixedRE = regexp.MustCompile(`(user-select|backdrop-filter)` + pcreSpace + `*:` + pcreSpace + `*([^;}]+);`)

// phpTrimSet is what PHP's trim() and rtrim() remove by default.
const phpTrimSet = " \t\n\r\x00\x0B"

func TestFrontendSource_VendorPrefixes_WritesTheWebkitTwinAboveEveryPropertySafariStillNeedsItFor(t *testing.T) {
	checked := 0
	for _, file := range frontendFiles(t, "css", "css") {
		if strings.TrimPrefix(file, "css/") == "pico.min.css" {
			continue
		}
		css := readAsset(t, assets.FS, file)
		pos := 0
		for {
			loc := prefixedRE.FindStringSubmatchIndex(css[pos:])
			if loc == nil {
				break
			}
			start := pos + loc[0]
			// The look-behind (?<![\w-]) of the PHP pattern.
			if start > 0 && (isWordByte(css[start-1]) || css[start-1] == '-') {
				pos = start + 1
				continue
			}
			property := css[pos+loc[2] : pos+loc[3]]
			value := css[pos+loc[4] : pos+loc[5]]
			twin := "-webkit-" + property + ": " + strings.Trim(value, phpTrimSet) + ";"
			if !strings.HasSuffix(strings.TrimRight(css[:start], phpTrimSet), twin) {
				t.Errorf("%s needs %q on the line above %q", file, twin, css[start:pos+loc[1]])
			}
			checked++
			pos += loc[1]
		}
	}
	if checked < 5 {
		t.Errorf("checked %d properties, want at least 5", checked)
	}
}

var buildToolRE = regexp.MustCompile(`(?i)\b(axios|vite)\b`)

// The PHP test reads every file under resources/ (views, CSS, JS) and
// package.json. The Go app has no package.json; its views are the templates,
// and the public files are read too.
func TestFrontendSource_RemovedBuildTooling_LeavesNoMentionOfAxiosOrViteInTheFrontEnd(t *testing.T) {
	count := 0
	for name, fsys := range map[string]fs.FS{"assets": assets.FS, "templates": templates.FS, "public": public.FS} {
		err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if buildToolRE.MatchString(readAsset(t, fsys, p)) {
				t.Errorf("%s/%s mentions axios or vite", name, p)
			}
			count++
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if count <= 40 {
		t.Errorf("read %d files, want more than 40", count)
	}
}

func TestFrontendSource_RemovedBuildTooling_HasNoViteConfig(t *testing.T) {
	module, err := moduleDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(module), module} {
		matches, err := filepath.Glob(filepath.Join(dir, "vite.config.*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) > 0 {
			t.Errorf("found %v", matches)
		}
	}
}

func TestFrontendSource_ServiceWorker_CachesTheVersionedAssetPathAndNotTheOldBuildPath(t *testing.T) {
	worker := readAsset(t, public.FS, "sw.js")
	if !strings.Contains(worker, "url.pathname.startsWith('/assets/')") {
		t.Error("sw.js does not cache /assets/")
	}
	if strings.Contains(worker, "/build/") {
		t.Error("sw.js still mentions /build/")
	}
}

var cacheNameRE = regexp.MustCompile(`(?m)^const CACHE_NAME = 'klog-v\d+'$`)

func TestFrontendSource_ServiceWorker_NoLongerUsesTheCacheNameFromTheBuildEraSoThatCacheIsDropped(t *testing.T) {
	worker := readAsset(t, public.FS, "sw.js")
	if !cacheNameRE.MatchString(worker) {
		t.Error("sw.js has no `const CACHE_NAME = 'klog-vN'` line")
	}
	if strings.Contains(worker, "'klog-v1'") {
		t.Error("sw.js still uses 'klog-v1'")
	}
}
