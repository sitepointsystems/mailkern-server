// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Command mk-mail is Mailkern's mail server daemon (docs/MAILSERVER.md, section 1). The daemon is the package
// server (#1427, S1); its doc lists the commands and the settings.
//
//	mk-mail [serve]      run the daemon until SIGTERM or SIGINT
//	mk-mail healthcheck   exit 0 when the daemon's /healthz answers ok (the container's health check)
//	mk-mail version       print the version
//
// This is the core distribution: it builds in no extension. A distribution with extensions is a main package of
// its own, in another module that requires this one at a tag: it imports server and each extension it wants, and
// every extension registers itself through the extension API (package ext).
package main

import "github.com/sitepointsystems/mailkern-server/mailserver/server"

func main() {
	server.Main()
}
