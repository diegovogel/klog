package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/diegovogel/klog/tools/internal/phptests"
)

// A generator writes one golden from a PHP script run against the PHP
// checkout (architecture 13.5). php_tests.json is the exception: it comes
// from Pest's own lister (phptests.go) and keeps its own format.
//
// To add a golden: write go/tools/golden/php/NAME.php, which returns a
// closure taking the booted Laravel app and returning the data (boot.php
// prints it as JSON), and add a row here naming the files of the PHP
// checkout whose contents decide that data and the Composer packages whose
// version does, including any helper file the script requires.
// TestGolden_SourcesCurrent then fails when any of them changes without
// `go run ./tools/golden`.
type generator struct {
	file     string                              // under testdata/golden/
	script   string                              // under tools/golden/php/
	sources  func(repo string) ([]string, error) // repo-relative paths, besides boot.php and the script
	packages []string                            // Composer packages, versions from composer.lock
	generate string                              // package (from go/) whose `go generate` reads this golden
}

var generators = []generator{
	{
		file:   "schema.json",
		script: "schema.php",
		// The migrations decide the schema; config/database.php decides the
		// connection (foreign keys, journal mode) they run on; the Laravel
		// version decides the SQL its schema grammar writes.
		sources:  globs("database/migrations/*.php", "config/database.php"),
		packages: []string{"laravel/framework"},
	},
	{
		file:   "laravel_crypt.json",
		script: "laravel_crypt.php",
		// The User casts decide what is encrypted and how; the Laravel version
		// decides the Encrypter's format. seeded_iv.php fixes the IVs.
		sources:  globs("app/Models/User.php", "go/tools/golden/php/seeded_iv.php"),
		packages: []string{"laravel/framework"},
	},
	// The goldens of internal/sanitize. The HTML ones run the HTML corpus and
	// the seeded sets (lib.php, html_corpus.php, html_fuzz.php) through the
	// PHP class each ports.
	{
		file:    "sanitizer.json",
		script:  "sanitizer.php",
		sources: globs("app/Services/HtmlSanitizer.php", htmlLib, htmlCorpus, htmlFuzz),
	},
	{
		file:    "extractor.json",
		script:  "extractor.php",
		sources: globs("app/Services/WebClippingContentService.php", htmlLib, htmlCorpus, htmlFuzz),
	},
	{
		file:    "strip_tags.json",
		script:  "strip_tags.php",
		sources: globs("app/Services/HtmlSanitizer.php", "app/Services/WebClippingContentService.php", htmlLib, htmlCorpus, htmlFuzz),
	},
	{
		file:    "index_text.json",
		script:  "index_text.php",
		sources: globs("app/Services/SearchIndexer.php", "app/Services/HtmlSanitizer.php", htmlLib, htmlCorpus, htmlFuzz),
	},
	{
		file:   "entities.json",
		script: "entities.php",
		// PHP's own functions, plus Laravel's e() (EncodedHtmlString); the
		// name list is what html_entity_decode() is asked about.
		sources:  globs(htmlLib, htmlCorpus, "go/tools/golden/php/html5_entity_names.txt"),
		packages: []string{"laravel/framework"},
		generate: "./internal/sanitize", // tables.go
	},
	// The goldens of internal/validate.
	{
		file:   "trim.json",
		script: "trim.php",
		// Str::trim and the two input middleware are the framework's;
		// bootstrap/app.php decides that both run.
		sources:  globs("bootstrap/app.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "symfony/http-foundation"},
	},
	{
		file:   "filter_bool.json",
		script: "filter_bool.php",
		// filter_var is PHP's; Request::boolean and the two input
		// middleware are the framework's, and bootstrap/app.php decides
		// that both middleware run.
		sources:  globs("bootstrap/app.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "symfony/http-foundation"},
	},
	{
		file:   "input_shape.json",
		script: "input_shape.php",
		// PHP itself parses the query and body (php -S runs the
		// script's router); Symfony builds the request from what PHP
		// filled, and Laravel merges files into all() after the two
		// input middleware.
		sources:  globs("bootstrap/app.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "symfony/http-foundation"},
	},
	{
		file:   "validation.json",
		script: "validation.php",
		// Every form request and controller whose rules the cases run,
		// the enums and services their rules read, the upload config
		// and the migrations the seeded rows go through; the framework
		// decides the rules and messages, egulias the email rule,
		// brick/math the size comparisons.
		sources: globs("app/Http/Requests/*.php", "app/Http/Requests/Auth/*.php",
			"app/Http/Requests/Settings/*.php", "app/Http/Controllers/TwoFactorSettingsController.php",
			"app/Enums/*.php", "app/Services/TwoFactorConfigService.php", "config/klog.php",
			"database/migrations/*.php", "bootstrap/app.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "egulias/email-validator", "doctrine/lexer", "brick/math",
			"symfony/http-foundation", "symfony/mime", "nesbot/carbon"},
	},
	// The golden of internal/web/static.
	{
		file:   "assets.json",
		script: "assets.php",
		// The asset files decide the version and the bodies; the manifest,
		// its binding (AppServiceProvider), the controller, the route and
		// the middleware decide the headers; routes/web.php also holds the
		// PWA manifest. Symfony decides the file response, Laravel the rest.
		sources: staticAssetSources(globs(
			"app/Services/AssetManifest.php", "app/Http/Controllers/AssetController.php",
			"app/Providers/AppServiceProvider.php", "app/Http/Middleware/SecurityHeaders.php",
			"routes/web.php", "bootstrap/app.php", "go/tools/golden/php/lib.php",
		)),
		packages: []string{"laravel/framework", "symfony/http-foundation"},
	},
	// The goldens of the HTTP layer (internal/web).
	{
		file:   "routes.json",
		script: "routes.php",
		// The route files and the middleware configuration decide the
		// table; the middleware classes and the provider decide aliases,
		// groups and priority; the Laravel version decides how the router
		// gathers and sorts them. config/filesystems.php decides whether
		// Laravel registers the local disk's storage routes (D42).
		sources: globs("routes/web.php", "bootstrap/app.php", "app/Http/Middleware/*.php",
			"app/Http/Controllers/*.php", "app/Http/Controllers/Auth/*.php",
			"app/Providers/AppServiceProvider.php", "config/filesystems.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework"},
	},
	{
		file:   "http_errors.json",
		script: "http_errors.php",
		// The error responses come from the framework (its exception
		// handler and error views) and Symfony's fallback page; the app
		// decides the global middleware (security headers, method
		// override, maintenance) and the routes the cases request.
		sources: globs("routes/web.php", "bootstrap/app.php", "app/Http/Middleware/*.php",
			"app/Providers/AppServiceProvider.php", "app/Models/Memory.php", "config/app.php",
			"go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "symfony/error-handler", "symfony/http-foundation",
			"symfony/http-kernel"},
	},
	{
		file:     "expects_json.json",
		script:   "expects_json.php",
		sources:  globs("go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "symfony/http-foundation"},
	},
	// The goldens of authentication (internal/auth and internal/mail).
	{
		file:   "bcrypt.json",
		script: "bcrypt.php",
		// password_hash, password_verify and crypt are PHP's; the app has no
		// config/hashing.php, so the framework's defaults and its
		// BcryptHasher decide the rest. TimingSafeUserProvider holds the
		// dummy hash an unknown email is compared against; the User model
		// declares the hashed cast.
		sources:  globs("config/*.php", "app/Auth/TimingSafeUserProvider.php", "app/Models/User.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework"},
	},
	{
		file:   "throttle_keys.json",
		script: "throttle_keys.php",
		// LoginRequest builds the key with Str::lower and Str::transliterate
		// (voku/portable-ascii); Symfony gives the client address.
		sources:  globs("app/Http/Requests/Auth/LoginRequest.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "voku/portable-ascii", "symfony/http-foundation"},
		generate: "./internal/auth", // translit_table.go
	},
	{
		file:   "mail.json",
		script: "mail.php",
		// The two mailables, their views, the code that sends them (who the
		// mail goes to, the invite link and expiry) and the models and
		// migrations the invite goes through; Laravel renders and
		// addresses the mail, Symfony builds the message, Carbon prints
		// the expiry.
		sources: globs("app/Mail/TwoFactorCodeMail.php", "app/Mail/UserInvited.php",
			"resources/views/emails/two-factor-code.blade.php", "resources/views/emails/user-invited.blade.php",
			"app/Http/Controllers/Auth/TwoFactorChallengeController.php", "app/Services/UserInviteService.php",
			"app/Models/User.php", "app/Models/UserInvite.php", "app/Enums/UserRole.php", "routes/web.php",
			"database/migrations/*.php", "config/app.php", "config/mail.php", "config/klog.php",
			"go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "symfony/mailer", "symfony/mime", "nesbot/carbon"},
	},
	{
		file:   "dates.json",
		script: "dates.php",
		// Carbon's diffForHumans (with the app's locale, set by Laravel)
		// and toDayDateTimeString, as the invite mail prints its expiry.
		sources:  globs("config/app.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "nesbot/carbon", "symfony/translation"},
	},
}

// The helpers the sanitize scripts require.
const (
	htmlLib    = "go/tools/golden/php/lib.php"
	htmlCorpus = "go/tools/golden/php/html_corpus.php"
	htmlFuzz   = "go/tools/golden/php/html_fuzz.php"
)

// staticAssetSources adds every .css and .js file under resources/css and
// resources/js, at any depth, to the files of more.
func staticAssetSources(more func(repo string) ([]string, error)) func(repo string) ([]string, error) {
	return func(repo string) ([]string, error) {
		out, err := more(repo)
		if err != nil {
			return nil, err
		}
		for _, dir := range []string{"resources/css", "resources/js"} {
			err := filepath.WalkDir(filepath.Join(repo, filepath.FromSlash(dir)), func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if ext := path.Ext(d.Name()); d.Type().IsRegular() && (ext == ".css" || ext == ".js") {
					rel, err := filepath.Rel(repo, p)
					if err != nil {
						return err
					}
					out = append(out, filepath.ToSlash(rel))
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
		slices.Sort(out)
		return slices.Compact(out), nil
	}
}

// phpTestsFile is the golden written from `pest --list-tests`.
const phpTestsFile = "php_tests.json"

func findGenerator(file string) (generator, bool) {
	for _, g := range generators {
		if g.file == file {
			return g, true
		}
	}
	return generator{}, false
}

// globs lists the files each pattern matches, repo-relative and sorted. A
// pattern that matches nothing is an error, so a renamed folder cannot
// silently empty a golden's source list.
func globs(patterns ...string) func(repo string) ([]string, error) {
	return func(repo string) ([]string, error) {
		var out []string
		for _, p := range patterns {
			matches, err := filepath.Glob(filepath.Join(repo, filepath.FromSlash(p)))
			if err != nil {
				return nil, err
			}
			if len(matches) == 0 {
				return nil, fmt.Errorf("source pattern %s matches nothing in %s", p, repo)
			}
			for _, m := range matches {
				rel, err := filepath.Rel(repo, m)
				if err != nil {
					return nil, err
				}
				out = append(out, filepath.ToSlash(rel))
			}
		}
		slices.Sort(out)
		return slices.Compact(out), nil
	}
}

// Golden is the file format of every generated golden but php_tests.json.
type Golden struct {
	Meta Meta            `json:"meta"`
	Data json.RawMessage `json:"data"`
}

// Meta records what a golden was generated from (13.5).
type Meta struct {
	Generator   string            `json:"generator"`
	Script      string            `json:"script"` // repo-relative
	PHPVersion  string            `json:"php_version"`
	PCREVersion string            `json:"pcre_version"`
	LCCtype     string            `json:"lc_ctype"`
	Packages    map[string]string `json:"packages"` // Composer package -> version in composer.lock
	Sources     map[string]string `json:"sources"`  // repo-relative path -> SHA-256
}

// sourceFiles is every file whose content decides g's golden: the shared
// boot script, g's own script and g.sources.
func (g generator) sourceFiles(repo, module string) ([]string, error) {
	rel, err := filepath.Rel(repo, module)
	if err != nil {
		return nil, err
	}
	php := filepath.ToSlash(filepath.Join(rel, "tools", "golden", "php"))
	files := []string{php + "/boot.php", php + "/" + g.script}
	more, err := g.sources(repo)
	if err != nil {
		return nil, err
	}
	files = append(files, more...)
	slices.Sort(files)
	return slices.Compact(files), nil
}

func hashFiles(repo string, files []string) (map[string]string, error) {
	out := map[string]string{}
	for _, f := range files {
		sum, err := phptests.HashFile(filepath.Join(repo, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		out[f] = sum
	}
	return out, nil
}

// staleness lists why a golden no longer matches the checkout: sources
// changed, added or removed, or a package version moved.
func (g generator) staleness(repo, module string, meta Meta) ([]string, error) {
	files, err := g.sourceFiles(repo, module)
	if err != nil {
		return nil, err
	}
	current, err := hashFiles(repo, files)
	if err != nil {
		return nil, err
	}
	diff := phptests.DiffSources(meta.Sources, current)
	versions, err := phptests.PackageVersions(repo, g.packages)
	if err != nil {
		return nil, err
	}
	if !maps.Equal(versions, meta.Packages) {
		diff = append(diff, fmt.Sprintf("package versions %v, the golden was written with %v", versions, meta.Packages))
	}
	slices.Sort(diff)
	return diff, nil
}

// encodeGolden writes the file: meta, then the data PHP printed, without
// re-encoding any value (numbers and strings stay as PHP wrote them).
// Objects are indented; each element of an array is one compact line, so a
// case is one line and a changed output is a one-line diff.
func encodeGolden(meta Meta, data []byte) ([]byte, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return nil, fmt.Errorf("the PHP script printed invalid JSON: %v", err)
	}
	var m bytes.Buffer
	enc := json.NewEncoder(&m)
	enc.SetEscapeHTML(false)
	enc.SetIndent("  ", "  ")
	if err := enc.Encode(meta); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("{\n  \"meta\": ")
	out.Write(bytes.TrimRight(m.Bytes(), "\n"))
	out.WriteString(",\n  \"data\": ")
	layout(&out, compact.Bytes(), "  ", "  ")
	out.WriteString("\n}\n")
	return out.Bytes(), nil
}

// layout writes compact JSON with every object member on its own line and
// every array element on its own line, the element itself compact. prefix
// and indent are as in json.Indent.
func layout(out *bytes.Buffer, compact []byte, prefix, indent string) {
	type container struct{ expanded, object bool }
	var stack []container
	newline := func() {
		out.WriteByte('\n')
		out.WriteString(prefix)
		for range stack {
			out.WriteString(indent)
		}
	}
	// expanded is whether the innermost open container is laid out over
	// lines: every container whose ancestors are all objects.
	expanded := func() bool { return len(stack) > 0 && stack[len(stack)-1].expanded }
	inString, escaped := false, false
	for i, c := range compact {
		if inString {
			out.WriteByte(c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
			out.WriteByte(c)
		case '{', '[':
			parentOpen := len(stack) == 0 || (stack[len(stack)-1].expanded && stack[len(stack)-1].object)
			out.WriteByte(c)
			stack = append(stack, container{expanded: parentOpen, object: c == '{'})
			if parentOpen && i+1 < len(compact) && compact[i+1] != '}' && compact[i+1] != ']' {
				newline()
			}
		case '}', ']':
			wasExpanded := expanded()
			empty := compact[i-1] == '{' || compact[i-1] == '['
			stack = stack[:len(stack)-1]
			if wasExpanded && !empty {
				newline()
			}
			out.WriteByte(c)
		case ',':
			out.WriteByte(c)
			if expanded() {
				newline()
			}
		case ':':
			out.WriteByte(c)
			if expanded() {
				out.WriteByte(' ')
			}
		default:
			out.WriteByte(c)
		}
	}
}

// loadGolden reads a generated golden.
func loadGolden(path string) (Golden, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Golden{}, err
	}
	var g Golden
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return Golden{}, fmt.Errorf("%s: %v", path, err)
	}
	if g.Meta.Generator == "" || g.Meta.Script == "" || len(g.Meta.Sources) == 0 || len(g.Data) == 0 {
		return Golden{}, fmt.Errorf("%s: incomplete meta block or no data", path)
	}
	return g, nil
}

func goldenDir(module string) string { return filepath.Join(module, "testdata", "golden") }

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
