# Plain Go Port Plan

Status: approved 2026-12-14. Work in progress, phase by phase.

Companion documents:

- [go-port-architecture.md](go-port-architecture.md): how the Go app is built, package by package. This plan wins
  where the two disagree.
- [go-port-manual-qa.md](go-port-manual-qa.md): the manual test procedure for the finished port.

## Goal

Replace the Laravel app with a single Go binary built on the standard library, with the same behavior and the same
URLs. Existing data moves over once, through a tested importer, into a schema and folder layout with no Laravel
leftovers.

## Ground rules

1. **Port, don't redesign.** No feature, URL, copy or styling changes during the port, except the planned
   differences listed below. Improvements wait until after cutover.
2. **PHP is the reference until cutover.** When Go and PHP disagree, PHP is right unless we decide it is a bug. A bug
   found in PHP is fixed in PHP first, with a PHP test, then ported.
3. **A test counts only after it has passed against PHP**, wherever it can run against PHP. A test written only
   against the new code proves that the code does what its author thought, not that it matches Klog.
4. **Every rule that matters is enforced by a script in CI**, not by this document.
5. **Few dependencies.** Each Go module is screened before it is added. Target: six direct dependencies or fewer.
6. **Schema changes only remove Laravel artifacts.** The domain tables (memories, media, tags, children, clippings,
   users, invites, settings, upload sessions) keep their columns and meaning. See "Data import".

## Repository layout

One repository. The Go module lives in `go/` on `main` until cutover, then moves to the root in the cutover PR.

Why one repository:

- The parity suite (below) runs against both apps from one checkout in one CI run.
- The PHP source and its 730 tests sit beside the Go code, so the test-mapping gate can read both.
- One history, one issue tracker, one name. Cutover is a normal PR. `php-final` is a tag.

Why a subdirectory and not the root: Composer and Go both use a root `vendor/` folder, and Go tooling walks
`node_modules/`. Keeping Go in `go/` avoids both until PHP is gone. The module path is `github.com/diegovogel/klog`
from day one, so moving the folder later changes no imports.

Every merge to `main` redeploys the PHP app on production and the demo, including Go-only merges. That is accepted:
the redeploy changes nothing, and the site has one occasional user.

CI gets a separate `go` job with a path filter. Dependabot covers the Go module for security updates only, same
policy as today.

## How comprehensive is the PHP suite?

Measured on 2026-12-14: **730 tests, 3,169 assertions, 85.4% line coverage of `app/`**.

It is strong on the parts that matter most for security: controllers, middleware, form requests, session epoch,
invites, 2FA service, search, sanitizer and the SSRF checks are at or near 100%.

It is weak or blind in these places, and the Go suite must do better there instead of inheriting the gap:

| Gap | PHP coverage | Why it matters for the port |
|---|---|---|
| `MediaOptimizationService` (HEIC, AVIF, MOV, WebM conversion) | 3.4% | Rewritten from scratch in Go |
| `ScreenshotService` (driving Chromium, banner dismissal) | 4.2% | Rewritten from scratch in Go |
| `AuthenticatorService` (TOTP) | 4.0% | Rewritten from scratch in Go |
| `DemoReset` command | 21.9% | Runs on every demo deploy |
| `UserInvited` mail, `UserInviteService::purgeExpired` | 30.8%, untested | Signed URLs, deletes users |
| Route closures in `routes/web.php` (feed, create, store, delete) | Not measured (outside `app/`) | The core of the app |
| Blade views (28 real templates) | Asserted loosely with `assertSee` | All rewritten as Go templates |
| JavaScript (about 1,900 lines) | No tests | Carried over, but its server contract is rewritten |
| Browser behavior | No tests | Uploads, editor, PWA |

Conclusion: the PHP suite is a good base but not a sufficient definition of "correct". The layers below close the
gaps.

## Test strategy

Seven layers. Each catches something the others can't.

### 1. Parity suite (black box, runs against both apps)

Go tests in `go/parity/` that start the app as a separate process and talk to it only from the outside:

- HTTP requests with a cookie jar, the way a browser would.
- A temporary database and storage folder per test.
- Fixtures go through one small fixture API (`CreateUser`, `CreateMemory`, ...) with two writers, one per schema.
  The domain tables stay the same shape (ground rule 6), so the two writers differ only where Laravel artifacts
  were removed.
- An SMTP sink inside the test process to capture mail (2FA codes, invites, error mail).
- Time-dependent cases are set up by writing timestamps into the database, not by changing the clock.

