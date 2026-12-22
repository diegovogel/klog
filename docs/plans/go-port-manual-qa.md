# Go Port: Manual Test Procedure

Run this on the finished Go port, before production cutover. It covers what automated tests can't judge well: real
browsers, real phones, real media files, real mail and the upgrade from PHP data.

Written 2026-12-14 against the PHP app. Review it again in the hardening phase, because labels or flows may have
changed by then. Part of the [port plan](go-port.md).

## How to run it

- Run every section twice where marked **(both)**: once on the PHP app and once on the Go app, on copies of the same
  data. The PHP result is the expected result.
- Record each failure with the step number, the browser and what the PHP app did instead.
- A step passes only if the result matches PHP, or the difference is one of the planned differences in the plan.

## Setup

1. Copy the production database and `storage/app/private` to a scratch folder. This copy is the source.
2. Start the PHP app on the source. The Go app gets its data in section A, by importing the source.
3. Point both at a local mail catcher so mail is captured, not sent.
4. Have FFmpeg and a Chromium or Google Chrome on the machine.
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

1. Take checksums of the source database and every file in the source storage folder.
2. Run `klog import-laravel` on the source with the production `APP_KEY`. It finishes without errors, and its
   report shows matching row counts per table and zero missing media files.
3. Run it again onto the same target. It refuses.
4. Start the Go binary on the imported data. It starts without errors.
5. The feed shows the same memories in the same order as PHP, on pages 1, 2 and the last page. **(both)**
6. Open ten memories spread across the years. Text, photos, videos, audio, clippings, tags, children and author
   labels all match. **(both)**
7. Every image and video on those ten plays or displays. No broken media.
8. Soft-deleted memories stay hidden, and the total memory count matches PHP. **(both)**
9. Log in with an existing password. It works without a reset.
10. Log in as a user with email 2FA and as a user with an authenticator app. Both existing setups still work, and an
    existing recovery code is accepted once.
11. Search for five terms you know exist. Result lists match PHP. **(both)**
12. Settings show the same maintainer email, 2FA remember duration, screenshot switch and user list. **(both)**
13. Recompute the checksums from step 1. The source is unchanged, and the PHP app still runs on it. This proves
    rollback.

## B. Login and sessions

1. Wrong password shows the generic failure message and does not reveal whether the email exists. **(both)**
2. Repeated wrong passwords get throttled, with the same message and wait time. **(both)**
3. Correct login lands on the feed. Log out returns to the login page, and Back does not show the feed.
4. Visiting `/`, `/search`, `/settings` and a `/media/...` URL while logged out redirects to login.
5. Log in with "remember me", quit the browser, reopen. Still logged in.
6. Log in without it, quit the browser, reopen. Logged out.
7. The deactivated user cannot log in and sees the generic failure message.
8. Session cookie is `HttpOnly`, `Secure` on HTTPS and `SameSite=Lax`. Compare cookie attributes with PHP.

## C. Two-factor authentication

1. Enable email 2FA in settings with the password. The recovery codes show on the next page, with no challenge
   first, and reloading does not show them again.
2. Log out and in. The challenge page appears and a code arrives by mail. The mail matches PHP's in subject, sender
   and body. **(both)**
3. A wrong code is rejected. Five wrong codes lock the challenge for the same time as PHP.
4. An expired code (wait past ten minutes) is rejected. "Resend code" sends a new one and is throttled when
   hammered.
5. While on the challenge page, every other URL redirects back to it. "Log out" on the challenge page works.
6. Tick "remember this device", verify, log out and in. No challenge. In a second browser, the challenge appears.
7. Use a recovery code. It works once, the unused count in settings drops by one, and reuse fails.
8. Regenerate recovery codes. Old ones stop working.
9. Disable two-factor, then enable it with an authenticator app. The password is asked first, and the setup page
   stays open for ten minutes after it. The QR code scans in a real app, manual key entry also works, a wrong
   confirmation code is rejected, and a correct one confirms and shows the recovery codes.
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
8. With one admin left, deactivating or demoting that admin is refused.
9. Log in as the member in a second browser. As admin, deactivate them. Their next click logs them out.
10. Reactivate. They can log in again, and their old session stays dead.
11. As the member, `/settings` shows no admin sections, and posting to an admin URL by hand is refused.
12. Memories written by a deactivated user still show their name.

