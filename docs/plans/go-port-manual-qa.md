# Go Port: Manual Test Procedure

Run this on the finished Go port, before production cutover. It covers what automated tests can't judge well: real
browsers, real phones, real media files, real mail and the upgrade from PHP data.

Written 2026-12-14 against the PHP app, and checked in the hardening phase (2026-12-23) against both apps' pages,
scripts and commands. That check read the code: nobody has walked through these steps yet. Part of the
[port plan](go-port.md).

The browser flows (`go/parity/browser`) cover part of sections F, G, H, J and O in headless Chromium. Run them
first, in `go/`: `go test ./parity -run TestBrowser -v`, then again with `-target=go`. They need Node and the
globally installed Playwright, and skip without them.

## How to run it

- Run every section twice where marked **(both)**: once on the PHP app and once on the Go app, on copies of the same
  data. The PHP result is the expected result.
- Record each failure with the step number, the browser and what the PHP app did instead.
- A step passes only if the result matches PHP, or the difference is one of the planned differences in the plan,
  or a row of the architecture's defect register that says Go differs.

## Setup

1. Make the source in a scratch folder: a PHP checkout with a copy of production's `storage/app/private`, database
   and `.env`. Put the database copy at `storage/database.sqlite` and remove `DB_DATABASE` from the `.env`, so
   nothing reaches another database. The importer reads `APP_KEY`, `APP_PREVIOUS_KEYS`, `SESSION_SECURE_COOKIE`
   and `DB_DATABASE` from that `.env`. Then copy the whole source folder, `.env` included, as a second copy that
   stays untouched until sign-off. If production has the authenticator add-on, run
   `php artisan 2fa:install-authenticator` in the first copy.
2. Build Klog and write its settings in a scratch folder outside the checkout: in `go/`,
   `go build -o SCRATCH/klog ./cmd/klog`; copy `go/deploy/klog.env.example` to `SCRATCH/klog.env`, `chmod 600` it
   and fill in `KLOG_URL`, `KLOG_SECRET` (`openssl rand -base64 32`), `KLOG_MAIL_FROM` and `KLOG_DATA_DIR`. Make
   that folder (`mkdir -m 700 DATA`): the import refuses one that does not exist. The Go app gets its data in
   section A, by importing the source. After that, start the PHP app on the source.
3. Point both at a local mail catcher so mail is captured, not sent.
4. Have FFmpeg, libheif's tools and a Chromium or Google Chrome on the machine.
5. Prepare three accounts: an admin, a member and a deactivated user.
6. Browsers: desktop Chrome, Safari and Firefox, plus Safari on a real iPhone. An Android phone if one is at hand.
7. Test files:

| File | Purpose |
|---|---|
| JPEG over 4000 px wide | Client-side resize |
| PNG, GIF, WebP | Pass-through images |
| HEIC straight from an iPhone, and an AVIF | Server-side image conversion |
| MOV from an iPhone, and a WebM | Server-side video conversion |
| MP4 over 150 MB | Chunked upload past the 100 MB proxy limit |
| MP3, WAV, and an M4A recorded on iOS | Audio, including the `audio/x-m4a` alias |
| A `.txt` renamed to `.jpg`, and an SVG with a script in it | Rejection |
| A file just over the size cap | Size limit |

## A. Import from PHP data

1. Put the source in maintenance mode (`php artisan down`, and stop any queue worker), then take checksums of its
   database and every file in its storage folder.
2. Run `klog --env-file=klog.env import-laravel --from=SOURCE --to=DATA` (`KLOG_DATA_DIR=DATA`). It names the
   source's database after "Laravel database read", ends with "Import complete.", its row counts match for every
   table but `two_factor_remembered_devices` (planned difference 8) and it lists no missing file. After a failed or
   stopped import, delete everything in DATA and import again: a server would start on what is there.
3. The source is unchanged by the import: recompute the checksums now, straight after step 2 and before
   `php artisan up`, because a running PHP app writes to its database. The PHP app then still runs on it (step 5).
   This proves rollback.
4. Run it again onto the same target. It refuses.
5. Start `klog serve` on the imported data. It starts without errors. Then run `php artisan up` on the source.
6. The feed shows the same memories in the same order as PHP, on pages 1, 2 and the last page. **(both)**
7. Open ten memories spread across the years. Text, photos, videos, audio, clippings, tags, children and author
   labels all match. **(both)**
