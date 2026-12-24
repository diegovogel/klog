#!/usr/bin/env bash
# Runs a built klog and checks what a deploy relies on (release.yml, before a
# binary is published, and the go job of tests.yml):
#   smoke.sh BINARY COMMIT
# It uses a new data folder, a port of its own on loopback and nothing outside
# the machine.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: smoke.sh BINARY COMMIT" >&2; exit 2; }
bin=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
commit=$2

tmp=$(mktemp -d)
pid=
cleanup() {
    [ -z "$pid" ] || kill -KILL "$pid" 2>/dev/null || true
    rm -rf "$tmp"
}
trap cleanup EXIT

fail() {
    echo "smoke: $*" >&2
    if [ -s "$tmp/log" ]; then tail -n 40 "$tmp/log" >&2; fi
    exit 1
}

# A downloaded artifact loses the executable bit.
chmod 755 "$bin"

# env -i: nothing set where this runs reaches klog.
klog() { env -i PATH="$PATH" "$bin" --env-file="$tmp/klog.env" "$@"; }

version=$(env -i "$bin" version) || fail "klog version failed"
[ "${version%%$'\n'*}" = "klog $commit" ] || fail "klog version says '${version%%$'\n'*}', want 'klog $commit'"

mkdir -m 700 "$tmp/data"
(
    umask 077
    cat >"$tmp/klog.env" <<EOF
KLOG_URL=http://127.0.0.1
KLOG_DATA_DIR=$tmp/data
KLOG_SECRET=$(head -c 32 /dev/urandom | base64)
KLOG_LISTEN=127.0.0.1:0
KLOG_MAIL_TRANSPORT=log
KLOG_HEALTH_CHECK=true
KLOG_CHROMIUM_PATH=/usr/bin/false
EOF
)
klog config check >"$tmp/log" 2>&1 || fail "config check failed"

# Started as the daemon entry starts it (README.md): through env, which sets
# GOMEMLIMIT and becomes klog, so the signal below reaches klog itself.
env -i PATH="$PATH" GOMEMLIMIT=400MiB "$bin" --env-file="$tmp/klog.env" serve >"$tmp/out" 2>"$tmp/log" &
pid=$!

base=
for _ in $(seq 300); do
    base=$(sed -n 's/^listening on //p' "$tmp/out")
    [ -z "$base" ] || break
    kill -0 "$pid" 2>/dev/null || fail "the server ended at start"
    sleep 0.1
done
[ -n "$base" ] || fail "the server did not say it is listening within 30 s"

# expect STATUS PATH WHEN
expect() {
    got=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 "$base$2") || true
    [ "$got" = "$1" ] || fail "$2 $3: HTTP $got, want $1"
}
expect 200 /up "after the start"
expect 200 /login "after the start"
klog maintenance on >/dev/null || fail "maintenance on failed"
expect 503 /login "in maintenance mode"
klog maintenance off >/dev/null || fail "maintenance off failed"
expect 200 /login "after maintenance mode"

kill -TERM "$pid"
for _ in $(seq 600); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.1
done
if kill -0 "$pid" 2>/dev/null; then fail "still running 60 s after SIGTERM"; fi
code=0
wait "$pid" || code=$?
pid=
[ "$code" = 0 ] || fail "SIGTERM: exit $code, want 0"
echo "smoke: ok ($commit)"