A flag picks the target: `-target=php` starts `php -S` against `public/`, `-target=go` starts the binary. CI runs
both. A parity test may only be merged after it passes against PHP.

Scope: every one of the 41 routes, including login and throttling, 2FA, invites, session epoch and deactivation,
roles, every settings mutation, memory create and delete, chunked uploads, media serving with range requests,
search, the SSRF rejections in `/url-check`, security headers, PWA routes and demo mode (a second server started
in demo mode).

This is the layer that answers "does the Go app behave like Klog", because the same test code judges both.

### 2. Native Go tests, mapped one to one to the PHP tests

Every PHP test gets a row in `go/testmap.tsv`:

```
php test id <TAB> go test name | parity test name | DROPPED <TAB> reason
```

A gate script in CI lists the PHP tests (`pest --list-tests`) and the Go tests (`go test -list`), and fails if a PHP
test has no row, a named Go test does not exist, or a `DROPPED` row has no reason. That makes "equal or equivalent
to the PHP suite" a checked fact.

Expected drops, all needing a written reason: the two `ExampleTest` files and the tests for installing and
uninstalling the optional packages (see planned differences).

Tests that fake internals in PHP (`Http::fake`, `Mail::fake`, time travel, mocked services) stay native in Go, using
interfaces for the clock, outbound HTTP, mail and the external programs.

### 3. Golden files generated by PHP

For pure functions, a PHP script runs a corpus through the real PHP code and writes the results to JSON. Go tests
assert identical output. Candidates: `HtmlSanitizer`, web clipping content extraction, the search query to FTS
`MATCH` string conversion, tag slugs, `MimeType` detection and aliases, and validation messages.

The corpus includes every input already in the PHP tests, plus hostile input (XSS payload lists, malformed HTML,
odd Unicode).

### 4. Rendered page comparison

PHP seeds a database. The importer converts it. PHP serves the original and Go serves the import. A script fetches
every GET page from each, normalizes what legitimately differs (CSRF tokens, whitespace) and compares the DOM. Any
remaining difference must be listed in an allowlist with a reason.

This covers the 28 templates far more tightly than `assertSee` does, and it tests the importer end to end at the
same time.

### 5. Importer tests

See "Data import" for what the importer does. Its tests:

- A PHP-seeded source database that includes every awkward case: email and authenticator 2FA users with recovery
  codes, a deactivated user, pending and expired invites, soft-deleted memories, media and tags, media on clippings,
  failed and pending media, incomplete upload sessions, and every app setting.
- Row-level checks after import: counts per table and field-by-field equality for every domain column.
- Passwords hashed by Laravel still verify. 2FA secrets and recovery codes encrypted by Laravel work after import.
- Every media file exists at its new path with the same checksum.
- Search results on the import match PHP for a fixed query list.
- Running the importer twice, or onto a non-empty target, refuses.
- The report lists, by memory id, every `memory_date` Go reads differently from PHP: NULL (register D63), stored as
  a number in the Laravel database (D70), or a form `validate.ParseStoredDateTime` refuses (D69). The seeded source
  holds one of each.
- The source database and folder are byte-for-byte unchanged afterwards.
- Final check, local only and never committed: import a copy of the production data and read the importer's
  verification report.

### 6. Quality gates on the Go suite itself

- Line coverage at or above 85.4% overall, and at or above 95% for auth, sessions, invites, host validation,
  sanitizer, uploads and the importer.
- `go test -race` on every run.
- Fuzz targets: sanitizer, host validator, FTS query builder, chunk assembly, MIME sniffing, Laravel decryption.
- Mutation testing on the security packages, with a target score agreed after the first run.
- Tests against the real programs for the PHP blind spots: real HEIC, AVIF, MOV and WebM sample files through the
  conversion path, TOTP against the RFC 6238 test vectors, and a real Chromium screenshot in a tagged CI job.

### 7. Browser tests and the manual procedure

A small Playwright script, run against both apps, for the flows that only exist in a browser: chunked upload of a
large file, client-side image resize, the rich editor, tag and child pickers, the URL check on blur and delete
confirmation.

Everything else a person must judge is in the [manual procedure](go-port-manual-qa.md).

## Data import

A one-time subcommand, `klog import-laravel`, reads the old database, storage folder and `APP_KEY`, and writes a
new database and data folder. It never modifies the source.

What changes between old and new:

