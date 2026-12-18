# Draft: email to Cloudflare to enable the template

Ready to send once the owner says yes, and only after the Templates pull request is merged. Sending mail to someone outside is his decision. Attach the Mailkern logo as SVG. If the owner wants to test first, add the ID of the Cloudflare account that holds his test domain under point 5; otherwise leave point 5 out.

**To:** domain-connect@cloudflare.com
**Subject:** Domain Connect onboarding: mailkern.com / mail

```text
Hello,

We would like to onboard our Domain Connect template for Cloudflare.

1. Template:
   mailkern.com / mail
   https://github.com/Domain-Connect/Templates/blob/master/mailkern.com.mail.json
   (raw: https://raw.githubusercontent.com/Domain-Connect/Templates/master/mailkern.com.mail.json)

2. syncPubKeyDomain TXT records (signature key):
   _dcpubkeyv1.mailkern.com

3. Logo: attached as SVG.

4. Default proxy status: the template has no A, AAAA or CNAME records (only MX, SPFM, TXT and SRV), so there is nothing to proxy. If a value is needed: DNS only.

5. Cloudflare account ID for a first restricted test: <account ID>

Our apply requests are signed with the key above, with sig as the last parameter, and use groupId to apply only the records a domain is missing. redirect_uri points to app.mailkern.com.

Thank you,
The Mailkern team, SitePoint Systems ApS
```
