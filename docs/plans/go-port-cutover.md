# Go port: cutover runbook

How to move the two Klog sites from PHP to the Go program. Do the **demo** first and leave it running for at least
two weeks, then **production** (plan, "Cutover"). Server background is in `go/deploy/README.md`.

## Words and placeholders

- **klog**: the Go program. One file, no PHP, no Composer, no queue worker, no cron entry.
- **Daemon**: a Forge "background process". Supervisor keeps klog running, as it keeps your queue worker running.
- **Data folder**: `/home/forge/klog/data`. The database, the media and the uploads in progress.
- `DOMAIN`: the site's folder name under `/home/forge`. `ID`: the number Forge gives the daemon.
- `APP`: where the PHP code is. Set it once in every new SSH session, as the `forge` user:
  `APP=/home/forge/DOMAIN/current` (a site without zero-downtime deployments: `APP=/home/forge/DOMAIN`).
- `php`: the PHP your deploy script uses. On a Forge server it may have to be `php8.5`.

A step marked **not tried** was written from documentation or from the code and never run. Read what it prints
before going on.

## What was tried

On 2026-12-23, with made-up data: the PHP site from this repository in a zero-downtime folder layout on a Mac
(shared `.env` and `storage`, `current` a link), klog in an Ubuntu 24.04 container (arm64). The real import, signing
in with an imported password, a recovery code and a mailed code, a memory written after the switch, both ways back to
PHP, the backups and both restores, the demo start, and the nginx edit in front of klog with nginx 1.30.

Not tried anywhere: Forge, `sudo`, a real supervisor, the two servers, amd64, `apt`, Google Chrome on Linux, a real
release download on a server, real iPhone files, a real mail provider.

## How long the site is down

From `php artisan down` (step C3) until nginx points at klog (C10). The program's part is the backup and the import:
with 2 GB of media on a fast Mac, files already in memory, they took 2 and 3 seconds. A small server's disk is many
times slower, so expect minutes for a few GB. The rest is you, clicking in Forge. Plan 30 minutes.

After the switch every user signs in again, on every device, and passes two-factor once.

---

# Settings: from PHP's `.env` to `klog.env`

klog reads one file, `/home/forge/klog/klog.env`, mode 600. Copy the values from the site's `.env` (Forge, the
site's Environment editor) by this table.

Rules of the file: `KEY=VALUE`, one per line, `#` only at the start of a line. Nothing is filled in: write the real
name where PHP has `"${APP_NAME}"`. Where PHP has `null` or nothing, leave the line out. Double quotes around a
whole value are removed and may be left out. **Single quotes are kept as part of the value: delete them** when you
copy from `.env`, and no backslash escapes are read. An unknown `KLOG_` name, or any other name, stops klog with a
message.

## Settings with a counterpart