## E. Account settings

1. Change name and email with the wrong current password: refused. With the right one: saved.
2. Change password. The current browser stays logged in. A second browser logged in as the same user is logged out
   on its next click.
3. "Log out other devices" does the same, and needs the password.
4. Validation errors appear under the form that was submitted, not under the other forms on the page.

## F. Feed and memory cards

1. Feed order is newest memory date first, ten per page. Pagination links work at the first, middle and last page.
2. A card shows title, date, content, media, clippings, tags, children and, with more than one user, the author.
3. Rich text in content renders as formatted text. Script or event-handler markup stored in old content does not
   run.
4. A memory with media still processing shows a placeholder. One that failed shows the error message.
5. A clipping's "archived text" dialog and screenshot dialog open and close, by mouse and by keyboard.
6. Delete asks for confirmation. Cancel keeps the memory. Confirm removes it, shows "Memory deleted." and its media
   URL no longer loads.

## G. Creating memories

Do steps 1 to 9 on desktop Chrome, then repeat 1, 4 and 6 on Safari, Firefox and the iPhone.

1. Text only: title, date and formatted content (bold, italic, list, link). Saved content matches what PHP stores
   for the same input. **(both)**
2. Paste from Word or a web page into the editor. Stored HTML is the same minimal HTML as PHP. **(both)**
3. No title and no content but one photo: saves. Nothing at all: refused with the same message.
4. Add existing tags and a new tag. Add an existing child and a new child. All appear on the card, and the new ones
   are offered next time.
5. A tag typed with different capitalization or surrounding spaces reuses the existing tag.
6. Pick a date far from the latest memory's date. The date warning appears as in PHP.
7. A date in the future, and an invalid date typed by hand, behave as in PHP. **(both)**
8. Submit with a validation error. Title, content, tags, children, clippings and already-uploaded files are all
   still there.
9. Double-click "Save Memory". Only one memory is created.
10. Turn JavaScript off. Create a memory with a photo through the plain form. It saves.

## H. Uploads and media processing

1. Add the large JPEG. It uploads right away, before the form is submitted, and the stored file is at most 2048 px.
2. Add several files at once. They upload in parallel with progress shown. Remove one mid-upload: it disappears and
   the others carry on. Its server-side chunks stay until the upload cleanup (the script sends no cancel for an
   unfinished upload, as with PHP).
3. Upload the MP4 over 150 MB. It completes, plays and seeks.
4. Start the large upload, then restart the Go binary mid-way. Note what the UI does and compare with PHP after a
   PHP restart. The app must not end with a corrupt file attached to a memory.
5. HEIC and AVIF: the card shows a placeholder, then a JPEG, without a reload-proof error. Orientation is correct.
6. MOV and WebM: placeholder, then a playable MP4 in Safari, Chrome and Firefox. Portrait video is not sideways.
7. MP3, WAV and the iOS M4A upload and play. On the iPhone, the M4A is selectable in the file picker.
8. The renamed `.txt` and the SVG are refused. The oversized file is refused before or during upload with a clear
   message.
9. A deliberately corrupt video ends in the failed state with its message, and the rest of the memory is intact.
10. Record a photo, a video and an audio clip with the in-page capture controls on the iPhone. Each attaches and
    saves.
11. Leave the create page with files uploaded but never submit. After the nightly cleanup (run it by hand), the
    session and its chunks are gone.
12. Restart the binary while a video is converting. After restart the job finishes or is retried, and is not stuck
    in "processing" forever.

## I. Media serving

1. A media URL opened while logged out redirects to login. Opened in a private window: same.
2. Video seeking works in Safari, including jumping near the end (range requests).
3. `/media/` with `..`, an encoded slash, an absolute path or a missing filename returns 404 and nothing else.
4. Response headers for an image and a video match PHP: content type, length, caching and `nosniff`. **(both)**
5. The media of a deleted memory is not served.

## J. Web clippings

