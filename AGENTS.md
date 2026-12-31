# AGENTS.md

> **Keep this file current.** When making changes that affect the project's structure, conventions, data model, or tech stack, update this file to reflect those changes. If you notice any errors or outdated information in this file, fix it proactively. `AGENTS.md` is a copy of this file with its own title: make every edit in both.

## Project Overview

**Klog** — A self-hosted app for collecting and preserving memories (text, photos, videos, audio, web clippings). Built
for longevity: minimal dependencies, portable data, server-rendered HTML. Designed to remain viewable 20-40 years from
now.

## Tech Stack

- **Backend:** Laravel 12 / PHP 8.2+
- **Database:** SQLite (single file at `storage/database.sqlite`)
- **Frontend:** Blade templates, plain CSS, vanilla JS (no Vue/React/Livewire)
- **Build:** none. CSS and JS are served as written (see "No build step" below)
- **Testing:** Pest v3 with `pest-plugin-laravel`
- **Linting:** Laravel Pint

## Key Commands

```bash
composer setup          # Install deps, generate key, migrate
composer dev            # Run dev servers (Laravel, queue, pail logs)
composer test           # Clear config cache and run Pest tests
./vendor/bin/pint       # Format code with Laravel Pint
php artisan migrate     # Run migrations
php artisan db:seed     # Seed database
php artisan user:create          # Create a new user (interactive)
php artisan user:reset-password  # Reset a user's password (interactive)
php artisan user:change-role <email> <admin|member>  # Change a user's role
php artisan clippings:fetch-content           # Fetch & archive text content for clippings (--limit=10)
php artisan clippings:install-screenshots    # Install Browsershot + Puppeteer for screenshots
php artisan clippings:uninstall-screenshots  # Remove screenshot packages
php artisan clippings:screenshot             # Capture screenshots for clippings (--limit=10, --force)
php artisan 2fa:install-authenticator        # Install TOTP authenticator packages
php artisan 2fa:uninstall-authenticator      # Remove authenticator packages, migrate users to email 2FA
php artisan search:reindex                   # Rebuild the memories_fts search index from scratch
php artisan demo:reset                       # Public demo only (IS_DEMO=true): wipe & re-seed back to the seeded demo state
```

## Architecture & Design Principles

- **Longevity over convenience** — avoid heavy framework dependencies; prefer server-rendered HTML with optional JS
  enhancements
- **Portable data** — SQLite + clean schema for easy export/backup
- **Soft deletes** on all core entities (Memory, Media, Tag, WebClipping)
- **No denormalized type column** — `Memory->types` is computed from relationships (content, media, web clippings)
- **Polymorphic media** — `Media` attaches to `Memory` and `WebClipping` via `mediable_type`/`mediable_id`
- **Private media storage** — media files are stored on the `local` disk (`storage/app/private/`) and served through
  an auth-protected `MediaController`. No public symlink. URLs use `route('media.show', $filename)`
- **No build step, versioned asset path.** CSS and JS are served as written from `resources/css` and
  `resources/js`: native CSS `@import` and nesting, ES modules, and `fetch` through `resources/js/lib/http.js`.
  They are served at `/assets/{version}/css/...` and `/assets/{version}/js/...` by `AssetController` (route
  `assets.show`); build the address with `AssetManifest::url()`. The version is the first 16 hex characters of a
  SHA-256 over the sorted relative paths and contents of every `.css` and `.js` file in those two folders. It is
  in the path, not in a query string, because the files load each other with relative `@import` and `import`
  lines: a relative address keeps the path prefix but drops any query string, so only a version in the path
  cache-busts the nested files too. A request for any version but the current one is a 404, so a page from
  before a deploy can never get new content cached under an old address (responses are `immutable` for a year).
  A requested path is resolved only by exact lookup in the scanned file list, never by building a filesystem
  path from it. The route is registered in the `then:` hook of `bootstrap/app.php`, outside the `web` middleware
  group, so asset requests start no session and set no cookie. It is also exempt from maintenance mode
  (`preventRequestsDuringMaintenance(except:)`), because a page rendered just before `down` still needs its
  CSS and JS, as it got them when they were static files. With no bundler, nothing is added or checked at build
  time: every import needs its full relative specifier including `.js`, and `user-select` and `backdrop-filter`
  need a hand-written `-webkit-` twin on the line above for Safari (Vite used to add it);
  `tests/Feature/FrontendSourceTest.php` checks both. The JavaScript tests in `tests/js/*.test.mjs` (Node's
  built-in runner, no packages) are run by `tests/Feature/HttpHelperTest.php` as part of the PHP suite when `node` is
  on the PATH.
- **Session-based auth with optional 2FA** — no public registration, no password reset flow. Users are created
  via `php artisan user:create` or admin invite (see "Two-tier roles" below). Public routes: `/login` and
  `/invites/{token}`. Two-factor authentication supports two methods: email (always available) and authenticator
  app (optional add-on). The `EnsureTwoFactorChallenge` middleware intercepts authenticated users who haven't
  completed 2FA, redirecting to a challenge page. Devices can be remembered via an encrypted cookie. The remember
  duration defaults to `TWO_FACTOR_REMEMBER_DAYS` (env, default 30) but is overridden at runtime by the
  admin-configured `app_settings.two_factor_remember_days`, resolved through `TwoFactorConfigService`. Recovery
  codes (8 per user, bcrypt-hashed) work with both methods; the settings page shows unused-code count and lets
  the user regenerate (re-display is impossible by design). Turning 2FA on passes the challenge for that session.
  Authenticator setup needs the password within 10 minutes. Whatever a password step puts in the session goes in
  after `session()->migrate(true)`, so a copied cookie can't use it. `User::changePassword` also ends a pending invite.