| PHP `.env` | `klog.env` | Note |
|---|---|---|
| `APP_NAME` | `KLOG_APP_NAME` | Unset in both: PHP says `Laravel`, klog says `Klog` |
| `APP_URL` | `KLOG_URL` | The address people type, `https://...`, no path |
| `SESSION_LIFETIME` | `KLOG_SESSION_LIFETIME` | Minutes |
| `SESSION_SECURE_COOKIE` | `KLOG_SESSION_SECURE_COOKIE` | The import prints the line to use |
| `BCRYPT_ROUNDS` | `KLOG_BCRYPT_COST` | 10 to 15 |
| `LOG_LEVEL` | `KLOG_LOG_LEVEL` | `debug`, `info`, `warn` or `error`. Use `info` |
| `HEALTH_CHECK_ENABLED` | `KLOG_HEALTH_CHECK` | Must be `true`: the deploy script needs it |
| `MAIL_MAILER` | `KLOG_MAIL_TRANSPORT` | `smtp` or `log` only. **Unset means `log` in PHP but `smtp` in klog**, so write it. For `ses`, `postmark`, `resend` or `sendmail`, use that provider's SMTP login |
| `MAIL_HOST`, `MAIL_PORT` | `KLOG_SMTP_HOST`, `KLOG_SMTP_PORT` | |
| `MAIL_USERNAME`, `MAIL_PASSWORD` | `KLOG_SMTP_USERNAME`, `KLOG_SMTP_PASSWORD` | |
| `MAIL_SCHEME` | `KLOG_SMTP_TLS` | `smtps`: `implicit`. Anything else: leave it out (`auto`) |
| `MAIL_URL` | the five `KLOG_SMTP_*` above | Split it by hand |
| `MAIL_FROM_ADDRESS` | `KLOG_MAIL_FROM` | Required with `smtp` |
| `MAIL_FROM_NAME` | `KLOG_MAIL_FROM_NAME` | |
| `MAINTAINER_EMAIL` | `KLOG_MAINTAINER_EMAIL` | Never on the demo |
| `TWO_FACTOR_REMEMBER_DAYS` | `KLOG_TWO_FACTOR_REMEMBER_DAYS` | The settings page still overrides it |
| `UPLOAD_CHUNK_SIZE` | `KLOG_UPLOAD_CHUNK_SIZE` | Bytes in both |
| `UPLOAD_MAX_FILE_SIZE` | `KLOG_UPLOAD_MAX_FILE_SIZE` | **PHP is in MB, klog in bytes**: multiply by 1048576 |
| `UPLOAD_SESSION_TTL` | `KLOG_UPLOAD_SESSION_TTL` | Hours |
| `IMAGE_MAX_DIMENSION`, `IMAGE_QUALITY` | `KLOG_IMAGE_MAX_DIMENSION`, `KLOG_IMAGE_QUALITY` | |
| `VIDEO_MAX_DIMENSION`, `VIDEO_CRF`, `VIDEO_PRESET` | `KLOG_VIDEO_MAX_DIMENSION`, `KLOG_VIDEO_CRF`, `KLOG_VIDEO_PRESET` | |
| `FFMPEG_PATH`, `FFPROBE_PATH` | `KLOG_FFMPEG_PATH`, `KLOG_FFPROBE_PATH` | Leave out if unset |
| `SCREENSHOTS_NO_SANDBOX` | `KLOG_CHROMIUM_NO_SANDBOX` | Leave out. PHP's default is `true`, klog's is `false`: keep the sandbox |
| `IS_DEMO` | `KLOG_DEMO` | `true` on the demo only. **Never on production: a reset deletes everything** |
| `DEMO_EMAIL`, `DEMO_PASSWORD`, `DEMO_RESET_CRON` | `KLOG_DEMO_EMAIL`, `KLOG_DEMO_PASSWORD`, `KLOG_DEMO_RESET_CRON` | |
| `DEMO_TRUSTED_PROXIES` | `KLOG_TRUSTED_PROXIES` | Write `127.0.0.1/32,::1/128,` and then PHP's list: nginx itself connects from 127.0.0.1 |

PHP's upload limits are not in `.env` (they are PHP-FPM settings, 64 MB on the server). klog's
`KLOG_MAX_REQUEST_SIZE` and `KLOG_UPLOAD_PART_MAX_SIZE` default to the same: leave them out.

## Settings klog needs that PHP does not have

| `klog.env` | Value |
|---|---|
| `KLOG_DATA_DIR` | `/home/forge/klog/data` |
| `KLOG_SECRET` | New: `openssl rand -base64 32`. **Save it in your password manager.** Without it the two-factor secrets in a backup cannot be read. Do not reuse `APP_KEY` |

Leave out unless you need them: `KLOG_LISTEN` (`127.0.0.1:8080`), `KLOG_PREVIOUS_SECRETS` (empty),
`KLOG_TRUSTED_PROXIES` (production: nginx on this server), `KLOG_SPOOL_DISK_BUDGET`, `KLOG_BODY_MEMORY_BUDGET`,
`KLOG_CHROMIUM_PATH` (klog finds Google Chrome by itself).

## PHP settings with no counterpart

Do not copy these. The import reads `APP_KEY`, `APP_PREVIOUS_KEYS`, `SESSION_SECURE_COOKIE` and `DB_DATABASE` from
PHP's `.env` by itself, so leave that file where it is.

- App: `APP_KEY`, `APP_PREVIOUS_KEYS`, `APP_ENV`, `APP_DEBUG`, `APP_LOCALE`, `APP_FALLBACK_LOCALE`,
  `APP_FAKER_LOCALE`, `APP_MAINTENANCE_DRIVER`, `APP_MAINTENANCE_STORE`, `PHP_CLI_SERVER_WORKERS`
- Database (klog is SQLite in its data folder): `DB_CONNECTION`, `DB_DATABASE`, `DB_URL`, `DB_HOST`, `DB_PORT`,
  `DB_USERNAME`, `DB_PASSWORD`, `DB_SOCKET`, `DB_CHARSET`, `DB_COLLATION`, `DB_FOREIGN_KEYS`, `DB_ENCRYPT`,
  `DB_SSLMODE`, `DB_TRUST_SERVER_CERTIFICATE`, `MYSQL_ATTR_SSL_CA`
