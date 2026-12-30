#!/usr/bin/env bash
# Puts the klog of one commit on a server (README.md, "Deploying"). The Forge
# deploy script runs it as the daemon's user:
#
#   KLOG_DAEMON=daemon-ID bash go/deploy/deploy.sh || exit 1
#
# It downloads the release that GitHub Actions made of the commit, checks it
# against klog.env, copies the database, points the "klog" link at the new
# binary, restarts the daemon, and goes back when the new one is not healthy.
# It can be killed at any line: the link names the old binary or the new one,
# and a restart that has begun still ends.
#
# It never prints a value from klog.env, so what klog says goes to deploy.log
# in KLOG_HOME, not to the deploy's output.
#
# Settings, from the environment:
#   KLOG_DAEMON        the supervisor program (required, except to install)
#   KLOG_HOME          the folder of klog.env and the binaries (/home/forge/klog)
#   KLOG_COMMIT        the commit (default: the checkout this script is in)
#   KLOG_RELEASES      where the releases are (GitHub)
#   KLOG_RELEASE_WAIT  seconds to wait for the commit's release (300)
#   KLOG_HEALTH_WAIT   seconds a new server has to become healthy (150)
#   KLOG_HEALTH_STABLE seconds the new process must stay healthy (65): longer
#                      than the daemon's start seconds (60)
#   KLOG_INSTALL_ONLY  true on a server with no klog yet: fetch it, check it,
#                      link it, start nothing
set -Eeuo pipefail

changed=no
partial=

# A write that fails ends nothing: the way back must run to its end.
say() { echo "deploy: $*" || :; }
fail() {
    [ "$changed" = yes ] || set -- "$* (nothing was changed)"
    echo "deploy: FAILED: $*" >&2 || :
    exit 1
}
trap 'echo "deploy: FAILED at line $LINENO of deploy.sh" >&2' ERR
trap 'if [ -n "$partial" ]; then rm -f "$partial" "$partial.sum"; fi' EXIT

home=${KLOG_HOME:-/home/forge/klog}
daemon=${KLOG_DAEMON:-}
commit=${KLOG_COMMIT:-}
releases=${KLOG_RELEASES:-https://github.com/diegovogel/klog/releases/download}
release_wait=${KLOG_RELEASE_WAIT:-300}
health_wait=${KLOG_HEALTH_WAIT:-150}
health_stable=${KLOG_HEALTH_STABLE:-65}
install_only=${KLOG_INSTALL_ONLY:-false}

# Not Forge's FORGE_DEPLOY_COMMIT: it is a label, not proof of what was checked
# out.
if [ -z "$commit" ]; then
    commit=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse HEAD) ||
        fail "cannot tell which commit to deploy: set KLOG_COMMIT"
fi
[[ $commit =~ ^[0-9a-f]{40}$ ]] || fail "not a full commit id: $commit"
say "commit $commit"