| Laravel artifact | In the Go app |
|---|---|
| Framework tables: `cache`, `cache_locks`, `jobs`, `job_batches`, `failed_jobs`, `sessions`, `password_reset_tokens`, `migrations` | Not imported. Go has its own small sessions, jobs and schema-version tables |
| `media.mediable_type` holds PHP class names (`App\Models\Memory`) | Plain values (`memory`, `web_clipping`) |
| `media.disk` (always `local`) | Dropped |
| 2FA secret and recovery codes in Laravel's encryption format | Decrypted with `APP_KEY`, re-encrypted in the Go app's format |
| Files under `storage/app/private/` | A plain data folder, for example `data/klog.sqlite` and `data/media/YYYY/MM/` |
| Laravel `.env` names (`APP_KEY`, `DB_CONNECTION`, `MAIL_MAILER`, ...) | A short list of `KLOG_*` settings |
| Search index | Rebuilt during import |

Exact column decisions are made in phase 2 and recorded here. Anything beyond removing a Laravel artifact is out of
scope (ground rule 6).

Schema decisions (phase 3):

- `go/internal/store/schema/0001_init.sql` copies Laravel's final DDL for the domain tables, with the same names,
  columns, defaults, indexes and foreign keys. `TestSchema_MatchesLaravel` compares it with
  `testdata/golden/schema.json`, which PHP writes from a freshly migrated database.
- Columns Laravel declares `datetime` or `date` are declared `TEXT`. SQLite stored them as text already. The values
  stay Laravel's strings, such as `2026-01-15 00:00:00`. The declared type also gave those columns NUMERIC
  affinity in PHP's database, which changes how a bound text that reads as a number compares (register D65): a Go
  query that compares such a column with user text copies PHP's result, as `memory:delete --before` does. Phase 7's
  search date filters (`scopeFilterByDateRange`) are the next place it matters. A value stored as a number differs
  too (D70).
- `media.disk` and `upload_sessions.disk` are dropped. Both were always `local`.
- `media.mediable_type` holds `memory` or `web_clipping`. Any other value stops the import.
- The framework tables are not created. Go adds `sessions`, `kv`, `jobs` and `schema_versions`. Go's `sessions` and
  `jobs` have Go's own layout, not Laravel's.
- The database carries `PRAGMA application_id = 0x4B4C4F47`. A file without it is not opened as Klog.
- `schema_versions` has one row per applied schema file. `0001_init.sql` may still change until the first Go
  deployment. After that, every change is a new numbered file.
- Ids are copied unchanged, and each `sqlite_sequence` value is carried over, so an id Laravel used is never reused.
- The 2FA columns are re-sealed as `k1:` values bound to their row (`users.<column>:<id>`). Every value that does
  not decrypt is reported by user and column, nothing is written, and the import exits 1.
- `two_factor_remembered_devices` and Laravel's `sessions` are not copied. Every device signs in and passes 2FA
  once after cutover.
- The importer refuses a database whose `migrations` table differs from the Laravel migrations Go knows
  (`store.LaravelMigrations`, checked against `schema.json`). Go starts from the final schema, so a Laravel data
  migration that never ran would never run. This is why the strip-attributes migration's PHP tests are dropped.
- The importer rebuilds the search index from the imported rows instead of copying PHP's, and checks it with
  `CheckSearchIndex`, in the transaction that copies the rows (phase 5). It also runs the stored-content check and
  lists the rows that fail it.

The importer is temporary. It is removed in a PR after cutover, which takes the Laravel decryption code out of the
long-term binary. The last version that contains it gets a tag, in case anyone else runs the PHP app.

Rollback after cutover means switching the site back to the PHP app on its untouched data. Memories added in the Go
app after cutover would not be there, which is acceptable for one occasional user.

## Planned differences (the only ones)

1. **Authenticator app 2FA is always available.** Go has no install-on-demand packages. TOTP is a few dozen lines
   over the standard library. `2fa:install-authenticator` and `2fa:uninstall-authenticator` go away, and the
   "enable with authenticator" button always shows.
2. **Screenshots need only a Chromium on the host.** No Composer or npm install. In settings, "Install toolchain"
   and "Uninstall toolchain" are replaced by a Chromium check that runs the pipeline test. The enable switch and
   schedule stay. The browser is one the server installs itself, which PHP's Puppeteer download was not: full
   Chromium or Google Chrome in headless mode, found by klog or named by `KLOG_CHROMIUM_PATH`, checked with
   `klog screenshots check`. Google Chrome tries to reach Google on its own; klog points that at a name the capture
   proxy refuses. This section of the settings page is built (phase 9) and waits for Diego's review.
