# Klog Go port: architecture

Status: final working reference for implementing agents. It decides; it does not offer options. Where it says
"PHP", it means the Laravel app on `main` (after PRs 49 to 53). Where it cites a file, that file drove the
decision. The plan `docs/plans/go-port.md` and its "Spike results" are binding and win over anything here.

Base: the security proposal (best overall standing), reshaped to the minimal proposal's flat layout, with the
judges' grafts applied and their reported flaws fixed. Section 0 lists PHP behavior that needs a decision before it
is ported.

Reading order for an agent starting a phase: section 18 (conventions), then the sections its phase touches.

---

## 0. PHP defects register

Ground rule: PHP is the reference. A defect is either copied, or fixed in PHP first (with a PHP test, deployed) and
then ported. "If declined" says what Go does when the owner says no. Rows marked "plan" are already decided by
the plan's "Found in PHP, copied as it is".

| # | Behavior in PHP | Evidence | Decision | Before phase | If declined |
|---|---|---|---|---|---|
| D1 | Clipping extractor kept attributes on entity-encoded tags (stored XSS) | `WebClippingContentService.php`, PR 49 | Fixed in PHP (PR 49). Goldens come from the fixed PHP | done | n/a |
| D2 | Media served with `Cache-Control: public` (`response()->file()` builds a public `BinaryFileResponse`) | `MediaController.php` | Fix in PHP: send `private` | 6 | Copy `public` |
| D3 | Security proposal F3 ("log out other devices keeps remember-me alive") | `vendor/.../SessionGuard.php` `userFromRecaller`, `logoutOtherDevices` | **Not a defect.** Laravel's recaller cookie carries a hash of the password hash, and `logoutOtherDevices` rehashes the password, so every other device's remember cookie stops matching. Go reproduces this (section 5) | n/a | n/a |
| D4 | Content fetch reached private, loopback and link-local hosts, and reads unbounded bodies | `WebClippingContentService.php` | Host check: fixed in PHP (PR 53, `PublicHttpClient`). Body cap: fix in PHP, 5 MiB. Go uses `netguard` | 8 | Go still caps; allowlist row in parity |
| D5 | Authenticator setup and confirm do not require the password step | `TwoFactorSettingsController.php` (`showAuthenticatorSetup`, `confirmAuthenticator`) | Fix in PHP: `enable` stores a setup-authorized time in the session; setup and confirm require it within 10 minutes | 9 | Copy |
| D6 | Chunk bytes are not bounded by `total_size` | `StoreChunkRequest.php` | Fix in PHP: in `UploadController::chunk`, after the 409 check, reject a chunk that would push stored bytes past `total_size` (422 on `chunk`) | 6 | Go still enforces; allowlist row |
| D7 | `user:reset-password` changes the password without bumping the session epoch or cycling `remember_token` | `ResetPasswordCommand.php` | Fix in PHP: same revocation as the web password change | 4 | Copy |
| D8 | Unnamed `throttle:N,1` routes share one counter per user (`sha1(user id)`) | Laravel `ThrottleRequests::resolveRequestSignature` | Copy (never weaker than separate buckets) | n/a | n/a |
| D9 | One completed upload can be attached to many memories; a `DELETE /uploads/{id}` after attach deletes the attached media file; the 03:00 cleanup deletes old completed sessions' rows but never their files | `MediaStorageService::attachUploadSessions`, `UploadController::cancel`, `routes/console.php` lines 53 to 56 | Fix in PHP: attaching deletes the `upload_sessions` row in the same transaction, so a second attach or a cancel is 404; the 03:00 cleanup also deletes the assembled file of each completed session it removes (with this fix, none of them was ever attached) | 6 | Copy all three (cleanup deletes rows only) |
| D10 | `POST /memories` is not a transaction: a bad upload id gives 404 after the memory row exists, and that memory is never indexed | `routes/web.php` lines 121 to 164 | Fix in PHP: wrap in `DB::transaction`. Go creates the memory in one write transaction | 5 | Go keeps the transaction; allowlist row; test counts memories after the 404 |
| D11 | "Memory saved." and "Memory deleted." are flashed but never shown | `routes/web.php`, `memory-feed.blade.php` | Copy (plan). Test that the flash is consumed by the next request without appearing | n/a | n/a |
| D12 | Sanitizer double-encodes `&` in `href`; text after a bare `<` is lost without JS; an unclosed link runs on | HTML spike | Copy (plan) | n/a | n/a |
| D13 | Authenticator code reusable within its 90 s window | google2fa `verifyKey(..., 1)` | Copy (plan) | n/a | n/a |
| D14 | Screenshot browser reached private network addresses | Chromium spike | Fixed in PHP (PR 53, `ScreenshotProxy`). Go ports the proxy (9.7) | done | n/a |
| D15 | No CSP header | `SecurityHeaders.php` | Copy (plan) | n/a | n/a |
| D16 | Every `GET /two-factor/challenge` mails a new code, unthrottled | `TwoFactorChallengeController::show` | Copy; candidate after cutover | n/a | n/a |
| D17 | Limiter keys hold the full IPv6 address, so a /64 rotates freely | Laravel `RateLimiter`, `AppServiceProvider` | Copy; candidate after cutover | n/a | n/a |
| D18 | Login throttle checks, then verifies, then hits: parallel requests exceed 5 attempts | `Requests/Auth/LoginRequest.php` | Go reserves the attempt atomically before bcrypt. Same end state, stricter under parallelism. Parity asserts the invariant only | n/a | n/a |
| D19 | Recovery code verified, then removed: two parallel requests can both spend one code | `TwoFactorService.php` | Go finds the matching hash first, then removes exactly that hash inside one write transaction and fails if it is already gone (4.4) | n/a | n/a |
| D20 | `lockForUpdate` is a no-op on SQLite; concurrent last-admin changes give the loser a 500 | `UserManagementController.php` | Go serializes on the single writer. Parity asserts "one admin remains", never the loser's status | n/a | n/a |
| D21 | Restoring a trashed `Tag` (from `new_tags` on `POST /memories`, through `Tag::findOrCreateByName`) does not reindex the other memories pivoted to it | `Tag.php` lines 35 to 51, no observer on `Tag` | Go restores exactly as PHP (lookup by slug including trashed rows, restore) and also reindexes the tag's other live memories in the same transaction, so the index invariant of 4.5 holds. Visible only when those memories were reindexed while the tag was trashed, and no route trashes a tag (only hand edits do). Allowlist row. No Go code path soft-deletes a tag; one added later reindexes the affected memories | n/a | n/a |
| D22 | `back()` trusts any `Referer` host; Symfony also accepts `X-HTTP-Method-Override` and `_method` in the query string | `UrlGenerator::previous`, `Request::getMethod` | Go: `Referer` only when same origin; `_method` only from the form body. Allowlist rows (invisible to browsers) | n/a | n/a |
| D23 | Laravel's `Hash::check` throws on `$2a$` hashes (500) | parity spike F2 | Go writes `$2y$` only | n/a | n/a |
| D24 | Demo reset failure leaves the site in maintenance mode | `DemoReset.php` | Copy (the next successful reset clears it) | n/a | n/a |
| D25 | `HostValidator` accepted CGNAT (`100.64.0.0/10`, also Tailscale's range), multicast (`224.0.0.0/4`, `ff00::/8`), benchmarking (`198.18.0.0/15`), the documentation ranges and NAT64 (`64:ff9b::/96`, which can embed `127.0.0.1`) as public | `HostValidator.php` before PR 53 | Fixed in PHP (PR 53): one list, `HostValidator::NON_PUBLIC_SUBNETS`. `netguard` uses the same list; `hostvalidator_ips.json` is generated from PHP and checked in both directions | done | n/a |
| D26 | Stored memory and clipping content is printed raw (`{!! !!}`) whatever it contains | `memory-card.blade.php` lines 11 and 40 | Go prints content that passes the stored-content check (3.3) byte for byte and escapes the rest, logging the row at warn. Everything the app writes passes (fuzz property), so only hand-edited or legacy rows differ; the importer report lists them before cutover. Allowlist row | n/a | n/a |
| D27 | Tag names that transliterate to nothing (`日本` and `東京` both give `""`) all get the slug `""`, so every such name after the first resolves to the first tag | `Tag.php` lines 30 and 38, `Str::slug` | Copy (the `slugs.json` golden pins it); candidate after cutover | n/a | n/a |
| D28 | Chunked uploads stored the client's MIME type; FFmpeg and Imagick chose a decoder from the contents | `UploadController.php`, `MediaOptimizationService.php` before PR 52 | Fixed in PHP (PR 52): `MimeType::resolve` sniffs the assembled file, decoders are pinned. Go sniffs and pins the same way (9.3, 9.5) | done | n/a |
| D29 | Video conversion keeps location metadata, ignores rotation when applying the 1080 px limit, outputs 10-bit H.264 for HDR, fails on odd sizes and on an `apac` first audio track; multi-image HEIC converts a non-primary image | ffmpeg-media spike, `MediaOptimizationService.php` | Fix in PHP, one row each in the PHP tests | 6 | Copy |
| D30 | The authenticator setup page may print text or fail instead of showing a QR code; no test covers it | `AuthenticatorService::generateQrCodeSvg`, laravel-compat spike (source reading only) | Check on a PHP install with the add-on. If broken, fix in PHP with a test | 9 | Go still shows a scannable code; allowlist row |

Allowlist rows live in `go/parity/allowlist.tsv`, one per difference, each citing its D-number or planned-difference
number.

---

## 1. Package layout

```
go/
  go.mod              module github.com/diegovogel/klog; go 1.27; toolchain pinned (section 16)
  go.sum
  vendor/             committed output of `go mod vendor`
  cmd/klog/main.go    os.Exit(cli.Main(context.Background(), os.Args[1:], cli.StdIO()))
  internal/
    config/  secret/  sqlite/  store/  sanitize/  validate/  netguard/  proc/  demo/
    session/  auth/  mail/  media/  memories/  clippings/  jobs/  app/  web/  seed/
    importer/  cli/
    testkit/  storetest/  archtest/        test support only
  parity/             black-box suite and harness (from the parity spike); imports nothing from internal/
  testdata/golden/    JSON written by tools/golden from PHP; each file has a meta block (section 13)
  tools/
    golden/           PHP scripts that write the goldens (run against the PHP checkout, never by go test)
    syncassets/       copies ../resources/{css,js} and ../public files into internal/web, and
                      ../database/seeders/demo-assets into internal/seed/demo-assets (until cutover;
                      //go:embed cannot reach outside its package directory)
    htmloracle/       nested module: HTML5-oracle check on sanitizer and extractor output (golang.org/x/net/html)
    moderncdb/        nested module: runs storetest against modernc.org/sqlite (fallback driver check)
  deploy/
    nginx-klog.conf   reviewed artifact (section 2.7)
    klog.env.example
  testmap.tsv
```

All application packages sit one level under `internal/`. Twenty-one production packages, three test-support
packages.

| Package | Owns | Must not import (internal) |
|---|---|---|
| `config` | Reading `KLOG_*` from the environment and an explicit env file, validation, the `Config` struct | anything except `secret` |
| `secret` | `secret.Value` (redacting string type), AES-256-GCM `k1:` box with HKDF subkeys and row-bound AAD, HMAC helpers, random tokens, digits and UUIDs from an `io.Reader` | everything |
| `sqlite` | The only driver-specific code: DSN, FTS5 registration, write connection and read pool, error mapping (`IsUnique`, `IsBusy`) | everything |
| `store` | Schema files, migrations, every SQL statement, row structs, enums, transactions, the `kv` table and the rate limiter, `CheckSearchIndex` | everything except `sqlite`, `sanitize` |
| `sanitize` | Ports of `strip_tags`, `html_entity_decode`, `htmlspecialchars`, PHP `trim`/`mb_strtolower`; `HtmlSanitizer`, the clipping extractor, `SearchIndexer::extractText`; the `sanitize.HTML` type and the stored-content check | everything |
| `validate` | Ordered error lists with named bags, Laravel's English messages, `TrimStrings` and `ConvertEmptyStringsToNull`, rule helpers | everything |
| `netguard` | Public-address policy, pinned dialer, redirect-following client, the URL probe | everything |
| `proc` | The only user of `os/exec`: runner, process groups (killed as a group), scrubbed environment, timeouts, output caps, the heavy-program gate (`flock` on `data/heavy.lock`, shared with CLI runs), the startup scan for leftover children | everything |
| `demo` | `demo.Policy`, the one place that knows whether demo mode is on | everything except `config` |
| `session` | Session rows, the cookie, flash and old input, error bags, intended and previous URL, CSRF token, id rotation, commit before the first byte | everything except `store`, `secret`, `validate` |
| `auth` | Passwords, login and its throttle, remember cookie, the session epoch (`Revoke`, `Stale`), email codes, TOTP and the QR matrix, recovery codes, remembered devices, invites, roles and deactivation with the last-admin guard | `web`, `cli`, `app`, `seed`, `importer`, `media`, `memories`, `clippings`, `jobs` |
| `mail` | `mail.Sender`, SMTP and log senders, header safety, the three message templates, the error-mail `slog.Handler` and maintainer resolution | everything except `store`, `secret` |
| `media` | MIME table and sniffing, upload sessions and chunk assembly, file moves through the data root (`os.Root`, 9.2), storing files, the ffmpeg conversion job, upload cleanup | `web`, `cli`, `app`, `auth`, `memories`, `clippings`, `seed`, `importer` |
| `memories` | Create and delete memories with media, clippings, tags and children; tag slugs (`Str::slug` port) and find-or-restore of tags and children; card loading; feed; search (MATCH builder and filters) | `web`, `cli`, `app`, `auth`, `seed`, `importer` |
| `clippings` | Content fetch through `netguard`, the Chromium pipe client, screenshot capture and the Chromium check | `web`, `cli`, `app`, `auth`, `memories`, `seed`, `importer` |
| `jobs` | The jobs table worker, the scheduler loop, the cron parser | everything except `store` |
| `app` | Composition root: `app.App` builds every service from `config`, owns the clock, random source, logger, maintenance flag, data-folder lock and the task table | `web`, `cli`, `importer`, `testkit` |
| `web` | Route table, pipeline, request parsing and forms, handlers, templates, view models, pagination, dates, assets and public files (embedded), error pages, client IP | `cli`, `importer`, `seed` |
| `seed` | Fixture builders (used by tests, `klog seed` and the demo seeder), dev seeder, demo seeder and its embedded assets, the demo data wipe | `web`, `cli`, `importer`, `app` |
| `importer` | `klog import-laravel`, Laravel decryption, the import report. Deletable after cutover | `web`, `cli`, `seed`, `app` |
| `cli` | Subcommands, flags, prompts, exit codes, terminal echo off for password prompts (ioctls in `term_linux.go` and `term_darwin.go`) | (top of the tree) |
| `testkit` | In-process app and client, fake clock, mail recorder, scripted runner, resolver and browser, fixture wrappers, log secret scan. Imported only by `_test.go` files | `cli`, `importer` |
| `storetest` | Store conformance tests as a normal package (`storetest.Run(t, driver)`), so the modernc nested module can run them | `web`, `cli` |
| `archtest` | `_test.go` files only: import rules, API confinement, SQL and route rules, `testmap.tsv` completeness, all with `go/parser` | n/a |

Naming rules: package names are one lowercase noun; no `util`, `common`, `helpers`, `models`, `services`, `base`,
`core`. A file is named for the one thing in it (`store/invites.go`, `web/settings_users.go`). Exported names do
not repeat the package (`auth.Service`, `store.User`). Sentinel errors are `ErrX` in the package that returns them.
Interfaces exist only where a test substitutes the implementation: `mail.Sender`, `proc.Runner`,
`netguard.Resolver`, `clippings.Browser`. Every other seam is a struct field (`Now func() time.Time`,
`Rand io.Reader`).

---

## 2. HTTP layer

### 2.1 Route table

One literal slice in `web/routes.go`. A row is data; the pipeline is built from it once at startup.

```go
type Access uint8 // zero value is invalid on purpose
const (
    Static Access = iota + 1 // no session, no cookies, no CSRF: assets, public files, /up
    Public                   // session started, user optional: manifest, offline
    Guest                    // signed-in users are redirected to "/"
    Auth                     // signed in, active, epoch ok; before 2FA (logout, challenge, resend)
    Member                   // Auth + two-factor satisfied
    Admin                    // Member + role admin
)

type Route struct {
    Name    string      // Laravel route name; "" where PHP has none
    Method  string      // GET, POST, PATCH, DELETE
    Pattern string      // ServeMux pattern without the method, e.g. "/uploads/{uploadSession}/chunk"
    Access  Access
    Limit   Limit       // NoLimit, Unnamed(n), DemoWrites, DemoChunks
    Demo    DemoRule    // zero invalid on unsafe methods: DemoAllow or DemoBlock
    Body    Body        // NoBody, FormBody, JSONOrForm, Multipart(spec); zero invalid on unsafe methods
    Bind    Binding     // NoBind, BindMemory, BindUser, BindUpload
    PHP     string      // source, e.g. "app/Http/Controllers/UploadController.php@chunk"
    Handle  HandlerFunc
}

type HandlerFunc func(w http.ResponseWriter, rq *Request) error
```

Startup panics (so every test fails too) when: `Access` is zero; an unsafe method has a zero `Body` or `Demo`;
a name is duplicated; an unsafe row under `/settings/` is not `DemoBlock`; two rows share method and pattern.

The 41 routes of `routes/web.php`, in file order. `F` = form body, `JF` = JSON or form, `M` = multipart. All
handlers are methods in `web`; their files are listed below the table.

| # | Method and pattern | Name | Access | Limit | Demo | Body | Bind | Handler | PHP source |
|---|---|---|---|---|---|---|---|---|---|
| 1 | GET /manifest.webmanifest | pwa.manifest | Public | | | | | `manifest` | `routes/web.php` closure |
| 2 | GET /offline | offline | Public | | | | | `offline` | `routes/web.php` closure, `offline.blade.php` |
| 3 | GET /login | login | Guest | | | | | `showLogin` | `Auth/LoginController@showLoginForm` |
| 4 | POST /login | | Guest | | Allow | F | | `login` | `LoginController@login`, `Requests/Auth/LoginRequest.php` |
| 5 | POST /demo/login | demo.login | Guest | Unnamed(10) | Allow | F | | `demoLogin` | `Auth/DemoLoginController@store` |
| 6 | GET /invites/{token} | invites.show | Guest | | | | | `showInvite` | `Auth/InviteController@show` |
| 7 | POST /invites/{token} | invites.accept | Guest | | Allow | F | | `acceptInvite` | `InviteController@accept`, `AcceptInviteRequest.php` |
| 8 | POST /logout | logout | Auth | | Allow | F | | `logout` | `LoginController@logout` |
| 9 | GET /two-factor/challenge | two-factor.challenge | Auth | | | | | `showChallenge` | `Auth/TwoFactorChallengeController@show` |
| 10 | POST /two-factor/challenge | two-factor.verify | Auth | | Allow | F | | `verifyChallenge` | `@verify`, `TwoFactorChallengeRequest.php` |
| 11 | POST /two-factor/resend | two-factor.resend | Auth | Unnamed(5) | Allow | F | | `resendCode` | `@resend` |
| 12 | GET /media/{filename} | media.show | Member | | | | | `showMedia` | `MediaController@show` |
| 13 | GET /url-check | url-check | Member | Unnamed(30) | | | | `checkURL` | `UrlCheckController@check`, `CheckUrlRequest.php` |
| 14 | POST /uploads/init | uploads.init | Member | DemoWrites | Allow | JF | | `initUpload` | `UploadController@init`, `InitUploadRequest.php` |
| 15 | POST /uploads/{uploadSession}/chunk | uploads.chunk | Member | DemoChunks | Allow | M(chunk) | BindUpload | `storeChunk` | `UploadController@chunk`, `StoreChunkRequest.php` |
| 16 | DELETE /uploads/{uploadSession} | uploads.cancel | Member | DemoWrites | Allow | F | BindUpload | `cancelUpload` | `UploadController@cancel`, `CancelUploadRequest.php` |
| 17 | GET /{$} | | Member | | | | | `feed` | `routes/web.php` closure, `memory-feed.blade.php` |
| 18 | GET /search | search | Member | | | | | `search` | `SearchController@index`, `SearchRequest.php` |
| 19 | GET /memories/create | memories.create | Member | | | | | `createMemory` | `routes/web.php` closure |
| 20 | POST /memories | memories.store | Member | DemoWrites | Allow | M(memory) | | `storeMemory` | `routes/web.php` closure, `StoreMemoryRequest.php` |
| 21 | DELETE /memories/{memory} | memories.destroy | Member | DemoWrites | Allow | F | BindMemory | `destroyMemory` | `routes/web.php` closure |
| 22 | GET /settings | settings | Member | | | | | `showSettings` | `SettingsController@show` |
| 23 | GET /settings/two-factor/authenticator/setup | two-factor.authenticator.setup | Member | | | | | `showAuthenticatorSetup` | `TwoFactorSettingsController@showAuthenticatorSetup` |
| 24 | PATCH /settings/account | settings.account.update | Member | | Block | F | | `updateAccount` | `AccountSettingsController@update`, `UpdateAccountRequest.php` |
| 25 | PATCH /settings/password | settings.password.update | Member | | Block | F | | `updatePassword` | `@updatePassword`, `UpdatePasswordRequest.php` |
| 26 | POST /settings/log-out-other-devices | settings.log-out-other-devices | Member | | Block | F | | `logOutOtherDevices` | `@logOutOtherDevices`, `LogOutOtherDevicesRequest.php` |
| 27 | POST /settings/two-factor/enable | two-factor.enable | Member | | Block | F | | `enableTwoFactor` | `TwoFactorSettingsController@enable` (inline rules) |
| 28 | POST /settings/two-factor/disable | two-factor.disable | Member | | Block | F | | `disableTwoFactor` | `@disable` (inline rules) |
| 29 | POST /settings/two-factor/recovery-codes | two-factor.recovery-codes | Member | | Block | F | | `regenerateRecoveryCodes` | `@regenerateRecoveryCodes` (inline rules) |
| 30 | POST /settings/two-factor/authenticator/confirm | two-factor.authenticator.confirm | Member | | Block | F | | `confirmAuthenticator` | `@confirmAuthenticator` (inline rules) |
| 31 | GET /settings/screenshots/status | settings.screenshots.status | Admin | | | | | `screenshotStatus` | `ScreenshotSettingsController@status` |
| 32 | PATCH /settings/maintainer-email | settings.maintainer-email.update | Admin | | Block | F | | `updateMaintainerEmail` | `AppSettingsController@updateMaintainerEmail`, `UpdateMaintainerEmailRequest.php` |
| 33 | PATCH /settings/two-factor-expiration | settings.two-factor-expiration.update | Admin | | Block | F | | `updateTwoFactorExpiration` | `@updateTwoFactorExpiration`, `UpdateTwoFactorExpirationRequest.php` |
| 34 | PATCH /settings/screenshots | settings.screenshots.update | Admin | | Block | F | | `updateScreenshotFlag` | `ScreenshotSettingsController@updateFlag` |
| 35 | POST /settings/screenshots/install | settings.screenshots.install | Admin | | Block | F | | `startChromiumCheck` | `@install` (planned difference 2: starts the Chromium check) |
| 36 | POST /settings/screenshots/uninstall | settings.screenshots.uninstall | Admin | | Block | F | | not registered: 404 (planned difference 2) | `@uninstall` |
| 37 | POST /settings/users/invite | settings.users.invite | Admin | | Block | F | | `inviteUser` | `UserManagementController@invite`, `InviteUserRequest.php` |
| 38 | POST /settings/users/{user}/resend-invite | settings.users.resend-invite | Admin | | Block | F | BindUser | `resendInvite` | `@resendInvite` |
| 39 | PATCH /settings/users/{user}/role | settings.users.role.update | Admin | | Block | F | BindUser | `updateRole` | `@updateRole`, `UpdateUserRoleRequest.php` |
| 40 | POST /settings/users/{user}/deactivate | settings.users.deactivate | Admin | | Block | F | BindUser | `deactivateUser` | `@deactivate` |
| 41 | POST /settings/users/{user}/reactivate | settings.users.reactivate | Admin | | Block | F | BindUser | `reactivateUser` | `@reactivate` |

Handler files: `web/pwa.go` (1, 2), `web/auth_login.go` (3, 4, 5, 8), `web/auth_invite.go` (6, 7),
`web/auth_challenge.go` (9 to 11), `web/media.go` (12), `web/urlcheck.go` (13), `web/uploads.go` (14 to 16),
`web/memories.go` (17, 19 to 21), `web/search.go` (18), `web/settings.go` (22), `web/settings_account.go` (24 to
26), `web/settings_twofactor.go` (23, 27 to 30), `web/settings_app.go` (31 to 35), `web/settings_users.go` (37 to
41).

Row 34 keeps both branches of `ScreenshotSettingsController::updateFlag` (lines 16 to 40), with the install
replaced by the Chromium check (planned difference 2): save the flag; if it was turned on, the last Chromium check
has not passed and the status slot can be reserved (8.1), enqueue `chromium_check` and flash the "enabled, checking
Chromium" text; otherwise flash `Screenshots enabled.` or `Screenshots disabled.` as PHP. PHP's sync-queue
exception does not apply (Go always has a worker). The text of the check flash is part of the screenshots section
Diego reviews in phase 9 (section 19); until then it is "Screenshots enabled. Checking Chromium now."

Rows that are not in `routes/web.php`:

| Pattern | Access | PHP source | Notes |
|---|---|---|---|
| GET /assets/{version}/{path...} | Static | `bootstrap/app.php`, `AssetController.php`, `AssetManifest.php` | Section 3.5 |
| GET /up | Static | `bootstrap/app.php` health route | Registered only when `KLOG_HEALTH_CHECK=true`. Answers during maintenance (Laravel's `ApplicationBuilder::withRouting` calls `PreventRequestsDuringMaintenance::except($health)`) |
| GET /sw.js, /robots.txt, /favicon.ico, /favicon.svg, /favicon-96x96.png, /apple-touch-icon.png, /icons/{name} | Static | `public/` (served by nginx before) | Embedded copies. Allowlist row: nginx's headers differed |

`TestRoutes_Golden` renders the table (method, URI, name, effective middleware in Laravel names) to
`web/testdata/routes.golden.tsv` and compares it with `testdata/golden/routes.json`, which `tools/golden` writes from
PHP (`Router::gatherRouteMiddleware` per route, so the order is Laravel's sorted, effective order).

### 2.2 Pipeline

Each row's pipeline (below) is registered as that pattern's handler on one `http.ServeMux`, as a value of the
unexported type `rowHandler`; the synthetic `POST` entries of 2.4 are `rowHandler` values too. `web.Server.ServeHTTP`
does, for every request:

1. Set the four security headers of `SecurityHeaders.php` (so errors and static files carry them) and recover
   panics (500 page, logged at error).
2. Count the request in the in-flight `sync.WaitGroup` that shutdown waits on (8.3).
3. Trim trailing slashes from the path, keeping `/`, on a shallow copy of the request and its URL (`Path` and
   `RawPath`): Laravel matches `rtrim($pathInfo, '/') ?: '/'` (`Routing/Matching/UriValidator.php`), so
   `/settings/` is the settings page and `//` is the feed.
4. Classify with `mux.Handler(r)`. It is a pre-check only: it never fills path wildcards, so its result is never
   used to run a handler. An empty pattern is an unmatched route (2.8). A returned handler that is not a
   `rowHandler` is ServeMux's own 307 redirect, for a non-canonical path (`//settings`, `/media/../settings`) or a
   missing trailing slash before a `{path...}` wildcard (`/assets/abc`); Go answers the app's 404 there, as Laravel
   does (its route regexes match neither form, and nginx passes the raw URI to both apps).
5. Otherwise dispatch with `mux.ServeHTTP(w, r)`, which sets `r.PathValue` and `r.Pattern` and runs the row's
   pipeline. No code maps a pattern string back to a row in order to run it.

There is no catch-all pattern. `TestRoutes_PathValues` requests every wildcard row and asserts that the handler
sees the value. The route matrix (2.9) includes `//settings`, `/media/../settings`, `/settings/`, `/assets/abc`,
`OPTIONS` requests and unknown paths during maintenance, on both targets.

For a matched row, the pipeline is a slice of named steps built at startup from the row (only the steps the row
needs), run in order. The order is Laravel's effective order for that route (`csrf`, `auth`, `throttle`,
`bindings`, `user-active`, `two-factor`, `admin`, `block-in-demo`; on `POST /demo/login` the route's `throttle`
runs before `guest`, as Laravel sorts it). `TestPipeline_Order` compares each row's step names, mapped to Laravel
middleware names, with the golden from 2.1.

| # | Step | Laravel equivalent | What it does |
|---|---|---|---|
| 1 | `maintenance` | `PreventRequestsDuringMaintenance` (except `assets/*` and the health route) | Marker file present: 503 page, `Retry-After: 5`. Skipped for `Static` rows (assets, public files, `/up`). Global in Laravel, so unmatched paths and `OPTIONS` get the 503 too (2.8) |
| 2 | `clientIP` | `trustProxies` | Section 2.6 |
| 3 | `session` | `StartSession`, `ShareErrorsFromSession`, recaller | Load or start the session; remember-cookie login (section 5). Skipped for `Static` |
| 4 | `body` | `TrimStrings`, `ConvertEmptyStringsToNull`, method override | Bounded parse of form and JSON bodies into `Input` (2.4); `_method` dispatch. Multipart: only the CSRF prefix (2.5) |
| 5 | `csrf` | `ValidateCsrfToken` | Unsafe methods: `http.CrossOriginProtection` first, then the token. 419 on failure |
| 6 | `guest` / `auth` | `guest`, `auth` | Guest rows: signed in, 302 to `/`. Others: not signed in, store intended URL (GET, not JSON), 302 `/login`, or 401 JSON |
| 7 | `throttle` | `throttle:*` | Section 11. On `demo.login` this step sits before `guest` |
| 8 | `bindings` | `SubstituteBindings` | Load `{memory}` (soft-deleted is 404), `{user}`, `{uploadSession}`; 404 with Laravel's model message |
| 9 | `user-active` | `EnsureUserActive.php` | `auth.Stale` true: kick (section 5.3) |
| 10 | `two-factor` | `EnsureTwoFactorChallenge.php` | Section 5.4 |
| 11 | `admin` | `RequireAdmin.php` | `abort(403)` |
| 12 | `multipart` | PHP engine upload parsing | Stream the remaining parts to `data/tmp/http/` (2.5) |
| 13 | `block-in-demo` | `BlockInDemo.php` | Redirect back with flash `error` (text copied from `BlockInDemo.php`) |
| 14 | handler | controller, FormRequest | `authorize` (403), then parse and validate (422 or redirect back), then the body |

`multipart` runs after the gates so an unauthenticated, throttled or forbidden client never makes the server spool a
file, while the CSRF decision still happens first (2.5).

### 2.3 What a handler gets

```go
type Request struct {
    HTTP   *http.Request     // named field, not embedded: handlers read input only through In
    Sess   *session.Session  // nil on Static rows
    User   *store.User       // nil on Public and Guest rows
    IP     netip.Addr
    JSON   bool              // port of Request::expectsJson, golden-tested
    In     *Input            // parsed, trimmed input (query for GET, body otherwise)
    Files  []web.File        // spooled multipart files, removed when the request ends
    Memory *store.Memory     // set by BindMemory
    Target *store.User       // set by BindUser
    Upload *store.UploadSession // set by BindUpload
    Now    time.Time         // app clock, read once per request
}
```

Handlers are methods on `*web.Server`, which holds `*app.App` (services as fields), the parsed templates and the
asset version. No context lookups, no container.

### 2.4 Input parsing, `_method`, and validation entry

- One parse step builds `Input` from the query string (GET) or the body. It applies `TrimStrings` (Laravel's
  pattern, which includes Unicode spaces, U+FEFF, U+200B, U+200E) to every string except `password`,
  `password_confirmation` and `current_password`, then `ConvertEmptyStringsToNull`. Golden-tested against PHP.
- `Request.ParseForm` is never used: it reads the body only for POST, PUT and PATCH, so a real `DELETE` carrying
  `_token` in a urlencoded body (Laravel accepts it; Symfony parses form bodies for PUT, PATCH and DELETE) would
  get 419. Urlencoded bodies of every unsafe method are read through the bounded reader (2.5) and parsed with
  `url.ParseQuery`; a test sends a real `DELETE` with the token in the body.
- Array fields accept both `name[]` and `name[N]` keys, in order (`tags[]` from the form, `types[0]=photo` from
  Laravel pagination links). Nested keys deeper than one level are rejected as absent.
- JSON bodies (only `POST /uploads/init`) decode into `map[string]any`; type checks are done by hand so a non-string
  `mime_type` or an array `total_size` gives 422 (`ChunkedUploadTest.php`, "returns validation errors instead of
  crashing").
- `_method`: for every PATCH or DELETE row the router also registers `POST <pattern>`. That entry reads `_method`
  from the form body only (D22), and dispatches to the row with that method, else answers 405 exactly as an
  unmatched method (2.8), with the overridden method in the message (`_method=PUT` gives "The PUT method is not
  supported..."). Real PATCH and DELETE requests match their own rows (the JavaScript sends a real DELETE to cancel
  an upload). The synthetic entries never appear in an `Allow` list.
- Each form has one struct and one parse function in `web/forms_*.go`, for example
  `func parseInitUpload(in *Input, lim media.Limits) (initUploadForm, *validate.Errors)`. The function checks the
  rules in the order PHP declares them, using `validate` helpers for the messages. There is no rule engine and no
  struct tags. `exists`, `unique` and `current_password` are plain store or `auth` calls inside the function.

### 2.5 Body limits and multipart

| Body | Limit |
|---|---|
| Form, any route | 1 MiB, at most 1,000 fields |
| JSON (`uploads.init`) | 64 KiB, one object, no trailing data |
| `uploads.chunk` | `KLOG_UPLOAD_CHUNK_SIZE` + 1 MiB, so a chunk slightly over the limit still reaches validation and gets the 422 `max` message |
| `memories.store` | `KLOG_MAX_REQUEST_SIZE` (default 100 MiB), at most 20 file parts |
| Multipart before the CSRF decision | 64 KiB of non-file parts |
| Query string | 8 KiB |

Over a limit is 413 (Laravel's `PostTooLargeException`). Server: `ReadHeaderTimeout` 10 s, `IdleTimeout` 120 s,
`MaxHeaderBytes` 64 KiB, no global read or write timeout (uploads, media streaming); form routes get a 30 s read
deadline through `http.ResponseController`. Both need the original writer: `http.MaxBytesReader` is given the
`http.ResponseWriter` the server passed in (it type-asserts the server's response to close the connection on
overflow), and every wrapping writer implements `Unwrap() http.ResponseWriter` so `ResponseController` reaches it
(5.2).

Multipart, keeping Laravel's 419-before-anything order without spooling for strangers:

1. `X-CSRF-TOKEN` header present (the chunk upload path, `resources/js/lib/http.js`): decide CSRF from it.
2. Otherwise read parts with `r.MultipartReader()` and buffer non-file parts until `_token` is found. The memory
   form puts `@csrf` first (`memories/create.blade.php`), and browsers send parts in document order. A file part
   before `_token`, or 64 KiB without it, is 419. Allowlist row: PHP would accept `_token` after file parts.
3. After the gates, the `multipart` step streams the rest: file parts into `data/tmp/http/<request id>/` through
   `os.Root`, text parts into `Input`. Never `ParseMultipartForm`, never the system temp folder.

### 2.6 Client IP

nginx is a reverse proxy, so `RemoteAddr` is loopback. `KLOG_TRUSTED_PROXIES` (default `127.0.0.1/32,::1/128`)
applies in every mode. Client IP: if the direct peer is not trusted, it is the peer. Otherwise walk
`X-Forwarded-For` from the right, skipping trusted addresses; the first untrusted address wins; a malformed entry
stops the walk and the last trusted hop is used. `*`, `0.0.0.0/0` and `::/0` refuse to start. The demo behind
Cloudflare adds Cloudflare's ranges to the setting; nginx appends (2.7), so nothing is lost.

### 2.7 nginx (reviewed artifact `go/deploy/nginx-klog.conf`)

```nginx
proxy_set_header Host              $host;                        # CrossOriginProtection compares Origin with Host
proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;   # append, never overwrite
proxy_set_header X-Forwarded-Proto $scheme;
proxy_http_version 1.1;

location / {                 client_max_body_size 2m;   proxy_read_timeout 60s;  proxy_pass http://127.0.0.1:8080; }
location = /memories {       client_max_body_size 101m; proxy_request_buffering off; proxy_read_timeout 300s; proxy_pass http://127.0.0.1:8080; }
location ^~ /uploads/ {      client_max_body_size 3m;   proxy_request_buffering off; proxy_read_timeout 120s; proxy_pass http://127.0.0.1:8080; }
location ^~ /media/ {        proxy_buffering off;       proxy_read_timeout 300s; proxy_pass http://127.0.0.1:8080; }
```

Sizes follow `KLOG_MAX_REQUEST_SIZE` + 1 MiB and `KLOG_UPLOAD_CHUNK_SIZE` + 1 MiB. A change to either setting
updates this file in the same PR. `klog config check` prints the values nginx must use.

### 2.8 Responses

```go
func (s *Server) render(w http.ResponseWriter, rq *Request, status int, page string, data any) error // buffer, then write
func (s *Server) redirect(w http.ResponseWriter, rq *Request, to string) error   // 302, path-only target
func (s *Server) back(w http.ResponseWriter, rq *Request) error                  // same-origin Referer, else previous URL, else "/"
func (s *Server) json(w http.ResponseWriter, status int, v any) error
func (s *Server) fail(w http.ResponseWriter, rq *Request, err error)             // the only error-to-response mapping
```

- Redirect targets are paths (`Location: /settings`); PHP sends absolute URLs from the request host. The parity
  client normalizes both to a path (parity spike F5). `redirect` rejects anything not starting with a single `/`.
- Flash: `rq.Sess.Next()` is written for the next request; `rq.Sess.Flash()` is what the previous request left.
  Lifetime is exactly one request of any kind, as Laravel's `_flash.new` and `_flash.old`.
- Errors and old input: `fail` on `*validate.Errors` flashes the error bag and the input minus `password`,
  `password_confirmation`, `current_password`, `_token`, `_method` (Laravel's `dontFlash`), then `back`. For JSON it
  answers 422 `{"message": <first message> + " (and N more error(s))", "errors": {field: [messages]}}`, keys in
  rule order (`media-upload.js` `extractErrorMessage` shows the first).
- Bags: `default`, `account`, `password`, `logout_others`, `invite` (`$errorBag` in `Requests/Settings/*.php`).
  Controller-added errors `invite`, `role`, `deactivate`, `screenshots`, `code`, `method`, `password` go to
  `default`, as PHP does.

| Error | HTML | JSON |
|---|---|---|
| `*validate.Errors` | flash, 302 back | 422 as above |
| not signed in | 302 `/login` | 401 `{"message":"Unauthenticated."}` |
| `abort(403)` (`RequireAdmin.php`) | 403 page | 403 `{"message":""}` |
| FormRequest `authorize` false (chunk, cancel) | 403 page | 403 `{"message":"This action is unauthorized."}` |
| binding miss, `firstOrFail` | 404 page | 404 with PHP's model message (golden) |
| unmatched path | 404 page | 404 `{"message":"The route <path> could not be found."}` |
| path matched, method not | 405 page, `Allow` | 405 `{"message":"The <METHOD> method is not supported for route <path>. Supported methods: <list>."}`, `Allow` |
| `OPTIONS` on a matched path | 200, empty body, `Allow` (comma list without spaces), no session | same |
| CSRF | 419 page "Page Expired" | 419 `{"message":"CSRF token mismatch."}` |
| body too large | 413 page | 413 |
| throttled | 429 page, `Retry-After`, `X-RateLimit-Limit`, `X-RateLimit-Remaining: 0`, `X-RateLimit-Reset` | 429 `{"message":"Too Many Attempts."}` with the same headers |
| conflict (chunk on a completed session) | n/a | 409 `{"error":"Upload already complete."}` |
| anything else | logged at error, 500 page | 500 `{"message":"Server Error"}` |

- Unmatched requests follow `Routing/AbstractRouteCollection.php` (`handleMatchedRoute`, `checkForAlternateVerbs`,
  `getRouteForMethods`), after the maintenance check (global in Laravel). The method list is computed from the
  route table, never from ServeMux's `Allow` header (which would list the synthetic `POST` entries, in alphabetical
  order): probe `mux.Handler` with a copy of the request per verb of `Router::$verbs` order (`GET`, `HEAD`, `POST`,
  `PUT`, `PATCH`, `DELETE`, `OPTIONS`) except the request's own, and keep the verbs whose pattern belongs to a real
  row (`GET` rows also answer `HEAD`). The 405 `Allow` header joins them with `, `; the `OPTIONS` answer joins them
  with `,`. `<path>` is Laravel's `Request::path()`: the raw path with leading and trailing slashes trimmed, `/`
  for the root.
- JSON error bodies and error page texts come from `testdata/golden/http_errors.json`, captured from PHP, as
  templates with `<path>`, `<METHOD>` and `<list>` placeholders where Laravel builds the text from the request.
  Error pages copy the text and markup of Laravel's framework views (`minimal.blade.php` and the per-status views)
  into `web/templates/errors/`. There is no debug mode; no response contains an error string, stack or SQL (the
  404 and 405 texts above are what Laravel sends with debug off, since HTTP exception messages are kept).

### 2.9 How a forgotten gate is caught

1. Startup checks on the table (2.1).
2. Generated tests over the table, in `web/matrix_test.go`: every row against every principal state (anonymous,
   guest session, signed in with 2FA pending, member, admin, deactivated, stale epoch, demo on), asserting status
   and `Location`. The same generator writes `parity/testdata/matrix.tsv`, which the parity suite runs against both
   targets.
3. `TestRoutes_Golden` and `TestPipeline_Order` against PHP.
4. `archtest`: `ServeMux.Handle*` and `http.Handle*` only in `web/router.go`; `Route` literals only in
   `web/routes.go`.

---
## 3. Templates

### 3.1 Files

Every Blade file maps to a Go template at the same relative path, `.blade.php` replaced by `.tmpl`, under
`internal/web/templates/` (mail templates under `internal/mail/templates/`). A human or an agent finds the PHP
source by name.

| Blade (resources/views/) | Go template | Notes |
|---|---|---|
| `components/layouts/app.blade.php`, `public.blade.php` | `components/layouts/app.tmpl`, `public.tmpl` | Layouts; pages define `title` and `content` blocks |
| `components/layouts/assets.blade.php` | `components/layouts/assets.tmpl` | Versioned asset URLs (3.5) |
| `components/demo-banner.blade.php` | `components/demo-banner.tmpl` | Reads `Page.Demo` |
| `components/memory-card.blade.php` + `app/View/Components/MemoryCard.php` | `components/memory-card.tmpl` + `web.cardView(...)` | The component class becomes a view-model builder |
| `components/media-upload`, `media-capture`, `tag-input`, `child-selector`, `rich-editor`, `web-clippings` | same names `.tmpl` | Old input logic (`old('tags', $selected)`) moves into view-model builders |
| `memory-feed.blade.php`, `memories/create.blade.php`, `search/index.blade.php`, `offline.blade.php` | same names `.tmpl` | |
| `auth/login`, `auth/accept-invite`, `auth/two-factor-challenge` | same names `.tmpl` | The challenge page's inline toggle script is kept verbatim |
| `settings/index.blade.php` and `settings/partials/*.blade.php` | `settings/index.tmpl`, `settings/partials/*.tmpl` | Each partial gets only its own bag and old input (`$accountFailed ? old('name') : $user->name`) |
| `settings/two-factor-authenticator-setup.blade.php` | same name `.tmpl` + `components/qr.tmpl` | QR drawn from a module matrix (3.3) |
| `vendor/pagination/tailwind.blade.php` | `vendor/pagination/tailwind.tmpl` | Laravel's default paginator view, customized with `pagination__` classes |
| `emails/two-factor-code`, `user-invited`, `error-occurred` | `internal/mail/templates/*.tmpl` | |
| Laravel framework error views (`minimal.blade.php`, `401` to `503`) | `errors/minimal.tmpl`, `errors/status.tmpl` | Text and markup copied |
| `welcome.blade.php`, the other `vendor/pagination/*` | not ported | Unused |

### 3.2 Mechanics

- `web.NewViews(fsys fs.FS) (*Views, error)` parses at startup: one `*template.Template` per page, cloned from a
  base set (layouts, components, partials) plus the page file. A parse error stops `serve`, so it fails every
  test that builds a server.
- `render` executes into a buffer and writes only on success, so a template error is a 500 page, never half a page.
- Every page model embeds `web.Page{AppName, CSRF, Assets, Demo demo.Banner, Flash, Errors, Old}`.
- Template functions are a closed list, none returns markup: `old`, `oldList`, `hasError`, `firstError` (Blade's
  `$message` is the first message of a key), `errorsFor` (the admin key list on the settings page), `plural`
  (`Str::plural` for the two English words used), `ucfirst`, `dateYMD`, `dateMJY`, `contains`. There is no `route`
  function: view models carry ready path strings built by typed helpers in `web/paths.go`
  (`paths.MemoryDestroy(id)`).
- URLs in HTML are paths (`action="/settings/account"`); PHP's `route()` gives absolute URLs from the request
  host. The page comparison normalizer resolves both against the page URL (allowlist row).
- Inline scripts and `onclick` handlers stay as they are. Server values inside a script use `html/template`'s
  JavaScript-context escaping (`{{.StatusURL}}` replaces `@json(route(...))` in `screenshots.blade.php`). That
  escaper writes a string through `json.Marshal` (`html/template/js.go`, `jsValEscaper`), so Go emits
  `"/settings/screenshots/status"`, while Blade's `@json` emits an absolute URL with escaped slashes. The page
  comparison normalizer therefore also decodes JSON string literals inside inline scripts and resolves URL values
  against the page URL, as it does for attributes (same allowlist row).
- Translation strings used by the pagination view (`__('pagination.previous')` is `&laquo; Previous`, escaped
  again by Blade) are Go constants copied from Laravel's `lang/en`; goldens catch the double escaping.

### 3.3 Trusted HTML is a type

```go
package sanitize

type HTML struct{ s string }  // the only way trusted markup reaches a template

func Memory(input string) (HTML, bool)          // write path: literal port of HtmlSanitizer::sanitize; false = PHP null
func Extract(page []byte) (title string, content HTML, ok bool) // literal port of the extractor (post PR 49)
func StoredMemory(s string) (HTML, bool)        // read path, stored-content check; false = escaped fallback
func StoredClipping(s string) (HTML, bool)      // same for clipping content
func IndexText(html string) string              // port of SearchIndexer::extractText
func (h HTML) Template() template.HTML          // the only conversion to template.HTML in the code base
func (h HTML) String() string                   // what the store writes
```

- `Memory` and `Extract` are the HTML spike's byte-identical ports (`phpcompat` + `klog` packages there), held to
  PHP goldens with no normalization.
- Read path: the stored-content check scans the stored string. Memory content may contain only `strong`, `em`,
  `br`, `a` with `href` (http or https), `target`, `rel` in the exact form the sanitizer writes, plus bare `<p>` and
  `</p>` (`DemoSeeder.php` `paragraphs()` writes them without the sanitizer). Clipping content may contain only
  `h1` to `h6`, `p`, `ul`, `ol`, `li`, `br`, `blockquote` without attributes (`WebClippingContentService.php`
  `ALLOWED_TAGS`). Content that passes is emitted byte for byte. Content that fails is emitted escaped, and the
  card builder in `web` logs it at warn with the row id. PHP prints such content raw, so this is a registered
  difference (D26, allowlist row). The importer report lists every failing row before cutover.
- `FuzzSanitize` and `FuzzExtract` assert that every output of the write path passes the read-path check. A fuzz
  hit is a PHP bug, fixed in PHP first. There is no idempotence property: the sanitizer is not idempotent.
- QR code: `auth.QRMatrix(uri string) ([][]bool, error)` (the spike's `qrmin` encoder, byte mode, level L,
  versions 1 to 10). `components/qr.tmpl` draws the SVG from the matrix with explicit `width` and `height` (an SVG
  with only a `viewBox` renders at 0 x 0 in the existing wrapper). The markup is Go's own; whether PHP shows a
  scannable code at all is D30. A URI too long for version 10 shows only the manual key.
- `TestViewModels_NoRawHTMLFields` walks every view model by reflection and fails on any field of type
  `template.HTML`, `JS`, `CSS`, `URL`, `HTMLAttr` or `Srcset`.

### 3.4 Pagination and dates

- `web.Paginator` reproduces `LengthAwarePaginator` with its `UrlWindow` (three pages on each side, `...`
  elements), `firstItem`, `lastItem`, `total`, and Laravel's current-page resolution (`?page=abc`, `0` and negatives
  mean page 1; a page past the end renders the empty state, as PHP).
- Links are path plus query. The feed links carry only `page`. Search links keep the query string the way
  `withQueryString()` does, arrays in indexed form (`types%5B0%5D=photo`), encoded as PHP's `http_build_query`.
- Dates are UTC (`config/app.php`). `memory_date` shows as `M j, Y` with `datetime="Y-m-d"`. The invite mail's
  `diffForHumans` and `toDayDateTimeString`, and the error mail's time format, are small ports in `mail` with PHP
  goldens.
- Golden: `pagination.json` (a grid of totals, per-page and current pages, both link shapes).

### 3.5 Assets and public files

- Source of truth until cutover: `resources/css`, `resources/js` and `public/` in the PHP tree. `go run
  ./tools/syncassets` copies them to `internal/web/assets/{css,js}/` and `internal/web/public/`, and the demo
  photos of `database/seeders/demo-assets/` to `internal/seed/demo-assets/`; all are embedded (`//go:embed`
  patterns cannot contain `..`, so the copies are required). `TestAssets_SameAsPHP` fails when any copy differs
  from the PHP file or one is missing.
- Version: the first 16 hex characters of SHA-256 over every `.css` and `.js` file, taken in byte order of the
  full relative path (`css/app.css`, `js/lib/http.js`), feeding path, NUL, contents, NUL, as
  `AssetManifest::version()`. Collect all paths and `slices.Sort` them; a directory walk orders `js/lib/` before
  `js/lib.js` and would differ. Symlinks are skipped (the embed set has none). `TestAssets_VersionMatchesPHP`
  compares with `testdata/golden/assets.json`, written by PHP for the same tree.
- `GET /assets/{version}/{path...}`: a version other than the current one (constant-time compare) is 404; the path
  is an exact lookup in the scanned list, never used to build a filesystem path; `Content-Type` is
  `text/css; charset=utf-8` or `text/javascript; charset=utf-8`; `Cache-Control: public, max-age=31536000,
  immutable`; no session, no cookie, no CSRF; served during maintenance; ranges through `http.ServeContent` with a
  zero modification time (allowlist row: PHP also sends `Last-Modified`).
- `public/sw.js` is served unchanged (`CACHE_NAME = 'klog-v2'`, cache-first for `/assets/`, never caches
  `/media/`) with `Cache-Control: no-cache`.
- Ported tests: `AssetRouteTest.php`, `AssetManifestTest.php`, `FrontendSourceTest.php`, `PwaTest.php`.

### 3.6 Template tests

- `TestTemplates_ParseAll`: every page executes with a zero and a full view model.
- `TestTemplates_EscapeEveryField`: reflection fills every string field of every view model with a canary
  (`"'><script>k</script>`) and asserts the raw canary never appears in the output.
- Markup parity is judged by the plan's page comparison layer against PHP.

---

## 4. Data layer

### 4.1 Access

```go
package sqlite
type Driver struct {
    Open     func(dsn string) (*sql.DB, error) // registers FTS5 on every connection (ncruces needs it)
    IsUnique func(error) bool
    IsBusy   func(error) bool
}
var Default Driver // github.com/ncruces/go-sqlite3 v0.39.0

package store
type DB struct{ w, r *sql.DB; drv sqlite.Driver }
type Querier interface {
    ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
    QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
    QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
type Tx struct{ tx *sql.Tx } // implements Querier; only DB.Write makes one

func Open(ctx context.Context, path string, drv sqlite.Driver) (*DB, error)
func (db *DB) Read() Querier
func (db *DB) Write(ctx context.Context, fn func(tx *Tx) error) error // BEGIN IMMEDIATE on the one write connection
```

- Writer: one connection (`SetMaxOpenConns(1)`). Readers: a pool of 4 with `query_only=ON`. DSN sets
  `_txlock=immediate` explicitly. Pragmas: `journal_mode=WAL`, `foreign_keys=ON`, `busy_timeout=5000`,
  `synchronous=NORMAL`, `trusted_schema=OFF`. `PRAGMA integrity_check` only on a fresh connection.
- Reads take a `Querier`. Every mutating function takes `*Tx`, so a write outside a transaction does not compile.
- The single writer serves every session save, throttle hit, chunk record and job claim, so a `Write` callback must
  be short. Inside it: no bcrypt, no SMTP, no child process, no outbound HTTP, no file copy whose size the client
  controls (chunk assembly included; a rename is fine), no response writing (`Commit` saves the session through
  the writer), no error-level log (section 10), and no nested `Write`. `Write` puts a marker in the context; a
  nested call panics under `go test` and returns an error otherwise, since a nested `BeginTx` on the one-connection
  pool would wait for its own caller. Functions that write as part of a larger rule take the caller's `*Tx`
  (`store.Attempt`, `store.Hit`, `store.ClearAttempts`, `jobs.Enqueue`) and never open their own.
- Ordering with the bcrypt semaphore (5.6): never acquire it inside a `Write`, never call `Write` while holding it.
  Hash or verify first, then write.
- `BeginTx` gets the caller's context plus a 15 s deadline, so a stuck writer fails requests instead of hanging
  them (requests have no deadline of their own, 2.5). `store.WriteFor(ctx, d, fn)` gives migrations, the importer
  and the demo wipe a longer one.
- A `*sql.Rows` is closed before the next query is issued (the read pool has 4 connections and requests have no
  deadline); `LoadCards` runs its `IN` queries one after another.
- SQL is `const` strings at the top of each `store` file with `?` parameters. Dynamic SQL exists only in
  `store.searchSQL(filters)` and `store.inList(n)`, both assembling constant fragments. `archtest` checks that the
  query argument of every `Exec`/`Query`/`QueryRow`/`Prepare` call is a constant or one of those two calls.
- No row is cached in memory between requests (parity harness requirement). Settings, users and limits are read
  from SQLite each time.
- Never log at error level inside a write transaction (the error-mail handler needs the writer; section 10).
- A panic inside the store is recovered by whoever runs the work (request, worker, scheduler) and does not kill
  them.
- Driver fallback: `storetest.Run(t, drv)` holds the store conformance tests; `tools/moderncdb` runs them against
  `modernc.org/sqlite` v1.64.0 in CI without adding it to the app's `go.mod`.

### 4.2 Conventions that keep Laravel's data

- Timestamps in domain tables stay TEXT `2006-01-02 15:04:05` UTC, bound and scanned as strings by
  `store.FormatTime` and `store.ParseTime`; the new schema declares them `TEXT` (SQLite spike: every driver turns
  `datetime` columns into `time.Time`). `memory_date` keeps Laravel's stored form (`Y-m-d 00:00:00`, from the
  `datetime` cast in `Memory.php`) and range filters compare text exactly as `scopeFilterByDateRange` does
  (`>= start of day`, `<= end of day`). `created_at` and `updated_at` are written where Eloquent would. Go-owned
  tables (`sessions`, `kv`, `jobs`) use INTEGER Unix seconds.
- Soft deletes: `memories`, `media`, `tags`, `children`, `web_clippings`. `TestQueries_SoftDelete` scans every SQL
  constant: a statement reading one of those tables filters `deleted_at IS NULL` unless the constant's name ends in
  `WithTrashed` (for example `children.*` validation, which `StoreMemoryRequest.php` lets include trashed rows).
- Enums are string types with `Parse` functions; an unknown stored value is an error, never a default.
- Polymorphic media: `mediable_type` is `memory` or `web_clipping` (the importer maps the class names). Two typed
  readers, `MediaForMemories` and `ScreenshotsForClippings`; no generic one.
- N+1: `store.LoadCards(ctx, q, ids)` returns complete card data (authors, media, clippings, screenshots, tags,
  children, the user count for the author label) in a fixed number of `IN` queries. Feed and search both use it.
  `TestFeed_QueryCountIsConstant` counts statements for 1 and 10 memories through a counting `Querier`.
- Deterministic order, so results do not depend on SQLite's plan: feed `ORDER BY memory_date DESC, id DESC`
  (PHP's `latest('memory_date')` has no tie-break; parity compares equal-date groups as sets); search
  `ORDER BY rank, memories.id` (parity compares sets within near-equal score groups, SQLite spike);
  clipping batches `ORDER BY id` (PHP's `limit(10)` in `FetchClippingContent.php` and `ScreenshotClippings.php` has
  no order).
- Inside a card, `LoadCards` orders tags by tag id, children by child id, media and clippings by id. PHP's eager
  loads have no `ORDER BY` (`Memory.php` `tags()`, `children()`, `media()`; `MemoryCard.php` uses them as loaded),
  and on this schema SQLite returns them in id order, so a card lists tags and children in creation order, not
  alphabetically. A page-comparison fixture has tag and child names that are not in id order.
- Option lists (the create form's tags and children, the search page's children and users, the settings user list)
  are separate queries sorted `ORDER BY name, id` (`routes/web.php` `memories/create` closure,
  `SearchController.php`, `SettingsController.php`; PHP's `orderBy('name')` plus an `id` tie-break).

### 4.3 Schema and versions

- `store/schema/0001_init.sql` is Laravel's final schema for the domain tables (`users`, `user_invites`,
  `memories`, `media`, `web_clippings`, `tags`, `memory_tag`, `children` and its pivot, `upload_sessions`,
  `app_settings`, `two_factor_remembered_devices`, `memories_fts` with the tokenizer string copied from its
  Laravel migration), same column names, minus `media.disk`, `upload_sessions.disk` and the framework tables, plus
  the Go tables `sessions`, `kv`, `jobs` and `schema_versions`. `users.remember_token` stays (section 5).
- Versioning (the plan's schema-version table): `schema_versions(version INTEGER PRIMARY KEY, applied_at INTEGER
  NOT NULL)`, one row per applied file, no checksums; plus `PRAGMA application_id = 0x4B4C4F47` so a foreign
  SQLite file is never mistaken for Klog. Later changes are `0002_*.sql` and up, each applied in one write
  transaction together with its `schema_versions` row. At open: a different `application_id` refuses ("not a Klog
  database"); a version above the binary's newest refuses to start; a lower one is migrated by `serve` and
  `import-laravel` and refused by every other command.
- `TestSchema_MatchesLaravel` compares `PRAGMA table_info` and `index_list` of the Go schema with
  `testdata/golden/schema.json` (dumped from a freshly migrated Laravel database), with the listed differences.
  `TestQueries_Prepare` prepares every SQL constant against the migrated schema.

### 4.4 Transactions that carry a rule

| Rule | Where | How |
|---|---|---|
| Last active admin cannot be demoted or deactivated; no self-demotion or self-deactivation | `auth.ChangeRole`, `auth.Deactivate`, shared by settings and `klog user change-role` | One `Write`: load target, count active admins, refuse with the PHP messages (`UserManagementController.php`, `ChangeUserRoleCommand.php`), update. The single writer serializes; PHP's `lockForUpdate` is a no-op on SQLite (D20) |
| Invite accepted once, never after expiry | `auth.AcceptInvite` | `UPDATE user_invites SET accepted_at = ?1, updated_at = ?1 WHERE id = ?2 AND accepted_at IS NULL AND expires_at > ?1`; 0 rows is 404 |
| Recovery code spent once | `auth.VerifyChallenge` | Find the matching hash outside any `Write` (up to 8 bcrypt compares, `TwoFactorService.php` lines 89 to 105), then in one `Write` re-read the column and remove that exact hash string; if it is already gone, the attempt fails as an invalid code (D19) |
| Upload attached once | `memories.Create` | Claim deletes the `upload_sessions` row in the memory transaction (D9) |
| Memory with all its parts | `memories.Create` | Memory, media rows, jobs, clippings, children, tags (found, restored or created as `Child::findOrCreateByName` and `Tag::findOrCreateByName` do) and the FTS rows in one `Write` (D10, D21) |
| Throttle counts | `store.Attempt(ctx, tx, ...)` | Increment-and-read inside the caller's short `Write`, before the guarded work (section 11) |
| Invite created or replaced only when its mail was sent | `auth.Invite`, `auth.ResendInvite` | Mail first, then one `Write` (5.5) |

### 4.5 The FTS index without an observer

- Only `store/memories.go` holds SQL that writes `memories`, `memory_tag`, the children pivot,
  `web_clippings.url`, `tags.deleted_at` or `memories_fts` (`archtest` checks the constants). Its mutators
  (`CreateMemory`, `SoftDeleteMemory`, `RestoreMemory`, `ForceDeleteMemory`, `SyncTags`, `AttachTags`,
  `AddClipping`, `RestoreTag`) end with the private `reindex(ctx, tx, id)` or `unindex`, in the same transaction;
  `RestoreTag` reindexes every live memory pivoted to the tag (D21).
- Tags and children are found or created as PHP does: a tag by `Str::slug(trim(name))` including trashed rows,
  restored when trashed, else created with that slug (`Tag.php`); a child by trimmed name including trashed rows,
  restored when trashed, else created (`Child.php`). Child names are not indexed, so restoring a child needs no
  reindex. Tests: a `new_tags` value whose slug matches a trashed tag, and a `new_children` value matching a
  trashed child, both restore the row instead of failing on the unique index.
- Indexed text: title, content through `sanitize.IndexText`, names of non-trashed tags, URLs of non-trashed
  clippings (`SearchIndexer.php`).
- Proof: `store.CheckSearchIndex(ctx, q) error` recomputes the expected row of every live memory and diffs the
  table. `testkit` runs it in `t.Cleanup` of every test that opened a database; a test that desynchronizes on
  purpose calls `testkit.AllowStaleIndex(t)`. `klog search reindex` uses the same recompute.
- Slugs: `memories.Slug` ports `Str::slug` with its defaults (`Str::ascii` for language `en`, `_` to `-`, `@` to
  `-at-`, lowercase, drop what is not a letter, number, space or `-`, collapse, trim `-`). The transliteration map
  is generated, not hand-written: `tools/golden` dumps the replacement map `voku/portable-ascii` applies for `en`
  (multi-character keys included, in the order it applies them) to `testdata/golden/ascii_en.json`, and `go
  generate` turns it into `internal/memories/ascii_en.go`. `slugs.json` (13.5) pins the results, including the
  empty slug of D27.

### 4.6 Backups and portability

PHP's database uses the rollback journal, so the file alone was always complete. Go runs WAL, so a plain copy of
`klog.sqlite` while the server runs can miss committed data in `klog.sqlite-wal`. Decisions:

- `klog backup DEST` opens its own connection with `mode=ro` and without `query_only` (`query_only` refuses the
  writes `VACUUM INTO` makes to its output, with "attempt to write a readonly database", so the read pool cannot
  run it; on a `mode=ro` connection SQLite opens the `INTO` file read-write itself). It runs `VACUUM INTO` a temporary name in
  `DEST`'s directory, fsyncs the file, hard-links it to `DEST` (which fails if `DEST` exists, so an existing file
  is never replaced) and removes the temporary name; any error removes the temporary file. SQLite documents the
  output of `VACUUM INTO` as a consistent snapshot, and in WAL mode the read does not block the running server.
  `storetest` runs a backup beside concurrent writes, opens the result and compares row counts, against both
  drivers, which also confirms the behavior on the SQLite version the driver embeds.
- A clean shutdown that drained every request checkpoints with `TRUNCATE` (8.3), so a stopped data folder is one
  database file; after a forced stop the `-wal` file remains and SQLite recovers it at the next open.
- A complete backup is: the `klog backup` file, `data/media/`, and `KLOG_SECRET` (without it, 2FA secrets and
  recovery codes cannot be read; plan). `deploy/klog.env.example` says so next to the secret.

---

## 5. Sessions and authentication

### 5.1 What is stored where

| Item | Client | Server |
|---|---|---|
| Session | Cookie `klog_session`: 32 random bytes, base64url. `HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` only when `KLOG_URL` is https, `Max-Age` = `KLOG_SESSION_LIFETIME` minutes, re-sent on every response that has a session | `sessions(id_hash BLOB PRIMARY KEY, user_id INTEGER, auth_at INTEGER, two_factor_ok INTEGER, csrf_token TEXT, data TEXT, created_at INTEGER, last_seen_at INTEGER)`; `id_hash` = SHA-256 of the cookie value |
| Signed-in user, epoch stamp | | `user_id`, `auth_at` (PHP `auth.created_at`) |
| 2FA passed in this session | | `two_factor_ok` (PHP `two_factor_confirmed`) |
| CSRF token | `_token` fields, `<meta name="csrf-token">` | `csrf_token`: 40 alphanumeric characters (Laravel's length) |
| Flash, old input, error bags, intended URL, previous URL | | `data`: JSON of `session.Data` |
| Pending authenticator secret | | `data.pending_totp`, sealed (`k1:`, AAD `session-pending-totp:<id_hash hex>`); PHP `two_factor_setup_secret` |
| Flashed recovery codes | Shown once on `/settings` | `data` flash, sealed the same way |
| Remember me | Cookie `klog_remember`: `<user id>|<base64url HMAC-SHA256(k_remember, user id, remember_token, password hash)>`. Same attributes, `Max-Age` 400 days (Laravel's 576000 minutes) | `users.remember_token` (60 characters, as Laravel) |
| 2FA remembered device | Cookie `two_factor_remember` (name kept; `TwoFactorChallengeTest.php` asserts it): 64 characters | `two_factor_remembered_devices`: SHA-256 hex, `expires_at`, `last_used_at` (unchanged) |
| Email code | Mailed | `kv["two_factor_code:<user id>"]` = HMAC-SHA256(k_code, user id, code), 10 minutes |
| Login throttle, 2FA failures, route throttles | | `kv` (section 11) |
| TOTP secret, recovery codes | | `users.two_factor_secret`, `users.two_factor_recovery_codes`, sealed `k1:` with AAD `users.<column>:<id>`; codes stay bcrypt hashes inside |
| Password | | `users.password`, bcrypt `$2y$` |
| Session epoch | | `users.session_invalidated_at`, written only by `auth.Revoke` |
| Invite token | Mailed URL | `user_invites.token` (unchanged) |

Subkeys come from `KLOG_SECRET` through HKDF-SHA256 with labels `klog/columns/v1`, `klog/session/v1`,
`klog/remember/v1`, `klog/email-code/v1`. A guest session row is created only when a response needs one (a page
with a form, a flash, an intended URL); Laravel creates one on every web response, which no page can observe
(allowlist row). Sessions expire `KLOG_SESSION_LIFETIME` minutes after `last_seen_at`;
`last_seen_at` is written at most once a minute.

### 5.2 Session mechanics

```go
package session
type Store struct { /* db, now, rand, box, lifetime, secure */ }
type Session struct {
    UserID      int64  // 0 = guest
    AuthAt      int64
    TwoFactorOK bool
    CSRF        string
    Data        Data
    /* id hash, isNew, dirty, lastSeen */
}
func (s *Store) Load(ctx context.Context, r *http.Request) (*Session, error) // never nil
func (s *Store) Login(sess *Session, userID int64)  // new id, keep CSRF and data, AuthAt = now+1, TwoFactorOK = false
func (s *Store) Invalidate(sess *Session)           // logout and kick: delete row, new id, empty data, new CSRF
func (s *Store) Commit(w http.ResponseWriter, sess *Session) http.ResponseWriter
```

There is no id rotation on 2FA success: `TwoFactorChallengeController::verify` only puts `two_factor_confirmed` in
the session, and the id was already regenerated at login.

- `Store.Login` is the only function that attaches a user. Password login, demo login, invite accept and the
  remember cookie all call it (Laravel regenerates the id in the first three; Go also does in the fourth).
  Laravel's `regenerate()` keeps `_token`, so Go keeps the CSRF token on login and replaces it on logout and kick.
- `Commit` wraps the writer: on the first `WriteHeader` or `Write`, before any byte leaves, it saves a dirty session
  and sets `Set-Cookie`. This covers pages, redirects, JSON, 204 and `http.ServeContent`. A save error at that point
  becomes a 500, since nothing was sent yet. If a pipeline returns without writing anything, net/http would
  finish the response on the inner writer and skip the hook, so the pipeline calls the commit itself after the
  handler returns when nothing was written.
- Every wrapping writer (`Commit`'s, the status-capturing one of the request log) implements
  `Unwrap() http.ResponseWriter`, so `http.ResponseController` (read deadlines, flushing) and `io.ReaderFrom`
  (sendfile for media) reach the server's writer. `TestResponseWriter_Unwrap` calls `SetReadDeadline` through the
  full wrapper stack of a form route and expects success.
- Save is update-only for a row that was loaded (`UPDATE ... WHERE id_hash = ?`). INSERT happens only for an id
  created in this request. A loaded row that is gone (logged out or deactivated meanwhile) is not recreated.
  `TestSession_LogoutRaceDoesNotResurrect` runs a slow request alongside a logout.
- Flash generations: at load, `Data.Flash` takes what the previous request put in `Data.Next`, and `Data.Next`
  starts empty. A flash therefore lives for exactly one following request, whatever kind (Laravel's `ageFlashData`).

### 5.3 Login, the epoch and revocation

Login (`LoginRequest.php`, `LoginController.php`): validate (`email` required, string, email; `password` required,
string); reserve a throttle attempt on the `LoginRequest::throttleKey()` key (5 per 60 s); throttled is the
`auth.throttle` message on `email`, not a 429; load the user by email; missing, deactivated or wrong password all
run one bcrypt comparison (against a fixed dummy hash when there is no user), take at least 200 ms (Laravel's
timebox in `SessionGuard::hasValidCredentials`, parity finding F4) and fail with the one `auth.failed` message on
`email`; success clears the throttle, rehashes when the stored cost
differs from `KLOG_BCRYPT_COST` (Laravel's `rehash_on_login`), calls `Store.Login`, sets the remember cookie when
asked, and redirects to the intended URL or `/`.

```go
// The only predicate (EnsureUserActive.php).
func Stale(u *store.User, s *session.Session) bool {
    if u.Deactivated() { return true }
    inv, ok := u.SessionInvalidatedUnix() // parsed from the TEXT column
    if !ok { return false }
    return s.AuthAt <= inv // inclusive on purpose; Store.Login stamps now+1
}

type Keep struct {
    Session    *session.Session // re-stamped AuthAt = now+1
    DeviceHash string           // remembered 2FA device to keep
}

// The only writer of users.session_invalidated_at.
func (a *Service) Revoke(ctx context.Context, tx *store.Tx, userID int64, keep Keep) error
```

Effects on the user's row and devices, per event. Each column is compared on both targets by a parity case
(`users` row before and after, `sessions` rows, device rows, cookies), including one that presents only a remember
cookie afterwards, and one where logout on device A makes device B's remember cookie fail (logout cycles
`remember_token`).

| Event | `password` | `remember_token` | `session_invalidated_at` | Session rows | Remembered devices | Cookies on the acting device |
|---|---|---|---|---|---|---|
| Logout | unchanged | cycled if not empty | unchanged | current deleted | unchanged | session replaced, remember and `two_factor_remember` cleared, 302 `/login` |
| Kick by `user-active` | unchanged | cycled if not empty | unchanged | current deleted | unchanged | as logout, plus `auth.failed` on `email` (`EnsureUserActive.php`) |
| Password change | new hash | cycled | now | kept (others die by the epoch and see `auth.failed`) | all deleted | session +1 s, `two_factor_remember` cleared |
| Log out other devices | rehashed (same password, new salt), so other remember cookies stop matching | unchanged | now | kept | all but the current device deleted | session +1 s, remember cookie re-issued |
| Deactivate (admin) | unchanged | cycled | now | all of the user's deleted | all deleted | n/a |
| `klog user reset-password` | new hash | cycled if D7 is accepted | now if D7 is accepted | kept | as the web change if D7 is accepted | n/a |

Session rows of other devices are kept on password change and log-out-others so that their next request is kicked
with the `auth.failed` message, as in PHP; only deactivation deletes them (as `User::deactivate()` does on the
database driver).

The remember cookie is checked in the `session` step when there is no signed-in session: parse the id, load an
active user, recompute the HMAC over id, `remember_token` and password hash, compare in constant time. A match calls
`Store.Login` (so `AuthAt` = now+1, as `StampAuthCreatedAt.php` does on the recaller path) and never carries
`two_factor_ok`. A mismatch clears the cookie.

### 5.4 Two-factor state machine

Per session: `two_factor_ok`. A user "has 2FA" when `two_factor_method` is set and `two_factor_confirmed_at` is not
null.

| State | `GET /two-factor/challenge` | Member routes |
|---|---|---|
| Not signed in | 302 `/login` | 302 `/login` |
| Signed in, no 2FA | 302 `/` | pass |
| Signed in, 2FA, not passed | Email method: issue a new 6-digit code (replacing the previous), mail it, render. Authenticator: render | a valid `two_factor_remember` cookie for this user sets `two_factor_ok` and `last_used_at`; otherwise 302 `/two-factor/challenge` |
| Passed | 302 `/` | pass |

`POST /two-factor/challenge`, in `TwoFactorChallengeController::verify` order: first the rules of
`TwoFactorChallengeRequest.php` (redirect back with errors); then, if the user has 5 failures in 10 minutes
(`two_factor_challenge:<id>`), the error "Too many attempts. Please wait before trying again." on `code`; then
verification. `recovery=1`: uppercase ASCII and spend a recovery code (4.4). Otherwise by method: email code
(constant-time HMAC compare, deleted on success) or TOTP (RFC 6238, SHA-1, 6 digits, 30 s, one step each way, no
replay tracking, D13). Failure: count it (`store.Hit` in its own short `Write`), "The provided code is invalid." on
`code`. Success: clear the counter, set `two_factor_ok` (no id rotation, 5.2), create a device row and cookie when
`remember` is set (`TwoFactorConfigService`: `app_settings.two_factor_remember_days`, else
`KLOG_TWO_FACTOR_REMEMBER_DAYS`), redirect to the intended URL or `/`. Bcrypt compares for recovery codes run
before any `Write` (4.1). `POST /two-factor/resend` sends only for the
email method and flashes `status`. Logout is `Auth` level, so a user stuck at the challenge can leave.

Settings: enable, disable and regenerate check the current password (inline rules in
`TwoFactorSettingsController.php`, included in the validation goldens). Email method: confirmed at once, 8 recovery
codes (`XXXXX-XXXXX`, uppercase, bcrypt cost 12 each) flashed once. Authenticator: the pending secret (32 base32
characters) goes into the session, setup renders QR and manual key, confirm checks a code against it, then saves
secret, method, `confirmed_at` and codes. With D5 accepted, setup and confirm also require the setup-authorized
time set by `enable` within 10 minutes. The authenticator is always available (planned difference 1).

### 5.5 Invites

PHP sends the invite mail inside the transaction that writes the rows (`UserInviteService.php` lines 27 to 38 and
65 to 71, the send at line 132), so a mail failure rolls everything back: no stub user ever becomes visible, the
`users` id sequence does not advance, and on resend the old invite survives. Go keeps SMTP out of the single
writer (4.1) and gets the same outcomes by sending first and writing after:

- `auth.Invite`: after validation (`InviteUserRequest.php`), generate the token (64 random alphanumeric
  characters, checked unused) and the expiry (now + 2 days), render and send the mail (the invitee's name comes
  from the form), then in one `Write` create the stub user (random 40-character password, hashed before the
  `Write`) and the invite. A send failure writes nothing; the admin gets PHP's `invite` error ("Could not send the
  invitation. Check the mail configuration and try again.") and the failure is logged at error
  (`InviteHandlesMailFailureTest.php`). If the `Write` fails after a successful send (a concurrent invite took the
  email), the admin sees the error and the mailed link answers 404; PHP has the same window between its send and
  its commit.
- `auth.ResendInvite`: refuse with the PHP messages ("Reactivate the user before resending their invite.", "This
  user was not invited; cannot resend an invite.", "User has already accepted their invite."); generate the new
  token and expiry and send the mail; then in one `Write` re-check those three conditions, delete the old invite
  and insert the new one (`user_invites.user_id` is unique, so the delete comes first). A send failure writes
  nothing and the old link stays valid (`InviteResendKeepsOldOnFailureTest.php`). PHP's `resendInvite` catches any
  `RuntimeException`, the mail transport's included, and shows its message under `invite`; that text is
  Symfony Mailer's and cannot be reproduced, so Go shows the invite failure text above under `invite` and logs the
  send error at error (allowlist row). `TestInvite_ResendTwiceInARow` resends twice and expects exactly one invite
  row, holding the second token.
- Accept: the FormRequest order is kept: validation first (redirect back with errors even for a bad token), then
  the token lookup (404 when missing, expired, accepted or the user is deactivated), then the claim UPDATE (4.4),
  name, password, `email_verified_at`, `Store.Login`, flash "Welcome to <app>.", redirect `/`.
- `PurgeExpiredInvites` (04:00): delete expired unaccepted invites, and the stub user when it has no non-trashed
  memories.

### 5.6 Passwords

- `auth.hashInput(pw string) []byte` reproduces PHP's bcrypt input: cut to 72 bytes (and whatever PHP does with
  NUL bytes, pinned by the golden). `golang.org/x/crypto/bcrypt` verifies `$2y$` hashes as they are; new hashes are
  written with the `$2y$` prefix (D23). Golden `bcrypt.json`: PHP hashes for ASCII, multibyte, empty, 71 to 100
  bytes and NUL cases.
- Cost: `KLOG_BCRYPT_COST`, 10 to 15 in configuration. Tests set cost 4 through a `testkit` option, never through
  configuration.
- A semaphore (size `max(2, GOMAXPROCS/2)`) bounds concurrent bcrypt work, so a login flood cannot starve the
  server. It is never taken inside a `Write` and never held across one (4.1): login reserves its throttle attempt
  in a short `Write`, verifies under the semaphore, then writes the result (clear, rehash computed beforehand,
  session) in another short `Write`. Password changes, invite accept, log-out-other-devices and recovery-code
  generation hash first and write after.

---

## 6. CSRF

Decision: both mechanisms. The per-session token decides; `http.CrossOriginProtection` runs first.

- The token is part of the contract: every form has `_token`, the layout has `<meta name="csrf-token">`, and
  `resources/js/lib/http.js` sends `X-CSRF-TOKEN`. The parity suite posts the way a browser does, so the check must
  exist and answer 419 like Laravel's `ValidateCsrfToken`, or the apps differ observably.
- `CrossOriginProtection` (standard library) rejects unsafe requests whose `Sec-Fetch-Site` is not `same-origin` or
  `none`, or whose `Origin` does not match the `Host`, before the body is read. `KLOG_URL`'s origin is added as a
  trusted origin, and nginx passes the original `Host` (2.7). Its deny handler renders the 419 response. Allowlist
  row: a cross-origin request with a valid token is 419 in Go, accepted by PHP.
- The token alone would need the body before deciding, which for multipart means reading upload bytes; the header
  check alone would let requests without `Sec-Fetch-Site` and `Origin` through and make the `_token` fields
  decoration that no test could tell from a real check.
- Token: 40 alphanumeric characters per session; accepted from `_token` or `X-CSRF-TOKEN` only, compared with
  `subtle.ConstantTimeCompare`. No `XSRF-TOKEN` cookie (Laravel sets one; nothing reads it after PR 50; allowlist
  row). `SameSite=Lax` is a third layer.
- Safe methods never change domain state: `TestMatrix_GETHasNoSideEffects` snapshots the domain tables around every
  GET row. `GET /two-factor/challenge` issuing a code is the one allowlisted exception (D16).

---

## 7. Configuration

Read once by `config.Load(environ []string, envFile string) (*Config, error)`, validated as a whole (all errors
reported together), passed down as plain structs. Sources: the process environment, and the file named by the
global flag `klog --env-file=PATH` (no automatic loading). The file format is `KEY=VALUE` lines, `#` comments,
optional double quotes, no interpolation; it must not be readable by group or others. The process environment wins
over the file. An unknown `KLOG_*` name in either source refuses to start. `klog config check` prints the effective
values with secrets redacted and the nginx sizes from 2.7. No `.env` library.

| Name | Laravel name | Default | Validation |
|---|---|---|---|
| `KLOG_URL` | `APP_URL` | required | Absolute `http` or `https` URL without path or query. Decides cookie `Secure`, the trusted origin, and mailed links |
| `KLOG_APP_NAME` | `APP_NAME` | `Klog` | 1 to 60 characters, no control characters |
| `KLOG_LISTEN` | (php-fpm socket) | `127.0.0.1:8080` | host:port; warning when not loopback |
| `KLOG_DATA_DIR` | `storage/`, `DB_DATABASE` | required | Existing directory owned by the process user, not writable by group or others |
| `KLOG_SECRET` (secret) | `APP_KEY` | required | Base64 of exactly 32 bytes |
| `KLOG_PREVIOUS_SECRETS` (secret) | `APP_PREVIOUS_KEYS` | empty | Comma list, same format; opened but never used to seal |
| `KLOG_TRUSTED_PROXIES` | `DEMO_TRUSTED_PROXIES` (and FPM's `REMOTE_ADDR`) | `127.0.0.1/32,::1/128` | CIDR list; `*`, `0.0.0.0/0`, `::/0` refuse to start |
| `KLOG_SESSION_LIFETIME` | `SESSION_LIFETIME` | `120` (minutes) | 5 to 525600 |
| `KLOG_BCRYPT_COST` | `BCRYPT_ROUNDS` | `12` | 10 to 15 |
| `KLOG_LOG_LEVEL` | `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `KLOG_MAIL_TRANSPORT` | `MAIL_MAILER` | `smtp` | `smtp` or `log` (log writes recipient and subject only) |
| `KLOG_SMTP_HOST` | `MAIL_HOST` | `127.0.0.1` | Hostname or IP |
| `KLOG_SMTP_PORT` | `MAIL_PORT` | `2525` | 1 to 65535 |
| `KLOG_SMTP_TLS` | `MAIL_SCHEME` | `auto` | `auto` (implicit TLS on 465, else STARTTLS when offered), `starttls`, `implicit`, `none`. `none` with a username requires `KLOG_SMTP_HOST` to be exactly `localhost`, `127.0.0.1` or `::1` (the only names `net/smtp` sends AUTH to without TLS) |
| `KLOG_SMTP_USERNAME` | `MAIL_USERNAME` | empty | |
| `KLOG_SMTP_PASSWORD` (secret) | `MAIL_PASSWORD` | empty | Never sent without TLS, except to those three host names |
| `KLOG_MAIL_FROM` | `MAIL_FROM_ADDRESS` | required when transport is `smtp` | One address |
| `KLOG_MAIL_FROM_NAME` | `MAIL_FROM_NAME` | the app name | No CR or LF |
| `KLOG_MAINTAINER_EMAIL` | `MAINTAINER_EMAIL` | empty | One address |
| `KLOG_HEALTH_CHECK` | `HEALTH_CHECK_ENABLED` | `false` | bool |
| `KLOG_TWO_FACTOR_REMEMBER_DAYS` | `TWO_FACTOR_REMEMBER_DAYS` | `30` | Same bounds as `UpdateTwoFactorExpirationRequest.php` |
| `KLOG_UPLOAD_CHUNK_SIZE` | `UPLOAD_CHUNK_SIZE` | `2097152` (bytes) | 65536 to 16777216 |
| `KLOG_UPLOAD_MAX_FILE_SIZE` | `UPLOAD_MAX_FILE_SIZE` | `524288000`; `26214400` when `KLOG_DEMO` | 1048576 to 5368709120 |
| `KLOG_UPLOAD_SESSION_TTL` | `UPLOAD_SESSION_TTL` | `24` (hours) | 1 to 720 |
| `KLOG_MAX_REQUEST_SIZE` | PHP `post_max_size` / the 100 MB proxy limit | `104857600` (bytes) | 1048576 to 2147483648 |
| `KLOG_IMAGE_MAX_DIMENSION` | `IMAGE_MAX_DIMENSION` | `2048` | 256 to 8192 |
| `KLOG_IMAGE_QUALITY` | `IMAGE_QUALITY` | `85` | 1 to 100 |
| `KLOG_VIDEO_MAX_DIMENSION` | `VIDEO_MAX_DIMENSION` | `1080` | 240 to 4320 |
| `KLOG_VIDEO_CRF` | `VIDEO_CRF` | `23` | 0 to 51 |
| `KLOG_VIDEO_PRESET` | `VIDEO_PRESET` | `ultrafast` | One of the x264 preset names (it becomes an argument) |
| `KLOG_FFMPEG_PATH` | `FFMPEG_PATH` | `ffmpeg` | Resolved to an absolute path at start; missing: conversion jobs fail and log a warning |
| `KLOG_FFPROBE_PATH` | `FFPROBE_PATH` | `ffprobe` | Same |
| `KLOG_CHROMIUM_PATH` | Puppeteer's download | auto-detect (the spike's `FindChromium` order) | Absolute path to an executable. Set but wrong is an error shown in settings, never a silent fallback |
| `KLOG_CHROMIUM_NO_SANDBOX` | `SCREENSHOTS_NO_SANDBOX` | `false` (PHP: `true`) | bool |
| `KLOG_DEMO` | `IS_DEMO` | `false` | bool |
| `KLOG_DEMO_EMAIL` | `DEMO_EMAIL` | `demo@example.com` | One address |
| `KLOG_DEMO_PASSWORD` | `DEMO_PASSWORD` | `demo1234` | At least 8 characters; public by design, not a secret |
| `KLOG_DEMO_RESET_CRON` | `DEMO_RESET_CRON` | `0 */2 * * *` | Must parse (section 8.2) |

- Fixed values of `config/klog.php` (`email_code_ttl` 10, `recovery_code_count` 8, `max_attempts` 5,
  `decay_minutes` 10, chunk limit 500, 14 fetch and screenshot attempts) are constants next to the code that uses
  them, with a comment naming the PHP source.
- Secrets are `secret.Value`: `String`, `LogValue`, `MarshalJSON` and `GoString` all print `[redacted]`; `Reveal`
  is called only in `secret`, `mail` and `app` (`archtest`). The environment of child processes is built from
  scratch, so no `KLOG_*` value reaches ffmpeg or Chromium.
- `os.Getenv` and `os.Environ` appear only in `cmd/klog` and `cli`.

---

## 8. Background work

### 8.1 Jobs

```sql
CREATE TABLE jobs (
  id INTEGER PRIMARY KEY,
  kind TEXT NOT NULL,                -- 'optimize_media' | 'chromium_check'
  payload TEXT NOT NULL,             -- JSON
  state TEXT NOT NULL CHECK (state IN ('queued','running','done','failed')),
  attempts INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL,
  run_after INTEGER NOT NULL,
  started_at INTEGER, finished_at INTEGER,
  last_error TEXT,
  created_at INTEGER NOT NULL
);
CREATE INDEX jobs_ready ON jobs (state, run_after, id);
```

| Kind | Replaces | Attempts, timeout | On final failure |
|---|---|---|---|
| `optimize_media {media_id}` | `Jobs/OptimizeMedia.php` (tries 2, timeout 1200 s) | 2, 1200 s; each ffmpeg run 600 s | `processing_status = failed`, as `OptimizeMedia::failed` |
| `chromium_check` | `InstallScreenshotsJob`, `UninstallScreenshotsJob` (planned difference 2) | 1, 120 s | Status `failed` with the message |

- `jobs.Enqueue(ctx, tx, kind, payload)` takes the caller's transaction, so a media row and its job commit
  together.
- One worker goroutine. Claim in a `Write`: oldest `queued` row with `run_after <= now` becomes `running`,
  `attempts + 1`. Run with the kind's deadline. Then `done`, or `queued` again immediately (Laravel's database queue
  retries without backoff), or `failed` plus the kind's failure hook. A panic is recovered and counts as a failure.
- The screenshot status keeps PHP's key, shape and lifetime. PHP keeps it in the cache, never in `app_settings`
  (`ScreenshotFeatureService.php` lines 12, 69, 122 to 130; the project CLAUDE.md lists it under `AppSetting`,
  which is wrong): Go stores `kv["screenshots.install.status"]` = JSON `{state, message, action,
  state_changed_at}` with a one-hour expiry, written on every state change (`markStatus`). A missing or expired
  row reads as `{"state":"idle","message":null,"action":null}`. "stuck" is derived as PHP does (queued over 300 s,
  running over 900 s), logged once per `state_changed_at` through a second `kv` row with the same one-hour expiry.
  Reserving the slot (`tryReserve`) is one `Write` that reads the row and writes `queued` unless a non-stuck
  `queued` or `running` state is there.
- The outcome of the last Chromium check is separate and persistent: `kv["screenshots.chromium_check"]` = JSON
  `{ok, checked_at, path, version, message}`, no expiry. `GET /settings/screenshots/status` answers `{"status":
  {...}, "installed": bool, "enabled": bool}` as PHP, where `installed` now means "that record says ok" (planned
  difference 2) and `enabled` follows `ScreenshotFeatureService::isEnabled`: a missing `screenshots_enabled` row
  means enabled.
- Crash: `serve` first takes an exclusive `flock` on `data/klog.lock` (refusing to start when another server holds
  it), and only then treats `running` rows as stale: requeued if attempts remain, else failed with the hook. A
  conversion works only inside `data/tmp/convert/<job id>/` (9.5), which the startup sweep removes.

### 8.2 Scheduler

A 5-field cron parser (numbers, `*`, lists, ranges, steps; fuzzed) and one goroutine that wakes at each minute
boundary of the app clock and runs the due tasks one after another, each with `recover` and a log line. The
scheduler never runs two tasks at once and never overlaps itself; a missed minute is not replayed. Times are UTC.

| When | Task | Condition | PHP source |
|---|---|---|---|
| 01:00 | Fetch clipping content, limit 10 | not demo | `routes/console.php`, `FetchClippingContent.php` |
| 02:00 | Capture screenshots, limit 10 | not demo, enabled (a missing `screenshots_enabled` row means enabled), last Chromium check ok | `routes/console.php`, `ScreenshotClippings.php` |
| 03:00 | Upload cleanup: incomplete sessions created more than the TTL ago lose chunks and row; completed sessions older than 7 days lose their row, and with D9 also their assembled file (none of them was attached, since attach consumes the row); without D9, the row only, as PHP | always | `routes/console.php` lines 41 to 57 |
| 03:30 | Prune expired remembered devices | always | `TwoFactorService::pruneExpiredRememberedDevices` |
| 04:00 | Purge expired invites | always | `UserInviteService::purgeExpired` |
| 04:30 | Housekeeping: expired sessions, expired `kv` rows, `done`/`failed` jobs older than 7 days, `data/tmp` entries older than a day (Chromium profiles left by a crash) | always | Laravel's session lottery and cache expiry |
| `KLOG_DEMO_RESET_CRON` | Demo reset | demo only | `DemoReset.php` |

Heavy programs never overlap: `proc`'s gate is an exclusive `flock` on `data/heavy.lock` (non-blocking attempts
every 250 ms until the context ends), taken by ffmpeg (worker), Chromium (scheduler, check job) and the CLI commands
that run them beside a live server (`klog clippings screenshot`, `klog screenshots check`). A lock file rather than
an in-process semaphore, so those CLI runs share it. Database writes are serialized by the single writer anyway.

### 8.3 Shutdown

`http.Server.Shutdown` returns when its context expires even though handlers are still running, and it cancels no
request context; `Server.Close` does not wait for handlers either. Long handlers are normal here (media streams,
100 MiB uploads, no write timeout). So `serve` builds the server with a `BaseContext` derived from a cancellable
root context, and `web.Server` counts in-flight requests in a `sync.WaitGroup` (2.2). On SIGTERM or SIGINT
(`signal.NotifyContext`), in this order:

1. Call the `stop` function `NotifyContext` returned, so a second signal kills the process at once.
2. `http.Server.Shutdown` with a 20 s deadline (no new connections, so no new jobs). If it times out: `Close` (drops
   the connections), cancel the base context (handlers see `r.Context()` done), and wait on the in-flight group
   for up to 5 s more.
3. Cancel the scheduler and the worker together and wait up to 5 s: a running child process group is killed; the
   running job goes back to `queued` without spending its attempt, written with `context.WithoutCancel` plus a
   5 s timeout (a cancelled context would make `BeginTx` fail at once); a running task stops at its next context
   check.
4. Drain the error-mail queue for up to 5 s (SMTP deadlines, 9.8, make this bound real).
5. If the in-flight group is empty: `PRAGMA wal_checkpoint(TRUNCATE)`. Then close the database (`sql.DB.Close`
   waits for queries already running). With handlers still running, the checkpoint is skipped and a warning
   logged; the `-wal` file stays and SQLite recovers it at the next open.
6. Release `data/klog.lock`.

`TestServe_ShutdownWithLongRequest` keeps a media stream open across SIGTERM and asserts the sequence: the
request is cut after the deadlines, the job is requeued with its attempt refunded, and the database closes without
a panic. The deadlines add up to about 40 s. The Forge daemon must therefore wait longer before SIGKILL than supervisor's
default `stopwaitsecs` (10 s): `go/deploy/` documents the daemon entry with `stopwaitsecs=60`. Children run in their
own process groups, which supervisor's `stopasgroup` and `killasgroup` do not reach; after a SIGKILL the startup
scan of 9.7 removes them.

### 8.4 Maintenance mode

A marker file `data/maintenance`, checked at most once a second. It survives a crash. While present, every request
except `/assets/...`, the public files and `/up` answers 503 with `Retry-After: 5` (`down --retry=5`), unmatched
paths included. `klog maintenance on|off` sets it. The demo reset sets it and removes it only on success (D24).

---
## 9. Seams and outside work

### 9.1 The seams

```go
package app

type Deps struct {
    Now      func() time.Time  // production: time.Now().UTC
    Rand     io.Reader         // production: crypto/rand.Reader
    Mail     mail.Sender       // production: SMTP or log sender from config
    Runner   proc.Runner       // production: proc.Exec{}
    Resolver netguard.Resolver // production: net.DefaultResolver
    Dial     func(ctx context.Context, network, addr string) (net.Conn, error) // production: net.Dialer.DialContext
    Browser  clippings.Browser // production: clippings.Chrome (spawns through proc)
    DataDir  string
    Log      *slog.Logger
}

func ProductionDeps(cfg *config.Config, log *slog.Logger) Deps
func New(ctx context.Context, cfg *config.Config, d Deps) (*App, error) // opens roots, store, services; starts nothing
func (a *App) Serve(ctx context.Context) error                          // lock, sweep, requeue, worker, scheduler, HTTP
```

The four interfaces (the only ones in the code base):

```go
package mail
type Message struct {
    To      string
    Subject string
    HTML    string
    Text    string // empty when the PHP mailable has no text part
}
type Sender interface{ Send(ctx context.Context, m Message) error }

package proc
type Cmd struct {
    Path      string        // absolute, resolved at startup
    Args      []string
    Dir       string        // inside data/tmp
    Env       []string      // built from scratch: PATH, HOME=Dir, LANG=C.UTF-8, TMPDIR=Dir
    Timeout   time.Duration
    MaxStdout int64         // bytes kept; the rest is discarded and reported
    MaxStderr int64
    Heavy     bool          // takes the heavy-program gate, flock on data/heavy.lock (ffmpeg, Chromium)
}
type Result struct {
    ExitCode       int
    Stdout, Stderr []byte
    Truncated      bool
}
type Runner interface{ Run(ctx context.Context, c Cmd) (Result, error) }
func StartPiped(ctx context.Context, c Cmd) (*Piped, error) // Chromium only: fd 3 and 4 pipes, process group, Kill

package netguard
type Resolver interface {
    LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

package clippings
type Browser interface {
    Capture(ctx context.Context, url string, o CaptureOptions) (png []byte, err error)
    Check(ctx context.Context) (CheckReport, error) // the pipeline test behind "Check Chromium"
}
```

How `proc.Exec` runs a child (`os/exec` facts that matter here): stdin is the null device; `SysProcAttr.Setpgid`
puts the child in its own process group; `Cmd.Cancel` kills the whole group (`syscall.Kill(-pid, SIGKILL)`), since
the default cancel kills only the leader; `Cmd.WaitDelay` is 5 s, because `Wait` otherwise also waits for the
output-copy goroutines and Chromium's helpers inherit stderr; every child's work directory is under `data/tmp/`,
so its command line names that path, which the startup scan of 9.7 relies on.

Every other seam is a value: the clock (`Deps.Now`, read once per request into `rq.Now`), the random source
(`secret.Token(r io.Reader, n int)`, `secret.Digits`, `secret.UUID`), and the data folder (`DataDir`, opened once
as one `*os.Root`, 9.2). `archtest` forbids `time.Now`, `crypto/rand` and `math/rand` outside `app` and `testkit`,
`os/exec` outside `proc`, and path-based `os` file functions (`Open`, `Create`, `OpenFile`, `Remove`,
`RemoveAll`, `Rename`, `WriteFile`, `MkdirAll`) in `web`, `memories`, `media`, `clippings`, `jobs`, `auth`,
`session` and `mail`. `http.DefaultClient`, `http.Get` and `net.Dial` are forbidden everywhere except `netguard`
(which takes `Deps.Dial`) and `mail`.

`testkit` supplies: a settable clock (`Set`, `Advance`), a seeded deterministic reader, a recording mail sender (and
one that fails on demand), a scripted runner (expected command, canned result, recorded calls), a map resolver, and
a browser fake returning fixed PNG bytes. The parity suite uses the real implementations with the PHP target's
SMTP sink.

### 9.2 Data folder

```
data/
  klog.sqlite (+ -wal, -shm while running)
  klog.lock               flock held by `serve` for its lifetime
  heavy.lock              flock taken around each ffmpeg or Chromium run, by the server and by CLI commands
  maintenance             present = maintenance mode
  media/                  mirrors Laravel's storage/app/private/: media.path values are unchanged
    uploads/YYYY/MM/<uuid>.<ext>
    ...                   (screenshot paths as PHP writes them)
  chunks/<upload id>/<index>.part
  tmp/                    http/<request id>/, convert/<job id>/, chromium/<capture id>/, import/; swept at start
                          (after the leftover-process scan of 9.7)
```

`media.path` keeps PHP's values (`uploads/2026/12/<uuid>.jpg`), relative to `data/media/`, so the importer copies
files without rewriting a column (the plan's `data/media/YYYY/MM/` was an example; ground rule 6 keeps columns as
they are). Directories `0700`, files `0600`.

`app` opens the data folder once as one `*os.Root` and hands it to the services. `os.Root.Rename` resolves both
names against the same root, so every move between `tmp/`, `chunks/` and `media/` (no-JS uploads, chunk assembly,
conversion output, screenshots) is a `Rename` on that one root; the three folders are on one filesystem, so a
move is atomic. Sub-roots from `Root.OpenRoot("media")` are used only for confined reads (media serving).

### 9.3 Uploads

Contract with `resources/js/lib/chunked-upload.js` and `media-upload.js` (unchanged):

| Step | Request | Go behavior |
|---|---|---|
| Init | `POST /uploads/init` JSON `{original_filename, mime_type, total_size, total_chunks}` | Rules of `InitUploadRequest.php` in order, with hand type checks. Row in `upload_sessions` (UUID id, owner, fields, `received_chunk_indices` `[]`), `data/chunks/<id>/` created. 201 `{"upload_id": "<uuid>"}` |
| Chunk | `POST /uploads/{id}/chunk` multipart `chunk` (file `chunk.bin`) + `chunk_index`, header `X-CSRF-TOKEN` | In PHP's order (the FormRequest runs before the controller body, `UploadController.php` lines 32 to 36): owner check (403 with the FormRequest message); rules of `StoreChunkRequest.php` (`chunk` max = chunk size in KiB, `chunk_index` 0 to total-1; 422); then 409 `{"error":"Upload already complete."}` when `received_chunks` equals `total_chunks` (`UploadSession::isComplete`, not `completed_at`); then D6 (bytes already stored plus this chunk above `total_size` is 422 on `chunk`). Store `<index>.part` under `chunks/` (replacing a retried index). One short `Write` records the index once and, when that completes the set, marks the session as being assembled (a `kv` row keyed by its id, 10 minutes) so only that request assembles. Assembly runs outside any `Write` (4.1): concatenate in index order into `media/uploads/YYYY/MM/<uuid>.<ext>.tmp`, compare the size with `total_size`, rename, delete the chunk folder; a second `Write` sets `path` and `completed_at`. Answer as `UploadController::chunk`: `{received, total, complete, upload_id}`, `complete` being `isComplete` |
| Assembly size mismatch | | As PHP: remove the partial file, keep the chunks, 500 (logged at error). `received_chunks` already equals `total_chunks` while `completed_at` stays null, so every retry of a chunk gets 409 and nothing is reassembled, and the session can never be attached; the JS retries a failed chunk three times, then shows "Upload failed". Test: after a mismatch, a retry of the last chunk answers 409 |
| Cancel | `DELETE /uploads/{id}` | Owner check. Delete the chunk folder, the assembled file if any, the row. 204 |
| Attach | `uploads[]` hidden inputs on `POST /memories` | Per id, inside the memory transaction: row with that id, owner and `completed_at` not null, else 404 for the whole request (nothing written). Create the `media` row (filename = basename without extension, path, type from the MIME table, order), enqueue `optimize_media` when the MIME type needs conversion, delete the `upload_sessions` row (D9) |
| Cleanup 03:00 | | Section 8.2 |

The no-JS path (`media[]` files in the memory form) streams to `data/tmp/http/`, then moves each file into
`uploads/YYYY/MM/` inside the same request (a `Rename` on the data root, before the memory `Write`; a failed
`Write` removes the moved files), using the same `media.Store` function as assembly. Allowed MIME types and
extensions come from `MimeType.php`. The chunked path takes the MIME type the client declared at init, as PHP;
the no-JS path takes the sniffed type with PHP's audio override (`MediaStorageService::resolveMimeType`: a sniffed
`video/webm` or `video/mp4` becomes the client's `audio/webm` or `audio/mp4`), golden `mimetypes.json`.

A failed memory submit re-renders the form with `title`, `memory_date`, `content`, `tags`, `new_tags`,
`children` and `new_children` restored from old input. Uploaded files and clippings are not restored (the JS builds
those inputs), as in PHP. `TestMemoriesCreate_OldInputRestored` pins both halves.

### 9.4 Media serving

`GET /media/{filename}`: `media` row by `filename` (soft-deleted rows are 404; there is no format filter on the
parameter, as PHP), open `path` through the media root (missing file is 404), then `http.ServeContent` with:
`Content-Type` from the MIME table or `application/octet-stream`; `Content-Disposition: inline;
filename="<original_filename with \ and " backslash-escaped, other bytes raw>"` (PHP `addcslashes`, no RFC 5987
form); `Cache-Control` per D2; `Last-Modified` from the file. Any signed-in member may read any media, as PHP.
Golden `media_headers.json` covers ASCII, quotes, backslashes and non-ASCII names, ranges, `If-Modified-Since`.

### 9.5 Conversion (ffmpeg)

`media` holds a thin runner, nothing more:

```go
type Converter struct {
    FFmpeg, FFprobe string // absolute paths; empty = unavailable
    HeifDec, HeifInfo string // libheif's tools; empty when the FFmpeg engine is used
    Run    proc.Runner
    Limits ConvertLimits   // from KLOG_IMAGE_*, KLOG_VIDEO_*
}
func (c *Converter) Probe(ctx context.Context, in string) (Probe, error)
func (c *Converter) Image(ctx context.Context, in, out string) error // HEIC, HEIF, AVIF to JPEG
func (c *Converter) Video(ctx context.Context, in, out string) error // MOV, WebM to H.264 MP4
```

- Arguments, the forced demuxer, the protocol whitelist, size and dimension checks and the decision rules belong to
  the ffmpeg-media spike and start from its `media/` package, with its defaults changed to PHP's output (plan,
  "Spike results"). The engine is picked at startup by decoding a bundled HEIC: libheif plus FFmpeg, or FFmpeg alone
  from 8.1; neither works means images fail as when ffmpeg is missing. This document fixes only the frame. The one layout:
  ffmpeg reads the original where it is (`media/<path>`) and writes into `tmp/convert/<job id>/`, the job's only
  work folder; the output is then renamed on the data root to PHP's new path (same folder as the original,
  `<filename>.jpg` for images, `<filename>.mp4` for videos, `MediaOptimizationService.php` lines 64 to 65 and 96 to
  97); one `Write` updates the `media` row as PHP does (images: `path`, `mime_type`, `size`, `processing_status =
  complete`; videos: the same plus `metadata` with width, height and duration; `filename` never changes); the
  original is removed after commit when its path differs. A test asserts that `filename` is unchanged and that an
  image conversion leaves `metadata` as it was.
- Ceilings: 600 s per ffmpeg run, 1200 s per job, stderr kept to 64 KiB, output size capped through ffmpeg's own
  limit at twice `KLOG_UPLOAD_MAX_FILE_SIZE`. No `RLIMIT_AS` (it breaks ffmpeg's threads). The heavy-program gate
  means ffmpeg never runs beside Chromium. Go sets no process priority or OOM score: the standard library has no
  way to set them before `exec`, and setting them after start is racy (Linux applies nice per thread).
- ffmpeg missing: the job fails at once with a clear `last_error`; the card shows the PHP failure text.

### 9.6 Outbound HTTP (`netguard`)

- `netguard.ResolvePublic(ctx, r Resolver, host string) (netip.Addr, error)`: port of `HostValidator.php`,
  rejecting private, loopback, link-local, reserved and unspecified ranges (PHP's `FILTER_FLAG_NO_PRIV_RANGE` and
  `FILTER_FLAG_NO_RES_RANGE`, IPv4-mapped forms included), plus the CGNAT, multicast, benchmarking, documentation
  and NAT64 ranges of D25, as one CIDR list. `hostvalidator_ips.json` holds that list and a corpus of addresses
  with PHP's verdicts (from the fixed PHP when D25 is accepted); `FuzzResolvePublic` and the unit tests check both
  directions against it (if D25 is declined, only "every address PHP rejects, Go rejects", plus the allowlist
  row).
- `netguard.Client`: checks every hop, redirects included, as PHP's `PublicHttpClient` middleware does; dials only
  the addresses it checked (the equivalent of PHP's `CURLOPT_RESOLVE` pin), trying each in turn; ignores any proxy
  setting in the environment; follows at most 5 redirects; sends PHP's headers; caps the body (D4).
- URL probe (`GET /url-check`): port of `UrlCheckController.php`. The response is exactly `{"ok": bool, "status":
  int, "reason": "auth"|"unreachable"|null}` (lines 48 to 55): 2xx is ok, 401, 403 and 407 are `auth`, any other
  status or any error is `unreachable` (status 0 on error). HEAD first, GET with `Range: bytes=0-0` on 405 or 501,
  at most 5 redirects, 5 s timeout, 3 s connect, user agent `Klog/1.0 (URL check)`. The partial-URL suggestion
  (`google.com`) is computed in the browser by `resources/js/components/web-clippings.js` and stays there
  unchanged. Golden `url_check.json` has that shape.
- Content fetch (01:00 and `klog clippings fetch-content`): clippings with null content and `fetch_attempts < 14`,
  `ORDER BY id`, limit 10 (0 = all); 15 s total, 10 s connect, 5 MiB body (D4), `sanitize.Extract`, store title and
  content. As `FetchClippingContent.php` line 43, `fetch_attempts` is incremented in its own short `Write` before
  each try, whether the try then succeeds, finds no content or fails. A test asserts `fetch_attempts` is 1 after a
  successful first fetch.
- Parity: loopback targets are refused by design, so success paths are tested natively with a fake resolver and an
  in-process server reached through `Deps.Dial` (parity spike).

### 9.7 Screenshots (Chromium)

- Start from the Chromium spike's standard-library client. `clippings.Chrome` launches through `proc.StartPiped`
  with `--remote-debugging-pipe`, `--headless`, `--disable-gpu` (plan), `--user-data-dir=data/tmp/chromium/<id>`
  (fresh per capture, removed after), `--no-first-run`, `--no-default-browser-check`, downloads denied through
  CDP, and `--no-sandbox` only when `KLOG_CHROMIUM_NO_SANDBOX=true`.
- Capture: viewport 1280 x 960, PHP's user agent string, wait for network almost idle, 1000 ms delay, overlay CSS
  and the three-phase dismissal script copied verbatim from `ScreenshotService.php` (applied through
  `adoptedStyleSheets` so a page CSP cannot block them), full-page PNG. Limits: navigation 30 s, whole capture
  60 s, PNG at most 50 MiB. Tests check pixels at the bottom of a tall page (plan: above about 85,000 px the bottom
  is blank in PHP too).
- Selection and attempts as `ScreenshotClippings.php`. Without `--force`: live clippings with no live screenshot
  and `screenshot_attempts < 14`. With `--force`: every live clipping, ignoring attempts and existing screenshots.
  Both `ORDER BY id`, limit 10 (0 = all). For each: increment `screenshot_attempts` in its own short `Write`
  before the try (success or failure, line 59); with `--force`, first delete the old screenshot file and
  soft-delete its `media` row (lines 63 to 66), so a failed forced capture leaves the clipping without a
  screenshot, as PHP; then capture and store the PNG at `uploads/YYYY/MM/<uuid>.png` as a new `media` row on the
  clipping (`mediable_type = web_clipping`, `filename` the UUID, `original_filename` `screenshot.png`, `order` 0,
  as `MediaStorageService::storeScreenshotForClipping`). Test: a failed forced capture leaves no live screenshot.
- Browser discovery: `KLOG_CHROMIUM_PATH`, else the spike's `FindChromium` order with Google Chrome from apt first
  on Linux (plan). The choice, the sandbox and the process cleanup are confirmed on the server in phase 8.
- Kill: the process group on timeout or shutdown (`Cmd.Cancel`, 9.1). Leftovers after a SIGKILL of `klog` (their
  groups are not klog's, so supervisor does not reach them): at startup on Linux, before the `data/tmp` sweep, kill
  every process of the same user whose `/proc/<pid>/cmdline` names this data folder's `tmp/` path (Chromium's
  `--user-data-dir`, ffmpeg's output); the same scan runs after a capture that timed out. On macOS (development)
  there is no scan. The scan is tested on the Linux CI runner in phase 8 by killing a test server with SIGKILL
  mid-capture and starting it again.
- Capture proxy, as PHP's `ScreenshotProxy` (D14): an HTTP forward proxy in the binary, on `127.0.0.1:0`, one per
  capture. It handles plain requests and `CONNECT` tunnels, and dials through `netguard`'s dialer, whose `Control`
  hook checks the connected address against the same list (IPv4-mapped addresses unmapped first) and fails closed.
  It tries every checked address of a host and records each refusal, and for plain http whether it was a page
  (`Accept` starting with `text/html`). Chromium gets `--proxy-server=http://127.0.0.1:<port>`,
  `--proxy-bypass-list=<-loopback>` and `--force-webrtc-ip-handling-policy=disable_non_proxied_udp`. The URL is
  checked before launch. A capture that failed after any refusal, or with a refused page or frame, is skipped as
  "not a public address" (not an error, no mail); other refusals leave that piece blank. Tested with the PHP proxy
  test's host list, which becomes a golden.

### 9.8 Mail

- Transports: SMTP and log (recipient and subject only).
- `net/smtp` is frozen and has no timeouts or contexts (`smtp.Dial` calls `net.Dial` without a deadline), and a
  stalled server would otherwise hang a request handler (invite, resend, `GET /two-factor/challenge`, resend
  code) or the error-mail goroutine forever. So `mail` dials itself: `net.Dialer{Timeout: 10 * time.Second}`
  `.DialContext`, or `tls.Dialer` with that dialer for implicit TLS; then `conn.SetDeadline(now + 30 s)` for the
  whole message, `context.AfterFunc(ctx, func() { conn.Close() })`, and `smtp.NewClient(conn, host)` on the raw
  `conn` (it detects TLS by asserting `*tls.Conn`, so the connection is never wrapped). STARTTLS through
  `Client.StartTLS` when `KLOG_SMTP_TLS` asks for it or `auto` sees it offered.
- AUTH: `smtp.PlainAuth`, which refuses to send credentials without TLS unless the server name is exactly
  `localhost`, `127.0.0.1` or `::1` (`net/smtp/auth.go`, `isLocalhost`); configuration enforces the same rule
  (section 7). `net/smtp` has no `LOGIN` mechanism: phase 10 checks the production provider's EHLO `AUTH` list,
  and if `PLAIN` is missing, `mail` adds a small `LOGIN` `smtp.Auth` (about 20 lines) with a test against the
  parity SMTP sink.
- Headers are built only by `mail`: every value has CR and LF removed, display names and subjects with non-ASCII
  are encoded with `mime.QEncoding`, addresses go through `net/mail.ParseAddress`. `Date` and `Message-ID` always
  set.
- Messages, bodies rendered from `internal/mail/templates/` (golden `mail.json` from the parity SMTP sink):

| Mail | Subject | PHP source |
|---|---|---|
| Two-factor code | `<app>`, space, the character U+2014 (written `\u2014` in Go source), space, `Your verification code` | `Mail/TwoFactorCodeMail.php` |
| Invite | `You've been invited to <app>`; body with `/invites/<token>` as an absolute URL on `KLOG_URL`, `diffForHumans` and `toDayDateTimeString` of the expiry | `Mail/UserInvited.php` |
| Error | `[<app>] Error: ` plus `Str::limit(message, 80)`: when `mb_strwidth` exceeds 80, cut to display width 80 with `mb_strimwidth` (East Asian wide and fullwidth characters count 2), right-trim PHP's `rtrim` characters, append `...` | `Mail/ErrorOccurred.php` line 24 |

`mail.limitWidth` ports `Str::limit` with a width table that `tools/golden` generates from PHP's `mb_strwidth` over
every code point (`strwidth.json`, turned into Go source by `go generate`). `str_limit.json` pins examples: 50 CJK
characters give the first 40 plus `...`; 79 `a`, a space and `bc` give 79 `a` plus `...`.

---

## 10. Errors and logging

- `log/slog` with a JSON handler to stderr (Forge's daemon log). Level from `KLOG_LOG_LEVEL`. One request log line
  per request at info: method, route pattern, status, duration, user id. Paths are logged without query strings.
- A redacting handler wraps the JSON handler: attributes named `password`, `password_confirmation`,
  `current_password`, `_token`, `token`, `code`, `recovery_code`, `secret`, `cookie`, `authorization` and every
  `secret.Value` print `[redacted]`. Never logged: SQL text with arguments, request bodies, cookies, mail bodies.
  `testkit` scans captured logs in `t.Cleanup` for the test's passwords, codes, tokens and `KLOG_SECRET` and fails
  on a hit.
- Errors are wrapped with `%w` and context; handlers return them; `web.Server.fail` is the only mapping to a
  response (2.8). Expected outcomes (validation, not found, forbidden, throttled) are typed errors and log nothing
  above info. Anything else is logged at error once, at the top (handler wrapper, worker, scheduler, CLI), with the
  route or task name.
- Error mail (`mail.ErrorHandler`, a `slog.Handler` in the chain): records at error level and above go to a bounded
  queue (100; when full, dropped and counted in the next mail). One goroutine sends them. Dedupe as
  `EmailLogHandler.php` lines 37 to 59: a record whose key `error_email:<md5(message)>` is in `kv` is skipped;
  otherwise the key is set for 15 minutes after the send attempt, whether or not any send succeeded (PHP swallows
  transport failures before `Cache::put`). Records logged while sending error mail are never mailed (context flag),
  so a broken mailer cannot loop.
- Recipients, as `EmailLogHandler::sendErrorEmail` and `MaintainerResolverService.php`: first one resolved address,
  the first non-empty of `app_settings.maintainer_email`, `KLOG_MAINTAINER_EMAIL` and
  `app_settings.maintainer_email_autodiscovered` (the next one is not tried when sending to it fails). If there is
  none, or sending to it fails, the users of `getUserEmailsInOrder` in turn: `deactivated_at IS NULL AND NOT EXISTS
  (SELECT 1 FROM user_invites WHERE user_id = users.id AND accepted_at IS NULL) ORDER BY id`, which includes users
  created by `klog user create` (they have no invite row) and excludes pending invitees. The first user address
  that accepts the mail is stored as `maintainer_email_autodiscovered`. With no database (before migration), the
  env value only. Test: a CLI-created admin with no invite row and no configured maintainer receives the mail.
- Body as `emails/error-occurred.blade.php`: level name (`$record->level->name`, Monolog's enum case names
  `Error`, `Critical`, `Alert`, `Emergency`), time
  formatted `Y-m-d H:i:s T`, message, and the "Stack Trace" block when there is one. PHP fills it from an exception
  in the log context (`getTraceAsString`). Go fills it from the record's `stack` attribute when present (panics:
  the recover sites attach `runtime/debug.Stack()`), else from its `err` attribute as the wrapped error chain, one
  `errors.Unwrap` level per line; without either, the block is omitted as in PHP. The PHP test "includes stack
  trace when exception is in context" maps to a Go test logging an error with an `err` attribute.
- The error mail needs the single writer for its `kv` row, so no code logs at error inside a `Write` callback: the
  callback returns the error and the caller logs after the transaction ends (`archtest` flags `slog` error calls
  lexically inside `Write` closures).
- Panics: recovered per request (500), per job (failure), per task (logged). A panic during startup exits 1.

---

## 11. Rate limiting

All counters live in the `kv` table (`key TEXT PRIMARY KEY, value TEXT, expires_at INTEGER`), so a test fixture or a
restart sees them and nothing is cached in memory.

```go
// All take the caller's transaction (4.1): the caller opens one short Write around them.
// Reserve-before-work: a blocked key is not incremented, an allowed one is.
func Attempt(ctx context.Context, tx *Tx, key string, max int, decay time.Duration, now time.Time) (Decision, error)
// Check-then-count, for limiters PHP checks first and hits only on failure (2FA challenge).
func TooManyAttempts(ctx context.Context, q Querier, key string, max int, now time.Time) (bool, error)
func Hit(ctx context.Context, tx *Tx, key string, decay time.Duration, now time.Time) error
func ClearAttempts(ctx context.Context, tx *Tx, key string) error
type Decision struct {
    Allowed    bool
    Remaining  int
    RetryAfter time.Duration
}
```

| Limiter | Key | Limit | Where it runs | When exceeded |
|---|---|---|---|---|
| Unnamed `throttle:N,1` (demo login 10, 2FA resend 5, URL check 30) | `sha1(<user id>)` signed in, `sha1("|" + <ip>)` guest (Laravel's signature; shared across routes, D8) | N per 60 s | Pipeline step, before `guest` on `demo.login` | 429 page or JSON with `Retry-After`, `X-RateLimit-Reset`. Every response on the route carries `X-RateLimit-Limit` and `X-RateLimit-Remaining` |
| `demo-writes` | client IP | 30 per minute, demo only | Pipeline step | Same. Outside demo: no limiter and no headers (`Limit::none()`) |
| `demo-chunks` | client IP | 300 per minute, demo only | Pipeline step | Same |
| Login | as `LoginRequest::throttleKey()` (lowercased, transliterated email + `|` + ip; golden for non-ASCII) | 5 per 60 s | `auth.Login`, reserved before bcrypt (D18) | Validation error `auth.throttle` on `email` with seconds and minutes, not a 429 |
| 2FA challenge | `two_factor_challenge:<user id>` | 5 per 10 minutes | `auth.VerifyChallenge` | "Too many attempts. Please wait before trying again." on `code` |

Client IP comes from 2.6; IPv6 keys hold the full address (D17). Throttle keys are golden-tested
(`throttle_keys.json`). The bcrypt semaphore (5.6) bounds CPU regardless of limits.

---

## 12. CLI

`flag` only. One `flag.FlagSet` per subcommand. Global flag `--env-file=PATH` goes before the subcommand.

```go
package cli
type IO struct{ In io.Reader; Out, Err io.Writer; IsTerminal func() bool }
func Main(ctx context.Context, args []string, io IO) int // 0 ok, 1 failure, 2 usage
```

Every ported command prints PHP's lines in PHP's order and exits with PHP's code, so the PHP tests that assert
command output map to Go tests in `testmap.tsv`. Examples: `FetchClippingContent.php` ("All web clippings already
have content.", "Found N web clipping(s) to fetch.", per clipping "  Fetched: URL", "  No content: URL" or
"  Failed: URL", then U+2014 and the error, "Fetched F/N clippings. X failed.", "R clipping(s) still need
content."); `ScreenshotClippings.php` (the same shape with "screenshot(s)" and "Captured"); `ReindexSearch.php`
("Rebuilding search index...", "Indexed N memories."); `DeleteMemoriesCommand.php` ("No memories found matching
the criteria.", the confirmation, "  Deleted: TITLE (Y-m-d)", "Done. N memories deleted.", "Cancelled."). Go
source spells U+2014 as an escape, as for the two-factor subject (9.8). The one planned exception: `ScreenshotClippings.php`'s "Browsershot is not
installed..." error becomes the Chromium check's message (planned difference 2), still exit 1.

Password prompts turn terminal echo off in process, with the `ioctl`s of the `syscall` package (`TIOCGETA` and
`TIOCSETA` on darwin, `TCGETS` and `TCSETS` on linux, in `cli/term_darwin.go` and `cli/term_linux.go`), restoring
it on return and on SIGINT. Not `stty` through `proc`: `proc` starts children in their own process group, and a
background process group that changes terminal settings is stopped by SIGTTOU, so the command would hang.
`IsTerminal` is "the get-ioctl on stdin succeeds"; `os.ModeCharDevice` is not used, since `/dev/null` (stdin under
cron and Forge) is a character device too. When stdin is not a terminal, the password is a plain line.

| Command | Replaces | Notes |
|---|---|---|
| `klog serve` | php-fpm, `queue:work`, `schedule:work` | Flock, open and migrate, sweep `data/tmp`, requeue stale jobs, demo reset at start when `KLOG_DEMO`, worker, scheduler, HTTP. Signals per 8.3 |
| `klog user create` | `user:create` (`CreateUserCommand.php`) | Same questions, order, validation and messages. Password read with echo off (see above) |
| `klog user reset-password` | `user:reset-password` (`ResetPasswordCommand.php`) | Revocation per D7 |
| `klog user change-role EMAIL ROLE` | `user:change-role` (`ChangeUserRoleCommand.php`) | Shares `auth.ChangeRole` (last-admin guard) |
| `klog memories delete [--before=DATE] [--force] [--yes]` | `memory:delete` (`DeleteMemoriesCommand.php`) | Same confirmation text; `--yes` answers it for scripts |
| `klog clippings fetch-content [--limit=10]` | `clippings:fetch-content` | 0 = no limit |
| `klog clippings screenshot [--limit=10] [--force]` | `clippings:screenshot` | |
| `klog screenshots check` | `clippings:install-screenshots`, `VerifyScreenshotPipeline.php` | Runs the Chromium check, prints the report (planned difference 2) |
| `klog search reindex` | `search:reindex` | Recompute plus `CheckSearchIndex` |
| `klog demo reset` | `demo:reset` | Refuses unless `KLOG_DEMO=true` (exit 1, PHP's message with `klog demo reset` and `KLOG_DEMO` in place of the Laravel names). While a server holds `data/klog.lock` it prints PHP's skip warning ("Another demo:reset is already running; skipping.") and exits 0, as `DemoReset.php` lines 36 to 42 do on a held lock, so a deploy script that still calls it does not fail; the running server resets the demo itself (at start and on its schedule) |
| `klog seed` | `db:seed` | Dev seeders. Refuses on a database that has users |
| `klog import-laravel --from=DIR --to=DIR` | none | Section 14 |
| `klog backup DEST` | none | 4.6 |
| `klog maintenance on\|off` | `down`, `up` | 8.4 |
| `klog config check` | none | Effective config, redacted; nginx sizes |
| `klog version` | none | Version, Go version, module versions, schema version |

Not ported: `media:migrate-to-private` (plan), `2fa:install-authenticator`, `2fa:uninstall-authenticator`
(planned difference 1), `clippings:uninstall-screenshots` (planned difference 2). `seed` and `import-laravel`
refuse while a server holds the lock; `demo reset` skips with exit 0 (above); the user, memory, clipping and
search commands run beside a live server through the database's own locking, like artisan, and the clipping
commands take the heavy-program gate (8.2).

---

## 13. Test architecture

### 13.1 Layers

| Layer | Where | Runs against | Purpose |
|---|---|---|---|
| Unit | next to the code (`_test.go`) | functions | Ports (sanitizer, entities, cron, paginator, dates, TOTP), parsers, store queries |
| In-process feature | `web`, `auth`, `media`, ... | `testkit.App`: real store on a temp file, real handlers, fakes for the seams | Most of the 733 PHP tests |
| Goldens | `testdata/golden/*.json` | PHP output | Byte-level fidelity of ports and messages |
| Parity | `go/parity` | both targets over HTTP | Black-box equivalence, matrix, auth row effects, mail |
| Gates | `archtest`, startup checks | source and route table | Rules that keep holding after the port |
| Browser | Playwright script (plan) | both targets | JS flows |

Commands: `go test -race -shuffle=on ./...` locally and in CI, plus `go vet ./...`, `gofmt -l` (empty), CI with
`-mod=vendor`, `GOPROXY=off`, `GOTOOLCHAIN=local`. The parity job runs on Linux with both targets for every port PR
(plan phase 2 CI job). Fuzz targets run for a fixed time in a nightly job; their corpora are committed.

### 13.2 `testkit`

```go
func New(t *testing.T, opts ...Option) *App // temp data folder, migrated DB, clock at 2026-01-15 12:00:00 UTC, seeded rand, bcrypt cost 4
func WithDemo() Option
func WithConfig(fn func(*config.Config)) Option

func (a *App) Client() *Client                            // cookie jar, does not follow redirects
func (c *Client) ActingAs(u *store.User, o ...Acting) *Client // session row with auth stamp, 2FA passed unless PendingTwoFactor()
func (c *Client) Get(path string) *Response
func (c *Client) Post(path string, form url.Values) *Response // adds _token from the session
func (c *Client) Patch(path string, form url.Values) *Response // POST with _method, as the browser form does
func (c *Client) Delete(path string, form url.Values) *Response
func (c *Client) PostJSON(path string, v any) *Response        // X-CSRF-TOKEN, Accept and X-Requested-With as http.js
func (c *Client) PostMultipart(path string, parts ...Part) *Response

func (r *Response) Status(t *testing.T, want int)
func (r *Response) RedirectsTo(t *testing.T, path string)
func (r *Response) SessionHasErrors(t *testing.T, bag string, keys ...string)
func (r *Response) SessionHasNoErrors(t *testing.T)
func (r *Response) JSONPath(t *testing.T, path string, want any)
func (r *Response) Contains(t *testing.T, text string) // Blade assertSee: HTML-escaped needle
func (a *App) Mail() *MailRecorder
func (a *App) Clock() *Clock
func (a *App) Seed() *seed.Builder
func (a *App) DrainJobs(t *testing.T) // runs queued jobs to completion, like the sync queue
func (a *App) Tick(t *testing.T, at time.Time) // runs the scheduler's tasks due at that minute
func AllowStaleIndex(t *testing.T)
```

Helpers call `t.Helper()` and report with `t.Errorf` and `t.Fatalf`. No assertion or mocking library.

### 13.3 Fixtures

`seed.Builder` mirrors the Laravel factories and their modifiers (`User().Admin().Deactivated().WithEmailTwoFactor()`,
`Media().Image()`, `.Video()`, `.Audio()`, `.HEIC()`, `.MOV()`, `.Processing()`, `.Failed()`, `Memory()`,
`WebClipping()`, `Tag()`, `Child()`, `Invite()`). Builders write through `store` functions, so the search index
stays correct and `CheckSearchIndex` holds. Fixture verbs for states production code reaches only through time:
`seed.SessionsInvalidatedAt(u, t)` and `ActingAs(u, AuthAt(t))`. `archtest` allows the `session_invalidated_at`
writer constant only in `auth` and that one `seed` verb. Fake data uses a seeded generator inside `seed`, never
random per run.

### 13.4 Test names and `testmap.tsv`

- One top-level Go test per PHP `it`/`test`: `Test<PhpFileStem without "Test">_<Describe>_<It>`, both parts in
  CamelCase, e.g. `TestChunkedUpload_Init_RejectsFilesOverTheSizeLimit`. `go run ./tools/testmap skeleton FILE`
  prints the names for a PHP file.
- `go/testmap.tsv` columns: `php_file`, `describe`, `it`, `kind` (`go`, `parity`, `golden`, `dropped`), `target`
  (Go package and test name, parity case, or golden file and case), `note` (planned-difference or D-number for
  `dropped`). `archtest.TestTestmap_Complete` reads `testdata/golden/php_tests.json` (Pest's `--list-tests`
  output, written by `tools/golden`), requires exactly one row per PHP test, and parses Go test files with
  `go/parser` to prove every `go` target exists.
- PHP tests that become `dropped`: the authenticator and screenshot install and uninstall tests (planned
  differences 1 and 2), `media:migrate-to-private`, and the Vite-era leftovers if any remain.

### 13.5 Goldens

Written by PHP scripts in `go/tools/golden/` run from the PHP checkout with `php -d
pcre.backtrack_limit=1000000000`. Each file has `meta`: PHP and PCRE versions, `LC_CTYPE`, and SHA-256 of every PHP
source file it depends on. `TestGolden_SourcesCurrent` recomputes those hashes from `../` and fails when a PHP
source changed without regenerating (skipped when the PHP tree is gone after cutover; the goldens stay as fixed
data).

| Golden | Content |
|---|---|
| `routes.json` | Method, URI, name, effective middleware per route |
| `http_errors.json` | Error page texts and JSON bodies per status, with the 404 and 405 texts as templates (2.8); `Allow` lists and `OPTIONS` answers for a sample of paths |
| `validation.json` | Every form, including the inline rules of `TwoFactorSettingsController.php`: inputs, error keys in order, messages, bag |
| `trim.json`, `expects_json.json` | `TrimStrings` and `ConvertEmptyStringsToNull`; `expectsJson` per header set |
| `sanitizer.json`, `extractor.json`, `entities.json`, `strip_tags.json`, `index_text.json` | From the HTML spike's corpus and generator, after PR 49 |
| `search_match.json` | `buildMatchQuery` over the SQLite spike's `queries.json`, including NBSP, final sigma and dotted capital I |
| `bcrypt.json`, `laravel_crypt.json`, `totp.json` | From the Laravel-compat spike |
| `pagination.json`, `dates.json`, `mail.json` | Paginator grid; `diffForHumans`, `toDayDateTimeString`, formats; rendered mails |
| `slugs.json`, `ascii_en.json` | `Str::slug` over every tag name in the PHP tests plus a Unicode corpus (CJK, Greek, Cyrillic, German, Nordic, Turkish, symbols, `@`, `_`, emoji, empty and whitespace-only); the `en` transliteration map (4.5) |
| `strwidth.json`, `str_limit.json` | `mb_strwidth` per code point (as width ranges); `Str::limit(s, 80)` examples |
| `hostvalidator_ips.json` | The address deny list and a corpus of addresses with PHP's verdict (9.6, D25) |
| `assets.json`, `schema.json`, `media_headers.json`, `mimetypes.json`, `url_check.json`, `throttle_keys.json`, `php_tests.json` | As named |

### 13.6 Required named tests

`TestRoutes_Golden`, `TestRoutes_PathValues`, `TestPipeline_Order`, `TestMatrix_*` (generated),
`TestMatrix_GETHasNoSideEffects`, `TestSchema_MatchesLaravel`, `TestQueries_Prepare`, `TestQueries_SoftDelete`,
`TestStore_NestedWritePanics`, `TestStore_BackupBesideWrites` (in `storetest`), `TestAssets_VersionMatchesPHP`,
`TestAssets_SameAsPHP`, `TestTemplates_ParseAll`, `TestTemplates_EscapeEveryField`,
`TestViewModels_NoRawHTMLFields`, `TestFeed_QueryCountIsConstant`, `TestSession_LogoutRaceDoesNotResurrect`,
`TestResponseWriter_Unwrap`, `TestMemoriesCreate_OldInputRestored`, `TestInvite_ResendTwiceInARow`,
`TestDemo_Usages`, `TestDemo_Matrix`, `TestDemo_ResetGivesSameIDs`, `TestServe_ShutdownWithLongRequest`,
`TestGolden_SourcesCurrent`, `TestTestmap_Complete`, and fuzz targets `FuzzSanitize`, `FuzzExtract`, `FuzzStripTags`, `FuzzResolvePublic`,
`FuzzChunkAssembly`, `FuzzLaravelDecrypt`, `FuzzCron`, `FuzzMultipartPrefix`, `FuzzRememberCookie`.

### 13.7 Parity suite

Starts from the parity-harness spike: one instance per test (own folder, own database copy, own SMTP sink, own
port reported by the process), `Target` interface with `php` and `go`, fixtures written into the running server's
database, `requireQuiet` (no errors in the server log), `WaitFor` on the mail sink. The PHP target runs under
`php -S` (artisan serve drops custom environment variables). Normalizers: `Location` and in-page URLs to paths,
CSRF tokens, cookie names, timestamps. Differences are listed one per row in `parity/allowlist.tsv` with a D-number or
planned-difference number; an unknown difference fails. Concurrency cases assert invariants only (D18 to D20).
Specific cases required by this document: the users-row effects table (5.3), flash consumed but not shown (D11),
remember-cookie-only requests, the generated matrix, mail subjects and bodies.

---

## 14. Importer

`klog import-laravel --from=<Laravel app root> --to=<new data folder>` (package `importer`, deleted in the PR after
cutover; the last version with it is tagged).

1. Read only `APP_KEY` and `APP_PREVIOUS_KEYS` from `<from>/.env`, and the database path (`DB_DATABASE`, absolute
   or relative to `<from>`; default `storage/database.sqlite`, as `config/database.php` line 37). Never touch other
   values.
2. Refuse when `--to` has a database, or when the source app may still be running: `<from>/storage/framework/down`
   must exist (the cutover runs `php artisan down` and stops the queue worker first), and neither `<db>-journal`
   nor `<db>-wal` may exist. Laravel's SQLite uses the rollback journal (`journal_mode` is null in
   `config/database.php`), so a hot journal is the sign of a write in progress, and `immutable=1` would read such
   a file inconsistently.
3. Open the Laravel database with `mode=ro&immutable=1` (no lock or journal files appear in the source folder).
   Every text, date and datetime column is selected as `CAST(col AS TEXT)` (integer columns are read as
   integers): the driver decodes
   columns declared `datetime` into `time.Time`, and `database/sql` would format those as RFC 3339 when scanned
   into a string, silently turning `2026-01-15 00:00:00` into `2026-01-15T00:00:00Z` and breaking the text
   comparisons of 4.2. An expression column has no declared type, so the stored text comes back unchanged.
4. Create the new database through `store` migrations, then copy every domain row in one write transaction
   (`store.WriteFor`), ids unchanged, columns per section 4.3:
   - `media.mediable_type`: `App\Models\Memory` to `memory`, `App\Models\WebClipping` to `web_clipping`; any other
     value stops the import.
   - `users.two_factor_secret` and `two_factor_recovery_codes`: decrypt with the Laravel-compat spike's
     `laravelcrypt` (current key, then previous keys), re-seal as `k1:` with AAD `users.<column>:<id>`; every
     failure is reported by row and the import exits 1.
   - Passwords (`$2y$`), `remember_token` and invites copied as they are.
   - `two_factor_remembered_devices`: not copied. Browsers hold the `two_factor_remember` cookie encrypted by
     Laravel's `EncryptCookies` (web group; `bootstrap/app.php` makes no exception), so Go would hash the
     encrypted value and never match a row; every device is challenged once after cutover, which is planned
     difference 8. Laravel's remember-me cookies stop working for the same reason.
   - `app_settings`: copied as they are (the screenshot status never lived there; it was in Laravel's cache, 8.1).
   - `upload_sessions`: not copied (in-flight uploads expire within a day anyway).
   - Media with `processing_status` pending or processing get a new `optimize_media` job.
5. Copy every file a `media.path` names from `<from>/storage/app/private/` to `<to>/media/`, verifying size; files
   no row names are listed, not copied.
6. Rebuild the search index, run `CheckSearchIndex`, `PRAGMA integrity_check`, and the stored-content check over all
   memory and clipping content.
7. Print the report: per-table row counts on both sides, media files missing or extra, decrypt failures, stored
   content that failed the check (row ids), users with 2FA. Exit 0 only when counts match and nothing failed.

Tests (plan "Importer tests"): PHP seeds, the importer converts, PHP serves the original and Go the import; row-level
equality per domain column, comparing the stored bytes of both sides (read as text with `CAST`) and pinning literal
Laravel strings such as `2026-01-15 00:00:00`; Laravel passwords verify; Laravel 2FA secrets and codes work; search
lists match; running twice, onto a non-empty target, without the `down` marker or beside a `-journal` file
refuses.

---

## 15. Demo mode

All demo behavior asks one value, `demo.Policy`, built from config. `TestDemo_Usages` (archtest) fails when a
package other than those listed below calls it, or when `config.Demo` is read outside `demo` and `app`.

```go
package demo
type Policy struct{ /* on, email, password, resetCron */ }
func New(c config.Demo) Policy
func (p Policy) On() bool
func (p Policy) Banner() Banner                 // zero when off
func (p Policy) LoginAccount() (email, password string, ok bool)
func (p Policy) MaxUploadSize(normal int64) int64
func (p Policy) ScreenshotsAllowed() bool       // false when on
func (p Policy) ContentFetchScheduled() bool    // false when on
func (p Policy) ResetSchedule() (string, bool)
```

| Behavior | PHP source | Go place |
|---|---|---|
| Banner on every page | `components/demo-banner.blade.php` | `web.Page.Demo` |
| One-click login, offered only when the account exists | `Auth/DemoLoginController.php`, login view | `web.demoLogin`, `web.showLogin` |
| Settings changes blocked | `BlockInDemo.php` | Pipeline step from `Route.Demo`; startup check that every unsafe `/settings/` row is `DemoBlock` |
| Write and chunk throttles | `AppServiceProvider.php` | Throttle step, active only when `On()` |
| Smaller upload cap | `config/klog.php` | `MaxUploadSize`, used by config defaults and the upload form |
| Screenshots forced off | `ScreenshotFeatureService.php`, `routes/console.php` | Scheduler and settings page through `ScreenshotsAllowed` |
| Content fetch not scheduled | `routes/console.php` | Scheduler table |
| Reset on a cron and on every deploy | `routes/console.php`, `DemoReset.php`, Forge deploy script | Scheduler entry; `serve` resets at start in demo mode, so the demo deploy script restarts the daemon instead of calling `klog demo reset` (which, beside a running server, only warns and exits 0, section 12) |
| Demo data | `DemoSeeder.php`, `database/seeders/demo-assets/` | `seed.Demo`, assets embedded in `seed` |

Reset (`app.ResetDemo`, which owns the worker and the maintenance flag, calling `seed.WipeAll` and `seed.Demo`):

1. Refuse unless demo is on. An in-process mutex stops overlapping resets.
2. Pause the worker and cancel its running job (its child process group is killed; the job is requeued with
   `context.WithoutCancel`, and the wipe removes it anyway), then wait for the worker to be idle, bounded by the
   process kill plus `WaitDelay`. This comes before maintenance, so a long `optimize_media` run (up to 1200 s)
   never keeps the public demo on a 503 page.
3. Maintenance on.
4. In one `store.WriteFor`: delete every domain row plus `sessions`, `kv` and `jobs`, and delete the
   `sqlite_sequence` rows of the domain tables. PHP rebuilds with `migrate:fresh`, which restarts every
   `AUTOINCREMENT` id, so the seeded demo always has the same ids (`/settings/users/{id}`, delete forms); deleting
   the sequence rows gives Go the same.
5. Empty `data/media/` and `data/chunks/`; run `seed.Demo` (copies the embedded photos into `uploads/YYYY/MM/` and
   writes rows through `store`, content through the same `<p>` wrapping as `DemoSeeder::paragraphs`);
   `CheckSearchIndex`.
6. Maintenance off; resume the worker.

Any failure leaves maintenance on, logs at error (so it is mailed) and returns (D24). `TestDemo_ResetGivesSameIDs`
resets twice, with a memory and a user added in between, and compares every id. `TestDemo_Matrix` runs the
generated route matrix with demo on.

---

## 16. Dependencies

`go/go.mod` direct requirements (two, plan):

| Module | Version | Why |
|---|---|---|
| `github.com/ncruces/go-sqlite3` | v0.39.0 (embeds SQLite 3.55.0; re-checked before cutover, plan) | SQLite with FTS5, no cgo |
| `golang.org/x/crypto` | current at phase 3 | bcrypt only (HKDF, AES-GCM, HMAC are in the standard library) |

Indirect, pulled by the driver: `github.com/ncruces/go-sqlite3-wasm/v6`, `github.com/ncruces/julianday`,
`golang.org/x/sys`.

Nested modules, never in the app's `go.mod`: `go/tools/htmloracle` (`golang.org/x/net/html`), `go/tools/moderncdb`
(`modernc.org/sqlite` v1.64.0, the fallback driver's conformance run).

Rules: `go.mod` has `go 1.27` and a `toolchain` line pinned to the patch release CI uses; `go/vendor/` is committed
and builds use `-mod=vendor` with `GOPROXY=off` and `GOTOOLCHAIN=local`, so a build needs no network. A new module
needs the owner's approval and a screening record (the package-install gate). Updates come only as security
patches through the existing weekly routine, applied with `go get`, `go mod tidy`, `go mod vendor` in one PR.

---

## 17. Build order

Phases are the plan's; this adds what each builds and where it starts. Phases 0 to 2 (spikes, Vite removal,
harness) come first. Each feature phase begins with its parity tests passing against PHP and ends with them passing
against Go, its `testmap.tsv` rows filled, its tables in the importer, gates green, and any register row due before
it decided.

Prototype files to start from. Paths are relative to the spike archive, which is kept outside this public repository
because it holds copies of a local database (section 19). The phase that needs a file copies it into `go/` and gives
it tests there:

| Prototype | Becomes | Phase |
|---|---|---|
| `sqlite/ncruces/drv.go` | `internal/sqlite` | 3 |
| `sqlite/common/main.go`, `sqlite/php/lib.php`, `sqlite/queries.json` | `store` search SQL and MATCH builder; `search_match.json` generator | 7 (golden script in 3) |
| `html-parity/go/phpcompat/{striptags,entities}.go` | `internal/sanitize` ports | 3 |
| `html-parity/go/klog/{sanitizer,clipping_fixed}.go` | `sanitize.Memory`, `sanitize.Extract` (after PR 49) | 3 (used in 5 and 8) |
| `html-parity/go/oracle/oracle.go` | `tools/htmloracle` | 3 |
| `html-parity/{golden,corpus,entities_golden}.php` | `tools/golden` | 3 |
| `laravel-compat/gostd/secretbox/secretbox.go` | `internal/secret` box | 3 |
| `laravel-compat/gostd/totp/totp.go` | `auth` TOTP | 4 |
| `laravel-compat/goqr/qrmin/qrmin.go` (and `qrsvg.go` as reference for size attributes) | `auth.QRMatrix`, `components/qr.tmpl` | 9 |
| `laravel-compat/gostd/laravelcrypt/laravelcrypt.go`, `laravel-compat/php/gen_fixtures.php` | `importer` | 3 (skeleton), 4 (2FA columns) |
| `parity-harness/harness/*.go`, `parity-harness/parity/*_test.go` | `go/parity` | 2 |
| `chromium/a-stdlib/{cdp,capture,find}.go`, `chromium/common/{common,find}.go`, `chromium/common/suite_test.go` | `clippings.Chrome` and its tests | 8 |
| `ffmpeg-media/media/*.go`, `ffmpeg-media/tools/*.sh`, with the defaults changed to match PHP (plan, "Spike results") | `media.Converter` | 6 |

| Phase | Builds | Notes |
|---|---|---|
| 3 Foundation | `config`, `secret`, `sqlite`, `store` schema and migrations, `sanitize` ports, `validate`, `session`, `web` router, pipeline, CSRF, errors, layouts, assets, public files, security headers, `/up`, PWA routes, maintenance, client IP; `app`; `cli serve, version, config check, maintenance, backup`; importer skeleton; `testkit`, `archtest`, `storetest`; goldens for routes, errors, validation of every form, trim, assets, schema; `deploy/` files | Validation goldens for all forms now, so phases 5 and 9 start from data (risk 3) |
| 4 Auth | Login, logout, remember cookie, throttles, epoch and `Revoke`, `user-active`, deactivation, email 2FA, recovery codes, remembered devices, TOTP, invite accept, invite and resend services, user subcommands | First: the users-row effects parity cases and the matrix (risk 1). D7 decided before |
| 5 Memories | Feed, create form (no-JS path included), store in one transaction, delete, tags, children, cards, paginator, `memories delete` | D10 decided before |
| 6 Media | Media roots, serving, uploads, chunk assembly, cleanup, job worker, converter, processing states | D2, D6, D9, D29 decided before; the server's OS and media packages checked. Converter runs on the Linux server in CI before the phase closes (risk 2) |
| 7 Search | MATCH builder, filters, search page, reindex | Set comparison within near-equal score groups |
| 8 Clippings | `netguard`, URL check, content fetch, Chromium client, the capture proxy, captures, Chromium check, settings screenshot status, the leftover-process scan | D4's body cap decided before. Chromium confirmed on the server under the daemon user (risk 2); the scan tested on the Linux CI runner (9.7) |
| 9 Settings and admin | Account, password, other devices, 2FA settings and authenticator setup, app settings, screenshots section, user management | D5 decided before. Diego reviews the screenshots section |
| 10 Operations | Error mail and maintainer resolution, scheduler and its six tasks plus housekeeping, demo policy, demo reset, `klog seed`, `klog demo reset` | |

Riskiest three, in order:

1. **Authentication state** (sessions, remember cookie, epoch, client IP behind nginx). A mistake locks people out
   or lets a revoked device in, and it is invisible in normal use. Mitigation: the users-row effects table compared
   on both targets, the generated matrix on both targets, `FuzzRememberCookie`, one attach function, one stale
   predicate, one epoch writer.
2. **External programs on Linux** (ffmpeg, Chromium under a daemon user, sandbox, process cleanup). Nothing has
   run on the server yet. Mitigation: the thin runner, process groups killed as a group, the heavy-program gate,
   the startup scan for leftover children, ceilings, the spikes' suites run on the server in phases 6 and 8 before
   the phases close.
3. **Validation and form fidelity** (messages, order, bags, old input across 20 forms). Small wording drift breaks
   the parity suite everywhere. Mitigation: per-form parse functions held to `validation.json` from phase 3.

---

<!-- BEGIN CLAUDE.md: Go code conventions -->
## 18. Code conventions (copy into CLAUDE.md)

- **PHP is the reference.** Port behavior, copy, messages, form names and JSON shapes exactly; cite the PHP file in a
  comment where the port is not obvious. A PHP defect is copied or fixed in PHP first, never fixed only in Go
  (`docs/plans/go-port.md`, defects register).
- **Standard library first.** Direct dependencies are `ncruces/go-sqlite3` and `x/crypto` only. No framework, ORM,
  router, assertion or mocking library. New modules need approval.
- **Packages:** one level under `internal/`, one lowercase noun each, no `util`/`common`/`helpers`. Respect the
  import table in the architecture doc; `archtest` enforces it.
- **Handlers:** `func(w http.ResponseWriter, rq *web.Request) error`. Access, throttle, demo rule, body kind and
  binding live in the route row in `web/routes.go`, never in the handler. Return errors; never write an error
  response yourself.
- **Forms:** one struct and one parse function per form, rules in PHP's declared order, messages from `validate`.
- **SQL:** constant strings in `store` only, `?` parameters, writes only inside `store.DB.Write` (`*store.Tx`).
  Soft-deleted tables filter `deleted_at IS NULL` unless the name ends in `WithTrashed`. Timestamps are TEXT
  strings via `store.FormatTime`. Every order has a final `id` tie-break.
- **Write callbacks are short:** no bcrypt, SMTP, child process, outbound HTTP, client-sized file copy, response
  writing, error-level log or nested `Write` inside one; hash, send or copy first, then write. Never hold the
  bcrypt semaphore across a `Write`.
- **Trusted HTML** is `sanitize.HTML`; `template.HTML` appears nowhere else. Templates get view models with ready
  path strings; no `route` function.
- **Seams:** time from `rq.Now` or the injected clock, randomness from the injected reader, programs through `proc`,
  outbound HTTP through `netguard`, files through `*os.Root`. No `time.Now`, `crypto/rand`, `os/exec`,
  `http.DefaultClient` elsewhere.
- **Secrets** are `secret.Value`; never log passwords, tokens, codes, cookies, SQL arguments or bodies. Never log at
  error inside a write transaction.
- **Demo** behavior goes through `demo.Policy` only.
- **Tests:** one top-level test per PHP test, named `Test<PhpFile>_<Describe>_<It>`, a row in `go/testmap.tsv` for
  each. Use `testkit` and `seed` builders; plain `t.Errorf`/`t.Fatalf`. Run `go test -race -shuffle=on ./...`,
  `go vet ./...`, `gofmt -l .` before every commit.
- **Goldens** come only from PHP via `go/tools/golden`; never edit one by hand. Regenerate when
  `TestGolden_SourcesCurrent` says a PHP source changed.
- **Assets:** edit CSS and JS in the PHP tree and run `go run ./tools/syncassets` until cutover.
- **Errors:** wrap with `%w` and context; a typed error for expected outcomes; log once at the top.
<!-- END CLAUDE.md: Go code conventions -->

---

## 19. Open questions (decided here so work can start; the owner may overrule)

| Question | Working decision until answered | Needed by |
|---|---|---|
| Fix-first answers for D2, D4 (body cap), D5, D6, D7, D9, D10, D29, D30 | Each row's "Decision" column; the "If declined" column applies on a no | The phase in the row |
| Fix the empty-slug tag collapse (D27) in PHP before the port, or after cutover | Copy now, candidate after cutover | Phase 5 |
| Chromium sandbox default and a separate OS user for Chromium | Sandbox on (`KLOG_CHROMIUM_NO_SANDBOX=false`), same OS user as `klog` | Phase 8, on the server |
| Production and demo time zone | UTC, as `config/app.php` | Phase 5 (dates on cards) |
| Cloudflare ranges in `KLOG_TRUSTED_PROXIES` on the demo | Added on the demo only, listed in its env file | Phase 10 |
| Who runs backups and how often | `klog backup` from a Forge scheduled job nightly (to a dated name, since it never overwrites), plus `data/media/` and the secret in the existing backup | Cutover |
| Forge daemon stop timeout | `stopwaitsecs=60` (8.3), set when the daemon is created | Cutover rehearsal (demo) |
| Screenshots settings design | Status badge, enable switch, "Check Chromium" button and its report; enabling before a passed check starts a check, with the flash "Screenshots enabled. Checking Chromium now." (2.1, row 34); Diego reviews | Phase 9 |
| ffmpeg arguments, forced demuxer, limits | ffmpeg-media spike, with PHP's output (plan, "Spike results") | Phase 6 |
| Durable home for the spike prototypes | Archived on Diego's machine outside the repository (sources, logs and results; no databases, samples or binaries). Not pushed: the repository is public and the spikes hold copies of a local database | Done |
| ncruces locking and crash safety on Linux CI | Run `storetest` and the concurrency tests on the Linux CI runner in phase 3; modernc is the fallback | Phase 3 |