- Sessions and sign-in: `SESSION_DRIVER`, `SESSION_ENCRYPT`, `SESSION_PATH`, `SESSION_DOMAIN`, `SESSION_COOKIE`,
  `SESSION_SAME_SITE`, `SESSION_HTTP_ONLY`, `SESSION_EXPIRE_ON_CLOSE`, `SESSION_PARTITIONED_COOKIE`,
  `SESSION_CONNECTION`, `SESSION_STORE`, `SESSION_TABLE`, `AUTH_GUARD`, `AUTH_MODEL`, `AUTH_PASSWORD_BROKER`,
  `AUTH_PASSWORD_RESET_TOKEN_TABLE`, `AUTH_PASSWORD_TIMEOUT`
- Queue, cache, files: `QUEUE_CONNECTION`, `QUEUE_FAILED_DRIVER`, `DB_QUEUE`, `DB_QUEUE_CONNECTION`,
  `DB_QUEUE_RETRY_AFTER`, `DB_QUEUE_TABLE`, `CACHE_STORE`, `CACHE_PREFIX`, `DB_CACHE_CONNECTION`,
  `DB_CACHE_LOCK_CONNECTION`, `DB_CACHE_LOCK_TABLE`, `DB_CACHE_TABLE`, `FILESYSTEM_DISK`, `BROADCAST_CONNECTION`
- Services Klog does not use: `REDIS_CLIENT`, `REDIS_HOST`, `REDIS_PASSWORD`, `REDIS_PORT`, `REDIS_URL`,
  `REDIS_USERNAME`, `REDIS_DB`, `REDIS_CACHE_DB`, `REDIS_CLUSTER`, `REDIS_PREFIX`, `REDIS_PERSISTENT`,
  `REDIS_MAX_RETRIES`, `REDIS_BACKOFF_ALGORITHM`, `REDIS_BACKOFF_BASE`, `REDIS_BACKOFF_CAP`, `REDIS_CACHE_CONNECTION`,
  `REDIS_CACHE_LOCK_CONNECTION`, `REDIS_QUEUE`, `REDIS_QUEUE_CONNECTION`, `REDIS_QUEUE_RETRY_AFTER`,
  `MEMCACHED_HOST`, `MEMCACHED_PORT`, `MEMCACHED_USERNAME`, `MEMCACHED_PASSWORD`, `MEMCACHED_PERSISTENT_ID`,
  `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_DEFAULT_REGION`, `AWS_BUCKET`, `AWS_ENDPOINT`, `AWS_URL`,
  `AWS_USE_PATH_STYLE_ENDPOINT`, `DYNAMODB_CACHE_TABLE`, `DYNAMODB_ENDPOINT`, `BEANSTALKD_QUEUE`,
  `BEANSTALKD_QUEUE_HOST`, `BEANSTALKD_QUEUE_RETRY_AFTER`, `SQS_PREFIX`, `SQS_QUEUE`, `SQS_SUFFIX`,
  `POSTMARK_API_KEY`, `POSTMARK_MESSAGE_STREAM_ID`, `RESEND_API_KEY`, `SLACK_BOT_USER_DEFAULT_CHANNEL`,
  `SLACK_BOT_USER_OAUTH_TOKEN`
- Logging and mail extras (klog writes one log, and always mails errors): `LOG_CHANNEL`, `LOG_STACK`,
  `LOG_DEPRECATIONS_CHANNEL`, `LOG_DEPRECATIONS_TRACE`, `LOG_DAILY_DAYS`, `LOG_PAPERTRAIL_HANDLER`,
  `PAPERTRAIL_URL`, `PAPERTRAIL_PORT`, `LOG_SLACK_WEBHOOK_URL`, `LOG_SLACK_USERNAME`, `LOG_SLACK_EMOJI`,
  `LOG_STDERR_FORMATTER`, `LOG_SYSLOG_FACILITY`, `MAIL_EHLO_DOMAIN`, `MAIL_LOG_CHANNEL`, `MAIL_SENDMAIL_PATH`

## Writing the file

```sh
mkdir -p /home/forge/klog
mkdir -m 700 /home/forge/klog/data
cd /home/forge/klog
(umask 077 && touch klog.env)
(printf 'KLOG_SECRET=%s\n' "$(openssl rand -base64 32)" >> klog.env)
nano klog.env          # add the other lines
grep KLOG_SECRET klog.env   # copy it into your password manager
```

For production it looks like this (every value is an example):

```ini
KLOG_APP_NAME=Klog
KLOG_URL=https://example.com
KLOG_DATA_DIR=/home/forge/klog/data
KLOG_SECRET=(the generated line)
KLOG_HEALTH_CHECK=true
KLOG_MAIL_TRANSPORT=smtp
KLOG_SMTP_HOST=smtp.example.com
KLOG_SMTP_PORT=587
KLOG_SMTP_USERNAME=user
KLOG_SMTP_PASSWORD=password
KLOG_MAIL_FROM=klog@example.com
KLOG_MAIL_FROM_NAME=Klog
KLOG_MAINTAINER_EMAIL=you@example.com
```

