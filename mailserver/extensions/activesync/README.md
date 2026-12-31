<!-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
     SPDX-License-Identifier: AGPL-3.0-only -->

# The ActiveSync extension

Exchange ActiveSync for Mailkern's mail server: the protocol phones use for an "Exchange" account. It is built into `mk-mail` and **off for every mailbox** until someone turns it on for one.

> **Using ActiveSync is at your own risk: Microsoft holds patents on the ActiveSync protocol, and you should obtain a licence from Microsoft before you use it.** Mailkern holds no such licence, and the AGPL gives you none. Read [LICENSING.md](LICENSING.md) before you turn it on.

- **What it is.** One Go package (`activesync`): the protocol, its binary format (WBXML), the device list, the Autodiscover answers and the Apple profile payload. It uses the Go standard library only.
- **How it is built in.** It registers itself through the extension API (package `ext`) and reaches the mail server only through its public packages. `mailserver/cmd/mk-mail/main.go` imports it. To build a mail server without it, remove that import line.
- **How to turn it on.** [docs/OPERATIONS.md](docs/OPERATIONS.md): the settings, the proxy route and the check.
- **How it works,** what it serves and what is not verified on a device: [docs/ACTIVESYNC.md](docs/ACTIVESYNC.md).
- **Tests.** `php bin/test --go`, with the rest of the mail server.

It is made from Microsoft's published Open Specifications ([MS-ASHTTP], [MS-ASWBXML], [MS-ASCMD] and those they refer to). No code of others is in it.