8. Every image and video on those ten plays or displays. No broken media.
9. Soft-deleted memories stay hidden, and the total memory count matches PHP. **(both)**
10. Log in with an existing password. It works without a reset.
11. Log in as a user with email 2FA and as a user with an authenticator app. Both existing setups still work, and an
    existing recovery code is accepted once.
12. Search for five terms you know exist. Result lists match PHP. **(both)**
13. Settings show the same maintainer email, 2FA remember duration, screenshot switch and user list. **(both)**

## B. Login and sessions

1. Wrong password shows the generic failure message and does not reveal whether the email exists. **(both)**
2. Repeated wrong passwords get throttled, with the same message and wait time. **(both)**
3. Correct login lands on the feed. "Log out" (on the settings page) returns to the login page, and Back then
   behaves as in PHP.
4. Visiting `/`, `/search`, `/settings` and a `/media/...` URL while logged out redirects to login.
5. Log in with "Stay logged in", quit the browser, reopen. Still logged in, also after the session lifetime.
6. Log in without it, quit the browser, reopen. Still logged in within the session lifetime (120 minutes), as in
   PHP, and logged out once it has passed with no request.
7. The deactivated user cannot log in and sees the generic failure message.
8. Session cookie is `HttpOnly`, `Secure` on HTTPS and `SameSite=Lax`. Compare cookie attributes with PHP.

## C. Two-factor authentication

1. In settings, type the password and press "Enable with Email". The recovery codes show on the next page, with no challenge
   first, and reloading does not show them again.
2. Log out and in. The challenge page appears and a code arrives by mail. The mail matches PHP's in subject, sender
   and body. **(both)**
3. A wrong code is rejected. After five wrong codes the page says "Too many attempts. Please wait before trying
   again." for ten minutes, as PHP.
4. An expired code (wait past ten minutes) is rejected. "Resend code" sends a new one and is throttled when
   hammered.
5. While on the challenge page, every other URL redirects back to it. "Log out" on the challenge page works.
6. Log in without "Stay logged in", tick "remember this device" and verify. Delete only the session cookie in the
   browser's tools (or wait out the session lifetime) and log in again: no challenge. In a second browser, the
   challenge appears. "Log out" forgets the device, in both apps, so after it the challenge comes back.
7. Use a recovery code. It works once, the unused count in settings drops by one, and reuse fails.
8. "Regenerate recovery codes". Old ones stop working.
9. "Disable Two-Factor", then "Enable with Authenticator App" (PHP offers it only after
   `php artisan 2fa:install-authenticator`; Go always does). The password is asked first, and the setup page
   stays open for ten minutes after it. The QR code scans in a real app (in PHP it may show as text instead,
   D30), manual key entry also works, a wrong confirmation code is rejected, and "Confirm & Enable" with a correct
   one shows the recovery codes.
10. Log in with a code from the app. A code from the previous 30-second window behaves as PHP does.
11. Disable 2FA with the password. A wrong password refuses.
12. As admin, change "Two-factor remember duration". A device remembered before the change keeps its expiry; one
    remembered after it gets the new duration.

## D. Users, invites and roles (admin)

1. Invite a new user. The mail arrives and its link opens the accept page with the email shown read-only.
2. Accept with mismatched passwords, then a weak one. Both are refused with the same messages as PHP. **(both)**
3. Accept properly. You are logged in as the new user. Opening the same link again fails.
4. Invite another user, then "Resend invite". The first link stops working and the second works.
5. Open an invite link older than two days (edit `expires_at`). It is refused.
6. Inviting an email that already exists is refused.
7. Change the new user's role to admin and back. You can't change your own role (the control is disabled).
8. With one admin left, that admin is you, and the page offers no way to deactivate or demote your own account.
   `klog user change-role EMAIL member` (`php artisan user:change-role`) on it is refused. There must be no admin invite
   that was never accepted: both apps count such a user as an admin (D155).
9. Log in as the member in a second browser. As admin, deactivate them (one click, with no question, D108). Their
   next click logs them out.
10. Reactivate. They can log in again, and their old session stays dead.
11. As the member, `/settings` shows no admin sections, and posting to an admin URL by hand is refused.
12. Memories written by a deactivated user still show their name.

## E. Account settings

1. Change the email with a wrong current password: refused. With the right one: saved. A new name alone needs no
   password.
2. "Update password". The current browser stays logged in. A second browser logged in as the same user is logged
   out on its next click.
3. "Log out other devices" does the same, and needs the password.
4. Validation errors appear under the form that was submitted, not under the other forms on the page.

## F. Feed and memory cards

