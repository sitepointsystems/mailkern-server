# Draft: pull request to Domain-Connect/Templates

Ready to send once the owner says yes. Publishing to a public repository is his decision.

- **Fork:** github.com/Domain-Connect/Templates
- **Branch:** `mailkern.com.mail`
- **File:** `mailkern.com.mail.json` at the repository root, a copy of `src/MailServer/DomainConnect/mailkern.com.mail.json`.

**Before opening it:**
1. Paste the template into the [Online Editor](https://domainconnect.paulonet.eu/dc/free/templateedit) and run "Check template".
2. Test "apply" twice: once at the apex (domain `example.com`, no host) and once with host `mail`, all groups each time. Copy both Markdown links into the field below.
3. Run `dc-template-linter -merge-or-fail mailkern.com.mail.json`, `dc-template-linter -tolerate warn mailkern.com.mail.json` and `dc-template-linter -cloudflare mailkern.com.mail.json`. The last two must exit 0. The fast-track check may report the deviations justified below; then the pull request waits for a maintainer.
4. Publish the TXT records at `_dcpubkeyv1.mailkern.com` first, so the signature can be checked.

**Title:** `Add mailkern.com mail template`

**Body** (the repository's pull request template, filled in):

```markdown
# Description

New template for Mailkern (mailkern.com), a mail platform. It sets up a customer's domain to receive mail on Mailkern and to send through the customer's own Amazon SES: MX to the mail server, SPF via SPFM (include:amazonses.com), the domain's two DKIM keys (RSA and Ed25519, RFC 8463), a starting DMARC record (p=none, reports to dmarc@ the domain) and the client set-up SRV records of RFC 6186 and RFC 8314 (_submissions 465, _imaps 993, _pop3s 995). Every record is in a group (mx, spf, dkim, dmarc, srv) so the service applies only what is missing; it applies dmarc only when the domain has no DMARC record at all. Requests are always signed (syncPubKeyDomain mailkern.com, key _dcpubkeyv1).

Justifications for the points below:
- `%mxhost%` (MX pointsTo) and `%clienthost%` (SRV target) are bare variables: they are the mail server's host names, a deployment setting that is not fixed yet. Every request is signed, so only Mailkern can produce a link with them. The record hosts are fixed (`@`), so a variable never chooses where a record goes.
- `%dkimrsakey%` and `%dkimedkey%` sit after the fixed prefixes `v=DKIM1; k=rsa; p=` and `v=DKIM1; k=ed25519; p=`. The DKIM hosts are `%dkimrsa%._domainkey` and `%dkimed%._domainkey`, with the suffix fixed; the selectors change at key rotation.
- No `logoUrl` yet; the logo goes to DNS providers directly when onboarding.

## Type of change

Please mark options that are relevant.

- [x] New template
- [ ] Bug fix (non-breaking change which fixes an issue in the template)
- [ ] New feature (non-breaking change which adds functionality to the template)
- [ ] Breaking change (fix or feature that would cause existing template behavior to be not backward compatible)

# How Has This Been Tested?

Please mark the following checks done
- [x] Template functionality checked using [Online Editor](https://domainconnect.paulonet.eu/dc/free/templateedit)
- [x] Template file name follows the pattern `<providerId>.<serviceId>.json`
- [ ] resource URL provided with `logoUrl` is actually served by a webserver (no logoUrl in this template)

# Checklist of common problems

Mark all the checkboxes after conducting the check. Comment on any point which is not fulfilled.
See [Template Quality Guidelines](../README.md#template-quality-guidelines) for details and rationale on each rule.

- [x] `syncPubKeyDomain` is set — **this is mandatory**; omitting it requires explicit justification in the PR description or the PR will be rejected
- [x] `warnPhishing` is **not** set alongside `syncPubKeyDomain` — the two must not appear together
- [x] `syncRedirectDomain` is set whenever the template uses `redirect_uri` in the synchronous flow
- [x] no TXT record contains SPF content (`"v=spf1 ..."`) — use the `SPFM` record type instead
- [x] `txtConflictMatchingMode` is set on every TXT record that must be unique per label or content prefix (e.g. DMARC)
- [x] no variable is used as a bare full record value (e.g. `@ TXT "%foo%"`) unless necessary — prefer `@ TXT "service-foo=%foo%"`; if bare, justify in the PR description
- [x] no bare variable is used as the full `host` label — the non-variable parts are fixed to limit misuse (e.g. `%dkimkey%._domainkey`, not `%dkimhost%`); if bare, justify in the PR description
- [x] no variable is used in the `host` field to create a subdomain — use the `host` parameter or `multiInstance` instead
- [x] `%host%` does not appear explicitly in any `host` attribute
- [x] `essential` is set to `OnApply` on records the end user may need to modify or remove without breaking the template (e.g. DMARC)

## Online Editor test results

**Editor test link(s):** 
<!-- PASTE the two "Copy Markdown" links here: apex (example.com) and host (mail.example.com) -->
```
