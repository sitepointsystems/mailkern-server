<!-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
     SPDX-License-Identifier: AGPL-3.0-only -->

# ActiveSync and Microsoft's patents

This folder contains an implementation of Microsoft's Exchange ActiveSync protocol. It is off by default for every mailbox. Using ActiveSync is at your own risk: Microsoft holds patents on the ActiveSync protocol, and you should obtain a licence from Microsoft before you use it. Mailkern holds no licence from Microsoft for ActiveSync and turning it on gives you none; the AGPL-3.0-only licence covers Mailkern code, not Microsoft patents. The same goes for Mailkern's enterprise licence.

The notice applies to every image built with this extension, and `mk-mail` is built with it. The same statement stands next to the protocol's switch on the mailbox form, the set-up page and the device list, where the control plane shows it from the extension's manifest.