- **Request hardening (CSRF, method override, `back()`):** CSRF is `App\Http\Middleware\ValidateCsrfToken` in the
  `web` group: Laravel's token check (`_token` or `X-CSRF-TOKEN` only, no `XSRF-TOKEN` cookie) after Go's
  `CrossOriginProtection` header check: an unsafe request is 419 even with a valid token when `Sec-Fetch-Site` is
  present and not `same-origin` or `none`, or, without it, when the `Origin` host is not the `Host` header. Either
  is forgiven when `Origin` is exactly APP_URL's origin. `_method` is resolved by `OverrideHttpMethod` alone
  (Symfony's override is off): only on a POST, only from a urlencoded or JSON body, only `PATCH`, `PUT` or `DELETE`.
  `back()` trusts only a same-origin `Referer` (global `DropForeignReferer` removes any other).
  `HandleCors` is removed (no API).
- **Two-tier roles, invite-based onboarding, deactivation over deletion** — every user has a `UserRole` (`admin`
  or `member`). Admins manage application settings + users from `/settings` (admin sections gated by the `admin`
  middleware alias, registered in `bootstrap/app.php`). New users are invited via `settings.users.invite`, which
  creates a stub user + a single-use 64-char `UserInvite` (2-day expiration), then mails a signed `/invites/{token}`
  setup URL. Removed users are *deactivated* (`users.deactivated_at`), not deleted, so memory authorship survives.
  No write may give an account an address another one has in any ASCII letter case: the unique index is
  case-sensitive, so every write of a user's address checks `User::emailTaken` (Go: `store.EmailTaken`, inside the
  write). Older pairs that clash stay, and two PHP invites at once can still both succeed (D124).
  Login rejects deactivated users with the generic `auth.failed` message. The `EnsureUserActive` middleware
  (alias `user-active`, applied to every authenticated route) kicks deactivated users mid-session on their next
  request — and enforces a per-user **session epoch**, an integer `users.session_epoch`. Every revocation goes
  through `User::revokeSessions()`, which increments it in the same `UPDATE` that writes `session_invalidated_at`
  and returns the new value. The `StampAuthEpoch` listener stores as `auth.epoch` the epoch of the row the `Login`
  event carries (the row whose password or remember token was just checked, recaller path included), never a
  fresh read, so a login racing a revocation dies at its next request. The acting session keeps the returned epoch.
  A session is stale when `auth.epoch` is below `session_epoch`. A session without `auth.epoch` (from before the
  epoch existed) is judged by the old rule, `auth.created_at <= session_invalidated_at`, so both columns are still
  written: remove that fallback, and the `auth.created_at` stamp, once `SESSION_LIFETIME` has passed since the
  deploy. Every failed login (unknown email, deactivated user, wrong password) costs one password hash inside
  `SessionGuard`'s timebox: the users provider is `App\Auth\TimingSafeUserProvider`, and the active check runs
  after the password check, so timing tells nothing.
  `User::deactivate()` also cycles `remember_token`, deletes `two_factor_remembered_devices` rows, and (on the
  database session driver) deletes the user's `sessions` rows. Last-admin guard wraps role-change and
  deactivation in `DB::transaction` + `lockForUpdate` so concurrent admins can't both succeed and leave zero
  active admins. Invite accept uses an atomic conditional `UPDATE` so a single token can't be consumed twice.
- **Web clipping content extraction** — `clippings:fetch-content` fetches page HTML via Laravel's HTTP client,
  strips non-content elements, and stores minimal structural HTML (headings, paragraphs, lists). Runs daily at 01:00.
  No external dependencies. Failed URLs are retried up to 14 times before being permanently skipped. A page over
  5 MiB (decoded) is refused, not cut, and counts as an attempt without content.
- **URL probe with SSRF protection** — `/url-check` validates web-clipping URLs at form-blur time
  (suggests fixes for partial entries like `google.com`, warns on auth-walled / unreachable URLs).
  Requests start from `PublicHttpClient::request()`, a Guzzle middleware that runs on every hop, redirects
  included: it rejects any host that resolves to an address in `HostValidator::NON_PUBLIC_SUBNETS` and pins
  the validated IP via `CURLOPT_RESOLVE` to defeat DNS rebinding. The clipping content fetch uses it too:
  send any outbound HTTP to a user-supplied URL through it. It caps every response body, redirect bodies
  included, at `MAX_BODY_BYTES` (`request($maxBytes)` sets another), removes a `'stream'` option (PHP's stream
  handler ignores the pinned address), and refuses a host that starts with `-` or `+` (cURL never pins it).
  Test pinning with a `.invalid` host (`.test` resolves to the local machine under Herd).
- **Stored content is printed raw only if it passes the stored-content check** (`HtmlSanitizer::passesStored*Check`,
  D26 of `docs/plans/go-port-architecture.md`), else escaped and logged. The check accepts exactly what
  `HtmlSanitizer::sanitize`, `WebClippingContentService` and `DemoSeeder` write: changing what they write means
  changing the check with it (and its Go port, `go/internal/sanitize/stored.go`), or those rows show as markup.