[[ $home == /* && -d $home ]] || fail "KLOG_HOME is not a folder: $home"
[[ $releases == https://* ]] || fail "KLOG_RELEASES must be an https address"
# A health wait must outlast the stop of the old server and the stable time.
[[ $release_wait =~ ^[0-9]{1,3}$ && $health_wait =~ ^[0-9]{1,3}$ && $health_stable =~ ^[0-9]{1,3}$ ]] &&
    [ "$health_stable" -ge 8 ] && [ "$health_wait" -ge $((health_stable + 10)) ] && [ "$health_wait" -le 240 ] ||
    fail "the KLOG_ waits are in seconds: KLOG_HEALTH_STABLE 8 or more, KLOG_HEALTH_WAIT 10 or more above it, 240 at most"
[ "$install_only" = true ] || [[ $daemon =~ ^[A-Za-z0-9_.-]+$ ]] ||
    fail "set KLOG_DAEMON to the name of the supervisor program (Forge: daemon-ID)"
for tool in curl flock setsid sha256sum timeout; do
    command -v "$tool" >/dev/null || fail "$tool is not installed"
done

# Forge ends a deployment after 10 minutes. The switch must leave room for a
# restart and a way back, so nothing is switched after this many seconds. The
# way back is to a binary that has proved itself, and needs less.
back_wait=$((health_wait < 90 ? health_wait : 90))
switch_by=$((540 - health_wait - back_wait))
if [ "$release_wait" -gt "$switch_by" ]; then release_wait=$switch_by; fi

envfile=$home/klog.env
log=$home/deploy.log
[ -f "$envfile" ] || fail "there is no $envfile"
[ ! -e "$home/klog" ] || [ -L "$home/klog" ] ||
    fail "$home/klog is not a link this script made: move it away"

# One deploy at a time. Only its owner can open the lock file, and so hold it.
(umask 077 && : >>"$home/deploy.lock") || fail "cannot write $home/deploy.lock"
exec 9>>"$home/deploy.lock"
if ! flock -n 9; then
    say "another deploy is running, waiting for it"
    left=$((release_wait - SECONDS))
    flock -w "$((left > 0 ? left : 1))" 9 || fail "another deploy still holds $home/deploy.lock"
fi
(umask 077 && echo "== $(date -u +%FT%TZ) $commit" >>"$log") || fail "cannot write $log"

# klog gets no setting but klog.env's, as under supervisor: the environment
# would win over the file, and klog refuses a KLOG_ name it does not know.
klog() { env -i PATH="$PATH" HOME="${HOME:-/}" timeout -k 5 "$@"; }

# supervisor ARGS... asks supervisorctl. "sudo -n" fails where sudo would wait
# for a password.
supervisor() { timeout -k 5 90 sudo -n supervisorctl "$@"; }

# running prints the process id of this folder's klog server, 0 when there is
# none. It is found by the file it runs: Forge's sudo rules leave "supervisorctl
# pid" out, and "status" names no pid before the daemon's start seconds are over.
bins=$(realpath -m "$home/releases")
running() {
    local exe p
    while IFS= read -r exe; do
        p=${exe%/exe}
        p=${p#/proc/}
        # Not a klog that somebody typed, or a backup.
        if [ "$({ tr '\0' '\n' <"/proc/$p/cmdline" | tail -n 1; } 2>/dev/null || true)" = serve ]; then
            echo "$p"
            return 0
        fi
    # find fails, but goes on, at every process of another user.
    done < <(find /proc/[0-9]*/exe -maxdepth 0 -lname "$bins/*" 2>/dev/null || true)
    echo 0
}

if [ "$install_only" = true ]; then
    [ ! -L "$home/klog" ] || fail "KLOG_INSTALL_ONLY is for a server with no klog yet"
else
    # Exit status 3 is only "not running".
    status=$(supervisor status "$daemon:*" 2>&1) || true
    process=$(awk -v d="$daemon" '($1 == d || index($1, d ":") == 1) &&
        $2 ~ /^(STOPPED|STARTING|RUNNING|BACKOFF|STOPPING|EXITED|FATAL|UNKNOWN)$/ { print $1 }' <<<"$status")
    [[ -n $process && $process != *$'\n'* ]] ||
        fail "supervisor does not show exactly one process for $daemon:"$'\n'"$status"
    # The health check has to see what the daemon runs. A klog that keeps ending,
    # the one a deploy is wanted for, may have ended since status named it.
    pid=$(awk -v p="$process" '$1 == p && $2 == "RUNNING" && $3 == "pid" { sub(/,$/, "", $4); print $4 }' <<<"$status")
    if [ -n "$pid" ] && [ "$(running)" != "$pid" ] && [ -e "/proc/$pid" ]; then
        fail "$daemon runs something else than $home/klog, or not as the user who deploys (process $pid)"
    fi
fi

# --- The binary -------------------------------------------------------------

mkdir -p "$home/releases" || fail "cannot make $home/releases"
chmod 755 "$home/releases"
(umask 077 && mkdir -p "$home/backups") || fail "cannot make $home/backups"
# What a cut off deploy left behind: the lock says no other one is writing.
rm -f "$home"/releases/*.partial "$home"/releases/*.partial.sum

bin=$home/releases/$commit

sha_of() { sha256sum "$1" | cut -d' ' -f1; }

fetch() {
    curl -q -fsSL --proto =https --proto-redir =https --connect-timeout 10 "$@"
}

# keep gives a checked download its name, with the checksum beside it.
keep() {
    [ -n "$partial" ] || return 0
    sha_of "$partial" >"$partial.sum"
    mv -f "$partial" "$bin"
    mv -f "$partial.sum" "$bin.sha256"
    partial=
}

# A binary kept from an earlier deploy needs no download, so going back to it
# works without GitHub. Its .sha256 shows it is still whole.
candidate=$bin
if [ -f "$bin" ] && [ -f "$bin.sha256" ] && [ "$(sha_of "$bin")" = "$(cat "$bin.sha256")" ]; then
    say "the binary is already here"
else
    partial=$bin.partial
    candidate=$partial
    url=$releases/go-$commit
    say "waiting for the release go-$commit"
    until fetch --max-time 30 -o "$partial.sum" "$url/SHA256SUMS" 2>>"$log"; do
        [ "$SECONDS" -lt "$release_wait" ] ||
            fail "no release go-$commit after $SECONDS s (did the Release workflow fail? see $log)"
        sleep 5
    done
    want=$(awk '$2 == "klog-linux-amd64" { print $1 }' "$partial.sum")
    [[ $want =~ ^[0-9a-f]{64}$ ]] || fail "SHA256SUMS of go-$commit has no checksum for klog-linux-amd64"
    fetch --max-time 120 -o "$partial" "$url/klog-linux-amd64" || fail "the download failed"
    [ "$(sha_of "$partial")" = "$want" ] || fail "the download does not match SHA256SUMS"
    chmod 755 "$partial"
fi

version=$(klog 30 "$candidate" version 2>>"$log") || fail "the binary does not run (see $log)"
[ "${version%%$'\n'*}" = "klog $commit" ] || fail "the binary is not the one of commit $commit"
# Under its name from here on: a message below may say to run it.
keep

# --- klog.env and the database ---------------------------------------------

# reasons prints what a refusal of klog.env, on stdin, is about. The names
# only: klog's messages quote the values. Its messages about the file itself
# quote none.
reasons() {
    local why
    why=$(sed -n -e 's/^  \(--env-file: .*\)$/\1/p' -e 's/^  \([A-Z][A-Z0-9_]\{1,39\}: unknown setting\)$/\1/p' \
        -e 's/^  \(KLOG_[A-Z0-9_]*\):.*/\1/p')
    echo "${why//$'\n'/ }"
}

