<!--
SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
SPDX-License-Identifier: AGPL-3.0-only
-->

# How this repository was made from the working repository

**History.** Since #2873 the device sync extension is in this repository, under `mailserver/extensions/`, and `mk-mail` is
built with it. The steps below are how the first versions were made, without it. The guard at the end still holds, with
a short list of places that may name the protocol.

This repository is the core of Mailkern: everything except the private device sync extension, which lives in a
repository of its own and loads through the extension API (`mailserver/ext`). Until the working repository is
retired, this repository is a **snapshot**: a tree built from the working repository's develop branch by the three
steps below, then committed on top of the previous snapshot (no history rewrite).

## The steps (item 1491 S5b, redone for item 1613)

1. **Start from the working repository's develop** (the branch that has everything merged).
2. **Take the extension out.** Delete its folder under `mailserver/extensions/`, its import line in
   `mailserver/cmd/mk-mail/main.go`, its documentation and tests, and anything else that names it. The control
   plane and the tests that used it go through the generic extension list, so nothing else changes.
3. **Rename the Go module** from `github.com/sitepointsystems/mailkern` to
   `github.com/sitepointsystems/mailkern-server` in `mailserver/go.mod` and in every import line.
4. **Add the guard** (below) and remove every exemption from the architecture tests.
5. **Check**: the guard passes, `php bin/test --go` is green, then commit the tree on top of the previous snapshot.

Steps 2 to 4 are three commits in the working repository's history (one tree edit, one set of links, one workflow);
a resync is those three commits applied again on a newer develop, with the conflicts resolved by keeping develop's
new lines under the new module path.

## The guard

The core and the control plane know no extension by name, so an extension can be left out of a build. Outside the
extension's own folder, the `main` package that builds it in, and the licence and operator texts that must carry its
patent warning, no tracked file, in its text or in its path, may name the device sync protocol, its binary format, its code pages,
the path its clients use, the Autodiscover schema that points at it, the Apple payload that sets it up, or the
extension's package path. Three checks hold this, so it does not rest on one:

- `.github/workflows/guard.yml`: `git grep` and `git ls-files` over the whole repository on every push to main
  and every pull request, documentation included.
- `tests/Architecture/NoDeviceSyncInTheCoreTest.php` (PHP).
- `mailserver/extensions/guard_test.go` (Go).

The patterns and the places let through spell each word with a one-letter class or in two parts, so these files do
not hold the words themselves.