1. Feed order is newest memory date first, ten per page. Pagination links work at the first, middle and last page.
2. A card shows title, date, content, media, clippings, tags, children and, with more than one user, the author.
3. Rich text in content renders as formatted text. Script or event-handler markup stored in old content does not
   run.
4. A memory with media still processing shows a placeholder. One that failed shows the error message.
5. A clipping's "Archived text" dialog and screenshot dialog open and close, by mouse and by keyboard.
6. "Delete" turns into "Click to confirm". A click elsewhere, or three seconds, takes it back and keeps the memory.
   A second click removes it, and its media URL no longer loads. Neither app shows a message (D11).

## G. Creating memories

Do steps 1 to 9 on desktop Chrome, then repeat 1, 4 and 6 on Safari, Firefox and the iPhone.

1. Text only: title, date and formatted content (bold, italic, link: the editor has no other button). Saved
   content matches what PHP stores for the same input. **(both)** Lines made with Enter and Shift+Enter, and empty
   lines between them, show on the card as in the editor.
2. Paste from Word or a web page into the editor. Stored HTML is the same minimal HTML as PHP. **(both)** Each
   pasted paragraph, list item and table row is on its own line on the card.
3. No title and no content but one photo: saves. A date and nothing else also saves, as in PHP: only the date
   is required.
4. Add existing tags and a new tag. Add an existing child and a new child. All appear on the card, and the new ones
   are offered next time.
5. A tag typed with different capitalization or surrounding spaces reuses the existing tag.
6. Pick a date earlier than the newest memory's date: the warning appears. Pick the newest date or later: it goes
   away. **(both)**
7. A date in the future, and an invalid date typed by hand, behave as in PHP. **(both)**
8. Submit with a validation error (a title over 255 characters). Title, content, tags, children, clippings and
   already-uploaded files are all still there.
9. Double-click "Save Memory". Only one memory is created.
10. Turn JavaScript off. Create a memory with a title and a photo through the plain form. It saves. (Content,
    clippings and new tags need the scripts, in both apps.)
11. Save with no child ticked: "No children tagged. Submit again to confirm." shows, and a second click saves.
    While a file is still uploading the memory saves without the second click, in both apps (D153).

## H. Uploads and media processing

1. Add the large JPEG. It uploads right away, before the form is submitted, and the stored file is at most 2048 px.
2. Add several files at once. They upload in parallel with progress shown. Remove one mid-upload: it disappears and
   the others carry on. Its server-side chunks stay until the upload cleanup (the script sends no cancel for an
   unfinished upload, as with PHP).
3. Upload the MP4 over 150 MB. It completes, plays and seeks.
4. Start the large upload, then restart the Go binary mid-way. Note what the UI does and compare with PHP after a
   PHP restart. The app must not end with a corrupt file attached to a memory.
5. HEIC and AVIF: while the conversion runs the card shows "Processing image…", and after a reload the JPEG,
   with no error. (PHP on the sync queue converts during the save, so it shows the JPEG at once.) Orientation is
   correct.
6. MOV and WebM: placeholder, then a playable MP4 in Safari, Chrome and Firefox. Portrait video is not sideways.
7. MP3, WAV and the iOS M4A upload and play. On the iPhone, the M4A is selectable in the file picker.
8. The renamed `.txt` and the SVG are refused. The oversized file is refused before or during upload with a clear
   message.
9. A deliberately corrupt video ends in the failed state with its message, and the rest of the memory is intact.
   (PHP on the sync queue answers the save with an error page: reload the feed. Planned difference 3.)
10. "Take Photo", "Record Video" and "Record Audio" on the iPhone. Each attaches and saves.
11. Leave the create page with files uploaded, and one upload unfinished, and never submit. The nightly cleanup
    (03:00 UTC) removes a session and its files once it has expired (24 hours), and neither app has a command for
    it: set `expires_at` in `upload_sessions` to the past and leave the app running across 03:00 (PHP:
    `php artisan schedule:test`).
12. Restart the binary while a video is converting. After restart the job finishes or is retried, and is not stuck
    in "processing" forever.

## I. Media serving

1. A media URL opened while logged out redirects to login. Opened in a private window: same.
2. Video seeking works in Safari, including jumping near the end (range requests).
3. `/media/` with `..`, an encoded slash, an absolute path or a missing filename returns 404 and nothing else.
4. Response headers for an image and a video match PHP: content type, length, caching and `nosniff`. **(both)**
5. The media of a deleted memory is not served.

## J. Web clippings

1. "+ Add Clipping", type `google.com` and leave the field. "Did you mean https://google.com?" shows, with
   "Use this URL".
