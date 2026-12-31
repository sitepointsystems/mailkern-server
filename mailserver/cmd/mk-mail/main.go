// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Command mk-mail is Mailkern's mail server daemon (docs/MAILSERVER.md, section 1). The daemon is the package
// server (#1427, S1); its doc lists the commands and the settings.
//
//	mk-mail [serve]      run the daemon until SIGTERM or SIGINT
//	mk-mail healthcheck   exit 0 when the daemon's /healthz answers ok (the container's health check)
//	mk-mail version       print the version
//
// This is the distribution: it chooses the extensions the binary is built with, by importing them. Each registers
// itself through the extension API (package ext). ActiveSync is off for every mailbox until it is turned on for one;
// Microsoft holds patents on the protocol, and a licence should be obtained before use
// (mailserver/extensions/activesync/LICENSING.md). Without its import line the daemon has none of it. A distribution
// with other extensions is a main package of its own, which may live in another module.
package main

import (
	"github.com/sitepointsystems/mailkern-server/mailserver/server"

	_ "github.com/sitepointsystems/mailkern-server/mailserver/extensions/activesync"
)

func main() {
	server.Main()
}