- **Optional screenshot add-on** — web clipping screenshots use `spatie/browsershot` + `puppeteer`, installed via
  `php artisan clippings:install-screenshots`. The schedule in `routes/console.php` activates automatically via
  `class_exists()` check. Screenshots are full-page PNGs stored as polymorphic `Media` on `WebClipping`; one over
  50 MiB is deleted and the attempt fails. The app works without it. Failed URLs are retried up to 14 times.
  `--force` recaptures all clippings, replacing existing screenshots; an old one is deleted only after the new one
  is stored, and a page that answers 400 to 599 never replaces one. Before capture, `ScreenshotService` injects CSS and
  JS to dismiss cookie banners, consent dialogs, and other overlays (three-phase: selector-based click → text-based
  button click → removal of large fixed overlays).
  Chromium reaches the page only through `resources/node/screenshot-proxy.cjs` (`ScreenshotProxy`, started per
  capture), a forward proxy that refuses the same non-public list. A pre-check of the URL is not enough: a public
  page can redirect, meta-refresh or script-navigate the browser to an internal address, and Chromium's own Local
  Network Access checks don't cover top-level navigation. `<-loopback>` in the bypass list is required, or
  Chromium sends loopback and link-local requests around the proxy. The proxy reports each refusal. A capture is
  skipped when it failed after a refusal, or when a refused plain-http request was a page or frame (the screenshot
  would show the refusal). A refused image, script or https frame only leaves that piece blank: an https tunnel
  doesn't say what it carries.
- **Optional authenticator app add-on** — TOTP-based 2FA uses `pragmarx/google2fa` + `chillerlan/php-qrcode`,
  installed via `php artisan 2fa:install-authenticator`. Follows the same pattern as the screenshot feature:
  `AuthenticatorService::isAvailable()` uses `class_exists()` guard. The settings UI conditionally shows the
  authenticator option. Uninstalling via `php artisan 2fa:uninstall-authenticator` gracefully migrates confirmed
  authenticator users to email method (no lockouts), clears unconfirmed setups, then removes packages.
- **Chunked uploads with client-side image resize** — media files are uploaded via a chunked AJAX pipeline
  to bypass Cloudflare's 100MB per-request limit. Images are resized client-side (Canvas API, max 2048px,
  JPEG 0.85) before upload. Files start uploading eagerly on add (not on form submit) for parallel processing
  while the user composes the memory. `UploadSession` model tracks chunk progress; assembled files go to the
  same `uploads/YYYY/MM/` path as direct uploads. The form submits upload UUIDs as hidden inputs instead of raw
  files. Attaching an upload deletes its `upload_sessions` row, so an upload id is claimed once (D9). The 03:00
  `UploadCleanupService` deletes expired sessions, and a completed session's file unless a media row (trashed
  included) has that path; a cancel keeps such a file too. The `local`
  disk does not throw, so check what a write answers, and keep ids and paths out of an upload error's message
  (`UploadStorageException`). Chunk bytes are bounded by `total_size`, and a chunk
  and a cancel run under the session's `upload:<id>` lock of the file cache store (D6). The chunk folder goes only
  once the row says completed, and an assembly that fails for any reason but the file itself takes the last chunk's
  index back, so a retry assembles again (D146). After a failed save the create form lists the finished uploads
  again from the old `uploads[]` ids (D147). Config in `config/klog.php` under `uploads` key. Traditional multipart upload still works as fallback (no-JS).
- **Server-side media optimization** — HEIC/HEIF/AVIF images are converted to JPEG and MOV/WebM videos
  are re-encoded to H.264 MP4 via queued `OptimizeMedia` jobs. Requires PHP Imagick extension (with HEIC
  delegates) and FFmpeg/FFprobe binaries. `MediaOptimizationService` handles conversion logic.
  `MediaStorageService` dispatches the job after creating Media records. Media records track state via
  `processing_status` column (ProcessingStatus enum: Pending, Processing, Complete, Failed).
  Uploads take the type their bytes show (`MimeType::resolve`), never only the client's claim, and the
  optimizer pins the Imagick decoder and the FFmpeg demuxer and protocols: both tools otherwise pick a
  decoder from the contents, and a playlist or SVG upload could then read other files. The memory
  card UI shows placeholders for processing media and error messages for failures. Config in
  `config/klog.php` under `media_optimization` key. Client-side image resize reads the same config values
  via data attributes on the upload component. The FFmpeg command pins the streams, fits the displayed (rotated)
  size, always scales to even sizes in limited-range `yuv420p`, tone-maps HDR after the scale when `zscale`
  exists, and strips metadata. Phase 6's Go converter must run the same arguments (register D29), so change both
  together.
- **Error email notifications** — a custom Monolog log channel (`email`) in the default logging stack sends
  error-level (and above) log entries to a maintainer via email. Recipient resolution priority:
  (1) admin-configured `app_settings.maintainer_email` from the Settings UI,
  (2) `MAINTAINER_EMAIL` env var,
  (3) cached auto-discovery `app_settings.maintainer_email_autodiscovered` (lower priority on purpose so a
  transient send failure can't reroute future mail away from the configured value),
  (4) iterate users by ID until one succeeds (then cache that recipient under the auto-discovery key).
  The ordering — UI > env — is deliberate: admins should be able to change the maintainer email through the
  browser without ops access. Pending invitees and deactivated users are excluded from the user-iteration
  fallback. Includes rate limiting (1 email per unique error per 15 min), infinite-loop prevention, and
  resilience to pre-migration state. Configured in `config/logging.php` and `config/klog.php`.
  A mail carries no bound value and no argument: a `QueryException`'s message gives way to the driver's text, the
  trace is built without arguments, and a mail server's reply is left out (it names addresses, which no pattern
  finds reliably). So no log channel may fill in
  `{placeholders}` (`replace_placeholders`, `PsrLogMessageProcessor`): in a stack it rewrites the message for every
  channel. Each recipient gets a new `Mailable` (`Mail::to()` appends to one).
  An error that one person's files or a demo visitor can cause has one mailed text per cause: keep ids, paths, sizes
  and tool output out of the message (log context, or a wrapper with a fixed message, as `MediaConversionException`)
  (D140).