if ! config=$(klog 30 "$bin" --env-file="$envfile" config check 2>&1); then
    echo "$config" >>"$log"
    fail "klog refuses $envfile: $(reasons <<<"$config") (run: $bin --env-file=$envfile config check)"
fi

setting() { sed -n "s/^$1=//p" <<<"$config"; }

[ "$(setting KLOG_HEALTH_CHECK)" = true ] ||
    fail "set KLOG_HEALTH_CHECK=true in $envfile: the deploy asks /up whether klog is healthy"
listen=$(setting KLOG_LISTEN)
host=${listen%:*}
port=${listen##*:}
case $host in
'' | 0.0.0.0) host=127.0.0.1 ;;
'[::]') host='[::1]' ;;
esac
[ "$port" != 0 ] || fail "KLOG_LISTEN needs a fixed port"
data=$(setting KLOG_DATA_DIR)
db=$data/klog.sqlite

# schema BINARY prints the version of the database's schema, nothing when
# BINARY cannot read one. It changes nothing.
schema() {
    { klog 60 "$1" --env-file="$envfile" version 2>>"$log" || true; } |
        sed -n 's/^schema of the database \([0-9][0-9]*\)$/\1/p'
}
# supported BINARY prints the newest schema BINARY can use.
supported() { { klog 30 "$1" version 2>>"$log" || true; } | sed -n 's/^schema supported //p'; }

# deploy_backups lists the backups that deploys made, newest first by the time
# in the name, a line each: that time, the schema, the path from KLOG_HOME.
deploy_backups() {
    (cd "$home" && printf '%s\n' backups/before-????????????????????????????????????????-s*-*.sqlite) |
        sed -n 's/^.*-s\([0-9][0-9]*\)-\([0-9]\{8\}T[0-9]\{6\}Z\)\.sqlite$/\2 \1 &/p' | sort -r
}
# usable_backup SCHEMA prints the newest of them that a klog of SCHEMA can use.
usable_backup() {
    deploy_backups | awk -v max="$1" '$2 <= max && !found { print $3; found = 1 }'
}

# restore_steps BINARY BACKUP prints how to put a backup back under BINARY, a
# folder name in releases/; BACKUP is empty when no backup fits. It is one
# command, so that a step that fails stops the rest: a database copied beside
# another one's -wal file would be damaged.
restore_steps() {
    [ -n "$2" ] || echo "No backup of a deploy fits $1: put a file from backups/ in place of BACKUP." >&2 || :
    cat >&2 <<EOF || :
To go back to $1, losing everything written since the backup:
    cd $(printf %q "$home") &&
    b=${2:-backups/BACKUP} && [ -f "\$b" ] &&
    sudo -n supervisorctl stop '${daemon}:*' &&
    data=\$(./releases/$1 --env-file=klog.env config check | sed -n 's/^KLOG_DATA_DIR=//p') &&
    [ -n "\$data" ] && old=\$data/replaced-\$(date -u +%Y%m%dT%H%M%SZ) && mkdir "\$old" &&
    mv "\$data"/klog.sqlite* "\$old/" &&
    cp "\$b" "\$data/klog.sqlite" && chmod 600 "\$data/klog.sqlite" &&
    ln -sfn releases/$1 klog.new && mv -T klog.new klog &&
    sudo -n supervisorctl start '${daemon}:*'
EOF
}