The demo has `KLOG_DEMO=true`, `KLOG_TRUSTED_PROXIES=...`, usually `KLOG_MAIL_TRANSPORT=log`, and no
`KLOG_MAINTAINER_EMAIL`.

---

# Before both

1. Merge the port's last pull requests to `main`. A release is made only for the last commit of each push to `main`.
2. GitHub, repository Settings: switch on **immutable releases** (see "Questions for you").
3. Rehearse on a copy of production's data on your own machine: `go-port-manual-qa.md`, "Setup" and section A, then
   the rest of it. This is the step that finds bad data (the import lists it) while nothing is at stake. At the end,
   prove the mail settings, which nothing else does before the site has switched (the demo only logs its mail): put
   production's `KLOG_SMTP_*` and `KLOG_MAIL_*` lines in the rehearsal's settings, start klog again, invite an
   address of your own from Settings, see the mail arrive, then put the mail catcher back.
4. In GitHub, Releases: check that there is a release `go-<id of the newest commit on main>` with
   `klog-linux-amd64` and `SHA256SUMS`. If not, look at the "Release" workflow. **Not tried**: the workflow first
   runs after the merge.

---

# Server preparation (both sites, the site stays up)

Do these on the server before the day. Nothing here changes the PHP site.

**S1. Packages.** `apt-get update` must finish without errors. Fix any repository that fails it first. **Not tried.**

```sh
sudo apt-get update
sudo apt-get install --no-install-recommends ffmpeg libheif-examples libheif-plugin-libde265 util-linux curl git
sudo apt-mark manual libheif-plugin-libde265
```

For screenshots, add Google's apt repository [as Google describes](https://www.google.com/linuxrepositories/), then:

```sh
sudo apt-get update
sudo apt-get install google-chrome-stable fonts-noto-color-emoji
```

Add that repository to unattended-upgrades, so the browser stays patched. **Not tried.** On the demo you can skip
Chrome: the demo never takes screenshots.

**S2. Port.** `ss -ltn | grep ':8080 '` should print nothing. If something listens there, pick another port, set
`KLOG_LISTEN=127.0.0.1:PORT`, and use the same port in nginx. **Not tried.**

**S3. `klog.env`.** Follow "Settings" above.

**S4. The program.** Install it without starting anything:

```sh
KLOG_INSTALL_ONLY=true bash $APP/go/deploy/deploy.sh
```