- **Full-text search via SQLite FTS5** — search is powered by a `memories_fts` virtual table (FTS5, porter
  tokenizer + unicode61 with diacritic folding) kept in sync with the source via the `MemoryObserver` and
  `SearchIndexer` service. Searchable fields: memory title, memory content (HTML stripped), tag names, and
  web clipping URLs. Stemming (dish ↔ dishes) and prefix matching (birth* → birthday) are built in — the
  `SearchService` appends `*` to each sanitized token. Filters (types, date range, children, author) apply
  identically whether or not a text query is present, via `Memory` query scopes (`scopeFilterByTypes`,
  `scopeFilterByDateRange`, `scopeFilterByChildren`, `scopeFilterByUser`). When the query is empty, search
  returns memories ordered by `memory_date` DESC (same as the feed). When text is present, results are
  joined against FTS5 and ordered by `memories_fts.rank` (BM25). No external dependencies, no separate
  server process — the index travels with the SQLite file. Rebuild manually with `php artisan search:reindex`
  if the index ever falls out of sync. The `MemoryObserver` auto-reindexes on save/update/delete/restore;
  callers that mutate relationships (tags, web clippings) without touching the Memory row call
  `$memory->reindexSearch()` explicitly — see `memories.store` route and `Memory::syncTagNames` / `attachTagNames`.
- **Optional public demo mode (`IS_DEMO`)** — a single env flag turns any instance into a public, throwaway
  demo (live at `klog-demo.diego.works`), with everything gated behind `config('klog.is_demo')` so production
  is unaffected by default. It shows a banner, offers one-click login as a shared seeded account
  (`Auth/DemoLoginController`, only advertised once the account exists), blocks every settings mutation via the
  `block-in-demo` middleware (`BlockInDemo`), throttles writes per-IP (`demo-writes` / `demo-chunks` rate
  limiters registered in `AppServiceProvider`, with trusted proxies via `DEMO_TRUSTED_PROXIES`), enforces a
  smaller upload cap, forces screenshots off, and skips the outbound `clippings:fetch-content` schedule.
  `DemoSeeder` (separate from `DatabaseSeeder`, invoked only by the reset) seeds a fictional family with bundled
  people-free photos under `database/seeders/demo-assets/`. `demo:reset` wipes + reseeds (maintenance mode +
  file-store lock, hard `IS_DEMO` guard) on a configurable cron (`DEMO_RESET_CRON`, default every 2h), and also
  runs on every deploy. A demo visitor is an admin and can read every admin section of `/settings`, so the demo
  server must not set `MAINTAINER_EMAIL`.

## Go port (in progress)

- Klog is being ported to plain Go in `go/`. Plan: `docs/plans/go-port.md`; design: `docs/plans/go-port-architecture.md`.
  Since 2026-12-31 production and the demo run the Go app. The PHP app stays in the repository as the reference
  (Go must match its observable behavior) and as the way back, until the repository cutover removes it. So a fix that
  users need goes into Go, and into PHP too as long as the parity suite compares the two.
- Moving the servers over follows `docs/plans/go-port-cutover.md`. A setting added or renamed in `config/`,
  `.env.example` or the Go config goes into its table too.
- Run in `go/` (append `/usr/local/go/bin` to `PATH` if `go` is not found):

  ```bash
  go test -race ./...                  # unit and tool tests, plus the parity suite against the PHP app
  go test ./parity/... -target=go      # parity suite against the Go app; tests above parity/GO_PHASE are skipped
  go run ./tools/testmap check         # every PHP test has a row in go/testmap.tsv
  go run ./tools/golden                # regenerate every golden in testdata/golden from the PHP app (-only=NAME.json for one)
  go test ./parity -run TestMatrix -update   # regenerate the route matrix parity/testdata/matrix.tsv from the PHP app (PHP 8.5)
  find . -name '*.go' -not -path '*/vendor/*' -exec gofmt -l {} +   # must print nothing; vendor is upstream's
  (cd tools/htmloracle && go run . ../../testdata/golden)          # after a sanitize change: HTML5 check of its goldens
  go test -coverpkg=./internal/... -coverprofile="${TMPDIR:-/tmp}/klog.cov" ./...   # then the coverage gate CI runs:
  go run ./tools/covercheck "${TMPDIR:-/tmp}/klog.cov"
  go run ./tools/mutate ./internal/auth                      # mutation test of a package or of files (minutes each; -list only lists)
  ```

- CI's go job fails under the coverage bars of architecture 13.1. A failure path that only a failing database reaches
  is tested with `storetest.Faults` (`testkit.WithDriver`). Fuzz targets run weekly (`.github/workflows/fuzz.yml`),
  never on pull requests: put a new target's hard cases in its `f.Add`, and commit a failing input under the package's
  `testdata/fuzz` with the fix.
- The same weekly run mutates the security packages and fails under the bars in `tools/mutate` (architecture 13.1).
  A survivor no test can catch gets a row and its reason in `tools/mutate/accepted.tsv`. A row the run has no use for
  fails it too (its code changed, or a test now catches it); a reason starting `arm64 only:` exempts other machines.
- Adding, renaming or removing a PHP test needs `go run ./tools/golden` and a matching row in `go/testmap.tsv`, or
  the Go CI job fails.
- `TestImport_EveryPageMatchesPHP` (`-target=go`) imports data PHP makes (`parity/testdata/import_source.php`) and
  compares every row and every page of the two apps. A page difference made on purpose gets an entry in
  `parity/testdata/page_differences.txt`; a new table, column or page state gets a case in the script.
  `KLOG_PARITY_PICTURES=DIR` also draws both apps' pages for comparison (local only).
- After a change to a page's script, run the browser flows on both targets (`go test ./parity -run TestBrowser -v`,
  then `-target=go`): `parity/browser/flows.cjs` drives each app in the globally installed Playwright's headless
  shell. `go test` runs them where Playwright is installed and skips them elsewhere, CI included.