2. An unreachable host and a login-walled page each show their warning. The clipping can still be saved.
3. `http://127.0.0.1`, `http://169.254.169.254`, `http://10.0.0.1`, `http://[::1]` and a public name that resolves
   to a private address all show "That page seems to be down or inaccessible.", with no outbound request made
   (watch the server's network). The memory can still be saved with them.
4. A URL that redirects to a private address is rejected.
5. Run `klog clippings fetch-content` (`php artisan clippings:fetch-content`). A clipping gains its title and archived text. Stored HTML matches PHP for the
   same page. **(both)**
   Automated tests reach only an in-process server over plain HTTP, so do this on the server against public HTTPS
   pages, among them one behind a large CDN and one that redirects to another host. Check the same addresses in the
   clipping field. A page PHP stores and Go reports as `Failed:` is D88 or a new difference.
6. A dead URL increases its attempt count and is skipped after 14.
7. Screenshots: with a browser present, run `klog screenshots check`, enable the feature, run
   `klog clippings screenshot`. The screenshot appears on the card, is full-page and has no cookie banner on three
   well-known sites with banners. Do this on the server too, as the daemon user, with the sandbox on: no browser
   process and no `/tmp/klog-*` folder stays behind, and pages with emoji and Japanese text show their characters,
   not boxes.
8. Run `klog clippings screenshot --force` with one clipping whose page is gone: it keeps its old screenshot.
9. "Disable" the feature. The scheduled run does nothing. With no browser, `klog screenshots check` and settings
   ("Check Chromium") say so plainly.

## K. Search

Run each query on both apps and compare the result lists and their order. **(both)**

1. Empty query: all memories, newest first.
2. A word from a title, from content, a tag name and part of a clipping URL.
3. Stemming: `dish` finds `dishes`. Prefix: `birth` finds `birthday`.
4. Diacritics: `cafe` finds `café`.
5. Two words: both must match.
6. Input with quotes, `*`, `-`, `:`, parentheses, `AND`, `OR`, `NEAR` and an unclosed quote. No error page.
7. Each type filter alone, then two together.
8. Date range: from only, to only, both, and from later than to.
9. Children filter and author filter, alone and combined with text.
10. Filters with no text behave the same as with text.
11. Pagination keeps the query and filters.
12. No results shows "No memories match your search".
13. Create a memory, then search for it. Delete it, then search again. The index follows both.
14. Run `klog search reindex` (`php artisan search:reindex`). Results are unchanged.

## L. Admin settings

1. Set a maintainer email. Invalid input is refused. Clearing it falls back as described in M. (The field may
   already show the configured or discovered address, and Go's hint names `KLOG_MAINTAINER_EMAIL`.)
2. Screenshot status, the enable switch and the Chromium check behave as the plan's planned difference 2
   describes, and every state has clear text. Review the section itself (badges, warning, failed and stuck reports,
   the page reloading when a check ends): its design and texts are new and need a yes before cutover.
3. Two admins change settings at the same moment in two browsers. Neither sees an error page.

## M. Error mail

1. Trigger a server error: on a scratch copy of the data, rename the `tags` table in SQLite and open "+ New
   Memory". The maintainer gets one mail with the same content as PHP.
2. Trigger the same error ten times in a minute. One mail, not ten.
3. Remove the configured maintainer email and the env value (`KLOG_MAINTAINER_EMAIL`, `MAINTAINER_EMAIL`), wait
   15 minutes (the same error is mailed once in that time) and trigger it again. Mail goes to the first active user
   who is not a pending invitee and not deactivated.
4. Break SMTP, trigger an error. The app keeps serving pages, the error is in the log file and nothing loops.

## N. Scheduled work and subcommands

1. Leave the binary running across 01:00 to 04:30 UTC on a test machine, or move the clock. Content fetch,
   screenshot capture, upload cleanup, remembered-device pruning and invite purging each ran once, at their times,
   and at 04:30 old sessions, cached values and finished jobs were removed.
2. `klog clippings fetch-content` and `klog clippings screenshot` give the same result as their Artisan
   counterparts. The other tasks have no command in either app. **(both)**
3. `klog user create`, `user reset-password` and `user change-role`: happy path, a duplicate email, an unknown
   email, an invalid role and demoting the last admin.
4. `klog memories delete` behaves as `php artisan memory:delete`, including its confirmation.
5. `klog help`, an unknown command and a wrong argument print the list of commands and exit 2. No command has help
   of its own. A command that fails exits 1.

## O. Demo mode

Start a second instance in demo mode on an empty folder.

1. `klog demo reset` (with the server stopped, `KLOG_DEMO=true`; `serve` also resets as it starts) seeds the
   fictional family. The banner shows on every page.
2. "Enter demo" logs in with one click. The demo credentials on the login page also work.
3. Every settings change is blocked with "This action is disabled in the demo." (A visitor can only sign in as
   the admin.)
4. Creating memories is allowed and gets rate limited when hammered. Other visitors (a second IP) are not limited
   by the first.
5. An upload over 25 MB is refused.
6. Screenshots can't be enabled, and the content fetch does not run.
7. The reset runs on its schedule, shows maintenance mode while running and restores the seeded state.
8. `klog demo reset` refuses to run outside demo mode.
9. `klog seed` on an empty folder asks first, then gives 400 days of memories with mixed media and two authors,
   and the feed, search and author filter all work on it. Its video and audio entries have no files, as PHP's
   have none.
10. Upload a video, and while it converts run the reset (restart the server). The restored demo has no leftover
    file or job, and the reset does not wait for the conversion to finish.

## P. PWA and offline

1. The manifest loads and matches PHP's byte for byte, apart from the app name. **(both)**
2. Install to the home screen on the iPhone and on Android. Icon, name and standalone display are right.
3. Go offline and navigate. "You appear to be offline" shows, with "Try Again". Go online. Navigation recovers.
4. After a deploy with changed assets, a reload picks up the new CSS and JS without clearing the cache.

## Q. Security spot checks

Automated tests cover these. This is a human second look at the rewritten parts.

1. Response headers on a page, a media file and an error page match PHP. **(both)**
2. A POST without a CSRF token, and one with another session's token, is refused. A cross-site form post from a
   local HTML file is refused.
3. Put `<script>alert(1)</script>` and `"><img src=x onerror=alert(1)>` in title, content, a tag, a child name, a
   clipping URL, the account name and the search box. Nothing runs anywhere they are shown, including mail.
4. As a member, replay each admin request captured from the admin's browser. All refused.
5. Change the upload session ID in a chunk request to another user's. Refused.
6. Send chunks out of order, twice, oversized and past the declared total. No crash and no oversized file.
7. Error pages (404, 419 equivalent, 429, 500) show no stack trace, path or version.
8. The binary run as a non-root user can't be made to write outside its storage folder (check with the hostile
   filenames from section I).
9. Run `/security-review-plus` on the Go code and resolve its findings.

## R. Operations

1. Kill the process with SIGTERM during a page load, an upload and a conversion. It exits cleanly and the database
   opens without recovery errors.
2. Kill it with SIGKILL during a memory save. After restart there is no half-saved memory.
3. Submit two memories at the same moment from two browsers while a conversion runs. No "database is locked" error
   reaches a user.
4. `klog backup --media DEST` while the app runs. Restore to a new folder. The copy works. (Copying the database
   file by hand while the app runs is not a backup.)
5. Log output is structured, has no passwords, codes, tokens or cookies in it, and rotates or is bounded.
6. Memory use after an hour of the large-upload and search steps is stable.
7. Replace the binary with a newer build and restart. Sessions survive.
8. Start with no config, a missing secret key, an unwritable data folder and a missing FFmpeg. Each gives one
   clear message.

## S. Accessibility and keyboard

1. Complete login, the 2FA challenge, creating a memory with a tag and a file, searching and deleting using only
   the keyboard.
2. Focus is visible everywhere and lands sensibly after a dialog closes and after a validation error.
   Known gaps of both apps, which do not fail steps 1 and 2: the file picker cannot be reached by keyboard (attach
   the file with the mouse), and the editor's toolbar buttons show no focus. Both wait for the accessibility work
   after the port.
3. With VoiceOver on the iPhone, the create form's fields, the upload progress and form errors are announced.
4. Run the automated accessibility check on feed, create, search, settings and login, and compare its findings
   with PHP's. No new findings. **(both)**

## T. Side-by-side pass

Open the PHP and Go apps next to each other on the same data and walk through feed, a memory of each type, create,
search with filters, settings as admin and as member, login and the challenge page, at phone and desktop widths.
Any visible difference is a failure unless it is a planned difference.

## Sign-off

- [ ] Every section passed, or each failure has a fix merged and its step re-run.
- [ ] Each failure found here also got an automated test, so it can't return.
- [ ] After all other sections, the untouched second copy was imported into a new, empty folder (run
      `php artisan down` in that copy first, then take its checksums). The report names that copy's database, and
      the checksums are the same afterwards (A2 and A3).
- [ ] Production backup taken and restore tested.
