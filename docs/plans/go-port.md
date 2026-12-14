# Plain Go Port Plan

Status: approved 2026-12-14. Work in progress, phase by phase.

Companion document: [go-port-manual-qa.md](go-port-manual-qa.md), the manual test procedure for the finished port.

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
   schedule stay. Nothing is designed yet. Diego reviews this section of the settings page when it is built
   (phase 8).
3. **No separate queue worker or cron entry.** The binary runs the job worker and the scheduler itself.
4. **ImageMagick is no longer required** if the HEIC spike succeeds.
5. **Artisan commands become subcommands** of the binary (`klog user create`, `klog search reindex`, and so on).
6. **No Vite, npm or Node.** See "Frontend assets".
7. **New data layout and config names**, reached through the importer.
8. **One sign-in after cutover** for every user and device.
9. **`media:migrate-to-private` is not ported.** It is a finished one-off.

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
  media, several authors), built on the same fixture builders the tests use and a fixed random seed. It is what an
  agent environment or a local setup runs to get a database with realistic volume.

Likely dependencies, each decided by a spike in phase 0: a SQLite driver with FTS5, `golang.org/x/crypto` (bcrypt),
`golang.org/x/net/html` (the sanitizer and content extraction need an HTML parser), possibly `golang.org/x/image`,
a Chromium driver and a QR encoder.

## Hosting

Same server as today. Forge keeps what it already does well: the nginx site, TLS and a daemon entry that keeps the
binary running. nginx proxies to the binary on a local port.

How the binary gets there is decided in phase 11, simplest option first: build on the server in the deploy script,
the way `composer install` runs today. If the server is too small to compile comfortably, CI builds the binary and
the deploy script downloads it.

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
| 5 | Memories: feed, create (including the no-JS form), delete, tags, children, sanitizer, memory card | |
| 6 | Media: storage, serving, chunked uploads, cleanup, job worker, conversion, processing states | Real-file conversion tests pass |
| 7 | Search: indexer, service, filters, reindex | Result lists match PHP for the fixed queries |
| 8 | Web clippings: URL check and host validation, content fetch, screenshots | |
| 9 | Settings and admin: account, password, other devices, 2FA settings, app settings, user management | Diego has reviewed the screenshots settings section |
| 10 | Operations: error mail and maintainer resolution, scheduler, demo mode, demo reset, `klog seed` | |
| 11 | Hardening: coverage, fuzzing, mutation testing, importer tests complete, page comparison, browser tests, security review, Codex review | All gates green, allowlists reviewed |
| 12 | Rehearsal and cutover | See below |

## Cutover

1. Import a copy of production data locally and complete the manual procedure on it.
2. Switch the demo site to the Go binary and let it run for at least two weeks.
3. Back up production. Stop the PHP app, run the importer, read its report, start the Go binary. Downtime is fine.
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

Nothing is open at the moment.

## Spike results

Filled in when phase 0 finishes.