3. **No separate queue worker or cron entry.** The binary runs the job worker and the scheduler itself.
4. **ImageMagick is no longer required.** libheif's command-line decoder reads HEIC, HEIF and AVIF, and FFmpeg
   does the rest. Once the server's FFmpeg is 8.1 or later, FFmpeg alone is enough (see "Spike results").
5. **Artisan commands become subcommands** of the binary (`klog user create`, `klog search reindex`, and so on).
6. **No Vite, npm or Node.** See "Frontend assets".
7. **New data layout and config names**, reached through the importer.
8. **One sign-in after cutover** for every user and device.
9. **`media:migrate-to-private` is not ported.** It is a finished one-off.
10. **Two texts name Klog's own settings** (D114): the maintainer field's hint says `KLOG_MAINTAINER_EMAIL`, and
    the error mail's tip says where Klog takes a recipient from (the Settings page or that setting).

Each one gets a line in the README upgrade notes.

## Frontend assets

Vite is not needed. Today it does three things: joins the 13 JS files and 17 CSS files into two, adds a content
hash to their names, and minifies. Browsers load ES modules and CSS `@import` natively, the files are small, and the
Go server can add the content hash itself. `axios` is the only npm package the JS uses, in four calls that `fetch`
covers.

Removing the build step also removes Node from CI and deploys, and the npm dependency tree with it.

It is removed from the **PHP app first**, as a preparation PR:

- CSS and JS stay where they are and are served under a versioned path, `/assets/{version}/css/app.css` and
  `/assets/{version}/js/app.js`, loaded with ordinary `<link>` and `<script type="module">` tags. The version is a
  hash of every asset file. Relative `@import` and `import` lines resolve under the same prefix, so nested files are
  cache-busted too, which a version query on the entry file alone would not do.
- Everything under a version prefix is immutable and cached for a year. A request for any other version gets a 404,
  so a stale page can never cache new content under an old address.
- The four `axios` calls become `fetch` calls with the CSRF header.
- The service worker's cache rule moves from `/build/assets/` to `/assets/`.
- The CSS uses native nesting, which Vite was compiling away. Without it the app needs a browser from 2023 or later.

Doing it in PHP first means the change is proven in production before the port, and both apps then serve the very
same files. The Go binary embeds them.

## Go application shape

- Standard library for HTTP routing, templates, SQL access, logging, crypto, SMTP and embedding templates, assets
  and migrations in the binary.
- Built in the app: server-side sessions with the session epoch, CSRF, rate limiting, flash messages, validation
  with the same messages, pagination, a jobs table with one worker, a scheduler for the six daily tasks,
  maintenance mode for the demo reset, trusted proxies and the error-mail log handler.
- Seeding: `klog demo reset` ports `DemoSeeder`. `klog seed` ports the dev seeders (400 days of memories with mixed
  media, two authors) with a fixed random seed. It is what an agent environment or a local setup runs to get a
  database with realistic volume.

Direct dependencies, decided by the phase 0 spikes: `github.com/ncruces/go-sqlite3` and `golang.org/x/crypto`
(bcrypt). See "Spike results".

## Hosting

Same server as today. Forge keeps what it already does well: the nginx site, TLS and a daemon entry that keeps the
binary running. nginx proxies to the binary on a local port.

The server needs `ffmpeg`, `libheif-examples` and `libheif-plugin-libde265` from apt, installed by name so apt
never removes them as unused (see "Spike results"), and a Chromium for screenshots. On 2026-12-15 it ran Ubuntu
24.04 (x86_64, 1 vCPU, 2 GB RAM, UTC) with `ffmpeg` 6.1.1, `libheif1` and `libheif-plugin-libde265` 1.17.6. On
2026-12-17 `libheif-examples` 1.17.6 was installed (it ships `heif-convert`, the name `heif-dec` had before libheif
1.18) and the plugin marked as manually installed. There is no Chromium yet. `apt-get update` fails there: the
ondrej PHP PPA changed its Label and the redis.io repository's key is missing. Fixing that is an owner action, and
any further package (such as `libheif-plugin-dav1d`, if AVIF needs it) waits for it.

The public demo runs on a second server, Ubuntu 26.04.1 with FFmpeg 8.0.1 and libheif 1.21.2 (`heif-dec`, with
`heif-convert` a link to it) and ImageMagick 7. It runs the PHP app from `main`, and later
the cutover rehearsal of the Go binary. CI runs the PHP tests on both Ubuntu 24.04 (production) and 26.04 (the demo).

