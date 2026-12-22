# Deploying the Go binary

Notes for the server (architecture sections 4.6, 8.3, 9.2 and 9.5). The PHP app stays in production until
cutover (plan, "Cutover"); these are what the Go binary needs when it takes over.

## Files here

- `klog.env.example`: every `KLOG_*` setting with its default. Copy it, fill in the required ones, `chmod 600`.
- `nginx-klog.conf`: the reviewed nginx site (architecture 2.7).

## The daemon (Forge)

One supervisor program runs the server:

```ini
[program:klog]
command=/home/forge/klog/klog --env-file=/home/forge/klog/klog.env serve
user=forge
directory=/home/forge/klog
autostart=true
autorestart=true
startsecs=60
stopsignal=TERM
stopwaitsecs=60
redirect_stderr=true
```

`stopwaitsecs=60` matters: a clean stop can take up to about 56 s (requests 20 s, then 5 s, the job worker and
the scheduled task together 5 s, deferred file removals 5 s, the queued error mail 16 s, then up to 5 s to
checkpoint the database). Supervisor's default of 10 s would SIGKILL it first, leaving the `-wal` file (SQLite recovers it) and any running converter (killed with the
server on Linux, `Pdeathsig`).

The server holds `data/klog.lock`, so a second `serve` on the same data folder (an overlapping restart) refuses to
start; supervisor retries it. It works in its own `data/tmp/<pid>/` and removes the folders of dead processes at
start.

`startsecs=60` ends a restart loop: a server that keeps failing to start within a minute is left stopped after
supervisor's `startretries`, until someone acts (see "Error mail").

## Scheduled tasks

`serve` runs them itself: no cron entry is needed, and PHP's `schedule:run` entry goes at cutover. Times are UTC:
01:00 clipping text (not in the demo), 02:00 screenshots (when switched on and Chromium works), 03:00 expired
uploads, 03:30 expired remembered devices, 04:00 expired invites, 04:30 old sessions, cached values and finished
jobs. A time that passes while the server is down is not made up, as with cron. In maintenance mode no task starts
and no job is taken; one already running finishes.

## Public demo (`KLOG_DEMO=true`)

Never set this on a family's server: a reset deletes every memory, account and file.

- `serve` resets the demo at every start, so the demo's deploy script only restarts the daemon. It also resets on
  `KLOG_DEMO_RESET_CRON` (default every two hours).
- A reset nobody typed (at start, on the cron) leaves the data folder alone and logs an error when it holds what
  the demo did not make: an account beyond its two, a deactivated one, no `KLOG_DEMO_EMAIL` account, or files under
  `media/` or `chunks/` beside a database with no account.
- `klog --env-file=klog.env demo reset` wipes the data folder. When it holds what the demo did not make, the command
  asks first (`--force`: never). It runs only while the server is stopped; beside a running one it says so and exits 0.
- A reset that fails after it has put up the maintenance page leaves the page up, and the cron does not try again.
  Fix the cause, then restart `serve`, or run `demo reset` with the server stopped. It is logged at error as
  `demo reset aborted`. Watch the log for that: with no maintainer set, its mail goes to the demo account's address,
  which nobody reads. A failure before the page is up changes nothing, is logged at error with the task
  `demo reset`, and the cron tries again.
- Set no `KLOG_MAINTAINER_EMAIL`: a visitor is an administrator and can read the settings page.

## Error mail

Whatever Klog logs at error it mails, once per message in 15 minutes, to the maintainer set on the settings page,
else `KLOG_MAINTAINER_EMAIL`, else the first user it can reach. A database that cannot be opened is mailed to
`KLOG_MAINTAINER_EMAIL` only, and remembered in `data/locks/errormail-*`. That file cannot be written when the
disk is full or the folder's permissions are wrong, the likeliest reasons for the failure, and then every restart
mails again, which is what `startsecs` is for.

## Outbound HTTPS

The URL check and the clipping fetch verify certificates against the system's roots, so the server needs
`ca-certificates` (`sudo apt-get install ca-certificates`).

## Media tools (Ubuntu 24.04)

```sh
sudo apt-get install --no-install-recommends ffmpeg libheif-examples libheif-plugin-libde265 util-linux
sudo apt-mark manual libheif-plugin-libde265
```