- Goldens are written only by `go run ./tools/golden`, never by hand, and only with PHP 8.5 (production's; set
  `KLOG_PHP_BIN` if `php` is another version). `TestGolden_SourcesCurrent` fails when a PHP
  file a golden depends on changed; regenerate then. A new golden is a script in `go/tools/golden/php/` plus a row in
  `go/tools/golden/generators.go` listing every file the script reads.
- `go/vendor` is committed and CI builds offline (`GOFLAGS=-mod=vendor GOPROXY=off GOTOOLCHAIN=local`): after any
  `go.mod` change run `go mod tidy && go mod vendor`. The nested module `tools/htmloracle` has its own vendor folder.
- The Go binary reads only `KLOG_*` settings (every one, with its default, in `go/deploy/klog.env.example`) and
  refuses unknown `KLOG_*` names, and any non-`KLOG_*` name in its env file. `klog config check` prints the values it would use, secrets redacted.
- `go/deploy/build.sh OUTDIR COMMIT` and `smoke.sh BINARY COMMIT` make and test the release binary. The PR's `go`
  job runs both, and `.github/workflows/release.yml` publishes the last commit of every push to `main` as the
  release `go-<sha>` (`publish.sh`; `go test ./deploy` runs it against a fake `gh`). `build.sh` takes only the Go release of `go.mod`'s
  `toolchain` line. A change to `serve`'s `listening on` line, `/up`, maintenance mode or the exit code on SIGTERM
  has to keep `smoke.sh` passing. The server's memory limit is `GOMEMLIMIT` in the daemon command, not a `KLOG_*`
  setting.
- `go/deploy/backup-nightly.sh` runs on production as a copy: after a change to it, copy it to the server again.
- `go/deploy/deploy.sh` is what a server runs to deploy (architecture 16.2). It reads lines of `klog version` and
  `klog config check`, runs `klog backup` and asks `/up` and `/login`, so a change to any of them has to keep it
  working. Its tests
  (`deploy_linux_test.go`) run only on Linux: CI runs them, and on macOS they need a Linux container. Run them after
  any change to the script, the kill tests too (`-short` skips them): they kill it before each command of a switch
  (from the lock on) and of a way back.
- The parity harness starts the PHP app under `php -S` in temporary folders, with every setting pinned by
  environment, and needs the `sqlite3` command-line tool. It never writes to `storage/`, `bootstrap/cache` or `.env`.
- The CSS, JS and public files the Go binary embeds (`go/internal/web/assets`, `go/internal/web/public`) are copies,
  as are the demo photos (`go/internal/seed/demo-assets`). Edit `resources/css`, `resources/js`, `public/` or
  `database/seeders/demo-assets`, then run `go run ./tools/syncassets` in `go/` (`-check` only reports);
  `TestAssets_SameAsPHP` fails until the copies match.
- A change to what `DemoSeeder.php` writes goes into `go/internal/seed` too (then regenerate `demo_seed.json`), and a
  new table goes into the demo wipe (`store.DeleteAllMemories`, `store.DeleteAllRecords`).
- `klog maintenance on|off` is the Go app's `artisan down|up`: it writes or removes `data/maintenance` and needs no
  running server.
- `klog memories delete [--before=DATE] [--force] [-n]` is the Go app's `artisan memory:delete`. Like artisan, it
  asks for confirmation even when stdin is not a terminal (end of input answers no, so cron gets "Cancelled."), and
  `echo yes | klog memories delete` deletes; `-n` deletes without asking.
- Remove files under `data/media/` or `data/chunks/` only through `media.Removals.Remove`, never `os.Remove`, and only
  after the commit that stops a row naming them: it takes the `data/locks/file-removals` lock that
  `klog backup --media` holds, so a backup's files match its database snapshot. The one exception is the demo reset,
  which empties both folders before its transaction, on purpose (architecture 15). Server notes (supervisor entry,
  apt packages, backups) are in `go/deploy/README.md`.
- A record logged at error is mailed to the maintainer (`mail.ErrorHandler`, behind `app.App.Logger`), with the
  text of its `err` attribute: log at error only what PHP would report, and put no secret, bound value, token or
  per-request name in an error or panic text, unless the error has a `Mailed() string` method, which gives the mail a
  form without it (`internal/mail/mailed.go`). Log expected failures at warn. A test counting mail leaves error mails
  out with `mail.IsErrorOccurred`, or reads them with `testkit`'s `ErrorMails`.
- Send every request to a user-supplied address through `internal/netguard` (`app.App.Net`). A testkit app has no
  network unless given one (`testkit.NewInternet`, `WithInternet`).
