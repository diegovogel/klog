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
log= locked= step="making a log file"
exec 3>&1
setting() { sed -n "s/^[[:space:]]*$1[[:space:]]*=[[:space:]]*//p" klog.env 2>/dev/null | sed 's/[[:space:]]*$//; s/^"\(.*\)"$/\1/' || true; }
finish() {
    code=$?
    if [ "$code" -ne 0 ]; then
        echo "failed (exit $code) while $step" >&3
        to=$(setting KLOG_MAINTAINER_EMAIL) from=$(setting KLOG_MAIL_FROM)
        {
            printf 'From: Klog <%s>\nTo: %s\nSubject: Klog backup failed\n\n' "$from" "$to"
            # Not the messages themselves: they can name files, or show a line of a settings file.
            printf 'The nightly backup of Klog failed (exit %s) while %s.\n' "$code" "$step"
            printf 'The messages are in the output of the scheduled job on the server.\n'
        } | sendmail -i -f "$from" -- "$to" || echo "the mail about it could not be sent" >&3
        # Links left here would keep deleted media on the disk.
        [ -z "$locked" ] || rm -rf backups/nightly.partial || true
    fi
    [ -z "$log" ] || { cat "$log" >&3; rm -f "$log"; }
}
trap finish EXIT
log=$(mktemp)
exec >"$log" 2>&1

step="waiting for another backup"
exec 9>backup.lock
flock -n 9 || { echo "another backup is running"; exit 1; }
locked=1
step="looking for KLOG_MAINTAINER_EMAIL and KLOG_MAIL_FROM in klog.env"
[ -n "$(setting KLOG_MAINTAINER_EMAIL)" ] && [ -n "$(setting KLOG_MAIL_FROM)" ] || exit 1 # nobody would hear of a failure
step="reading backup.env"
set -a
. ./backup.env 2>/dev/null # an error in it can show the key
set +a
: "${BACKUP_TARGET:?is not set in backup.env}"
s3() { aws ${BACKUP_ENDPOINT:+--endpoint-url "$BACKUP_ENDPOINT"} s3 "$@" --only-show-errors; }

# The database and the media of one moment: a conversion that ends during the upload deletes the original of a file
# that the database copy still names. The media are links, so this takes no room. In a folder of its own, so that the
# next run also clears what a snapshot that was cut off left beside it.
step="copying the database and the media"
rm -rf backups/nightly.partial
mkdir backups/nightly.partial
# A KLOG_ setting of the shell would win over klog.env, and could name another data folder.
env -i PATH="$PATH" ./klog --env-file=klog.env backup --media backups/nightly.partial/copy
# Here first: the copy on this disk is good whatever becomes of the upload.
db=backups/nightly-$(date -u +%Y-%m-%d).sqlite
mv -f backups/nightly.partial/copy/klog.sqlite "$db"
step="uploading the media"
[ ! -d backups/nightly.partial/copy/media ] || s3 sync backups/nightly.partial/copy/media "$BACKUP_TARGET/media"
step="uploading the database"
# Last, so that every file the newest database copy names is there.
s3 cp "$db" "$BACKUP_TARGET/database/${db##*/}"
step="clearing old copies"
rm -rf backups/nightly.partial
find backups -maxdepth 1 -type f -name 'nightly-*.sqlite' -mtime +30 -delete
echo "backup ok: $db"