at=$(schema "$bin")
[ -n "$at" ] || [ ! -e "$db" ] ||
    fail "cannot read the database's schema (run: $bin --env-file=$envfile version)"
newest=$(supported "$bin")
if [ -n "$at" ] && [ "$at" -gt "$newest" ]; then
    restore_steps "$commit" "$(usable_backup "$newest")"
    fail "the database is at schema $at, and this commit's klog knows only $newest"
fi

# target LINK prints the folder name in releases/ that LINK points at, when
# that binary is there.
target() {
    local t
    t=$(readlink "$home/$1" 2>/dev/null) || return 0
    t=${t#releases/}
    if [ -x "$home/releases/$t" ]; then echo "$t"; fi
}
# point LINK NAME moves a link in one step.
point() {
    ln -sfn "releases/$2" "$home/$1.new"
    mv -T "$home/$1.new" "$home/$1"
}

if [ "$install_only" = true ]; then
    point klog "$commit"
    say "ok: $commit is installed as $home/klog. Nothing was started."
    exit 0
fi

# A copy of the database before every restart, made by the new binary (it reads
# an older schema unchanged). Also when the link already names it: a deploy that
# was cut off may have moved the link and left the old server running. The demo
# is no exception: it is where a deploy and its way back are tried first.
backup=
backup_schema=$at
if [ -e "$db" ]; then
    # A backup is never written over: a run of the same second has the name.
    until backup=backups/before-$commit-s$at-$(date -u +%Y%m%dT%H%M%SZ).sqlite && [ ! -e "$home/$backup" ]; do
        sleep 1
    done
    say "backing up the database to $home/$backup"
    klog 120 "$bin" --env-file="$envfile" backup "$home/$backup" >>"$log" 2>&1 ||
        fail "the database backup failed (see $log)"
    # A server that was starting meanwhile may have migrated the database. The
    # copy is then not what its name says, and what is chosen by that name, the
    # way back above all, would be wrong.
    if [ "$(schema "$bin")" != "$at" ]; then
        rm -f "$home/$backup"
        fail "the database's schema changed while it was copied: deploy again"
    fi
    # Kept: the newest 5, the newest of each schema (the way back from a
    # migration, however many deploys follow it) and the one just made.
    deploy_backups |
        awk -v made="$backup" '{ first = !seen[$2]++ } NR > 5 && !first && $3 != made { print $3 }' |
        while IFS= read -r old; do rm -f "$home/backups/${old#backups/}"; done
fi

# --- The switch ---------------------------------------------------------------

# restart has a session of its own and no pipe: supervisorctl stops and then
# starts, and a deploy that is killed between the two must not leave klog
# stopped. Nothing waits for it; healthy is the verdict.
restart() {
    setsid sudo -n supervisorctl restart "$daemon:*" </dev/null >/dev/null 2>&1 9>&- &
}

# status_of PATH prints the status klog answers it with, 000 with no answer.
status_of() {
    curl -q -s -o /dev/null -w '%{http_code}' --noproxy '*' --max-time 5 "http://$host:$port$1" || true
}

# answers: /up says that the server is up, and the sign-in page that it can use
# its database. That page answers 503 in a maintenance mode that was on before.
answers() {
    [ "$(status_of /up)" = 200 ] || return 1
    local page
    page=$(status_of /login)
    [ "$page" = 200 ] || { [ "$page" = 503 ] && [ "$maintenance" = yes ]; }
}

# healthy NAME OLDPID WAIT STABLE waits WAIT seconds at most for a new process
# that runs the binary releases/NAME and has answered for STABLE seconds.
healthy() {
    local until=$((SECONDS + $3)) since=0 last=0 pid
    while [ "$SECONDS" -lt "$until" ]; do
        sleep 2
        pid=$(running)
        if [ "$pid" = 0 ] || [ "$pid" = "$2" ] || [ ! "/proc/$pid/exe" -ef "$home/releases/$1" ] || ! answers; then
            last=0
            continue
        fi
        if [ "$pid" != "$last" ]; then last=$pid since=$SECONDS; fi
        if [ $((SECONDS - since)) -ge "$4" ]; then return 0; fi
    done
    return 1
}

maintenance=no
[ ! -e "$data/maintenance" ] || maintenance=yes

# A deploy that was cut off may have left a newer server than "good" names, and
# one that works. Going back past it could mean restoring a backup, so it is
# watched like a new one first, and is "good" when it passes.
old_pid=$(running)
if [ "$old_pid" != 0 ]; then
    now=$(readlink "/proc/$old_pid/exe" 2>/dev/null) || now=
    now=${now##*/}
    if [[ $now =~ ^[0-9a-f]{40}$ ]] && [ "$now" != "$commit" ] && [ "$now" != "$(target good)" ]; then
        say "the server runs $now, which no deploy saw healthy: watching it for $health_stable s"
        if healthy "$now" 0 $((health_stable + 10)) "$health_stable"; then point good "$now"; fi
    fi
fi

# Where to go back to: the last binary that was healthy, else the one the link
# names now.
previous=$(target good)
if [ -z "$previous" ] || [ "$previous" = "$commit" ]; then previous=$(target klog); fi
if [ "$previous" = "$commit" ]; then previous=; fi

# The way back starts that binary on klog.env as it is now, and it refuses a
# setting that only a newer release knows.
unfit=
if [ -n "$previous" ] &&
    ! refusal=$(klog 30 "$home/releases/$previous" --env-file="$envfile" config check 2>&1); then
    echo "$refusal" >>"$log"
    unfit=$(reasons <<<"$refusal")
    unfit=${unfit:-see $log}
    say "warning: there is no way back from $commit with this $envfile: $previous refuses it: $unfit"
fi

[ "$SECONDS" -le "$switch_by" ] ||
    fail "too little time is left in Forge's 10 minutes for a restart and a way back"

old_pid=$(running)
# From here on the script runs to its end also when who reads it goes away: a
# closed terminal or pipe.
trap '' HUP PIPE
changed=yes
point klog "$commit"
say "restarting $daemon on $commit"
restart

if healthy "$commit" "$old_pid" "$health_wait" "$health_stable"; then
    point good "$commit"
    # The newest 5 binaries, by their last good deploy or else their download,
    # and the one this deploy would have gone back to.
    touch "$bin"
    find "$home/releases" -maxdepth 1 -type f -name '????????????????????????????????????????' -printf '%T@ %f\n' |
        sort -rn | tail -n +6 | cut -d' ' -f2 | while IFS= read -r old; do
        if [ "$old" != "$commit" ] && [ "$old" != "$previous" ]; then
            rm -f "$home/releases/$old" "$home/releases/$old.sha256"
        fi
    done
    say "ok: $commit is running"
    exit 0
fi

# --- The way back -------------------------------------------------------------

say "$commit was not healthy within $health_wait s (see $log and the daemon's log)"
if [ "$old_pid" != 0 ] && [ "$(running)" = "$old_pid" ]; then
    [ -z "$previous" ] || point klog "$previous"
    fail "supervisor did not restart $daemon, and the server that was running still is (try: sudo -n supervisorctl restart '$daemon:*')"
fi
[ -n "$previous" ] || fail "there is no earlier binary to go back to"

# leave_stopped SCHEMA: the database has moved past the earlier binary.
leave_stopped() {
    point klog "$commit"
    supervisor stop "$daemon:*" >>"$log" 2>&1 || say "could not stop $daemon: stop it by hand"
    say "the database is now at schema $1, which $previous cannot use. klog is left stopped."
    # This run's backup, unless it is already of a migrated database (an
    # earlier deploy left klog stopped): then the newest one that is not.
    local fits=$backup
    if [ -z "$fits" ] || [ "$backup_schema" -gt "$newest" ]; then fits=$(usable_backup "$newest"); fi
    [ -z "$unfit" ] || echo "First take out of $envfile what $previous refuses: $unfit" >&2 || :
    restore_steps "$previous" "$fits"
    echo "Or deploy a commit that repairs it: that runs on the database as it is." >&2 || :
    fail "$commit is not healthy, and going back needs the backup"
}

newest=$(supported "$home/releases/$previous")
at=$(schema "$bin")
if [ -n "$at" ] && [ "$at" -gt "$newest" ]; then leave_stopped "$at"; fi

old_pid=$(running)
point klog "$previous"
say "going back to $previous"
restart
if healthy "$previous" "$old_pid" "$back_wait" 8; then
    fail "$commit was not healthy; $previous is running again"
fi
# A migration may have ended between the look above and the restart.
at=$(schema "$bin")
if [ -n "$at" ] && [ "$at" -gt "$newest" ]; then leave_stopped "$at"; fi
fail "neither $commit nor $previous is healthy: look at the daemon's log, now${unfit:+ ($previous refuses klog.env: $unfit)}"