- Go converts media in its job worker, after the response (PHP's sync queue converts during the request). Unit
  tests run jobs with testkit's `DrainJobs`; parity cases wait with `WaitForMedia`. Real-tool tests need `ffmpeg`,
  `ffprobe`, for HEIC, libheif's tools (the parity picture cases also a PHP Imagick that decodes HEIC) and, for the
  2FA QR code, `zbarimg`: they skip locally without them and fail in CI.
- The screenshot tests against a real browser run Playwright's headless shell or a Chromium on the machine
  (`CHROMIUM_TEST_PATH` picks one; on macOS never the user's Google Chrome) and skip without one; CI fails without
  the runner's Google Chrome. Run them with both a headless shell and a full Chrome: the two differ (PDFs, password
  prompts), and Klog must act like PHP's headless shell with either.
  Apart from these, the browser flows and the pictures, no test or command may find a real browser: a testkit app
  has a fake one (`testkit.WithBrowser`), and the parity harness pins `KLOG_CHROMIUM_PATH=/usr/bin/false`.
- A browser Klog starts to load a page reaches the network only through the capture proxy
  (`internal/clippings/proxy.go`), and is started with `proc.StartPiped`. What a killed server leaves running is found
  by its work folder (`proc.KillUsing`, Linux only) when the folder is swept.

## Data Model

- **Memory** — core entity; has user_id (required), title (nullable), content (nullable), memory_date
- **Media** — polymorphic attachment (image/video/audio) with type enum, JSON metadata, ordering,
  processing_status (ProcessingStatus enum)
- **WebClipping** — URL snapshot belonging to a Memory; has title (nullable), content (nullable, minimal HTML),
  fetch_attempts, screenshot_attempts (both track retry counts, max 14)
- **Tag** — unique name + auto-generated slug, many-to-many with Memory via `memory_tag` pivot
- **UploadSession** — tracks chunked upload progress; UUID primary key, belongs to User, stores chunk
  indices and assembled file path on completion
- **AppSetting** — key-value store for application settings (`maintainer_email`,
  `maintainer_email_autodiscovered`, `two_factor_remember_days`, `screenshots_enabled`,
  `screenshots.install.status`)
- **User** — standard Laravel auth, plus: `role` (`UserRole` enum), `deactivated_at` (nullable timestamp),
  `session_epoch` (integer, the per-user session epoch), `session_invalidated_at` (nullable timestamp, read
  only by the pre-epoch fallback), and optional 2FA columns:
  `two_factor_method` (enum), `two_factor_secret` (encrypted), `two_factor_recovery_codes` (encrypted array),
  `two_factor_confirmed_at`. Scopes: `active` / `deactivated`. `User::multipleExist()` is a request-scoped
  cached check used by the memory card to decide whether to render the author label.
- **UserInvite** — single-use invite token belonging to a User; columns `token` (64-char unique),
  `expires_at`, `accepted_at` (nullable). Created by `UserInviteService::invite()`, consumed atomically by
  `UserInviteService::accept()` (conditional UPDATE on `accepted_at IS NULL`). Expired-and-unaccepted
  invites are purged daily; if the stub user has no memories, the user is deleted alongside.

### Key Relationships

- `Memory` belongsTo `User`, hasMany `Media` (morphMany), hasMany `WebClipping`, belongsToMany `Tag`, belongsToMany `Child`
- `Media` morphTo `mediable` (Memory or WebClipping)
- `Tag` belongsToMany `Memory`

## Enums

- `MemoryType` — photo, video, audio, webclip, text
- `MediaType` — image, video, audio
- `MimeType` — JPEG, PNG, GIF, WEBP, HEIC, HEIF, AVIF, MOV, MP4, WEBM_VIDEO, MPEG, WAV, M4A, WEBM_AUDIO
- `TwoFactorMethod` — EMAIL, AUTHENTICATOR
- `ProcessingStatus` — Pending, Processing, Complete, Failed
- `UserRole` — admin, member

## Coding Conventions

- PSR-12 via Laravel Pint
- PHP 8.2+ features (enums, match expressions, named arguments)
- Models: PascalCase singular (`Memory`, `WebClipping`)
- Tables: snake_case plural (`memories`, `web_clippings`, `memory_tag`)
- Columns: snake_case (`captured_at`, `original_filename`, `mime_type`)
- Factories with modifier methods (e.g., `MediaFactory->image()`, `->video()`, `->audio()`, `->heic()`, `->mov()`, `->processing()`, `->failed()`)
- Pest BDD-style tests with `describe`/`it` blocks and `expect()` fluent assertions
- Commit messages: imperative mood, short descriptive titles

## Code Review

**OpenAI Codex** is used for automated PR code review. Use the `/pr-with-codex` slash
command — it creates the PR and runs it through up to 5 automated `@codex review` cycles,
addressing each finding as a new commit until the review is clean. Use `/review-with-codex`
to iterate on a branch *before* opening the PR (same loop, no PR noise).

Codex reviews appear as reviews with `state: "COMMENTED"` and inline comments from the
`chatgpt-codex-connector[bot]` user. When Codex has no suggestions, it posts a top-level
issue comment (not a review) starting with "Codex Review: Didn't find any major issues".

## Testing

- Tests use in-memory SQLite (`phpunit.xml` overrides DB). `phpunit.xml` also pins `APP_URL` to `http://localhost`:
  the CSRF and `back()` tests compare against it, and a checkout's `.env` may say otherwise
- `RefreshDatabase` trait for test isolation
- Feature tests for models, seeders, auth, and commands in `tests/Feature/`
- Factories available for all models in `database/factories/`
- CI runs the PHP tests on ubuntu-24.04 (production: FFmpeg 6.1, libheif 1.17, ImageMagick 6) and ubuntu-26.04
  (the demo server: FFmpeg 8.0, libheif 1.21, ImageMagick 7). Media tests need `ffmpeg`, `ffprobe`, `heif-enc`,
  `heif-info` and Imagick that decodes HEIC: through `requireTool()` they skip locally without them and fail in CI.
  Imagick lists HEIC even with no libheif decoder plugin, so only a real decode proves it works. Media fixtures
  are generated at test time, never committed

## Project Structure

```
app/Console/Commands/ — Artisan commands (user:create, user:reset-password, media:migrate-to-private, clippings:*, 2fa:*, search:reindex, demo:reset)
app/Enums/            — PHP enums (MemoryType, MediaType, MimeType, TwoFactorMethod, ProcessingStatus, UserRole)
app/Http/Controllers/ — Controllers (Auth/LoginController, Auth/DemoLoginController, Auth/TwoFactorChallengeController, Auth/InviteController, AccountSettingsController, AppSettingsController, ScreenshotSettingsController, SettingsController, TwoFactorSettingsController, UserManagementController, MediaController, AssetController, UploadController, UrlCheckController, SearchController)
app/Http/Middleware/  — Custom middleware (EnsureTwoFactorChallenge, EnsureUserActive, RequireAdmin, BlockInDemo, SecurityHeaders)
app/Http/Requests/    — Form request validation (Auth/*, Settings/*, InitUploadRequest, StoreChunkRequest, SearchRequest, CheckUrlRequest)
app/Models/           — Eloquent models
app/Observers/        — Eloquent observers (MemoryObserver for search index sync)
app/Logging/          — Custom Monolog handlers (EmailLogHandler)
app/Listeners/        — Event listeners (StampAuthEpoch for the session-epoch comparison)
app/Mail/             — Mailable classes (ErrorOccurred, TwoFactorCodeMail, UserInvited)
app/Jobs/             — Queued jobs (OptimizeMedia, InstallScreenshotsJob, UninstallScreenshotsJob)
app/Services/         — Business logic (MediaStorageService, MediaOptimizationService, MaintainerResolverService, ScreenshotService, ScreenshotFeatureService, TwoFactorService, TwoFactorConfigService, AuthenticatorService, UserInviteService, WebClippingContentService, HtmlSanitizer, AssetManifest, HostValidator, SearchService, SearchIndexer, UploadCleanupService)
database/migrations/  — Schema definitions
database/factories/   — Test data factories
database/seeders/     — Database seeders
resources/views/      — Blade templates (auth/login, auth/accept-invite, settings/index + partials, emails/*)
resources/css/        — CSS entry point
resources/js/         — Minimal vanilla JS (components/, lib/)
tests/Feature/        — Feature/integration tests
tests/Unit/           — Unit tests
go/                   - Go port: app, parity harness, testmap and golden tools (see "Go port")
```

===

<laravel-boost-guidelines>
=== foundation rules ===

# Laravel Boost Guidelines

The Laravel Boost guidelines are specifically curated by Laravel maintainers for this application. These guidelines should be followed closely to ensure the best experience when building Laravel applications.

## Foundational Context

This application is a Laravel application and its main Laravel ecosystems package & versions are below. You are an expert with them all. Ensure you abide by these specific packages & versions.

- php - 8.2.30
- laravel/framework (LARAVEL) - v12
- laravel/prompts (PROMPTS) - v0
- laravel/mcp (MCP) - v0
- laravel/pint (PINT) - v1
- laravel/sail (SAIL) - v1
- pestphp/pest (PEST) - v3
- phpunit/phpunit (PHPUNIT) - v11

## Skills Activation

This project has domain-specific skills available. You MUST activate the relevant skill whenever you work in that domain—don't wait until you're stuck.

- `pest-testing` — Tests applications using the Pest 3 PHP framework. Activates when writing tests, creating unit or feature tests, adding assertions, testing Livewire components, architecture testing, debugging test failures, working with datasets or mocking; or when the user mentions test, spec, TDD, expects, assertion, coverage, or needs to verify functionality works.

## Conventions

- You must follow all existing code conventions used in this application. When creating or editing a file, check sibling files for the correct structure, approach, and naming.
- Use descriptive names for variables and methods. For example, `isRegisteredForDiscounts`, not `discount()`.
- Check for existing components to reuse before writing a new one.

## Verification Scripts

- Do not create verification scripts or tinker when tests cover that functionality and prove they work. Unit and feature tests are more important.

## Application Structure & Architecture

- Stick to existing directory structure; don't create new base folders without approval.
- Do not change the application's dependencies without approval.

## Frontend Bundling

- If the user doesn't see a frontend change reflected in the UI, it could mean they need to run `npm run build`, `npm run dev`, or `composer run dev`. Ask them.

## Documentation Files

- You must only create documentation files if explicitly requested by the user.

## Replies

- Be concise in your explanations - focus on what's important rather than explaining obvious details.

=== boost rules ===

# Laravel Boost

- Laravel Boost is an MCP server that comes with powerful tools designed specifically for this application. Use them.

## Artisan

- Use the `list-artisan-commands` tool when you need to call an Artisan command to double-check the available parameters.

## URLs

- Whenever you share a project URL with the user, you should use the `get-absolute-url` tool to ensure you're using the correct scheme, domain/IP, and port.

## Tinker / Debugging

- You should use the `tinker` tool when you need to execute PHP to debug code or query Eloquent models directly.
- Use the `database-query` tool when you only need to read from the database.

## Reading Browser Logs With the `browser-logs` Tool

- You can read browser logs, errors, and exceptions using the `browser-logs` tool from Boost.
- Only recent browser logs will be useful - ignore old logs.

## Searching Documentation (Critically Important)

- Boost comes with a powerful `search-docs` tool you should use before trying other approaches when working with Laravel or Laravel ecosystem packages. This tool automatically passes a list of installed packages and their versions to the remote Boost API, so it returns only version-specific documentation for the user's circumstance. You should pass an array of packages to filter on if you know you need docs for particular packages.
- Search the documentation before making code changes to ensure we are taking the correct approach.
- Use multiple, broad, simple, topic-based queries at once. For example: `['rate limiting', 'routing rate limiting', 'routing']`. The most relevant results will be returned first.
- Do not add package names to queries; package information is already shared. For example, use `test resource table`, not `filament 4 test resource table`.

### Available Search Syntax

1. Simple Word Searches with auto-stemming - query=authentication - finds 'authenticate' and 'auth'.
2. Multiple Words (AND Logic) - query=rate limit - finds knowledge containing both "rate" AND "limit".
3. Quoted Phrases (Exact Position) - query="infinite scroll" - words must be adjacent and in that order.
4. Mixed Queries - query=middleware "rate limit" - "middleware" AND exact phrase "rate limit".
5. Multiple Queries - queries=["authentication", "middleware"] - ANY of these terms.

=== php rules ===

# PHP

- Always use curly braces for control structures, even for single-line bodies.

## Constructors

- Use PHP 8 constructor property promotion in `__construct()`.
    - <code-snippet>public function __construct(public GitHub $github) { }</code-snippet>
- Do not allow empty `__construct()` methods with zero parameters unless the constructor is private.

## Type Declarations

- Always use explicit return type declarations for methods and functions.
- Use appropriate PHP type hints for method parameters.

<code-snippet name="Explicit Return Types and Method Params" lang="php">
protected function isAccessible(User $user, ?string $path = null): bool
{
    ...
}
</code-snippet>

## Enums

- Typically, keys in an Enum should be TitleCase. For example: `FavoritePerson`, `BestLake`, `Monthly`.

## Comments

- Prefer PHPDoc blocks over inline comments. Never use comments within the code itself unless the logic is exceptionally complex.

## PHPDoc Blocks

- Add useful array shape type definitions when appropriate.

=== herd rules ===

# Laravel Herd

- The application is served by Laravel Herd and will be available at: `https?://[kebab-case-project-dir].test`. Use the `get-absolute-url` tool to generate valid URLs for the user.
- You must not run any commands to make the site available via HTTP(S). It is always available through Laravel Herd.

=== tests rules ===

# Test Enforcement

- Every change must be programmatically tested. Write a new test or update an existing test, then run the affected tests to make sure they pass.
- Run the minimum number of tests needed to ensure code quality and speed. Use `php artisan test --compact` with a specific filename or filter.

=== laravel/core rules ===

# Do Things the Laravel Way

- Use `php artisan make:` commands to create new files (i.e. migrations, controllers, models, etc.). You can list available Artisan commands using the `list-artisan-commands` tool.
- If you're creating a generic PHP class, use `php artisan make:class`.
- Pass `--no-interaction` to all Artisan commands to ensure they work without user input. You should also pass the correct `--options` to ensure correct behavior.

## Database

- Always use proper Eloquent relationship methods with return type hints. Prefer relationship methods over raw queries or manual joins.
- Use Eloquent models and relationships before suggesting raw database queries.
- Avoid `DB::`; prefer `Model::query()`. Generate code that leverages Laravel's ORM capabilities rather than bypassing them.
- Generate code that prevents N+1 query problems by using eager loading.
- Use Laravel's query builder for very complex database operations.

### Model Creation

- When creating new models, create useful factories and seeders for them too. Ask the user if they need any other things, using `list-artisan-commands` to check the available options to `php artisan make:model`.

### APIs & Eloquent Resources

- For APIs, default to using Eloquent API Resources and API versioning unless existing API routes do not, then you should follow existing application convention.

## Controllers & Validation

- Always create Form Request classes for validation rather than inline validation in controllers. Include both validation rules and custom error messages.
- Check sibling Form Requests to see if the application uses array or string based validation rules.

## Authentication & Authorization

- Use Laravel's built-in authentication and authorization features (gates, policies, Sanctum, etc.).

## URL Generation

- When generating links to other pages, prefer named routes and the `route()` function.

## Queues

- Use queued jobs for time-consuming operations with the `ShouldQueue` interface.

## Configuration

- Use environment variables only in configuration files - never use the `env()` function directly outside of config files. Always use `config('app.name')`, not `env('APP_NAME')`.

## Testing

- When creating models for tests, use the factories for the models. Check if the factory has custom states that can be used before manually setting up the model.
- Faker: Use methods such as `$this->faker->word()` or `fake()->randomDigit()`. Follow existing conventions whether to use `$this->faker` or `fake()`.
- When creating tests, make use of `php artisan make:test [options] {name}` to create a feature test, and pass `--unit` to create a unit test. Most tests should be feature tests.

## Vite Error

- If you receive an "Illuminate\Foundation\ViteException: Unable to locate file in Vite manifest" error, you can run `npm run build` or ask the user to run `npm run dev` or `composer run dev`.

=== laravel/v12 rules ===

# Laravel 12

- CRITICAL: ALWAYS use `search-docs` tool for version-specific Laravel documentation and updated code examples.
- Since Laravel 11, Laravel has a new streamlined file structure which this project uses.

## Laravel 12 Structure

- In Laravel 12, middleware are no longer registered in `app/Http/Kernel.php`.
- Middleware are configured declaratively in `bootstrap/app.php` using `Application::configure()->withMiddleware()`.
- `bootstrap/app.php` is the file to register middleware, exceptions, and routing files.
- `bootstrap/providers.php` contains application specific service providers.
- The `app\Console\Kernel.php` file no longer exists; use `bootstrap/app.php` or `routes/console.php` for console configuration.
- Console commands in `app/Console/Commands/` are automatically available and do not require manual registration.

## Database

- When modifying a column, the migration must include all of the attributes that were previously defined on the column. Otherwise, they will be dropped and lost.
- Laravel 12 allows limiting eagerly loaded records natively, without external packages: `$query->latest()->limit(10);`.

### Models

- Casts can and likely should be set in a `casts()` method on a model rather than the `$casts` property. Follow existing conventions from other models.

=== pint/core rules ===

# Laravel Pint Code Formatter

- You must run `vendor/bin/pint --dirty --format agent` before finalizing changes to ensure your code matches the project's expected style.
- Do not run `vendor/bin/pint --test --format agent`, simply run `vendor/bin/pint --format agent` to fix any formatting issues.

=== pest/core rules ===

## Pest

- This project uses Pest for testing. Create tests: `php artisan make:test --pest {name}`.
- Run tests: `php artisan test --compact` or filter: `php artisan test --compact --filter=testName`.
- Do NOT delete tests without approval.
- CRITICAL: ALWAYS use `search-docs` tool for version-specific Pest documentation and updated code examples.
- IMPORTANT: Activate `pest-testing` every time you're working with a Pest or testing-related task.
</laravel-boost-guidelines>
