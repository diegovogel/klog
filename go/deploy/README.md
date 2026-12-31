# Deploying the Go binary

Notes for the server (architecture sections 4.6, 8.3, 9.2 and 9.5). Both sites have run
the Go binary since 2026-12-31. The steps of the move and the ways back to PHP are in
`docs/plans/go-port-cutover.md`.

## Files here

- `klog.env.example`: every `KLOG_*` setting with its default. Copy it, fill in the required ones, `chmod 600`.
- `nginx-klog.conf`: the reviewed nginx site (architecture 2.7).
- `deploy.sh`: puts the klog of one commit on a server and restarts it (see "Deploying").
- `backup-nightly.sh`: the nightly backup (see "Backups").
- `build.sh`, `smoke.sh`, `publish.sh`: what GitHub Actions runs to make a release (below). Nothing on a server
  runs them.

## Releases

Every push to `main` builds the binary in GitHub Actions (`.github/workflows/release.yml`, which can also be run
by hand on a branch) and publishes it as the release `go-<full commit id>`, with two files: `klog-linux-amd64`
(static) and `SHA256SUMS`. So a server needs no Go toolchain, and compiles nothing. A push of several commits
(a merged pull request) builds only its last one, so the commits inside it have no release.

- `build.sh` builds twice, the second time from a copy of the sources with an empty cache, and fails unless the
  two are the same bytes. `smoke.sh` then starts that very file and checks its version, `/up`, `/login`,
  maintenance mode and a clean stop. A pull request's `go` job runs both.
- `publish.sh` never replaces a published release. It keeps the newest 30 and deletes older ones with their tags,
  so a commit further back than that has no binary to download.
- A release that is there before the run publishes must hold the same bytes as the run built, or the run fails. Do
  not deploy that commit then: something else made the release. A server does not wait for this check, so look at
  what it runs.
- `SHA256SUMS` comes from the same release as the binary: it shows that a download is whole, not who built it. To
  check a binary against the source, check out its commit and run `bash go/deploy/build.sh OUTDIR
  "$(git rev-parse HEAD)"` with the Go release that `go.mod`'s `toolchain` line names, then compare the sums.