GitHub Actions builds the binary (`GOOS=linux GOARCH=amd64`, from `go/vendor`, no network), and the deploy script
downloads it, so the server needs no Go toolchain. Phase 11 sets this up.

## Phases

Each phase is one or a few PRs. A feature phase starts with its parity tests passing against PHP and ends with the
same tests passing against Go, its `testmap.tsv` rows filled in, its tables handled by the importer and the gates
green.

| # | Phase | Done when |
|---|---|---|
| 0 | Spikes: SQLite driver with FTS5 (porter, `unicode61`, diacritics), HEIC and AVIF through FFmpeg, driving Chromium, Laravel decryption, `$2y$` bcrypt hashes | Each has a written result and a chosen dependency |
| 1 | Preparation in PHP: remove Vite and `axios` | Deployed, and the app works as before |
| 2 | Harness: parity runner with both targets, fixture API, SMTP sink, `testmap.tsv` gate, golden generator, CI job | A sample parity test passes against PHP and fails against an empty Go server |
| 3 | Foundation: config, database, schema, importer skeleton, sessions, CSRF, layout templates, assets, security headers, health check, PWA routes | Schema decisions recorded in "Data import" |
| 4 | Auth: login, logout, remember me, throttling, session epoch, deactivation, email 2FA, recovery codes, remembered devices, TOTP, invites, user subcommands | Auth parity tests pass |
| 5 | Memories: feed, create (including the no-JS form), delete, tags, children, sanitizer, memory card | Done: memory parity tests pass on both targets (`GO_PHASE` 5) |
| 6 | Media: storage, serving, chunked uploads, cleanup, job worker, conversion, processing states | Done: media parity tests pass on both targets (`GO_PHASE` 6) and the real-file conversion tests pass in CI. Open: the same tests on the server with real originals (owner action O1) |
| 7 | Search: indexer, service, filters, reindex | Done: search parity tests pass on both targets (`GO_PHASE` 7) |
| 8 | Web clippings: URL check and host validation, content fetch, screenshots | Done: clipping parity tests pass on both targets (`GO_PHASE` 8). Open: the browser on the server with real pages |
| 9 | Settings and admin: account, password, other devices, 2FA settings, app settings, maintainer resolution, user management | Built: settings parity tests pass on both targets (`GO_PHASE` 9) and every route is ported. Open: Diego's review of the screenshots settings section, and D30 |
| 10 | Operations: error mail, scheduler, demo mode, demo reset, `klog seed` | Done: error mail, demo parity tests pass on both targets (`GO_PHASE` 10) and no `testmap.tsv` row is pending |
| 11 | Hardening: coverage, fuzzing, mutation testing, importer tests complete, page comparison, browser tests, security review, Codex review | All gates green, allowlists reviewed |
| 12 | Rehearsal and cutover | See below |

## Cutover

The steps, command by command, with the ways back: [go-port-cutover.md](go-port-cutover.md).

1. Import a copy of production data locally and complete the manual procedure on it.
2. Switch the demo site to the Go binary and check it. Production follows as soon as that went well (Diego,
   2026-12-30; it was two weeks before). **Done 2026-12-30.**
3. Back up production. Stop the PHP app, run the importer, read its report, start the Go binary. Downtime is fine.
   Start it only when the report ends with "Import complete."; otherwise delete everything in the new data folder
   and import again. **Done 2026-12-31**, about 50 seconds offline.
4. After a quiet period, the repository cutover PR: tag `php-final`, delete the PHP app, move `go/` to the root,
   rewrite the README, CLAUDE.md, CI and Dependabot config. The parity suite keeps running against Go only, and
   `testmap.tsv` is frozen as a record. A later PR removes the importer.

## Decisions

Settled on 2026-12-14:

- One repository, Go in `go/` on `main` until cutover.
- Go-only merges redeploy the PHP app. Accepted, no deploy filtering.
- A data import is allowed, limited to removing Laravel artifacts.
- Same server, with Forge for nginx, TLS and the daemon.
- The screenshots settings section is reviewed when built.
- Dev seeders are ported as `klog seed`.
- `media:migrate-to-private` is not ported.
- Vite and `axios` are removed from the PHP app first (phase 1).
- Claude merges each PR once CI is green and the Codex review is clean.
- Claude may read and edit the Forge deploy scripts for production and the demo. Both now run
  `npm run build --if-present`, which works before and after the Vite removal.
- FFmpeg is installed locally (Homebrew) for the real-file conversion tests.

Settled on 2026-12-15:

- The binary is built on GitHub Actions and downloaded by the deploy script, never compiled on the server (1 vCPU,
  2 GB RAM).