See `deploy: ok: ... is installed`. If it says it cannot tell which commit, give it one:
`KLOG_COMMIT=<full id from GitHub> KLOG_INSTALL_ONLY=true bash $APP/go/deploy/deploy.sh`.
**Not tried on a server** (the script's tests run it against a local release server).

**S5. Check the settings.**

```sh
cd /home/forge/klog && ./klog --env-file=klog.env config check
```

See every setting, secrets hidden, and a last line `nginx client_max_body_size 68157440;`. Read the list once.

Run **no other klog command** on the data folder before the import: it must be empty, and several commands leave
folders in it.

**S6. Prove that the deploy can restart the daemon.**

```sh
sudo -n supervisorctl status
sudo -n -l
```

See the list of processes, with **no password prompt**, then the rules of `sudo`: one without a password has to
cover `supervisorctl` with `status`, `pid`, `restart`, `stop` and `start`. If either command says a password is
required, or a rule allows only some of the five, stop here: the deploy script cannot work, and the fix is a change
to the server's sudo rules, which is your decision. D4 runs all five on the demo. **Not tried.**

**S7. Write down** (you need them to go back): the PHP scheduler job's command, user and frequency; the queue worker
daemon's settings; the whole deploy script; the whole nginx configuration (Forge, "Edit Nginx configuration").

---

# Pieces both sites use

## The daemon

Forge, the server, Background processes, new:

| Field | Value |
|---|---|
| Name | `klog` |
| Command | `/usr/bin/env GOMEMLIMIT=400MiB /home/forge/klog/klog --env-file=/home/forge/klog/klog.env serve` |
| Working directory | `/home/forge/klog` |
| User | `forge` |
| Processes | `1` |
| Start seconds | `60` |
| Stop seconds | `60` |
| Stop signal | `SIGTERM` |

`400MiB` must be written exactly so: `400M` stops klog at start. Forge names it `daemon-ID`; write the number down.
Creating it starts klog. Forge may show it as starting for a minute. **Not tried in Forge.**

Check:

```sh
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8080/up     # 200
tail -20 /home/forge/.forge/daemon-ID.log
```

In the log: `listening on http://127.0.0.1:8080`, and a `Media conversion` line that says
`image engine: libheif; avif: ok; zscale: true`. A warning that the Chromium check failed is expected without
Chrome. Also check `/etc/supervisor/conf.d/daemon-ID.conf` shows `stopwaitsecs=60` (**not tried**).

## nginx

Forge, the site, "Edit Nginx configuration". Tried with a local nginx and a file made to look like Forge's, **not**
with a real Forge file. Inside `server { }`:

1. Delete the lines `root ...;`, `index ...;`, `error_page 404 /index.php;` and any `client_max_body_size ...;`
   (nginx refuses two).
2. Delete the blocks `location / { try_files ... }`, `location = /favicon.ico`, `location = /robots.txt` and
   `location ~ \.php$`. If the two small ones stay, the icon answers 404.
3. Paste in everything from `go/deploy/nginx-klog.conf` that is not a comment.
4. Keep everything else: `listen`, `server_name`, the `ssl_` lines, every `include`, `add_header`, the log lines and
   `location ~ /\.(?!well-known)`.
5. Save. Forge tests the file and reloads. If it refuses it, nothing changes.

Check: `https://DOMAIN/login` shows the sign-in page with its styling, and
`curl -s -o /dev/null -w '%{http_code}\n' https://DOMAIN/favicon.ico` says `200`.

If Forge issued the certificate (Let's Encrypt), renew it once by hand in Forge on the demo after this change.
A renewal that fails would otherwise show weeks later. **Not tried.**

## The deploy script

Replace the site's deploy script with this (zero-downtime site), using your daemon's number:

```sh
$CREATE_RELEASE()

cd $FORGE_RELEASE_DIRECTORY

$ACTIVATE_RELEASE()

KLOG_DAEMON=daemon-ID bash go/deploy/deploy.sh || exit 1
```

Keep your current script's lines that create the release and change into it, as they are. Remove every Composer, npm
and `artisan` line and `$RESTART_QUEUES()`. A site without zero-downtime deployments keeps its `cd` and `git pull`
lines and ends with the same last line. **Not tried in Forge.**

Then press **Deploy Now**. See `deploy: ok: <commit> is running`, more than a minute after the restart. With
`deploy: FAILED: ...` the line says whether klog was changed. **The PHP release has been replaced by then either
way**, so from here the way back to PHP is the one under "Deploy script changed". If it cannot tell which commit,
the release folder has no git data: stop and have the script fixed.

From now on a push to `main` deploys klog. To go back to an older klog, run
`KLOG_COMMIT=<full id> KLOG_DAEMON=daemon-ID bash $APP/go/deploy/deploy.sh` with an id that GitHub lists under
Releases (`go/deploy/README.md`, "Deploying").

---

# Part 1: the demo

The demo's data is thrown away anyway, so nothing is imported for real. It is the rehearsal for everything else.

**D1.** Do the server preparation S1 to S7.

**D2.** Turn off **Push to deploy** for the site, so that no deploy of PHP runs during the next steps.

**D3. Rehearse the import on the demo's own data** (the demo is down for a few minutes):

```sh
cd $APP && php artisan down
```

In Forge, **stop** the queue worker daemon. Then:

```sh
ps -eo pid,args | grep '[a]rtisan'     # nothing from this site
mkdir -m 700 /home/forge/klog/rehearsal
cd /home/forge/klog && ./klog --env-file=klog.env import-laravel --from=$APP --to=/home/forge/klog/rehearsal
```

See `Import complete.` Then start the queue worker again and `cd $APP && php artisan up`. The folder
`/home/forge/klog/rehearsal` is a copy of demo data: delete it when you like.

**D4.** Create the daemon ("The daemon"). klog fills the empty data folder with the demo family by itself. Then
prove the rest of what the deploy script asks of `sudo`, with the name that `status` prints:

```sh
sudo -n supervisorctl status 'daemon-ID:*'
sudo -n supervisorctl pid daemon-ID:daemon-ID_00     # a number
sudo -n supervisorctl restart 'daemon-ID:*'
sudo -n supervisorctl stop 'daemon-ID:*'
sudo -n supervisorctl start 'daemon-ID:*'
```

None may ask for a password. **Not tried.**

**D5.** Change nginx ("nginx").

**D6. Check in a browser:** "Enter demo" signs you in; the feed shows the family with photos; write a memory with a
phone photo (iPhone, HEIC) and one with a short video: each shows "Processing ..." and then the picture or player;
an upload over 25 MB is refused; a settings change says it is disabled in the demo.

**D7.** Change the deploy script and Deploy Now ("The deploy script"). Turn **Push to deploy** back on. Push to
deploy now deploys klog. The demo needs no `demo:reset` line: klog resets at every start.

**D8.** Forge: delete the demo's PHP scheduler job, and **stop** the PHP queue worker daemon (D3 started it again).
Delete that PHP queue worker in two weeks. klog's daemon stays.

**D9.** Watch it for two weeks ("The first two weeks"). Also see that it resets on its schedule.

To go back: "Going back to PHP". Nothing on the demo is worth saving.

---

# Part 2: production

## Before the day

**P1.** Server preparation S1 to S7.

**P2. Disk space.** The day makes two more copies of the media (a backup and klog's own):

```sh
du -sh /home/forge/DOMAIN/storage
df -h /home/forge
```

Free space must be well over twice the size.

**P3. Search letters (register D154).** `php -r 'echo PCRE_VERSION, PHP_EOL;'`. See "Questions for you".

**P4.** Check that the release you will install (C7) has run on the demo for two weeks without trouble.

## The day

**C1.** Close Klog's tabs and the installed app on your devices. Tell the other users. Have a recovery code (or your
authenticator app) at hand: should no mail arrive at C11, that is how you get in.

**C2.** Forge, the site: turn off **Push to deploy**.

**C3.** `cd $APP && php artisan down`. The site now shows "503".

**C4.** Forge: **stop** the queue worker daemon (do not delete it). The scheduler job may stay: Laravel runs no task
while the site is down.

**C5.** `ps -eo pid,args | grep '[a]rtisan'` prints nothing that belongs to this site. If a screenshot or fetch is
still running, wait for it.

**C6. Back up PHP's data.** This archive is what the site was before klog.

```sh
B=/home/forge/klog/php-backup-$(date -u +%Y%m%dT%H%M%SZ) &&
mkdir -m 700 "$B" &&
tar -C /home/forge/DOMAIN -cf "$B/site.tar" .env storage &&
tar -tf "$B/site.tar" | grep -E '^(\.env|storage/database\.sqlite)$'
```

The last line shows both names. If your `.env` sets `DB_DATABASE` outside `storage`, copy that file too. **Download
the archive to your own machine** before going on. It holds `APP_KEY` and every memory: treat it like the site.

**C7. Install the release, then import.** The program from S4 may be weeks old, and it is the one that imports and
first serves. Put the one the demo runs in its place: `./klog version` on the demo server says which. With no klog
daemon yet, removing the `klog` link lets the install run again.

```sh
cd /home/forge/klog && rm -f klog &&
KLOG_COMMIT=<the demo's commit> KLOG_INSTALL_ONLY=true bash $APP/go/deploy/deploy.sh &&
./klog version
```

See that id in the output. Then import:

```sh
cd /home/forge/klog && ./klog --env-file=klog.env import-laravel --from=$APP --to=/home/forge/klog/data
```

**C8. Read the report.**

- The last line is `Import complete.` Anything else: do not start klog (see below).
- "Rows (Laravel, Go)": the two numbers are equal in every line without a note.
- "Files copied and verified": the number of your files.
- The first lines name the database that was read. It must be the site's.
- If the report prints `KLOG_SESSION_SECURE_COOKIE=...`, add that line to `klog.env`.
- "Files no row names", "Content that fails the stored-content check" and "Incomplete upload sessions" are for
  reading, not failures. A memory with an odd `memory_date` is listed: the report says how to fix it.

If it failed, fix what it says, then put the half-made folder aside and import again:

```sh
mv /home/forge/klog/data /home/forge/klog/data.failed-$(date -u +%Y%m%dT%H%M%SZ) &&
mkdir -m 700 /home/forge/klog/data
```

"is not empty" or "already has a database" means the same: something is in the folder already.

**C9.** Create the daemon ("The daemon"). Check `/up` and the log.

**C10.** Change nginx ("nginx"). **The site is up again.**

**C11. Check, in a browser.** Stop at the first failure and read "Going back to PHP".

1. Sign in with your usual password. The two-factor code arrives by mail (this proves the mail settings). An
   account with an authenticator app uses the app as before. A recovery code also works. If no mail arrives, sign in
   with a recovery code, correct the mail settings in `klog.env` and restart the daemon.
2. The feed shows your newest memories. Page to the oldest: it opens, photos show, a video plays and can be moved
   forward, a voice memo plays.
3. Search for a word you know.
4. Write a test memory with an iPhone photo, a video over 100 MB and a link. Photo and video go from "Processing"
   to shown. Delete the memory.
5. Settings: the maintainer address and the users are right. Press **Check Chromium**.
6. Forge: restart the daemon. Reload the page: you are still signed in.
7. `grep -c '"level":"ERROR"' /home/forge/.forge/daemon-ID.log` says `0`.

The longer check is `go-port-manual-qa.md`, sections B, C, G, H, J and L. It was written for a copy of the data: on
the real site, delete what you create and skip what you would not want to undo.

**C12.** Change the deploy script and Deploy Now ("The deploy script").

**C13.** Turn **Push to deploy** back on.

**C14.** Set up backups ("Backups").

**C15.** Forge: delete the PHP scheduler job (you wrote it down in S7). Keep the PHP queue worker daemon stopped,
and delete it after two quiet weeks.

Leave the PHP site's folder, its `.env` and `storage` as they are until you have decided to stay. klog never writes
there.

---

# Going back to PHP

PHP's data was not changed by any step. **Whatever was written in klog after the switch is not in PHP**: memories,
uploads, new users, changed passwords and two-factor settings. Before going back, open klog's feed and save what you
want to keep by hand (text, photos, videos). klog's data folder stays on the server either way.

Find your point:

**Before the daemon exists** (C3 to C8). Nothing is lost.

```sh
cd $APP && php artisan up
```

Start the queue worker. Turn Push to deploy on.

**Daemon created, nginx not changed** (C9). In Forge, stop the klog daemon and delete it, then do the step above.
It goes first because two apps must not both send mail and run tasks, and it is deleted because a server reboot
would start a stopped one again. The data folder stays.

**nginx changed, deploy script not** (C10, C11). The PHP code and its packages are still in `current`.

1. Forge: paste the nginx configuration you saved, and save.
2. Forge: stop the klog daemon and delete it (as above).
3. `cd $APP && php artisan up`
4. Forge: start the queue worker.
5. Open the site and sign in. Turn Push to deploy on.

**Deploy script changed** (C12 or later, also when that deploy said FAILED). `current` is now a release without
PHP's packages, and PHP would answer with an error. Build a PHP release first, while klog still serves:

1. Forge: paste the old deploy script and save. Deploy Now. It builds a PHP release as your deploys did before.
2. `ls /home/forge/DOMAIN/current/vendor` lists folders (a site without zero-downtime: `ls $APP/vendor`).
3. Then all five steps of the point above: nginx, the klog daemon, `php artisan up`, the queue worker, and sign in
   and turn Push to deploy on.
4. If you already deleted the scheduler job (C15, D8), add it again as you wrote it down.

After the PHP code has been removed from `main` (the repository cutover), "the old deploy script" must also check
out the tag `php-final`. Do that pull request only when you are sure.

**Switching again later** starts over, because the old klog data is out of date. Put it and its backups aside:

```sh
cd /home/forge/klog &&
old=before-$(date -u +%Y%m%dT%H%M%SZ) && mkdir -m 700 "$old" &&
mv data backups "$old/" && mkdir -m 700 data backups && rm -f klog good
```

Then start at C1. C7 installs the program, and C9 creates the daemon again.

---

# Backups

klog's database is small and can be copied while it runs. The media are large and nearly always only added to:
deleting a memory on the site keeps its files, `klog memories delete` removes them.

**Nightly database copy.** Make `/home/forge/klog/backup-nightly.sh`:

```sh
#!/bin/sh
set -eu
cd /home/forge/klog
./klog --env-file=klog.env backup "backups/nightly-$(date -u +%Y-%m-%d).sqlite"
find backups -maxdepth 1 -type f -name 'nightly-*.sqlite' -mtime +30 -delete
```

Forge, the server, Scheduler, new job: command `sh /home/forge/klog/backup-nightly.sh`, user `forge`, nightly.
**The Forge job is not tried.** Next day, `ls -l /home/forge/klog/backups` shows the file.

**Off the server.** A copy on the same disk does not survive the disk. Copy `/home/forge/klog/backups` and
`/home/forge/klog/data/media` somewhere else every night, with whatever you use for that. Do not let it delete on the
other side what was deleted here: an older database copy may still name those files. `KLOG_SECRET` goes in your
password manager.

**A full, consistent copy** (before any risky change):

```sh
cd /home/forge/klog && ./klog --env-file=klog.env backup --media backups/full-$(date -u +%Y-%m-%d)
```

It takes almost no room (the files are linked, not copied). It never writes over an existing one.

Each block below is one command: a line that fails stops the rest. Start the daemon only after it has printed `OK`.

**Putting the database back.** Stop the daemon in Forge, then, with the file's date:

```sh
cd /home/forge/klog &&
b=backups/nightly-DATE.sqlite && [ -f "$b" ] &&
old=data/replaced-$(date -u +%Y%m%dT%H%M%SZ) && mkdir "$old" &&
mv data/klog.sqlite* "$old/" &&
cp "$b" data/klog.sqlite && chmod 600 data/klog.sqlite && echo OK
```

Everything written after that copy is gone.

**Putting everything back from a full copy on the server.** **Everything written since that copy was made is
lost**, photos and videos too, so look first whether the next way has something newer. Stop the daemon, then:

```sh
cd /home/forge/klog &&
b=backups/full-DATE && [ -d "$b" ] &&
mv data data.broken-$(date -u +%Y%m%dT%H%M%SZ) &&
cp -a "$b" data && chmod 700 data && echo OK
```

**Putting everything back from the copies off the server** (a new server or a lost disk). This needs the newest
`nightly-*.sqlite`, the copy of `media` and `KLOG_SECRET`. Everything written after those copies were made is gone,
and so are unfinished uploads. Tried on a Mac with made-up data, **not** on a server.

1. On a new server, create the site in Forge. Do S1 to S3, with the **same** `KLOG_SECRET` in `klog.env`.
2. Get the program:

   ```sh
   git clone https://github.com/diegovogel/klog.git /home/forge/klog-source &&
   KLOG_INSTALL_ONLY=true bash /home/forge/klog-source/go/deploy/deploy.sh
   ```

3. Put the data in place. `COPY` is the folder that holds your two copies, `backups/` and `media/`:

   ```sh
   cd /home/forge/klog &&
   c=COPY && [ -f "$c/backups/nightly-DATE.sqlite" ] && [ -d "$c/media" ] &&
   [ ! -e data/klog.sqlite ] && [ ! -e data/media ] &&
   mkdir -p -m 700 data && cp "$c/backups/nightly-DATE.sqlite" data/klog.sqlite && cp -a "$c/media" data/media &&
   chmod 700 data data/media && chmod 600 data/klog.sqlite && echo OK
   ```

4. Create the daemon, change nginx and the deploy script ("Pieces both sites use"), and set up the backups again.

---

# The first two weeks

- Read every error mail. klog mails each new error to the maintainer, at most once in 15 minutes.
- Every few days: `grep '"level":"ERROR"' /home/forge/.forge/daemon-ID.log | tail`, and `df -h /home/forge`.
- After any server update: restart the daemon (the line is written at start), then see that the `Media conversion`
  line in the log still names `libheif` (or FFmpeg), `avif: ok`, `zscale: true`.
- The day after the switch: a new web clipping has its text (fetched at 01:00 UTC), and a screenshot after 02:00 UTC
  if they are on. A task that works writes nothing in the log.
- Each morning of the first week: a new nightly backup is there.
- Upload a few real photos and videos from your phone, and look at them.
- `ps -o rss,args -C klog` shows klog's memory: tens of MB. Hundreds of MB that stay are worth a look.
- After two weeks: delete the stopped PHP queue worker daemon. Keep the `site.tar` of C6 off the server for longer.

---

# Questions for you

Each has a recommendation. "Accept" means: leave klog as it is built. The register is section 0 of
`go-port-architecture.md`.

| Question | Recommendation |
|---|---|
| Install the packages of S1 on both servers, Google Chrome and the emoji font included? | Yes. Chrome from Google's repository keeps its sandbox and is patched by apt |
| Switch on GitHub's "immutable releases"? A published binary can then never be replaced, and a removed release's name cannot be used again | Yes |
| Where do the backups go off the server, and who runs them? | The nightly script above, plus whatever copies this server's files elsewhere today |
| Does the server's mail setting use something klog lacks (not SMTP)? | Check in S3; use the provider's SMTP login |
| The screenshots section of the settings page has a new design and new texts (planned difference 2) | Look at it during the local rehearsal and approve it |
| D30: does PHP's authenticator QR page work? | Leave it. klog draws its own QR code |
| D154: the server's PCRE is newer than the one Go's search letters were made with (CI has 10.47, the letters come from 10.44). Words in scripts Unicode added recently find nothing | Accept. It concerns rare characters. Changing it needs a PHP with the server's PCRE on the machine that makes the goldens |
| D156: Enter in the editor loses line breaks, in both apps | A fix is on the branch `fix/editor-line-breaks`, not merged yet. Merge it before cutover |
| The architecture promised a test run of the database code against a second SQLite driver (`modernc`). It was never built: it needs a module download | Drop the promise. CI already tests the driver that ships, on Linux |
| D112: two password changes sent at the same moment give one new session, not two | Accept |
| D113: a few odd address forms PHP mails and Go refuses | Accept, and read the import report for addresses with a non-ASCII domain |
| D46, D47: how Go reads form bodies no browser sends | Accept |
| D49 to D55, D68 to D73, D77, D79: differences for hand-edited rows, forged headers, odd files | Accept |
| D78: an address with an encoded slash gives a slightly different 404 | Accept |
| D83: pages wait while `klog search reindex` runs (under a second for a family archive) | Accept |
| D88, D93 to D96: differences in how web pages are fetched and pictured, and in error texts | Accept |
| `/index.php/...` and `/.htaccess` answer 404; public icons are sent without caching headers | Accept |