- The repository setting "immutable releases" (an owner's switch) would stop anyone, a stolen token included,
  from replacing a published binary, and needs nothing on a server. With it on, the tag name of a deleted
  release can never be used again, so a pruned commit cannot be released a second time. GitHub build provenance
  is not used: a server would need `gh` to check it.

## Deploying

The Forge deploy script ends with this, run from the checkout of the commit to deploy (`daemon-ID` is the name of
the supervisor program, below):

```sh
KLOG_DAEMON=daemon-ID bash go/deploy/deploy.sh || exit 1
```

A zero-downtime site keeps `$CREATE_RELEASE()` and `$ACTIVATE_RELEASE()`, so that Forge still updates the checkout.

The server needs, once:

- `/home/forge/klog/klog.env`, mode 600, owned by the user who deploys, with `KLOG_HEALTH_CHECK=true`: the script
  asks `/up` whether the new server works.
- The daemon below, running as that same user: the script looks at what the daemon's process runs.
- `sudo` without a password for `supervisorctl status`, `restart` and `stop`, and `start` for the steps it prints:
  what Forge's own rules allow. They leave out `supervisorctl pid`, so the script finds the server in `/proc`. It
  asks with `sudo -n`, so a server that wants a password fails at once.
- `curl`, `git`, `find`, `flock`, `setsid`, `sha256sum` and `timeout` (Ubuntu has them all).

On a server with no klog yet, `KLOG_INSTALL_ONLY=true bash go/deploy/deploy.sh` fetches, checks and links the
binary and starts nothing. Make the daemon after that.

What one deploy does:

1. Takes the commit from `KLOG_COMMIT`, else from the checkout the script lies in. It does not use Forge's
   `FORGE_DEPLOY_COMMIT`.
2. Waits up to 300 s for the release `go-<commit>`, downloads it, and compares it with `SHA256SUMS`. A binary kept
   from an earlier deploy is not downloaded again.
3. Runs it: `version`, `config check` with `klog.env`, and a look at the database's schema. A failure up to here
   changes nothing.
4. Copies the database to `backups/before-<commit>-s<schema>-<time>.sqlite`. It
   keeps the newest 5 of these and the newest of each schema version, so that the copy from before a migration
   stays however many deploys follow.
5. Points the `klog` link at the new binary and restarts the daemon. The new server is healthy when the daemon is a
   new process that runs that binary and, for 65 s on end (longer than the daemon's start seconds), `/up` answers
   200 and `/login` answers 200 (or 503, in a maintenance mode that was on before). It has 150 s to get there.
6. Healthy: the `good` link names it, and old binaries are removed. The newest 5 stay, the linked ones, and the
   one this deploy would have gone back to.
7. Not healthy: the link goes back to the last healthy binary and the daemon restarts. When the database has been
   migrated past what that binary can use, klog is left **stopped** and the output says how to put back the newest
   copy that the binary can use. Those steps lose what was written after that copy.

Before it restarts anything, the deploy looks at what the daemon runs. A binary that no deploy saw healthy (a deploy
was cut off while it waited) is watched for the 65 s first, and is the one to go back to when it passes. It also
warns when the binary to go back to refuses `klog.env` (a setting that only the new release knows): then there is no
way back until that line is taken out.

Read the last line: `deploy: ok: ...` or `deploy: FAILED: ...`, with `(nothing was changed)` when that is so. What
klog said is in `/home/forge/klog/deploy.log`, which only its owner can read; the script prints no value of
`klog.env`.

- To go back to an older commit, deploy it: `KLOG_COMMIT=<full id> ... deploy.sh`, with an id that GitHub lists
  under Releases. It is refused when the database is newer than it can use.
- Two deploys at once take turns. One that is killed leaves the old binary or the new one linked, and a restart that
  has begun still ends. Run it again. From the restart on, a closed terminal or pipe does not end it: it still goes
  back.
- `KLOG_RELEASE_WAIT`, `KLOG_HEALTH_WAIT` (240 at most) and `KLOG_HEALTH_STABLE` (the 65 s; raise it with the
  daemon's start seconds) change the waits. So that a deployment stays inside the 10 minutes Forge gives it, nothing
  is switched once the script has run for 540 s less the health wait and the 90 s of the way back (300 s).
- In the folder: `klog` and `good` (links), `releases/`, `backups/`, `deploy.log` and `deploy.lock`.

`go test ./deploy` runs the script on Linux against a fake supervisor and a local release server, and kills it
before each command of a switch (from the lock on) and of a way back. CI runs it.

## The daemon (Forge)

One supervisor program runs the server:

```ini
[program:klog]
command=/usr/bin/env GOMEMLIMIT=400MiB /home/forge/klog/klog --env-file=/home/forge/klog/klog.env serve
user=forge
directory=/home/forge/klog
autostart=true
autorestart=true
startsecs=60
stopsignal=TERM
stopwaitsecs=60
redirect_stderr=true
```

Forge's daemon form has no field for environment variables, so the memory limit is part of the command:
`/usr/bin/env` sets it and then becomes `klog`, so supervisor's signals reach `klog` itself. See "Memory".

`stopwaitsecs=60` matters: a clean stop can take up to about 56 s (requests 20 s, then 5 s, the job worker and
the scheduled task together 5 s, deferred file removals 5 s, the queued error mail 16 s, then up to 5 s to
checkpoint the database). Supervisor's default of 10 s would SIGKILL it first, leaving the `-wal` file (SQLite recovers it) and any running converter (killed with the
server on Linux, `Pdeathsig`).

The server holds `data/klog.lock`, so a second `serve` on the same data folder (an overlapping restart) refuses to
start; supervisor retries it. It works in its own `data/tmp/<pid>/` and removes the folders of dead processes at
start.

`startsecs=60` ends a restart loop: a server that keeps failing to start within a minute is left stopped after
supervisor's `startretries`, until someone acts (see "Error mail").

## Memory

`GOMEMLIMIT` is Go's soft limit on its own heap: near it, memory is collected more often. It goes in the daemon
command (the env file takes only `KLOG_*` names), in `B`, `KiB`, `MiB` or `GiB`: a value Go cannot read, such as
`400M`, stops `klog` at start.

Measured on 2026-12-23, `klog` built for arm64, in an Ubuntu 24.04 container, with made-up data:

| What | Resident memory, peak |
|---|---|
| Idle; signing in, the feed and search over 5,400 memories; four 100 MiB chunked uploads at once; a 62 MiB file through the form without JavaScript | 35 to 60 MiB |
| `search reindex` of those memories (its own process) | about 210 MiB |
| Oversized requests no browser sends (63 MiB of text in one field, a JSON body of 250,000 values, four at once), with `GOMEMLIMIT=400MiB` | 870 MiB, and it stays near 700 MiB for a while |
| The same without a limit | 1.5 GiB |
| Receiving the largest screenshot (50 MiB) | about 150 MiB more |

Part of what stays after a big request is SQLite's memory, which `GOMEMLIMIT` does not count: up to 256 MiB for
each of its five connections, held until `klog` restarts. That cap is also why a 63 MiB text field can answer
500 ("out of memory" in the log): the server carries on.

Converters and Chromium are separate programs outside the limit, and `klog` runs one of them at a time. The
photos were single pictures made by `heif-enc`; an iPhone cuts its photos into tiles, which was not measured:

| Program, at its peak | Memory |
|---|---|
| FFmpeg, a 4K HDR video | 320 MiB |
| `heif-convert`, then FFmpeg, a 48 MP photo | 310 MiB, then 460 MiB |
| `heif-convert`, then FFmpeg, a 99 MP photo (the limit is 100) | 640 MiB, then 890 MiB |
| Chromium (not measured here) | several hundred MB, past 1 GB for a very tall page |

So the worst case on a 2 GB server with 1 GB of swap is about 0.9 GB for `klog` under oversized requests, about
1 GB for one converter or browser and a few hundred MB for the rest of the system: it swaps, and nothing should
be killed. No hard limit is set. Supervisor has none, and one made with systemd would count `klog` and its
converters together, so it would have to be so high that it protected little, or a large photo would fail.

## Logs and disk

- `klog` writes one line of JSON for each request (about 160 bytes: 10,000 requests are 1.6 MB), and supervisor
  puts them in `/home/forge/.forge/daemon-ID.log`. Supervisor rotates that file itself
  (`stdout_logfile_maxbytes` and `stdout_logfile_backups`; its defaults, 50 MB and 10, bound it at 550 MB). Check
  what Forge wrote in the program's configuration.
- A database backup is the size of the database: about 45 MB for 5,400 memories with 1.5 KB of text each.
  `deploy.sh` makes one at every deploy and removes old ones, only its own (`before-*`): whatever makes the others
  has to (the nightly job under "Backups" does). With `--media` on the same file system the media are hard
  links, which take no room and are no help against a failed disk: a copy has to leave the server.
- A binary is about 37 MB, and `deploy.sh` keeps 5.

## Scheduled tasks

`serve` runs them itself: no cron entry is needed, and PHP's `schedule:run` entry goes at cutover. Times are UTC:
01:00 clipping text (not in the demo), 02:00 screenshots (when switched on and Chromium works), 03:00 expired
uploads, 03:30 expired remembered devices, 04:00 expired invites, 04:30 old sessions, cached values and finished
jobs. A time that passes while the server is down is not made up, as with cron. In maintenance mode no task starts
and no job is taken; one already running finishes.

## Public demo (`KLOG_DEMO=true`)

Never set this on a family's server: a reset deletes every memory, account and file.

- `serve` resets the demo at every start, so the demo's deploy script only needs to restart the daemon, which
  `deploy.sh` does. It also resets on `KLOG_DEMO_RESET_CRON` (default every two hours).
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

## Mail

Klog hands its mail to an SMTP server: a provider's, or one on the same machine. For its own, a server needs outgoing
port 25 (many hosts block it) and a name of its own. Here `example.com` is the domain of `KLOG_MAIL_FROM` and
`mail.example.com` the server.

1. **The name.** An A record `mail.example.com` with the server's address, and the address's reverse record (PTR)
   with the same name. At DigitalOcean the PTR is the droplet's name: rename the droplet, and never rename it again.
   Behind Cloudflare the A record must not be proxied, so it shows the server's address to everybody.
2. **The programs.** `apt-get install --no-install-recommends postfix opendkim opendkim-tools`, then
   `opendkim-genkey -b 2048 -d example.com -s klog -D /etc/dkimkeys`, and make the key file `opendkim`'s, mode 600.
3. `/etc/opendkim.conf`:

   ```ini
   Syslog yes
   Mode s
   Canonicalization relaxed/simple
   Domain example.com
   Selector klog
   KeyFile /etc/dkimkeys/klog.private
   OversignHeaders From
   Socket inet:8891@127.0.0.1
   UserID opendkim
   ```

4. `/etc/postfix/main.cf`. It takes mail from this machine only, and gives up after a day, since a sign-in code is
   worthless by then:

   ```ini
   compatibility_level = 3.6
   myhostname = mail.example.com
   myorigin = $myhostname
   mydestination = $myhostname, localhost
   inet_interfaces = loopback-only
   inet_protocols = ipv4
   mynetworks = 127.0.0.0/8
   smtpd_relay_restrictions = permit_mynetworks, reject
   alias_maps = hash:/etc/aliases
   alias_database = hash:/etc/aliases
   smtpd_tls_security_level = none
   smtp_tls_security_level = may
   smtp_tls_CAfile = /etc/ssl/certs/ca-certificates.crt
   maximal_queue_lifetime = 1d
   bounce_queue_lifetime = 1d
   virtual_alias_domains = example.com
   virtual_alias_maps = regexp:/etc/postfix/klog-bounces
   smtpd_milters = inet:127.0.0.1:8891
   non_smtpd_milters = $smtpd_milters
   milter_default_action = accept
   ```

   `/etc/postfix/klog-bounces` has one line, `/@example\.com$/ forge@mail.example.com`: mail that comes back lands in
   `/var/mail/forge`. That goes for everything sent to the domain, so if one of Klog's users or
   the maintainer has an address there, leave out both `virtual_alias_` lines. A line `root: /dev/null` in `/etc/aliases` (then `newaliases`) drops the reports of cron.
5. **DNS**, TXT records: `example.com` with `v=spf1 ip4:ADDRESS -all` (a domain may have only one SPF record: if it
   has one, for another sender, add `ip4:ADDRESS` to that one), `mail.example.com` with `v=spf1 a -all`,
   `klog._domainkey.example.com` with the key of `/etc/dkimkeys/klog.txt`, and `_dmarc.example.com` with
   `v=DMARC1; p=quarantine`.
6. `systemctl restart opendkim postfix` (a reload is not enough for the addresses they listen on).
7. In `klog.env`: `KLOG_MAIL_TRANSPORT=smtp`, `KLOG_SMTP_HOST=127.0.0.1`, `KLOG_SMTP_PORT=25`, `KLOG_SMTP_TLS=none`,
   no username and no password. Restart the daemon and sign in with a mailed code.

`mailq` shows what waits, `journalctl -t postfix/smtp` (as root) what became of a mail. A new server has no
reputation: iCloud took the first mails into the inbox, Gmail put them in spam although every check passed. There a
filter for the sender, "Never send it to Spam", helps.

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
the older schema unchanged. `deploy.sh` does this itself.

klog's database is small and can be copied while it runs. The media are large and nearly always only added to:
deleting a memory on the site keeps its files, `klog memories delete` removes them.

**Every night.** A copy on the same disk does not survive the disk, so `backup-nightly.sh` copies the database and
the new media files to an S3 bucket too, and mails `KLOG_MAINTAINER_EMAIL` when it fails (set it: the
address on the settings page is not enough, and without it the script stops). It needs
the `aws` command and a mail server on this machine (see "Mail"). It keeps 30 days of database copies in `backups/`
and deletes nothing in the bucket. The database goes up last: every file that a copy in the bucket names is there.

```sh
cp $APP/go/deploy/backup-nightly.sh /home/forge/klog/ && cd /home/forge/klog &&
touch backup.env && chmod 600 backup.env && nano backup.env && bash backup-nightly.sh
```

`backup.env`, with a key that reaches only this bucket (`BACKUP_ENDPOINT` only for a store that is not Amazon's):

```ini
BACKUP_TARGET=s3://BUCKET/klog
BACKUP_ENDPOINT=https://REGION.digitaloceanspaces.com
AWS_ACCESS_KEY_ID=...
AWS_SECRET_ACCESS_KEY=...
AWS_DEFAULT_REGION=us-east-1
```

See `backup ok: ...`. Then Forge, the server, Scheduler, new job: command `bash /home/forge/klog/backup-nightly.sh`,
user `forge`, custom, `30 4 * * *`. The script on the server is a copy: a deploy does not change it.

A copy of the whole `klog.env`, with `KLOG_SECRET`, goes in your password manager. If `backup.env` is lost with the
server, make a new key for the bucket at its provider and write the file again.

To put data back from the bucket, download it into a new folder. That folder is the `COPY` below:

```sh
(umask 077 && set -a && . /home/forge/klog/backup.env && mkdir -p COPY/backups COPY/media &&
s3() { aws ${BACKUP_ENDPOINT:+--endpoint-url "$BACKUP_ENDPOINT"} s3 "$@" --only-show-errors; } &&
s3 cp "$BACKUP_TARGET/database/nightly-DATE.sqlite" COPY/backups/ && s3 sync "$BACKUP_TARGET/media" COPY/media && echo OK)
```

**A full, consistent copy** (before any risky change):

```sh
cd /home/forge/klog && ./klog --env-file=klog.env backup --media backups/full-$(date -u +%Y-%m-%d)
```

It takes almost no room (the files are linked, not copied). It never writes over an existing one.

### Putting data back

Each block below is one command: a line that fails stops the rest. Stop the daemon in Forge first, and start it only
after the block has printed `OK`. **A block that prints nothing at all changed nothing**: klog is still running (the
first line asks for the data folder's lock), or the second line names a backup that does not exist.

**Putting the database back**, with the file's date:

```sh
cd /home/forge/klog && flock -n data/klog.lock true &&
b=backups/nightly-DATE.sqlite && [ -f "$b" ] &&
old=data/replaced-$(date -u +%Y%m%dT%H%M%SZ) && mkdir "$old" &&
find data -maxdepth 1 -name 'klog.sqlite*' -exec mv -t "$old" {} + &&
cp "$b" data/klog.sqlite && chmod 600 data/klog.sqlite && echo OK
```

Everything written after that copy is gone.

**Putting everything back from a full copy on the server.** **Everything written since that copy was made is
lost**, photos and videos too, so look first whether the next way has something newer.

```sh
cd /home/forge/klog && flock -n data/klog.lock true &&
b=backups/full-DATE && [ -d "$b" ] &&
mv data data.broken-$(date -u +%Y%m%dT%H%M%SZ) &&
cp -a "$b" data && chmod 700 data && echo OK
```

**Putting everything back from the copies off the server** (a new server or a lost disk). This needs the newest
`nightly-*.sqlite`, the copy of `media` and your saved copy of `klog.env`. Everything written after those copies were
made is gone, and so are unfinished uploads. Tried on a Mac with made-up data, **not** on a server.

1. On a new server, create the site in Forge. Install the packages under "Media tools" and "Screenshots", see that
   the port in `KLOG_LISTEN` is free, and that `sudo` allows what "Deploying" lists without a password.
2. Put back the settings file. Do not make a new secret: the data opens only with the `KLOG_SECRET` it was written
   with.

   ```sh
   mkdir -p /home/forge/klog && mkdir -m 700 /home/forge/klog/data &&
   cd /home/forge/klog && (umask 077 && touch klog.env) && nano klog.env   # paste your saved copy
   ```

3. Get the program:

   ```sh
   git clone https://github.com/diegovogel/klog.git /home/forge/klog-source &&
   KLOG_INSTALL_ONLY=true bash /home/forge/klog-source/go/deploy/deploy.sh
   ```

4. Put the data in place. `COPY` is the folder that holds your two copies, `backups/` and `media/`:

   ```sh
   cd /home/forge/klog &&
   c=COPY && [ -f "$c/backups/nightly-DATE.sqlite" ] && [ -d "$c/media" ] &&
   [ ! -e data/klog.sqlite ] && [ ! -e data/media ] &&
   mkdir -p -m 700 data && cp "$c/backups/nightly-DATE.sqlite" data/klog.sqlite && cp -a "$c/media" data/media &&
   chmod 700 data data/media && chmod 600 data/klog.sqlite && echo OK
   ```

   If it was cut off, or prints nothing because an earlier try left files: run `mv data data.partial && mkdir -m 700
   data` there, then the block again.

5. Create the daemon ("The daemon"), set up nginx (`nginx-klog.conf`) and the deploy script ("Deploying"; the steps
   in Forge are in the runbook, "Pieces both sites use"), and set up the backups again.
6. Sign in with two-factor on: a recovery code or the authenticator app. An error page there means `KLOG_SECRET` is
   not the one the data was written with.
