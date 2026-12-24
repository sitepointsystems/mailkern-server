# Connect your DNS (Domain Connect)

Work item #602. The mail domain page has a **Connect your DNS** button. It sends the user to their DNS provider's own page (Cloudflare and others). There they sign in, see every record, and the provider adds the records once they confirm. This is how Microsoft 365 sets up a domain. The protocol is **Domain Connect**, synchronous flow. Mailkern never holds an API key or any credential for the zone.

The same link comes from the REST API (`POST /v1/tenants/{tenant}/mail-domains/{mail_domain}/dns-connect`, `mail_domains.dns_connect`) and the MCP tool `mail_domains_dns_connect`.

Without the signing key (`DOMAIN_CONNECT_PRIVATE_KEY`), the feature is off. The page then shows only the records to copy, as before.

## What the primary sources say (read on 2026-12-08)

Sources:
- **The specification:** [Domain-Connect/spec](https://github.com/Domain-Connect/spec), `Domain Connect Spec Draft.adoc`, version 2.3, revision 67.
- **The shared templates:** the [Domain-Connect/Templates](https://github.com/Domain-Connect/Templates) README and its pull request template.
- **The template linter:** the [dc-template-linter](https://github.com/Domain-Connect/dc-template-linter) source, for its Cloudflare checks and severities.
- **Cloudflare's page:** [Domain Connect](https://developers.cloudflare.com/dns/reference/domain-connect/), last modified 2026-09-23.
- **The reference library:** [domainconnect_python](https://github.com/Domain-Connect/domainconnect_python), for discovery and signing.
- **The key checker:** the public key debug tool Cloudflare names, [dc-debug-pubkey](https://github.com/kerolasa/dc-debug-pubkey), for the key's TXT format.

| Question | Answer, and where |
|---|---|
| How is Cloudflare found for a domain? | Like any provider (spec, "DNS Provider Discovery"). The TXT record `_domainconnect.<zone>` names the provider's API host, possibly with a path. `GET https://<that>/v2/<zone>/settings` gives `providerId`, `providerName`, `urlSyncUX` and `urlAPI`; with no `urlSyncUX`, there is no synchronous flow. A 404 means the provider does not hold that zone. Then `GET <urlAPI>/v2/domainTemplates/providers/<providerId>/services/<serviceId>` answers 2xx when the template is supported and 404 when it is not. |
| What does the apply URL look like? | `<urlSyncUX>/v2/domainTemplates/providers/mailkern.com/services/mail/apply?<parameters>`. The parameters are `domain` (the zone), `host` (labels below it), `groupId` (comma-separated), the template's variables, and `redirect_uri`, then `key` and `sig` (spec, "Apply Template URL"). On return the provider adds `error` (`access_denied`, with `user_cancel` when the user cancelled), and `state` if one was sent. |
| Does Cloudflare require signed requests? | **Yes.** `sig` and `key` are required, the signature must be the last parameter, and `syncPubKeyDomain` is mandatory (Cloudflare page, "Apply template URL" and "Template definition"). The signature is RSA PKCS #1 v1.5 with SHA-256 over the query string without `sig` and `key`, in base64 (spec, "Digitally Sign Requests"; reference library). The public key is published as TXT records at `<key>.<syncPubKeyDomain>`, each `p=<n>,a=RS256,d=<part>`, and each must stay under 255 characters (debug tool). |
| What does the template need? | Named `providerId.serviceId.json` in lower case. The repository requires `syncPubKeyDomain`, and so does Cloudflare. No `warnPhishing` next to it. SPF only as `SPFM`, never as a TXT record. `txtConflictMatchingMode` on unique TXT records such as DMARC, and `essential: OnApply` on records the user may change (DMARC). No `%host%` in a host field. `syncRedirectDomain` when `redirect_uri` is used. Before review, a link to Online Editor test results (one test at the apex, one with a host) and the linter (`dc-template-linter -merge-or-fail` for the fast track, `-tolerate warn` must pass, `-cloudflare` for Cloudflare's rules). |
| How long does enabling take? | Cloudflare's page gives the steps: the template is merged, then an email to `domain-connect@cloudflare.com` lists the template links, the `syncPubKeyDomain` TXT names, an SVG logo, the default proxy status, and optionally an account ID to test with first. **It gives no time for onboarding.** Later template updates are picked up automatically, usually within eight hours. |
| What does Cloudflare ignore? | `state`, `serviceName`, `syncRedirectDomain` (it trusts the signed `redirect_uri`), `multiInstance`, `warnPhishing`, `hostRequired`, `essential`, `txtConflictMatchingMode` and `txtConflictMatchingPrefix`. A template TXT record conflicts with an existing one only when the content is identical. `SPFM` is supported: Cloudflare merges the rules into the existing SPF record, or creates one. The merged record ends in `~all`. |

**What I could not confirm:**
- **How long Cloudflare takes** to enable a new template after the email.
- **Cloudflare's live answers.** The value of Cloudflare's `_domainconnect` record, and whether it answers for a name below the zone, were not looked up live. Mailkern accepts a host with a path, and walks from the domain up to the zone.
- **How Cloudflare shows an existing MX record.** The spec says MX records conflict with each other and leaves it to the provider what to show. Cloudflare's page does not say whether an existing MX is shown and replaced, or kept beside the new one.
- **The exact bytes Cloudflare checks the signature against.** Mailkern signs exactly the query string it sends, encoded per RFC 3986. For every character our values contain, that is byte for byte what the reference library sends. Cloudflare could still re-encode before checking; a test with Cloudflare's restricted test account settles it.
- **Variables of groups not applied.** Mailkern sends only the variables of the groups it applies. The spec does not say whether a provider wants the others too.
- **Linter results.** The linter and the Online Editor were not run. Installing a tool from the internet needs the owner's yes, and the editor is a browser step. Two informational findings are expected under `-cloudflare`: DCTL5008 (conflict matching not supported) and DCTL5011 (`essential` not supported). The repository's rules require both fields for other providers, so they stay. A bare variable as the MX `pointsTo` and the SRV `target` needs a sentence of justification in the pull request; it is in the prepared text.

## The template

The template is `src/MailServer/DomainConnect/mailkern.com.mail.json`, the file to submit. It sits under `src/` so the production image contains it without a Dockerfile change. `php bin/domain-connect check` checks the rules Mailkern can check itself. A test proves that the template, applied as a provider applies it, writes exactly the records the mail domain page lists (Mailkern's own DKIM records apart, see below), at the apex and below it.

| Group | Records | Variables |
|---|---|---|
| `mx` | `@ MX 10 %mxhost%` | `mxhost`: `MAILSERVER_MX_HOST` |
| `spf` | `SPFM include:amazonses.com` (merged into an existing SPF record, never a second one) | none |
| `dkim` | `%dkimrsa%._domainkey TXT v=DKIM1; k=rsa; p=%dkimrsakey%` and the Ed25519 one | the domain's current selectors and public keys |
| `dmarc` | `_dmarc TXT v=DMARC1; p=none; rua=mailto:dmarc@%fqdn%` | none (`%fqdn%` is built in) |
| `srv` | `_submissions._tcp` 465, `_imaps._tcp` 993, `_pop3s._tcp` 995, each `0 1 … %clienthost%` (since #708 the domain page asks for `_pop3s._tcp` only where POP3 is served; the published template still writes it, harmless and optional, until a template update) | `clienthost`: `MAILSERVER_CLIENT_HOST` |

The proposed names are the owner's to change before submission:
- providerId `mailkern.com`;
- syncPubKeyDomain `mailkern.com`, with key ID `_dcpubkeyv1`, so the TXT records sit at `_dcpubkeyv1.mailkern.com`;
- syncRedirectDomain `app.mailkern.com` (it should match `PUBLIC_URL`).

If one changes, change it in the template, in `DomainConnectTemplate::PROVIDER_ID`/`SERVICE_ID` and in the drafts.

## What Mailkern asks the provider for

`mail_domains.dns_connect` first checks the records, like *Check now*. Then it asks only for the groups whose records are missing:
- **mx** when the platform names its MX host and the domain takes mail. A domain with inbound mail off keeps its MX, listed under `by_hand`. **An existing MX that points elsewhere is replaced only after the user sees it on the provider's confirmation page**: MX records conflict with each other in the protocol, the provider discloses the conflict, and the page says so beside the button.
- **spf** when SPF does not include SES. The provider merges the rule (`SPFM`).
- **dkim** never, since #1863 (the owner's choice): no mail uses Mailkern's own DKIM records, and SES's are set up on the sending domain. The group stays in the template for when Mailkern sends without SES.
- **dmarc** only when the domain has **no** DMARC record. Cloudflare ignores conflict matching, so it would add a second record beside a wrong one, and two DMARC records count as none. A wrong DMARC record is listed under `by_hand`.
- **srv** when the platform names its client host and an SRV record is missing.

If nothing is missing, no provider is asked at all (`nothing_to_apply`). Otherwise Mailkern discovers the provider and checks that it supports the template. It then builds the signed URL, with `redirect_uri` set to the domain's page. When the user comes back, the page runs a check and says what it found, or that the user cancelled. Discovery goes through the webhook SSRF guard, because the tenant controls the `_domainconnect` record: https only, no private or reserved address, the connection pinned to the checked address, no redirects, a 64 KiB cap and a 5-second timeout.

## The signing key

```sh
php bin/domain-connect keygen /a/safe/folder/domain-connect.pem   # outside the repository; refuses inside it
php bin/domain-connect records /a/safe/folder/domain-connect.pem  # the TXT records again
```

`keygen` writes an RSA 2048 key, PKCS #8 PEM, readable by its owner only, and refuses to overwrite a file. It prints only the TXT records to publish, never the key. The file's whole content becomes the secret `DOMAIN_CONNECT_PRIVATE_KEY`. Line breaks may be kept, dropped, or written as `\n`. A bad value stops the start with a message that names the setting and never shows its value. Tests make their own key and throw it away.

## What the owner must do before the button works

The plain step-by-step version, with every command and click and how to undo the live test, is [DOMAIN-CONNECT-OWNER-STEPS.md](DOMAIN-CONNECT-OWNER-STEPS.md).

1. **Confirm the names** in "The template": providerId, syncPubKeyDomain and key ID, syncRedirectDomain.
2. **Make the key** with `bin/domain-connect keygen` on a trusted machine and keep the file safe.
3. **Publish the TXT records** it prints at `_dcpubkeyv1.mailkern.com` (a DNS change on a Mailkern domain).
4. **Set the secret** `DOMAIN_CONNECT_PRIVATE_KEY` in Coolify and redeploy. Since work item #624, `docker-compose.yml` passes `DOMAIN_CONNECT_PRIVATE_KEY` and `DOMAIN_CONNECT_KEY_ID` to the web container. It also passes `MAILSERVER_MX_HOST` and `MAILSERVER_CLIENT_HOST` to web, worker and scheduler, so the scheduler's hourly check judges the same records. All four are empty by default, and empty means off, as before.
5. **Test and lint the template:** run the Online Editor (apex and host tests) and `dc-template-linter`. Then open the pull request to Domain-Connect/Templates with `docs/domain-connect/templates-pull-request.md`. Publishing it is the owner's yes.
6. **Write to Cloudflare** once it is merged: send `docs/domain-connect/cloudflare-email.md`, with an SVG logo attached and optionally a Cloudflare account ID for a restricted test first. Sending it is the owner's yes.
7. **Run one live test** on the owner's own Cloudflare domain: add it as a mail domain, press *Connect your DNS*, confirm at Cloudflare, and see the check find the records. This test is out of this slice's scope.
