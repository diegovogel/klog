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
		// override, maintenance) and the routes the cases request. The
		// memory store's case also goes through its form request (and the
		// MimeType rules it names), the sanitizer the route runs before it
		// attaches uploads, the upload lookup and the tables the migrations
		// make; config/session.php names the cookie its session rides on.
		sources: globs("routes/web.php", "bootstrap/app.php", "app/Http/Middleware/*.php",
			"app/Providers/AppServiceProvider.php", "app/Models/Memory.php", "config/app.php", "config/session.php",
			"app/Http/Requests/StoreMemoryRequest.php", "app/Enums/MimeType.php", "app/Services/HtmlSanitizer.php",
			"app/Services/MediaStorageService.php", "app/Models/UploadSession.php", "app/Models/User.php",
			"database/factories/UserFactory.php", "database/migrations/*.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "symfony/error-handler", "symfony/http-foundation",
			"symfony/http-kernel"},
	},
	{
		file:   "media_headers.json",
		script: "media_headers.php",
		// The controller, its route and the middleware decide the response;
		// the enum decides the Content-Type; the model, the factories and
		// the migrations write the rows, config/filesystems.php puts the
		// local disk where the files go, and config/app.php gives the 404
		// page its lang. Symfony's BinaryFileResponse sends the file,
		// Laravel the rest.
		sources: globs("app/Http/Controllers/MediaController.php", "routes/web.php", "bootstrap/app.php",
			"app/Http/Middleware/*.php", "app/Providers/AppServiceProvider.php", "app/Models/Media.php",
			"app/Models/Memory.php", "app/Models/User.php", "app/Enums/MimeType.php", "app/Enums/MediaType.php",
			"config/app.php", "config/filesystems.php", "config/session.php", "database/migrations/*.php",
			"database/factories/MediaFactory.php", "database/factories/MemoryFactory.php",
			"database/factories/UserFactory.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "symfony/http-foundation"},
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
		file:   "error_mail.json",
		script: "error_mail.php",
		// The log handler decides what is mailed, to whom and how often;
		// the mailable, its view and the resolver the rest; the models and
		// migrations hold the users and settings, and the config files name
		// the channel, the throttle's cache and the maintainer.
		sources: globs("app/Logging/EmailLogHandler.php", "app/Mail/ErrorOccurred.php",
			"app/Services/MaintainerResolverService.php", "resources/views/emails/error-occurred.blade.php",
			"app/Models/User.php", "app/Models/UserInvite.php", "app/Models/AppSetting.php",
			"database/migrations/*.php", "config/app.php", "config/logging.php", "config/mail.php",
			"config/klog.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "monolog/monolog", "symfony/mailer", "symfony/mime"},
	},
	{
		file:     "strwidth.json",
		script:   "str_width.php",
		sources:  globs("go/tools/golden/php/lib.php"), // mb_strwidth is PHP's own
		generate: "./internal/mail",                    // width_table.go
	},
	{
		file:     "str_limit.json",
		script:   "str_limit.php",
		sources:  globs("go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework"},
	},
	{
		file:     "cron.json",
		script:   "cron.php",
		sources:  globs("routes/console.php", "config/klog.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "dragonmantank/cron-expression", "spatie/browsershot"},
	},
	// The golden of internal/seed.
	{
		file:   "demo_seed.json",
		script: "demo_seed.php",
		// The seeder and the photos it copies, the migrations and models its
		// rows go through, the search index, the screenshot switch and the
		// demo settings' defaults.
		sources: globs("database/seeders/DemoSeeder.php", "database/seeders/demo-assets/*",
			"database/migrations/*.php", "app/Models/*.php", "app/Enums/*.php", "app/Services/SearchIndexer.php",
			"app/Observers/MemoryObserver.php", "app/Services/ScreenshotFeatureService.php", "config/klog.php",
			"go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "nesbot/carbon"},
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
	// The goldens of memories (internal/memories, internal/store,
	// internal/media, internal/validate, internal/web, internal/cli).
	{
		file:   "feed_order.json",
		script: "feed_order.php",
		// The feed's query (routes/web.php), the relations and their
		// eager and lazy loads (the models), the card's collections
		// (MemoryCard), the search row (SearchIndexer, through the
		// observer) and the indexes the plan uses (the migrations); the
		// factories build the rows, the enums make the types and the
		// statuses, and the provider would hold any morph map (it decides
		// mediable_type). SQLite's planner is the one PHP links (the golden
		// records its version).
		sources: globs("routes/web.php", "app/Models/Memory.php", "app/Models/Media.php", "app/Models/Tag.php",
			"app/Models/Child.php", "app/Models/WebClipping.php", "app/Models/User.php",
			"app/View/Components/MemoryCard.php", "app/Services/SearchIndexer.php", "app/Observers/MemoryObserver.php",
			"app/Enums/*.php", "app/Providers/AppServiceProvider.php",
			"database/migrations/*.php", "database/factories/*.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework"},
	},
	{
		file:   "pagination.json",
		script: "pagination.php",
		// The feed route through the app's middleware (the page input),
		// the paginator view the provider names, and the framework's
		// paginator and page resolver; the feed's views (the page, its
		// layout and the components it renders) decide the body the empty
		// state and the pagination block are read from, and whether it
		// renders at all.
		sources: globs("resources/views/vendor/pagination/tailwind.blade.php", "app/Providers/AppServiceProvider.php",
			"routes/web.php", "bootstrap/app.php", "app/Http/Middleware/*.php", "app/Models/Memory.php",
			"app/Models/User.php", "resources/views/memory-feed.blade.php", "resources/views/components/*.blade.php",
			"resources/views/components/layouts/*.blade.php", "app/View/Components/*.php",
			"database/migrations/*.php", "database/factories/MemoryFactory.php", "database/factories/UserFactory.php",
			"go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework"},
	},
	{
		file:   "search_page.json",
		script: "search_page.php",
		// The search route through the app's middleware: the request, the
		// controller, the service and the scopes decide the results, and
		// the page, its layout, components and paginator view the HTML.
		sources: globs("app/Http/Controllers/SearchController.php", "app/Http/Requests/SearchRequest.php",
			"app/Services/SearchService.php", "app/Services/SearchIndexer.php", "app/Observers/MemoryObserver.php",
			"app/Models/*.php", "app/Enums/MemoryType.php", "app/Providers/AppServiceProvider.php",
			"routes/web.php", "bootstrap/app.php", "app/Http/Middleware/*.php", "resources/views/search/index.blade.php",
			"resources/views/components/*.blade.php", "resources/views/components/layouts/*.blade.php",
			"app/View/Components/*.php", "resources/views/vendor/pagination/tailwind.blade.php",
			"database/migrations/*.php", "database/factories/*.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "nesbot/carbon"},
	},
	{
		file:   "settings_page.json",
		script: "settings_page.php",
		// The settings routes through the app's middleware: the controllers
		// and the services they read decide what the views get;
		// config/session.php names the cookie the prepared session rides on.
		sources: globs("app/Http/Controllers/SettingsController.php", "app/Http/Controllers/TwoFactorSettingsController.php",
			"app/Services/AuthenticatorService.php", "app/Services/MaintainerResolverService.php",
			"app/Services/TwoFactorConfigService.php", "app/Services/ScreenshotFeatureService.php",
			"app/Models/*.php", "app/Enums/*.php", "app/Providers/AppServiceProvider.php",
			"routes/web.php", "bootstrap/app.php", "app/Http/Middleware/*.php", "resources/views/settings/*.blade.php",
			"resources/views/settings/partials/*.blade.php", "resources/views/components/*.blade.php",
			"resources/views/components/layouts/*.blade.php", "app/View/Components/*.php", "config/app.php",
			"config/klog.php", "config/session.php",
			"database/migrations/*.php", "database/factories/*.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "nesbot/carbon"},
	},
	{
		file:     "ascii_en.json",
		script:   "ascii_en.php",
		sources:  globs("go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "voku/portable-ascii"},
		generate: "./internal/memories", // ascii_en.go
	},
	{
		file:   "search_match.json",
		script: "search_match.php",
		// buildMatchQuery alone; PCRE, mbstring and the collection are
		// PHP's and the framework's.
		sources:  globs("app/Services/SearchService.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework"},
		generate: "./internal/memories", // match_tables.go
	},
	{
		file:     "slugs.json",
		script:   "slugs.php",
		sources:  globs("go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "voku/portable-ascii"},
	},
	{
		file:   "mimetypes.json",
		script: "mimetypes.php",
		// The enum, the optimizer's format lists and storeFile; finfo
		// (PHP's bundled libmagic) detects, Symfony guesses extensions and
		// builds the uploaded file, Laravel stores it. passes_rule is the
		// media.* rule of StoreMemoryRequest, whose max: comes from
		// config/klog.php; the factories make the memory the files attach to.
		sources: globs("app/Enums/MimeType.php", "app/Enums/MediaType.php", "app/Services/MediaOptimizationService.php",
			"app/Services/MediaStorageService.php", "app/Http/Requests/StoreMemoryRequest.php", "config/klog.php",
			"app/Models/Media.php", "app/Models/Memory.php", "app/Models/User.php", "database/factories/MemoryFactory.php",
			"database/factories/UserFactory.php", "database/migrations/*.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "symfony/mime", "symfony/http-foundation"},
	},
	{
		file:   "memory_dates.json",
		script: "memory_dates.php",
		// The memory_date rule (StoreMemoryRequest) over every
		// memory_date validation.php sends, the datetime cast (Memory),
		// the column's affinity (the migrations), the create form's
		// Carbon::parse, the delete command, and the app's timezone; the
		// middleware value comes from TrimStrings and
		// ConvertEmptyStringsToNull as bootstrap/app.php sets them up.
		// Memory::create runs the observer, which writes the search row.
		sources: globs("app/Http/Requests/StoreMemoryRequest.php", "app/Models/Memory.php", "app/Models/User.php",
			"database/factories/UserFactory.php", "app/Observers/MemoryObserver.php", "app/Services/SearchIndexer.php",
			"app/Console/Commands/DeleteMemoriesCommand.php", "database/migrations/*.php", "config/app.php",
			"bootstrap/app.php", "go/tools/golden/php/validation.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework", "nesbot/carbon", "symfony/console"},
	},
	{
		file:   "stored_check.json",
		script: "stored_check.php",
		// The check and the two writers, over the inputs of the PHP test
		// file (which the script reads its seeded generator and input
		// lists from); PHP's lexbor parser (Dom\HTMLDocument) answers
		// whether the markup after the content survives.
		sources: globs("app/Services/HtmlSanitizer.php", "app/Services/WebClippingContentService.php",
			"tests/Feature/StoredContentCheckTest.php", "go/tools/golden/php/lib.php"),
		packages: []string{"laravel/framework"},
	},
	// The goldens of internal/netguard.
	{
		file:   "hostvalidator_ips.json",
		script: "hostvalidator_ips.php",
		// The validator and its subnet list decide; Symfony's IpUtils
		// holds most of the list and does the matching.
		sources:  globs("app/Services/HostValidator.php", "go/tools/golden/php/lib.php"),
		packages: []string{"symfony/http-foundation"},
	},
	{
		file:   "url_check.json",
		script: "url_check.php",
		// The controller and its request decide the answer, the client and
		// the validator what may be sent; Guzzle's redirect middleware and
		// PSR-7 read the URLs, and Laravel's HTTP client runs the requests.
		sources: globs("app/Http/Controllers/UrlCheckController.php", "app/Http/Requests/CheckUrlRequest.php",
			"app/Services/PublicHttpClient.php", "app/Services/HostValidator.php",
			"app/Services/NonPublicUrlException.php", "app/Services/ResponseTooLargeException.php",
			"routes/web.php", "go/tools/golden/php/lib.php"),
		packages: []string{"guzzlehttp/guzzle", "guzzlehttp/psr7", "laravel/framework"},
	},
	{
		file:   "cookies.json",
		script: "cookies.php",
		// Guzzle's jar is the whole of it.
		sources:  globs("go/tools/golden/php/lib.php"),
		packages: []string{"guzzlehttp/guzzle", "guzzlehttp/psr7"},
	},
	// The goldens of internal/clippings.
	{
		file:   "php_url.json",
		script: "php_url.php",
		// The service prepares the URL; the package refuses it or keeps it.
		sources:  globs("app/Services/ScreenshotService.php", "go/tools/golden/php/lib.php"),
		packages: []string{"spatie/browsershot"},
	},
	{
		file:   "screenshot_overlay.json",
		script: "screenshot_overlay.php",
		// The service holds the CSS, the script and the settings; the
		// package puts them into the browser's command.
		sources:  globs("app/Services/ScreenshotService.php", "go/tools/golden/php/lib.php"),
		packages: []string{"spatie/browsershot"},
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