- `ffmpeg` and `ffprobe` convert and check videos, and resize images.
- `libheif-examples` gives `heif-convert` (libheif 1.17; `heif-dec` from 1.18) and `heif-info`, which decode
  iPhone photos (HEIC grids). FFmpeg before 8.1 cannot assemble them.
- `libheif-plugin-libde265` is the HEVC decoder libheif needs for HEIC. Ubuntu dropped it from libheif's defaults,
  and `heif-convert` runs without it but fails every HEIC, so mark it manual. AVIF needs an AV1 plugin
  (`libheif-plugin-dav1d` or `-aomdec`); 24.04's `libheif1` depends on one, which the server check (owner action
  O2) is to confirm.
- `prlimit` (util-linux) bounds each converter's output file size. On Linux every conversion job fails without
  it.

At start `serve` logs one "Media conversion" line: the image engine it found by decoding a bundled HEIC (libheif,
FFmpeg 8.1+, or none), whether AVIF decodes, whether FFmpeg has `zscale` (HDR tone mapping), and any missing
program. Read it after every deploy and package change: a missing tool fails those jobs at once with the reason
in `jobs.last_error`, and the media rows show "processing failed".

The demo server is Ubuntu 26.04 (`heif-dec`, FFmpeg 8, its own AV1 plugin state). In the cutover rehearsal there,
read the "Media conversion" line before trusting its conversions.

The work folder needs room for one decoded photo at a time: about 36 MB for a 12 MP photo, 146 MB for 48 MP.

## Screenshots (Ubuntu 24.04)

Screenshots of web clippings need a Chromium on the server. **Recommended, not yet decided:** Google Chrome from
Google's apt repository. Ubuntu's AppArmor profile lets it use its sandbox, and apt keeps it patched. Ubuntu's own
`chromium` is a snap. `chrome-headless-shell` is lighter, but has no apt package and no AppArmor profile.

Set up Google's repository as [Google describes](https://www.google.com/linuxrepositories/), then:

```sh
sudo apt-get update
sudo apt-get install google-chrome-stable fonts-noto-color-emoji
klog --env-file=klog.env screenshots check
```

- `apt-get update` has to succeed first; fix any repository that fails it.
- `fonts-noto-color-emoji`: without it, emoji in a page show as empty boxes.
- Add Google's repository to unattended-upgrades, so a program that opens untrusted pages stays patched.
- klog finds Google Chrome by itself; `KLOG_CHROMIUM_PATH` names another browser.
- Keep `KLOG_CHROMIUM_NO_SANDBOX=false`. If the check fails with "could not start its sandbox", read why before
  turning the sandbox off.
- Run the check as the daemon's user. `serve` also runs it once at start when there are clippings and no result.

Memory: a browser takes several hundred MB for an ordinary page and can pass 1 GB for a very tall one. klog runs one
browser or converter at a time, and a page that does not fit fails that capture. Keep a swap file on a small server.

## Search index

`klog --env-file=klog.env search reindex` rebuilds it beside the live server, as the daemon's user. It runs in one
transaction, which holds the database's write lock, so page requests wait until it ends, and answer 500 if that
takes more than 5 s. A family-sized archive rebuilds in under a second. For a very large one (tens of thousands of
memories), run `klog --env-file=klog.env maintenance on` first and the same with `off` after.

## Test data

`klog seed` fills a development database with 400 days of memories and an administrator whose password anyone can
read in this repository, so never run it on a server others can reach. It shows the database it is about to write
and asks first (`--force` skips the question).

## Backups

```sh
klog --env-file=klog.env backup DEST.sqlite          # the database only
klog --env-file=klog.env backup --media DEST         # a folder: klog.sqlite, media/ and chunks/
```

Both run beside the live server, as the daemon's user (`forge`), so the lock files stay the server's. `--media`
holds `data/locks/file-removals` exclusively while it snapshots the database and copies the files (hard links on
the same file system), so the copies match the snapshot; uploads and conversions keep running, and their file
removals wait until it is done (a daemon restart during a backup drops the waiting ones, leaving files no row
names). `DEST` must not exist; it is renamed into place only when complete.

A complete backup also needs `KLOG_SECRET` and every value in `KLOG_PREVIOUS_SECRETS`.

Run `klog backup` before starting a binary whose schema is newer: `serve` migrates at start, and `backup` reads
the older schema unchanged.
