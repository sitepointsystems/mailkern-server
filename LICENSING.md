# Licensing

Mailkern is open source under the AGPL-3.0, commercial licence available.

Copyright (c) 2026 SitePoint Systems ApS.

## Two licences, one code base

1. **GNU Affero General Public License, version 3.0 only** (`AGPL-3.0-only`). The full text is in [LICENSE](LICENSE).
   "Only" means this version: a later version of the AGPL does not apply by itself.
2. **A commercial licence** from SitePoint Systems ApS, for those who do not want the AGPL's terms. A draft of it is in
   [COMMERCIAL-LICENSE.md](COMMERCIAL-LICENSE.md).

You use Mailkern under one of the two. Without a signed commercial licence, it is the AGPL.

The licences cover the code, not the name or logo: see [TRADEMARK.md](TRADEMARK.md). Third-party software that Mailkern
uses keeps its own licences: see [THIRD-PARTY-LICENSES.md](THIRD-PARTY-LICENSES.md).

## Mail server extensions

A mail server extension built into an image may implement someone else's protocol. Each extension carries its own licensing notes in its folder (a `LICENSING.md` beside its code), patents included, and they apply to every image built with it. The control plane shows an extension's statement next to its protocol's switch.

### ActiveSync and Microsoft's patents

`mk-mail` is built with an extension for Microsoft's Exchange ActiveSync protocol (`mailserver/extensions/activesync`). It is off by default for every mailbox. **Using ActiveSync is at your own risk: Microsoft holds patents on the ActiveSync protocol, and you should obtain a licence from Microsoft before you use it.** Mailkern holds no licence from Microsoft for ActiveSync, and neither licence above gives you one: the AGPL and the commercial licence cover Mailkern's code, not Microsoft's patents. See the extension's [LICENSING.md](mailserver/extensions/activesync/LICENSING.md).

## Asking for a commercial licence

Write to **info@mailkern.com** and say who you are and how you want to use Mailkern.

## What the AGPL asks of someone who runs a modified version as a service

A plain summary, not legal advice. The licence text decides.

- You may use, study, change and share Mailkern, also for money.
- If you **change** Mailkern and people **use your changed version over a network** (the admin UI, the API, SMTP, IMAP
  and so on), you must offer those users the complete source code of your version, at no charge, under the AGPL
  (section 13).
- If you **hand out copies**, changed or not, you hand out the source with them (or an offer of it), under the AGPL,
  and you keep the copyright and licence notices.
- Running it unchanged for yourself asks nothing of you beyond keeping those notices.
- There is no warranty.

If you cannot or will not publish your changes, take the commercial licence.

## Marking files

[REUSE.toml](REUSE.toml) states the copyright and licence for the whole repository. New source files also carry an SPDX
header ([CONTRIBUTING.md](CONTRIBUTING.md)).