Decided on 2026-12-15 from the spike results, without input (Diego may overrule):

- Media conversion uses libheif and FFmpeg as described under "Spike results", with output matching PHP. The media
  bugs found in PHP are fixed there first.
- The Go screenshot capture keeps PHP's proxy (PR 53) instead of leaving the browser unrestricted.
- The architecture document is the working reference. Its "Open questions" table holds the decisions it made so work
  could start.
- The spike prototypes are archived outside this public repository, because they hold copies of a local database.
  Each phase copies what it needs into `go/` and tests it there.

## Spike results

Run on 2026-12-14 and 15. Each spike was rebuilt and attacked by a second agent, and the corrections are folded in
here.

### SQLite driver: `github.com/ncruces/go-sqlite3`

SQLite is compiled to WebAssembly and translated to Go, so no cgo, and a memory bug inside SQLite stays inside a
bounds-checked block of memory. `modernc.org/sqlite` is also cgo-free and far more widely used, but it keeps tens of
thousands of unchecked pointer operations. It is the fallback.

- All driver-specific code (DSN, FTS5 registration, error mapping) lives in one package. CI was also to run the
  database tests against `modernc`, so the way out stays proven. That was not built; whether to drop it is open
  (architecture 19).
- One write connection and a small read pool. `_txlock` is set explicitly, because the driver's default changed once
  already.
- `PRAGMA integrity_check` can report FTS5 corruption that is not there when a connection's FTS state is stale, with
  any driver. Run it on a fresh connection.
- A driver release that embeds an `x.y.0` SQLite waits until that SQLite has aged. v0.39.0 embeds 3.55.0 (released
  2026-12-07), so this is checked again before cutover.
- A panic in the database layer must not kill the worker or the scheduler. Both recover.
- Timestamp columns are declared `TEXT`, so every driver returns the stored string unchanged.
- **Search order for equal scores is not stable, in PHP either.** PHP on two platforms ordered 2 of 95 queries
  differently. The parity suite compares results as sets within a group of near-equal scores.

### Chromium: our own client, standard library only

About 440 lines that drive Chromium over `--remote-debugging-pipe`. `chromedp` behaved the same in every test and
would add three modules and 38,000 lines.

- Start Chromium with `--disable-gpu`. Without it, full Chrome paints only the first 16,384 px of a page.
- Each capture has a fixed overall time limit, so one hung page cannot block the job worker.
- Above roughly 85,000 px the bottom of the picture is blank, with no error. PHP has the same limit. Tests check
  pixels at the bottom of a tall page, not just the size.
- Nothing has run on the server yet. The sandbox, the process cleanup and the choice of browser (Google Chrome from
  apt is recommended, because the system keeps it patched, and not yet decided) are still to be confirmed there.