1. Type `google.com` in the clipping field and leave it. A fix to the full URL is suggested.
2. An unreachable host and a login-walled page each show their warning. The clipping can still be saved.
3. `http://127.0.0.1`, `http://169.254.169.254`, `http://10.0.0.1`, `http://[::1]` and a public name that resolves
   to a private address are all rejected, with no outbound request made (watch the network).
4. A URL that redirects to a private address is rejected.
5. Run the content fetch subcommand. A clipping gains its title and archived text. Stored HTML matches PHP for the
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
9. Disable the feature. The scheduled run does nothing. With no browser, `klog screenshots check` and settings say
   so plainly.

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
14. Run the reindex subcommand. Results are unchanged.

## L. Admin settings

1. Set a maintainer email. Invalid input is refused. Clearing it falls back as described in M.
2. Screenshot status, the enable switch and the Chromium check behave as the plan's planned difference 2
   describes, and every state has clear text. Review the section itself (badges, warning, failed and stuck reports,
   the page reloading when a check ends): its design and texts are new and need a yes before cutover.
3. Two admins change settings at the same moment in two browsers. Neither sees an error page.

## M. Error mail

1. Trigger a server error (a test-only route or a deliberately broken config). The maintainer gets one mail with
   the same content as PHP.
2. Trigger the same error ten times in a minute. One mail, not ten.
3. Remove the configured maintainer email and the env value. Mail goes to the first active user who is not a
   pending invitee and not deactivated.
4. Break SMTP, trigger an error. The app keeps serving pages, the error is in the log file and nothing loops.

## N. Scheduled work and subcommands

1. Leave the binary running across 01:00 to 04:00 on a test machine, or move the clock. Content fetch, screenshot
   capture, upload cleanup, remembered-device pruning and invite purging each ran once, at their times.
2. Each task run by hand as a subcommand gives the same result as its Artisan counterpart. **(both)**
3. `user create`, `user reset-password` and `user change-role`: happy path, a duplicate email, an unknown email, an
   invalid role and demoting the last admin.
4. The memory deletion subcommand behaves as the PHP command, including its confirmation.
5. Every subcommand has `--help`, and exits non-zero on failure.

## O. Demo mode

Start a second instance in demo mode on an empty folder.

1. The reset subcommand seeds the fictional family. The banner shows on every page.
2. "Enter demo" logs in with one click. The demo credentials on the login page also work.
3. Every settings change, as member and as admin, is blocked with the demo message.
4. Creating memories is allowed and gets rate limited when hammered. Other visitors (a second IP) are not limited
   by the first.
5. An upload over 25 MB is refused.
6. Screenshots can't be enabled, and the content fetch does not run.
7. The reset runs on its schedule, shows maintenance mode while running and restores the seeded state.
8. The reset subcommand refuses to run outside demo mode.
9. `klog seed` on an empty folder asks first, then gives 400 days of memories with mixed media and two authors,
   and the feed, search and author filter all work on it. Its video and audio entries have no files, as PHP's
   have none.
10. Upload a video, and while it converts run the reset (restart the server). The restored demo has no leftover
    file or job, and the reset does not wait for the conversion to finish.

## P. PWA and offline

1. The manifest loads and matches PHP's byte for byte, apart from the app name. **(both)**
2. Install to the home screen on the iPhone and on Android. Icon, name and standalone display are right.
3. Go offline and navigate. The offline page appears. Go online. Navigation recovers.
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
4. Back up by copying the database and storage folder while the app runs. Restore to a new folder. The copy works.
5. Log output is structured, has no passwords, codes, tokens or cookies in it, and rotates or is bounded.
6. Memory use after an hour of the large-upload and search steps is stable.
7. Replace the binary with a newer build and restart. Sessions survive.
8. Start with no config, a missing secret key, an unwritable data folder and a missing FFmpeg. Each gives one
   clear message.

## S. Accessibility and keyboard

1. Complete login, the 2FA challenge, creating a memory with a tag and a file, searching and deleting using only
   the keyboard.
2. Focus is visible everywhere and lands sensibly after a dialog closes and after a validation error.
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
- [ ] The source check (A13) was repeated after all other sections.
- [ ] Production backup taken and restore tested.
