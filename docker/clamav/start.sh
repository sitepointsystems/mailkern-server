#!/sbin/tini /bin/sh
# SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
# SPDX-License-Identifier: AGPL-3.0-only
#
# The clamav container's start (docs/VIRUS-SCANNING.md, section 10, #1183), in place of the image's /init. It does
# what /init does for our settings, with one difference: it ends when clamd or freshclam ends, so the container stops
# and Docker's restart policy starts it again. /init keeps running after either has died (a kill, running out of
# memory), which leaves the container up, unhealthy and never restarted.
#
# tini stays process 1, as with /init: it reaps orphans and hands Docker's stop signal to this shell.

set -eu

# Any other command (docker compose run clamav sh) runs as it is, as /init allows.
if [ "$#" -gt 0 ]; then
	exec "$@"
fi

# docker-compose.yml mounts /run/clamav as a tmpfs owned by clamav; this is for a container without it.
if [ ! -d /run/clamav ]; then
	install -d -g clamav -m 775 -o clamav /run/clamav
fi
# The signatures' volume, owned by clamav whoever made it.
chown -R clamav:clamav /var/lib/clamav

# clamd does not start without signatures. The image's own fill the volume at its first start, so this runs only for a
# volume emptied by hand: one download, as /init does it.
if [ ! -f /var/lib/clamav/main.cvd ]; then
	echo "mailkern-start: no signatures, downloading them once"
	sed -e 's|^\(TestDatabases \)|#\1|' -e '$a TestDatabases no' -e 's|^\(NotifyClamd \)|#\1|' \
		/etc/clamav/freshclam.conf > /tmp/freshclam-initial.conf
	freshclam --foreground --stdout --config-file=/tmp/freshclam-initial.conf
	rm -f /tmp/freshclam-initial.conf
fi

rm -f /run/clamav/clamd.sock /tmp/clamd.sock

# Ends this shell, clamd and freshclam (one process group) and the container with them. Every signal is ignored from
# here on, so the stop is not run twice and the shell outlives its children until wait has them.
stop() {
	trap '' TERM INT USR1
	kill -TERM 0 2>/dev/null || :
	wait || :
	exit "$1"
}
# Docker's stop: a clean end, which the restart policy leaves stopped.
trap 'stop 0' TERM INT
# A daemon ended: exit 1, which the restart policy restarts.
trap 'stop 1' USR1

# Each daemon in a subshell that tells this shell when it ends; busybox's wait cannot wait for the first of two.
# FRESHCLAM_CHECKS comes from the Dockerfile.
(
	freshclam --checks="${FRESHCLAM_CHECKS:-1}" --daemon --foreground --stdout --user=clamav || :
	echo "mailkern-start: freshclam ended; the container stops so Docker starts it again"
	kill -USR1 $$
) &
(
	clamd --foreground || :
	echo "mailkern-start: clamd ended; the container stops so Docker starts it again"
	kill -USR1 $$
) &

wait || :
stop 1