- **Chromium reaches pages only through a proxy in the binary**, as PHP does since
  [PR 53](https://github.com/diegovogel/klog/pull/53). A check of the URL before capture is not enough: a public page
  can redirect, meta-refresh or script the browser to an internal address, and Chromium's own Local Network Access
  checks do not cover top-level navigation. The Go proxy listens on loopback for one capture. It checks every
  address a host resolves to against the same subnet list as outbound HTTP, so an IPv4-mapped answer is refused as
  in PHP, and checks again in the dialer's `Control` hook at connect time. It tries every checked address of a
  host, fails closed when a lookup or check fails, and reports each refusal. Chromium starts with `--proxy-server`,
  `--proxy-bypass-list=<-loopback>` (without it Chromium sends loopback and link-local requests around the proxy)
  and `--force-webrtc-ip-handling-policy=disable_non_proxied_udp`.
- **Which refusals skip a capture is PHP's rule.** A capture is skipped as "not a public address" when it failed
  after a refusal, or when a refused plain-http request was a page or a frame (the picture would show the refusal).
  A refused image, script or https frame only leaves that piece blank, because an https tunnel does not say what
  it carries.

### Laravel data: standard library plus `golang.org/x/crypto` for bcrypt

Decryption, TOTP, the QR encoder and the new AES-256-GCM format for stored secrets are small and live in the app.

- Passwords are cut to 72 bytes before hashing and before comparing, which is what PHP does silently.
- New hashes are written with the `$2y$` prefix, because Laravel rejects `$2a$`.
- The importer accepts `APP_PREVIOUS_KEYS`, checks every decrypted secret and reports bad rows one by one.
- The app secret is part of every backup. Without it, 2FA secrets and recovery codes cannot be read.
- **The QR code on the authenticator setup page may be broken in PHP.** By reading the library source, the page
  fails or prints text instead of a picture, and no test covers it. It has not been run on a PHP install with the
  add-on (register D30, open). Go draws its own QR code, which a second reader and `zbarimg` read back.

### Media conversion: libheif and FFmpeg, run by `os/exec`

FFmpeg alone cannot replace ImageMagick on any Ubuntu LTS yet. iPhone photos are HEIC grids of 512 px tiles, and
FFmpeg assembles them correctly only from 8.1. Ubuntu 22.04 ships 4.4, 24.04 ships 6.1 and 26.04 ships 8.0. Versions
7.1 and 8.0 exit 0 and write a single tile or the depth map.

- **Images:** libheif's `heif-dec` (called `heif-convert` before libheif 1.18) decodes HEIC, HEIF and AVIF to a
  lossless PNG, then FFmpeg resizes it and writes the JPEG. With FFmpeg 8.1 or later, FFmpeg reads the file itself,
  through `-filter_complex` on the tile-grid stream group. The binary picks the engine at startup by decoding a tiny
  bundled HEIC, not by finding the program: Ubuntu dropped the HEVC plugin from libheif's defaults in February 2026,
  and `heif-dec` runs without it but then fails every HEIC.
- **Videos:** FFmpeg, as today.
- **Every call is pinned:** forced demuxer chosen from the sniffed contents, `-protocol_whitelist file`, a decoder
  whitelist, `-threads 2`, a wall-clock limit and an output file size limit (`prlimit --fsize`, since `-fs` is
  ignored with `+faststart`). Each program runs in its own process group with a scrubbed environment.
- **Checked before any program runs:** the file's own boxes must not run past its end, and no image may be larger
  than 100 MP. libheif 1.17 decodes the whole image just to report its size, which costs 470 MB for a 144 MP grid.
- **Checked after:** libheif 1.19 and later exit 0 on a damaged file and paint the missing tiles grey, so a
  `Warning:` line from `heif-dec` refuses the file. A truncated WebM converts with exit 0 into a shorter video, so
  FFmpeg's "File ended prematurely" refuses it. A converted video must be H.264, `yuv420p`, with its index first.
- **The output matches PHP:** the ICC profile is stripped, sizes follow PHP's rules, and Go writes the JPEG with
  `image/jpeg` at quality 85, whose tables are Imagick's (phase 6). The spike's own defaults (keep the
  profile, other sizes, quality about 94) are not used. Like PHP, transparent areas come out black.
- **These PHP bugs were fixed in PHP before phase 6** (ground rule 2; register D29, on the branch
  `fix/media-before-go-port`). PHP now runs the spike's whole video command, the same arguments Go runs, so both
  apps write the same video bytes on one FFmpeg build:
  - Videos kept their location metadata in the MP4. Photos lose it. No metadata tag or chapter of the source is copied now.
  - A rotated phone video came out 1080x1920, past the 1080 px limit, because the limit was computed before the
    rotation was applied. The limit now applies to the displayed size, so a portrait phone video is 608x1080.
  - HDR video (iPhones record it by default) came out as 10-bit H.264, which browsers do not play. Output is now
    always 8-bit limited-range `yuv420p` (FFmpeg 8 keeps a full-range source full range unless the scale pins it),
    and HDR is tone-mapped to BT.709 where FFmpeg has `zscale` (Ubuntu 24.04's package does in a container; to be
    confirmed on the server, below). The video is scaled to its output size before the tone mapping, to keep the
    float work small on one vCPU; the spike checked the other order, on synthetic HLG footage only.
  - Odd frame sizes such as 641x361 failed, and so did a MOV whose first audio track is Apple's `apac` format.
    Sizes are now always even, and only an audio track in a codec FFmpeg may decode is kept.
  - A HEIC holding several images converted one that is not the primary (the last). The primary is now read.
- **Checked on the server (2026-12-17):** Ubuntu 24.04, with `libheif-plugin-libde265` installed and now marked
  manual. Still to check there before cutover (phase 6 owner actions O1 and O2): `zscale` in the server's FFmpeg,
  AVIF decoding, and real iPhone photos and HDR videos converted on the server itself. Ubuntu's FFmpeg gets no
  security updates on 24.04 or 26.04 (it is in `universe`), which the pinning above limits but does not remove.
- The work folder needs room for the uncompressed PNG: about 36 MB for a 12 MP photo and 146 MB for 48 MP.

### HTML sanitizer and text extraction: direct port, no HTML parser

Output is byte-identical to PHP over 890,000 generated cases, with the standard library only.

- The goldens come from one pinned PHP version, 8.5 (production's), because PHP 8.6 changes `trim()`. The generator
  refuses any other, and a test checks the version each golden records. They are kept in the repository as
  fixed test data after cutover.
- No meaningful mutation of the port may survive the goldens.
- The check that parses the output the way a browser does needs `golang.org/x/net/html`. It lives in its own nested
  module, so the app's `go.mod` never lists it.
- The spike found stored XSS in the PHP text extractor. Fixed in PHP first
  ([PR 49](https://github.com/diegovogel/klog/pull/49)).

### Parity harness: one app instance per test, in parallel

Each test gets its own temporary folder, a copy of a migrated database and its own mail sink.

- A server counts as ready only when its own process reports its port, so a test can never talk to another test's
  server.
- No shared `Reset()`. Swapping the database file under a running server works only for PHP.
- Concurrency tests stay native. PHP's development server returns "database is locked" under parallel requests.
- The harness refuses routes and commands that run Composer or npm or write into the checkout, and fails on any
  setting in `.env` that it does not pin.
- Because fixtures are written into a running server's database, the Go app does not cache database rows in memory
  between requests, and rate limits and emailed codes live in SQLite.

### Found in PHP, copied as it is

Not worth a PHP fix now. Each is a candidate for after cutover.

- "Memory saved." and "Memory deleted." are flashed but never shown on the feed.
- Text typed without JavaScript loses everything after a bare `<` (`I <3 you` becomes `I `).
- An unclosed link in hand-written memory HTML runs on into the rest of the page.
- `&` in a link's address is encoded twice.
- An authenticator code can be used twice within its 90 seconds.
- There is no Content-Security-Policy header. The inline `onclick` handlers have to move first.
- Transparent areas of HEIC and AVIF photos turn black.
- A memory with no date (only a hand edit or an old row can have one) makes the feed a 500, and `memory:delete`
  deletes it and then fails on its output line (register D63).
- A web clipping's address goes into its link as it is stored, so a hand-edited or imported `javascript:` address
  stays clickable (register D64).
- `memory:delete --before=2024`, or any other value SQLite reads as a number, deletes nothing: the date column
  compares a number-like value as a number (register D65).
- A feed page number from 922337203685477582 up is a 500 when any memory exists (register D66).

### Found in PHP, fixed there first

- Stored XSS in the clipping text extractor: [PR 49](https://github.com/diegovogel/klog/pull/49).
- Chunked uploads trusted the type the browser claimed, and FFmpeg and ImageMagick picked a decoder from the
  contents, so a playlist named `.mov` could make FFmpeg read another upload:
  [PR 52](https://github.com/diegovogel/klog/pull/52).
- The clipping content fetch and the screenshot browser reached internal addresses, the address check missed
  several non-public ranges, and pinning tried only one address:
  [PR 53](https://github.com/diegovogel/klog/pull/53).
- Old input that is an array where a page prints a text field (`email[]=a` on the login form, `name[]=a` on the
  invite form) made the next page a 500: fixed for login in phase 3, for the invite page in phase 4 (register
  D45), for the memory form in phase 5 (D59) and for the settings forms before phase 9.
- The media bugs found by the spike, plus media served as `public`, unbounded chunk bytes, an upload attachable to
  several memories, a signed chunk index, and a newline in an original filename: fixed before phase 6 on the
  branch `fix/media-before-go-port` (register D2, D6, D9, D29, D74 and D76).
- The clipping bugs: no size limit on a fetched page or a screenshot, an extractor that gave up on very large
  pages, a URL check that could be led to an internal address, URLs with non-ASCII characters never captured, a
  failed screenshot write that still made its row, and `--force` deleting a screenshot before its replacement
  existed: fixed before phase 8 on the branch `fix/clipping-limits` (register D4, D39, D41, D84 to D87 and D89).
- The settings and account bugs: authenticator setup that did not ask for the password, database errors shown as
  role refusals, array passwords that were a 500, recovery codes never shown when two-factor was turned on, a
  password reset that left the invite pending, invite resends checked outside their transaction, a session id kept
  across a password change, error mail to a user no longer eligible, and a challenge page that failed with the mail
  server: fixed before phase 9 on the branch `fix/settings-before-go-port` (register D5, D44, D45, D48, D97 to D101
  and D103).
- Still to fix before their phase: the rows of the architecture's defects register marked "Fix in PHP".
