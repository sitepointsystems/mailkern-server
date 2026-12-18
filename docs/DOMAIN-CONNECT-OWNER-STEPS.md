# Connect your DNS: the owner's steps

This is the step-by-step list for switching on **Connect your DNS** (the button that lets Cloudflare add a mail domain's records) and testing it on your own domain. It is written for someone who does not write code. The technical background is in [DOMAIN-CONNECT.md](DOMAIN-CONNECT.md).

**What depends on Cloudflare.** Steps 1 to 6 are yours alone and can be done today. Step 10, the full test where Cloudflare really adds the records, only works after Cloudflare has switched on Mailkern's template (steps 8 and 9). Cloudflare gives no time for that, so this list gives no date. Until then, step 10 still shows that the button works up to Cloudflare's door. Cloudflare then answers: "Cloudflare offers Domain Connect, but has not enabled Mailkern's template yet."

**Safe to leave half done.** Until step 5, production behaves exactly as it does today. Without the key there is no button, and the page lists the records to copy by hand, as before.

1. **Wait for this change to reach production's branch.** Coolify deploys from `main`. The change that lets the settings through to the app (work item #624) goes into `develop` first and reaches `main` with the next release, which Nexus asks you about. Before that release, setting the variables in step 5 has no effect.

2. **Make the signing key on your own PC.** Run this in PowerShell, from the Mailkern folder (for example `C:\Projects\nexus-agents\code\mailkern`):
   ```powershell
   mkdir $HOME\mailkern-keys
   php bin/domain-connect keygen $HOME\mailkern-keys\domain-connect.pem
   ```
   - It writes the key to that file and prints only public things: the TXT records for step 3. The key itself is never printed.
   - It refuses to write inside the Mailkern folder, so the key can never end up in git. It also refuses to overwrite an existing key.
   - Keep the file where only you can reach it. **Not** in the Mailkern folder, Google Drive, the Obsidian vault, a chat or an email. A copy in your password manager is a good backup.
   - Make the key only once. A new key means new TXT records and an update at Cloudflare.

3. **Publish the TXT records.** Where the DNS of `mailkern.com` is managed, add the records that step 2 printed. They all go at the same name, `_dcpubkeyv1.mailkern.com`, usually two records, each starting `p=1,a=RS256,d=` and `p=2,a=RS256,d=`.
   - Copy each value exactly, without the surrounding quotes. TTL 3600 (1 hour) or "Auto" is fine.
   - To print them again later: `php bin/domain-connect records $HOME\mailkern-keys\domain-connect.pem`.

4. **Check that the TXT records are visible to the world.** After a few minutes, run:
   ```powershell
   nslookup -type=TXT _dcpubkeyv1.mailkern.com 1.1.1.1
   ```
   Or open `https://dns.google/query?name=_dcpubkeyv1.mailkern.com&rr_type=TXT` in a browser. You should see the same records as in step 3, every character the same.

5. **Set the variables in Coolify, then redeploy once.** In Coolify, open the Mailkern project, then the application, then the **Environment Variables** tab. After the release in step 1 it lists these names. Fill them in and save:

   | Variable | Value |
   |---|---|
   | `DOMAIN_CONNECT_PRIVATE_KEY` | The whole key file. To copy it as one line without showing it, run `((Get-Content $HOME\mailkern-keys\domain-connect.pem) -join '') \| Set-Clipboard` in PowerShell, then paste. |
   | `DOMAIN_CONNECT_KEY_ID` | Leave empty: it then means `_dcpubkeyv1`. Fill it in only if you made the key with another `--key-id`. |
   | `MAILSERVER_MX_HOST` | **Leave empty for now** (see the warning below). With the mail server's go-live (#369), the mail server's MX host. |
   | `MAILSERVER_CLIENT_HOST` | Leave empty for now. With the go-live, the host mail apps connect to. |

   Then press **Redeploy** once. When it is done, the Mailkern login page should open as usual.

   > **Warning: why the two mail host names stay empty for the test.** The mail server is not live yet (#369). With `MAILSERVER_MX_HOST` set, the button would ask Cloudflare to point your test domain's MX record at a server that does not receive mail yet, so mail sent to that domain would not arrive. With both left empty, the button only asks for SPF, DKIM and DMARC. Those three do not change where mail goes.

   **If the key was pasted wrong:** the deploy still looks green, because the container starts. But every Mailkern page answers "Service misconfigured" with a request id. The application's logs in Coolify (the **Logs** tab of the web container) show a line like `mailkern: …ConfigException: DOMAIN_CONNECT_PRIVATE_KEY is not a PKCS #8 private key …`. The line names the setting and never shows its value. To recover, clear `DOMAIN_CONNECT_PRIVATE_KEY` (or paste it again correctly) and press **Redeploy**. A bad `MAILSERVER_MX_HOST` or `MAILSERVER_CLIENT_HOST` does the same, with its own name in the log line.

6. **Check the template and test it in the Online Editor.** In the Mailkern folder, run `php bin/domain-connect check`. It should say: "The template follows the rules Mailkern checks." Then follow "Before opening it" in [domain-connect/templates-pull-request.md](domain-connect/templates-pull-request.md):
   - paste the template (`src/MailServer/DomainConnect/mailkern.com.mail.json`) into the Online Editor;
   - test "apply" at the apex and with host `mail`;
   - run the three `dc-template-linter` commands.

   Installing the linter means installing a tool from the internet, which is your decision. Without it, the Templates maintainers run the same checks on the pull request.

7. **Open the public pull request to Domain-Connect/Templates.** Use the prepared title and text in [domain-connect/templates-pull-request.md](domain-connect/templates-pull-request.md), with the two Online Editor links from step 6. This is public and is your decision. It depends on the Templates maintainers: they review and merge it, with no promised time.

8. **Write to Cloudflare once the pull request is merged.** Send the prepared email in [domain-connect/cloudflare-email.md](domain-connect/cloudflare-email.md) to `domain-connect@cloudflare.com`, with an SVG logo attached. Optionally, add your Cloudflare account ID so they enable it for your account first, for the test. Sending it is your decision.

9. **Wait for Cloudflare's answer.** This step is entirely Cloudflare's. Their documentation gives no time for it.

10. **The live test on your own Cloudflare domain.** Use a domain whose DNS is at Cloudflare and that you can afford to touch. A spare domain is best.
    1. **Before you start, save the current records.** In the Cloudflare dashboard, open the domain, then **DNS**, then **Records**, then **Import and Export**, then **Export**. Keep the file. Note especially the current SPF record (the TXT record starting `v=spf1`), if there is one.
    2. **In Mailkern**, add the domain as a mail domain in a tenant you own and open its page. You should see a card "Let your DNS provider add the records" with the button **Connect your DNS**. No card means the key is not set (step 5), or the domain's records are already complete.
    3. **Press Connect your DNS.**
       - *Before Cloudflare has enabled the template*, you stay in Mailkern with the message "Cloudflare offers Domain Connect, but has not enabled Mailkern's template yet." That is the expected result before step 9, and it proves everything up to Cloudflare works.
       - *After Cloudflare has enabled it*, you land on a Cloudflare page. Sign in if asked. It lists every record it will add. You should see a TXT record `_dmarc` (only if the domain had no DMARC record), two DKIM TXT records ending in `._domainkey`, and an SPF change adding `include:amazonses.com`.
    4. **Confirm at Cloudflare.** You come back to the Mailkern domain page, which checks the records and says what it found. The SPF, DMARC and DKIM rows should turn to *found* within a few minutes. Press *Check now* if they are still pending.
    5. **Or cancel at Cloudflare.** You come back to Mailkern with a note that you cancelled, and nothing was changed.

11. **Undo the test.**
    - **The records:** in Cloudflare, open **DNS**, then **Records**. Delete the `_dmarc` TXT record (only if the test added it) and the two `…._domainkey` TXT records. Then set the SPF record back to the value you saved in step 10.1. Cloudflare merged `include:amazonses.com` into it, and its merged record ends in `~all` even if yours ended in `-all`. If the domain had no SPF record before, delete the one the test added.
    - **The domain in Mailkern:** delete the test mail domain on its page.
    - **The button, if you want it gone again:** clear `DOMAIN_CONNECT_PRIVATE_KEY` in Coolify and press **Redeploy**. The page then lists the records to copy by hand, as before. The TXT records from step 3 may stay; they reveal nothing secret.
