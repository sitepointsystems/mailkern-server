# Contributing

> **No outside pull request is merged yet.** Outside contributions are accepted only after the contributor has signed
> the contributor licence agreement, and the signing is not set up. [CLA.md](CLA.md) is still a draft.

## Why an agreement

Mailkern is open source under the AGPL-3.0, with an enterprise licence available on request
([LICENSING.md](LICENSING.md)). Only a holder of the rights to every line can offer both, so SitePoint Systems ApS needs
the right to license each contribution under both. You keep the copyright in what you write.

## Rules for a change

- Contribute only what you wrote and have the right to give. Do not copy code from elsewhere, whatever its licence,
  without asking first.
- Adding or upgrading a dependency is asked for first. Afterwards run `php bin/third-party-licenses` and commit
  `THIRD-PARTY-LICENSES.md`.
- Run `php bin/test`, `php bin/test --go` and `php bin/test --go-image`.

## Licence header

Every **new** source file starts with these two lines, in the file's own comment style (after `<?php` or a `#!` line):

```
SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
SPDX-License-Identifier: AGPL-3.0-only
```

Use the year the file was written. In Go, leave a blank line after the header, so it does not become the package
documentation. `Architecture\LicenceTest` fails when a source file written after 2026-12-09 has no header.
