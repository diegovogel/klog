#!/bin/bash
# Every night: a copy of Klog's database here and off the server, and the new media files off the server.
# Setup: README.md, "Backups". Run as the user of the daemon.
#
# Nothing is deleted off the server: an older database copy may still name those files.
#
# KLOG_HOME/backup.env (mode 600) says where to: BACKUP_TARGET (s3://bucket/folder), BACKUP_ENDPOINT for a store
# that is not Amazon's, and the AWS_ settings of a key for it.
set -euo pipefail
cd "${KLOG_HOME:-/home/forge/klog}"
# cron looks in few folders, and a snap's programs are in none of them.
PATH=$PATH:/usr/sbin:/usr/local/bin:/snap/bin
umask 077
log=$(mktemp)
exec 3>&1
finish() {
    code=$?
    if [ "$code" -ne 0 ]; then
        setting() { sed -n "s/^$1=//p" klog.env | tr -d '"'; }
        to=$(setting KLOG_MAINTAINER_EMAIL) from=$(setting KLOG_MAIL_FROM)
        {
            printf 'From: Klog <%s>\nTo: %s\nSubject: Klog backup failed\n\n' "$from" "$to"
            printf 'The nightly backup of Klog failed (exit %s):\n\n' "$code"
            tail -n 20 "$log"
        } | sendmail -i -f "$from" "$to" || echo "the mail about it could not be sent" >>"$log"
    fi
    cat "$log" >&3
    rm -f "$log"
}
trap finish EXIT
exec >"$log" 2>&1

exec 9>backup.lock
flock -n 9 || { echo "another backup is running"; exit 1; }
set -a
. ./backup.env
set +a
s3() { aws ${BACKUP_ENDPOINT:+--endpoint-url "$BACKUP_ENDPOINT"} s3 "$@" --only-show-errors; }

db=backups/nightly-$(date -u +%Y-%m-%d).sqlite
[ -e "$db" ] || ./klog --env-file=klog.env backup "$db"
s3 cp "$db" "$BACKUP_TARGET/database/"
# After the database, so that every file its copy names is there.
s3 sync data/media "$BACKUP_TARGET/media"
find backups -maxdepth 1 -type f -name 'nightly-*.sqlite' -mtime +30 -delete
echo "backup ok: $db"
