#!/bin/sh
# SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
# SPDX-License-Identifier: AGPL-3.0-only
#
# Puts the web client's files in /srv/webmail while the webmail image is built (work item #688,
# docs/OPERATIONS.md "Serve the web client"). The first of these wins:
#   1. WEBMAIL_RELEASE_URL (https) with WEBMAIL_RELEASE_SHA256: the client repository's release tarball, downloaded
#      and checked against the hash. A URL without a hash stops the build.
#   2. One webmail-*.tgz in webmail/release/ (git-ignored): a release tarball copied there by hand.
#   3. Neither: the placeholder page in webmail/placeholder/.
# A tarball holds the built client with index.html at its top, or in its one top directory. It is refused when an
# entry is an absolute path, climbs out with "..", or is anything but a file or a directory, and when index.html
# has an inline script (the content security policy would block it, so the client would not start).
set -eu

out=/srv/webmail
work=/tmp/webmail-bundle
note=/etc/nginx/webmail/bundle.txt

fail() {
    echo "webmail bundle: $*" >&2
    exit 1
}

src=""
source_note=""
if [ -n "${WEBMAIL_RELEASE_URL:-}" ]; then
    case "$WEBMAIL_RELEASE_URL" in
        https://*) ;;
        *) fail "WEBMAIL_RELEASE_URL must be an https address" ;;
    esac
    [ -n "${WEBMAIL_RELEASE_SHA256:-}" ] || fail "WEBMAIL_RELEASE_URL is set without WEBMAIL_RELEASE_SHA256"
    printf '%s' "$WEBMAIL_RELEASE_SHA256" | grep -Eq '^[0-9a-f]{64}$' || fail "WEBMAIL_RELEASE_SHA256 must be 64 lowercase hex characters"
    wget -q -O /tmp/webmail-release.tgz "$WEBMAIL_RELEASE_URL" || fail "the release could not be downloaded"
    echo "$WEBMAIL_RELEASE_SHA256  /tmp/webmail-release.tgz" | sha256sum -c -s - || fail "the release does not match WEBMAIL_RELEASE_SHA256"
    src=/tmp/webmail-release.tgz
    source_note="release $WEBMAIL_RELEASE_SHA256 from $WEBMAIL_RELEASE_URL"
else
    set -- /release/webmail-*.tgz
    [ "$#" -le 1 ] || fail "more than one webmail-*.tgz in webmail/release/; keep one"
    if [ -f "$1" ]; then
        src=$1
        source_note="release $(sha256sum "$1" | cut -d' ' -f1) from webmail/release/$(basename "$1")"
    fi
fi

mkdir -p "$out" "$(dirname "$note")"
if [ -z "$src" ]; then
    cp -R /placeholder/. "$out/"
    source_note="the placeholder page (no release given)"
else
    tar -tzf "$src" > /tmp/webmail-list 2> /tmp/webmail-list-warnings || fail "the tarball cannot be read"
    # busybox tar lists (and unpacks) a leading "/" or "../" stripped, with a warning: the warning counts too.
    if grep -Eq '^/|(^|/)\.\.(/|$)' /tmp/webmail-list || grep -qi 'removing leading' /tmp/webmail-list-warnings; then
        fail "the tarball has an absolute path or a .. entry"
    fi
    mkdir -p "$work"
    tar -xzof "$src" -C "$work" || fail "the tarball cannot be unpacked"
    if [ -n "$(find "$work" ! -type f ! -type d)" ]; then
        fail "the tarball holds something that is neither a file nor a directory (a link or a device)"
    fi
    root=$work
    if [ ! -f "$root/index.html" ]; then
        tops=$(find "$work" -mindepth 1 -maxdepth 1)
        if [ "$(printf '%s\n' "$tops" | wc -l)" -eq 1 ] && [ -f "$tops/index.html" ]; then
            root=$tops
        else
            fail "the tarball has no index.html at its top or in its one top directory"
        fi
    fi
    cp -R "$root/." "$out/"
fi

[ -f "$out/index.html" ] || fail "no index.html"
# Every <script> tag of the entry page must load a file: an inline one would be blocked by script-src 'self'.
if grep -Eo '<script[^>]*>' "$out/index.html" | grep -vq 'src='; then
    fail "index.html has an inline script, which the content security policy blocks"
fi

chown -R root:root "$out"
chmod -R u=rwX,go=rX "$out"
echo "$source_note" > "$note"
rm -rf "$work" /tmp/webmail-release.tgz /tmp/webmail-list /tmp/webmail-list-warnings
echo "webmail bundle: $source_note"
