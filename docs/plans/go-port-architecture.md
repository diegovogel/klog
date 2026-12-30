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

Ground rule: PHP is the reference, and Go matches its observable behavior. A Go-only difference is allowed only
when it is one of the plan's planned differences, when a PHP fix lands first (a row whose Decision is "Fix in PHP",
with a phase, after which nothing differs), or when PHP leaves the outcome undefined: races between parallel
requests (D18 to D20, D35, D56 to D58), where parity asserts the invariant only. Every other defect is either copied, or
fixed in PHP first (with a PHP test, deployed) and then ported. "If declined" says what Go does when the owner says
no to a PHP fix, and it is always "Copy" (D36, D41 and D67, whose PHP behavior Go could not copy, are settled). D68 to D73, D77 to D79, D83, D88, D93 to D96 are Go-only differences that wait on the owner (section 19); once decided, they join these exceptions or are ported. D75 is one the owner accepted (2026-12-17). Rows marked "plan"
are already decided by the plan's "Found in PHP, copied as it is".

This document cannot list every framework detail. The parity suite is the final judge: a difference it finds that
this document missed is settled by the same rule (copy PHP, fix PHP first, or a race row), and a register row is
added then.

| # | Behavior in PHP | Evidence | Decision | Before phase | If declined |
|---|---|---|---|---|---|
| D1 | Clipping extractor kept attributes on entity-encoded tags (stored XSS) | `WebClippingContentService.php`, PR 49 | Fixed in PHP (PR 49). Goldens come from the fixed PHP | done | n/a |
| D2 | Media served with `Cache-Control: public` (`response()->file()` builds a public `BinaryFileResponse`) | `MediaController.php` | Fixed in PHP before phase 6 (branch `fix/media-before-go-port`). Was: send `private`. Built: `MediaController::show` calls `setPrivate()` on the `BinaryFileResponse` (a `Cache-Control` entry in the headers array does not work: the constructor calls `setPublic()` after the headers). With `Last-Modified` present Symfony prints exactly `private`, on the 200 and the 206 alike, which `MediaControllerTest` pins. Go sends the same (9.4) | done | n/a |
| D3 | Security proposal F3 ("log out other devices keeps remember-me alive") | `vendor/.../SessionGuard.php` `userFromRecaller`, `logoutOtherDevices` | **Not a defect.** Laravel's recaller cookie carries a hash of the password hash, and `logoutOtherDevices` rehashes the password, so every other device's remember cookie stops matching. Go reproduces this (section 5) | n/a | n/a |
| D4 | Content fetch reached private, loopback and link-local hosts, and read unbounded bodies | `WebClippingContentService.php` | Fixed in PHP. Host check: PR 53 (`PublicHttpClient`). Body cap (branch `fix/clipping-limits`): 5 MiB of decoded bytes per hop, redirect bodies included; a longer page is refused, not cut (title and content null, the attempt counted, no error log). Go uses `netguard` and ports the cap | done | n/a |
| D5 | Authenticator setup and confirm do not require the password step | `TwoFactorSettingsController.php` (`showAuthenticatorSetup`, `confirmAuthenticator`) | Fixed in PHP (phase 9a). `enable` with `authenticator` gives the session a new id, forgets the old setup secret and stores `two_factor_setup_authorized_at`; setup and confirm require it to be at most 600 seconds old, else redirect to settings with the error flash `Enter your password again to set up an authenticator app.`; confirm forgets both. Ported in phase 9 | done | n/a |
| D6 | Chunk bytes are not bounded by `total_size` | `StoreChunkRequest.php` | Fixed in PHP before phase 6 (branch `fix/media-before-go-port`). Was: in `UploadController::chunk`, under a per-session lock, reject a chunk when the other stored parts plus this chunk exceed `total_size` (422 on `chunk`). Built: after the unchanged 409 check, the request takes the `upload:<id>` lock of the file cache store (`Cache::store('file')`, shared by every FPM worker; 60 s lifetime, so a killed request cannot wedge a session) and waits for it at most 10 s, then fails with `LockTimeoutException`, a 500 the upload script retries. Under the lock it reads the row again: a set another request completed meanwhile is the 409 `{"error":"Upload already complete."}`, and a row a cancel deleted meanwhile is the 404 whose message names no id (`No query results for model [App\Models\UploadSession].`, with `APP_DEBUG=false`; the binding's miss names the id). The size check sums the `*.part` files in the chunk folder, recorded or not (another request may have stored one without recording its index yet), except the part this chunk replaces, plus this chunk; above `total_size` it is a 422 `{"message":"The uploaded chunks exceed the file's size.","errors":{"chunk":["The uploaded chunks exceed the file's size."]}}`. Storing the part and recording its index stay under the lock; only the request whose index completed the set assembles, after the lock is released. PHP tests: a chunk past the declared size, a retried first chunk, a part stored but not recorded, the 409 and the keyless 404 met under the lock, and a chunk that waits out a held lock (a 500, nothing stored or recorded). Pest cannot run two requests at once; phase 6's Go tests `TestUploads_OverlappingChunks` and `TestUploads_ParallelChunksBoundedByTotal` will cover it. Go matches the re-check, both answers and the message (9.3) | done | n/a |
| D7 | `user:reset-password` changes the password without bumping the session epoch or cycling `remember_token` | `ResetPasswordCommand.php` | Fixed in PHP (phase 4a). Was: same revocation as the web password change | done | n/a |
| D8 | Unnamed `throttle:N,1` routes share one counter per user (`sha1(user id)`) | Laravel `ThrottleRequests::resolveRequestSignature` | Copy (never weaker than separate buckets) | n/a | n/a |
| D9 | One completed upload can be attached to many memories; a `DELETE /uploads/{id}` after attach deletes the attached media file; the 03:00 cleanup deletes old completed sessions' rows but never their files | `MediaStorageService::attachUploadSessions`, `UploadController::cancel`, `routes/console.php` lines 53 to 56 before the fix | Fixed in PHP before phase 6 (branch `fix/media-before-go-port`). Was: attaching deletes the `upload_sessions` row in the same transaction, so a second attach or a cancel is 404; the 03:00 cleanup also deletes the assembled file unless a `media` row (soft-deleted ones included) has that path. Built: `attachUploadSessions` deletes each session's row once its media row exists, inside the `memories.store` transaction (a failed store keeps the row), so the same id attached again, in the same request or a later one, is a 404 for the whole request. `UploadController::cancel` takes the same `upload:<id>` lock as a chunk (10 s wait, then a 500, which the script ignores), deletes the row first and touches files only when it deleted exactly one row; otherwise an attach won the race and the answer is the 404 naming no id. It keeps the assembled file while a media row, soft-deleted included, uses its path, since sessions attached before the fix kept their rows for up to 7 days and for types that are not converted the session path is the live media file. The 03:00 cleanup moved to `UploadCleanupService` (rows walked with `eachById`: `each` pages with OFFSET and skipped rows past 1,000 while deleting), which deletes a completed session's file under the same path guard. PHP keeps two races. The cleanup's path check, then an attach of a session older than 7 days commits, then the file is deleted; the upload script never attaches a session that old, and Go closes it in one `Write` (9.3). And assembly runs after the completing chunk releases the lock, so a cancel can land while it runs: assembly then fails on a removed part (a 500; its partial file is removed, D146) or finishes and updates a row that is gone (0 rows, no error), and that file stays with no row naming it, which the cleanup never finds. The upload script only cancels after the completing chunk answered, so only a hand-made client gets there, and it costs that member's own disk; Go's assembly removes such a file and answers the keyless 404 (phase 6). PHP tests: the claim, a second attach, a cancel after attach, a cancel of a session attached before the fix, a cancel that loses to an attach, a cancel while a chunk holds the lock, and the cleanup of used, trashed-used, unused and recent completed sessions. One `UploadCleanupService::deleteFiles` removes a session's files for both the cancel and the cleanup. Go-only: the cleanup skips, for the next run, a session whose mutex stays held for the whole wait or whose completing chunk is still assembling it (races whose outcome PHP leaves undefined), and a row whose id is not a UUID (only an import can hold one) loses only its row (9.3) | done | n/a |
| D10 | `POST /memories` is not a transaction: a bad upload id gives 404 after the memory row exists, and that memory is never indexed | `routes/web.php` lines 121 to 164 | Fixed in PHP (PR 61). Was: wrap in `DB::transaction`, with a test that counts memories after the 404. Go creates the memory in one write transaction. Built: `OptimizeMedia` is dispatched `afterCommit` (the sync queue in tests would otherwise run it inside the transaction), so PHP writes the job row just after the commit, where Go writes it in the same `Write`; a direct `media[]` file written before a rollback is deleted (`DB::afterRollBack`), and Go likewise leaves no stored file behind when its `Write` fails | done | n/a |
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
| D21 | Restoring a trashed `Tag` (from `new_tags` on `POST /memories`, through `Tag::findOrCreateByName`) does not reindex the other memories pivoted to it | `Tag.php` lines 35 to 51, no observer on `Tag` | Fixed in PHP (PR 61). Was: restoring a trashed tag reindexes the tag's other live memories, with a PHP test. Built as a `restored` event in `Tag::booted`, so a hand restore reindexes too, not only `Tag::findOrCreateByName`. Go ports it: restore exactly as PHP (lookup by slug including trashed rows, restore) and reindex those memories in the same transaction, so the index invariant of 4.5 holds. Visible only when those memories were reindexed while the tag was trashed, and no route trashes a tag (only hand edits do). No Go code path soft-deletes a tag; one added later reindexes the affected memories | done | n/a |
| D22 | `back()` trusts any `Referer` host; Symfony also accepts `X-HTTP-Method-Override`, `_method` in the query string, and any `_method` value: `_method=GET` routes a POST as a GET, which skips CSRF, and a value that is not all letters throws `SuspiciousOperationException` (a 400) | `UrlGenerator::previous`, Symfony `Request::getMethod` | Fix in PHP: `back()` uses the `Referer` only when it is same origin (else the session's previous URL, else `/`); `X-HTTP-Method-Override` is ignored; `_method` overrides only a POST, is read only from a urlencoded or JSON body (never the query string or a multipart part: no app form sends one there), and applies only when, trimmed as `TrimStrings` trims input, it is `PATCH`, `PUT` or `DELETE` (Symfony's `setAllowedHttpMethodOverride`; the PHP test pins `_method=%20DELETE%20`), any other value being ignored, so `_method=GET` can no longer skip CSRF and no `_method` gives a 400; a POST with `_method=DELETE` to a route without DELETE answers 405 as now. Each with a PHP test. Go ports the fixed rule on every POST row (2.4) | 3 | Copy |
| D23 | Laravel's `Hash::check` throws on `$2a$` hashes (500) | parity spike F2 | Go writes `$2y$` only | n/a | n/a |
| D24 | Demo reset failure leaves the site in maintenance mode | `DemoReset.php` | Copy (a restart of `serve`, or `klog demo reset` with the server stopped, clears it; the cron does not retry) | n/a | n/a |
| D25 | `HostValidator` accepted CGNAT (`100.64.0.0/10`, also Tailscale's range), multicast (`224.0.0.0/4`, `ff00::/8`), benchmarking (`198.18.0.0/15`), the documentation ranges and NAT64 (`64:ff9b::/96`, which can embed `127.0.0.1`) as public | `HostValidator.php` before PR 53 | Fixed in PHP (PR 53): one list, `HostValidator::NON_PUBLIC_SUBNETS` (branch `fix/clipping-limits` added `192.0.0.0/24`, `3fff::/20` and `5f00::/16`). `netguard` uses the same list; `hostvalidator_ips.json` is generated from PHP and checked in both directions | done | n/a |
| D26 | Stored memory and clipping content is printed raw (`{!! !!}`) whatever it contains | `memory-card.blade.php` lines 11 and 40 | Fixed in PHP (PR 61). Was: the memory card gets the stored-content check of 3.3: content that passes is printed raw, the rest is escaped and its row logged at warning, with a PHP test. Go ports it. Everything the app writes passes (fuzz property), so only hand-edited or legacy rows change; the importer report lists them before cutover. Built: an end tag's token ends where a browser's tokenizer ends it (a quote after `=` in its junk carries it past any `>`), so junk whose quote is still open at the end of the content fails; to keep the fuzz property, the sanitizer and the extractor now keep only an end tag's name (Go ports both) | done | n/a |
| D27 | Tag names that transliterate to nothing (`日本` and `東京` both give `""`) all get the slug `""`, so every such name after the first resolves to the first tag | `Tag.php` lines 30 and 38, `Str::slug` | Copy (the `slugs.json` golden pins it); candidate after cutover | n/a | n/a |
| D28 | Chunked uploads stored the client's MIME type; FFmpeg and Imagick chose a decoder from the contents | `UploadController.php`, `MediaOptimizationService.php` before PR 52 | Fixed in PHP (PR 52): `MimeType::resolve` sniffs the assembled file, decoders are pinned. Go sniffs and pins the same way (9.3, 9.5) | done | n/a |
| D29 | Video conversion keeps location metadata, ignores rotation when applying the 1080 px limit, outputs 10-bit H.264 for HDR, fails on odd sizes and on an `apac` first audio track; multi-image HEIC converts a non-primary image | ffmpeg-media spike, `MediaOptimizationService.php` | Fixed in PHP before phase 6 (branch `fix/media-before-go-port`). Was: fix in PHP, one row each in the PHP tests. Built (video): `MediaOptimizationService::optimizeVideo` runs the argument list Go's converter runs (the owner's choice), so both apps write the same bytes on one FFmpeg build: `-nostdin -hide_banner -nostats -loglevel error -timelimit 3600 -threads 2 -codec_whitelist <decoders> -max_pixels 35389440 -protocol_whitelist file -f <demuxer> -i file:<in> -map 0:v:<n> [-map 0:a:<n>] -sn -dn -map_metadata -1 -map_chapters -1 -vf scale=W:H:out_range=tv[,zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=mobius,zscale=t=bt709:m=bt709:r=tv],setsar=1,format=yuv420p -c:v libx264 -crf <crf> -preset <preset> -threads 2 [-color_primaries bt709 -color_trc bt709 -colorspace bt709] [-c:a aac -b:a 128k [-ac 2]] -t 10801 -movflags +faststart -f mp4 -y file:<out>` (`VIDEO_DECODERS` in the PHP file is the decoder list). The probe reads every stream (`-v error -protocol_whitelist file -f <demuxer> -show_streams -show_format -of json file:<in>`, 60 s timeout). It has no `-max_pixels`: with it, ffprobe 6.1.1, 8.0.1 and 9.1 exit 1 on an H.264 MOV whose header says 8194x4320, and report 0x0 for such an MJPEG stream in Matroska, so the pixel refusal below would never fire (owner question from the 6a review). `out_range=tv` pins limited range: without it FFmpeg 8.0.1 keeps a full-range source (MJPEG, some Android phones) full range, written as `yuvj420p` with `color_range=pc`, where 6.1.1 converts it; a limited-range or untagged source converts to the same bytes with or without it. The video stream is the first that is not cover art, or a later one marked default when the first is not; the audio stream is the first in a codec on that list by the same rule (an iPhone `apac` track is skipped), and when the file has audio but none decodable it converts without sound and logs the warning `Video for Media #<id> has no decodable audio track; converted without sound` with the codecs. The size is the displayed size (sides swapped for a quarter-turn display matrix, and an anamorphic width squared first: 720x480 at 32:27 gives 852x480) fitted to `video_max_dimension` on the long side, both sides even; a portrait phone video (1920x1080 rotated) becomes 608x1080, accepted by the owner. HDR (PQ or HLG) is tone-mapped to BT.709 when the FFmpeg lists `zscale`, else converted to 8-bit without tone mapping, keeping the source tags; `zscale` is asked once per FFmpeg path per process, so an FFmpeg upgrade needs a queue restart (the deploy's `queue:restart`). The scale comes before the tone mapping, so the float work runs at the output size on the 1 vCPU server; the spike measured the other order, and real HDR phone samples converted on the server are the owner's check before phase 6 closes. Refused before the encode: `No video stream`, `Video is <w>x<h>, more than 8192x4320 pixels`, `Video is <n> s long, more than 10800 s`; after it, `The video file ended prematurely: <stderr>` (a truncated WebM exits 0 with a shorter video; the output is deleted) and `Video is longer than 10800 s` (the length checked before the encode is the larger of the format's and the picked stream's, and a file that states neither, such as a browser recording, is encoded up to `-t 10801` and refused when the output runs past 10800 s, so a longer video is never saved cut short; the output is deleted). `-max_pixels` drops a frame over 8192x4320 that the stream header did not declare, while FFmpeg still exits 0. Built (image): `convertImage` reads `FORMAT:<path>[0]`, the primary image; ImageMagick 6 and 7 both converted the last image of a multi-image HEIC before (an animated AVIF made by FFmpeg read as one image with or without `[0]`, so no AVIF difference). The PHP test builds its fixture with `heif-enc`, finds the second item id from the `iinf`, `iref` and `pitm` boxes and patches `pitm` in place, so it runs only where `heif-enc` and `heif-info` work (CI). Phase 6's Go `Converter.Video` runs the same arguments (`TestVideoArgs_MatchPHP` pins the same `-vf` strings as the PHP test) and `Converter.Image` converts the primary image | done | n/a |
| D30 | The authenticator setup page may print text or fail instead of showing a QR code; no test covers it | `AuthenticatorService::generateQrCodeSvg`, laravel-compat spike (source reading only). Source reading at 5.0.5 and 6.0.1 (spike README, Part 4): `outputBase64` is left true, so the page prints a data URI as text, and the SVG has no size rule. Not run | Check on a PHP install with the add-on. If broken, fix in PHP with a test | 9 | Copy |
| D31 | A deactivated user's login is answered at once, with no bcrypt and no timebox; a missing user gets the 200 ms timebox but no bcrypt. Response time tells which emails have an account | `LoginRequest::authenticate` (deactivated check before `Auth::attempt`), `SessionGuard::attempt`, `EloquentUserProvider::validateCredentials` | Fixed in PHP (phase 4a). Was: every failure (missing user, deactivated user, wrong password) runs one bcrypt comparison inside the 200 ms timebox of `SessionGuard::attempt`, with a PHP test. Go ports it | done | n/a |
| D32 | PHP's runtime limit `max_file_uploads=20` (the default under FPM and `php -S`) silently drops file parts after the 20th, so the app's own "You may upload a maximum of 20 files." rule never fires in production and the extra photos are lost without a message | `StoreMemoryRequest.php` (`media` max 20), PHP's `max_file_uploads` | Fixed in PHP: `max_file_uploads = 100` in the Forge PHP-FPM pool and the CLI on both servers (2026-12-16) and in the parity target's `php -S`, so Laravel's rule answers. PHP then still drops file parts past the 100th silently and answers the 20-file message. Go does the same, with no ceiling of its own and no 413: it spools the first 100 file parts whatever their field, ignores any file part past the 100th, and stops parsing after PHP's `max_multipart_body_parts` (default `max_input_vars` + `max_file_uploads`, so 1,100 parts); validation then sees the files, so 21 to 100 `media[]` files get the 20-file message. The bytes are bounded by `KLOG_MAX_REQUEST_SIZE` anyway (2.5). | done | n/a |
| D33 | CSRF is the token alone: a cross-origin request carrying a valid token is accepted; Laravel also sets an `XSRF-TOKEN` cookie and accepts an `X-XSRF-TOKEN` header, which nothing in the app uses after PR 50 | Laravel `ValidateCsrfToken` (`handle`, `getTokenFromRequest`, `addCookieToResponse`) | Fix in PHP: the app's subclass of `ValidateCsrfToken`, put in its place in the `web` group, answers 419 (`TokenMismatchException`) to an unsafe request that fails the header check of Go's `http.CrossOriginProtection` (`Sec-Fetch-Site` not `same-origin` or `none`; without it, an `Origin` whose host, as Go's `url.Parse` reads it, is not the raw `Host`; either forgiven when `Origin` is exactly `APP_URL`'s origin, Go's one trusted origin), sets no `XSRF-TOKEN` cookie, and reads the token only from `_token` and `X-CSRF-TOKEN`, each with a PHP test. Go ports it (section 6) | 3 | Copy (token alone, after the body is parsed; `XSRF-TOKEN` cookie and `X-XSRF-TOKEN` header kept) |
| D34 | Resending an invite shows a mail failure's own message (Symfony Mailer's text) under `invite` and logs nothing; a first invite shows a fixed text and logs the failure | `UserManagementController::resendInvite` (catches `RuntimeException`, which Symfony's `TransportException` extends) | Fixed in PHP (phase 4a). Was: `resendInvite` reports a mail failure and shows the invite failure text ("Could not send the invitation. Check the mail configuration and try again."), keeping the three refusal messages, with a PHP test. Go ports it (5.5) | done | n/a |
| D35 | The invite mail is sent inside the transaction that writes the stub user and the invite, so no other request sees the stub user while it sends, and a failed send rolls the `users` and `user_invites` id sequences back | `UserInviteService.php` lines 27 to 38 and 132 | Go writes first and undoes on a failed send (5.5), keeping SMTP out of the single writer. Under parallel requests two outcomes differ: while the mail sends, other requests can see the stub user, and when another row took a higher id meanwhile the `sqlite_sequence` values are not put back. A race between parallel requests (ground rule above): parity asserts the invariants only, one user per email and the loser's invite never usable. So a second click while the first still sends is told the address is taken, also when that send then fails and removes the user | n/a | n/a |
| D36 | A path with a malformed percent escape (`/%zz`) reaches Laravel, decodes to itself (valid UTF-8, so `ValidatePathEncoding` lets it pass) and gets the 404 page; Go's `net/http` answers a plain-text 400 while reading the request, before any handler | Laravel `ValidatePathEncoding`; `net/http` `conn.serve` (`url.ParseRequestURI` fails) | Decided in phase 3 (2026-12-15): Cloudflare, in front of both sites, answers `/%zz` with its own 400 page before the request reaches nginx (checked with a public request to production and the demo; a normal missing page still reaches the app's 404). nginx answers it too, with its own 400, before any `location` (checked with `go/deploy/nginx-klog.conf` on nginx 1.30; it rejects the escape while parsing the URI, whatever the upstream, so PHP-FPM behind nginx never sees it either). Production is the same under either app, so the parity suite skips the case as transport-level (an allowlist row of the normalization kind, citing D36). No PHP change. Only if neither Cloudflare nor nginx sits in front of the app does this row reopen: then fix in PHP to answer `net/http`'s plain-text 400 | done | n/a |
| D37 | Overlapping chunk requests for one upload session (a retry overlapping a slow request) can lose an index or assemble twice: the controller reads `received_chunk_indices`, appends and writes it back without a lock, then assembles whenever the refreshed row looks complete | `UploadController.php` lines 49 to 63 before the fix | Go records the index atomically and marks the assembly in `kv` (9.3, 4.4), so no index is lost and one request assembles. D6's PHP fix (before phase 6) closes this race in PHP too with its per-session lock, so D37 is no longer a race row: the parity case `TestUploads_SequentialRetries` asserts exact outcomes (a retried chunk, chunks out of order, a retry after completion; each answer, the indices and one assembled file) on both targets, and the parallel cases stay native (`TestUploads_OverlappingChunks`, `TestUploads_ParallelChunksBoundedByTotal`), since `php -S` serves one request at a time. Done in phase 6 | done | n/a |
| D38 | Laravel's global `HandleCors` answers CORS preflights and adds CORS headers on the paths of the framework's default `config/cors.php` (`api/*`, `sanctum/csrf-cookie`), though the app has no API and no such routes: `OPTIONS /api/x` with `Access-Control-Request-Method` gets a 204 with CORS headers, even during maintenance (it runs before that check), where any other unknown path gets the 404 page | `Foundation/Configuration/Middleware.php` `getGlobalMiddleware`, `Http/Middleware/HandleCors.php` | Fix in PHP: remove `HandleCors` from the global middleware in `bootstrap/app.php`, with a PHP test that `OPTIONS /api/x` with `Access-Control-Request-Method` gets what any unknown path gets. Go has no CORS step | 3 | Copy (a CORS step on those paths, as `HandleCors`) |
| D39 | A captured screenshot had no size limit: a full-page PNG of any size was stored as media | `ScreenshotService.php`, `MediaStorageService::storeScreenshotForClipping` | Fixed in PHP (branch `fix/clipping-limits`). Was: fix in PHP. Built: `ScreenshotService::capture` deletes a PNG over 50 MiB and fails, so the attempt counts, the error is logged and no media row is made; it also removes what a failed capture left behind. Go ports it (9.7) | done | n/a |
| D40 | A device that signs in during the second of a revocation by another session survives it: `StampAuthCreatedAt` stamps `auth.created_at` = now + 1, `EnsureUserActive` treats a session as stale when `auth.created_at <= session_invalidated_at`, and a revocation (password change, log out other devices, deactivate) during second S stores S, so S + 1 <= S is false. The + 1 is there to keep the acting session, but it keeps every session created in that second | `StampAuthCreatedAt.php`, `EnsureUserActive::sessionPredatesInvalidation`, `AccountSettingsController.php` (`addSecond()`), `User::deactivate`; `LoginController`, `DemoLoginController` and `InviteController` re-stamp `now + 1` after `regenerate()` | Fixed in PHP (phase 4a). Was: an integer epoch. A migration adds `users.session_epoch` (unsigned integer, not null, default 0). The `Login` listener (every path, the recaller included) stores as `auth.epoch` the `session_epoch` of `$event->user`, the row whose password hash or remember token was just checked (loaded by `retrieveByCredentials` or `retrieveByToken`), never a later read: a revocation that commits between the check and a later read would hand a session authenticated by the old password or remember cookie the new epoch; with the checked row's value that session dies at its next request. Each revocation (and `user:reset-password`, D7) increments `session_epoch` in the same update that writes `session_invalidated_at` (still written, now informational), in a transaction, and stores the new value, read back in that transaction, as the acting session's `auth.epoch`. `EnsureUserActive` treats a session as stale when its `auth.epoch` is below `session_epoch`; a session without `auth.epoch` (created before the deploy) is judged by the old timestamp rule, so the deploy revives no revoked session. PHP tests: a session created in the same second as another session's revocation dies, the acting session survives, a login racing a revocation keeps the checked row's epoch and dies at its next request, a pre-fix session is judged by the old rule. The fallback is removed in a later PHP release once `SESSION_LIFETIME` has passed since the deploy. Go ports it (5.3) with no fallback, since Laravel's sessions are not imported (section 14). A stale session is ended with `logoutCurrentDevice()`, never `logout()`, so the remember token the acting device keeps is not cycled by the next request of a device it logged out; Go ends it the same way | done | n/a |
| D41 | Under production's default `pcre.backtrack_limit` (1,000,000), the clipping extractor's regular expressions (title and content) gave up on some pathological pages: `preg_match` failed or `preg_replace` returned null, and the clipping lost its title or text, or kept the whole page as text, where Go's RE2 port extracts it. The goldens are written with the limit raised, so they show the intended output | `WebClippingContentService.php` (`extractTitle`, `extractContent`), phase 3 sanitizer check (three corpus pages, 12 cases) | Fixed in PHP (branch `fix/clipping-limits`). Was: fix in PHP. Built: `extractText` runs both extractors with `pcre.backtrack_limit` raised to 1,000,000,000 (set and restored around them), and the patterns stop at the first tag that never ends, or has no end tag after it (`(*COMMIT)`), so a hostile page takes linear time with or without PCRE's JIT. PHP tests cover both. Go ports the extractor as it is (no limit to copy) | done | n/a |
| D42 | Laravel 12's default `local` disk has `'serve' => true`, so the framework registers `storage.local` (`GET /storage/{path}`) and `storage.local.upload` (`PUT /storage/{path}`) for signed temporary URLs the app never makes: `GET /storage/x` answers a JSON 404 with an empty message, `POST` a 405 (`Allow: GET, HEAD, PUT`), `OPTIONS` a 200, where any other unknown path gets the 404 page | `config/filesystems.php` (`disks.local.serve`), `FilesystemServiceProvider::serveFiles`, `php artisan route:list` | Fixed in PHP (phase 4a). Was: `'serve' => false` on the `local` disk, with a PHP test that `/storage/x` gets what any unknown path gets. Go has no such routes (`TestRoutes_Golden` skips the two rows until then) | done | n/a |
| D43 | A `Range` request that could not be satisfied (an asset or a media file) answered 416 with an empty body but `Content-Length` equal to the whole file's size | `BinaryFileResponse.php` (`prepare`) | Fixed upstream in Symfony 7.4.27, which sends `Content-Length: 0` and also answers 416, not the full 200, to `bytes=<past the end>-` and `bytes=-0`. `web/static` sends the same | done | n/a |
| D44 | Fields that a rule assumes are strings reach PHP code typed `string` when sent as arrays: `current_password[]=x` on the account, password, log-out-other-devices and two-factor forms ends in a `TypeError` (500 and an error mail) instead of a 422. On `POST /memories` the 500s come from list fields sent as a scalar or empty (null after `ConvertEmptyStringsToNull`), not from array-shaped entries (`clippings[0][]=x` and `uploads[0][]=x` already get the url and uuid messages): `clippings=x` and `clippings=` fail in `prepareForValidation` (`array_filter`), `uploads=x` and `uploads=` in the after hook (`count`), and `new_children=` and `new_tags=` pass `nullable`, `array` and then fail in the route (`foreach` over null, an `ErrorException`). `children=` and `tags=` already worked (`collect(null)` is empty) | `UpdateAccountRequest.php`, `UpdatePasswordRequest.php`, `LogOutOtherDevicesRequest.php`, the two-factor requests (`current_password` rule, `Hash::check`), `StoreMemoryRequest.php` (`prepareForValidation`, the after hook), `routes/web.php` (`memories.store`) | Fix in PHP: add `string` (or `array` with element rules) ahead of each rule, so the request gets the validation message, each with a PHP test. Go ports the fixed forms. Fixed in PHP for the memory form (PR 61): `prepareForValidation` filters `clippings` only when it is an array, the after hook counts `media` and `uploads` only when each is an array, and the route reads `clippings`, `new_children` and `new_tags` with `?? []` and attaches uploads only when `uploads` is an array. A scalar answers "The clippings field must be an array." (and the same for `uploads`, `new_children`, `new_tags`), and null in any list field means none, so the memory is stored (`StoreMemoryRequestTest`, "rejects scalar clippings and uploads with a validation message" and "stores the memory when list fields are sent empty"; `validation.json` cases `clippings scalar` to `new_tags scalar`). Settings forms fixed in phase 9a: `bail` and `string` ahead of each `current_password` rule (`string` alone is not enough, since Laravel goes on to the next rule), with the array cases in `validation.json`. Ported in phase 9 | done | n/a |
| D45 | Old input that is an array where a template prints a string field ends in a `TypeError` in `htmlspecialchars` (500 and an error mail) on the next page: `email[]=a` on `POST /login` fails the string rule, and the following `GET /login` is a 500. `old('name')` on the invite page and the `old()` fields of the settings forms have the same shape | `resources/views/auth/login.blade.php` line 39 (`old('email', ...)`), `accept-invite.blade.php`, `settings/partials/*.blade.php` | Fix in PHP: print `old()` of a string field only when it is a string. Login fixed in phase 3 (`AuthTest`, "should render an empty email field when the old email is an array"); Go's `OldView.Get` prints "" for an array, and "Stay logged in" follows PHP's truthiness of `old('remember')` (a non-empty array is checked). The invite page fixed in phase 4 (`InviteControllerTest`, "renders an empty name field when the old name is an array"). The settings forms get the same fix in phase 9, with a PHP test. Settings forms fixed in phase 9a. Ported in phase 9: print with `.Old.Get`, not `.Old.String` (a number or boolean prints, as in PHP), and where PHP writes `old($key, $default)` test that the key is present, not that the string is empty. The role select compares with `===`, so only a string may select | done | n/a |
| D46 | PHP parses a whole multipart body before Laravel runs, so the CSRF decision reads the last `_token` text part and `TransformsRequest` counts every text part's key before routing. Go reads a multipart body in two stages (2.5) so a gate that refuses the request never makes it spool the files sent after `_token`: it re-checks a `_token` text part met after the gates, and counts the keys as the parts are read. The outcomes differ only for bodies a browser never sends: a `_token` text part after a file part that follows an earlier passing `_token`, when a gate answers first (Go answers the gate's 302, 401, 403, 404 or 429; PHP answers 419), and multipart text keys over 20 MiB (PHP answers 413 before routing; Go answers the 413 once those parts are read, so a 404, a 405 or the cross-origin 419 comes first, and so does a gate's answer when the keys follow a file part after `_token`) | `rfc1867.c`, `VerifyCsrfToken::getTokenFromRequest`, `TransformsRequest::cleanArray`; 2.5 | Owner to decide (phase 3, open in section 19): keep the two-stage read, which no form submit can tell apart, or read the whole multipart body before routing, which is exact and spools files before the gates | 3 | Read the whole multipart body before routing |
| D47 | `rfc1867.c` accepts an empty multipart boundary (`Content-Type: multipart/form-data; boundary=`): the delimiter is a bare `--` line, and any `\n--` in a part's data ends that part. RFC 2046 needs 1 to 70 characters, and Go's `mime/multipart` refuses an empty boundary ("boundary is empty"), so Go reads no part and the input is the query alone, as for a missing boundary (2.5). No browser sends one | `rfc1867.c` (`multipart_buffer_new`, `find_boundary`), `mime/multipart` `NextPart`; `TestInput_MalformedMultipartKeepsTheQuery` ("an empty boundary", skipped on Go) | Owner to decide (phase 3, open in section 19): keep Go's refusal, or write a part reader of its own for this one shape | 3 | Copy (a part reader of its own for this one shape) |
| D48 | `updateRole` and `deactivate` catch `\RuntimeException` inside their transaction and show its message under `role` or `deactivate`, unreported. A `QueryException` (a `RuntimeException`) such as SQLite's "database is locked" therefore shows SQL text to the admin and is never logged; D34 fixed the same pattern in `resendInvite` only. `user:change-role` does the same: it prints any `RuntimeException`'s message as its refusal (exit 1) | `UserManagementController::updateRole`, `::deactivate`, `ChangeUserRoleCommand.php` | Fixed in PHP (phase 9a). `LastAdminException` carries the two refusals; anything else is reported and shows `Could not change the role. Try again.` or `Could not deactivate the user. Try again.`, and `user:change-role` catches only that exception. Ported in phase 9. Of two requests that run at once, PHP's loser gets the fixed text ("database is locked") where Go's gets the refusal or succeeds: parity asserts that one active admin remains. `klog user change-role` (phase 4) already prints only the last-admin refusal as PHP's line | done | n/a |
| D49 | The 04:00 purge keeps a stub user only when it has memories, counted with `withCount('memories')`, which applies `SoftDeletingScope`: a stub user whose only memories are trashed counts 0, and `$user->delete()` then hits the `ON DELETE RESTRICT` foreign key of `memories.user_id`. `purgeExpired` has no transaction or catch, so that invite is already deleted, the user stays, and the exception ends the loop: later expired invites wait for the next day | `UserInviteService::purgeExpired`, `add_user_id_to_memories_table` migration (`restrictOnDelete`) | Go counts every memory row, trashed included (`store.UserMemoryCount`), so it keeps that user without an error and goes on with the loop; the users and invites left for that invite are PHP's. Why: PHP's exception is an accident of the foreign key, and copying it would stop the purge of every later invite for a day. Owner to decide (open in section 19); suggested PHP fix: `withCount(['memories' => fn ($q) => $q->withTrashed()])` | 4 | Copy |
| D50 | The invite mail's link is `route('invites.show', $token)`, not a signed URL, so in a web request it takes the current request's root (the scheme and `Host` Laravel sees after trusted proxies), and `APP_URL` only in the console. A request that reaches the app under another `Host` mails a link to that host | `UserInviteService.php` (`route()`), `Mail/UserInvited.php` | Go builds the link from `KLOG_URL` + `/invites/{token}` always. Why: a forged `Host` header can then never point an invite at another site; the two agree whenever the site is reached at its configured address, which is how both are deployed. The mail footer uses `config('app.url')` in both. Owner to decide (open in section 19) | 4 | Copy |
| D51 | Login's `rehashPasswordIfRequired` saves the new hash unguarded (`UPDATE users SET password = ?, updated_at = ? WHERE id = ?`), so a password change that commits between the login's check and the rehash is overwritten with a rehash of the old password | `SessionGuard::rehashPasswordIfRequired`, `EloquentUserProvider::rehashPasswordIfRequired` | Go's rehash UPDATE also matches the hash that was verified (`WHERE password = <old hash>`), so a password changed meanwhile is never overwritten (5.3). Why: the outcome differs only under a concurrent password change, and PHP's undoes that change. Owner to decide (open in section 19) | 4 | Copy |
| D52 | `Hash::check` throws (a 500) on a stored hash that `password_get_info` does not report as bcrypt (`$2a$`, `$2b$`, or anything that is not a bcrypt hash: "This password does not use the Bcrypt algorithm."), on login and on recovery codes; D23 covers the writes | `BcryptHasher::check` (`verify` on, the framework's default `hashing.php`), `TimingSafeUserProvider`, `TwoFactorService::verifyRecoveryCode` | Go compares as `password_verify` does: any bcrypt prefix verifies, any other value is a mismatch, and the request answers as for a wrong password or code. Why: only hand-edited or foreign rows hold such a value (Go and PHP write `$2y$` only), and a 500 with an error mail tells the user nothing. Owner to decide (open in section 19) | 4 | Copy |
| D53 | A login or two-factor attempt that ends in an exception (a 500) is not counted by the throttle: PHP counts after the check fails (`RateLimiter::hit` after `Auth::attempt` returns false; the challenge hits after `verify` returns false) | `LoginRequest::authenticate`, `TwoFactorChallengeController::verify` | Go reserves the attempt before the check (D18), so an attempt that ends in a 500 is counted too. Why: the reservation is what keeps parallel requests under the limit, and only a server fault (or D52's hashes in PHP, or an authenticator user without a secret) ends in a 500. Owner to decide (open in section 19) | 4 | Copy |
| D54 | A request that never resolves the user (a `Public` row such as `/offline`, or a 419 before the `auth` middleware) but carries a valid remember cookie still stores that user's id in `sessions.user_id`: the database session handler asks the guard for the id when it saves, and the guard then reads the recaller cookie. The session holds no `login_web_*` key, so the next request is a guest's | `DatabaseSessionHandler::addUserInformation`, `SessionGuard::user` | Go writes `sessions.user_id` only in `Store.Login`, so such a session row has no user. Why: storage only, nothing reads `user_id` to authenticate, and the row is a guest's on both sides (`TestAuth_RememberCookieOnlyNeverReachesOffline`, `TestAuth_RememberCookieNotReadBeforeCSRF`). Owner to decide (open in section 19) | 4 | Copy |
| D55 | A revocation that keeps the acting session (password change, log out other devices) writes the new epoch to that session unconditionally, so a request that passed `EnsureUserActive` before another revocation of the same user committed (the `current_password` bcrypt check runs in between) revives its session, and its password is written after the other one | `AccountSettingsController.php`, `User::revokeSessions` | Go moves the kept session only from the epoch just before the revocation (`UPDATE sessions ... WHERE auth_epoch = new - 1`); otherwise `Revoke` returns `session.ErrEpochMoved`, the `Write` rolls back and nothing is written; phase 9 answers it as the kick (`TestRevoke_StaleKeptSessionStaysDead`). Why: a session a revocation ended must stay ended, and this is the same rule that already refuses keeping another user's session. Owner to decide (open in section 19) | 9 | Copy |
| D56 | Two parallel submits of one valid emailed code in one session both pass: `verifyEmailCode` reads the cached hash, checks it, then forgets it, so both requests see it (PHP: both `302 /`) | `TwoFactorService::verifyEmailCode`, `TwoFactorChallengeController::verify`, manual QA of phase 4 (b3.py, five trials) | Go spends the code in one `Write` (read, constant-time compare, delete), so the second request finds no code: it answers as a wrong code (`302` back to the challenge, an `errors` flash, one counted attempt) while the session keeps `two_factor_ok` from the first, which the second request's save cannot clear whichever commits last (D58). A sequential resubmit answers the same on both. A race between parallel requests (ground rule above): the invariant is that the session passes once and nothing else changes; the user lands on `/` and the challenge page, which would show the flash, redirects home. Parity asserts the invariant only | n/a | n/a |
| D57 | A login with "remember me" whose user had no `remember_token` writes a fresh one unconditionally (`ensureRememberTokenIsSet`), so a revocation that cycled the token (deactivate, reset-password) while the login ran its bcrypt is overwritten, and the login's remember cookie signs in again once the user is reactivated | `SessionGuard::login`, `ensureRememberTokenIsSet`, `cycleRememberToken` | Go fills the token only while it is still empty; when the fill loses to the revocation the login sets no remember cookie (`TestLogin_RememberRacingDeactivationDiesAfterReactivation`). A race between parallel requests (ground rule above): the invariant is that a cookie issued across a revocation never signs in afterwards. Parity asserts the invariant only | n/a | n/a |
| D58 | A session save writes the whole payload (`DatabaseSessionHandler::write`, `Session\Store::save`), last writer wins, so a request on the same session that loaded it before the challenge passed (a slow `GET /two-factor/challenge`, a parallel failed submit) and saves after the pass drops `two_factor_confirmed`: the spent code is gone and the session is at the challenge again | `DatabaseSessionHandler::write`, `performUpdate`, `TwoFactorChallengeController::verify`, `EnsureTwoFactorChallenge` | Go's save never clears a stored `two_factor_ok` (`two_factor_ok = MAX(two_factor_ok, ?)`); nothing clears it on the same session id, in PHP or in Go. A logout or kick deletes the row. A Go login makes a new row without the pass, while PHP's `regenerate(true)` would carry `two_factor_confirmed` over, which cannot happen because every login route is behind `guest` (`TestSession_StaleSaveKeepsTwoFactorPass`, `TestTwoFactorChallenge_StaleSaveKeepsThePass`). A race between parallel requests (ground rule above): the invariant is that a passed challenge stays passed for that session. Parity asserts the invariant only | n/a | n/a |
| D59 | Old input of the wrong shape makes `GET /memories/create` a 500 (and an error mail) on the page after a failed submit: an array `title`, `memory_date` or `content` (`htmlspecialchars` on an array), a scalar `children` (`in_array` on a string), a scalar `tags`, `new_children` or `new_tags` (`foreach` over a string), an array element in `new_children` or `new_tags` (`htmlspecialchars`), and null in `children`, `tags`, `new_children` or `new_tags` (a list field sent empty beside a field that fails) | `memories/create.blade.php`, `components/child-selector.blade.php`, `components/tag-input.blade.php` | Fixed in PHP (PR 61), as D45. Was: a string field prints `old()` only when it is a string, else ""; `memory_date` falls back to today only when the old value is absent (null prints ""); `children`, `tags`, `new_children` and `new_tags` are read only when they are arrays, and only their string or integer elements are used (`CreateMemoryTest`, "renders the create form when old input has the wrong shape", 13 cases). Go ports the fixed form | done | n/a |
| D60 | A compact numeric `memory_date` passed `date` (strtotime reads `20260114` as 2026-01-14) but Eloquent's `datetime` cast stores a numeric value as a Unix timestamp, so the memory was dated `1970-08-23 11:48:34`. Other accepted forms were stored by their own rule (`2026-1-5` as `2026-01-05 00:00:00`, `2026-01-10 10:00 +05:00` as `2026-01-10 10:00:00` with the offset dropped) | `Model::fromDateTime`, `asDateTime` | Retired by D67: `date_format:Y-m-d` refuses every one of these forms, so none is stored and nothing is copied. Had D67 been declined: Copy, with Go porting the storage rule from golden `memory_dates.json` | n/a | n/a |
| D61 | `memory:delete` iterated with `$query->each()` (offset pages of 1,000 ordered by id) while it deleted, so past 1,000 matches each later page skipped the rows that had moved up: one run deleted about half and reported that count | `DeleteMemoriesCommand.php` | Fixed in PHP (PR 61). Was: `$query->lazyById()` (`DeleteMemoriesTest`, "deletes every matching memory when more than a thousand match": of 1,001 memories, 1,000 were deleted before the fix). Go deletes every match in id order | done | n/a |
| D62 | `media[]` and `uploads[]` positions were the request's array keys: `media[foo]` was a `TypeError` (`storeFile(int $order)`, a 500), `uploads[foo]` stored `order = 'foo'` in an integer column, and gaps (`media[5]`) kept the gap | `MediaStorageService::storeForMemory`, `attachUploadSessions` | Fixed in PHP (PR 61). Was: iterate `array_values(...)`, so `order` is 0, 1, 2 in request order for each list (`CreateMemoryTest`, "numbers media from zero whatever the field keys"; `validation.json` case `media keyed`). Go numbers each list from 0 | done | n/a |
| D63 | A memory whose `memory_date` is NULL (only a hand edit or an old row) makes the feed a 500 (`toDateString()` on null in the card) and `memory:delete` crash on its output line | `memory-card.blade.php`, `DeleteMemoriesCommand.php` | Copy (plan): Go answers 500 on the feed (the card's date is required) and the CLI exits 1 with the same exception text. The CLI deletes that memory before it fails (PHP deletes, then formats the line), so earlier memories and that one are gone and later ones stay; only the "all" scope reaches it, since `NULL < x` matches nothing under `--before`. The importer report (phase 11) lists such rows | n/a | n/a |
| D64 | The card prints a clipping's URL into `href` through Blade's `e()` only: `<a href="{{$webClipping->url}}">`. `(`, `)`, `'`, spaces and non-ASCII stay as they are (`Foo_(bar)?a=1&amp;b=&#039;x&#039;`), and a URL with another scheme stays clickable, `javascript:` included. Only a hand-edited or imported row can hold one (`url:http,https` guards the form). `html/template` would print `Foo_%28bar%29`, `caf%c3%a9`, and `#ZgotmplZ` for `javascript:`, `ftp:` and the like: a Go-only difference, which the ground rule above does not allow | `components/memory-card.blade.php` line 17 | Copy (plan): Go builds the whole anchor with `sanitize.Link(href, text string) sanitize.HTML`, so the bytes equal Blade's. Candidate after cutover: link only `http`/`https` URLs, in PHP first | n/a | n/a |
| D65 | `memory:delete --before=X` binds X against `memory_date`, which Laravel declared `date`, so SQLite gives the column NUMERIC affinity and converts a bound text that reads as a number before comparing. `--before=2024`, `--before=20240601`, `" 3"`, `3.5`, `3e0` therefore match nothing ("No memories found matching the criteria.") while `2024-06-01` compares as text. Go's `0001_init.sql` declares the column `TEXT` (plan, "Schema decisions"), where `'2023-05-01' < '2024'` is true: the same command would delete every memory dated before 2024 | `DeleteMemoriesCommand.php` line 21, `2026_02_13_023826_add_memory_date_to_memories.php` | Copy (plan): `store.MemoriesForDelete` returns no rows when `before` is a numeric literal by SQLite's affinity rule (optional surrounding whitespace, optional sign, digits with an optional fraction or a fraction alone, optional exponent; hex is not numeric), pinned by `memory_dates.json`. Copied too: a `--before` that is neither a date nor a number (`--before=garbage`, `--before=yesterday`) compares as text in both, and every `Y-m-d` text sorts below a letter, so it selects every memory. Candidate fix in PHP: validate `--before` as `Y-m-d` | n/a | n/a |
| D66 | `GET /?page=N` with N from 922337203685477582 to `PHP_INT_MAX` (it passes `FILTER_VALIDATE_INT`) is a 500 when at least one memory exists: `forPage` computes `($page - 1) * 10` as a float and `offset()`'s `(int)` cast warns ("The float 9.223372036854776E+18 is not representable as an int, cast occurred"), which Laravel turns into an `ErrorException`. With no memories, `paginate` never calls `forPage` and the page is the empty state. N = 922337203685477581 is the empty state either way. `GET /search?page=N` is the same, the count being of the matches | Laravel `Builder::paginate`, `forPage`, `offset` | Copy (plan): `store.FeedPage` returns an error (500) when `total > 0` and `(page-1)*perPage` overflows int64, before any query with that offset; it never wraps | n/a | n/a |
| D67 | The `date` rule read whatever timelib reads, so a hand-made `memory_date` such as `10 January 2026`, `2026-01-10 +1 hour`, `2026-01-10 first day of next month` or `@1700000000` was stored (as `2026-01-10 00:00:00`, `2026-01-10 01:00:00`, `2026-02-01 00:00:00`, `2023-11-14 22:13:20`). Go's `validate/date.go` reads only numeric forms and refused these with "The memory date field must be a valid date." The gap is from phase 3; phase 5 is the first place where it decides whether a row is written | `StoreMemoryRequest.php` `memory_date` rule | Fixed in PHP (PR 61; the owner's call, 2026-12-16). Was: `memory_date` is `bail`, `required`, `date_format:Y-m-d`, `before_or_equal:today` (the form's date input always sends `Y-m-d`). `date` is dropped rather than kept beside `date_format`, and `bail` stops at the first failure: with `date` kept, `10 January 2026` passes it in PHP and fails it in Go, and without `bail`, `before_or_equal` parses a value that fails the format with `Carbon::parse`, so whether it adds a second message depends on what timelib reads. Every form outside `Y-m-d` now answers "The memory date field must match the format Y-m-d." alone, in both, which retires D60 (`CreateMemoryTest`, "accepts only a Y-m-d memory_date"; the `memory_date` cases of `validation.json`, `dates 31` to `dates 34` among them). Go ports the rule as it is | done | n/a |
| D68 | finfo (libmagic 5.46) refuses some genuine media because a stronger rule of another format matches the same bytes first: about 1 MP3 in 1,000 (a FAT or MBR boot sector), and about 1 file in 65,536 of other formats (box sizes read as other headers, two-byte tests that win a strength tie), each refused with the type message | `MimeType::resolve` over `finfo` (`MediaStorageService.php`, `UploadController.php`), libmagic's rule strengths | Owner to decide (section 19). Recommended: copy, except the rarest. As built, `media.Sniff` ports the refusals (`internal/media/refusals.go`: tar's checksum, the strong FAT, TIFF and MBR rules, the offset-0 rules that outrank a box type, the two-byte tests at MPEG frame strength), checked against finfo on 2,000 realistic files per format (golden `mimetypes.json`) and about 2.5M generated files with 0 mismatches. Left unported, each matching about 1 file in 16M or less: tests of 3 or more free bytes, rules needing 24 more bits from continuations, box sizes equal to one exact 32-bit value, and Maple's `Maple` search over 52 KB; Go accepts such a file where PHP refuses it. Why: the rest is a large part of libmagic's 3,000 rules for collisions rarer than 1 in 16M, and the file is a genuine photo, video or audio file. | n/a | n/a |
| D69 | A stored `memory_date` outside the app's own `Y-m-d H:i:s` (only a hand edit or an imported row) is read by `asDateTime` through timelib, which reads forms Go's `validate.ParseStoredDateTime` does not: month names and other textual forms, signed years, zone names and abbreviations, an `INF` or out-of-range timestamp, and an offset with one minute digit (`+05:6`, which PHP reads as +05:06). PHP prints a date on the card and on `memory:delete`'s line where Go answers 500 (the card) or exits 1 (the command); `LatestMemoryDate` (the create form's `data-latest-memory-date`) likewise | `Model::asDateTime`, `Carbon::parse`, `go/internal/validate/stored_date.go`, `date.go` | Owner to decide (section 19). Recommended: accept the gap (Go cannot read every form timelib reads). The phase 11 importer lists every `memory_date` that `ParseStoredDateTime` refuses, by memory id (section 14, step 7), so such a row is fixed before cutover. | 11 | n/a |
| D70 | Laravel declared `memory_date` as `date`, so PHP's column has NUMERIC affinity: a hand-edited or imported value that reads as a number (`20260114`, `1.7e9`) is stored as an INTEGER or REAL, which SQLite sorts below every text. The feed (`ORDER BY memory_date DESC`) puts such a memory last (before NULLs), `Memory::max('memory_date')` (the create form's `data-latest-memory-date`) ignores it unless every value is a number, and `--before` compares it as a number. Go's column is `TEXT` (plan, "Schema decisions"), so the same value is text: `'20260114'` sorts above `'2026-01-14 00:00:00'`, first under DESC, wins `MAX()`, and compares as text. The search date filters differ the same way: PHP's number is below any `from` and any `to`, Go's text compares by its characters | `2026_02_13_023826_add_memory_date_to_memories.php`, `routes/web.php` (feed, create form), `DeleteMemoriesCommand.php` | Owner to decide (section 19). Recommended: accept the gap; Go's queries stay text. The phase 11 importer lists every `memory_date` whose `typeof` in the Laravel database is not `text` (and every NULL one, D63), by memory id (section 14, step 7), so such a row is fixed before cutover. The card reads such a value as a Unix timestamp in both (`ParseStoredDateTime`), so only the order, the max and `--before` differ. | 11 | n/a |
| D71 | A JSON body's parsed values cost memory beyond its bytes, and PHP's `memory_limit` bounds them per worker, where Go has one process. Go charges each JSON value (object, array, string, number, literal) 1 KiB of `KLOG_BODY_MEMORY_BUDGET` on top of the body's bytes, about what validating it costs. The charge is reserved before the parse at its bound, 1 KiB for each place a value can start (the top level and each `[`, `,` or `:` byte), at most the whole budget, and the part above the real count is given back once parsed, so a request waiting for budget holds no parsed tree. A JSON body with more values than the budget divided by 1 KiB (262,144 at the default) is a 500 before the session (logged, no cookie, no security headers), whether or not it would decode. PHP decodes it (a 100,000-value `new_tags` body took 1.5 s and about 100 MB on the parity target) | `json_decode` in `Request::json()`, PHP's `memory_limit` | Owner to decide (section 19). Recommended: accept; no form or script sends a JSON body that large, and without the bound one request could hold gigabytes. `errJSONTooLarge` in `web/body.go`, `TestBodyBudget_JSONValuesCharged`, `TestBodyBudget_JSONReservedBeforeParse`, `TestBodyBudget_ParseReservation` | n/a | n/a |
| D72 | A NUL byte in a memory title, a tag name, a child name, or a user's name or email and the settings form fields is printed raw by Blade's `e()` (`htmlspecialchars` leaves it); Go's `html/template` escaper replaces it with U+FFFD, so the bytes differ everywhere. Browsers drop a NUL from element text but show U+FFFD for it in attribute values and in `<title>`, so the only visible difference is in text content, where Go shows a replacement character and PHP shows nothing. Only a hand-crafted request sends one: no form or browser input types a NUL. The search page echoes `q` the same way (`search_page.json`, `q=a%00b`) | `htmlspecialchars` in Blade's `e()`, `html/template`'s escaper (`htmlReplacementTable`) | Owner to decide (section 19). Recommended: accept as a Go-only planned difference; the escaper cannot be told to keep a NUL, and a page that prints U+FFFD for a forged byte shows nothing wrong. The alternative is to strip NUL on input in PHP first and port that | n/a | n/a |
| D73 | `memory:delete`'s `{--before=}` takes an optional value (`VALUE_OPTIONAL`), so a bare `--before` reads as no filter: with `-n` it deletes every memory (`--before -n` and `-n --before` alike: Symfony does not take a next token that starts with `-` as the value), and without `-n` it asks about every memory, scope "all". Verified 2026-12-16 with `php artisan memory:delete` on a scratch database through the parity harness. Go's `flag` package needs a value: a bare `--before` at the end is a usage error (exit 2, usage on stderr), and a separate value is taken whatever it is, so `--before -n` filters on the text `-n`, which matches nothing ("No memories found matching the criteria.", nothing deleted) | `DeleteMemoriesCommand.php` signature, Symfony `ArgvInput::addLongOption`, `go/internal/cli/memories.go` | Owner to decide (section 19). Recommended: keep Go's refusal as a planned difference (it never deletes where artisan deletes everything), or fix PHP to validate `--before` as `Y-m-d`, which would also settle D65's text case (`--before=garbage`) | n/a | n/a |
| D74 | `chunk_index` passes the `integer` rule with a sign (`+1`, `-0`: `filter_var` accepts one), so each named a second part for the same index (`+1.part`), counted as a new index, and assembly then missed `1.part`: a 500, a stray part in `uploads/Y/m`, the session stuck at 409. `filter_var` also accepts ` 1`, `1 ` and `\n1`, but `TrimStrings` trims them before validation, so in the HTTP stack only the signed forms reached the controller | `UploadController::chunk`, `StoreChunkRequest.php` | Fixed in PHP before phase 6 (branch `fix/media-before-go-port`). Built: the validated index is cast to an integer, and stored indices are read with `intval` (production rows hold strings, `["0","1"]`, because the script posts multipart; new rows store JSON integers). PHP tests: a signed index is the same index (dataset `+1`, ` 1`, `1 `, `\n1`, `-0`), and string indices read as the same integers. Go parses the index to an integer after trimming as `TrimStrings` does, so all five forms store one `<n>.part` and count once. A legacy row holding both `"1"` and `"+1"` reads as `[1, 1]` and counts 2 in both apps: such a session was already broken, the script never sends a sign, and neither app deduplicates | done | n/a |
| D75 | Go's converter refuses or fails inputs PHP converts or retries: a box that runs past the file's end (vendor trailers such as Samsung's `SEFH...SEFT` tolerated) and a file of more than 65536 top-level boxes, an image over 100 MP (any `ispe`, and the output size in a grid's or overlay's item data, which libheif decodes at whatever its `ispe` says; a grid or overlay whose size cannot be read is refused too), a HEIF file whose structure this code and libheif would read differently (a second top-level `meta` box, an item listed or located twice, an item location field that is not 0, 4 or 8 bytes wide, a zero-length extent among several) or whose grids and overlays have more than 1024 extents between them, a `Warning:` line from `heif-dec`, the output checks (H.264, `yuv420p`, index first) and the `prlimit` output size bounds (9.5), and a missing tool, which fails the job at once with no second attempt: ffmpeg, ffprobe, `prlimit` on Linux, no working image engine (HEIC, HEIF and AVIF jobs), no AVIF decoder (AVIF jobs), and a `filename` that is not a plain name (9.5; PHP converts `naïve`), which also fails the job at once | ffmpeg-media spike, 9.5; the grid case found by the phase 6 verifier (libheif 1.17 decodes a 151 MP grid whose `ispe` says 1024x512) | Accepted by the owner as Go-only hardening (phase 6 design question Q6, 2026-12-17; the HEIF structure and extent refusals were added by the phase 6 pre-PR review, for the owner to confirm); none of them changes the output of a file both apps convert. The video refusals PHP adopted with D29 (pixels, duration, a WebM that ends early) are not in this row | n/a | n/a |
| D76 | A CR, LF or NUL in `original_filename` (init accepts any string up to 255 characters) made `GET /media/{filename}` a 500: PHP's `header()` refuses a header holding a newline or a NUL (seen under `php -S`, logged at ERROR; no header was injected) | `MediaController.php` | Fixed in PHP before phase 6 (branch `fix/media-before-go-port`). Built: each CR, LF and NUL in the `Content-Disposition` filename becomes a space (the owner chose to map NUL in both apps); `MediaControllerTest` pins the exact header. Go must map all three itself: `net/http` turns only CR and LF into spaces (`headerNewlineToSpace`) and would send a NUL raw. Other control characters (tab, `\x01`) are sent as they are by both | done | n/a |
| D77 | `GET /media/{filename}` reads the row's stored `path` through Laravel's local disk, which follows any path: a `path` naming a folder or holding `..` is a 500 (`exists()` is true, then `BinaryFileResponse` or the disk throws), and a symlink in the media folder that points outside it is served (a 200 with the outside file). A FIFO, or a file behind a folder the server may not search, is a 404 (`exists()` is false); a file it may not read is a 500. Only a hand-made row or file reaches any of these | `MediaController.php`, Flysystem `LocalFilesystemAdapter`, Symfony `BinaryFileResponse`; probed against PHP in phase 6 (G5) | Go opens the path through the media folder's `os.Root`, which refuses `..` and a symlink that leaves it: those, and a folder, are Go's 404 (accepted in the phase 6 design, 3.2: no code writes such a row, and the symlink case is hardening). The rest is copied: the file is opened `O_NONBLOCK`, so a FIFO is a 404 at once instead of an open that waits for a writer, and a permission error is a 404 when the path cannot be stat'ed, a 500 when it can. `TestMediaShow_PathsThatNameNoFile`, `TestMediaShow_SymlinkOutsideRootIs404`, `TestMediaShow_FIFOIs404`, `TestMediaShow_UnsearchableFolderIs404`, `TestMediaShow_UnreadableFileIs500` | n/a | n/a |
| D78 | Laravel matches routes against the decoded path (`rawurldecode`); Go's `ServeMux` matches the escaped path and decodes only the wildcard's value. So an escaped slash or dot segment routes differently: `/memories%2Fcreate` is the create page in PHP and Go's route 404; `/media/a%2Fb` is PHP's route 404 ("The route media/a%2Fb could not be found.") and Go's model 404; `/media/.` is PHP's model 404 and Go's route 404. Every route with a parameter is affected alike. The status is 404 in both but for `/memories%2Fcreate`; no link either app prints holds an escaped slash, and each handler uses the value only as a database key | Laravel `Request::decodedPath`, Go `net/http.ServeMux`; found and checked against PHP in phase 6 (G5) | Owner to decide (section 19). Recommended: match routes against the decoded path in the pipeline's dispatch, as Laravel does. Until then the `media_headers.json` case for `/media/a%2Fb` is skipped on Go (`mediaGoldenDifferences`) | n/a | n/a |
| D79 | At `KLOG_IMAGE_QUALITY` 90 or more, ImageMagick's JPEG writer turns chroma subsampling off (4:4:4); Go's `image/jpeg` always writes 4:2:0. The quantization tables match at every quality, so at the default 85 both write 4:2:0 with the same tables; at 90 or more Go's JPEG has half the colour resolution | ImageMagick `coders/jpeg.c` (`sampling_factor` by quality), Go `image/jpeg` writer; `TestConvert_JPEGMatchesImagickQuantTables`; found in phase 6 (G8) | Owner to decide (section 19). Recommended: accept as a Go-only difference (production runs the default 85, and `image/jpeg` cannot write 4:4:4); the alternative is to resize to a JPEG with FFmpeg's `mjpeg` encoder, whose tables differ | n/a | n/a |
| D80 | `GET /search` with `types=` or `children=` (empty, so null after `ConvertEmptyStringsToNull`, or a JSON `null`) was a 500: the rules passed (`nullable`), then `SearchRequest::filters()` handed the null to `array_values` or `array_map`. The form never sends an empty one; a hand-typed or truncated URL did | `SearchRequest.php` `filters()`; parity `TestSearch_Validation` | Fixed in PHP and Go (phase 11a). A null `types` or `children` is no filter (`?? []` in `filters()`; Go's `parseSearch` likewise) | done | n/a |
| D81 | The search `from` and `to` used the `date` rule, so PHP read any string timelib dates fully and filtered by it, where Go read only numeric forms and refused the rest. The page's date inputs send `Y-m-d`, so only a hand-typed URL differed | `SearchRequest.php`, Laravel `validateDate`, `go/internal/validate` | Fixed in PHP and Go (phase 11a). Both take only `Y-m-d` (`bail`, `date_format:Y-m-d`, as D67) and answer "The from field must match the format Y-m-d." (or "to") for anything else, a JSON number included. `to` keeps `after_or_equal:from`, added only when `from` is a day, since Laravel compares with whatever `strtotime` reads in any other. Go's `date` rule is gone | done | n/a |
| D82 | `GET /search` put no bound on the cost of a request. Each `types[]` entry, repeats included, was a condition of its own, and at about 995 of them SQLite refused the statement ("Expression tree is too large"), a 500. Long before that the cost grew faster than the number of repeats (on 20,000 memories, `types[]=photo` 400 times took about 37 s in Go and 72 s in PHP's SQLite on the same file), and a repeated search term was matched again each time. Only a signed-in user's hand-typed URL did either | `SearchRequest.php`, `SearchService.php`, `Memory::scopeFilterByTypes`; parity `TestSearch_Validation` | Fixed in PHP and Go (phase 11a). A repeated `types[]` or `children[]` entry counts once, and so does a repeated search term (compared after lowercasing, the first of each kept in order), with no message. No index and no migration, and no limit. Worst requests a query string still carries (100 different one-letter terms that are each in every memory, every type, and 994 children, what the 1,000-field limit on a query string leaves room for), measured on a developer Mac with a child on each memory three times, a clipping on every fifth and a photo on every second: at 3,000 memories PHP 0.19 s and Go 0.35 s; at 20,000 memories PHP 1.4 to 2.1 s and Go 2.6 s (the terms alone: 0.47 s and 0.74 s; one word: under 0.05 s). In Go each such request holds one of the read pool's 4 connections for that long. Validation still looks up every `children[]` entry, repeats included (a JSON body can hold more than a query string). The webclip condition is still written differently (`memories.id IN (SELECT ...)`, the same rows), because PHP's correlated `EXISTS` scans `web_clippings`, which has no `memory_id` index, once per memory tested | done | n/a |
| D83 | `klog search reindex` rebuilds and checks the index in one transaction, so it holds the write lock for the whole run. Every page request ends by writing its session, so a page load during the run waits, and answers 500 once the wait passes the 5 s busy timeout. `search:reindex` deletes every row and then commits one memory at a time, so PHP keeps serving, with search partly empty until it ends. On an M-series Mac a rebuild takes under 0.3 s for 10,000 short memories, about 3 s for 40,000 of 150 words and 8 s for 120,000 | `ReindexSearch.php`; `internal/cli/search.go` | Owner to decide (section 19). Recommended: accept. A failure keeps the old index, a family archive rebuilds in well under a second, and `klog maintenance on` covers a very large one. The alternative is committing in batches, which leaves search partly empty meanwhile, as PHP does | n/a | n/a |
| D84 | The URL check's GET after a HEAD 405 or 501 set `stream`, so Guzzle used PHP's stream handler, which drops the pinned address: a host name whose DNS answer changed between the check and the connection could reach an internal host | `UrlCheckController::probe` | Fixed in PHP (branch `fix/clipping-limits`). The GET stays on cURL and takes the status from the response headers, so the final body is never read. cURL does read a redirect's body, so the check passes D4's 5 MiB cap (a longer one is `unreachable`). Go's `netguard` always pins; its probe closes the body unread and passes the same cap | done | n/a |
| D85 | A URL with non-ASCII characters passes the memory form but Browsershot refused it: an error on each of 14 nights and never a screenshot | `ScreenshotService::browsershot` | Fixed in PHP (branch `fix/clipping-limits`): the non-ASCII bytes are percent-encoded before Browsershot sees the URL, and every ASCII byte goes as stored. Browsershot still applies `filter_var`, so a non-ASCII or underscore host stays refused. Go does the same: encode the non-ASCII bytes, apply `filter_var`'s rule to the result, and give Chromium that string | done | n/a |
| D86 | A failed screenshot write (the local disk does not throw) still created the media row | `MediaStorageService::storeScreenshotForClipping` | Fixed in PHP (branch `fix/clipping-limits`): check `put`, delete what was written, throw. Go returns the write error | done | n/a |
| D87 | `clippings:screenshot --force` deleted the old screenshot before the capture, so a page that is gone lost its only copy | `ScreenshotClippings.php` | Fixed in PHP (branch `fix/clipping-limits`): capture first, then store the new row and soft-delete the old one in one transaction, then delete the old file, so a failure at any step leaves the clipping with its old screenshot only. Such a capture also fails when the page answers 400 to 599 (the proxy's 502 for a plain-http site that is down included), so an error page the site answers with never replaces a screenshot. A page that answers 200 with a "not found" or a parked domain still does, as does one that answers 200 and sends itself to an error page only after it has loaded. A first capture keeps an error page, as before. Go does the same (9.7) | done | n/a |
| D88 | Go only: where Go's standard library reads a response differently from libcurl. libcurl reads and Go fails: a `br` or `zstd` body sent unasked (cURL has the decoders); a bare LF in chunk framing, or a chunk-size line over 4 KiB; a `Trailer` header naming a framing field; `Transfer-Encoding: identity`, an empty `Transfer-Encoding`, `chunked` twice, or `gzip` on a HEAD; `Content-Length` written `2, 2`, with space before its colon, or past 64 bits; `http/1.1` in lower case; a 101 to a GET (PHP reports status 101); two different `Location` values, which libcurl 8.14 joins with `, ` and follows (production's 8.5 is assumed to) and newer ones refuse; a TLS server that offers only finite-field Diffie-Hellman suites. Each of these fails closed. Go reads and libcurl does not: two spaces after `HTTP/1.1`. Read differently: an HTTP/1.0 response that says `chunked` keeps its framing in Go's body | `netguard` | `br` and `zstd`: accepted for phase 8. The rest: owner to decide (section 19), recommended: accept. As built, a fetch that fails counts as failed (`Failed:` and an error log) and the URL check says `unreachable` | 8 | n/a |
| D89 | A host name beginning with `-` was never pinned: cURL reads such a `CURLOPT_RESOLVE` entry as an instruction, not a name, and looked the name up again after the check | `PublicHttpClient` | Fixed in PHP (branch `fix/clipping-limits`): `assertPublic` refuses a host that starts with `-` or `+`. Go's `netguard` refuses the same hosts, so the answers match | done | n/a |
| D90 | After any validation error on the create form, the web clipping addresses typed into it are gone: the form is filled from `old()` except for them. Saving again stores the memory without its clippings, and nothing says so | `components/web-clippings.blade.php`, `resources/js/components/web-clippings.js`; `components/web-clippings.tmpl` | Fixed in PHP and Go (phase 11a). The page carries each typed address that is text and not blank as `<data data-web-clippings-old>`, and `web-clippings.js` makes each a row again, without taking focus. A refused address comes back too, to be corrected. A restored value that is not a URL yet gets its suggestion at once; a restored URL is checked for reachability only when it is left, as a typed one. Without JavaScript the form has no clippings field, as before | done | n/a |
| D91 | A clipping on a non-ASCII host name can be saved but never fetched, 14 times over, and the URL check says `unreachable`. Where the system resolver does not know the raw name, PHP's fetch prints `No content:` with no log, and Go's matches. Where it does, Guzzle refuses the host and PHP logs an error; Go never looks such a name up and logs nothing. A screenshot is refused too (D85) | `PublicHttpClient` | Owner to decide (section 19). Recommended: copy, and convert such names to punycode after cutover | 8 | Copy |
| D92 | A file sent with the form itself (no JavaScript) whose write fails, on a full disk, still gets its media row, because `putFileAs` answers false and nothing checks it: the memory is saved and the file is lost. A chunk's failed write is not checked either, but the assembled file's size is | `MediaStorageService::storeFile`, `UploadController::chunk` | Fixed in PHP and Go (phase 11a). PHP checks what `putFileAs` answers, as D86 does for `put`, and writes a chunk beside its place and renames it: the request fails, no memory, row or file stays, a chunk whose write fails is not recorded and keeps its earlier copy, and the failure is reported. Go already failed the request | done | n/a |
| D93 | Go only: the text after `Failed:` and in the logged `error` of the content fetch and the screenshot run (and so in the error mail) is Go's, where PHP prints libcurl's, Guzzle's or Puppeteer's message. The log messages `Content fetch failed for WebClipping #ID` and `Screenshot failed for WebClipping #ID` are the same, so mail is still limited per clipping | `FetchClippingContent.php`, `ScreenshotClippings.php`; `go/internal/clippings/{fetch,screenshot}.go` | Owner to decide (section 19). Recommended: accept, as built in phase 8 | 8 | n/a |
| D94 | Go only: the capture proxy reads a server's response with Go's reader, PHP's Node proxy with its own. Go passes a page on where Node answers 502: two equal `Content-Length` lines, `Content-Length` with chunked, a space in a header name, a folded header, bare LF line ends, a head over 16 KiB. So such a page is pictured by Go, and by PHP as its error text (a `--force` run fails instead). A 101 is a 502 in Go and no answer in PHP, and Go drops a 304's `Content-Length`. A status below 100 ends PHP's proxy process (a PHP defect, not fixed here), where Go answers 502. None of this changes which address is reached | `resources/node/screenshot-proxy.cjs`; `go/internal/clippings/proxy.go` | Owner to decide (section 19). Recommended: accept, as built in phase 8. Copying PHP needs a response head parser of our own | 8 | n/a |
| D95 | Go only: two cases where PHP's client and `netguard` part. PHP fails a GET whose URL has more than 1000 query parameters before anything is sent (Laravel runs `parse_str` on the query, and its warning is thrown): the fetch says `Failed:` and logs, and the URL check's GET after a 405 says `unreachable`. Go sends it. And a cookie whose `Expires` only PHP's `strtotime` reads (a relative word, a date in digits such as `01-01-2015`) is dropped by PHP when that date is past, and kept by Go for the rest of the redirect chain. The other way round, Go reads a past date from a few malformed ones `strtotime` cannot (a made-up weekday name or zone), and drops that cookie | `netguard` (`client.go`, `cookies.go`) | Owner to decide (section 19). Recommended: accept, as built in phase 8. Each takes a deliberate or a broken site | 8 | n/a |
| D96 | Two screenshot runs at once (the daily one and one by hand) choose the same clippings, and each leaves the clipping a live screenshot: a later `--force` replaces only one of them | `ScreenshotClippings.php` (selects, then captures, with no lock) | Go runs take turns under a `flock` on `data/locks/screenshots`, held from choosing the clippings to the last picture. A run that has to wait prints `Waiting for another screenshot run to finish.` first, which PHP never prints. Owner to decide (section 19). Recommended: accept | 8 | Go differs: it waits |
| D97 | Turning two-factor on never showed the recovery codes: the next request met the challenge and the flashed codes were lost | `TwoFactorSettingsController`, `EnsureTwoFactorChallenge` | Fixed in PHP (phase 9a): `enable` with `email` and a good `confirmAuthenticator` give the session a new id, keep its CSRF token and mark it passed. Ported in phase 9 (5.2) | done | n/a |
| D98 | A password set by hand left the pending invite: the daily purge then deleted the user (one with no memories), and the invite link could still set the password | `User::changePassword`, `UserInviteService::purgeExpired` | Fixed in PHP (phase 9a): the unaccepted invite is deleted in the same transaction as the revocation. Go's `auth.Service.ResetPassword` does the same since that PR | done | n/a |
| D99 | Resending an invite read its guards outside the transaction, so it could issue a link for an account that had just accepted | `UserInviteService::resend` | Fixed in PHP (phase 9a): the reload and the three guards are inside the transaction that swaps the invite. Go already re-checks in its `Write`, but `ResendInvite` sends before that `Write`: when an accept and a resend cross, Go mails a link that never works and then refuses, where PHP refuses before sending. A race between parallel requests, so parity asserts only that no second link works | done | n/a |
| D100 | Password change, "log out other devices" and regenerating the recovery codes kept the session id, so a copy of the cookie survived the first two and could read the new codes | `AccountSettingsController`, `TwoFactorSettingsController` | Fixed in PHP (phase 9a): all three give the session a new id and keep its CSRF token. Ported in phase 9 (5.2) | done | n/a |
| D101 | The auto-discovered maintainer was still used after that user was deactivated or changed address | `MaintainerResolverService::resolve` | Fixed in PHP (phase 9a): the discovered address counts only when it is, byte for byte, the email of a user who is not deactivated and has no unaccepted invite. The stored and env values are not checked. Ported in phase 9 (`mail.Maintainer`); phase 10 only sends with it | done | n/a |
| D102 | The `current_password` checks have no rate limit, so a signed-in session can try passwords without end | The six settings forms that ask for the password | Copy: it takes a signed-in session first, and a limit is a design choice. A later fix is `throttle:` on those routes | n/a | n/a |
| D103 | A failed code mail made the challenge page a 500, so recovery codes could not be typed | `TwoFactorChallengeController` | Fixed in PHP (phase 9a): the failure is reported and the page renders and says so; resend goes back with a `code` error. Sending the error mail for a report cannot fail the request either (`EmailLogHandler`), which the phase 10 port keeps. Go's `showChallenge` and `resendCode` do the same since that PR | done | n/a |
| D104 | A failed invite mail loses the name, email and role typed, and the role select returns to member | `UserManagementController::invite` | Copy: retyping only | n/a | n/a |
| D105 | `user:change-role` counts pending invitees as admins, so it can leave an invitee as the only admin, and the purge then leaves none | `ChangeUserRoleCommand`, `UserInviteService::purgeExpired` | Copy: it takes shell access, and the same command repairs it. The web cannot do it, since the acting admin always remains | n/a | n/a |
| D106 | Recovery codes can be regenerated with two-factor off | `TwoFactorSettingsController::regenerateRecoveryCodes` | Copy: nothing reads them until two-factor is on, which replaces them | n/a | n/a |
| D107 | Small ones: the maintainer field is filled with the env or discovered address, so Save pins it as configured; "Resend invite" shows for a deactivated invitee; a wrong password on Regenerate shows under the Disable form; with email two-factor a mistyped new email address gets the codes (recovery codes still work) | The settings partials, `AppSettingsController`, `TwoFactorSettingsController` | Copy: cosmetic or recoverable | n/a | n/a |
| D108 | Deactivate asks for no confirmation: no script reads the `data-confirm` attribute on its form | `settings/partials/users.blade.php` | Copy: reactivating undoes it | n/a | n/a |
| D109 | A refused recovery code brought the challenge form back in verification-code mode, so the next recovery code was refused too and used up another attempt | `TwoFactorChallengeController::verify`, `two-factor-challenge.blade.php` | Fixed in PHP and Go (phase 9a): the mode is flashed as old input (never the code), and the page opens in it | done | n/a |
| D110 | A mail server that accepts the connection and never answers holds the challenge page for one socket timeout, then one more for each address the error mail tries, so D103's page can come too late | `config/mail.php` (no SMTP timeout), `EmailLogHandler` | Copy: only with a hanging server, and Go gives up after 30 s. A later fix is a short SMTP timeout | n/a | n/a |
| D111 | A request still in flight with the old cookie, when a settings step gives the session a new id (D100), finds no session, starts a guest one and sends its cookie; if that answer arrives last, the browser is signed out unless a remember cookie signs it back in. From source reading, not run | `session()->migrate(true)` in `AccountSettingsController` and `TwoFactorSettingsController`; Laravel's `StartSession` | Copy: it takes a second request at the same moment, and signing in again mends it. The settings page's own status poll, every 2 s while a Chromium check runs, can be that second request | n/a | n/a |
| D112 | A password step sent twice at the same moment (two tabs or two clients): PHP with several workers makes both changes, and each answer carries a working session of its own | `session()->migrate(true)` in `AccountSettingsController` and `TwoFactorSettingsController`; seen under `php -S` with four workers | Owner to decide. Go makes one change and answers the other with the same redirect and no cookie, so it never makes a second signed-in session; a browser that takes only that second answer is signed out, where PHP keeps it in. Recommended: accept | Cutover | A second session for the late request |
| D113 | PHP mails some addresses the forms accept that Go refuses: folding space inside one (`a @b.c`), a quoted part inside a dotted local part, a comment in the domain (`a@(x)b.c`, where PHP also takes a backslash), a space or nothing inside a domain literal. PHP also sends a non-ASCII domain as punycode; Go sends it as typed | `Symfony\Component\Mime\Address`, `IdnAddressEncoder`; `mail.Address.parse` | Owner to decide. Recommended: accept the first as Go-only (an invite shows the failure text, and such an account gets no code mail); the importer report lists addresses with a non-ASCII domain, to check against the production mail provider | Cutover | Port egulias' message-id parser into `mail` and add an IDNA encoder |
| D114 | The maintainer field's hint names `MAINTAINER_EMAIL`, which the Go app reads as `KLOG_MAINTAINER_EMAIL` | `settings/partials/maintainer-email.blade.php` | Fixed in Go (phase 11a), planned difference 10: the hint names `KLOG_MAINTAINER_EMAIL`, and the error mail's tip says a recipient can be specified on the Settings page or with `KLOG_MAINTAINER_EMAIL`, where PHP names `.env` and the README. The settings and error mail golden tests allow exactly those two sentences | done | n/a |
| D115 | Where the users table is squeezed (a narrow screen, or a long name or email), the role select in each row shows its arrow and no role, so an admin cannot read a role without opening it | `settings/partials/users.blade.php`; seen in headless Chromium at 375 px, and at 1280 px with a long name and email | Fixed in PHP and Go (phase 11a). Each user is a block at every width (name, address, then role, status and actions), so the select is as wide as its role. The page's column is too narrow for five columns even on a desktop | done | n/a |
| D116 | The screenshot status poll reloads the settings page when the check ends, which drops recovery codes shown once, messages and typed input | `settings/partials/screenshots.blade.php` | Fixed in PHP and Go (phase 11a). While recovery codes are on the page, the check's box has no poll script and says to save the codes and then reload. The reload of any other visit still drops messages and typed input | done | n/a |
| D117 | The users table overflows its column with long names or addresses, and at 375 px the whole settings page scrolls sideways with Deactivate off screen | `settings/partials/users.blade.php`, `resources/css` | Fixed in PHP and Go (phase 11a). The stacked list of D115: long names and addresses wrap, and nothing scrolls sideways down to 320 px. The column headings stay for screen readers only | done | n/a |
| D118 | The role select in each user row has no accessible name and submits on change | `settings/partials/users.blade.php` | Fixed in PHP and Go (phase 11a). The select is named `Role for NAME`. It still submits on change | done | n/a |
| D119 | Subheadings (h3) on the settings page are larger than the section headings (h2) | `resources/css` | Fixed in PHP and Go (phase 11a). Subheadings are 1rem, under the 1.125rem section headings | done | n/a |
| D120 | `alert--info` has no style, so the check's Working box shows as loose text | `resources/css` | Fixed in PHP and Go (phase 11a). `alert--info` is a blue box built like the other alerts | done | n/a |
| D121 | The authenticator's manual key is cut off at 375 px and has to be scrolled | `two-factor-authenticator-setup.blade.php`, `resources/css` | Fixed in PHP and Go (phase 11a). The key wraps | done | n/a |
| D122 | The two-factor password fields lack `autocomplete="current-password"`, and two different buttons both read Save | `settings/partials/*.blade.php` | Fixed in PHP and Go (phase 11a). The three two-factor password fields have `autocomplete="current-password"`, and the two buttons read `Save Maintainer Email` and `Save Duration` | done | n/a |
| D123 | A double-clicked Send invite reports a mail failure although the first request invited and mailed: the second fails on the unique index of `users.email` | `UserManagementController::invite` | Fixed in PHP and Go (phase 11a). A unique violation of `users.email`, and only that one, is answered as the unique rule answers: `The email has already been taken.` under the invite form's email field, with no mail and no error logged | done | n/a |
| D124 | `users.email` is unique by exact letter case, so an invite or an address change that differed only in case made a second account for one mailbox | `InviteUserRequest`, `UpdateAccountRequest`, `CreateUserCommand`, the `users` migration | Fixed in PHP and Go (phase 11a). An address that differs from a user's only in the case of ASCII letters (`COLLATE NOCASE`) is taken, with the unique rule's message, in the invite form, the account form and `user:create` (`User::emailTaken`; Go: `store.EmailTaken`, checked again inside the write that stores it). A user may change the case of their own address, and saving the account with the address untouched is never refused, also beside an older pair that clashes (changing its case there is). Sign-in, the maintainer address and stored addresses are as before. PHP checks before it inserts, so two such invites at the same moment can still both succeed there | done | n/a |
| D125 | The browser's Back shows the recovery codes, and the authenticator's setup page with its secret, again from its history | `TwoFactorSettingsController` | Fixed in PHP and Go (phase 11a). The settings page that shows recovery codes and the authenticator's setup page send `Cache-Control: no-store, private` | done | n/a |
| D126 | The error mail reused one `Mailable` for every recipient it tried, and `Mail::to()` appends to it: an attempt after a refused address still carried that address, so one address the server refuses for good blocked every fallback, and other failures could mail several users at once | `EmailLogHandler::sendErrorEmail` | Fixed in PHP (phase 10a): each send gets its own `ErrorOccurred`, with a PHP test that reads the recipients of each attempt. Go ports it in phase 10: one address per attempt (10) | done | n/a |
| D127 | The error mail carried secrets: a database error's message holds the SQL with every bound value, also inside a wrapper's message such as a view error's, and `getTraceAsString` prints the start of each argument where `zend.exception_ignore_args` is off | `EmailLogHandler::write` and `extractStackTrace`, `QueryException::formatMessage`, `config/logging.php` | Fixed in PHP (phase 10a): wherever the mailed message holds the message of a `QueryException` in the `getPrevious()` chain, that exception's previous message (the driver's text) takes its place; the trace is built from `getTrace()` without arguments; the dedupe key is the md5 of the cleaned message, so one failing query with other values is one mail in 15 minutes, and so are two queries that fail with the same driver text. No log channel fills in `{placeholders}`: a stack applies that to every channel, and a rewritten message could not be cleaned. A mail server's reply, which names the address it refused, is left out, so the same reply code for two addresses is one mail too; an address the mailer itself refuses is replaced. `storage/logs/laravel.log`, a file on the server, keeps Laravel's own text. Go ports it in phase 10: no bound value, argument or refused address is mailed (10) | done | n/a |
| D128 | The error mail is sent inside the request that logged | `EmailLogHandler::write` | Accept (phase 10): Go sends it after, from a queue of 100 that merges identical waiting messages and never makes a caller wait; past 100 a record is in the log only. A stop waits 15 s for the queue, a command 60 s | 10 | n/a |
| D129 | The mail holds PHP's exception message and `getTrace()` | `EmailLogHandler` | Accept: Go mails its error text and wrapped chain, or a goroutine stack, each cut at 64 KiB, with configured secrets replaced; CR and LF in the subject are spaces | 10 | n/a |
| D130 | PHP does not notice a client that leaves | php-fpm | Accept: a failure the client's leaving or the shutdown cut caused is a warning, not mailed | 10 | n/a |
| D131 | artisan mails usage errors and unknown commands | `bootstrap/app.php` | Accept: `klog` does not; a typo should not mail a family member | 10 | n/a |
| D132 | When the 15-minute key cannot be stored, every occurrence is mailed | `EmailLogHandler::write` | Accept: Go remembers it in memory, and without a database in `data/locks/errormail-*` | 10 | n/a |
| D133 | `KLOG_DEMO_RESET_CRON` takes a smaller grammar than `dragonmantank/cron-expression` | `config/klog.php`, `routes/console.php` | Accept: Go refuses names, `?`, `L`, `W`, `#`, signs, numbers over two digits, steps past the field and the weekday ranges the library turns into others, and does not start rather than run at other times (`cron.json`) | 10 | n/a |
| D134 | PHP's reset reports success when files cannot be deleted or written | `DemoReset.php`, `DemoSeeder.php` | Accept: in Go any file error fails the reset, which leaves maintenance on (D24) | 10 | n/a |
| D135 | PHP's reset lets a running request finish against the new database | `DemoReset.php` | Accept: Go waits for the running writes (30 s at most) and answers 503 to a write that arrived before or during the reset and has not started. One whose row the wipe removed, such as a chunk of an upload, gets the model's 404, since route binding runs first. Both apps remove the chunk files of unfinished uploads (Go: `data/chunks/`) | 10 | n/a |
| D136 | `artisan demo:reset` works beside the running app | `DemoReset.php` | Accept: `klog demo reset` skips while a server holds the data folder, and says so; the server resets at start and on its cron | 10 | n/a |
| D137 | `db:seed` asks only in production; its factories add a random number of extra users and memories, and URLs on random domains | `DatabaseSeeder.php` and its seeders | Accept: `klog seed` always asks (unless `--force`), shows what the database holds, makes 2 users and exactly 400 memories with `example.com` URLs, and refuses a second run (which fails in PHP too) | 10 | n/a |
| D138 | PHP's scheduled and deployed `demo:reset` wipes whatever database a demo-mode app holds | `routes/console.php`, `DemoReset.php` | Fixed in Go: a reset nobody typed (at start, on the cron) runs only when the data folder holds nothing the demo did not make. With accounts, `KLOG_DEMO_EMAIL` is among them, none is deactivated and none is beyond it and the seeder's co-parent (a visitor can neither add nor deactivate one). Without, `media/` and `chunks/` hold no file, unless an unfinished reset left them (it writes `demo reset` into the maintenance marker). Otherwise it changes nothing and logs an error. A typed `klog demo reset` asks first in the same cases, unless `--force` | 10 | n/a |
| D139 | An address PHP cannot put on a mail (no `@`, as only a hand edit or an import leaves) ended the error mail for that record: `RfcComplianceException` is not a transport exception, so no other address was tried and nothing was cached. One bad maintainer setting or first user silenced all error mail | `EmailLogHandler::sendErrorEmail` | Fixed in PHP and Go (phase 11a). An address the mailer cannot use is passed over like one the server refuses, for the maintainer and for each user, and the next one is tried. A sender the mailer cannot use still goes to PHP's `error_log` | done | n/a |
| D140 | Some errors are new on every request, so a public demo visitor can make the server mail one per write, within the write throttle (30 a minute per IP): the message of an upload whose size does not match carries the two numbers the client chose, and a broken video is mailed under its new media id and again with `ffprobe`'s text, which differs each run | `UploadController` ("Assembled file size mismatch"), `OptimizeMedia`, `EmailLogHandler` | Fixed in PHP and Go (phase 11a). The size mismatch is mailed as `Assembled file size mismatch`, and the log keeps the numbers (PHP: the context of an `UploadStorageException`; Go: the error text, which `Mailed()` cuts). A failed conversion is reported once per attempt, by the worker, with one sentence for every file and cause: "A photo or video could not be converted; the server log says which file and why." PHP: `OptimizeMedia` logs its own line, which names the file, as a warning and throws `MediaConversionException`, whose previous exception keeps the cause for the log and `failed_jobs`, and whose log context names the file. PHP mails a missing program with the same sentence (the log says which). Go: the in-place line is a warning, and `conversionError` keeps the cause as its text, for the log and `jobs.last_error`, with the sentence as its mailed form and the media id and path as attributes of the reported record; a missing tool (`ErrToolMissing`) is not wrapped, as its text is fixed and says what to install. The other errors of the upload, conversion and memory paths already have one text per cause (D143), and expected refusals are not logged. The scheduled fetch and screenshot runs still log one line per failed clipping under its id: a run takes 10, and the demo runs neither | done | n/a |
| D141 | The clipping screenshot dialog's Close button had white text on a white background | `resources/css/components/memory-card.css` | Fixed in PHP and Go (phase 11a). The button has the text color | done | n/a |
| D142 | `clippings:screenshot --force` can replace a good screenshot with an error page: a page that answers 200 and then moves itself to one is pictured as it ends up. The browser library reports the first answer only, and over https the proxy sees a tunnel | `ScreenshotService.php`; `go/internal/clippings/screenshot.go` | Accept, both apps (phase 11a). A page that answers 400 to 599 itself still never replaces a screenshot (D87) | done | n/a |
| D143 | A failed file operation of a chunked upload names the session and chunk in its error (Go: in the paths too), so one cause, such as a full disk, is a new mail for every upload and chunk | `UploadController.php`, `MediaStorageService.php`; `go/internal/media` | Fixed in PHP and Go (phase 11a). The mail leaves the session ids, chunk numbers and sizes out. PHP's message can still name the storage folder, the same for every upload, and its log context has the rest (`UploadStorageException`). Go's error text keeps ids and paths for the server log, and its `Mailed()` form, without them, is what the mail and its trace get (`fileError`, and `uploadError` for a failed statement on a session). The sizes of an upload that does not match its declared size are D140 | done | n/a |
| D144 | A memory or clipping deleted for good while its screenshot is captured left a media row and a PNG that nothing removes | `ScreenshotClippings.php`, `Memory::forceDeleteWithRelations`; `go/internal/clippings/screenshot.go` | Fixed in PHP and Go (phase 11a). PHP deletes a clipping before it looks for its screenshot, in one transaction. Both captures look for the clipping inside the transaction that stores the screenshot, and count the capture as failed and print `Skipped, deleted during the capture:`. A trashed clipping keeps its screenshot | done | n/a |
| D145 | A request PHP's server refuses and Go serves: a `Host` that is not a host name (`a_b!c`) is a 400 for every PHP request. An unknown method (`BREW`) is a 501 from `php -S` only: the app itself answers 405, as Go does | Symfony `Request::getHost`; `go/internal/web` | Accept (phase 11a). nginx hands both to the app. Go builds no URL from `Host` (redirects are paths), and its same-origin checks fail on such a value | done | n/a |
| D146 | When the disk fails while a chunked upload is assembled, the last chunk stays recorded: the script's retry gets `409 Upload already complete.`, the session never completes, the tile shows `Upload failed` (the script reads no `error` key), the chunks stay on disk until the session expires and is cleaned up, and a memory saved anyway leaves the file out | `UploadController` (`assembleFile`); `go/internal/media` | Fixed in PHP and Go (phase 11a). When assembly fails for any reason but the file's type (disk, database, size), the completing chunk's index is taken back under the session's lock (Go: with the assembling marker), so the script's retry sends that chunk again and assembles again; a row that is gone or completed is left alone, and a take-back that fails is a warning beside the assembly's own error. A set whose parts come to less than the declared size stays recorded, so a resend is the 409 as before: the client chose those sizes, and taking the index back would let an empty last chunk assemble the whole file again and again. So does a set whose contents make the type detector itself fail, for the same reason. PHP now keeps the chunk folder until the row says completed, as Go did, and removes the file it was building (`.part` or renamed), so a failure leaves the parts and no file without a row; an unsupported type still deletes everything at once. Not covered: a process that dies during assembly (PHP's `max_execution_time`, a killed server) leaves the chunk recorded, as before, until the cleanup. And one that dies after the row says completed, or a folder that cannot be removed, leaves the chunk folder, which nothing removes once the upload is attached, in either app: disk space only | done | n/a |
| D147 | After a validation error on the create form, the files already uploaded are gone from it, and nothing says so: the text, tags and clippings come back, so saving again stores the memory without its photos | `components/media-upload.blade.php`, `resources/js/components/media-upload.js` | Fixed in PHP and Go (phase 11a). The create page gives back the old `uploads[]` ids that are the user's own completed sessions as `<data data-media-upload-old>` elements with id, name, type and size (`UploadSession::finishedFor`; Go: `finishedUploads`), and `media-upload.js` lists each as uploaded again, in order, with its type's icon in place of a preview: counted, removable (which cancels the upload) and submitted again, with no request on load and no focus taken. Back can bring up any copy of the create page, also from another history entry, so the script keeps the ids of the uploads a tab has cancelled (`sessionStorage`) and leaves them out of a rebuilt copy and of one the browser kept whole (`pageshow`); with storage blocked such a copy still lists them, and saving it is D9's 404. After a save, such a copy can still list the claimed uploads, and saving it again is D9's 404, as it is for any create page the browser kept in memory. Any other old id (gone, unfinished or another user's) shows one line, "Some files are no longer on the server. Add them again." A file sent without JavaScript (`media[]`) is not restored: no browser fills a file input again | done | n/a |
| D148 | A `/url-check` or upload request that runs between a failed save and the page it redirects to uses up the flashed errors and input, so the form comes back empty | Laravel's `StartSession` ages flash data on every request | Copy: a narrow moment. After cutover, script requests can leave flash data alone | n/a | n/a |
| D149 | `Each clipping must be a valid URL.` does not say which row is wrong | `StoreMemoryRequest`, `components/web-clippings.blade.php` | Copy; later mark the row from the `clippings.N` error key | n/a | n/a |
| D150 | A user name of 255 characters without a space makes the feed scroll sideways | `resources/css/components/memory-card.css` | Copy; later `overflow-wrap: anywhere` on the author label | n/a | n/a |
| D151 | The search page shows no validation error: a `to` before `from`, or a hand-typed bad date, silently gives the unfiltered list | `resources/views/search/index.blade.php` | Copy; after cutover, show the errors beside the filters | n/a | n/a |
| D152 | Pressing Enter twice while a file is still uploading sends the create form twice: the memory is saved, but the second answer is a 404 | `resources/js/components/media-upload.js`, submit handler | Copy; after cutover, ignore a submit while one already waits for uploads | n/a | n/a |
| D153 | While a file is still uploading, Save with no child ticked shows `No children tagged. Submit again to confirm.` and saves anyway, without the second click | `resources/js/components/media-upload.js` (it sends the form itself once the uploads end, whatever another listener decided), `child-selector.js`; seen in headless Chromium | Copy: the memory is saved as typed, only the question is skipped. After cutover, wait for the uploads only when no other listener stopped the submit | n/a | n/a |
| D154 | A PHP linked to a PCRE newer than 10.44 searches for letters Unicode added since, which Go's search takes for separators, so such a word finds nothing in Go. Measured with PCRE 10.47: 5,004 more code points in 27 ranges, none lost and `\s` the same; among them CJK extension I (U+2EBF0 to U+2EE5D), Egyptian hieroglyphs (U+13460 to U+143FA), Todhri, Garay and Tulu-Tigalari. Production's 10.49 is not measured: CI's PHP, from the same packager, linked 10.47 on 2026-12-23, so CI cannot print production's table | `SearchService::buildMatchQuery`; `memories/match_tables.go` | Before cutover, make `search_match.json` with a PHP linked to the server's PCRE (`go run ./tools/golden -only=search_match.json`, then `go generate ./internal/memories`), or accept | Cutover | n/a |
| D155 | The last-admin guard counts an invitee with the admin role who never accepted (or whose invite expired) as an active admin, so `user:change-role` can demote the only admin who can sign in. On the settings page the signed-in admin always remains | `User::scopeActive`, `ChangeUserRoleCommand`, `UserManagementController`; `store.CountActiveAdmins` | Copy; after cutover, leave users with an unaccepted invite out of the count | n/a | n/a |
| D156 | A line break made with Enter in the editor, and the breaks between pasted paragraphs, were lost on save: the browser writes block elements, the editor script sent them as they were and the sanitizer keeps only `strong`, `em`, `a` and `br`, so the lines ran together. Seen in headless Chromium in both apps | `resources/js/components/rich-editor.js`, `HtmlSanitizer` | Fixed in PHP and Go (phase 11a). The editor script builds what it saves from the editor's DOM and computed styles: every line end is a `<br>`, with a blank line where the editor draws one (a margin of 8 px or more, which an empty line beside it does not add to), a block holding only a no-break space is an empty line, a table row is one line, only text, bold, italic and links are kept, and no break is saved before the first text or after the last (a first line of one typed space counts as text). The sanitizers and the stored-content check are unchanged. A memory saved before keeps its run-together lines | done | n/a |
| D157 | The importer's `.env` reader is not phpdotenv: it does not expand `${VAR}`, does not undo escapes in a double-quoted value, ends a quoted value on its line (so a later line of a multiline value reads as a setting), does not take a quoted name or `export` before a tab, trims a trailing no-break space and takes lines phpdotenv refuses | `go/internal/importer/source.go` (`readLaravelEnv`), compared with `Dotenv::parse` | Accept: `key:generate` and plain hand-written values read the same, the report prints the database read, and the importer goes after cutover | Cutover | n/a |

`go/parity/allowlist.tsv` holds only normalization (tokens, timestamps, absolute URLs, cookie names, and the
transport-level cases the proxy answers in front of both apps, D36) and the rows of races between parallel requests (D18
to D20, D35, D56 to D58), each citing its reason or D-number. A behavior difference never gets an allowlist row: it is a
planned difference, or it waits for its PHP fix.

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
    session/  auth/  mail/  media/  memories/  clippings/  cron/  jobs/  app/  web/  seed/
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
  deploy/
    nginx-klog.conf   reviewed artifact (section 2.7)
    klog.env.example
  testmap.tsv
```

All application packages sit one level under `internal/`. Twenty-one production packages, three test-support
packages. One exception, decided in phase 3: `web` has four subpackages (`archtest` lists them).
`web/templates`, `web/assets` and `web/public` only hold an `embed.FS`, because `//go:embed` cannot reach a
parent folder and the copies made by `tools/syncassets` should not sit among `web`'s Go files; `web/static` is the
asset manifest and the `BinaryFileResponse` port, kept apart so `media` (phase 6) can serve files with it without
importing `web`. `archtest` counts the three embed packages as `web` and gives `web/static` a row of its own: it
imports no internal package (its tests read `web`'s embedded trees), and `media` may import it.

| Package | Owns | Must not import (internal) |
|---|---|---|
| `config` | Reading `KLOG_*` from the environment and an explicit env file, validation, the `Config` struct, the data folder's checks and its lock (`klog.lock`, taken by `app` and `importer`) | anything except `secret`, `cron` |
| `secret` | `secret.Value` (redacting string type), AES-256-GCM `k1:` box with HKDF subkeys and row-bound AAD, HMAC helpers, random tokens, digits and UUIDs from an `io.Reader` | everything |
| `sqlite` | The only driver-specific code: DSN, FTS5 registration, write connection and read pool, error mapping (`IsUnique`, `IsBusy`) | everything |
| `store` | Schema files, migrations, every SQL statement, row structs, enums, transactions, the `kv` table and the rate limiter, `CheckSearchIndex` | everything except `sqlite`, `sanitize` |
| `sanitize` | Ports of `strip_tags`, `html_entity_decode`, `htmlspecialchars`, PHP `trim`/`mb_strtolower`; `HtmlSanitizer`, the clipping extractor, `SearchIndexer::extractText`; the `sanitize.HTML` type and the stored-content check | everything |
| `validate` | Ordered error lists with named bags, Laravel's English messages, `TrimStrings` and `ConvertEmptyStringsToNull`, rule helpers | everything |
| `netguard` | Public-address policy, pinned dialer, redirect-following client, the URL probe | everything |
| `proc` | The only user of `os/exec`: runner, process groups (killed as a group), scrubbed environment, timeouts, output caps, the heavy-program gate (`flock` on `data/heavy.lock`, shared with CLI runs), the startup scan for leftover children | everything |
| `demo` | `demo.Policy`, the one place that knows whether demo mode is on, and `demo.Gate`, which holds writes off during a reset | everything except `config` |
| `session` | Session rows, the cookie, flash and old input, error bags, intended and previous URL, CSRF token, id rotation, commit before the first byte | everything except `store`, `secret`, `validate` |
| `auth` | Passwords, login and its throttle, remember cookie, the session epoch (`Revoke`, `Stale`), email codes, TOTP and the QR matrix, recovery codes, remembered devices, invites, roles and deactivation with the last-admin guard | `web`, `cli`, `app`, `seed`, `importer`, `media`, `memories`, `clippings`, `jobs` |
| `mail` | `mail.Sender`, SMTP and log senders, header safety, the three message templates, the error-mail `slog.Handler` and maintainer resolution | everything except `store`, `secret`, `sanitize` |
| `media` | MIME table and sniffing, upload sessions and chunk assembly, file moves through the data root (`os.Root`, 9.2), storing files, the ffmpeg conversion job, upload cleanup | `web`, `cli`, `app`, `auth`, `memories`, `clippings`, `seed`, `importer` |
| `memories` | Create and delete memories with media, clippings, tags and children; tag slugs (`Str::slug` port) and find-or-restore of tags and children; card loading; feed; search (MATCH builder and filters) | `web`, `cli`, `app`, `auth`, `seed`, `importer` |
| `clippings` | Content fetch through `netguard`, the Chromium pipe client, the capture proxy (forward proxy and CONNECT tunnels dialed through `netguard`'s dialer, refusal records), screenshot capture and the Chromium check | `web`, `cli`, `app`, `auth`, `memories`, `seed`, `importer` |
| `cron` | The five-field cron parser | everything |
| `jobs` | The jobs table worker and the scheduler loop | everything except `store`, `cron` |
| `app` | Composition root: `app.App` builds every service from `config`, owns the clock, random source, logger, maintenance flag, the server's hold on the data-folder lock, and the task table | `web`, `cli`, `importer`, `testkit` |
| `web` | Route table, pipeline, request parsing and forms, handlers, templates, view models, pagination, dates, assets and public files (embedded), error pages, client IP | `cli`, `importer`, `seed` |
| `web/static` | The asset manifest and the `BinaryFileResponse` port (conditional and range responses) | everything (its tests may read `web`'s embedded trees) |
| `seed` | The dev seeder (`klog seed`), the demo seeder and its embedded assets, the demo data wipe | `web`, `cli`, `importer`, `app` |
| `importer` | `klog import-laravel`, Laravel decryption, the import report. Deletable after cutover | `web`, `cli`, `seed`, `app` |
| `cli` | Subcommands, flags, prompts, exit codes, terminal echo off for password prompts (ioctls in `term_linux.go` and `term_darwin.go`) | (top of the tree) |
| `testkit` | In-process app and client, fake clock, mail recorder, scripted runner, resolver and browser, fixture wrappers, log secret scan. Imported only by `_test.go` files | `cli`, `importer` |
| `storetest` | Store conformance tests as a normal package (`storetest.Run(t, driver)`), so a module for another driver could run them | `web`, `cli` |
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

One literal slice in `web/routes.go`. A row is data; the pipeline is built from it once at startup. The table
below also lists PHP routes Go does not register (row 36): those are not in the slice, so they answer 404 as any
unknown path does, and the matrix test (2.9) asserts that 404.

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
    Body    Body        // NoBody, AnyBody, AnyBody.Files(spec) (2.4); zero invalid on unsafe methods
    Bind    Binding     // NoBind, BindMemory, BindUser, BindUpload
    PHP     string      // source, e.g. "app/Http/Controllers/UploadController.php@chunk"
    Handle  HandlerFunc
}

type HandlerFunc func(w http.ResponseWriter, rq *Request) error
```

Startup panics (so every test fails too) when: `Access` is zero; an unsafe method has a zero `Body` or `Demo`;
a name is duplicated; an unsafe row under `/settings/` is not `DemoBlock`; two rows share method and pattern.

The 41 routes of `routes/web.php`, in file order. Body kinds copy PHP: `B` = any body PHP accepts on every unsafe
route, that is a urlencoded form body, a JSON body and, on POST only, a multipart body (2.4); `B, files(chunk)` and
`B, files(memory)` also name the file fields the handler reads from a multipart body. All handlers are methods in
`web`; their files are listed below the table.

| # | Method and pattern | Name | Access | Limit | Demo | Body | Bind | Handler | PHP source |
|---|---|---|---|---|---|---|---|---|---|
| 1 | GET /manifest.webmanifest | pwa.manifest | Public | | | | | `manifest` | `routes/web.php` closure |
| 2 | GET /offline | offline | Public | | | | | `offline` | `routes/web.php` closure, `offline.blade.php` |
| 3 | GET /login | login | Guest | | | | | `showLogin` | `Auth/LoginController@showLoginForm` |
| 4 | POST /login | | Guest | | Allow | B | | `login` | `LoginController@login`, `Requests/Auth/LoginRequest.php` |
| 5 | POST /demo/login | demo.login | Guest | Unnamed(10) | Allow | B | | `demoLogin` | `Auth/DemoLoginController@store` |
| 6 | GET /invites/{token} | invites.show | Guest | | | | | `showInvite` | `Auth/InviteController@show` |
| 7 | POST /invites/{token} | invites.accept | Guest | | Allow | B | | `acceptInvite` | `InviteController@accept`, `AcceptInviteRequest.php` |
| 8 | POST /logout | logout | Auth | | Allow | B | | `logout` | `LoginController@logout` |
| 9 | GET /two-factor/challenge | two-factor.challenge | Auth | | | | | `showChallenge` | `Auth/TwoFactorChallengeController@show` |
| 10 | POST /two-factor/challenge | two-factor.verify | Auth | | Allow | B | | `verifyChallenge` | `@verify`, `TwoFactorChallengeRequest.php` |
| 11 | POST /two-factor/resend | two-factor.resend | Auth | Unnamed(5) | Allow | B | | `resendCode` | `@resend` |
| 12 | GET /media/{filename} | media.show | Member | | | | | `showMedia` | `MediaController@show` |
| 13 | GET /url-check | url-check | Member | Unnamed(30) | | | | `checkURL` | `UrlCheckController@check`, `CheckUrlRequest.php` |
| 14 | POST /uploads/init | uploads.init | Member | DemoWrites | Allow | B | | `initUpload` | `UploadController@init`, `InitUploadRequest.php` |
| 15 | POST /uploads/{uploadSession}/chunk | uploads.chunk | Member | DemoChunks | Allow | B, files(chunk) | BindUpload | `storeChunk` | `UploadController@chunk`, `StoreChunkRequest.php` |
| 16 | DELETE /uploads/{uploadSession} | uploads.cancel | Member | DemoWrites | Allow | B | BindUpload | `cancelUpload` | `UploadController@cancel`, `CancelUploadRequest.php` |
| 17 | GET /{$} | | Member | | | | | `feed` | `routes/web.php` closure, `memory-feed.blade.php` |
| 18 | GET /search | search | Member | | | | | `search` | `SearchController@index`, `SearchRequest.php` |
| 19 | GET /memories/create | memories.create | Member | | | | | `createMemory` | `routes/web.php` closure |
| 20 | POST /memories | memories.store | Member | DemoWrites | Allow | B, files(memory) | | `storeMemory` | `routes/web.php` closure, `StoreMemoryRequest.php` |
| 21 | DELETE /memories/{memory} | memories.destroy | Member | DemoWrites | Allow | B | BindMemory | `destroyMemory` | `routes/web.php` closure |
| 22 | GET /settings | settings | Member | | | | | `showSettings` | `SettingsController@show` |
| 23 | GET /settings/two-factor/authenticator/setup | two-factor.authenticator.setup | Member | | | | | `showAuthenticatorSetup` | `TwoFactorSettingsController@showAuthenticatorSetup` |
| 24 | PATCH /settings/account | settings.account.update | Member | | Block | B | | `updateAccount` | `AccountSettingsController@update`, `UpdateAccountRequest.php` |
| 25 | PATCH /settings/password | settings.password.update | Member | | Block | B | | `updatePassword` | `@updatePassword`, `UpdatePasswordRequest.php` |
| 26 | POST /settings/log-out-other-devices | settings.log-out-other-devices | Member | | Block | B | | `logOutOtherDevices` | `@logOutOtherDevices`, `LogOutOtherDevicesRequest.php` |
| 27 | POST /settings/two-factor/enable | two-factor.enable | Member | | Block | B | | `enableTwoFactor` | `TwoFactorSettingsController@enable` (inline rules) |
| 28 | POST /settings/two-factor/disable | two-factor.disable | Member | | Block | B | | `disableTwoFactor` | `@disable` (inline rules) |
| 29 | POST /settings/two-factor/recovery-codes | two-factor.recovery-codes | Member | | Block | B | | `regenerateRecoveryCodes` | `@regenerateRecoveryCodes` (inline rules) |
| 30 | POST /settings/two-factor/authenticator/confirm | two-factor.authenticator.confirm | Member | | Block | B | | `confirmAuthenticator` | `@confirmAuthenticator` (inline rules) |
| 31 | GET /settings/screenshots/status | settings.screenshots.status | Admin | | | | | `screenshotStatus` | `ScreenshotSettingsController@status` |
| 32 | PATCH /settings/maintainer-email | settings.maintainer-email.update | Admin | | Block | B | | `updateMaintainerEmail` | `AppSettingsController@updateMaintainerEmail`, `UpdateMaintainerEmailRequest.php` |
| 33 | PATCH /settings/two-factor-expiration | settings.two-factor-expiration.update | Admin | | Block | B | | `updateTwoFactorExpiration` | `@updateTwoFactorExpiration`, `UpdateTwoFactorExpirationRequest.php` |
| 34 | PATCH /settings/screenshots | settings.screenshots.update | Admin | | Block | B | | `updateScreenshotFlag` | `ScreenshotSettingsController@updateFlag` |
| 35 | POST /settings/screenshots/install | settings.screenshots.install | Admin | | Block | B | | `startChromiumCheck` | `@install` (planned difference 2: starts the Chromium check) |
| 36 | POST /settings/screenshots/uninstall | settings.screenshots.uninstall | Admin | | Block | B | | none: not in the slice, so 404 (planned difference 2) | `@uninstall` |
| 37 | POST /settings/users/invite | settings.users.invite | Admin | | Block | B | | `inviteUser` | `UserManagementController@invite`, `InviteUserRequest.php` |
| 38 | POST /settings/users/{user}/resend-invite | settings.users.resend-invite | Admin | | Block | B | BindUser | `resendInvite` | `@resendInvite` |
| 39 | PATCH /settings/users/{user}/role | settings.users.role.update | Admin | | Block | B | BindUser | `updateRole` | `@updateRole`, `UpdateUserRoleRequest.php` |
| 40 | POST /settings/users/{user}/deactivate | settings.users.deactivate | Admin | | Block | B | BindUser | `deactivateUser` | `@deactivate` |
| 41 | POST /settings/users/{user}/reactivate | settings.users.reactivate | Admin | | Block | B | BindUser | `reactivateUser` | `@reactivate` |

Handler files: `web/pwa.go` (1, 2), `web/auth_login.go` (3, 4, 5, 8), `web/auth_invite.go` (6, 7),
`web/auth_challenge.go` (9 to 11), `web/media.go` (12), `web/urlcheck.go` (13), `web/uploads.go` (14 to 16),
`web/memories.go` (17, 19 to 21), `web/search.go` (18), `web/settings.go` (22), `web/settings_account.go` (24 to
26), `web/settings_twofactor.go` (23, 27 to 30), `web/screenshots.go` (31), `web/settings_app.go` (32 to 35),
`web/settings_users.go` (37 to 41).

Row 34 keeps both branches of `ScreenshotSettingsController::updateFlag` (lines 16 to 40), with the install
replaced by the Chromium check (planned difference 2): save the flag; if it was turned on, the last Chromium check
has not passed and the status slot can be reserved (8.1), enqueue `chromium_check` and flash the "enabled, checking
Chromium" text; otherwise flash `Screenshots enabled.` or `Screenshots disabled.` as PHP. PHP's sync-queue
exception does not apply (Go always has a worker). The text of the check flash is part of the screenshots section
Diego still reviews (section 19); it is built as "Screenshots enabled. Checking Chromium now."

Rows that are not in `routes/web.php`:

| Pattern | Access | PHP source | Notes |
|---|---|---|---|
| GET /assets/{version}/{path...} | Static | `bootstrap/app.php`, `AssetController.php`, `AssetManifest.php` | Section 3.5 |
| GET /up | Static | `bootstrap/app.php` health route | Registered only when `KLOG_HEALTH_CHECK=true`. Answers during maintenance (Laravel's `ApplicationBuilder::withRouting` calls `PreventRequestsDuringMaintenance::except($health)`) |
| GET /sw.js, /robots.txt, /favicon.ico, /favicon.svg, /favicon-96x96.png, /apple-touch-icon.png, /icons/{name} | Static | `public/` (served by nginx before) | Embedded copies. No security headers and no maintenance 503: PHP never saw these requests (2.2). Status, `Content-Type` and body match the parity target's `php -S`, which serves an existing file for any method, so Go does too (`OPTIONS` and `POST` included; nginx's static module answered other methods itself, and no client of the app sends them). Like `php -S`, Go sends no `Last-Modified` or `ETag` and ignores `Range` here, where nginx sent validators (so 304 revalidation) and honored `Range`; the files are a few KiB, so a browser only refetches them in full (open question in section 19). These rows are not Laravel routes: a missing file under them (`/icons/missing.png`) gets the app's 404 on every method and never adds to an `Allow` list |

`TestRoutes_Golden` compares the table (method, URI, name, effective middleware in Laravel names, bindings) with
`testdata/golden/routes.json` in memory (as built: no `routes.golden.tsv` file), which `tools/golden` writes from
PHP (`Router::gatherRouteMiddleware` per route, so the order is Laravel's sorted, effective order). Its list of PHP
routes Go leaves out on purpose fails when one of them leaves the golden, so D42's PHP fix removes the skip too.

### 2.2 Pipeline

Each row's pipeline (below) is registered as that pattern's handler on one `http.ServeMux`, as a value of the
unexported type `rowHandler`. `web.Server.ServeHTTP` does, for every request:

1. Recover panics (500 page, logged at error).
2. Count the request in the in-flight `sync.WaitGroup` that shutdown waits on (8.3).
3. Path encoding (Laravel's `ValidatePathEncoding`, the first global middleware): when the percent-decoded path
   (`r.URL.Path`) is not valid UTF-8, answer 400 "Malformed URL." (2.8). Before maintenance, so `/%FF` is 400
   during maintenance too. A malformed escape (`/%zz`) never gets here: `net/http` answers it with a plain-text
   400 while reading the request (D36).
4. Maintenance (`PreventRequestsDuringMaintenance`, global): marker present (8.4), answer the 503 page with
   `Retry-After: 5`, except for paths under `/assets/`, the public files and `/up` when it is registered. Unmatched
   paths and `OPTIONS` get the 503 too. The exceptions are matched as `Request::is()` matches them, against the
   decoded path (`decodedPath()`), so `/%61ssets/...` and `/%75p` are exempt too.
5. Body size (`ValidatePostSize`, global): a `Content-Length` above `KLOG_MAX_REQUEST_SIZE` (PHP's `post_max_size`)
   is 413, for any path, method and body type, before anything reads the body. A body without one is held to the
   same bound as it is read (2.5 step 4).
6. Set the four security headers of `SecurityHeaders.php` on the response, except for the public files. PHP
   appends `SecurityHeaders`, so it is the innermost global middleware: the 400, 503 and 413 of steps 3 to 5 never
   pass through it and carry none of the headers, while 404, 405, `OPTIONS`, 419, 429, 500, assets and `/up` do.
   The public files were served by nginx, outside PHP. Every 413 goes through one responder (`tooLarge`), which
   clears every header set before it (the security headers, a throttle's `X-RateLimit-*`) and saves no session,
   wherever Go finds the overflow: a `Content-Length` over the limit, a body without one that passes the limit
   while it is read (PHP's `ValidatePostSize` answer), and input keys over 20 MiB (`TransformsRequest`'s), both
   global middleware that runs before `SecurityHeaders`, the session and every gate in PHP (step 8, 2.5).
7. Trim trailing slashes from the path, keeping `/`, on a shallow copy of the request and its URL (`Path` and
   `RawPath`): Laravel matches `rtrim($pathInfo, '/') ?: '/'` (`Routing/Matching/UriValidator.php`), so
   `/settings/` is the settings page and `//` is the feed.
8. Early input and method override: a urlencoded or JSON body (2.4), on any method, is read and parsed here,
   once (the `body` step reuses it), as PHP parsed it at startup. `TransformsRequest` (`TrimStrings` and
   `ConvertEmptyStringsToNull`, global, after `ValidatePostSize`) counts the keys of the query and of that body,
   each nested key with its dotted prefix (`validate.KeyBytes`); over 20 MiB it answers `PostTooLargeException`'s
   413 ("The cumulative size of the input keys is too large.") with no security headers and no session, before
   routing. A multipart body's keys are counted as its parts are read (2.5, D46). On a POST, a `_method` of
   `PATCH`, `PUT` or `DELETE` in that body becomes the method of the shallow copy (2.4). Laravel resolves the
   method while routing, so the 405 of an overridden method comes before the session and the CSRF check, as in
   PHP. There are no synthetic `POST` entries in the mux: classification sees the overridden method.
9. Classify with `mux.Handler(r)`. It is a pre-check only: it never fills path wildcards, so its result is never
   used to run a handler. An empty pattern is an unmatched route or method (2.8). A returned handler that is not a
   `rowHandler` is ServeMux's own 307 redirect, for a non-canonical path (`//settings`, `/media/../settings`) or a
   missing trailing slash before a `{path...}` wildcard (`/assets/abc`); Go answers the app's 404 there, as Laravel
   does (its route regexes match neither form, and nginx passes the raw URI to both apps). One exception: under
   `/assets/`, Laravel's `assets/{version}/{path}` with `{path}` `.*` does match a non-canonical path after the
   version (`/assets/<v>/css//app.css`, `/css/./`, `/css/../`), so Go treats it as that row: a GET gets the
   controller's 404 (an empty message), another method the 405 with `Allow: GET, HEAD` or the `OPTIONS` list.
10. Otherwise dispatch with `mux.ServeHTTP(w, r)`, which sets `r.PathValue` and `r.Pattern` and runs the row's
    pipeline. No code maps a pattern string back to a row in order to run it.

There is no CORS step: PHP's global `HandleCors` is removed first (D38), so `OPTIONS` on an unknown path, with or
without `Access-Control-Request-Method`, is the 404 of any unknown path on both apps.

There is no catch-all pattern. `TestRoutes_PathValues` requests every wildcard row and asserts that the handler
sees the value. The route matrix (2.9) includes `//settings`, `/media/../settings`, `/settings/`, `/assets/abc`,
`/media/%FF`, `/%FF`, an oversized `Content-Length`, `OPTIONS` requests (`OPTIONS /api/x` with
`Access-Control-Request-Method` among them, D38), a POST with `_method=GET`, `_method=DELETE` on `POST /memories`,
and unknown paths and `/%FF` during maintenance, on both targets. It also asserts whether the security headers are
present. `/%zz` is in the matrix too, skipped as transport-level: Cloudflare answers it in front of both apps (D36).

For a matched row, the pipeline is a slice of named steps built at startup from the row (only the steps the row
needs), run in order. The order is Laravel's effective order for that route (`csrf`, `auth`, `throttle`,
`bindings`, `user-active`, `two-factor`, `admin`, `block-in-demo`; on `POST /demo/login` the route's `throttle`
runs before `guest`, as Laravel sorts it). `TestPipeline_Order` compares each row's step names, mapped to Laravel
middleware names (`crossOrigin` and `csrf` both map to `csrf`; `clientIP`, `body` and `multipart` have none), for
every row, with the golden from 2.1, and checks that `multipart` follows every gate.

| # | Step | Laravel equivalent | What it does |
|---|---|---|---|
| 1 | `clientIP` | `trustProxies` | Section 2.6 |
| 2 | `session` | `StartSession`, `ShareErrorsFromSession` | Load or start the session. Skipped for `Static`. The remember cookie is read later, in `guest` / `auth` and `throttle` (5.3) |
| 3 | `crossOrigin` | `ValidateCsrfToken` (Go's header layer, section 6) | Unsafe methods: `http.CrossOriginProtection`, from the headers only, before any multipart part is read. 419 on failure |
| 4 | `body` | `TrimStrings`, `ConvertEmptyStringsToNull` | `Input` from the urlencoded or JSON body read before routing (2.2 step 8), the query string merged under the body (2.4). Multipart: the parts up to the first file part after a `_token` text part (2.5) |
| 5 | `csrf` | `ValidateCsrfToken` | Unsafe methods: the token (section 6). 419 on failure, after removing any file already spooled |
| 6 | `guest` / `auth` | `guest`, `auth` | Guest rows: signed in, 302 to `/`. Others, not signed in: a non-JSON `GET` (not `HEAD`) stores the current URL as the intended URL, any other non-JSON request stores the previous URL as `back` resolves it (2.8), then 302 `/login`; JSON stores nothing and gets 401 (`Redirector::guest`) |
| 7 | `throttle` | `throttle:*` | Section 11. On `demo.login` this step sits before `guest` |
| 8 | `bindings` | `SubstituteBindings` | Load `{memory}` (soft-deleted is 404), `{user}`, `{uploadSession}`; 404 with Laravel's model message |
| 9 | `user-active` | `EnsureUserActive.php` | `auth.Stale` true: kick (section 5.3) |
| 10 | `two-factor` | `EnsureTwoFactorChallenge.php` | Section 5.4 |
| 11 | `admin` | `RequireAdmin.php` | `abort(403)` |
| 12 | `multipart` | PHP engine upload parsing | Stream the remaining parts to `data/tmp/http/` (2.5); a `_token` text part among them is checked again (2.5 step 3) |
| 13 | `block-in-demo` | `BlockInDemo.php` | Redirect back with flash `error` (text copied from `BlockInDemo.php`) |
| 14 | `reset-gate` | none (D135) | Demo mode, unsafe methods: the 503 of maintenance mode, with no session saved, when a reset is running or ran since the request arrived; else the request holds the reset off until it ends |
| 15 | handler | controller, FormRequest | `authorize` (403), then parse and validate (422 or redirect back), then the body |

The order of the checks therefore equals PHP's: path encoding (400), maintenance (503), body size from
`Content-Length` (413), input key size (413), routing with the method override (404, 405), session, `CrossOriginProtection`, body parse,
CSRF token, then the route's gates. `multipart`
runs after the gates so an unauthenticated, throttled or forbidden client never makes the server spool a file sent
after `_token`, which is where every form puts it, while the CSRF decision still happens first (2.5).

### 2.3 What a handler gets

```go
type Request struct {
    HTTP   *http.Request     // named field, not embedded: handlers read input only through In
    Sess   *session.Session  // nil on Static rows
    User   *store.User       // nil on Public and Guest rows
    IP     netip.Addr
    JSON   bool              // port of Request::expectsJson, golden-tested
    In     *Input            // parsed, trimmed input (query for GET; body with the query merged under it otherwise)
    Files  []web.File        // spooled multipart files, removed when the request ends
    Memory *store.Memory     // set by BindMemory
    Target *store.User       // set by BindUser
    Upload *store.UploadSession // set by BindUpload
    Now    time.Time         // app clock, read once per request
}
```

Handlers are methods on `*web.Server`, which holds `*app.App` (services as fields), the parsed templates and the
asset version. No context lookups, no container.

As built in phase 3 the fields are named `R` (the `*http.Request`), `Session`, `User`, `Input` (a
`validate.Input` value), `ClientIP`, `HTTPS`, `Now`, `Route`, and `Memory`, `Target`, `Upload` for the bindings;
`JSON()` is a method (`expectsJson`), and the spooled files are `Input` values of kind file (validation sees them
there, as `$request->all()` merges files), so there is no `Files` field. Handlers still read input only through
`Input`.

### 2.4 Input parsing, `_method`, and validation entry

- Body kinds copy PHP 8.5, production's version, which `input_shape.json` is written with. Every unsafe row accepts
  a urlencoded form body, a JSON body and a multipart body. A body is JSON when its `Content-Type` contains `/json`
  or `+json` (Laravel's `isJson`), on any method, GET included, and it is then read as `getInputSource` reads it, so
  `_token` and `_method` can come from JSON. PUT, PATCH and DELETE bodies are parsed as a POST's: on PHP 8.4 and
  later Symfony's `Request::createFromGlobals` calls `request_parse_body()` for them (`Request.php` lines 316 to
  323). The media type is the `Content-Type` lowercased and cut at the first `;`, `,` or space, as PHP reads it.
  A body that is not urlencoded, JSON or multipart, or has no `Content-Type`, is empty input on every method.
  (This section first described PHP 8.2, where a PATCH without `Content-Type` was urlencoded and a multipart PATCH
  was empty; the phase-3 build follows the golden.) On a row that names no file fields, the file parts of a multipart body are
  spooled as on any row (2.5) and reach the form parser keyed by field name, as `$request->all()` merges
  files into what validation sees.
- One parse step builds `Input`: from the query string on GET and HEAD (plus a JSON body, as above); on POST,
  PUT, PATCH and DELETE from the body with the query string merged under it, as Laravel's `Request::input` does (`getInputSource()->all() +
  $this->query->all()`). A key in both keeps the body's value, query parameters count for validation and are flashed
  as old input, and a query-string `_token` is a `_token` (section 6). D22 still keeps `_method` out of the query
  string (its PHP fix); D33's PHP fix keeps reading `_token` from the input, which includes the query. A
  query-string `_token` does not end the multipart read of 2.5 early: a `_token` part later in the body wins, as in
  PHP. The token is read from the text input only: a file part named `_token` is not `input('_token')`. The step applies `TrimStrings` to every string of both sources except
  `password`, `password_confirmation` and `current_password`, then `ConvertEmptyStringsToNull`. The reference for
  the trim is `Str::trim`: at both ends it removes any run of Unicode whitespace (`\s` with UCP, so U+0085,
  U+1680, U+2028 and U+2029 too), of every code point of `Str::INVISIBLE_CHARACTERS` (supplementary ones included)
  and of `" \n\r\t\v\0"`. A value that is not valid UTF-8 gets PHP's plain `trim()` set only (the regular
  expression fails and `Str::trim` falls back), so a leading or trailing `\xFF` stays. The trim golden's corpus is
  generated from that constant plus the Unicode `White_Space` set, each code point at the start and at the end,
  with invalid UTF-8 cases.
- `Request.ParseForm` is never used: it reads the body only for POST, PUT and PATCH, so a real `DELETE` carrying
  `_token` in a urlencoded body (Laravel accepts it; Symfony parses form bodies for PUT, PATCH and DELETE) would
  get 419. Urlencoded bodies of every unsafe method are read through the bounded reader (2.5) and parsed with the
  port of PHP's `parse_str` (next item), never `url.ParseQuery`; a test sends a real `DELETE` with the token in the
  body.
- `Input` copies PHP's bracket parsing (the `parse_str` and `$_POST` rules) for urlencoded bodies, multipart text
  parts and the query string: nested keys (`a[b][c]`), string keys, `name[]` appends, explicit indices kept in the
  order sent (`a[2]` then `a[0]` stays in that order), a later scalar or array replacing an earlier value of the same
  key, dots and spaces in a top-level name turned into `_`, and PHP's `max_input_nesting_level` of 64 (a deeper key
  drops its top-level variable, as PHP does). Validation therefore sees PHP's shape and answers with the same keys
  (`tags[]` from the form, `types[0]=photo` from Laravel pagination links). A JSON body keeps its own structure.
  Golden `input_shape.json` (PHP's parsed array for a corpus of bodies and query strings) and `FuzzInputShape` pin
  it.
- JSON bodies decode into `map[string]any` on every unsafe row (the app's JavaScript sends JSON only to
  `POST /uploads/init`); type checks are done by hand so a non-string `mime_type` or an array `total_size` gives 422
  (`ChunkedUploadTest.php`, "returns validation errors instead of crashing"). A body that does not decode to an
  object is empty input, so validation answers as PHP does: for what `json_decode` refuses (a syntax error, trailing
  data after a valid object, invalid UTF-8, nesting deeper than its default depth of 512) it returns `null` and
  Laravel's `json()` holds an empty bag, and a top-level array, string, number or `null` carries none of the form's
  keys. `encoding/json` replaces invalid UTF-8 instead of failing, so the parser checks `utf8.Valid` first.
- `_method` follows D22's fixed rule, on every POST row, not only on patterns that have a PATCH or DELETE row. Only
  a POST is overridden, and only by a `_method` from a urlencoded or JSON body (never the query string, a multipart
  part or `X-HTTP-Method-Override`) whose value, trimmed as `TrimStrings` trims it (`Str::trim`, which runs before
  routing in PHP) and uppercased as Symfony does, is `PATCH`, `PUT` or `DELETE`. Any other value (`GET`, `POST`, an
  unknown verb, anything that is not all letters) is ignored and the request stays a POST, so `_method=GET` cannot
  skip CSRF and no `_method` gives a 400. The override is resolved before routing (2.2 step 8): the request goes to
  the row with that method and pattern, else gets the 405 of an unmatched method (2.8) with the overridden method in
  the message (`_method=PUT` gives "The PUT method is not supported..."), so `_method=DELETE` on `POST /memories` is
  405, as in PHP. Real PATCH and DELETE requests match their own rows (the JavaScript sends a real DELETE to cancel
  an upload).
- Each form has one struct and one parse function in `web/forms_*.go`, for example
  `func parseInitUpload(in *Input, lim media.Limits) (initUploadForm, *validate.Errors)`. The function checks the
  rules in the order PHP declares them, using `validate` helpers for the messages. There is no rule engine and no
  struct tags. `exists`, `unique` and `current_password` are plain store or `auth` calls inside the function.

### 2.5 Body limits and multipart

| Body | Limit |
|---|---|
| Any body, any route (forms, JSON, multipart, `uploads.chunk`, a type PHP never parses or no `Content-Type`) | `KLOG_MAX_REQUEST_SIZE` (default 64 MiB, production's `post_max_size`), the only size limit. A larger `Content-Length` is 413 before anything reads the body (2.2), whatever its type, method or route (`TestHTTP_OversizedBodyOfAnyTypeIs413`); a body without `Content-Length` (chunked transfer) is held to the same bound while it is read and gets the same 413 (step 4). nginx gives both apps the length of every body it buffers (2.7), as it gave PHP-FPM; the parity target's `php -S` passes no `CONTENT_LENGTH` for a chunked body, so its `ValidatePostSize` never answers one, and that case is transport-level (allowlist row `chunked-request-body`) |
| Fields of a urlencoded body or multipart text parts | The first 1,000 are kept and later ones ignored, copying PHP's `max_input_vars=1000`; every `name[]` value counts as one. A urlencoded body keeps 1,001: PHP stores the field that crosses the limit before it stops (`add_post_var`), and `input_shape.json` pins it |
| Query string | The first 1,000 fields are kept and later ones ignored, counted apart from the body, as PHP counts it. No length limit of its own beyond `MaxHeaderBytes` |
| JSON (any unsafe row) | Read up to the body limit, as PHP reads it. A body that does not decode to an object is empty input (2.4). More values than `KLOG_BODY_MEMORY_BUDGET` / 1 KiB is a 500 (D71) |
| `uploads.chunk` | The body limit. The chunk part is spooled to disk, never held in memory, so a chunk over `KLOG_UPLOAD_CHUNK_SIZE` reaches validation and gets the 422 `max` message, as in PHP |
| One file part | `KLOG_UPLOAD_PART_MAX_SIZE` (PHP's `upload_max_filesize`; default 64 MiB, production's value). A larger part's bytes are discarded and the field holds a failed upload (PHP's `UPLOAD_ERR_INI_SIZE`), so Laravel's rules answer as in PHP ("The media.0 failed to upload.", "The chunk failed to upload."), on the no-JS `media[]` path and on chunks alike |
| File parts, any multipart POST | The first 100 spooled, whatever their field; any past the 100th is ignored (D32, PHP's raised `max_file_uploads`). Never a 413 of its own |
| Parts of a multipart body | Parsing stops after 1,100 parts, text and file together, as PHP's `max_multipart_body_parts` (default `max_input_vars` + `max_file_uploads`); the rest of the body is ignored. A part whose `Content-Disposition` has neither a name nor a filename also ends the parse, keeping what came before (`rfc1867.c`, "File Upload Mime headers garbled"); a part with no `Content-Disposition` header at all is skipped without counting toward the 1,100, and the parse goes on |
| Boundary of a multipart body | Found as `rfc1867.c` finds it, not as RFC 2046 says (`phpBoundary`): the first `boundary` in the `Content-Type` (case-sensitive, else case-insensitive, anywhere, so `xboundary=` counts), then everything after the next `=`, up to a closing quote when it starts with one, else up to the first `,` or `;`. Spaces are kept (`boundary = abc` is ` abc`), RFC 2231 is not decoded, a later duplicate is ignored. With no `=` after it, no `boundary` at all, or an unclosed quote, PHP parses no part ("Missing boundary", "Invalid boundary"), and a body it cannot parse keeps the parts before the error: `$_POST` holds only those, but Laravel still merges the query (2.4), so a query `_token` still counts. The body is still read to its end against the size limit (step 4). An empty boundary (`boundary=`) is D47. Parity: `TestInput_MalformedMultipartKeepsTheQuery` |
| Keys of the input | `TransformsRequest`'s 20 MiB: the keys of the query plus those of the body (urlencoded, JSON or multipart text fields), each nested key counted with its dotted prefix. Over it, `PostTooLargeException`'s 413 (2.2 step 8; multipart, D46) |
| A stalled multipart body | 60 s without a byte while a read waits ends the request (`idleTimeout`, as nginx's `client_body_timeout`), which gives its spool reservation back. Multipart bodies have no overall deadline (uploads) |

A 413 is rendered as Laravel's `PostTooLargeException` (2.8). There are two, both PHP's: the body limit
(`ValidatePostSize`) and the key limit (`TransformsRequest`), which differ in the JSON message. No form, JSON,
chunk, file-part or query-string limit of Go's own answers 413. Server: `ReadHeaderTimeout` 10 s,
`IdleTimeout` 120 s, `MaxHeaderBytes` 64 KiB, no global read or write timeout (uploads, media streaming); every
urlencoded or JSON body gets a 30 s read deadline through `http.ResponseController`, set where that body is read
(2.2 step 8, before the route is known). A multipart body has no overall deadline, but a read that waits 60 s for
the client ends it (the table above): a timer that runs only while a read is blocked moves the connection's read
deadline into the past, so it never cuts the connection's background read after the body. Both need the original
writer:
`http.MaxBytesReader` is given the `http.ResponseWriter` the server passed in (it type-asserts the server's
response to close the connection on overflow), and every wrapping writer implements `Unwrap() http.ResponseWriter`
so `ResponseController` reaches it (5.2).

A `Content-Length` over `KLOG_MAX_REQUEST_SIZE` is answered by the global step before anything reads the body (2.2);
a body without one is read through `http.MaxBytesReader` at the same bound, and its overflow is that same 413. The
spooled file parts reach validation, so 21 files on `memories.store` redirect back with PHP's "You may upload a
maximum of 20 files." messages (`CreateMemoryTest.php`, "rejects more than 20 files"), as PHP does once
`max_file_uploads` is raised (D32). With more than 100 file parts the answer is the same message: PHP drops the
parts past the 100th silently, and Go copies that, so a `chunk` or `media[]` part among the first 100 is kept
whatever came before it; the body stays bounded by `KLOG_MAX_REQUEST_SIZE`. Fields past the 1,000th, in the body or
in the query string, are dropped while parsing and never reach `Input`, the form parser or old input, as PHP drops
them before Laravel starts.

Memory budget for bodies. PHP holds at most one request body per FPM worker, so the pool size bounds memory; Go
has no pool, and a urlencoded or JSON body is read into memory before the session or any gate. So every in-memory
body read first takes its `Content-Length` (or, without one, the bound) from a process-wide byte budget,
`KLOG_BODY_MEMORY_BUDGET` (default 256 MiB, at least `KLOG_MAX_REQUEST_SIZE`), and waits while the budget is
short, as a request waits for a free FPM worker. Parsing a urlencoded or JSON body copies it into a string and builds
strings no longer than it, so twice its bytes are reserved before the parse and given back after it, when the raw bytes
are garbage and the parsed strings fit in what the bytes hold (`TestBodyBudget_ParseReservation`). A JSON body also takes 1 KiB per value it holds (D71). That charge is reserved
before the body is parsed, at its bound: 1 KiB for each place a value can start (the top level and each `[`, `,`
or `:` byte, `validate.JSONValuesAtMost`), at most the whole budget, so a long string reserves little.
`FuzzJSONValuesAtMost` checks the bound is never below the parsed count. The body is parsed only once that is granted, and then gives back all but 1 KiB per parsed value, so
a request that waits for budget holds no parsed tree (`TestBodyBudget_JSONReservedBeforeParse`, on a public row and
on the login form). One with more values than the whole budget holds is a 500 (`TestBodyBudget_JSONValuesCharged`). Waiters are served in order: a request that would fit waits while
any request is queued before it, and when the first in line gives up (its deadline passed), those behind it that
now fit go at once rather than waiting for the next release (`TestBudget_TimedOutHeadGrantsTheWaitersBehind`). The
wait is bounded by the request's read deadline; on expiry the connection is closed, as PHP-FPM's queue timeout would. File parts and chunks are spooled to disk and take only
their buffers from the budget. Multipart text parts take their bytes as they arrive, and a request never waits
while it holds part of the budget (`budget.grow`): when more is not free at once, it gives its holding back and
waits for the whole, so two bodies that each hold some text cannot wait on each other until the deadline. Spooled bytes have a budget of their own, since PHP's pool also bounds how many
bodies are spooled at once: before a multipart body is read, the request reserves its `Content-Length` (or, without
one, the bound) from `KLOG_SPOOL_DISK_BUDGET` (default 1 GiB, at least `KLOG_MAX_REQUEST_SIZE`) and waits while the
budget is short, with the same deadline and the same close on expiry; the reservation is released when the request's
spool folder is removed. A file part is written through one descriptor at a time, so descriptors stay at one per
request. Nothing observable changes except waiting under load. Tests:
`TestBodyBudget_WaitsWhenShort` (its `memory` and `spool` cases), `TestBodyBudget_ReleasedOnEveryPath` (success,
parse error, 413, client disconnect, panic), `TestBodyBudget_NoWaitWhileHolding` (two multipart text bodies that
together need more than the budget, and a form body behind them),
`TestSpoolBudget_ReleasedWhenAMultipartBodyStalls` (headers and part of a body, then nothing),
`TestIdleBody_DisarmedOnceAReadReturns` (a handler that outlives the idle timeout keeps its context and the
keep-alive connection).

Multipart keeps Laravel's order (the token decides before any gate) and accepts what PHP accepts, while the memory
form, sent as a browser sends it, is never spooled before the gates:

1. The `body` step reads parts with `multipart.NewReader` on the boundary PHP finds (the table above), in order, until the first file part after a `_token`
   text part (its headers read, its bytes left for step 3), or the end of the body. Text parts go into `Input`; a
   file part met before any `_token` is spooled as in step 3, so `_token` after file parts is accepted as PHP
   accepts it, and text parts after `_token` are read too, so a later `_token` among them wins as in PHP. The
   memory form puts `@csrf` first (`memories/create.blade.php`) and browsers send parts in document order, so for
   that form nothing is spooled before the decision.
2. The `csrf` step takes the text input's `_token` (the body's, else the query string's, 2.4; never a file part
   named `_token`) when it is truthy, else `X-CSRF-TOKEN` (`VerifyCsrfToken::getTokenFromRequest`, section 6). PHP
   decides on the last `_token` part, so while parts remain a failing token is not the answer yet: the step reads
   on as in step 1, spooling files, to the next `_token` text part, and decides again. The chunk upload path
   (`resources/js/lib/chunked-upload.js` through `resources/js/lib/http.js`) sends only the header, so its whole
   body, up to `KLOG_MAX_REQUEST_SIZE`, is read first, the chunk spooled to disk as in step 3. On a failed check
   the spooled files are removed before the 419.
3. After the gates, the `multipart` step streams the rest: file parts into `data/tmp/http/<request id>/` through
   `os.Root`, text parts into `Input`, within the file-part and part limits of the table above. Never
   `ParseMultipartForm`, never the system temp folder. A `_token` text part met here is the one PHP would decide
   on, so the token is checked again (419 after removing the spooled files). Only a gate that answers before this
   step can make the outcome differ from PHP's, for a body no browser sends (D46).
4. When the request had no `Content-Length`, the rest of the body (the parts no step read, and anything after the
   closing boundary) is read and discarded at the same bound before the response; when a gate or any later step
   answered before the body was read to its end, an overflow answers the 413 instead of that response, as 2.5's
   table promises. A body no step reads (a type that is not urlencoded, JSON or multipart, a form type on a GET, or
   a multipart body that goes to a 404, a 405, the `OPTIONS` list, a public file or an asset) is drained the same
   way when the request is classified (2.2 step 9), before any of those answers, so its 413 comes first as
   `ValidatePostSize` came before routing; a multipart body answered before its `body` step (the
   cross-origin 419) is drained before that answer. A drain counts and discards, never keeps the bytes, and a body
   no step started gets the 60 s idle timeout of the table above. With a `Content-Length` the global step already
   decided. Tests: `TestBody_ChunkedOversizeBeforeEarlyGate` (a signed-in POST to `/login`, and a throttled one),
   `TestBody_ChunkedOversizeOfAnyType` (no `Content-Type`, `text/plain`, `application/octet-stream` and a form
   type on a GET, on a POST row, a GET row, an unknown path, a 405, `OPTIONS` and a public file, multipart on the
   last four and cross-origin, each under the bound too).

### 2.6 Client IP

nginx is a reverse proxy, so `RemoteAddr` is loopback. `KLOG_TRUSTED_PROXIES` (default `127.0.0.1/32,::1/128`)
applies in every mode. Client IP: if the direct peer is not trusted, it is the peer. Otherwise as Symfony's
`Request::getClientIps` (`normalizeAndFilterClientIps`): strip a port from each `X-Forwarded-For` entry
(brackets and anything after them from `[v6]:port`; `:port` from `v4:port` only when the entry has exactly one
colon, so `v4:1:2` stays invalid), drop entries that are not IP addresses, append the peer, then walk from the right,
skipping trusted addresses; the first untrusted address wins, and when every entry is trusted the leftmost
trusted one is used. `*`, `0.0.0.0/0` and `::/0` refuse to start. The demo behind Cloudflare adds Cloudflare's
ranges to the setting; nginx appends (2.7), so nothing is lost.

A request is HTTPS (Symfony's `isSecure`) when the direct peer is trusted and its `X-Forwarded-Proto` is `https`
(nginx sets it, 2.7), as PHP-FPM sees `HTTPS=on` from nginx; otherwise it is not. Only cookie `Secure` uses this
(`KLOG_SESSION_SECURE_COOKIE`, section 7).

### 2.7 nginx (reviewed artifact `go/deploy/nginx-klog.conf`)

```nginx
proxy_set_header Host              $http_host;                   # the raw Host, as PHP compares it (D33)
proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;   # append, never overwrite
proxy_set_header X-Forwarded-Proto $scheme;
proxy_http_version 1.1;

client_max_body_size 65m;

location / {                 proxy_read_timeout 60s;  proxy_pass http://127.0.0.1:8080; }
location = /memories {       proxy_read_timeout 300s; proxy_pass http://127.0.0.1:8080; }
location ^~ /uploads/ {      proxy_read_timeout 120s; proxy_pass http://127.0.0.1:8080; }
location ^~ /media/ {        proxy_buffering off;       proxy_read_timeout 300s; proxy_pass http://127.0.0.1:8080; }
```

Request bodies are buffered by nginx on every location (its default), as they were in front of PHP-FPM: the
binary gets a body only once the client has sent all of it, so a client that trickles a body ties up nginx's
temporary file, not the spool budget of 2.5. The first draft turned buffering off for `/memories` and `/uploads/`
to save a copy of the upload; the phase-3 security review found that a slow multipart body then held the spool
budget (a reservation of its whole `Content-Length`) for as long as it kept sending a byte a minute, and the idle
timeout of 2.5 only ends a body that stops completely. The copy costs disk I/O only.

The one size is `KLOG_MAX_REQUEST_SIZE` + 1 MiB on every location, so the app's own check answers every oversized
body as PHP's `ValidatePostSize` does (2.2), and a chunk over `KLOG_UPLOAD_CHUNK_SIZE` reaches validation (2.5); a
smaller nginx limit would be a 413 PHP never sends. A change to the setting updates this file in the same PR.
`klog config check` prints the value nginx must use. A malformed percent escape (`/%zz`) never reaches the app:
Cloudflare answers it first, and nginx itself would answer it with its own 400 (D36).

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
- Previous URL: after the handler returns, whatever the response (a page, a redirect from a gate, an error from a
  matched row), the session stores the request's path and query string as the previous URL when the method is
  `GET` (not `HEAD`), a row with a session matched (an unknown path stores nothing), `X-Requested-With` is not
  `XMLHttpRequest`, and none of `X-Moz`, `Purpose` and `Sec-Purpose` is `prefetch` (case-insensitive), as
  `StartSession::storeCurrentUrl` and `Request::prefetch` do. The query string is `fullUrl`'s, rebuilt as Symfony's
  `normalizeQueryString` does (`validate.ParseSymfonyQuery`, then `ksort`, then `http_build_query` RFC 3986):
  `HeaderUtils::parseQuery` hex-encodes each top-level name before `parse_str`, so `a.b` and `a b` stay apart
  from `a_b` where `Input` mangles them (2.4), and `ksort` compares numeric string keys as numbers (`10.5` after
  `9`, `1e3` after `5`). Test: `TestRedirectBack_PreviousURLKeepsQueryNames`. The app has no Precognition routes. `back` uses it
  when there is no same-origin `Referer` (D22). Same origin is `DropForeignReferer::isSameOrigin`: the
  `Referer`'s scheme, host and port against the request's, where both hosts keep an IPv6 literal's brackets
  (`parse_url` returns `[::1]` as the host, and so does Symfony's `getHost` for a `Host: [::1]:8000`), never
  `url.URL.Hostname`, which drops them. The CSRF `Origin` check (section 6) already compares hosts with their
  brackets on both sides. Tests: `TestSession_PreviousURLStoredOnEligibleGET` (each exclusion), a parity case
  submitting a form with no `Referer` after a GET, and `TestRedirectBack_IPv6HostKeepsItsBrackets` and
  `TestCsrf_OriginWithoutSecFetchSite_ComparesAnIPv6HostWithItsBrackets` (parity, through a bracketed `Host`).
- Flash: `rq.Sess.Next()` is written for the next request; `rq.Sess.Flash()` is what the previous request left.
  Lifetime is exactly one request of any kind, as Laravel's `_flash.new` and `_flash.old`.
- Errors and old input: `fail` on `*validate.Errors` flashes the error bag and the input minus `password`,
  `password_confirmation` and `current_password` (Laravel's `dontFlash`, which holds only those three, so `_token`
  and `_method` are flashed as PHP flashes them), then `back`. For JSON it
  answers 422 `{"message": <first message> + " (and N more error(s))", "errors": {field: [messages]}}`, keys in
  rule order (`media-upload.js` `extractErrorMessage` shows the first).
- Bags: `default`, `account`, `password`, `logout_others`, `invite` (`$errorBag` in `Requests/Settings/*.php`).
  Controller-added errors `invite`, `role`, `deactivate`, `screenshots`, `code`, `method`, `password` go to
  `default`, as PHP does.

| Error | HTML | JSON |
|---|---|---|
| malformed path (not valid UTF-8 once percent-decoded) | 400 page | 400 `{"message":"Malformed URL."}` |
| malformed percent escape (`/%zz`) | `net/http`'s plain-text 400 `400 Bad Request`, before any handler (D36) | same |
| maintenance | 503 page, `Retry-After: 5` | 503 `{"message":"Service Unavailable"}`, `Retry-After: 5` |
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
  route table, never from ServeMux's `Allow` header (which lists the methods in alphabetical order): probe
  `mux.Handler` with a copy of the request per verb of `Router::$verbs` order (`GET`, `HEAD`, `POST`, `PUT`,
  `PATCH`, `DELETE`, `OPTIONS`) except the request's own (after the override of 2.2 step 8), and keep the verbs
  whose pattern belongs to a row (`GET` rows also answer `HEAD`). The 405 `Allow` header joins them with `, `;
  the `OPTIONS` answer joins them with `,`. `<path>` is Laravel's `Request::path()`: the raw path with leading and
  trailing slashes trimmed, `/` for the root.
- JSON error bodies and error page texts come from `testdata/golden/http_errors.json`, captured from PHP, as
  templates with `<path>`, `<METHOD>` and `<list>` placeholders where Laravel builds the text from the request.
  Error pages copy the text and markup of Laravel's framework views (`minimal.blade.php` and the per-status views)
  into `web/templates/errors/`. A status without a framework view (400, 405, 413; Laravel has no `errors::4xx`)
  gets the fallback exception page Laravel renders with debug off, copied from the same golden. The 400, the
  maintenance 503 and every 413 carry no security headers (2.2). There is no debug mode; no response contains an
  error string, stack or SQL (the 404 and 405 texts above are what Laravel sends with debug off, since HTTP
  exception messages are kept).

### 2.9 How a forgotten gate is caught

1. Startup checks on the table (2.1).
2. A generated matrix: every row of `routes.json` (plus the public files), per method, against every principal
   state (anonymous with no token, guest session, signed in with 2FA pending, member, admin, deactivated, stale
   epoch, remember cookie only), asserting status, `Location` and the cookies set or forgotten. The parity test
   `TestMatrix_TargetMatchesTable` writes `parity/testdata/matrix.tsv` from the PHP app (`-update`) and runs it
   against both targets; `web/matrix_test.go` runs it against the Go server in process. Demo on is
   `TestDemo_Matrix` (phase 10).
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
| The other `vendor/pagination/*` views | not ported | Unused |

### 3.2 Mechanics

- `web.NewViews(fsys fs.FS) (*Views, error)` parses at startup: one `*template.Template` per page, cloned from a
  base set (layouts, components, partials) plus the page file. A parse error stops `serve`, so it fails every
  test that builds a server.
- `render` executes into a buffer and writes only on success, so a template error is a 500 page, never half a page.
- Every page model embeds `web.Page{AppName, CSRF, Assets, Demo demo.Banner, Flash, Errors, Old}`.
- Template functions are a closed list, none returns markup: `old`, `oldList`, `hasError`, `firstError` (Blade's
  `$message` is the first message of a key), `errorsFor` (the admin key list on the settings page), `plural`
  (`Str::plural` for the two English words used), `ucfirst`, `dateYMD`, `dateMJY`, `contains`, and `route`. The
  phase-3 build added `route` (name and parameters to a path, from the route table), so a template names a row
  as Blade's `route()` does, and an unknown name or a missing parameter is a render error, as Laravel's
  `Route [x] not defined` is; it returns a path, never markup.
  View models may still carry ready paths where a handler builds them.
- URLs in HTML are paths (`action="/settings/account"`); PHP's `route()` gives absolute URLs from the request
  host. The page comparison normalizer resolves both against the page URL (an absolute-URL normalization row).
- Inline scripts and `onclick` handlers stay as they are. Server values inside a script use `html/template`'s
  JavaScript-context escaping (`{{.StatusURL}}` replaces `@json(route(...))` in `screenshots.blade.php`). That
  escaper writes a string through `json.Marshal` (`html/template/js.go`, `jsValEscaper`), so Go emits
  `"/settings/screenshots/status"`, while Blade's `@json` emits an absolute URL with escaped slashes. The page
  comparison normalizer therefore also decodes JSON string literals inside inline scripts and resolves URL values
  against the page URL, as it does for attributes (same normalization row).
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

- `Memory` and `Extract` are the HTML spike's byte-identical ports (`html-parity/go/phpcompat` and
  `html-parity/go/klog`, relative to the archive's `spikes/` folder; section 17), held to PHP goldens with no
  normalization.
- Read path: the stored-content check scans the stored string. Memory content may contain only `strong`, `em`,
  `br`, `a` with `href` (http or https), `target`, `rel` in the exact form the sanitizer writes, plus bare `<p>` and
  `</p>` (`DemoSeeder.php` `paragraphs()` writes them without the sanitizer). Clipping content may contain only
  `h1` to `h6`, `p`, `ul`, `ol`, `li`, `br`, `blockquote` without attributes (`WebClippingContentService.php`
  `ALLOWED_TAGS`). End tags of those names are accepted with junk after the name (rows written before the writers
  dropped it), up to the `>` where a browser's tokenizer ends the tag, and rejected when a quoted value in the junk
  is still open at the end of the content, since it would swallow the page markup after it. Content that passes is
  emitted byte for byte. Content that fails is emitted escaped, and the
  card builder in `web` logs it at warning with the row id. This is the PHP fix of D26 (the memory card gets the
  same check, with a PHP test, before phase 5), ported unchanged, so nothing differs. If D26 is declined, both
  functions return the stored string as trusted HTML unchecked, as PHP prints it raw. The importer report lists
  every failing row before cutover.
- `FuzzSanitize` and `FuzzExtract` assert that every output of the write path passes the read-path check. A fuzz
  hit is a PHP bug, fixed in PHP first. PHP's `StoredContentCheckTest` also parses whatever the check accepts with
  an HTML5 parser (`Dom\HTMLDocument`) and requires the markup after it to survive, and `tools/htmloracle` does the
  same for the goldens. There is no idempotence property: the sanitizer is not idempotent.
- QR code: `auth.QRMatrix(text string) ([][]bool, error)`, written from ISO/IEC 18004 (byte mode, level L,
  versions 1 to 40, the mask with the lowest penalty); the spike's encoder is not used. Versions up to 40 cover the
  otpauth URI of a 255-character email (the `max:255` of `InviteUserRequest.php` and `UpdateAccountRequest.php`); a
  text past version 40 is an error and a 500, as PHP's library throws on it. No golden pins the matrix to PHP's:
  `qr_test.go` reads each symbol back with a reader that shares no table with the encoder, and with `zbarimg`
  where it is installed (CI installs `zbar-tools`). `components/qr.tmpl` draws the SVG from the matrix with
  explicit `width` and `height` (an SVG with only a `viewBox` renders at 0 x 0 in the existing wrapper). The
  markup is Go's own; whether PHP shows a scannable code at all is D30.
- `TestViewModels_NoRawHTMLFields` walks every view model by reflection and fails on any field of type
  `template.HTML`, `JS`, `CSS`, `URL`, `HTMLAttr` or `Srcset`.

### 3.4 Pagination and dates

- `web.Paginator` reproduces `LengthAwarePaginator` with its `UrlWindow` (three pages on each side, `...`
  elements), `firstItem`, `lastItem`, `total`, and Laravel's current-page resolution (`?page=abc`, `0` and negatives
  mean page 1; a page past the end renders the empty state, as PHP).
- Links are path plus query. The feed links carry only `page`. Search links are on the path as it was requested
  (`/%73earch` stays so, as `url()` keeps it) and keep the query string the way
  `withQueryString()` does, arrays in indexed form (`types%5B0%5D=photo`), encoded as `Arr::query`, that is
  `http_build_query(..., PHP_QUERY_RFC3986)` (a space is `%20`, not `+`; Go's `url.Values.Encode` is not used). Only
  the query string's values are carried (never a JSON body's), top-level integer keys are numbered again from 0
  (`array_merge`), and `page` comes last.
- Dates are UTC (`config/app.php`). `memory_date` shows as `M j, Y` with `datetime="Y-m-d"`. The invite mail's
  `diffForHumans` and `toDayDateTimeString`, and the error mail's time format, are small ports in `mail` with PHP
  goldens.
- Golden: `pagination.json` (a grid of totals, per-page and current pages of the feed's links); the search links
  are in `search_page.json`.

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
  immutable`; no session, no cookie, no CSRF; served during maintenance. The body, ranges and `Last-Modified` go
  through the same `BinaryFileResponse` handler as media (9.4), as PHP's `response()->file()`. An embedded file
  has no modification time, so `Last-Modified` is the running binary's modification time, read once at start (PHP
  sends the file's, which a deploy also resets; parity normalizes the value).
- `public/sw.js` is served unchanged (`CACHE_NAME = 'klog-v2'`, cache-first for `/assets/`, never caches
  `/media/`), with the same headers as the other public files (2.1); PHP sends no `Cache-Control` of its own for
  it.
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
  the writer), no error-level log (section 10), and no nested `Write`. `Write` records the goroutine running its
  callback and puts a marker in the context; a nested call (from that goroutine whatever context it gets, or from
  any goroutine given the callback's context) panics under `go test` and returns an error otherwise, since a nested `BeginTx` on the one-connection
  pool would wait for its own caller. Functions that write as part of a larger rule take the caller's `*Tx`
  (`store.Attempt`, `store.Hit`, `store.ClearAttempts`, `store.EnqueueJob`) and never open their own.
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
- A panic inside the store is recovered by whoever runs the work (request, worker, scheduler) and does not kill
  them.
- Driver fallback: `storetest.Run(t, drv)` holds the store conformance tests, and takes any driver. CI runs them on
  the app's driver only. A nested module `tools/moderncdb`, running them against `modernc.org/sqlite` v1.64.0
  without adding it to the app's `go.mod`, was planned and is not built: it needs a module download and the owner's
  approval. Whether to build it or drop it is open (section 19; recommended: drop).
- The one exception to "SQL lives in `store`" is the importer: its statements read Laravel's schema, not Go's, so
  they are `const` strings named `...SQL` in `importer/read.go`, and `importer.TestLaravelReads_Prepare` prepares
  each of them against a database built from `schema.json`. The exception leaves with the importer after cutover.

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
- Deterministic order, so results do not depend on SQLite's plan. Feed: `ORDER BY memory_date DESC, id DESC`. PHP's
  `latest('memory_date')` has no tie-break, so the feed's ties come in the order PHP's query returns them; that order
  is pinned, expected to be `id DESC`, and confirmed against PHP in phase 5 by golden `feed_order.json` (PHP's feed
  pages for memories sharing a `memory_date`, inserted out of date order). If PHP's order differs, Go's `ORDER BY`
  copies it. Parity compares the feed order exactly on both targets. Search: `ORDER BY rank, memories.id`, or the
  feed's order when there is no text; parity
  compares sets within near-equal score groups, since PHP itself orders them differently across platforms (SQLite
  spike). Clipping batches: `ORDER BY id` (PHP's `limit(10)` in `FetchClippingContent.php` and
  `ScreenshotClippings.php` has no order).
- Inside a card, `LoadCards` orders tags by tag id, children by pivot id (the order they were attached), and media,
  clipping screenshots and clippings by id, never by `media."order"` (golden `feed_order.json`: children come
  `[3,1,2]` when attached in that order). PHP's eager loads have no `ORDER BY` (`Memory.php` `tags()`,
  `children()`, `media()`; `MemoryCard.php` uses them as loaded), and those are the orders SQLite returns them in
  on this schema, so a card lists tags in creation order and children in attach order, not alphabetically. A
  page-comparison fixture has tag and child names that are not in id order.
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
  `import-laravel`, `backup` and `version` read it unchanged, and every other command refuses it.
- `TestSchema_MatchesLaravel` compares `PRAGMA table_info` and `index_list` of the Go schema with
  `testdata/golden/schema.json` (dumped from a freshly migrated Laravel database), with the listed differences.
  `TestQueries_Prepare` prepares every SQL constant against the migrated schema.

### 4.4 Transactions that carry a rule

| Rule | Where | How |
|---|---|---|
| Last active admin cannot be demoted or deactivated; no self-demotion or self-deactivation | `auth.ChangeRole`, `auth.Deactivate`, shared by settings and `klog user change-role` | One `Write`: load target, count active admins, refuse with the PHP messages (`UserManagementController.php`, `ChangeUserRoleCommand.php`), update. The single writer serializes; PHP's `lockForUpdate` is a no-op on SQLite (D20) |
| Invite accepted once, never after expiry | `auth.AcceptInvite` | `UPDATE user_invites SET accepted_at = ?1, updated_at = ?1 WHERE id = ?2 AND accepted_at IS NULL` (expiry is checked before, in the lookup, as PHP's `findUsable`); 0 rows is 404 |
| Recovery code spent once | `auth.SpendRecoveryCode` | Find the matching hash outside any `Write` (up to 8 bcrypt compares, `TwoFactorService.php` lines 89 to 105), then in one `Write` re-read the column and remove that exact hash string; if it is already gone, the attempt fails as an invalid code (D19) |
| Upload attached once | `memories.Create` | D9: once an upload's media row exists, the claim deletes its `upload_sessions` row in the memory `Write`, so the same id again, in the same request or a later one, is a 404 for the whole request (a failed store keeps the row) |
| Chunk index recorded once, assembly started once | `media.StoreChunk` | One short `Write` adds the index to `received_chunk_indices` when absent and, when that completes the set, inserts the assembly marker in `kv` (keyed by the session id, 10 minutes) unless one is there; only the request that inserted it assembles. Overlapping requests for one session lose no index and assemble once (D37) |
| Memory with all its parts | `memories.Create` | Memory, media rows, jobs, clippings, children, tags (found, restored or created as `Child::findOrCreateByName` and `Tag::findOrCreateByName` do) and the FTS rows in one `Write` (D10, D21) |
| Throttle counts | `store.Attempt(ctx, tx, ...)` | Increment-and-read inside the caller's short `Write`, before the guarded work (section 11) |
| An invite whose mail fails leaves no rows; a failed resend keeps the old invite | `auth.Invite`, `auth.ResendInvite` | Invite: one `Write` inserts the stub user and the invite (a concurrent invite of the same email fails on the unique index here, before any mail), then the mail is sent, and a send failure deletes both in a second `Write`. Resend: mail first, then one `Write` that replaces the invite (5.5) |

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
  writes `VACUUM INTO` makes to its output, with "attempt to write a readonly database", so the read pool cannot run
  it; on a `mode=ro` connection SQLite opens the `INTO` file read-write itself). It creates a temporary folder in
  `DEST`'s directory with `os.MkdirTemp` (mode 0700, which a umask can only narrow) and runs `VACUUM INTO` a new
  file inside it. SQLite creates that file with the umask's mode, but no other local user can reach it through the
  folder. The target is never a pre-created empty file: SQLite documents accepting one, but macOS's own SQLite
  3.54.0 refuses it with "output file already exists". It then sets the file to 0600, fsyncs it, hard-links it to
  `DEST` (which fails if `DEST` exists, so an existing file is never replaced), removes the temporary file and
  folder, and fsyncs `DEST`'s directory, so the link and the removals survive a power loss; only then does it
  report success. Any error removes the temporary folder and what is in it. SQLite
  documents the output of `VACUUM INTO` as a consistent snapshot, and in WAL mode the read does not block the
  running server. `storetest` runs a backup beside concurrent writes, opens the result and compares row counts,
  against both drivers, which also confirms the behavior on the SQLite version the driver embeds.
- A clean shutdown that drained every request checkpoints with `TRUNCATE` (8.3), so a stopped data folder is one
  database file; after a forced stop the `-wal` file remains and SQLite recovers it at the next open. The commands
  that run beside a server (`user`, `memories delete`, `search reindex`) close without that checkpoint: beside a
  reader it waits out the busy timeout, holds up writes, and would fail a command whose work is committed. SQLite
  still checkpoints when the last connection closes.
- Run `klog backup` before starting a binary whose schema is newer: `serve` migrates at start, and `backup` reads
  the older schema unchanged (4.3). The deploy notes say so.
- A complete backup is: the database snapshot, copies of `data/media/` and `data/chunks/` consistent with it,
  `KLOG_SECRET` and every value in `KLOG_PREVIOUS_SECRETS` (sealed columns are never re-sealed after a rotation, so
  rows sealed under an older secret need it; without them, 2FA secrets and recovery codes cannot be read; plan).
  `deploy/klog.env.example` says so next to the secrets, and adds: drop a previous secret only after `klog
  secrets status` reports no column sealed with it.
- `klog backup --media DEST` makes the database snapshot and the file copies consistent. Every removal of a file or
  folder under `data/media/` or `data/chunks/` (a conversion's old original after commit, an upload cancel, the
  chunk folder deleted by assembly, the 03:00 cleanup, the invite purge, the demo reset) holds a shared `flock` on
  `data/locks/file-removals`, in the server and in every CLI process. The backup takes that lock exclusively, runs
  `VACUUM INTO`, copies `data/media/` and `data/chunks/` (hard links when `DEST` is on the same file system,
  otherwise copies created 0600 in folders created 0700), and releases the lock. A chunk file is in place before the
  `Write` that records its index (9.3), so every index in the snapshot has its file; files added meanwhile are
  extras no row names, and no file a snapshot row names can be removed before it is copied. A removal never waits
  for the lock, since a backup can hold it for minutes, longer than nginx waits for an upload's answer:
  `media.Removals.Remove` tries the shared lock without waiting and, while a backup holds it, queues the name and
  returns. The job worker removes the same way, so no job waits for a backup. A conversion writes the same name on
  every attempt, so before it puts its file there it drops any removal still queued for that name
  (`Removals.Forget`), or an attempt whose recording failed during a backup would later take the retry's file.
  `serve` runs `Removals.Run`, which
  removes queued names once the lock is free, and drains the queue at stop (5 s, 8.3); a CLI command drains it
  before it exits. A queued removal is lost when the process ends first (a crash, or a stop while a backup still
  holds the lock, which logs the names): that only leaves files no row names.
  `DEST` is a new folder laid out like a data folder: `klog.sqlite`, `media/` and `chunks/` (each present, empty
  when the source folder is missing), folders 0700. It is built in a temporary sibling (`.klog-backup-*`) and
  renamed to `DEST` only when complete, so an existing `DEST` is refused (as for the file backup) and a failed run
  leaves nothing. A `DEST` inside `data/media/` or `data/chunks/` is refused too, since the backup would copy
  itself. Anything under `media/` or `chunks/` that is not a regular file or a folder (a symlink) fails the
  backup. After the lock is released, every copied file is fsynced, then every folder deepest first, then the
  temporary folder; after the rename, `DEST`'s parent; only then is success reported. Tests:
  `TestBackup_MediaConsistentWithSnapshot` (a conversion commits and removes its original during the backup),
  `TestBackup_ChunksConsistentWithSnapshot` (a chunk arrives and an assembly deletes its folder during the
  backup), `TestBackup_RemovalDeferredUntilLockReleased` (an upload cancel during the backup answers at once, its
  removal queued and done once the backup ends), `TestBackup_MediaLayoutAndModes`,
  `TestBackup_MediaCopiesWhenItCannotLink`, `TestBackup_MediaRefusals`, `TestBackup_DestSpellings` (a trailing
  slash, and a `DEST` seen from a working folder reached through a symlink, are read as the kernel reads them),
  `TestBackup_WaitsForARemovalBeforeTheSnapshot`, `TestBackup_HoldsTheLockWhileItCopies`,
  `TestBackup_UploadDuringBackup`, `TestBackup_SkipsAFileThatVanished`, `TestBackup_CancelledCopyLeavesNothing`.

---

## 5. Sessions and authentication

### 5.1 What is stored where

| Item | Client | Server |
|---|---|---|
| Session | Cookie `klog_session`: 32 random bytes, base64url. `HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` as `KLOG_SESSION_SECURE_COOKIE` decides (section 7), `Max-Age` = `KLOG_SESSION_LIFETIME` minutes, re-sent on every response that has a session | `sessions(id_hash BLOB PRIMARY KEY, user_id INTEGER, auth_epoch INTEGER, two_factor_ok INTEGER, csrf_token TEXT, data TEXT, created_at INTEGER, last_seen_at INTEGER)`; `id_hash` = SHA-256 of the cookie value |
| Signed-in user, epoch stamp | | `user_id`, `auth_epoch` (PHP `auth.epoch`, D40) |
| 2FA passed in this session | | `two_factor_ok` (PHP `two_factor_confirmed`) |
| CSRF token | `_token` fields, `<meta name="csrf-token">` | `csrf_token`: 40 alphanumeric characters (Laravel's length) |
| Flash, old input, error bags, intended URL, previous URL | | `data`: JSON of `session.Data` |
| Pending authenticator secret | | `data.pending_totp`, sealed (`k1:`, AAD `session-pending-totp:<csrf_token>`); PHP `two_factor_setup_secret` |
| Flashed recovery codes | Shown once on `/settings` | `data` flash `recovery_codes`, sealed (AAD `session-recovery-codes:<csrf_token>`) |
| Authenticator password step | | `data.totp_authorized_at`, its Unix time; PHP `two_factor_setup_authorized_at` (D5) |
| Remember me | Cookie `klog_remember`: `<user id>\|<base64url HMAC-SHA256(k_remember, user id, remember_token, password hash)>`. Same attributes, `Max-Age` 400 days (Laravel's 576000 minutes) | `users.remember_token` (60 characters, as Laravel) |
| 2FA remembered device | Cookie `two_factor_remember` (name kept; `TwoFactorChallengeTest.php` asserts it): 64 characters | `two_factor_remembered_devices`: SHA-256 hex, `expires_at`, `last_used_at` (unchanged) |
| Email code | Mailed | `kv["two_factor_code:<user id>"]` = HMAC-SHA256(k_code, user id, code), 10 minutes |
| Login throttle, 2FA failures, route throttles | | `kv` (section 11) |
| TOTP secret, recovery codes | | `users.two_factor_secret`, `users.two_factor_recovery_codes`, sealed `k1:` with AAD `users.<column>:<id>`; codes stay bcrypt hashes inside |
| Password | | `users.password`, bcrypt `$2y$` |
| Session epoch | | `users.session_epoch` (integer, D40), written with `users.session_invalidated_at` only by `auth.Revoke` |
| Invite token | Mailed URL | `user_invites.token` (unchanged) |

Subkeys come from `KLOG_SECRET` through HKDF-SHA256 with labels `klog/columns/v1`, `klog/session/v1`,
`klog/remember/v1`, `klog/email-code/v1`. Every response of a row with the `session` step saves a session and sets
its cookie, a guest's included, as Laravel's `StartSession` does on the database driver; the 04:30 housekeeping
deletes expired rows (8.2). Sessions expire `KLOG_SESSION_LIFETIME` minutes after `last_seen_at`, which is
written on every request that has a session, as Laravel's database session handler writes `last_activity` on
every save, so a session expires exactly when PHP's would.

### 5.2 Session mechanics

```go
package session
type Store struct { /* db, now, rand, box, lifetime, secure */ }
type Session struct {
    UserID      int64  // 0 = guest
    AuthEpoch   int64  // users.session_epoch when signed in or moved by Revoke
    TwoFactorOK bool
    CSRF        string
    Data        Data
    /* id hash, isNew, lastSeen */
}
func (s *Store) Load(ctx context.Context, r *http.Request) (*Session, error) // never nil
// Called inside the login's Write with the id and session_epoch of the users row the credential was checked
// against: new id and CSRF, old row gone, AuthEpoch = authEpoch (the checked row's value, never a later read,
// 5.3, D40), TwoFactorOK = false.
func (s *Store) Login(tx *store.Tx, sess *Session, userID, authEpoch int64) error
func (s *Store) Invalidate(ctx context.Context, sess *Session) error // logout and kick: delete row, new id, empty data, new CSRF
// Saves the session and sets its cookie; the pipeline calls it before the first byte of the response.
func (s *Store) Commit(ctx context.Context, w http.ResponseWriter, sess *Session, https bool) error
```

There is no id rotation on 2FA success: `TwoFactorChallengeController::verify` only puts `two_factor_confirmed` in
the session, and the id was already regenerated at login.

Settings actions do rotate it, keeping the CSRF token, the data and the signed-in user: turning two-factor on (enable
with email, authenticator confirm), which also marks the new session passed (D97); the authenticator's password step,
before it stores its time (D5); and password change, "log out other devices" and regenerating the recovery codes
(D100). `Store.Migrate` does that; `Login` will not do, since it replaces the token and
clears the pass. `Migrate` deletes the old row and inserts the new one itself, with `user_id` and `auth_epoch`
(which `Commit` never writes) and `two_factor_ok`. What is sealed to a session (`pending_totp`, flashed recovery
codes) is bound to its CSRF token, not its id, so it still opens after `Migrate`, and `Login` and `Invalidate`, which
replace the token, leave it behind. A `Write` that
does not commit leaves the session as it was (`Tx.OnRollback`, used by `Migrate` and `Login`), so a failed commit
does not sign anyone out. Of two password steps at once, the second finds its row gone, writes nothing and answers
the redirect without a cookie (D112).

- `Store.Login` is the only function that attaches a user. Password login, demo login, invite accept and the
  remember cookie all call it. Laravel regenerates the id in all four (the recaller path through
  `SessionGuard::updateSession`), keeping the data and deleting the old row (`regenerate(true)`). It also replaces
  `_token` (`Session\Store::regenerate` calls `regenerateToken`), so Go replaces the CSRF token on login as on
  logout and kick: a form loaded before login answers 419 after it, as in PHP.
- `Commit` wraps the writer: on the first `WriteHeader` or `Write`, before any byte leaves, it saves the session
  (every request does, with `last_seen_at`, 5.1) and sets `Set-Cookie`. This covers pages, redirects, JSON, 204
  and media files (9.4). A save error at that point becomes a 500, since nothing was sent yet. If a pipeline
  returns without writing anything, net/http would finish the response on the inner writer and skip the hook, so
  the pipeline calls the commit itself after the handler returns when nothing was written.
- Every wrapping writer (`Commit`'s, the status-capturing one of the request log) implements
  `Unwrap() http.ResponseWriter`, so `http.ResponseController` (read deadlines, flushing) reaches the server's
  writer. `TestResponseWriter_Unwrap` calls `SetReadDeadline` through the full wrapper stack of a form route and
  expects success. `Unwrap` does not reach `io.ReaderFrom`: `io.Copy` only type-asserts the writer it is given. So
  each wrapper also implements `ReadFrom(io.Reader) (int64, error)`, keeping its own bookkeeping (`Commit`'s runs
  the commit hook first; the log wrapper records status 200 if unset and the byte count), then delegating with
  `if rf, ok := inner.(io.ReaderFrom); ok { return rf.ReadFrom(r) }; return io.Copy(struct{ io.Writer }{inner}, r)`
  so it never recurses into itself. `TestResponseWriter_ReadFrom` serves a media file through the full stack and
  checks that the inner writer's `ReadFrom` ran (sendfile).
- Save is update-only for a row that was loaded (`UPDATE ... WHERE id_hash = ?`), and never writes `user_id` or
  `auth_epoch`: only `Store.Login` sets them and only `auth.Revoke` moves the acting session's epoch, so a slow
  request on the acting session that saves after a revocation cannot put the old epoch back
  (`TestSession_SaveKeepsRevokedEpoch`). INSERT happens only for an id
  created in this request. A loaded row that is gone (logged out or deactivated meanwhile) is not recreated.
  `TestSession_LogoutRaceDoesNotResurrect` runs a slow request alongside a logout. Save never clears `two_factor_ok`
  (`MAX(two_factor_ok, ?)`), so a request that loaded the session before the challenge passed cannot undo the pass
  by saving late (D58, `TestSession_StaleSaveKeepsTwoFactorPass`). Only `Store.Login` (a new row) and `Invalidate`
  (the row deleted) start a session without it; a later phase that must clear it on the same id needs its own
  explicit write, never a plain save.
- Flash generations: at load, `Data.Flash` takes what the previous request put in `Data.Next`, and `Data.Next`
  starts empty. A flash therefore lives for exactly one following request, whatever kind (Laravel's `ageFlashData`).

### 5.3 Login, the epoch and revocation

Login (`LoginRequest.php`, `LoginController.php`): validate (`email` required, string, email; `password` required,
string); reserve a throttle attempt on the `LoginRequest::throttleKey()` key (5 per 60 s); throttled is the
`auth.throttle` message on `email`, not a 429; load the user by email; missing, deactivated or wrong password all
run one bcrypt comparison, take at least 200 ms (the timebox of `SessionGuard::attempt`, which covers all three in
PHP since D31) and fail with the one `auth.failed` message on `email`. With no user, the comparison is against
PHP's `DUMMY_HASH` when `KLOG_BCRYPT_COST` is 12; at any other cost the login instead hashes a fixed value at the
configured cost (`TimingSafeUserProvider`'s rule), never the submitted password. Success clears the
throttle, rehashes when the stored cost
differs from `KLOG_BCRYPT_COST` (Laravel's `rehash_on_login`; the UPDATE matches the hash that was verified, so a
password changed meanwhile is never overwritten, D51), calls `Store.Login`, sets the remember cookie when
asked, and redirects to the intended URL or `/`. Before setting the remember cookie it writes a fresh 60-character
`remember_token` when the stored one is empty, in the same `Write` as the login (`ensureRememberTokenIsSet`).
The cookie is made over the token of the row the password was checked
against, as `queueRecallerCookie` reads the model: a stored token is used as it is, and an empty one is filled only
while it is still empty (`WHERE remember_token` is empty). A revocation that cycles the token while the login runs
its bcrypt therefore kills that login's cookie, as in PHP, and it stays dead after a reactivation. Where PHP would
overwrite the cycle (an empty stored token), Go keeps the cycle and sets no remember cookie, so no cookie's HMAC
ever covers an empty token (D57).

```go
// The only predicate (EnsureUserActive.php, with D40's fix).
func Stale(sess *session.Session, u store.User) bool {
    return u.DeactivatedAt.Valid || sess.AuthEpoch < u.SessionEpoch
}

type Revocation struct {
    Password      store.Text // the new hash, written in the same UPDATE, when Valid
    Deactivate    bool       // sets deactivated_at and deletes the user's sessions rows; Keep must be zero
    CycleToken    bool       // a new 60-character remember_token
    DeleteDevices bool       // remembered 2FA devices, except Keep.DeviceHash
}

type Keep struct {
    Session    *session.Session // moved to the new epoch; nil for deactivation and the CLI
    DeviceHash string           // remembered 2FA device to keep
}

// The only writer of users.session_epoch and users.session_invalidated_at: one UPDATE increments the epoch and
// sets session_invalidated_at and updated_at to now, with what r changes, in the caller's Write; keep.Session
// takes the epoch that UPDATE returns, which Revoke also returns, but only from the epoch just before it: a kept
// session an earlier revocation made stale is session.ErrEpochMoved, and the Write rolls back (D55).
func (s *Service) Revoke(ctx context.Context, tx *store.Tx, userID int64, r Revocation, keep Keep) (int64, error)
```

The epoch is an integer column, never NULL (default 0), so nothing is parsed and nothing fails closed.
`session_invalidated_at` is still written as PHP writes it, but nothing compares it. A session signed in before a
revocation carries the old epoch and dies at its next request, even within the same second; the acting session
moves to the new epoch and is kept. A login checks its credential (bcrypt, the remember cookie's HMAC) against a
users row read before its `Write`, so a revocation can commit in between; reading the epoch afresh in the `Write`
would then give a session authenticated by the old password or remember token the new epoch. `Store.Login`
therefore stores the epoch of the row that was checked, as PHP's fixed listener does: a login that raced a
revocation succeeds on the old epoch and its session dies at the next request with `auth.failed`, exactly as in
PHP. The rehash on login matches only the hash that was verified (below), so it never overwrites a password
changed meanwhile. A revocation that commits before the row is read is seen by the check itself.
Go never sees a session from before D40 (Laravel's sessions are not imported, section 14), so it has no fallback to
the timestamp rule PHP keeps for those. Tests: `TestRevoke_SameSecondLoginDies`, `TestRevoke_ActingSessionKept`,
`TestRevoke_StaleKeptSessionStaysDead`, `TestLogin_RacingRevokeDiesNextRequest`. The PHP tests of that fallback (`RememberMeStampsAuthCreatedAtTest`,
`SameSecondInvalidationTest`, `SessionEpochInvalidationTest`) are `dropped` rows in `testmap.tsv`, citing D40 and
section 14.

Effects on the user's row and devices, per event. Each column is compared on both targets by a parity case
(`users` row before and after, `sessions` rows, device rows, cookies), including one that presents only a remember
cookie afterwards, one where logout on device A makes device B's remember cookie fail (logout cycles
`remember_token`), and one where the acting device's remember cookie keeps working after a device it logged out
makes a request (`TestAuth_ActingDeviceRememberCookieSurvives`: the kick does not cycle the token). `updated_at`
moves with the login rehash and with every `Revoke`; filling an empty `remember_token` at login does not (Laravel
saves the token with timestamps off), nor does logout's cycle.

| Event | `password` | `remember_token` | `session_epoch`, `session_invalidated_at` | Session rows | Remembered devices | Cookies on the acting device |
|---|---|---|---|---|---|---|
| Logout | unchanged | cycled if not empty | unchanged | current deleted | unchanged | session replaced, remember cleared when the request carried one that parses (`clearUserDataFromStorage`; PHP: one that decrypts), `two_factor_remember` cleared, 302 `/login` |
| Kick by `user-active` | unchanged | unchanged (`logoutCurrentDevice` since PR 59, so the acting device's remember cookie survives a device it logged out) | unchanged | current deleted | unchanged | a new session carrying `auth.failed` on `email` (`EnsureUserActive.php`), `two_factor_remember` cleared, `klog_remember` cleared only when the request sent one that parses (PHP: one that decrypts), 302 `/login` |
| Password change | new hash | cycled | incremented, now | kept (others die by the epoch and see `auth.failed`) | all deleted | session moved to the new epoch, `two_factor_remember` cleared; the remember cookie is not re-issued (`updatePassword` queues none), so it stops matching |
| Log out other devices | rehashed (same password, new salt), so other remember cookies stop matching | unchanged | incremented, now | kept | all but the current device deleted | session moved to the new epoch; remember cookie re-issued (new HMAC) when the request carried a `klog_remember` cookie that parses, valid or not (`logoutOtherDevices` re-queues any recaller that decrypts) |
| Deactivate (admin) | unchanged | cycled | incremented, now | all of the user's deleted | all deleted | n/a |
| `klog user reset-password` | new hash | cycled | incremented, now | kept (others die by the epoch) | all deleted | n/a |

`klog user reset-password` also deletes the user's unaccepted invite, in the same `Write` (D98). Password change and
log out other devices give the acting session a new id (D100, 5.2).

Session rows of other devices are kept on password change and log-out-others so that their next request is kicked
with the `auth.failed` message, as in PHP; only deactivation deletes them (as `User::deactivate()` does on the
database driver).

The remember cookie is checked only where PHP resolves the user, since Laravel reads the recaller cookie only when
something asks the guard for the user: rows with `guest`, `auth` or `user-active` middleware (`Guest`, `Auth`,
`Member` and `Admin` access), and `Public` rows whose PHP template calls `auth()`. On any other row a remember
cookie is never read and logs nobody in. A phase 4 task lists the `Public` rows whose PHP template (layout,
components and view composers included) calls `auth()` and gives them the same check; on `main` today no Blade
view calls `auth()`, `@auth` or `Auth::`, so the list for `manifest` and `offline` is expected to be empty, and
`TestPHPViews_NoneResolvesTheUser` fails if a later Blade edit adds such a call. Where
it applies, the check runs, at most once a request, in the `auth`, `throttle` and `guest` steps (Laravel resolves
the recaller lazily in those middleware, all after `ValidateCsrfToken`), never in the `session` step, so a request
refused by CSRF never reads the cookie. With no signed-in session: parse the id, load the user (a deactivated one
too: the recaller does not check `deactivated_at`, and the `user-active` step then kicks it, as in PHP), reject a
user whose stored `remember_token` is empty before computing anything (`EloquentUserProvider::retrieveByToken`),
recompute the HMAC over id, `remember_token` and password hash, compare in constant time. A match calls `Store.Login` (new id and CSRF
token as `SessionGuard::updateSession`, inside a `Write`, with the row the HMAC was checked against, so
`AuthEpoch` is that row's `session_epoch` as D40's `Login` listener stores it on the recaller path, and an epoch
moved since logs nobody in) and never carries `two_factor_ok`. A mismatch leaves the cookie alone and
sends no `Set-Cookie` for it, as PHP.

### 5.4 Two-factor state machine

Per session: `two_factor_ok`. A user "has 2FA" when `two_factor_method` is set and `two_factor_confirmed_at` is not
null.

| State | `GET /two-factor/challenge` | Member routes |
|---|---|---|
| Not signed in | 302 `/login` | 302 `/login` |
| Signed in, no 2FA | 302 `/` | pass |
| Signed in, 2FA, not passed | Email method: issue a new 6-digit code (replacing the previous), mail it, render; a code that cannot be mailed still renders the page, which says so (D103). Authenticator: render | a valid `two_factor_remember` cookie for this user sets `two_factor_ok` and `last_used_at`; otherwise 302 `/two-factor/challenge`, storing no intended URL (`redirect()->route()`) |
| Passed | 302 `/` | pass |

`POST /two-factor/challenge`, in `TwoFactorChallengeController::verify` order: first the rules of
`TwoFactorChallengeRequest.php` (redirect back with errors); then one attempt is reserved before any code is
checked (`auth.ReserveChallenge`: `store.Attempt` on `two_factor_challenge:<id>`, 5 per 10 minutes, in its own short
`Write`, D18 and D53), and a full window is the error "Too many attempts. Please wait before trying again." on
`code`; then verification (`auth.Verify`, or `auth.SpendRecoveryCode`). `recovery=1`: uppercase ASCII and spend a recovery code (4.4). Otherwise by method: email code
(constant-time HMAC compare, deleted on success) or TOTP (RFC 6238, SHA-1, 6 digits, 30 s, one step each way, no
replay tracking, D13). Failure (already counted by the reservation): "The provided code is invalid." on
`code`. Success: clear the counter, set `two_factor_ok` (no id rotation, 5.2; a late save of the same session cannot clear it, D58), create a device row and cookie when
`remember` is set (`TwoFactorConfigService`: `app_settings.two_factor_remember_days`, else
`KLOG_TWO_FACTOR_REMEMBER_DAYS`), redirect to the intended URL or `/`. Bcrypt compares for recovery codes run
before any `Write` (4.1). An email code is compared up to its first NUL byte, as `Hash::check` of PHP's stored
bcrypt hash reads it; an authenticator user without a secret is a 500, as PHP's `verify(string $secret)` throws on
null. `POST /two-factor/resend` sends only for a user with 2FA enabled whose method is email, and flashes `status`, or,
when the mail fails, goes back with a `code` error instead (D103).
Logout is `Auth` level, so a user stuck at the challenge can leave.

Settings: enable, disable and regenerate check the current password (inline rules in
`TwoFactorSettingsController.php`, included in the validation goldens). Email method: confirmed at once, 8 recovery
codes (`XXXXX-XXXXX`, uppercase, each bcrypt at `KLOG_BCRYPT_COST`, 12 by default, as `Hash::make`) flashed
once. Authenticator: the pending secret (32 base32 characters) goes into the session, setup renders QR and manual
key, confirm checks a code against it, then saves secret, method, `confirmed_at` and codes. `enable` with the
authenticator forgets the pending secret and stores the setup-authorized time; setup and confirm require it to be at
most 10 minutes old, else go back to settings with an error flash (D5). Enable with email and confirm pass the
challenge for the new session (D97). The authenticator is always available (planned difference 1).

### 5.5 Invites

PHP sends the invite mail inside the transaction that writes the rows (`UserInviteService.php` lines 27 to 38 and
65 to 71, the send at line 132), so a mail failure rolls everything back: no stub user ever becomes visible, the
`users` id sequence does not advance, and on resend the old invite survives. Go keeps SMTP out of the single
writer (4.1) and gets the same outcomes: invite writes first and undoes on a failed send, resend sends first and
writes after.

- `auth.Invite`: after validation (`InviteUserRequest.php`), generate the token (64 random alphanumeric characters,
  checked unused), the expiry (now + 2 days) and the stub user's random 40-character password (hashed before the
  `Write`). In one `Write`, create the stub user and the invite, after reading the `sqlite_sequence` values of
  `users` and `user_invites`. The same `Write` first looks for the address, ASCII letters without case (D124),
  so a concurrent invite for it fails before it sends anything, as in PHP, where the loser of two for the very same
  address waits for the write lock and then hits the unique `users.email`; it gets the answer for an address in use
  (D123). Then render and send the mail (the invitee's name comes from the form). On a send
  failure a second `Write` deletes the invite and the stub user only if that invite row still has this token with
  `accepted_at` null and the user is still the unaccepted stub (same password hash); a resend or an accept that ran
  during the send wins, nothing is deleted, and the failure is still logged and shown. When it does delete, it puts
  back the two `sqlite_sequence` values read before, so the next ids are those PHP's rollback leaves (if another row
  took a higher id meanwhile, the values stay: D35). The admin gets PHP's `invite` error ("Could not send the
  invitation. Check the mail configuration and try again.") and the failure is logged at error
  (`InviteHandlesMailFailureTest.php`). While the mail is sending, other requests can see the stub user; PHP holds
  the write lock instead. Both are races between parallel requests (D35): parity asserts the invariants only, one
  user per email and the loser's invite never usable, and `TestInvite_ParallelSameEmail` checks them natively. The
  loser of two invites for one email gets "The email has already been taken.", as when validation finds the user
  (D123, both apps). A crash between the first `Write` and the
  send leaves an invite that was never mailed; resend covers it. The link in the mail is `KLOG_URL` +
  `/invites/{token}`, never the request's host (D50).
- `auth.ResendInvite`: refuse with the PHP messages ("Reactivate the user before resending their invite.", "This
  user was not invited; cannot resend an invite.", "User has already accepted their invite."); generate the new
  token and expiry and send the mail; then in one `Write` re-check those three conditions, delete the old invite
  and insert the new one (`user_invites.user_id` is unique, so the delete comes first). A send failure writes
  nothing and the old link stays valid (`InviteResendKeepsOldOnFailureTest.php`). The admin gets the invite
  failure text above under `invite`, and the send error is logged at error, as PHP since D34.
  `TestInvite_ResendTwiceInARow` resends twice and expects exactly one invite row, holding the second token.
  Both actions send on a context that a browser going away does not cancel and a stopping server does, so a send
  still hung after the grace fails and is undone before the process exits. Once a resend's mail is out, its swap
  runs whatever the context says.
- Accept: the FormRequest order is kept: validation first (redirect back with errors even for a bad token), then
  the token lookup (404 when missing, expired, accepted or the user is deactivated), then the claim UPDATE (4.4),
  name, password, `email_verified_at`, `Store.Login`, flash "Welcome to <app>.", redirect `/`.
- `PurgeExpiredInvites` (04:00): delete expired unaccepted invites, and the stub user when it has no memories,
  trashed ones included (D49).

### 5.6 Passwords

- `auth.hashInput(pw string) []byte` reproduces PHP's bcrypt input: `Hash` cuts it to 72 bytes before
  `GenerateFromPassword` (PHP truncates silently, `x/crypto` refuses longer input), and a NUL byte is an error, a
  500 on the web and exit 1 on the CLI, as Laravel's "Bcrypt hashing not supported.". Checks compare as
  `password_verify` does (D52). `golang.org/x/crypto/bcrypt` verifies `$2y$` hashes as they are; new hashes are
  written with the `$2y$` prefix (D23). Golden `bcrypt.json`: PHP hashes for ASCII, multibyte, empty, 71 to 100
  bytes and NUL cases.
- Cost: `KLOG_BCRYPT_COST`, 10 to 15 in configuration. Tests set cost 4 through a `testkit` option, never through
  configuration.
- A semaphore (size `max(2, GOMAXPROCS/2)`) bounds concurrent bcrypt work, so a login flood cannot starve the
  server. It is never taken inside a `Write` and never held across one (4.1): login reserves its throttle attempt
  in a short `Write`, verifies under the semaphore, then writes the result (clear, rehash computed beforehand,
  an empty `remember_token` filled, session) in another short `Write`. Password changes, invite accept,
  log-out-other-devices and recovery-code generation hash first and write after. A request whose context ends
  (its client went away) while it waits for a slot gives up without running bcrypt, and a recovery-code check stops
  between compares. The login throttle and the challenge limiter answer a key that is already blocked from the read
  pool, without the single writer; only an open key takes the reserving `Write`.

---

## 6. CSRF

Decision: both mechanisms, with the header check landing in PHP first (D33). The per-session token decides;
`http.CrossOriginProtection` runs before it.

- The token is part of the contract: every form has `_token`, the layout has `<meta name="csrf-token">`, and
  `resources/js/lib/http.js` sends `X-CSRF-TOKEN`. The parity suite posts the way a browser does, so the check must
  exist and answer 419 like Laravel's `ValidateCsrfToken`, or the apps differ observably.
- `CrossOriginProtection` (standard library) rejects unsafe requests whose `Sec-Fetch-Site` is not `same-origin` or
  `none`, or whose `Origin` does not match the `Host`, from the headers alone, before any multipart part is read (a
  urlencoded or JSON POST body was already read for the method override, 2.2 step 8, as PHP reads every body first).
  `KLOG_URL`'s origin is added as a trusted origin, normalized as PHP's check builds it
  (`lower(scheme)://lower(host)[:port]` from the parsed URL; an explicit default port such as `:443` makes it match
  nothing, on both sides). A failed `Sec-Fetch-Site` check is forgiven when `Origin` is that trusted origin, as in
  Go's `isRequestExempt`. nginx passes the client's raw `Host` (`$http_host`, not `$host`, which lowercases it and
  drops the port; 2.7). Duplicate `Sec-Fetch-Site` or `Origin` headers (Go reads the first, PHP joins them) cannot
  come from a browser, so the parity suite has no such case. Its deny handler renders the 419 response. Laravel's
  `ValidateCsrfToken` checks only the token, so this step waits for D33, which makes PHP's CSRF middleware run the
  same header check with the same 419. If D33 is declined, Go copies PHP: no `crossOrigin` step, and the token
  decides alone once the body is parsed.
- The token alone would need the body before deciding, which for multipart means reading upload bytes; the header
  check alone would let requests without `Sec-Fetch-Site` and `Origin` through and make the `_token` fields
  decoration that no test could tell from a real check.
- Order of the request checks, so the outcomes equal PHP's (2.2): path encoding (400), maintenance (503), body
  size from `Content-Length` (413), routing with the method override (404, 405), session, `CrossOriginProtection`
  (headers only), body parse, CSRF token. `_method=GET` is ignored (D22), so a POST never skips this check.
- Token: 40 alphanumeric characters per session, replaced on login, logout and kick (5.2); accepted from the
  input's `_token` (a JSON body's too, 2.4; a multipart body's last `_token` text part, never a file part, 2.5) or
  `X-CSRF-TOKEN` only, compared with `subtle.ConstantTimeCompare`.
  The input includes the query string (2.4), so a `_token` in the query string counts when the body has none, as
  Laravel's `input('_token')`.
  No `XSRF-TOKEN` cookie and no `X-XSRF-TOKEN` header: Laravel sets the one and accepts the other, nothing in the
  app uses either after PR 50, and D33 turns both off in PHP. If D33 is declined, Go copies both. `SameSite=Lax`
  is a third layer.
- Safe methods never change domain state: `TestMatrix_GETHasNoSideEffects` snapshots the domain tables around every
  GET row. Its two exceptions, each as in PHP and named in the test: `GET /two-factor/challenge` issuing and
  mailing a code (D16), and a valid `two_factor_remember` cookie updating its device's `last_used_at` (5.4). The
  kick changes no domain row (5.3).

---

## 7. Configuration

Read once by `config.Load(environ []string, envFile string) (*Config, error)`, validated as a whole (all errors
reported together), passed down as plain structs. Sources: the process environment, and the file named by the
global flag `klog --env-file=PATH` (no automatic loading). The file format is `KEY=VALUE` lines, `#` comments,
optional double quotes, no interpolation; it must not be readable by group or others. The process environment wins
over the file. An unknown `KLOG_*` name in either source refuses to start; the environment's other names are
ignored, but the file is Klog's own, so any other name in it (a pasted Laravel `.env`) refuses to start too. `klog config check` prints the effective
values with secrets redacted and the nginx size from 2.7. No `.env` library.

| Name | Laravel name | Default | Validation |
|---|---|---|---|
| `KLOG_URL` | `APP_URL` | required | Absolute `http` or `https` URL without path or query. Decides the trusted origin and mailed links, never cookie `Secure` |
| `KLOG_APP_NAME` | `APP_NAME` | `Klog` | 1 to 60 characters, no control characters |
| `KLOG_LISTEN` | (php-fpm socket) | `127.0.0.1:8080` | host:port; warning when not loopback |
| `KLOG_DATA_DIR` | `storage/`, `DB_DATABASE` | required | Existing directory owned by the process user, not writable by group or others |
| `KLOG_SECRET` (secret) | `APP_KEY` | required | Base64 of exactly 32 bytes |
| `KLOG_PREVIOUS_SECRETS` (secret) | `APP_PREVIOUS_KEYS` | empty | Comma list, same format; opened but never used to seal |
| `KLOG_TRUSTED_PROXIES` | `DEMO_TRUSTED_PROXIES` (and FPM's `REMOTE_ADDR`) | `127.0.0.1/32,::1/128` | CIDR list; `*`, `0.0.0.0/0`, `::/0` refuse to start |
| `KLOG_SESSION_LIFETIME` | `SESSION_LIFETIME` | `120` (minutes) | 5 to 525600 |
| `KLOG_SESSION_SECURE_COOKIE` | `SESSION_SECURE_COOKIE` | unset | Three states, as PHP's `session.secure`: true, every cookie the app sets is `Secure`; false, none is; unset (PHP's default), a cookie is `Secure` exactly when the request is HTTPS, as Symfony's `Response::prepare` marks cookies whose `secure` is null (`setSecureDefault`). Applies to the session, remember and `two_factor_remember` cookies. The importer reports PHP's value to carry over (section 14) |
| `KLOG_BCRYPT_COST` | `BCRYPT_ROUNDS` | `12` | 10 to 15 |
| `KLOG_LOG_LEVEL` | `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `KLOG_MAIL_TRANSPORT` | `MAIL_MAILER` | `smtp` | `smtp` or `log` (log writes each whole message, 9.8) |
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
| `KLOG_UPLOAD_MAX_FILE_SIZE` | `UPLOAD_MAX_FILE_SIZE` (in MB there) | unset: `app` uses `demo.Policy.MaxUploadSize(524288000)`, so `524288000`, or `26214400` when `KLOG_DEMO`; `config` keeps a value only when the variable is set, and a set value wins in demo too, as PHP | Bytes, 1048576 to 5368709120. PHP's value is in MB: multiply it by 1048576. The validation error says so |
| `KLOG_UPLOAD_SESSION_TTL` | `UPLOAD_SESSION_TTL` | `24` (hours) | 1 to 720 |
| `KLOG_MAX_REQUEST_SIZE` | PHP `post_max_size` (64M on production, read 2026-12-15) | `67108864` (bytes) | 1048576 to 2147483648 |
| `KLOG_UPLOAD_PART_MAX_SIZE` | PHP `upload_max_filesize` (64M on production) | `67108864` | bytes, at most `KLOG_MAX_REQUEST_SIZE` |
| `KLOG_SPOOL_DISK_BUDGET` | none (PHP's FPM pool bounds spooling instead, 2.5) | `1073741824` (bytes) | at least `KLOG_MAX_REQUEST_SIZE` |
| `KLOG_BODY_MEMORY_BUDGET` | none (PHP's FPM pool bounds memory instead, 2.5) | `268435456` (bytes) | at least `KLOG_MAX_REQUEST_SIZE` |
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
| `chromium_check` | `InstallScreenshotsJob`, `UninstallScreenshotsJob` (planned difference 2) | 2, 120 s (the second only after a kill) | Status cleared |

- `store.EnqueueJob(ctx, tx, kind, payload, maxAttempts, now)` takes the caller's transaction, so a media row and
  its job commit together. It lives in `store` (not `jobs`) because `memories` enqueues inside its own `Write` and
  `jobs` imports `store`; after the commit the caller wakes the worker (`web.Deps.JobsWake`, `App.WakeJobs`), which
  otherwise polls every second.
- One worker goroutine. Claim in a `Write`: oldest `queued` row with `run_after <= now` becomes `running`,
  `attempts + 1`. Run with the kind's deadline. Then `done`, or `queued` again immediately (Laravel's database queue
  retries without backoff), or `failed` plus the kind's failure hook. A panic is recovered and counts as a failure.
- No job is claimed in maintenance mode (8.4), as `queue:work` claims none. `Worker.Pause` (the demo reset) stops
  claims, cancels the running job, which goes back to `queued` with its attempt refunded, and waits until that is
  written; `Resume` ends it.
- An outcome the database is too busy to take (`klog search reindex` can hold the write lock past the 5 s of one
  try) is written again, after 1 s, then doubling to 30 s, so the job is not left `running`. A stop makes one last
  try.
- The screenshot status keeps PHP's key, shape and lifetime. PHP keeps it in the cache, never in `app_settings`
  (`ScreenshotFeatureService.php` lines 12, 69, 122 to 130; the project CLAUDE.md lists it under `AppSetting`,
  which is wrong): Go stores `kv["screenshots.install.status"]` = JSON `{state, message, action,
  state_changed_at}` with a one-hour expiry, written on every state change (`markStatus`). A missing or expired
  row reads as `{"state":"idle","message":null,"action":null}`. "stuck" is derived as PHP does (queued over 300 s,
  running over 900 s), logged once per `state_changed_at` through a second `kv` row with the same one-hour expiry.
  Reserving the slot (`tryReserve`) is one `Write` that reads the row and writes `queued` unless a non-stuck
  `queued` or `running` state is there.
- The outcome of the last Chromium check is separate and persistent: `kv["screenshots.chromium_check"]` = JSON `{ok,
  checked_at, path, version, message}`, no expiry. When `serve` starts with no such record, screenshots enabled and
  not in demo mode (a fresh import, where Laravel's cached status is not copied), it enqueues a `chromium_check`
  itself, so the 02:00 task runs on an imported install without a manual step
  (`TestServe_FirstStartChecksChromium`). It does so only when a live web clipping exists: a fresh install has
  nothing to screenshot, and PHP checks nothing there either.
- The check job's payload is `{"auto_enable":bool}`. With `auto_enable` and screenshots switched off again it
  clears the status and does nothing (`InstallScreenshotsJob`). A browser that is missing or broken is the job's
  answer, not its failure: status `failed` with the reason, a warning (no error mail), and the job done. A check
  cut off by a shutdown records nothing and the job is queued again. One that never got the heavy-program gate
  records nothing either: the status is `failed` with the reason, which asks to run the check again (the next
  `serve` start runs it by itself only when no check was ever recorded). A server
  killed during the check runs it once more, and clears the status after a second kill, so the settings page is
  never left saying it runs. Success reads "Chromium works.", and a job
  not picked up in 300 s reads as stuck: "The check hasn't finished. Klog may still be busy, for example converting media. Reload this page in a few minutes, and if nothing changes, restart klog serve." (PHP's text names its queue worker. Go's worker
  runs inside the server that shows the text, so the likely cause is a long job ahead of the check, such as a video
  conversion). A `klog screenshots check` that passes clears the status, unless a check job is queued or running,
  so the settings page does not show an old failure beside "Chromium ready". `GET /settings/screenshots/status` answers `{"status": {...}, "installed":
  bool, "enabled": bool}` as PHP, where `installed` now means "that record says ok" (planned difference 2) and
  `enabled` follows `ScreenshotFeatureService::isEnabled`: a missing `screenshots_enabled` row means enabled.
- Crash: `serve` first takes an exclusive `flock` on `data/klog.lock` (refusing while a server or an import holds
  it), and only then treats `running` rows as stale: requeued if attempts remain, else failed with the hook. A
  conversion works only inside `data/tmp/<pid>/convert/<job id>/` (9.5), which the startup sweep removes once its
  owner is gone (9.2).

### 8.2 Scheduler

A 5-field cron parser (package `cron`: numbers, `*`, ranges, lists, steps after `*` or a range, the `@` aliases;
D133; held to PHP's library by `cron.json`, fuzzed) and one goroutine that wakes at each minute boundary of the app
clock and queues the due tasks for one runner, so they run one after another, never two at once, and a slow one
does not make a later minute pass unseen. A task still queued or running at its next time is skipped with an error;
each run has a one-hour deadline, a `recover` and, on failure, one error line. A missed minute is not replayed,
and the minute under way at the start is not run. A clock set back reruns no minute (PHP's every-minute cron line would run
them again), so nothing runs until the clock passes the last minute run; set back three hours or more, it is taken as
a corrected clock, and the schedule goes on from its new time. In maintenance mode a due task is dropped, as `schedule:run`
does. Times are UTC. The parity harness builds with the `klogparity` tag, which starts no scheduler: its cases
write the times of the rows they read, and PHP under test runs no schedule.

| When | Task | Condition | PHP source |
|---|---|---|---|
| 01:00 | Fetch clipping content, limit 10 | not demo | `routes/console.php`, `FetchClippingContent.php` |
| 02:00 | Capture screenshots, limit 10 | not demo, enabled (a missing `screenshots_enabled` row means enabled), last Chromium check ok | `routes/console.php`, `ScreenshotClippings.php` |
| 03:00 | Upload cleanup: incomplete sessions created more than the TTL ago lose chunks and row; completed sessions older than 7 days lose their row and their assembled file unless a `media` row (soft-deleted ones included) has that path, as the fixed PHP (D9; sessions attached before D9 deployed keep their files); every expired session also loses its chunk folder. Go skips, for the next run, a session whose mutex stays held or that is being assembled (9.3) | always | `UploadCleanupService.php` |
| 03:30 | Prune expired remembered devices | always | `TwoFactorService::pruneExpiredRememberedDevices` |
| 04:00 | Purge expired invites | always | `UserInviteService::purgeExpired` |
| 04:30 | Housekeeping: expired sessions, expired `kv` rows, `done`/`failed` jobs older than 7 days, and the orphan sweep of `data/tmp` (9.2: only folders whose owner is gone, such as Chromium profiles left by a crash) | always | Laravel's session lottery and cache expiry |
| `KLOG_DEMO_RESET_CRON` | Demo reset | demo only | `DemoReset.php` |

Heavy programs never overlap: `proc`'s gate is an exclusive `flock` on `data/heavy.lock` (non-blocking attempts
every 250 ms until the context ends), taken by ffmpeg (worker), Chromium (scheduler, check job) and the CLI commands
that run them beside a live server (`klog clippings screenshot`, `klog screenshots check`). A lock file rather than
an in-process semaphore, so those CLI runs share it. Database writes are serialized by the single writer anyway.

### 8.3 Shutdown

`http.Server.Shutdown` returns when its context expires even though handlers are still running, and it cancels no
request context; `Server.Close` does not wait for handlers either. Long handlers are normal here (media streams,
64 MiB uploads, no write timeout). So `serve` builds the server with a `BaseContext` derived from a cancellable
root context, and `web.Server` counts in-flight requests in a `sync.WaitGroup` (2.2). On SIGTERM, SIGINT or
SIGHUP (unless it is ignored, as under `nohup`)
(`signal.NotifyContext`), in this order:

1. Call the `stop` function `NotifyContext` returned, so a second signal kills the process at once.
2. `http.Server.Shutdown` with a 20 s deadline (no new connections, so no new jobs). If it times out: `Close` (drops
   the connections), cancel the base context (handlers see `r.Context()` done), and wait on the in-flight group
   for up to 5 s more.
3. Cancel the scheduler and the worker together and wait up to 5 s for both: a running child process group is
   killed; the running job goes back to `queued` without spending its attempt, written with
   `context.WithoutCancel` plus a 5 s timeout (a cancelled context would make `BeginTx` fail at once); a running
   task stops at its next context check, and what it then returns is not logged as an error.
4. Send the queued error mail for up to 15 s, then drop the rest with a warning (section 10).
5. If the in-flight group is empty and the worker and the scheduler have ended: `PRAGMA wal_checkpoint(TRUNCATE)`. Then close the database (`sql.DB.Close`
   waits for queries already running). With handlers still running, the checkpoint is skipped and a warning
   logged; the `-wal` file stays and SQLite recovers it at the next open.
6. Release `data/klog.lock`.

`TestServe_ShutdownWithLongRequest` keeps a media stream open across SIGTERM and asserts the sequence: the
request is cut after the deadlines, the job is requeued with its attempt refunded, and the database closes without
a panic. The fixed deadlines add up to about 56 s: HTTP 25, the worker and scheduler 5, the removals 5, the mail 16
and the checkpoint's busy wait 5. The Forge daemon must therefore wait longer before SIGKILL than supervisor's default `stopwaitsecs` (10 s):
`go/deploy/` documents the daemon entry with `stopwaitsecs=60`.
Children run in their own process groups, which supervisor's `stopasgroup` and `killasgroup` do not reach; after a
SIGKILL the startup scan of 9.7 removes them.

### 8.4 Maintenance mode

A marker file `data/maintenance`, checked on every request (one `stat`), as Laravel's `FileBasedMaintenanceMode`
checks `storage/framework/down`. It survives a crash. While present, every request
except `/assets/...`, the public files and `/up` answers 503 with `Retry-After: 5` (`down --retry=5`), unmatched
paths included. `klog maintenance on|off` sets it. The demo reset sets it and removes it only on success (D24, section 15).

### 8.5 Memory

The daemon command sets `GOMEMLIMIT=400MiB` through `/usr/bin/env` (Forge's daemon form has no environment field;
`env` execs, so signals reach `klog`, which `smoke.sh` relies on in CI). It is not a `KLOG_*` setting and not in the
env file. Measured in phase 11c (the table is in `go/deploy/README.md`): ordinary use stays under 60 MiB, so the
limit only acts on oversized bodies, where it takes the peak from 1.5 GiB to under 0.9 GiB. It does not count
SQLite's memory: the driver maps each connection's memory outside the Go heap, up to 256 MiB, and keeps it while
the connection lives. No hard limit (`MemoryMax`, a `systemd-run` wrapper): converters and Chromium would be counted
with the server, and the worst case (klog 0.9 GB, one converter or browser 1 GB, the rest of the system) fits the
server's 2 GB and 1 GB of swap. PHP bounds one request with `memory_limit`; Go has no such bound per request, and
`KLOG_BODY_MEMORY_BUDGET` (2.5) is what keeps oversized bodies from adding up.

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
func (a *App) Serve(ctx context.Context, o ServeOptions) error          // sweep, requeue, worker and removals, then HTTP

type ServeOptions struct {
    Listener                  net.Listener // bound by the caller, so a taken port fails before the data folder changes
    Handler                   Handler
    Ready                     func()       // called once the start steps are done, before HTTP accepts
    Grace, Cut                time.Duration // 20 s, 5 s (8.3 step 2)
    WorkerStop, RemovalsDrain time.Duration // 5 s, 5 s (8.3 step 3)
}
type Handler interface { // *web.Server
    http.Handler
    HTTPServer(addr string) *http.Server // the net/http server with the web layer's limits (2.5)
    Shutdown(ctx context.Context) error  // waits for the requests ServeHTTP started
}
```

`app` never imports `web` (the package table): `cli serve` builds the app (with `Options.Lock` and `Options.Tmp`),
binds the listener, starts the converter (`App.StartMedia`, which logs the engine report and registers the
`optimize_media` handler), then builds `web.New(web.Deps{...})` from the app's fields (`Media`, `Removals`,
`Uploads`, `SpoolDir()`, `JobsWake: a.WakeJobs`) and passes that handler to `Serve`, which owns the timeouts and
the shutdown order and closes the app on every return. `Handler` is declared in `app` because `Serve` needs
`web.Server.Shutdown` (the in-flight wait of 8.3 step 2). `web.New` takes a `Deps` struct rather than `*app.App`
so `web` imports no `app` and `testkit` can build a server from parts.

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
    Dir       string        // absolute, inside the owner's data/tmp/<pid>/ (9.2)
    Timeout   time.Duration
    MaxStdout int64         // bytes kept from the start; the rest is discarded and reported
    MaxStderr int64         // bytes kept from the end (the tail holds the error)
    Heavy     bool          // takes the heavy-program gate, flock on data/heavy.lock (ffmpeg, libheif, Chromium)
    FSize     int64         // > 0: run as `prlimit --fsize=FSize -- Path Args...` (Linux; the output size cap, 9.5)
}
type Result struct {
    ExitCode       int
    Signal         syscall.Signal // non-zero when a signal ended the child (SIGXFSZ: the output size cap, 9.5)
    Stdout, Stderr []byte
    Truncated      bool
}
type Runner interface{ Run(ctx context.Context, c Cmd) (Result, error) }
func (e *Exec) StartPiped(ctx context.Context, c Cmd) (*Piped, error) // Chromium only: fd 3 and 4 pipes, Kill, Wait
func KillUsing(dir string, programs ...string) (int, error)            // Linux: klog's leftover programs (9.7)

package netguard
type Resolver interface {
    LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

package clippings
type Browser interface {
    Path() (string, error)                                   // the program that would run
    Version(ctx context.Context, dir string) (string, error) // what it calls itself
    Screenshot(ctx context.Context, s Shot) error            // one PNG, written to s.Out
}
```

A command has no environment field: the caller never chooses it. `proc.Exec{Prlimit, Heavy, Path}` builds it
from scratch, exactly `PATH=<Exec.Path>` (default `/usr/local/bin:/usr/bin:/bin`), `HOME=Dir`, `LANG=C.UTF-8` and
`TMPDIR=Dir` (with `Cmd.ShortTemp`, a folder of its own directly under `/tmp`, removed with the program: Chromium
makes a Unix socket in `TMPDIR`, whose path the system limits to about 100 bytes), and refuses before starting anything a relative `Path` or `Dir`, a `Timeout` of 0, a relative
`Prlimit`, and a `Heavy` command without a gate. On Linux it also sets `Pdeathsig: SIGKILL` (with the OS thread
locked from start to wait), so a server killed with SIGKILL takes its converter with it.

How `proc.Exec` runs a child (`os/exec` facts that matter here): stdin is the null device; `SysProcAttr.Setpgid`
puts the child in its own process group; `Cmd.Cancel` kills the whole group (`syscall.Kill(-pid, SIGKILL)`), since
the default cancel kills only the leader; `Cmd.WaitDelay` is 5 s, because `Wait` otherwise also waits for the
output-copy goroutines and Chromium's helpers inherit stderr; every child's work directory is under its owner's
`data/tmp/<pid>/` (9.2), so its command line names that path, which the leftover-process scan of 9.7 relies on.

Every other seam is a value: the clock (`Deps.Now`, read once per request into `rq.Now`), the random source
(`secret.Token(r io.Reader, n int)`, `secret.Digits`, `secret.UUID`), and the data folder (`DataDir`, opened once
as one `*os.Root`, 9.2). `archtest` forbids `time.Now`, `crypto/rand` and `math/rand` outside `app` and `testkit`,
`os/exec` outside `proc`, and path-based `os` file functions (`Open`, `Create`, `OpenFile`, `Remove`,
`RemoveAll`, `Rename`, `WriteFile`, `MkdirAll`) in `web`, `memories`, `media`, `clippings`, `jobs`, `auth`,
`session` and `mail`. `http.DefaultClient`, `http.Get` and `net.Dial` are forbidden everywhere except `netguard`
and `mail`. `app.New` builds the one `netguard.Client` (`App.Net`) from `app.Options.Resolver` and `Options.Dial`,
both nil in production.

`testkit` supplies: a settable clock (`Set`, `Advance`), a seeded deterministic reader, a recording mail sender (and
one that fails on demand), a scripted runner (expected command, canned result, recorded calls), a fake internet
(a resolver and dialer in front of an in-process server), and
a browser fake returning fixed PNG bytes. The parity suite uses the real implementations with the PHP target's
SMTP sink.

### 9.2 Data folder

```
data/
  klog.sqlite (+ -wal, -shm while running)
  klog.lock               flock held by `serve` for its lifetime and by `import-laravel` for the whole import
  heavy.lock              flock taken around each ffmpeg, libheif or Chromium run, by the server and by CLI commands
  locks/file-removals     flock held shared by every removal under media/ and chunks/, exclusively by backup --media (4.6)
  locks/screenshots       flock held by a screenshot run, so that two never work on the same clipping (9.7)
  maintenance             present = maintenance mode
  media/                  mirrors Laravel's storage/app/private/: media.path values are unchanged
    uploads/YYYY/MM/<uuid>.<ext>
    ...                   (screenshot paths as PHP writes them)
  chunks/<upload id>/<index>.part
  tmp/<pid>/              one folder per process (server or CLI run), holding owner.lock and its work:
                          http/<request id>/, convert/<job id>/, chromium/<capture id>/{browser/, screenshot.png}, import/
```

Each process that works under `tmp/` (the server: request spools and conversions; a CLI command once it spawns a
program) builds its app with `app.Options.Tmp`, works only in its own `tmp/<pid>/` and holds an exclusive `flock`
on its `owner.lock` for its lifetime; a path written `data/tmp/http/...` elsewhere in this document means that
process's `data/tmp/<pid>/http/...`. Other CLI commands take no folder: a flock belongs to the open file, so a
second app on the same data folder in one process would find the folder locked. The lock file is created under a
temporary name with `O_EXCL`, locked, then renamed to `owner.lock`, so no sweep finds one that exists but is not
yet locked. A process that finds a folder left under its own pid (pid reuse) takes its lock and empties it first.
The orphan sweep (at `serve` start, `App.SweepTmp`, and in the 04:30 housekeeping) handles only folders whose
`owner.lock` it can take without waiting, or that have none and were last modified over a minute ago (a starting
process makes its folder and lock within milliseconds), so their owner is gone: while holding that lock it runs the
leftover-process scan of 9.7 on that folder (phase 8), then removes it. Phase 3's `tmp/http/` (not a pid) goes
too. A CLI run beside a live server (8.2) is never touched, since its own lock is held. `App.Close` removes the
app's own folder; `App.CloseRunning` (a stop with a request or the worker still running) leaves it, lock released,
for the next start's sweep, since a request may still be spooling into it.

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
| Chunk | `POST /uploads/{id}/chunk` multipart `chunk` (file `chunk.bin`) + `chunk_index`, header `X-CSRF-TOKEN` | In PHP's order (the FormRequest runs before the controller body, `UploadController::chunk`): owner check (403 with the FormRequest message); rules of `StoreChunkRequest.php` (`chunk` max = chunk size in KiB, `chunk_index` 0 to total-1; 422); then 409 `{"error":"Upload already complete."}` when `received_chunks` equals `total_chunks` (`UploadSession::isComplete`, not `completed_at`); then, under a per-session mutex (an in-process map keyed by session id; only the server writes chunks) held through storing the part and recording its index, the row read again as the fixed PHP does (complete: the 409 above; gone: the 404 naming no id), and D6: the bytes of the other stored parts (every index but this one) plus this chunk above `total_size` is 422 on `chunk`, so a retry is idempotent and parallel chunks are checked one after another (`TestUploads_RetriedChunkNotDoubleCounted`, `TestUploads_ParallelChunksBoundedByTotal`). Store `<index>.part` under `chunks/` (replacing a retried index). One short `Write` records the index once and, when that completes the set, marks the session as being assembled (a `kv` row keyed by its id, 10 minutes) so only that request assembles; overlapping requests for one session lose no index (D37, 4.4). Assembly runs outside any `Write` (4.1), as `UploadController::assembleFile`: concatenate in index order into the temporary `media/uploads/YYYY/MM/<uuid>.part`, compare the size with `total_size`, sniff the file and resolve its type (below), rename it to `<uuid>.<extension of the resolved type>`; a second `Write` sets `mime_type` (the resolved type), `path` and `completed_at`, and only then is the chunk folder deleted, as in PHP (D146): while the row records the indices their parts stay, for a retry and for a backup's snapshot (4.6). Answer as `UploadController::chunk`: `{received, total, complete, upload_id}`, `complete` being `isComplete` |
| Assembly fails (disk, database, wrong size) | | As PHP (D146): remove the file being built, keep the chunks, take back the completing chunk's index and the assembling marker, 500 (logged at error; a size mismatch is mailed without its sizes, D140). The script's retry of that chunk assembles again. Parts that come to less than the declared size are the exception: the set stays recorded and a resend is the 409. Test: after each failure the row records one chunk less and the retry completes the upload; a short set is assembled once |
| Assembly with unsupported contents | | As PHP (`UploadController.php` lines 244 to 253): delete the assembled file and the `upload_sessions` row, then the chunk folder, answer 422 on `chunk` with "The file must be a supported image, video, or audio format.". A later chunk for that id is 404 (no row). Test: both answers, and no file left |
| Cancel | `DELETE /uploads/{id}` | Owner check. Under the session's mutex, as the fixed PHP (D9): delete the row first, and when no row was deleted (an attach claimed it) answer the 404 naming no id; otherwise delete the chunk folder and the assembled file if any, unless a `media` row (soft-deleted ones included) has that path. 204 |
| Attach | `uploads[]` hidden inputs on `POST /memories` | Per id, inside the memory transaction: row with that id, owner and `completed_at` not null, else 404 for the whole request (nothing written). Create the `media` row (filename = basename without extension, path, type from the MIME table, order), enqueue `optimize_media` when the MIME type needs conversion, then delete the `upload_sessions` row in the same `Write` (D9), so the same id again, in this request or a later one, is a 404 for the whole request, and a cancel or the cleanup finds no row |
| Cleanup 03:00 | | Section 8.2 |

The per-session mutex is the keyed mutex of `media.Uploads`, one value per process (`App.Uploads`, which the cleanup
shares). A chunk or a cancel waits for it at most 10 s (`LockWait`, PHP's `LOCK_WAIT_SECONDS`), then fails with a
500. Both ignore the request's end, as PHP-FPM finishes a request whose client left: the upload script aborts a chunk
when a file is removed mid-upload, and that must neither log an error nor leave a part stored but not recorded. The
script sends the cancel only for a finished upload, so an aborted one's session and chunks wait for the cleanup (as
with PHP). As in PHP, a chunk folder init cannot make, or a file a cancel cannot remove, is logged at warning
and the answer is still 201 or 204 (the chunk route makes the folder again). One difference: a row deleted while
its assembly ran outside the mutex makes Go remove the assembled file and answer the 404 naming no id, where PHP
leaves the file in `uploads/Y/m` with no row naming it (no HTTP answer shows it).

The cleanup is `Uploads.Cleanup(ctx, ttl)`, walking both expired kinds in id order as `eachById` does. Each session
is handled under its mutex: one `Write` deletes the row only while it is still expired (`DELETE ... RETURNING path`)
and checks the `media` rows (soft-deleted ones included) in the same transaction, and the chunk folder and the
unused assembled file go after the commit, through `Removals`. The single writer orders that `Write` with an
attach's, so the cleanup never removes a file an attach just claimed (`TestCleanup_RacingAttachNeverRemovesALiveFile`),
where PHP checks and deletes in separate steps. Go-only, so an upload in flight is never cut: a session whose mutex
stays held for the whole 10 s wait, or whose completing chunk still holds the assembling marker (assembly runs after
the mutex), is left for the next run with a warning. A row whose id is not a UUID (only an import could hold one)
loses its row and no folder, and a path that leaves `media/` is refused by `Removals` and logged.

The no-JS path (`media[]` files in the memory form) streams to `data/tmp/<pid>/http/`, then moves each file into
`uploads/YYYY/MM/` inside the same request (a `Rename` on the data root, before the memory `Write`; a failed
`Write` removes the moved files), using the same `media.Store` function as assembly. Allowed MIME types and
extensions come from `MimeType.php`. Both paths take the type the contents show, through one port of
`MimeType::resolve(detected, claimed)` (as `UploadController.php` line 244 and `MediaStorageService.php` line
125): the sniffed type decides, except that a sniffed `video/webm` or `video/mp4` becomes the client's claimed
`audio/webm` or `audio/mp4`; contents of no supported type resolve to nothing. The type declared at init only
picks the upload's route. The file name's extension differs as in PHP: assembly uses the resolved type's
`extension()`, the no-JS path Symfony's `guessExtension()` of the sniffed type (else the client's extension), so
an audio MP4 is `.m4a` from one and `.mp4` from the other. Golden `mimetypes.json` covers both paths.
`media.Sniff(r io.ReaderAt, size int64)` takes the spooled file and its size, never a head of it: an ID3 tag sends
libmagic's test to the bytes after the tag, which can lie megabytes in. An empty file sniffs as
`application/x-empty` (not `inode/x-empty`). `media.ErrIndirectLimit` and any read error from `Sniff` are a 500.
`Sniff` copies finfo's refusals of genuine media where a stronger rule of another format matches first, except
the rarest (D68).

A failed memory submit re-renders the form with `title`, `memory_date`, `content`, `tags`, `new_tags`,
`children` and `new_children` restored from old input, and, for the scripts to rebuild, the clipping addresses and
the finished uploads of the old `uploads[]` ids (D147). A file sent without JavaScript (`media[]`) is not
restored.

### 9.4 Media serving

`GET /media/{filename}`: `media` row by `filename` (soft-deleted rows are 404; there is no format filter on the
parameter, as PHP), open `path` through the media root (missing file is 404), then the file handler with:
`Content-Type` from the MIME table or `application/octet-stream`; `Content-Disposition: inline;
filename="<original_filename with \ and " backslash-escaped, CR, LF and NUL as spaces (D76), other bytes raw>"` (PHP
`addcslashes`, no RFC 5987 form); `Cache-Control: private` (D2); `Last-Modified` from the file. Any signed-in
member may read any media, as PHP.

The file handler is a small port of Symfony's `BinaryFileResponse::prepare` (what `response()->file()` returns),
not `http.ServeContent`, which answers 304, multipart ranges and ranges on HEAD where PHP does not. It sends
`Content-Length` and `Accept-Ranges: bytes`, and:

- Never 304: PHP registers no middleware that compares `If-Modified-Since`, so it gets the full 200.
- `Range` is read only on GET, only when `If-Range` is absent or equals the `Last-Modified` value, and only in the
  single-range forms `bytes=a-b`, `bytes=a-` and `bytes=-n` (case-insensitive). Symfony's arithmetic: a missing
  end is the last byte; a suffix `-n` is the last `n` bytes (all of them when `n` is longer); then if an explicit
  end is before the start, the full 200; otherwise the end is cut to the last byte, and a start now after it is 416
  with `Content-Range: bytes */<size>` and `Content-Length: 0`, else 206 with
  `Content-Range: bytes <start>-<end>/<size>`. So 416 only comes when the start is at or beyond the file size,
  `bytes=-0` included. An empty file ignores `Range`: the full 200.
- Lists, other units and anything malformed are the full 200. HEAD sends the GET headers, no body, never a 206.
- The body goes out with `io.Copy` from an `io.LimitReader` over the `*os.File`, so the writer wrappers' `ReadFrom`
  (5.2) reaches sendfile (`TestMediaShow_SendfileReached`).

The assets route uses the same handler (3.5). Golden `media_headers.json` pins every header and status for ASCII,
quotes, backslashes and non-ASCII names, each range case above, HEAD with `Range`, `If-Range`, and
`If-Modified-Since` (still 200 with the body).

### 9.5 Conversion (ffmpeg)

`media` holds a thin runner, nothing more:

```go
type Converter struct {
    Tools                // ffmpeg, ffprobe, heif-dec (or heif-convert), heif-info, prlimit: absolute, "" = missing
    Run     proc.Runner
    Limits  ConvertLimits // from KLOG_IMAGE_*, KLOG_VIDEO_*
    Root    *os.Root      // the data folder; DataDir is its absolute path
    DataDir string
    Engine  Engine        // libheif, ffmpeg or none, picked by NewConverter
    AVIF, Zscale, HeifDecLegacy bool
}
func NewConverter(ctx context.Context, cfg ConverterConfig) (*Converter, EngineReport, error)
// in is data-root-relative under media/, out under tmp/; out is written 0600.
func (c *Converter) Image(ctx context.Context, in, out string) (ImageResult, error)            // HEIC, HEIF, AVIF to JPEG
func (c *Converter) Video(ctx context.Context, in, out, mime string) (VideoResult, error)      // MOV, WebM to H.264 MP4
```

The results carry what the job writes to the row (JPEG size and dimensions; video width, height and duration)
and, for a video, the codecs of audio tracks FFmpeg cannot decode, which PHP logs as a warning before encoding
(set even when the encode then fails). A missing program, no working engine and no AVIF decoder are errors
wrapping `media.ErrToolMissing`, with the `last_error` text as their message. Images: libheif (or FFmpeg 8.1+)
decodes the primary picture to PNG, FFmpeg resizes it, and Go writes the JPEG with `image/jpeg` at
`KLOG_IMAGE_QUALITY` (libjpeg's quantization tables at the same quality, so ImageMagick's), dropping alpha
without blending as ImageMagick does.

- Arguments, the forced demuxer, the protocol whitelist, size and dimension checks and the decision rules belong to
  the ffmpeg-media spike and start from its `media/` package, with its defaults changed to PHP's output (plan,
  "Spike results"). The engine is picked at startup by decoding a bundled HEIC: libheif plus FFmpeg, or FFmpeg
  alone from 8.1; neither works means images fail as when ffmpeg is missing. This document fixes only the frame.
  The one layout: ffmpeg reads the original where it is (`media/<path>`) and writes into
  `tmp/<pid>/convert/<job id>/`, the job's only work folder; the output is then renamed on the data root to PHP's
  new path (same folder as the original, `<filename>.jpg` for images, `<filename>.mp4` for videos,
  `MediaOptimizationService.php` lines 122 to 123 and 200 to 201); one `Write` updates the `media` row as PHP does
  (images: `path`, `mime_type`, `size`, `processing_status = complete`; videos: the same plus `metadata` with
  width, height and duration; `filename` never changes); the original is removed after commit when its path
  differs. A test asserts that `filename` is unchanged and that an
  image conversion leaves `metadata` as it was.
- The job (`media.Optimizer`, registered by `app.StartMedia` before `serve` recovers jobs) is `OptimizeMedia`:
  a missing or complete row ends it (a `failed` one is tried again), else the row goes to `processing` in its own
  `Write` before the conversion, and a failure logs PHP's `Media optimization failed for Media #N` (error, path,
  mime_type) as a warning and is retried while attempts remain; an attempt the shutdown stopped logs nothing and is queued again.
  The failure hook sets `failed` on the live row only, as `Media::find` does. The conversion never runs inside a
  `Write`. The converted file is fsynced, renamed into place and its folder synced before the `Write` that records
  it, which ignores the job's cancellation (30 s bound, though `serve` waits only `WorkerStop`, 5 s, before it
  closes the database), so a stop at the end of a long conversion keeps the result. It updates by id, trashed rows
  included, as PHP's `save()` does; when the row was deleted for good meanwhile, the converted file is removed and
  the job ends done. No file another row names (trashed included, D9) is removed: not the original after the
  commit, not a converted file that is not kept. The original and any discarded output go through
  `Removals.Remove`, which queues behind a running backup rather than waiting for it, so a backup never holds a
  job. A `filename` that is not a plain name (ASCII letters, digits, `-`, `_`, `.`, not leading `.`, at most 200
  bytes) fails the job at once before any program runs (D75), as do a payload that names no row and a missing
  tool. At start `serve` logs one
  `Media conversion` record with the engine report, at warning level when a program is missing or no image engine
  works; it is the only record besides the request records that the parity harness allows.
- Ceilings: 600 s per ffmpeg run, 1200 s per job, stderr kept to 64 KiB. Each program's output file size is bounded
  by what its input can legitimately produce, never by the upload cap, since a well-compressed upload expands: a
  program writing an image (the `heif-dec` PNG, the resized JPEG) gets width x height x 8 bytes + 1 MiB from the
  dimensions checked before it runs (16-bit RGBA; at most about 800 MB under the 100 MP check, and 385 MB for a
  48 MP photo whose PNG is about 146 MB); an ffmpeg video run gets the probed duration (the longer of the container's and the
  video stream's, as the duration refusal reads it) x 100 Mbit/s + 16 MiB, far above any 1080p H.264 at the
  encode settings, or, for a file that states no length (a MediaRecorder WebM), 32 times its size and at least
  1 GiB. The phase 6 corpus checks that no real input comes near either
  bound. PHP has no such limit, so the bound only stops a runaway program from filling the disk. ffmpeg's own `-fs`
  is ignored with `-movflags +faststart`, which every video conversion uses, so on Linux every converter program
  runs as `prlimit --fsize=<bound> -- <program> <args>` (the spike's exact commands; `prlimit` is util-linux's,
  resolved at startup like ffmpeg, and missing it fails conversions as a missing ffmpeg does). A program ended by
  SIGXFSZ (`Result.Signal`; exit 153 in a shell) is a failed conversion whose `last_error` names the size limit.
  On macOS (development) there is no `prlimit`, so `Converter` checks the output's size after each run and fails
  the conversion above the same bound. No `RLIMIT_AS` (it breaks ffmpeg's threads). The heavy-program gate means
  ffmpeg never runs beside Chromium. Go sets no process priority or OOM score: the standard library has no
  way to set them before `exec`, and setting them after start is racy (Linux applies nice per thread).
- ffmpeg missing: the job fails at once with a clear `last_error`; the card shows the PHP failure text. So do the
  other missing tools of D75.
- Memory: Go decodes the resized PNG and writes the JPEG in the server process, about 32 MB at the default
  `KLOG_IMAGE_MAX_DIMENSION` of 2048 and about 540 MB at the allowed 8192. The 100 MP check counts declared sizes
  only: a HEVC stream coded larger than its `ispe` is not caught by it (PHP's Imagick has the same
  exposure); the output size bound and the heavy-program gate are what limit it.
- The video arguments are the fixed PHP's (D29, `MediaOptimizationService::videoCommand`), argument for argument:
  the stream picks, the size rule, the HDR chain after the scale and the refusals, so both apps write the same bytes
  on one FFmpeg build. Change both together; `TestVideoArgs_MatchPHP` pins the whole argument list, with the same `-vf` string as the
  PHP test. The refusals
  only Go makes are D75.

### 9.6 Outbound HTTP (`netguard`)

- `netguard.ResolvePublic(ctx, r Resolver, host string) ([]netip.Addr, error)`: port of
  `HostValidator::resolvePublic`. An IP literal (brackets trimmed) is checked as written; a name is looked up with
  network `ip`, and the answer is every address in the resolver's order, or an error when there is none or any
  one is non-public. Non-public means inside `HostValidator::NON_PUBLIC_SUBNETS` (Symfony's
  `IpUtils::PRIVATE_SUBNETS` plus `224.0.0.0/4`, `ff00::/8`, `100::/64`, `::ffff:0:0:0/96`, `192.0.0.0/24`,
  `3fff::/20` and `5f00::/16`), copied as one CIDR list. Each `netip.Addr` is checked as given: both of Go's
  resolvers keep a DNS A answer as 4 bytes and an AAAA answer as 16 under network `ip`, so an IPv4-mapped AAAA
  answer (`::ffff:93.184.215.14`) arrives as `Is4In6`, falls in `::ffff:0:0/96` and is refused, as in PHP. A hosts
  file on Linux is the exception: its IPv4 address arrives mapped too, so a mapped address is unmapped when a
  lookup of `ip4` returns it as well. `hostvalidator_ips.json` holds the list
  (generated from PHP) and a corpus of addresses with PHP's verdicts, mapped forms included; `FuzzResolvePublic`
  and the unit tests check both directions against it.
- `netguard.Client`: checks every hop, redirects included, as PHP's `PublicHttpClient` middleware does; dials only
  the addresses `ResolvePublic` returned (PHP's `CURLOPT_RESOLVE` entry lists them all), trying IPv4 and IPv6 in
  turn so that one unreachable family does not use up the connect time, and refuses the list whole when one is not
  public. The default dialer's `Control` hook checks the address it really dials against the same list (Go presents
  a mapped address as IPv4 there) and fails closed. It ignores proxy settings, speaks HTTP/1 on a new connection
  per hop, and follows at most 5 redirects. It reads URLs as PHP does (`parse_url`, then Guzzle's `Uri` and
  `UriResolver`, golden `url_check.json`), and drops leading slashes and `{...}` expressions as Laravel does and
  dot segments as libcurl does. A response head libcurl would refuse, or two different `Location` values, is an
  error; where the two readers still differ is D88. It sends PHP's headers, no `Accept-Encoding` and no `Referer`,
  keeps cookies for one request's redirect chain by Guzzle's rules (`cookies.go`, not `net/http/cookiejar`: a
  cookie without a path is for the whole site; an `Expires` is read as `strtotime` reads the dates servers send,
  and D95 is the rest), follows a 300 with a `Location`, and decodes `gzip` and `deflate`
  itself (`DisableCompression`), zlib called gzip included. A compressed stream cut short inside a whole body is
  kept as far as it goes, as libcurl 8.14 and 8.22 do and 8.24 does not (production has 8.5). Every body, redirect
  bodies included, is capped at 5 MiB of decoded bytes (D4), a longer body being a distinct error. Timeouts are
  per hop, and bound the decoding too. A hop's DNS lookup comes before that clock starts, as in PHP, with the same
  limit of its own.
- `Client.Resolve`, `Client.CheckURL` and `Client.DialAddrs` are exported for the capture proxy and the screenshot
  URL check (9.7).
- URL probe (`GET /url-check`): port of `UrlCheckController.php`. The response is exactly `{"ok": bool, "status":
  int, "reason": "auth"|"unreachable"|null}` (lines 41 to 48): 2xx is ok, 401, 403 and 407 are `auth`, any other
  status or any error is `unreachable` (status 0 on error). HEAD first, GET with `Range: bytes=0-0` on 405 or 501,
  at most 5 redirects, 5 s timeout, 3 s connect, user agent `Klog/1.0 (URL check)`. The partial-URL suggestion
  (`google.com`) is computed in the browser by `resources/js/components/web-clippings.js` and stays there
  unchanged. Golden `url_check.json` has that shape. The status is read from the response headers and the body is
  closed unread (D84); the probe passes the content fetch's body cap, so a redirect body over it is `unreachable`,
  as in PHP.
- Content fetch (`klog clippings fetch-content`; the 01:00 task comes with the scheduler): clippings with null
  content and `fetch_attempts < 14`, `ORDER BY id`, limit 10 (`--limit` is PHP's `(int)` cast; 0 or below = all); 15 s and 10 s connect per hop, 5 MiB body (D4; a longer page is `No content:`, not an
  error), `sanitize.Extract`, store title and content. As `FetchClippingContent.php` line 43, `fetch_attempts` is
  incremented in its own short `Write` before each try, whether the try then succeeds, finds no content or fails. A
  test asserts `fetch_attempts` is 1 after a successful first fetch. A refused host is `No content:` with no error
  log; any other failure is `Failed:` and an error log, and the run goes on. The bytes are not converted from their
  charset, as PHP. A canceled run stops without counting a failure.
- Parity: loopback targets are refused by design, so success paths are tested natively with
  `testkit.NewInternet` (a fake resolver and dialer in front of an in-process server, over plain http). A test app
  without it has no network: it knows no host name and connects nowhere.

### 9.7 Screenshots (Chromium)

- `clippings.Chrome` is a DevTools Protocol client of its own over a pipe, launched through `proc.StartPiped` with
  `--remote-debugging-pipe`, `--headless`, `--disable-gpu` (plan), a fresh
  `--user-data-dir=data/tmp/<pid>/chromium/<id>/browser/profile` per capture, removed after, the switches that keep
  it from calling out (`--disable-background-networking` and the rest, `chrome.go`) and `--no-sandbox` only when
  `KLOG_CHROMIUM_NO_SANDBOX=true`. Google Chrome asks Google about accounts whatever is disabled, so `--gaia-url`
  points it at `klog.invalid`, which the capture proxy refuses. Only a `CONNECT` to `klog.invalid:443` goes
  unrecorded: any other request for that name is a page's. Downloads are denied through CDP.
- Full Chrome is made to do what PHP's headless shell does: two profile preferences written before the start (a PDF
  is a download, so the capture fails; no captive-portal lookup after a certificate error), and a password
  question is turned down through CDP, so the server's 401 page is pictured.
- Capture, as Browsershot's `browser.cjs` with `ScreenshotService`'s options: viewport 1280 x 960, PHP's user agent
  string, then network almost idle in the page and in every frame that started loading (`networkidle2`, frames of
  other sites included, which run in processes of their own), the overlay CSS and the three-phase dismissal script
  copied verbatim from `ScreenshotService.php` (golden `screenshot_overlay.json`), 1000 ms, full-page PNG. Both are
  added the way Puppeteer's `addStyleTag` and `addScriptTag` add them: a `<style>` and a `<script>` element with the
  content inline. So a page whose CSP blocks inline styles **fails the capture** ("Could not load style"), as in
  PHP, and one that blocks only inline scripts is captured with the banner CSS applied. A dialog or a crash of the
  page fails the capture at once, where PHP times out. Each element is then handed to the page's own world, as
  Puppeteer hands it to its caller. Chrome refuses that while the page is loading another, so an overlay button
  that leaves the page fails the capture, as in PHP, and the next page is never stored as the clipping's.
- Limits: navigation 30 s, capture 60 s, process 75 s. A PNG over 50 MiB is not kept and the attempt counts as
  failed, as in PHP (D39). The DevTools reader also refuses a message that could only hold a longer one, so memory
  is bounded before the file is written. A failed media write is an error that removes what was written and makes
  no row (D86). Chromium gets the URL with its non-ASCII bytes percent-encoded, after `filter_var`'s rule (D85;
  `netguard.ValidURL`, golden `php_url.json`).
- Selection and attempts as `ScreenshotClippings.php`. Without `--force`: live clippings with no live screenshot
  and `screenshot_attempts < 14`. With `--force`: every live clipping, ignoring attempts and existing screenshots.
  Both `ORDER BY id`, limit 10 (0 = all). For each: increment `screenshot_attempts` in its own short `Write`
  before the try (success or failure); capture and store the PNG at `uploads/YYYY/MM/<uuid>.png` as a new `media`
  row on the clipping (`mediable_type = web_clipping`, `filename` the UUID, `original_filename` `screenshot.png`,
  `order` 0, as `MediaStorageService::storeScreenshotForClipping`); with `--force`, the same `Write` soft-deletes
  the old screenshot's `media` row, and after that commit its file is removed (`media.Removals.Remove`), so a
  failed forced capture keeps the old screenshot, as PHP (D87). A forced capture of a clipping that has a screenshot
  also fails when the page's own response is 400 to 599 (`preventUnsuccessfulResponse` in PHP).
- Browser discovery: `KLOG_CHROMIUM_PATH` (no fallback), else on Linux Google Chrome's package first
  (`/opt/google/chrome/chrome`), then `chrome-headless-shell`, `chromium` and `google-chrome` names on `PATH`, then
  the snap. Puppeteer's and Playwright's caches are not searched: on the server that could pick the PHP add-on's
  old, never-updated browser to open untrusted pages. On macOS the user's own Google Chrome is never picked up.
- Kill: the browser's process group when the capture ends, however it ends (`Piped.Kill`), then the leftover scan
  on its folder while the heavy-program gate is still held, for a helper that left the group. Closing the pipes
  frees a write that such a helper would block. A picture is kept if only this scan fails. No `Browser.close`.
  What the browser is given under `/tmp` is named for `klog`'s pid (`/tmp/klog-<pid>-*`), and the sweep removes it
  once that process is gone.
  Leftovers after a SIGKILL of `klog` (their groups are not klog's, so supervisor does not reach them): the same
  scan, on Linux, kills the same user's processes that run one of the programs klog starts and name a path inside
  the folder. The orphan sweep of 9.2 runs it on each owner folder whose owner is gone, before removing the folder,
  so a CLI capture beside a live server (8.2) is never killed by a server start. On macOS there is no scan. The
  scan is tested on the Linux CI runner.
- Capture proxy, as PHP's `ScreenshotProxy` (D14): an HTTP forward proxy in the binary, on `127.0.0.1:0`, one per
  capture. It handles plain requests and `CONNECT` tunnels. Each host goes through `netguard`'s resolve step (so an
  IPv4-mapped answer is refused, as in PHP) and is dialed through `netguard`'s dialer, whose `Control` hook checks
  the dialed address again; any failed lookup or check fails closed. It tries every checked address of a host and
  records each refusal, and for plain http whether it was a page (`Accept` starting with `text/html`). Chromium gets
  `--proxy-server=127.0.0.1:<port>`, `--proxy-bypass-list=<-loopback>` and both spellings of the WebRTC
  switch that stops UDP going around the proxy (`disable_non_proxied_udp`). The URL is checked before launch. A
  capture that failed after any refusal, or with a refused page or frame, is skipped as "not a public address" (not
  an error, no mail); other refusals leave that piece blank. A picture over the size limit is not a failed browser:
  as in PHP, where the browser saves it, only a refused page or frame makes it a skip.

### 9.8 Mail

- Transports: SMTP and log. The log transport writes the whole message, as Laravel's `LogTransport` does, as a
  debug record that `KLOG_LOG_LEVEL` never filters (Laravel's default `LOG_LEVEL` is `debug`, so PHP shows it while
  Go's default is `info`) (`.env.example` uses `MAIL_MAILER=log`): headers and every part, with quoted-printable
  bodies decoded, so 2FA codes and invite links can be read from the log. Test: `TestMailLog_HasWholeMessage`.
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
  are encoded with `mime.QEncoding`. An address is a bare addr-spec (`net/mail.ParseAddress` reads it back
  unchanged) or a quoted local part and a domain, and is sent as typed (D113). A non-ASCII local part needs a server
  that offers `SMTPUTF8`, as Symfony requires. `Date` and `Message-ID` always set.
- Messages, bodies rendered from `internal/mail/templates/` (golden `mail.json` from the parity SMTP sink):

| Mail | Subject | PHP source |
|---|---|---|
| Two-factor code | `<app>`, space, the character U+2014 (written `\u2014` in Go source), space, `Your verification code`; to the user's name and address | `Mail/TwoFactorCodeMail.php` |
| Invite | `You've been invited to <app>`; body with `/invites/<token>` as an absolute URL on `KLOG_URL` (D50), `diffForHumans` and `toDayDateTimeString` of the expiry; to the bare address | `Mail/UserInvited.php` |
| Error | `[<app>] Error: ` plus `Str::limit(message, 80)` of the mailed message (10): when `mb_strwidth` exceeds 80, cut to display width 80 with `mb_strimwidth` (East Asian wide and fullwidth characters count 2), right-trim PHP's `rtrim` characters, append `...` | `Mail/ErrorOccurred.php` line 24 |

`mail.limitWidth` ports `Str::limit` with a width table that `tools/golden` generates from PHP's `mb_strwidth` over
every code point (`strwidth.json`, turned into Go source by `go generate`). `str_limit.json` pins examples: 50 CJK
characters give the first 40 plus `...`; 79 `a`, a space and `bc` give 79 `a` plus `...`.

---

## 10. Errors and logging

- `log/slog` with a JSON handler to stderr (Forge's daemon log). Level from `KLOG_LOG_LEVEL`. One request log line
  per request at info, message `request` (the parity harness skips only those records): method, route pattern,
  status, bytes, duration, user id (the signed-in user, or the one a logout or kick signed out in this request,
  `TestRequestLog_SignOutKeepsTheUser`). A path that a row's pattern matches, with any method, logs that pattern even
  when the answer came before the row ran (the maintenance 503, a 405, `OPTIONS`, a 413): such a path can hold a
  secret (the invite token of `/invites/{token}`), which redaction by attribute name would not catch. A path no row
  matches logs only the first segment of its cleaned form (`path.Clean`: `//`, `/./`, `/../`), and `/...` when more
  follow, never the query string, so a non-canonical spelling of a row's path (`/invites//{token}`) is safe too (`TestRequestLog_NoPathValueOfAMatchedRow`, `TestRequestLog_NoTokenInAnUnmatchedPath`).
- The JSON handler's `ReplaceAttr` redacts: attributes named `password`, `password_confirmation`,
  `current_password`, `_token`, `token`, `code`, `recovery_code`, `secret`, `cookie`, `authorization`, every
  attribute inside a group with one of those names, and every `secret.Value` print `[redacted]`. Never logged: SQL text with arguments, request bodies, cookies, mail bodies,
  with one exception: the log mail transport (9.8), chosen with `KLOG_MAIL_TRANSPORT=log`, writes each whole message
  as a debug record marked `mail_transport=log`, which the level threshold never filters, as Laravel's
  `LogTransport` does. `testkit` scans captured logs in `t.Cleanup` for the test's passwords, codes, tokens and
  `KLOG_SECRET` and fails on a hit in any other record; with the SMTP transport, every record is scanned.
- Errors are wrapped with `%w` and context; handlers return them; `web.Server.fail` is the only mapping to a
  response (2.8). Expected outcomes (validation, not found, forbidden, throttled) are typed errors and log nothing
  above info. Anything else is logged at error once, at the top (handler wrapper, worker, scheduler, CLI), with the
  route or task name, and the error as an `err` attribute.
- The exception: PHP's three in-place logs are ported in place, with PHP's message text and an `error`
  string attribute (the error's text, never `err`), and the code goes on as PHP's does. `Content fetch failed for
  WebClipping #ID` and `Screenshot failed for WebClipping #ID` (with `url`; `FetchClippingContent.php` line 63,
  `ScreenshotClippings.php` line 85) are errors, logged per failed clipping, and the loop continues. `Media
  optimization failed for Media #ID` (with `path` and `mime_type`; `OptimizeMedia`) is a warning logged by the job,
  which then returns the error, and the worker reports that failure at the top, as Laravel's `Worker::runJob`
  reports the rethrown exception (`Worker.php` line 470). The report is mailed as one sentence for every file and
  cause (D140), so a failed conversion attempt is one mail.
- Error mail (`mail.ErrorHandler`, a `slog.Handler` in the chain, `app.App.Logger`): records at error level and
  above go to a queue of 100, and one goroutine sends them after the logging call (D128). The call never waits: with
  100 records waiting, a record stays in the log only, with one warning until the queue has emptied. A record whose
  message already waits is not queued twice. Dedupe as `EmailLogHandler::write`: a record whose key
  `error_email:<md5(mailed message)>` is in `kv` is skipped; otherwise the key is set for 15 minutes after the send
  attempt, whether or not any send succeeded (PHP swallows transport failures before `Cache::put`). The key, not the
  mailed text, drops the local end of a network error (`tcp 127.0.0.1:50211->`), so a stalled server is one message.
  When the key cannot be stored the process remembers it, and a process with no database also marks it in
  `data/locks/errormail-<md5>`, so a restart loop mails once per window (D132). The sender logs through the handler
  under it and marks its context, so a broken mailer cannot loop. Secrets (`KLOG_SECRET`, the previous ones, the
  SMTP password) are replaced in what is mailed. Only the message and the trace are mailed, never another attribute;
  each is cut at 64 KiB (D129).
- No bound value and no argument is mailed (D127). PHP's mailed message is the record's, with each `QueryException`
  of the exception chain replaced by the driver's own text, and subject, body and dedupe key all use it, so one
  failing query with other values is one mail. Go's driver errors carry no bound values, so its database errors are
  mailed as they are. What Go puts in an error or panic text is therefore mailed: the limiter's and the `kv` store's
  errors name no key, which can hold what a visitor typed, and a spool error names no folder.
- A mail server's reply names the address it refused, and an address can hold spaces, quotes and comments, so none
  is searched for: an error from sending mail is mailed without the server's reply, only with the reply code, and as
  its type alone when what is left holds an `@`. ` The full error is in the server log.` then follows. As in PHP, an
  address the mailer itself cannot use is `[address]`. Go does this with `mail.SendError` and `mail.AddressError`,
  whose `Mailed()` text replaces their own anywhere in the message or trace; the log keeps the full error.
- PHP sends inside `Log::error`, so every artisan run that logs at error has mailed before it exits. `app.App`'s
  close waits for the queue: 15 s under `serve` (8.3 step 4), 60 s in a command, then it drops the rest with a
  warning. A command logs what artisan would report (`cli.guard`): any error but a refusal, a usage error (D131) or a
  stop, and a panic. What it prints as PHP's exception (`cli.thrown`) is mailed and not logged (`mail.MailOnly`), so its
  output stays artisan's. A database that cannot be opened is logged in `app.New`, and mailed to
  `KLOG_MAINTAINER_EMAIL`.
- Recipients, as `EmailLogHandler::sendErrorEmail` and `MaintainerResolverService.php`, each attempt a mail of its
  own to one address (D126): first one resolved address,
  the first non-empty of `app_settings.maintainer_email`, `KLOG_MAINTAINER_EMAIL` and
  `app_settings.maintainer_email_autodiscovered`, the last only while it is, byte for byte, the email of a user in
  the list below (D101). The next one is not tried when sending to it fails. An address the mailer cannot use fails
  as one the server refuses (D139). If there is
  none, or sending to it fails, the users of `getUserEmailsInOrder` in turn: `deactivated_at IS NULL AND NOT EXISTS
  (SELECT 1 FROM user_invites WHERE user_id = users.id AND accepted_at IS NULL) ORDER BY id`, which includes users
  created by `klog user create` (they have no invite row) and excludes pending invitees. The first user address
  that accepts the mail is stored as `maintainer_email_autodiscovered`. With no database (before migration), the
  env value only. Test: a CLI-created admin with no invite row and no configured maintainer receives the mail.
- Body as `emails/error-occurred.blade.php`: level name (`$record->level->name`, Monolog's enum case names
  `Error`, `Critical`, `Alert`, `Emergency`), time
  formatted `Y-m-d H:i:s T`, message, and the "Stack Trace" block when there is one. PHP builds it from the
  `getTrace()` of an exception in the log context, one `#n file(line): Class->function()` line per frame
  (`[internal function]` where there is no file) and `#n {main}` last, with no arguments. Go fills it from the
  record's `stack` attribute when present (panics: the recover sites attach `runtime/debug.Stack()`), with the
  argument words that stack prints between a call's parentheses left out of the mail, else from its `err` attribute
  as the wrapped error chain, one `errors.Unwrap` level per line; without either, the block is omitted as in PHP. Only records that match PHP's
  `exception` context carry `err` or `stack`: uncaught handler errors, panics, top-level CLI errors and the
  worker's report of a failed job. The three in-place logs above carry an `error` string, so their mails have no
  block, as in PHP. The mailed message is the `err` attribute's text when there is one, else the record's. The PHP
  test "includes stack trace when exception is in context" maps to a Go test logging an error with an `err` attribute.
- A failure the client caused by leaving, or the shutdown by cutting the request, is logged at warn and so not mailed
  (D130): a failed write to the connection, or a cancelled or interrupted database call of a request whose context
  has ended. An `*HTTPError` is never logged at error: PHP does not report an `HttpException`.
- Panics: recovered per request (500), per job (failure), per task (logged). A panic during startup exits 1.

---

## 11. Rate limiting

All counters live in the `kv` table (`key TEXT PRIMARY KEY, value TEXT, expires_at INTEGER`), so a test fixture or a
restart sees them and nothing is cached in memory.

```go
// All take the caller's transaction (4.1): the caller opens one short Write around them.
// Reserve-before-work: a blocked key is not incremented, an allowed one is.
func Attempt(ctx context.Context, tx *Tx, key string, max int, decay time.Duration, now time.Time) (Decision, error)
// Check-then-count, the two halves of Attempt. No limiter calls them on their own: the 2FA challenge reserves
// with Attempt too (D53).
func TooManyAttempts(ctx context.Context, q Querier, key string, max int, now time.Time) (bool, time.Duration, error)
func Hit(ctx context.Context, tx *Tx, key string, decay time.Duration, now time.Time) (int, error)
func ClearAttempts(ctx context.Context, tx *Tx, key string) error
type Decision struct {
    Allowed    bool
    Remaining  int
    RetryAfter time.Duration
}
```

| Limiter | Key | Limit | Where it runs | When exceeded |
|---|---|---|---|---|
| Unnamed `throttle:N,1` (demo login 10, 2FA resend 5, URL check 30) | `sha1(<user id>)` signed in, `sha1("\|" + <ip>)` guest (Laravel's signature; shared across routes, D8) | N per 60 s | Pipeline step, before `guest` on `demo.login` | 429 page or JSON with `Retry-After`, `X-RateLimit-Reset`. Every response on the route carries `X-RateLimit-Limit` and `X-RateLimit-Remaining` |
| `demo-writes` | client IP | 30 per minute, demo only | Pipeline step | Same. Outside demo: no limiter and no headers (`Limit::none()`) |
| `demo-chunks` | client IP | 300 per minute, demo only | Pipeline step | Same |
| Login | as `LoginRequest::throttleKey()` (lowercased, transliterated email + `\|` + ip; golden for non-ASCII) | 5 per 60 s | `auth.Login`, reserved before bcrypt (D18) | Validation error `auth.throttle` on `email` with seconds and minutes, not a 429 |
| 2FA challenge | `two_factor_challenge:<user id>` | 5 per 10 minutes | `auth.ReserveChallenge`, reserved before the code is checked (D18, D53) | "Too many attempts. Please wait before trying again." on `code` |

Client IP comes from 2.6; IPv6 keys hold the full address (D17). Throttle keys are golden-tested
(`throttle_keys.json`: PHP's transliteration of every code point alone, which `go generate ./internal/auth` turns
into Go's table, plus whole strings for voku's string-level rules). The bcrypt semaphore (5.6) bounds CPU regardless of limits.

---

## 12. CLI

`flag` only. One `flag.FlagSet` per subcommand. Global flag `--env-file=PATH` goes before the subcommand.

```go
package cli
type IO struct{ In io.Reader; Out, Err io.Writer; IsTerminal func() bool }
func Main(ctx context.Context, args []string, io IO) int // 0 ok, 1 failure, 2 usage
```

A usage error (an unknown option, a missing or extra argument) prints klog's usage text to stderr and exits
2 on every command, where artisan prints its own error and exits 1. An option given without its value is a usage
error in Go only: artisan's `{--before=}` takes an optional value, so a bare `--before` is no filter there (D73). The user commands send their messages through
Symfony's formatter as artisan does (`consoleFormatter`), so a `<info>` or `<fg=...>` tag inside an email or a role
is applied or refused as in PHP (`TestAuth_UserCommandMessagesAreFormatted`).

A subcommand that opens the app sends its queued error mail before it closes (at most 60 s), so a run that logged at
error has mailed before it exits, as PHP's synchronous send has (section 10, `TestCLI_DrainsErrorMail`).

Every ported command prints PHP's lines in PHP's order and exits with PHP's code, so the PHP tests that assert
command output map to Go tests in `testmap.tsv`. Examples: `FetchClippingContent.php` ("All web clippings already
have content.", "Found N web clipping(s) to fetch.", per clipping "  Fetched: URL", "  No content: URL" (counted as
failed, no error log) or "  Failed: URL", then U+2014 and the error, "Fetched F/N clippings. X failed.", "R
clipping(s) still need content."); `ScreenshotClippings.php` ("All web clippings already have screenshots.",
"Found N web clipping(s) to screenshot.", per clipping "  Captured: URL", "  Skipped, not a public address: URL"
(a capture proxy refusal: counted as failed, no error log) or "  Failed: URL", then U+2014 and the error,
"Captured C/N screenshots. X failed.", "R clipping(s) still need screenshots."); `ReindexSearch.php` ("Rebuilding
search index...", "Indexed N memories."); `DeleteMemoriesCommand.php` ("No memories found matching the criteria.",
the confirmation, "  Deleted: TITLE (Y-m-d)", "Done. N memories deleted.", "Cancelled."). Each "  Failed: URL" line
follows that clipping's in-place error log (section 10). Go source spells U+2014 as an escape, as for the
two-factor subject (9.8). The one planned exception: `ScreenshotClippings.php`'s "Browsershot is not installed..."
error becomes the Chromium check's message (planned difference 2), still exit 1.

Password prompts turn terminal echo off in process, with the `ioctl`s of the `syscall` package (`TIOCGETA` and
`TIOCSETA` on darwin, `TCGETS` and `TCSETS` on linux, in `cli/term_darwin.go` and `cli/term_linux.go`), restoring
it on return and on SIGINT. Not `stty` through `proc`: `proc` starts children in their own process group, and a
background process group that changes terminal settings is stopped by SIGTTOU, so the command would hang.
`IsTerminal` is "the get-ioctl on stdin succeeds"; `os.ModeCharDevice` is not used, since `/dev/null` (stdin under
cron and Forge) is a character device too. When stdin is not a terminal, the password is a plain line.

| Command | Replaces | Notes |
|---|---|---|
| `klog serve` | php-fpm, `queue:work`, `schedule:work` | Flock, open and migrate, sweep `data/tmp`, demo reset at start when `KLOG_DEMO` (section 15), requeue stale jobs, worker, scheduler, HTTP. Signals per 8.3 |
| `klog user create` | `user:create` (`CreateUserCommand.php`) | Same questions, order, validation and messages. Password read with echo off (see above). Answers are read as Symfony's `QuestionHelper` reads them: one line each, trimmed with PHP's `trim`, an empty line the default (null for a free question, so an empty name fails on `NOT NULL` as in PHP, after the hashed cast as in `User::create`), the role by value or index with "Value "x" is invalid" and the question again otherwise. The end of the input follows PHP's `feof`: a question that finds nothing at all is "Aborted.", but a password question answers empty instead (`secret`'s hidden fallback reads again and finds the input ended), every question after the end answers empty, and the role question at the end takes its default, or ends with the last "Value "x" is invalid" when one was refused. The prompts are plain `Label: ` lines, not SymfonyStyle's blocks; the role question also names its options and default (`Role (admin, member) [member]: `), where SymfonyStyle lists them. Everything goes to stdout, as artisan prints it: messages and refusals (Laravel's `info` and `error`), and what PHP ends with an exception ("Aborted.", a final "Value "x" is invalid", the `NOT NULL` failure, "Bcrypt hashing not supported.", "Could not verify the hashed value's configuration."), which Laravel's console kernel renders on the command's output; Go prints its line alone, without PHP's block and trace. PHP also reports each exception (log and error mail); Go logs them as top-level CLI errors from phase 10. Exit 0 or 1 as PHP |
| `klog user reset-password` | `user:reset-password` (`ResetPasswordCommand.php`) | Revocation per D7 (5.3 table). Same streams and answers as `user create`. An empty new password is a `TypeError` in PHP (`changePassword(string)` gets null); Go prints the `NOT NULL` line of `user create` for it, exit 1 and nothing written in both |
| `klog user change-role EMAIL ROLE` | `user:change-role` (`ChangeUserRoleCommand.php`) | Shares `auth.ChangeRole` (last-admin guard). A user who already has the role exits 0 with PHP's line and writes nothing (D48 for other errors) |
| `klog memories delete [--before=DATE] [--force] [-n]` | `memory:delete` (`DeleteMemoriesCommand.php`) | Three options: PHP's `--before` and `--force`, and artisan's global `--no-interaction` (alias `-n`), which 4 of the 6 PHP tests pass. PHP's confirmation text and output. `--before` filters only when PHP-truthy (absent, `--before=` and `--before=0` mean every memory, scope "all"); a value SQLite reads as a number matches nothing (D65). Unless `-n`, the question is printed and a line read whether or not stdin is a terminal, as Symfony does (`Application::configureIO` turns interaction off only for `-n` or `SHELL_VERBOSITY < 0`, which Go does not read): end of input (`/dev/null`, cron) prints "Cancelled." right after the question's `" > "`, a `^y` answer in any case deletes (`echo yes \| klog memories delete`), any other prints "Cancelled.". Memories go in id order (D61), each soft or force deleted in its own `Write`, `--force` removing its files after that `Write`. A NULL `memory_date` follows D63. Every line goes to stdout, uncoloured. `IsTerminal` is for password prompts only |
| `klog clippings fetch-content [--limit=10]` | `clippings:fetch-content` | 0 = no limit |
| `klog clippings screenshot [--limit=10] [--force]` | `clippings:screenshot` | |
| `klog screenshots check` | `clippings:install-screenshots`, `VerifyScreenshotPipeline.php` | Runs the Chromium check, stores it (8.1) and prints `Chromium:`, `Version:`, `Sandbox: on\|off` and `Pipeline OK.`, or the reason and the end of the browser's stderr, exit 1 (planned difference 2) |
| `klog search reindex` | `search:reindex` | Recompute plus `CheckSearchIndex`, in one transaction, which holds the write lock (D83) |
| `klog demo reset [--force]` | `demo:reset` | Refuses unless `KLOG_DEMO=true` (exit 1, PHP's message with `klog demo reset` and `KLOG_DEMO` in place of the Laravel names), before it opens anything. While a server or another reset holds `data/klog.lock` it prints "A klog server or another reset holds the data folder; skipping. A running server resets the demo itself: restart it to reset now." and exits 0, so a deploy script that still calls it does not fail (D136). Otherwise it prints PHP's step lines. Where an automatic reset would leave the data alone it says why and asks before it wipes, unless `--force` (D138): any answer but yes, the end of input included, exits 1 and changes nothing. A failure exits 1 and is mailed; one after maintenance is on leaves it on (D24) |
| `klog seed [--force]` | `db:seed` | Says what the database holds and that the administrator's password is published, then asks (no is the default, and `--force` skips the question). Then the four dev seeders, in short transactions. Refuses, writing nothing, when the seeder's administrator exists (D137) |
| `klog import-laravel --from=DIR --to=DIR` | none | Section 14 |
| `klog backup [--media] DEST` | none | 4.6. Reads an older schema unchanged (4.3). Without `--media`, `DEST` is the database file; with it, a new folder holding `klog.sqlite`, `media/` and `chunks/`, consistent with each other. Never replaces an existing `DEST` |
| `klog secrets status` | none | 4.6. Counts sealed values by the secret that opens them (current first, then each previous one), never prints a secret or a value |
| `klog maintenance on\|off` | `down`, `up` | 8.4 |
| `klog config check` | none | Effective config, redacted; nginx size |
| `klog version` | none | Version, Go version, module versions, schema version. Reads an older schema unchanged (4.3) |

Not ported: `media:migrate-to-private` (plan), `2fa:install-authenticator`, `2fa:uninstall-authenticator`
(planned difference 1), `clippings:uninstall-screenshots` (planned difference 2). `import-laravel` refuses while a
server holds the lock, and holds it itself from before it creates the database until it returns, checking under it
that the target is still empty (a server refuses meanwhile; the empty `klog.lock` either leaves behind does not make
a folder count as used); `demo reset` skips with exit 0 (above); the user, memory, clipping, search and seed commands
run beside a live server through the database's own locking, like artisan (`seed` writes in short transactions, as
each Eloquent insert commits on its own), and the clipping commands take the heavy-program gate (8.2).

---

## 13. Test architecture

### 13.1 Layers

| Layer | Where | Runs against | Purpose |
|---|---|---|---|
| Unit | next to the code (`_test.go`) | functions | Ports (sanitizer, entities, cron, paginator, dates, TOTP), parsers, store queries |
| In-process feature | `web`, `auth`, `media`, ... | `testkit.App`: real store on a temp file, real handlers, fakes for the seams | Most PHP tests (`testmap.tsv` is the source of truth for which and how many) |
| Goldens | `testdata/golden/*.json` | PHP output | Byte-level fidelity of ports and messages |
| Parity | `go/parity` | both targets over HTTP | Black-box equivalence, matrix, auth row effects, mail |
| Gates | `archtest`, startup checks | source and route table | Rules that keep holding after the port |
| Import and pages | `parity/import_test.go` | PHP on the original, Go on the import | The importer end to end, and every page compared (13.8) |
| Browser | `parity/browser_test.go`, `parity/browser/flows.cjs` | both targets | The pages' own scripts |

Screenshot tests use `testkit`'s browser, which fetches the page through the real capture proxy. The Chrome
client is also tested against a fake browser speaking DevTools on fd 3 and 4, and against a real one
(`chrome_real_test.go`, `browser_linux_test.go`), which skips locally when none is installed and fails in CI. A
test that runs the real `serve` or a command must not find the machine's browser: the parity harness pins
`KLOG_CHROMIUM_PATH=/usr/bin/false`.

Browser flows (plan, test strategy 7): `TestBrowser_Flows` starts each app through the harness, and
`parity/browser/flows.cjs` drives it in the installed Playwright's headless shell: chunked uploads and the resize
before them, the editor, the tag and child pickers, the URL check on blur, delete confirmation, a refused save's
restored clippings and uploads, the settings page's status poll and the demo login. The test checks what was stored,
and a flow also fails on a script or console error and on any request to another origin. `go test` runs them
wherever Node, Playwright and its browser are installed, and skips them elsewhere. CI is elsewhere on purpose: its
runners have Node and Google Chrome but no Playwright, so running them would mean installing a package on every run.
Run them by hand on both targets after a change to a page's script.

Commands: `go test -race -shuffle=on ./...` locally and in CI, plus `go vet ./...`, `gofmt -l` over every Go file
outside `vendor/` (empty; `find . -name '*.go' -not -path '*/vendor/*' -exec gofmt -l {} +`, since the vendored
upstream code is not ours to format), CI with
`-mod=vendor`, `GOPROXY=off`, `GOTOOLCHAIN=local`. The parity job runs on Linux with both targets for every port PR
(plan phase 2 CI job).

Fuzzing: `.github/workflows/fuzz.yml`, weekly and by hand, never on pull requests. It finds every fuzz target with
`go test -list '^Fuzz' ./...`, so a new one joins by itself, runs each for 2 minutes and uploads a failing input.
A target's `f.Add` seeds hold its hard cases, and `go test` runs them every time. Under `testdata/fuzz` commit only
an input that found a bug (with the fix) or one that reaches code the seeds do not. The repository is public, so a
failed run's log and artifact are too: read a failure soon and treat what it shows as known to others.

Coverage gate (plan, "Quality gates"): CI's one race run of the suite also writes a profile
(`-coverpkg=./internal/...`), and `go run ./tools/covercheck` reads it and fails under 85.4% of statements overall,
or under 95% for `auth` (invites included), `session`, `netguard` (host validation), `sanitize`, `importer` and the
upload files of `media` (upload sessions, chunk assembly, type sniffing and file removal). A folder's figure takes in
the packages under it. The tool names the upload files and fails when one is gone
from the profile, so a rename cannot shrink the gate. `testkit` and `storetest` are left out of every figure. A test
added for the bar checks what the code does, never only that it runs. Failure paths that only a failing disk
reaches are tested with `storetest.Faults`, a driver that fails the nth database call: the operation is run once
per call it makes, and must report the failure and leave nothing half done.

Mutation testing (plan, phase 11): `go run ./tools/mutate [-n N] PACKAGE|FILE...`, standard library only, so there is
no module to screen. It changes one place at a time (a comparison or its boundary, a negated condition, `&&` and
`||`, `+` and `-`, a removed call that returns nothing, a returned error made nil, a boolean, an integer by one),
gives the changed copy to `go test` with `-overlay` so the tree is never written, and runs the package's own tests
under a time limit and, on Linux, a memory limit: a mutant that makes a loop endless can take all of a machine's
memory within seconds, and counts as caught when it is stopped. A survivor no test can or should catch gets a row in `tools/mutate/accepted.tsv`: file,
function, old line, new line and the reason. Rows name no line number and one row accepts one survivor, so where a
line repeats in one function a row does not say which of them it was written for. A row the run has no use for fails
it: its file or its code is gone, or the tests now catch its mutant. A reason that starts `arm64 only:` lets the
row go unused on other machines. The score is caught over caught and unaccepted survivors. A mutant is caught only
when a test fails or runs out of time: any other failure of `go test`, a full disk for one, ends the run, and a
gated part fails when more than a tenth of its catches are by the time limit.

| Part | Mutants | First score | Final score | Accepted | Bar |
|---|---|---|---|---|---|
| `auth` | 1539 | 81.0% | 100% | 74 | 99.0% |
| `session` | 129 | 89.9% | 100% | 8 | 98.0% |
| `secret` | 128 | 60.9% | 100% | 11 | 98.0% |
| `netguard` | 1393 | 76.7% | 100% | 82 | 99.0% |
| `sanitize` | 1137 | 86.0% | 100% | 117 | 98.5% |
| `importer` | 531 | 78.2% | 100% | 33 | 98.0% |
| `media`, the upload files but `sniff.go` | 434 | 77.2% | 100% | 36 | 98.0% |

The first score is that of the tests as the coverage work left them, with no list of accepted survivors
(`media`'s without `removals.go`, which joined in the review). `sniff.go` is not mutated, though the coverage gate
counts it: a run left 98 of its 388 mutants alive, 83 of them in the rules that only choose which refused name a
file that is no supported type gets (`textRules`, `looksText`, `searchFold`); the rest, byte boundaries of the
binary rules among them, are untested by this measure. `covercheck`'s tests keep the two lists of upload files in
step.

The final score was measured on macOS on arm64. The bars leave room for what differs on CI's Linux (a float
conversion saturates on arm64 only). The package's own tests are the floor: the accepted survivors were run against
`web`'s tests too (`importer`'s against `cli`'s), once, when the list was made. They caught two, an invite whose
address the index refuses, which `auth` now tests itself.

A reason is a claim. For pure functions it was checked by running the mutant and the original on random inputs, which
disproved four (one was in the cookie domain rule for a host that is an address); do the same before accepting one there.

The whole run takes about an hour, so it is the `mutate` job of the weekly workflow, one runner per part, with a
network of nothing but loopback (a mutant can undo the fake network a test relies on).

### 13.2 `testkit`

```go
func New(t *testing.T, opts ...Option) *App // temp data folder, migrated DB, clock at 2026-01-15 12:00:00 UTC, seeded rand, bcrypt cost 4
func WithDemo() Option
func WithDriver(d sqlite.Driver) Option // storetest's Faults: fails the nth database call
func WithConfig(fn func(*config.Config)) Option
func NewInternet(t testing.TB, h http.Handler) *Internet // Set(host, addrs...), Down(addr), Requests(), Dialed()
func WithInternet(i *Internet) Option                    // without it an app has no network

func (a *App) Client() *Client                            // cookie jar, does not follow redirects
// Session row at u's session_epoch unless AuthEpoch(n); 2FA passed unless PendingTwoFactor().
func (c *Client) ActingAs(u *store.User, o ...Acting) *Client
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
func (c *Client) PostChunk(path, index string, chunk []byte, header ...string) *Response // as chunked-upload.js
func (c *Client) DeleteJSON(path string, header ...string) *Response // DELETE with http.js's headers
func (a *App) DrainJobs(t testing.TB) int // runs queued jobs to completion, like the sync queue; returns the attempts run
func (a *App) Tick(t testing.TB, at time.Time) // runs the scheduler's tasks due at that minute
func AllowStaleIndex(t *testing.T)
```

Helpers call `t.Helper()` and report with `t.Errorf` and `t.Fatalf`. No assertion or mocking library.

### 13.3 Fixtures

Fixtures are `testkit`'s: `CreateUser`, `CreateMemory`, `CreateMedia`, `CreateClipping` and their options mirror
the Laravel factories and their modifiers. They write through `store` functions, so the search index stays correct
and `CheckSearchIndex` holds. A state production code reaches only through a revocation (a session of an older
epoch) is set with `ActingAs(u, AuthEpoch(n))`: `archtest` allows only the constants in its list to write
`session_epoch`. The dev seeder's made-up data comes from a generator with a fixed seed, never random per run.

### 13.4 Test names and `testmap.tsv`

- One top-level Go test per PHP `it`/`test`: `Test<PhpFileStem without "Test">_<Describe>_<It>`, each part in
  CamelCase, one part per `describe` level (outermost first) and the `it` without its leading "it", e.g.
  `TestChunkedUpload_ChunkedUpload_Init_RejectsFilesExceedingTheConfiguredMaxSize`. `go run ./tools/testmap
  skeleton FILE` prints the names for a PHP file.
- `go/testmap.tsv` columns: `php_file`, `describe`, `it`, `kind` (`go`, `parity`, `golden`, `dropped`), `target`
  (Go package and test name, parity case, or golden file and case), `note` (the reason for `dropped`: a
  planned-difference number, a D-number or a short phrase). One row per `it`, never per dataset case.
- `tools/golden` writes `testdata/golden/php_tests.json` from Pest's `--list-tests` output, one entry per `it`.
  Pest prints `P\Tests\Feature\ChunkedUploadTest::__pest_evaluable__chunked_upload__→__init__→_it_rejects_...`:
  Pest builds the description as `` `chunked upload` → `init` → it rejects ... ``, doubles every `_`, and turns
  spaces and every character other than ASCII letters, digits, `_` and non-ASCII bytes into `_`
  (`Pest\Support\Str::evaluable`). The parser maps the class to the file (`tests/Feature/ChunkedUploadTest.php`),
  drops the `__pest_evaluable_` prefix and a trailing dataset suffix (`"dataset "NAME""`), splits the rest on
  `_→_`, strips the one `_` each backtick left at both ends of a `describe` level, and decodes `__` as `_` and a
  single `_` as a space. A lone space or punctuation character therefore reads as a space, but two in a row (the
  `/ ` in `DELETE /memories`, the `--` of `--force`) read as `_`, as a real underscore does: lossy but stable, and
  the gate fails if two tests decode the same. Pest ends the list with a `.` on its last line, which the parser
  drops (an evaluable name never holds one). Nested levels are joined with ` → ` in the `describe` column. Dataset
  cases collapse into their `it`, with the case names listed; the Go test runs a table of the same cases, named the
  same.
- `archtest.TestTestmap_Complete` requires exactly one row per `php_tests.json` entry and no other rows, and
  parses Go test files with `go/parser` to prove every `go` target exists (a `func(*testing.T)` in a file the build
  includes) and carries the name above. The check itself is `tools/testmapcheck`, which both
  `archtest.TestTestmap_Complete` and `go run ./tools/testmap check` run.
- A fifth kind, `pending`, exists until the port is done: a PHP test no phase has ported yet, with its phase number
  in `note`. Phase 2 generated every row once, with each test given to the phase that builds the code it tests; a
  PHP test added later gets its row by hand, which the gate asks for. Each phase's PR replaces its own `pending`
  rows with `go`, `parity`, `golden` or `dropped` rows and raises `parity/GO_PHASE`; the gate fails while any row is
  `pending` for a phase at or below `GO_PHASE`, so no phase can close with tests unported.
- PHP tests that become `dropped`: the authenticator and screenshot install and uninstall tests (planned
  differences 1 and 2), `media:migrate-to-private`, `tests/Unit/ExampleTest.php` ("no behavior": it asserts
  `true`), the Vite-era leftovers if any remain, and the PHP tests of the `auth.created_at` fallback that D40
  keeps for sessions from before the epoch (Go never has one: section 14). Phase 4 moved the rows of the
  settings routes (password change, log out other devices, the invite form and resend) to phase 9, where those
  routes are built. Until phase 5 built the feed, a `GET /` in a PHP test was `GET /probe` (a test-only signed-in
  route) in its Go test; phase 5 switched those tests to `GET /` and removed `/probe`. `tests/Feature/ExampleTest.php`'s two tests (a guest on `/`
  is sent to `/login`; a signed-in user gets 200) are `parity` rows that point to those route-matrix cases.

### 13.5 Goldens

Written by PHP scripts in `go/tools/golden/` run from the PHP checkout with `php -d
pcre.backtrack_limit=1000000000`. Each file has `meta`: PHP and PCRE versions, `LC_CTYPE`, and SHA-256 of every PHP
source file it depends on. `php_tests.json` is the exception: the Go program `go run ./tools/golden` writes it from
`pest --list-tests` (13.4), and its sources are the test files, `phpunit.xml` and the app classes that dataset case
names print (`MimeType::cases()`), with Pest's version from `composer.lock` beside them.
`TestGolden_SourcesCurrent` recomputes those hashes from `../` and fails when a PHP source changed without
regenerating (skipped when the PHP tree is gone after cutover; the goldens stay as fixed data).

| Golden | Content |
|---|---|
| `routes.json` | Method, URI, name, effective middleware per route |
| `http_errors.json` | Error page texts and JSON bodies per status, with the 404 and 405 texts as templates (2.8); `Allow` lists and `OPTIONS` answers for a sample of paths |
| `validation.json` | Every form, including the inline rules of `TwoFactorSettingsController.php`: inputs, error keys in order, messages, bag |
| `trim.json`, `expects_json.json` | `TrimStrings` and `ConvertEmptyStringsToNull`; `expectsJson` per header set |
| `sanitizer.json`, `extractor.json`, `entities.json`, `strip_tags.json`, `index_text.json` | From the HTML spike's corpus and generator, after PR 49 |
| `search_match.json` | PCRE's `[\p{L}\p{N}]` and `\s` over every code point (`tools/matchtable` writes `memories/match_tables.go` from it), and `buildMatchQuery` over hand-picked edges (NBSP, final sigma, dotted capital I) and seeded random strings. PCRE's Unicode version decides it, so `TestSearch_PCRELettersAsGolden` asks the PHP in use for the same two lists. It fails where the same PCRE differs, where `\s` differs or where a newer PCRE has lost a letter, and lists the letters a newer one added (D154); CI's go job runs it with `-v`, which also prints the runner's `PCRE_VERSION` |
| `search_page.json` | `GET /search` through the HTTP kernel over a fixed fixture: status, result ids and the page without its cards |
| `bcrypt.json`, `laravel_crypt.json` | From the Laravel-compat spike |
| `pagination.json`, `dates.json`, `mail.json` | Paginator grid; `diffForHumans`, `toDayDateTimeString`, formats; rendered mails |
| `slugs.json`, `ascii_en.json` | `Str::slug` over every tag name in the PHP tests plus a Unicode corpus (CJK, Greek, Cyrillic, German, Nordic, Turkish, symbols, `@`, `_`, emoji, empty and whitespace-only); the `en` transliteration map (4.5) |
| `strwidth.json`, `str_limit.json` | `mb_strwidth` per code point (as width ranges); `Str::limit(s, 80)` examples |
| `hostvalidator_ips.json` | The address deny list and a corpus of addresses with PHP's verdict (9.6, D25) |
| `url_check.json` | How PHP's client reads URLs and resolves redirects, and `GET /url-check`'s body and requests for sequences of answers |
| `input_shape.json` | PHP's parsed array (`parse_str` and `$_POST`) for a corpus of urlencoded bodies, multipart text parts and query strings: nested, string-keyed, appended and out-of-order indices, a scalar replaced by an array and back, mangled names, nesting past 64 (2.4) |
| `feed_order.json` | PHP's feed pages over memories that share a `memory_date`, mixed with other dates and inserted out of date order; pins the tie order (4.2) |
| `filter_bool.json` | `filter_var(..., FILTER_VALIDATE_BOOLEAN)`, which is `$request->boolean()` (login's `remember`), for form values, JSON literals and requests through the two input middleware |
| `assets.json`, `schema.json`, `media_headers.json`, `mimetypes.json`, `throttle_keys.json`, `php_tests.json` | As named |

### 13.6 Required named tests

`TestRoutes_Golden`, `TestRoutes_PathValues`, `TestPipeline_Order`, `TestMatrix_*` (generated),
`TestMatrix_GETHasNoSideEffects`, `TestSchema_MatchesLaravel`, `TestQueries_Prepare`, `TestQueries_SoftDelete`,
`TestStore_NestedWritePanics`, `TestStore_BackupBesideWrites` (in `storetest`), `TestAssets_VersionMatchesPHP`,
`TestAssets_SameAsPHP`, `TestTemplates_ParseAll`, `TestTemplates_EscapeEveryField`,
`TestViewModels_NoRawHTMLFields`, `TestFeed_QueryCountIsConstant`, `TestSession_LogoutRaceDoesNotResurrect`,
`TestRevoke_SameSecondLoginDies`, `TestRevoke_ActingSessionKept`, `TestLogin_RacingRevokeDiesNextRequest` (D40),
`TestResponseWriter_Unwrap`, `TestResponseWriter_ReadFrom`, `TestMemoriesCreate_OldInputRestored`,
`TestInvite_ResendTwiceInARow`, `TestInvite_ParallelSameEmail` (D35), `TestBody_ChunkedTransferOverLimit` (413
without `Content-Length`), `TestInput_FieldsPastThe1000thIgnored` (body and query string, counted apart),
`TestInput_JSONNotAnObjectIsEmpty` (syntax error, trailing data, invalid UTF-8, top-level array),
`TestInput_QueryMergedUnderBody` (body wins on a shared key, a query-string `_token` passes CSRF),
`TestUploads_OversizedChunkGets422` (spooled, never in memory), `TestSession_LastSeenEveryRequest`,
`TestRemember_OnlyWherePHPResolvesUser` (a remember cookie on `offline` logs nobody in), `TestQRMatrix_EveryVersion`
(versions up to 40; TOTP is checked against RFC 6238's vectors, and no `totp.json` or `qr.json` golden exists),
`TestInput_BodyKinds` (a JSON body carrying `_token` and `_method` on a form row, a
PATCH without `Content-Type` read as empty input, a urlencoded and a multipart PATCH read, a JSON GET read; 2.4),
`TestInput_PHPArrayShape` (`input_shape.json`), `TestMethodOverride_FixedRule` (`_method=GET` stays a POST and
still needs the token, `_method=DELETE` on `POST /memories` is 405 with no session cookie, a value that is not all
letters is ignored, the query string and a multipart part never override), `TestMultipart_FilePartsPastTheLimit`
(21 and 150 file parts both give the 20-file message and no 413; parsing stops after 1,100 parts),
`TestUploads_OverlappingChunks` (D37, native: one assembled file, every index recorded), `TestFeed_TieOrderMatchesPHP`
(`feed_order.json`), `TestSession_SecureCookieFollowsSetting` (true, false, and unset on an HTTPS and a plain
request, for all three cookies), `TestErrorMail_FullQueueDrops` (a full queue never blocks the logger),
`TestScreenshot_OversizedPNGFails` (D39), `TestScreenshot_StrictCSPBlocksInjection` (Chromium job, phase 8),
`TestDemo_Usages`, `TestDemo_Matrix`, `TestDemo_ResetGivesSameIDsAndKeepsNoOldFile`,
`TestServe_ShutdownWithLongRequest`, `TestCLI_DrainsErrorMail`, `TestBodyBudget_WaitsWhenShort`, `TestBodyBudget_ReleasedOnEveryPath`,
`TestGolden_SourcesCurrent`, `TestTestmap_Complete`, `TestImport_EveryPageMatchesPHP` (13.8),
`TestImport_PageComparisonSeesDifferences`, `TestBrowser_Flows`, `TestSearch_PCRELettersAsGolden`,
`TestRequiredTests_Exist` (every name in this list is a test; it reads the source, so a test behind a build tag or one
that always skips still counts), and fuzz targets `FuzzSanitize`, `FuzzExtract`,
`FuzzStripTags`, `FuzzResolvePublic`, `FuzzMatchQuery` (the `buildMatchQuery` port), `FuzzSniff` (MIME sniffing),
`FuzzChunkAssembly`, `FuzzLaravelDecrypt`, `FuzzCron`, `FuzzMultipartPrefix`, `FuzzInputShape` (PHP's bracket
parsing, against `input_shape.json`), `FuzzRememberCookie`.

### 13.7 Parity suite

Starts from the parity-harness spike: one instance per test (own folder, own database copy, own SMTP sink, own port
reported by the process), `Target` interface with `php` and `go`, fixtures written into the running server's
database, `requireQuiet` (no errors in the server log), `WaitFor` on the mail sink. The PHP target runs under `php
-S` (artisan serve drops custom environment variables), always with `-d post_max_size=` the Go target's
`KLOG_MAX_REQUEST_SIZE`, `-d upload_max_filesize=` and `-d max_input_vars=` the production values (section 19), and
`-d max_file_uploads=100` (D32), so neither side's PHP CLI defaults (20M here) decide a case.
Normalizers: `Location` and in-page URLs to paths, CSRF tokens, cookie names, timestamps. `parity/allowlist.tsv`
holds only these normalizations (with the transport-level cases nginx answers in front of both apps, such as `/%zz`,
which Cloudflare answers, D36) and the rows of races between parallel requests (D18 to D20, D35, D56 to D58;
section 0), each with its reason or D-number; any other difference fails. A behavior difference never gets a row: a
planned difference is covered by cases that name its number and state each target's own expected result, and a "Fix
in PHP" row's cases compare equal once the PHP fix has landed. Concurrency tests stay native (plan: `php -S` answers
"database is locked" under parallel requests); a parity case that touches D18 to D20, D35 or D56 to D58 asserts the
invariant only. Specific cases required by this document: the users-row effects table (5.3), flash consumed but not
shown (D11), remember-cookie-only requests, including one on `offline` (5.3), the generated matrix, mail subjects
and bodies, and the request limits of 2.5: an oversized chunk (422 `max`), a form and a query string with more than
1,000 fields, a non-object and a trailing-data JSON body on `uploads.init`, a query-string `_token` on a POST, and
21 and 101 file parts on `memories.store` (D32). Also: a JSON body with `_token` on a form row and a PATCH without
`Content-Type` (2.4), nested, string-keyed and repeated bracket keys (`input_shape.json` cases), `_method=GET` and
`_method=DELETE` on `POST /memories`, and `.method=DELETE` (PHP's name mangling turns `.` into `_`) (D22), `OPTIONS
/api/x` with `Access-Control-Request-Method` (D38), and the feed over memories that share a `memory_date`, compared
in exact order (4.2).

Phase 6's cases (`parity/media_test.go`, `parity/uploads_test.go`), exact on both targets but where named:
`TestMedia_ServeHeaders` (the `media_headers.json` cases through a raw TCP reader, since a stored filename can put a
tab or `\x01` in `Content-Disposition`, which Go's client refuses; the escaped-slash case skipped on Go, D78), `TestMedia_ProcessingStates` (the card's placeholders
and failure texts for each status), `TestMedia_ConvertedMedia` (HEIC grid, AVIF, MOV, rotated MOV, HLG HDR MOV,
VP9 WebM and a WebM without a duration through the no-JS form: row type, path and status, the original removed,
JPEG size, video size and duration from ffprobe. On the Go target each upload also goes to a PHP app started beside
it (`harness.Options.Target`) on the same FFmpeg: videos must have PHP's bytes, `size` and `metadata`; a JPEG, from
another encoder (planned difference 4), PHP's dimensions and quantization tables, with no channel of any pixel
more than 3 levels away. The HEIC grid also runs under `IMAGE_MAX_DIMENSION=512`, where one channel value in a
hundred may differ by more, along hard colour edges),
`TestMedia_FailedConversion` (a cut WebM: PHP answers 500 from its sync queue, Go 302, planned difference 3; both
end `failed` with the original kept), `TestUploads_Contract`, `TestUploads_Answers` (every refusal and its JSON,
D6, D74), `TestUploads_SizeMismatch` and `TestUploads_SequentialRetries` (D37). Fixtures: `Instance.CreateMedia`
writes a row and its file; `WaitForMedia` waits until no row is pending or processing. Conversion cases need
`ffmpeg` and `ffprobe`, and picture cases an image engine in Go's start report and a PHP Imagick that decodes
the picture (a 500 counts as that only when the row is `failed` and the log names the conversion): they skip
locally without them and fail when `CI` is set.

### 13.8 Import and page comparison

`TestImport_EveryPageMatchesPHP` (plan, "Rendered page comparison" and "Importer tests"; run with `-target=go`, and
it starts both apps itself):

- `parity/testdata/import_source.php` builds the source with the PHP app's models and services: every case the plan
  and section 14 name, and rows that are awkward to copy or to show. Upload sessions are made over HTTP. No database
  is committed. A new table or column, or a new page state, gets its case here.
- The built binary imports it: first without the key (exit 1, nothing written), then with the key as a previous
  key. Every column of every domain row is compared as SQLite quotes it, then `sqlite_sequence`, the search index
  and every file with its modification time, and the Laravel folder is hashed before and after. Every timestamp of
  the source holds a value of its own, and no column is all NULL or a repeat of another, so a column the importer
  swaps or leaves out shows.
- PHP serves the original and Go the import, and both get the same requests: the pages and states the data can
  show (those left out are listed at `browse` in the test), every media file, logins, second factors, and the
  imported half-sent upload resumed and attached. A pair of demo instances adds what only that mode shows.
- Two pages are compared by status, redirect, type, a few headers and their lines (`domLines` in `dom_test.go`:
  tags with sorted, decoded attributes, and text with runs of white space as one). Only the CSRF token, the asset
  version, the origin of an address, recovery codes, comments and white space are overlooked;
  `TestImport_PageComparisonSeesDifferences` shows what is and is not seen.
- A difference made on purpose has an entry in `parity/testdata/page_differences.txt`: a planned difference (`PD<n>`)
  or register number, the pages, the reason and the exact lines. An unlisted difference fails, and so does an entry
  that meets none.
- With `KLOG_PARITY_PICTURES=DIR` (local only, about five minutes) `parity/browser/pictures.cjs` also draws every
  HTML page of both at 1280 and 375 px in the installed Playwright's headless shell, and the test logs the pairs
  whose pixels differ. Video and audio players are painted over.

---

## 14. Importer

`klog import-laravel --from=<Laravel app root> --to=<new data folder>` (package `importer`, deleted in the PR after
cutover; the last version with it is tagged).

1. Read only `APP_KEY`, `APP_PREVIOUS_KEYS` and `SESSION_SECURE_COOKIE` from `<from>/.env`, and the database path
   (`DB_DATABASE`, absolute or relative to `<from>`; default `storage/database.sqlite`, as `config/database.php` line
   37). Never touch other values. A byte order mark is dropped, as phpdotenv drops it; the other forms the
   reader does not share with phpdotenv are D157. The config step carries `SESSION_SECURE_COOKIE` over: the
   report prints the
   `KLOG_SESSION_SECURE_COOKIE` line for the Go env file, or says to leave it unset when PHP's is unset.
2. Refuse when `--to` has a database, or when the source app may still be running: `<from>/storage/framework/down`
   must exist (the cutover runs `php artisan down` and stops the queue worker first; `down` also stops Laravel's
   scheduler from starting tasks, since none of the app's tasks runs in maintenance mode), and neither
   `<db>-journal` nor `<db>-wal` may exist. A task that started before `down` (a screenshot or fetch run) can still
   be writing, so the cutover steps wait until no `artisan` process of the site runs, and the importer checks it
   too: it records the source database's size, modification time and SHA-256 before opening it and again after the
   last file is copied, and fails the import if they differ or a journal file appeared (on Linux it also refuses to
   start while a process whose working folder is `<from>` runs `artisan`, read from `/proc`). Laravel's SQLite uses
   the rollback journal (`journal_mode` is null in `config/database.php`), so a hot journal is the sign of a write
   in progress, and `immutable=1` would read such a file inconsistently.
3. Open the Laravel database with `mode=ro&immutable=1` (no lock or journal files appear in the source folder).
   Every text, date and datetime column is selected as `CAST(col AS TEXT)` (integer columns are read as
   integers): the driver decodes
   columns declared `datetime` into `time.Time`, and `database/sql` would format those as RFC 3339 when scanned
   into a string, silently turning `2026-01-15 00:00:00` into `2026-01-15T00:00:00Z` and breaking the text
   comparisons of 4.2. An expression column has no declared type, so the stored text comes back unchanged.
4. Create the new database through `store` migrations, then copy every domain row in one write transaction
   (`store.WriteFor`), ids unchanged, columns per section 4.3. The database is `importing.sqlite` until the report of
   step 7 is good, and only then `klog.sqlite`, so `serve` never opens what a cut off import left:
   - `media.mediable_type`: `App\Models\Memory` to `memory`, `App\Models\WebClipping` to `web_clipping`; any other
     value stops the import.
   - `users.two_factor_secret` and `two_factor_recovery_codes`: decrypt with the Laravel-compat spike's
     `laravelcrypt` (current key, then previous keys), re-seal as `k1:` with AAD `users.<column>:<id>`; every
     value that does not decrypt is reported by user and column, nothing is written, and the import exits 1.
   - Passwords (`$2y$`), `remember_token` and invites copied as they are, and `users.session_epoch` like any domain
     column (D40).
   - Laravel's `sessions` table: not copied (plan, "Data import": framework tables are not imported). Every device
     signs in again after cutover, so Go never holds a session from before D40 and needs no fallback rule (5.3).
   - `two_factor_remembered_devices`: not copied. Browsers hold the `two_factor_remember` cookie encrypted by
     Laravel's `EncryptCookies` (web group; `bootstrap/app.php` makes no exception), so Go would hash the
     encrypted value and never match a row; every device is challenged once after cutover, which is planned
     difference 8. Laravel's remember-me cookies stop working for the same reason.
   - `app_settings`: copied as they are (the screenshot status never lived there; it was in Laravel's cache, 8.1).
   - `upload_sessions`: copied as they are, minus `disk` (the plan keeps their meaning), so an upload in flight at
     cutover resumes and a completed one can still be attached. An incomplete session's chunk folder
     (`storage/app/private/uploads/chunks/<id>/`) is copied to `data/chunks/<id>/`, file by file; a completed
     session needs none, and its assembled file (its `path`) is copied like a media file in step 5. Every copied
     file is verified by size and SHA-256, and a mismatch fails the import. A missing folder or file does not: PHP
     can leave one behind (before D146, a crash between its chunk delete and its update left an incomplete session
     with no chunks, and a conversion to another file name leaves the finished session naming the old one), so the row is copied as it is, unusable in Go as in PHP, and listed by session id. The 03:00 cleanup then treats every session as PHP's would.
   - Media with `processing_status` pending or processing get a new `optimize_media` job.
5. Copy every file a `media.path` or an `upload_sessions.path` names from `<from>/storage/app/private/` to
   `<to>/media/`, keeping its modification time (a file's date in the archive, and its `Last-Modified`), then verify
   the size and SHA-256 of the copy against the source; a mismatch is reported by media id and fails the import. Files
   no row names are listed, not copied.
6. Rebuild the search index, run `CheckSearchIndex`, `PRAGMA integrity_check`, and the stored-content check over all
   memory and clipping content.
7. Print the report: the config line of step 1, the Laravel database it read, per-table row counts on both
   sides, media files missing, extra or
   not matching (size or SHA-256, by media id), decrypt failures, stored content that failed the check (row ids),
   users with 2FA, and the memories whose `memory_date` Go reads differently from PHP, by memory id: NULL (D63),
   not stored as text in the Laravel database (D70), or refused by `validate.ParseStoredDateTime` (D69). Those
   rows do not fail the import (PHP serves the numeric and timelib-only ones; a NULL one already breaks PHP's
   feed, D63); the cutover fixes them in the Laravel database first (PHP cannot edit a memory). Exit 0 only when
   counts match and nothing failed.

Tests (plan "Importer tests"; end to end in `TestImport_EveryPageMatchesPHP`, 13.8): PHP seeds, the importer
converts, PHP serves the original and Go the import;
row-level equality per domain column, comparing the stored bytes of both sides (read as text with `CAST`) and
pinning literal Laravel strings such as `2026-01-15 00:00:00`; Laravel passwords verify; Laravel 2FA secrets and
codes work; every media file has the same SHA-256 at its new path; an incomplete upload session resumes in Go and a
completed one attaches, with its chunks and file verified, and a session missing its chunks is copied and listed;
search lists match; the source database and folder are byte-for-byte unchanged afterwards (the test lists and hashes
every file under `<from>` before and after, which also proves that `mode=ro&immutable=1` left no lock or journal
file); running twice, onto a non-empty target, without the `down` marker or beside a `-journal` file refuses; a
write to the source database during the import fails it (`TestImport_SourceChangedDuringImport`).

---

## 15. Demo mode

All demo behavior asks one value, `demo.Policy`, built from config. `TestDemo_Usages` (archtest) fails when a
package other than those listed below calls it, or when `config.Demo` is read outside `demo` and `app`.

```go
package demo
type Policy struct{ /* on, email, password, resetCron */ }
func New(c config.Demo) Policy
func (p Policy) On() bool
func (p Policy) LoginAccount() (email, password string)
func (p Policy) MaxUploadSize(normal int64) int64
func (p Policy) ScreenshotsAllowed(setting bool) bool // the admin setting, false when on
func (p Policy) ContentFetchScheduled() bool          // false when on
func (p Policy) ResetSchedule() string                // the cron line; ask On() first
```

As built in phase 3: no `Banner` (the banner needs only `On()`, so `web.Page.Demo` is a `DemoView` holding that bool), no `ok` results
(`On()` answers that), and `ScreenshotsAllowed` takes the stored setting so the one rule lives in `demo`.

| Behavior | PHP source | Go place |
|---|---|---|
| Banner on every page | `components/demo-banner.blade.php` | `web.Page.Demo` |
| One-click login, offered only when the account exists | `Auth/DemoLoginController.php`, login view | `web.demoLogin` (`redirect()->intended('/')`; a missing or deactivated account is a 503 "Demo account is not available."), `web.showLogin` |
| Settings changes blocked | `BlockInDemo.php` | Pipeline step from `Route.Demo`; startup check that every unsafe `/settings/` row is `DemoBlock` |
| Write and chunk throttles | `AppServiceProvider.php` | Throttle step, active only when `On()` |
| Smaller upload cap | `config/klog.php` line 89 | `MaxUploadSize`, used only by `app` when resolving the default: an unset `KLOG_UPLOAD_MAX_FILE_SIZE` becomes `policy.MaxUploadSize(524288000)`, a set value passes through unchanged in demo too (section 7). `config` never reads demo state; validation and the upload form get the resolved value |
| Screenshots forced off | `ScreenshotFeatureService.php`, `routes/console.php` | Scheduler and settings page through `ScreenshotsAllowed` |
| Content fetch not scheduled | `routes/console.php` | Scheduler table |
| Reset on a cron and on every deploy | `routes/console.php`, `DemoReset.php`, Forge deploy script | Scheduler entry; `serve` resets at start in demo mode, so the demo deploy script restarts the daemon instead of calling `klog demo reset` (which, beside a running server, only says so and exits 0, section 12) |
| Demo data | `DemoSeeder.php`, `database/seeders/demo-assets/` | `seed.Demo`, assets embedded in `seed` |

Reset (`app.ResetDemo`, which owns the worker and the maintenance flag, calling `seed.WipeAll` and `seed.Demo`;
`serve`'s start, the scheduler and `klog demo reset` call it, and whoever calls it logs its failure):

1. Refuse unless demo is on. An in-process mutex refuses a second reset during the first.
2. A reset nobody typed (at start, on the cron) does nothing but log an error when the data folder holds anything
   the demo did not make (D138). `klog demo reset` asks before it calls this then.
3. Hash the two passwords and take the file-removals lock (4.6), waiting for a `klog backup --media`. Both can be
   slow, and nothing is closed yet.
4. Close `demo.Gate`, which waits up to 30 s for the writes under way (2.2 step 14). Pause the worker and cancel its
   running job (its child process group is killed; the job is requeued with `context.WithoutCancel`, and the wipe
   removes it anyway), waiting up to 30 s. Both come before maintenance, so a long `optimize_media` run (up to
   1200 s) never keeps the public demo on a 503 page.
5. Maintenance on, the marker saying a reset wrote it (D138 reads that after one that did not finish). A full disk
   refuses that text: the reset logs a warning and goes on, since the next step is what frees space.
6. Empty `data/media/` and `data/chunks/`, and copy the embedded photos into `media/uploads/YYYY/MM/`. Files go
   before rows, against 4.6's rule, as in PHP: everything here is being deleted anyway, a full disk is freed before
   anything is written, and a failure from here on keeps maintenance on until another reset replaces the rows too.
7. In one `store.WriteFor`: delete every row of every table but `schema_versions`, sessions, `kv` and jobs included,
   and the `sqlite_sequence` rows; then `seed.Demo` (rows through `store`, content through the same `<p>` wrapping
   as `DemoSeeder::paragraphs`). The database holds the old demo or the new one, never half of one. PHP rebuilds with
   `migrate:fresh`, which restarts every `AUTOINCREMENT` id, so the seeded demo always has the same ids
   (`/settings/users/{id}`, delete forms); deleting the sequence rows gives Go the same.
8. Release the removals lock; `CheckSearchIndex`; checkpoint.
9. Maintenance off; open the gate; resume the worker.

A failure up to step 5 changes nothing and opens what was closed. A later one leaves maintenance on (D24): no task
starts while the marker exists, so it takes a restart of `serve`, or `klog demo reset` with the server stopped.
`TestDemo_ResetGivesSameIDsAndKeepsNoOldFile` resets twice, with a user added in between, and compares every
id. `TestDemo_Matrix` (parity) runs the generated route matrix with demo on.

---

## 16. Dependencies

`go/go.mod` direct requirements (two, plan):

| Module | Version | Why |
|---|---|---|
| `github.com/ncruces/go-sqlite3` | v0.39.0 (embeds SQLite 3.55.0; re-checked before cutover, plan) | SQLite with FTS5, no cgo |
| `golang.org/x/crypto` | v0.61.0, added in phase 4 with its first importer (`auth` passwords) | bcrypt only (HKDF, AES-GCM, HMAC are in the standard library) |

Indirect, pulled by the driver: `github.com/ncruces/go-sqlite3-wasm/v6`, `github.com/ncruces/julianday`,
`golang.org/x/sys`.

Nested modules, never in the app's `go.mod`: `go/tools/htmloracle` (`golang.org/x/net/html`). The planned
`go/tools/moderncdb` (`modernc.org/sqlite` v1.64.0, the fallback driver's conformance run) is not built (4.1, 19).

Rules: `go.mod` has `go 1.27` and a `toolchain` line pinned to the patch release CI uses; `go/vendor/` is committed
and builds use `-mod=vendor` with `GOPROXY=off` and `GOTOOLCHAIN=local`, so a build needs no network. A new module
needs the owner's approval and a screening record (the package-install gate). Updates come only as security
patches through the existing weekly routine, applied with `go get`, `go mod tidy`, `go mod vendor` in one PR.

### 16.1 Builds and releases

`.github/workflows/release.yml` publishes the last commit of every push to `main` as the release
`go-<full commit id>`: `klog-linux-amd64` and `SHA256SUMS` (`go/deploy/README.md`, "Releases"). No path filter, so
a deploy of any such commit finds its binary. Three scripts in `go/deploy/`, so that a pull request runs the same steps (the `go` job runs
`build.sh` and `smoke.sh`):

- `build.sh`: `linux/amd64`, `CGO_ENABLED=0`, `-trimpath`, `-buildvcs=false`, the commit as `cli.Version`, and
  only the Go release of `go.mod`'s `toolchain` line (the workflows set that one up: setup-go's reading of the
  `go` line took an older patch release). It builds twice, the second time elsewhere with an empty cache, and
  compares.
- `smoke.sh`: runs that file: version, `config check`, `serve` on an empty data folder, `/up` and `/login` 200,
  503 in maintenance mode, exit 0 on SIGTERM.
- `publish.sh`: with `gh`, in a second job that alone may write and runs none of the built code. A published
  release is never replaced, and the run fails when its files are not the bytes this run built; a draft left by a
  cut off run is made again; the newest 30 are kept.

The checksum file proves an undamaged download, not who built it. Not used: `actions/attest-build-provenance`
(the server would need `gh` to check it). Recommended and left to the owner: the repository's "immutable
releases" setting.

### 16.2 The deploy script

`go/deploy/deploy.sh`, run by the Forge deploy script as the daemon's user (`go/deploy/README.md`, "Deploying").
Bash, so that a server needs nothing but what Ubuntu has. What it must keep true:

- **Killed at any line**, the `klog` link names the old binary or the new one (`ln -sfn` to a temporary name, then
  `mv -T`), and the next run works. The restart runs in a session of its own (`setsid`), because
  `supervisorctl restart` stops and then starts.
- **Nothing changes** until the release is downloaded and matches its checksum, the binary says it is the commit,
  `config check` accepts `klog.env` and the binary can use the database's schema.
- **A backup before every restart**, made by the new binary, in the demo too, also when the link already names
  it (a cut off deploy may have left the old server running). It is named for its commit, the database's schema and
  the time, and never written over. The newest 5 are kept and the newest of each schema.
- **Healthy** means: a new process id, `/proc/<pid>/exe` is the linked file, `/up` answers 200 and `/login` (which
  reads and writes the database) 200, or 503 in a maintenance mode that was already on, and all of that for 65 s:
  past supervisor's `startsecs` of 60, before which a server that keeps ending is left stopped. No public route
  says which commit runs. So the daemon runs as the deploying user, and `KLOG_HEALTH_CHECK` must be true. The process
  is found in `/proc` by the file it runs: Forge's sudo rules leave out `supervisorctl pid`, and `status` shows no
  process id within `startsecs`.
- **What runs may be newer than `good`** (a deploy cut off in its health wait). Such a binary is watched like a new
  one before the switch, and becomes `good` when it passes: going back past it could need a restore.
- **Going back** is to the last healthy binary (the `good` link), and only when the database's schema is one it
  supports, looked at again after a failed restart. Else klog is left stopped: an older binary must not run on a
  newer schema, and restoring a backup loses data, so a person does it. The steps printed name the newest deploy
  backup of a schema that binary supports. That binary reads `klog.env` as it is now: the deploy warns when it
  refuses it. From the restart on `HUP` and `PIPE` are ignored, so a lost terminal does not end the way back.
- **Time.** Forge ends a deployment after 10 minutes: at most 300 s for the release, 150 s for the new server to
  become healthy, 90 s for the way back, and no switch once the script has run for 300 s.
- **No value of `klog.env` is printed.** klog runs with an empty environment, so only the file configures it, and
  its messages go to `deploy.log`.

The tests (`go/deploy/deploy_linux_test.go`) deploy real builds, made with `go build -overlay` to die, hang, crash
or carry one schema migration more, against a fake supervisor that starts and stops them.

---

## 17. Build order

Phases are the plan's; this adds what each builds and where it starts. Phases 0 to 2 (spikes, Vite removal,
harness) come first. Each feature phase begins with its parity tests passing against PHP and ends with them passing
against Go, its `testmap.tsv` rows filled, its tables in the importer, gates green, and any register row due before
it decided.

Prototype files to start from. Paths are relative to the spike archive's `spikes/` folder; the archive is kept
outside this public repository because it holds copies of a local database (section 19). The phase that needs a
file copies it into `go/` and gives it tests there:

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
| `laravel-compat/goqr/qrmin/qrmin.go` (and `laravel-compat/goqr/qrsvg/qrsvg.go` as reference for size attributes), extended from version 10 to 40 (3.3) | `auth.QRMatrix`, `components/qr.tmpl` | 9 |
| `laravel-compat/gostd/laravelcrypt/laravelcrypt.go`, `laravel-compat/php/gen_fixtures.php` | `importer` | 3 (skeleton), 4 (2FA columns) |
| `parity-harness/harness/*.go`, `parity-harness/parity/*_test.go` | `go/parity` | 2 |
| `chromium/a-stdlib/{cdp,capture,find}.go`, `chromium/common/{common,find}.go`, `chromium/common/suite_test.go` | `clippings.Chrome` and its tests | 8 |
| `ffmpeg-media/media/*.go`, `ffmpeg-media/tools/*.sh`, with the defaults changed to match PHP (plan, "Spike results") | `media.Converter` | 6 |

| Phase | Builds | Notes |
|---|---|---|
| 2 Harness | `go/` module, `cmd/klog` (an empty server: binds, reports its port, 404 to everything), `parity/harness`, sample parity tests, `tools/golden` (`php_tests.json`), `tools/testmap`, `testmap.tsv` with every row, CI job | Every parity test starts with `harness.GoFrom(t, phase)`; on `-target=go` a test whose phase is above `parity/GO_PHASE` is skipped unless `-force` is given. Each phase's PR raises `GO_PHASE` to its own number. The harness refuses an instance whose effective environment has a setting it neither pins nor allows (from `.env`, `.env.production` or any `env()` in `config/`), refuses `artisan` commands outside a short allowlist and the screenshot install routes, and cleans its folders even when the test binary is killed |
| 3 Foundation | `config`, `secret`, `sqlite`, `store` schema and migrations, `sanitize` ports, `validate`, `session`, `web` router, pipeline, CSRF, errors, layouts, assets, public files, security headers, `/up`, PWA routes, maintenance, client IP; `app`; `cli serve, version, config check, maintenance, backup`; importer skeleton; `testkit`, `archtest`, `storetest`; goldens for routes, errors, validation of every form, trim, assets, schema; `deploy/` files | Validation goldens for all forms now, so phases 5 and 9 start from data (risk 3). Request limits copy PHP's (2.5): the one body limit, 1,000 fields per source, 1,100 multipart parts, query merged under the body, JSON that is not an object as empty input. Body kinds and PHP's bracket parsing (2.4, `input_shape.json`, `FuzzInputShape`); the fixed `_method` rule on every POST, before routing (2.2 step 8). No CORS step (D38). `last_seen_at` on every request and cookie `Secure` from `KLOG_SESSION_SECURE_COOKIE` (5.1). Check what `deploy/nginx-klog.conf` does with `/%zz` in front of both apps (D36). D22, D33, D36, D38 decided before |
| 4 Auth | Login, logout, remember cookie, throttles, epoch and `Revoke`, `user-active`, deactivation, email 2FA, recovery codes, remembered devices, TOTP, invite accept, invite and resend services, user subcommands | First: the users-row effects parity cases and the matrix (risk 1). List the `Public` rows whose PHP template calls `auth()` and give them the remember-cookie check (5.3). `TestInvite_ParallelSameEmail` (D35). The session epoch as D40 (5.3), with `TestRevoke_SameSecondLoginDies`, `TestRevoke_ActingSessionKept` and `TestLogin_RacingRevokeDiesNextRequest`. D7, D31, D34, D40 decided before. Handlers in `web/login.go`, `auth_challenge.go`, `auth_invite.go`, `user_active.go`, `two_factor_step.go` and `remember.go`. The settings routes' rows move to phase 9 and `GET /probe` stands in for `GET /` until phase 5 (13.4) |
| 5 Memories | Feed, create form (no-JS path included), store in one transaction, delete, tags, children, cards, paginator, `memories delete` | Feed tie order confirmed against PHP with `feed_order.json` and compared exactly (4.2). File parts as D32 (no 413). D10, D21, D26, D32 decided before. Three PHP tests move on: "runs the optimization job only after the memory transaction commits" to phase 6 (its Go form needs the worker), "does not N 1 the author relation on search results" and "applies the check to the cards on the search page too" to phase 7 (both reuse the card view unchanged) |
| 6 Media | Media roots, serving, uploads, chunk assembly, cleanup, job worker, converter, processing states, `backup --media` | Done (`GO_PHASE` 6): the media and upload parity cases pass on both targets (13.7), the converter's real-tool tests and the parity conversion cases run on ubuntu-24.04 (production's packages) in CI, every phase 6 `testmap.tsv` row is resolved. `TestUploads_OverlappingChunks` (D37). D2, D6, D9, D29, D74 and D76 fixed in PHP before. Still open: the converter suite on the server itself, under the daemon user, with real originals (risk 2; owner action O1 of the phase 6 design), and the server's AVIF plugin and `zscale` check (O2) |
| 7 Search | MATCH builder, filters, search page, reindex | Set comparison within near-equal score groups |
| 8 Clippings | `netguard`, URL check, content fetch, Chromium client, the capture proxy, captures, Chromium check, settings screenshot status, the leftover-process scan | Overlay CSS and script injected as Puppeteer's `addStyleTag` and `addScriptTag` (9.7). D4's body cap, D39, D41 and D84 to D87 fixed in PHP before. Built (`GO_PHASE` 8): the clipping parity cases pass on both targets and every phase 8 `testmap.tsv` row is resolved, the settings page's HTTP tests moved to phase 9. The scan is tested on the Linux CI runner (9.7). Still open: Chromium on the server under the daemon user, with real pages (risk 2), and the choice of browser (section 19) |
| 9 Settings and admin | Account, password, other devices, 2FA settings and authenticator setup, app settings, screenshots section, user management | D5, D44, D45, D48, D97 to D101 and D103 fixed in PHP before (phase 9a). Built (`GO_PHASE` 9): every route is ported, the settings parity cases pass on both targets and no `testmap.tsv` row is pending for phase 9. The QR code is read back by a second reader and `zbarimg` (3.3). Still open: D30, and Diego's review of the screenshots section |
| 10 Operations | Error mail (a full queue drops the mail, never the log line, and the drain at every exit is bounded, D128), sent to what `mail.Maintainer` resolves (built in phase 9), scheduler and its six tasks plus housekeeping, demo policy, demo reset, `klog seed`, `klog demo reset` | From phase 8: the 02:00 screenshot task asks `App.ScreenshotsDue`, with a test that the scheduler runs or skips on it (the `ScreenshotScheduleGuard` rows of `testmap.tsv` test only that predicate until then). Built (`GO_PHASE` 10): no `testmap.tsv` row is pending, and the demo parity cases and `TestDemo_Matrix` pass on both targets. |

Phase 11 (hardening) was to add `tools/moderncdb`, the nested module that runs `storetest` against
`modernc.org/sqlite` v1.64.0 (4.1), with its CI job. It did not, and that is an open decision (section 19).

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
  (`docs/plans/go-port.md` ground rule 2; the defects register in `docs/plans/go-port-architecture.md`).
- **Standard library first.** Direct dependencies are `ncruces/go-sqlite3` and `x/crypto` only. No framework, ORM,
  router, assertion or mocking library. New modules need approval.
- **Packages:** one level under `internal/`, one lowercase noun each, no `util`/`common`/`helpers`. Respect the
  import table in the architecture doc; `archtest` enforces it.
- **Handlers:** `func(w http.ResponseWriter, rq *web.Request) error`. Access, throttle, demo rule, body kind and
  binding live in the route row in `web/routes.go`, never in the handler. Return errors; never write an error
  response yourself.
- **Forms:** one struct and one parse function per form, rules in PHP's declared order, messages from `validate`.
- **SQL:** constant strings in `store` only (the importer's reads of Laravel's schema are the one exception, 4.1),
  `?` parameters, writes only inside `store.DB.Write` (`*store.Tx`).
  Soft-deleted tables filter `deleted_at IS NULL` unless the name ends in `WithTrashed`. Timestamps are TEXT
  strings via `store.FormatTime`. Every order has a final `id` tie-break.
- **Write callbacks are short:** no bcrypt, SMTP, child process, outbound HTTP, client-sized file copy, response
  writing, error-level log or nested `Write` inside one; hash, send or copy first, then write. Never hold the
  bcrypt semaphore across a `Write`.
- **Trusted HTML** is `sanitize.HTML`; `template.HTML` appears nowhere else. Templates get view models with ready
  path strings, or name a row with the `route` function, which returns a path and fails the render on an unknown
  name or a missing parameter (3.2).
- **Seams:** time from `rq.Now` or the injected clock, randomness from the injected reader, programs through `proc`,
  outbound HTTP through `netguard`, files through `*os.Root`. No `time.Now`, `crypto/rand`, `os/exec`,
  `http.DefaultClient` elsewhere.
- **Secrets** are `secret.Value`; never log passwords, tokens, codes, cookies, SQL arguments or bodies. Never log at
  error inside a write transaction.
- **Demo** behavior goes through `demo.Policy` only.
- **Tests:** one top-level test per PHP test, named `Test<PhpFile>_<Describe>_<It>`, a row in `go/testmap.tsv` for
  each. Use `testkit` and `seed` builders; plain `t.Errorf`/`t.Fatalf`. Run `go test -race -shuffle=on ./...`,
  `go vet ./...` and `gofmt -l` over the Go files outside `vendor/` before every commit.
- **Goldens** come only from PHP via `go/tools/golden`; never edit one by hand. Regenerate when
  `TestGolden_SourcesCurrent` says a PHP source changed.
- **Assets:** edit CSS and JS in the PHP tree and run `go run ./tools/syncassets` until cutover.
- **Errors:** wrap with `%w` and context; a typed error for expected outcomes; log once at the top. The exception
  is a PHP `Log::error` in place, ported in place with PHP's message and an `error` string attribute (section 10).
<!-- END CLAUDE.md: Go code conventions -->

---

## 19. Open questions (decided here so work can start; the owner may overrule)

| Question | Working decision until answered | Needed by |
|---|---|---|
| D46: keep the two-stage multipart read, or read the whole multipart body before routing (the row's "If declined"). The phase-3 review found the two-stage read spools files anyway for a body that puts them before `_token` or sends a wrong token, and that it accounts for most of the special cases in the body, CSRF, multipart and 413 code | Two-stage read as built; the Go app serves nothing before cutover, so the owner can still switch | Cutover |
| D47: keep Go's refusal of an empty multipart boundary (no part read, the query alone), or write a part reader that parses it as `rfc1867.c` does. No browser sends one, and `mime/multipart` cannot read it | Refuse, as built; the parity case is skipped on Go citing D47 | Phase 3 |
| `/index.php` and `/index.php/<route>`: Laravel routes them (a guest gets the redirect to `/login`, or the login page), Go answers its 404; `/.htaccess` gets Go's 404 where Forge's nginx answered 403. Nothing links to either | Accept the 404s; the alternative is a 301 that strips `/index.php` | Cutover |
| Public files without `Last-Modified`, `ETag` or `Range` (2.1), as the parity target's `php -S` serves them, where nginx sent validators and honored `Range` | Accept (a few KiB each); the alternative is `web/static`'s `ServeContent` with the binary's time, as assets are served | Phase 3 |
| D49 to D55: keep Go's behavior (each row's "Decision"), or copy PHP's. Each differs only for hand-edited rows, a forged `Host`, a concurrent password change or revocation, a server fault or storage nobody reads | Go's behavior, as built in phase 4 | Cutover |
| D68 to D70: accept Go's gaps (finfo collisions rarer than 1 in 16M; stored `memory_date` forms only timelib reads; numeric `memory_date` values, which sort and compare as text in Go), or port more. Each needs a hand-edited or imported row, or a file that collides with another format. Two other ways out, raised in the phase 5 review: fix D68 in PHP first (resolve a type from the extension's expected signature before finfo), and settle D65 and D70 together by giving Go's `memory_date` NUMERIC affinity as Laravel's has (a schema change) | Accept, as built in phase 5; the importer lists the D69 and D70 rows | Cutover |
| D71: accept the 500 for a JSON body with more values than `KLOG_BODY_MEMORY_BUDGET` / 1 KiB (PHP decodes it), or raise the cost model. Process-level limits (`GOMEMLIMIT`, systemd `MemoryMax`) are defense in depth either way and go in the unit's environment, since the binary reads only `KLOG_*` names | Accept, as built in phase 5 | Cutover |
| D72 and D73: accept as Go-only planned differences (a NUL byte in a title, tag or child name shows as U+FFFD in Go and nothing in PHP; a bare `--before` is a usage error in Go and no filter in artisan, which with `-n` deletes every memory, while Go's `--before -n` deletes nothing), or remove them in PHP first (strip NUL on input; validate `--before` as `Y-m-d`, which also settles D65's text case) | Accept, as built in phase 5 | Cutover |
| D75: accept Go's converter refusals PHP lacks (a box past the file's end with vendor trailers tolerated, images over 100 MP, a `heif-dec` `Warning:` line, output checks and `prlimit` size bounds, a missing ffmpeg failing at once with no second attempt, a `filename` that is not a plain name), or port them to PHP | Decided 2026-12-17: accept as Go-only hardening, as built in phase 6 | Done |
| D76's NUL case: a NUL byte in `original_filename` was a 500 in PHP (logged at ERROR) and would be a 200 with the raw NUL in Go. Accept as a Go-only difference, map NUL to a space in both apps (as CR and LF now are), or refuse control characters at init | Decided 2026-12-16: map NUL to a space in both apps, fixed in PHP before phase 6 (D76) | Done |
| D77 and D78: accept Go's 404 for a stored media `path` naming a folder, holding `..` or a symlink out of the media folder (PHP: 500, 500, the outside file); and decide the escaped-slash routing difference (Laravel routes the decoded path, Go the escaped one) | D77: accept, as built. D78: open; recommended fix is decoded-path dispatch in the pipeline | Cutover |
| D79: accept that Go's converted JPEG is 4:2:0 at `KLOG_IMAGE_QUALITY` 90 or more, where ImageMagick writes 4:4:4, or change how Go writes the JPEG | Accept, as built in phase 6 | Cutover |
| D80: copy PHP's 500 for an empty `types=` or `children=` on the search page, or fix it in PHP first | Fixed in PHP and Go (phase 11a) | Done |
| D81: fix the search `from` and `to` in PHP (`date_format:Y-m-d`), or accept that Go refuses date forms beyond the numeric ones that PHP reads | Fixed in PHP and Go (phase 11a) | Done |
| D82: copy PHP's unbounded search, or bound it in PHP first | Repeats count once, fixed in PHP and Go (phase 11a), with no limit beyond that | Done |
| D146: copy PHP, where a disk failure during assembly leaves an upload that never completes, or fix it in both | Fixed in PHP and Go (phase 11a) | Done |
| D147: copy PHP, where a validation error drops the uploaded files from the form without a word, or fix it in both | Fixed in PHP and Go (phase 11a) | Done |
| D83: accept that pages wait, and past 5 s answer 500, while `klog search reindex` runs, or rebuild in batches | Accept, as built in phase 7 | Cutover |
| D88 and D93: accept that Go and libcurl read some responses differently (Go fails a `br` or `zstd` body sent unasked, a few odd response heads and framings and a DHE-only server), or add what it lacks; and that the `Failed:` and log error texts of the fetch and the screenshot run are Go's | Accept, as built in phase 8 | Cutover |
| D94: accept that the screenshot proxy passes on some malformed responses that PHP's answers with 502, or make Go as strict | Accept, as built in phase 8 | Cutover |
| D95: accept that Go sends a GET PHP refuses for its more than 1000 query parameters, and keeps a cookie whose odd `Expires` only PHP reads | Accept, as built in phase 8 | Cutover |
| D96: accept that a Go screenshot run waits for another one to finish, where PHP's two runs each store a screenshot | Accept, as built in phase 8 | Cutover |
| The server's browser: Google Chrome from Google's apt repository (its sandbox works with Ubuntu's AppArmor profile, apt updates it, about twice the memory), or `chrome-headless-shell` as PHP's Puppeteer uses (quiet and light, but updated by hand and with no profile) | Recommended, not decided: Google Chrome from apt, plus `fonts-noto-color-emoji` (`go/deploy/README.md`). klog finds either | Cutover |
| D90 to D92: clipping addresses lost after a validation error, clippings on non-ASCII hosts never fetched, and a form upload whose write failed still saved as if it had worked | D90 and D92: fix in PHP first (done in phase 11a). D91: copy | Phase 11 (D91: phase 8) |
| D30: may `chillerlan/php-qrcode` and `pragmarx/google2fa` be downloaded into a throwaway copy to run the authenticator setup page, and is the add-on installed in production (which decides whether D30 matters now, and whether the importer meets TOTP secrets) | Not downloaded, and the row stays open. The likely fix, from the phase 0 source reading: `outputBase64` false, `eccLevel` set, and a size rule for the SVG | Phase 9 |
| Fix-first answers for D22, D30, D33, D38 (D5, D48, D97 to D101, D103 and the settings forms of D44 and D45: fixed in phase 9a; D4, D39, D41 and D84 to D87: fixed on `fix/clipping-limits`; D7, D31, D34, D40 and D42: fixed in phase 4a; D10, D21, D26, D32 and the phase 5 rows: fixed in PR 61; D2, D6, D9, D29, D74 and D76: fixed before phase 6) | Each row's "Decision" column; the "If declined" column applies on a no | The phase in the row |
| Does nginx answer a malformed percent escape (`/%zz`) itself, in front of both apps (D36) | Answered 2026-12-15: Cloudflare answers it before nginx on both sites, so parity skips it as transport-level | Done |
| PHP's `post_max_size`, `upload_max_filesize` and `max_input_vars` on the server and in the parity target | Read 2026-12-15 (PHP 8.5 FPM): `post_max_size` 64M and `upload_max_filesize` 64M, now the defaults of `KLOG_MAX_REQUEST_SIZE` and `KLOG_UPLOAD_PART_MAX_SIZE`; `max_input_vars` unset, so 1,000 (2.5 unchanged); `max_file_uploads` 20, raised to 100 on both servers (D32, 2026-12-16); nginx `client_max_body_size` 64M. The parity target's `php -S` gets the same values with `-d`, and already runs with `max_file_uploads=100` (D32, `TestUploadLimits_MemoryFileCount`) | Done |
| Fix the empty-slug tag collapse (D27) in PHP before the port, or after cutover | Copy now, candidate after cutover | Phase 5 |
| PHP's feed order for memories that share a `memory_date` (`latest('memory_date')` has no tie-break) | `id DESC`, confirmed against PHP with `feed_order.json`; if PHP's order differs, Go's `ORDER BY` copies it, and parity compares the order exactly (4.2) | Phase 5 |
| Chromium sandbox default and a separate OS user for Chromium | Sandbox on (`KLOG_CHROMIUM_NO_SANDBOX=false`), same OS user as `klog` | Phase 8, on the server |
| Production and demo time zone | UTC, as `config/app.php` | Phase 5 (dates on cards) |
| Cloudflare ranges in `KLOG_TRUSTED_PROXIES` on the demo | Added on the demo only, listed in its env file | Phase 10 |
| Who runs backups and how often | A nightly database copy from a Forge scheduled job (`go/deploy/README.md`, "Backups"), the media folder copied off the server, `KLOG_SECRET` in a password manager. Where the off-server copy goes is the owner's | Cutover |
| Forge daemon stop timeout | `stopwaitsecs=60` (8.3), set when the daemon is created | Cutover rehearsal (demo) |
| The repository's "immutable releases" setting (16.1) | Recommended: switch it on. Nothing on a server depends on it. A pruned release's tag name can then never be used again | Before the first deploy |
| Screenshots settings design | Built in phase 9, for Diego to review: two badges (Chromium ready or not, Enabled or Disabled), the enable switch, "Check Chromium" and its report. Texts: "Screenshots enabled. Checking Chromium now.", "Checking Chromium now.", "Screenshots are enabled but Chromium has not passed its check. Run the check below.", "Last check failed.", and "Chromium check stuck." with "The check hasn't finished. Klog may still be busy, for example converting media. Reload this page in a few minutes, and if nothing changes, restart klog serve." | Before cutover |
| A demo visitor signs in as an admin and sees every admin section, as in PHP, the maintainer address included | Do not set `MAINTAINER_EMAIL` (`KLOG_MAINTAINER_EMAIL`) on the demo server | Cutover |
| ffmpeg arguments, forced demuxer, limits | ffmpeg-media spike, with PHP's output (plan, "Spike results") | Phase 6 |
| Durable home for the spike prototypes | Archived on Diego's machine outside the repository (sources, logs and results; no databases, samples or binaries). Not pushed: the repository is public and the spikes hold copies of a local database | Done |
| ncruces locking and crash safety on Linux CI | Run `storetest` and the concurrency tests on the Linux CI runner in phase 3; modernc is the fallback | Phase 3 |
| The promised CI run of `storetest` against `modernc.org/sqlite` (4.1), never built because it needs a module download | Recommended: drop the promise. CI tests the driver that ships, on Linux; `storetest` still takes any driver, so the run can be added the day a fallback is wanted | Cutover |
