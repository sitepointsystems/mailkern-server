# Test sheet: real life testing of the mail server

Work item #998, for item #665. Run it on the server of [TEST-SERVER.md](TEST-SERVER.md), after that runbook's step 6 and a first clean run of `bin/test-server-check`. Each test says **what to do**, **what a pass looks like**, and **what to look at** (the mail trace and the logs). Write the result of each test in the report table at the end: pass, fail with the time, or not run with the reason.

Names: `example.com` is the test domain, `mail.example.com` the mail host, `alice@example.com` and `bob@example.com` the test mailboxes, `you@gmail.example` stands for **your own** Gmail address and `you@outlook.example` for your own Outlook.com address. Outside services (spam score checkers, TLS checkers, Gmail, Outlook.com) are **verifiers only**: MAILSERVER.md, principle 2, forbids code or automated tests that depend on them, and this sheet is manual.

## How to look: the trace and the logs

- **The mail trace** shows each step of a message through the server. In the admin UI: the tenant's *Mail traces*, filtered by sender or recipient (the whole address). By API: `GET /v1/tenants/{tenant}/mail-traces?recipient=alice@example.com` and then `GET …/mail-traces/{trace}` (scope `mail_traces:read`). Outcomes: `accepted`, `rejected`, `tag`, `quarantine`. A message's id is `tr_…` plus `.1`, `.2`. Events are kept for 30 days.
- **The logs** of the mail server: `docker compose logs --since 15m mk-mail`. Filter on the trace id, the address or `result=failed`. A log never holds a password, a key or a message body; if one does, that is a bug to report at once.
- **The control plane's log:** `docker compose logs --since 15m web worker`. The sending path to SES and the delivery feedback are in the worker's.
- **The received message's source** (Gmail: *Show original*; Outlook.com: *View message source*; Thunderbird: Ctrl+U) shows `Authentication-Results`, `Received` and `DKIM-Signature`.
- **The platform's health:** `docker compose ps`, `docker compose exec -T mk-mail /mk-mail healthcheck`, and the dashboard of the admin UI.

## 1. The machine's checks

**Do:** from another network than the server's: `php bin/test-server-check --domain example.com --mail-host mail.example.com --ip 203.0.113.10 --api https://app.example.com --tenant tnt_…` with `MK_CHECK_API_KEY`, `MK_CHECK_USER` and `MK_CHECK_PASSWORD` set (TEST-SERVER.md, step 6).
**Pass:** no `FAIL` line, exit code 0. A `WARN` is read and explained in the report; a `SKIP` says what was missing.
**Look at:** a failed line names what failed. For the loopback line, the trace of `alice@example.com` and `docker compose logs mk-mail`.

## 2. Mail out: to Gmail and Outlook.com

Needs the tenant's SES connection and a verified sending domain, out of the SES sandbox (TEST-SERVER.md, step 6.3).

**Do:**
1. Send from `alice@example.com` (through a mail client on submission, test 8, or the web client) to `you@gmail.example` and to `you@outlook.example`: one plain text, one with an HTML body and a 1 MB attachment, one with a non-ASCII subject.
2. Reply from Gmail and Outlook.com to each.

**Pass:**
- All three arrive in the **Inbox**, not in spam, within two minutes.
- In Gmail's *Show original*: `SPF: PASS`, `DKIM: PASS` with `d=example.com` (or SES's own domain, see test 7), `DMARC: PASS`.
- The padlock is not red (TLS from SES to Gmail; SES's own side, not ours).
- The attachment opens; the subject is intact.

**Look at:** the trace of the sent message shows the hand-over to SES; the worker's log shows SES's `MessageId`; the delivery feedback arrives (the message's state in the admin UI moves to `delivered`). A bounce shows the reason there.

## 3. Mail in: from Gmail and Outlook.com

**Do:** send from Gmail and from Outlook.com to `alice@example.com`: plain text, HTML with an inline image, a 10 MB attachment, and one to `alice@example.com` and `bob@example.com` together.

**Pass:** each arrives in the INBOX of the mailbox within a minute (check by IMAP in test 8 and in the web client, test 11); the attachment is whole (compare its checksum with the original: `sha256sum`); both recipients got their copy.
**Look at:** the trace shows the connection (the sender's address and name), SPF, DKIM and DMARC verdicts, the spam verdict and the delivery into each mailbox. In the log: the connection from the sender's server, `STARTTLS` (see test 4) and the delivery.

## 4. TLS on port 25, as the others see it

Needs ACME for the mail host (TEST-SERVER.md, step 3). Without it this test is expected to fail, and that is the finding.

**Do:** send from Gmail to `alice@example.com`. Open the message's source on the **receiving** side: the `Received` header Mailkern wrote.
**Pass:** the `Received:` line from Mailkern says `with ESMTPS` (the sender's own line from Gmail says `with ESMTPS` and a cipher too), and the trace's connection event shows TLS.
**Look at:** the log line of the connection, and `echo | openssl s_client -starttls smtp -connect mail.example.com:25 -servername mail.example.com` (the chain verifies, the certificate names `mail.example.com`).

## 5. STARTTLS and the TLS versions, by an external checker

**Do:**
1. Run an outside checker against the mail host: <https://www.checktls.com/> ("Test Receiver" on `alice@example.com`), and an SSL Labs-style test for port 443 (<https://www.ssllabs.com/ssltest/>, host `mail.example.com`). For the other mail ports, the script's TLS lines and `openssl` (`s_client -connect mail.example.com:993`, `-starttls smtp -connect mail.example.com:587`, with `-tls1_2` and `-tls1_3`; `-tls1_1` must fail).
2. Check that AUTH is not offered before TLS: `openssl s_client -starttls smtp -connect mail.example.com:587 -ign_eof` and read the EHLO answer of the first line before STARTTLS (type `EHLO test`).

**Pass:**
- The certificate is valid, from a trusted CA, and names the host. The chain is complete.
- **TLS 1.2 and 1.3 are accepted, TLS 1.1 and 1.0 and SSL are refused** on 25, 465, 587, 993, 995 and 110 (STLS).
- On 587, 110 and 25 `AUTH` is absent from the answer before STARTTLS; on 25 it is never offered.
- The checker's grade for 443 is A or better; no weak cipher on the mail ports (no RC4, no 3DES, no export, no CBC-SHA1-only list).

**Look at:** the log of each handshake refusal (a refused old version is logged as a TLS error, not a crash).

## 6. The spam score

**Do:** on <https://www.mail-tester.com/> take the one-time address, send from `alice@example.com` through SES (as test 2) a normal message: a subject, a paragraph or two, a link to `https://example.com/`, no marketing text. Press *Then check your score*. The free service allows a few checks a day.
**Pass: 9 out of 10 or better** (the score to beat), and in its list: SPF, DKIM and DMARC pass; the message is not on a blocklist; the address has reverse DNS; no HTML or content penalty that is Mailkern's. A 10/10 is the aim. Anything under 9: copy the full report into the notes and say which line costs the points. A missing unsubscribe header, or a blocklist entry of a new address, is not Mailkern's fault; say so but report it.
**Look at:** for mail **in** (the other direction): send the GTUBE test string (the public SpamAssassin sample, see MAILSERVER.md section 4) from Gmail to `alice@example.com`: the trace shows `quarantine` or `tag`, the message is not in the Inbox, and the quarantine screen lists it. Release it from there, and see it arrive in the Inbox.

## 7. DKIM, SPF and DMARC on received mail, and alignment

**Do:**
1. Open the source of the message Gmail and Outlook.com received in test 2, and the one Mailkern received in test 3.
2. Send a mail from `alice@example.com` to a mailbox on a service that shows authentication in full (Gmail's *Show original* is enough).

**Pass:**
- Received at Gmail from Mailkern: `spf=pass`, `dkim=pass header.d=example.com` **or** `dkim=pass header.d=amazonses.com` **and** `dmarc=pass` (DMARC needs one *aligned* pass: SPF aligned means the envelope sender's domain is `example.com`, which SES makes it with a custom MAIL FROM domain; if it does not, DKIM alignment must carry DMARC: `header.d=example.com` is aligned, `amazonses.com` is not). Say in the report which one carried DMARC.
- OPERATIONS.md, stage 2: no `mailkern-*` DKIM signature in the original when the SES path signs (Mailkern adds none there).
- Received at Mailkern (test 3): the `Authentication-Results` header written by `mail.example.com` shows `spf=pass`, `dkim=pass`, `dmarc=pass` for Gmail's mail, and carries no header of the sender claiming to be ours.
- A forged mail (below) fails.

**Forgery:** `swaks` or `openssl s_client` from a machine that is not authorised: `swaks --to alice@example.com --from bob@example.com --server mail.example.com --port 25` (a message with a From of our own domain, from an address that is not Mailkern's SES). **Pass:** accepted or rejected per the DMARC policy of `example.com` (`p=none` accepts it, tagged `dmarc=fail` in the trace); after changing the policy to `p=quarantine` it is held. Put the policy back afterwards.
**Look at:** the trace's authentication events (the verdicts and their reasons) and the log.

## 8. Real clients: IMAP and submission (and POP3)

Run all four. Each client with the mailbox's address as the user, and the mailbox's password or an app password.

**Do, for each of Thunderbird, Apple Mail (macOS), iOS Mail and an Android client (Gmail app's "Other", or FairEmail):**
1. **Set up from the address alone:** type only `alice@example.com` and the password. Thunderbird finds the settings by autoconfig; the others by the SRV records and Autodiscover (set-up pages: the mailbox's "Set up on a phone or computer" page, and `php bin/client-discovery alice@example.com` from a computer says what each client will find).
2. If the client does not find them: set up by hand: incoming IMAP `mail.example.com` 993 SSL/TLS, outgoing `mail.example.com` 465 SSL/TLS (or 587 STARTTLS), user name the whole address.
3. See the folders (Inbox, Sent, Drafts, Trash, Junk, Archive) with the right icons (special-use).
4. Read the messages of test 3; move one to a folder; mark one read, one flagged; delete one (it goes to Trash).
5. Send mail to `bob@example.com`, to Gmail and to Outlook.com, with an attachment. A copy is in Sent.
6. Leave the client open and send a mail to `alice@example.com` from Gmail: it appears **within seconds** (IMAP IDLE; on iOS Mail, by fetch or push, which is slower: say which).
7. Import nothing yet. Note any certificate warning, any password prompt that repeats, any "cannot send".

**Pass:** no certificate warning; steps 3 to 7 work; the same state (read, flags, folders) shows in a second client at once; sent mail arrives.
**POP3 (once, Thunderbird):** add the account as POP3 on 995 SSL/TLS; the Inbox's messages come down; mark the mailbox's POP3 checkbox first (protocol `pop3`). Port 110 with STLS: the client must refuse the login before STLS.
**Look at:** the log: `imap login`, `smtp auth … result=…`. A wrong password makes `smtp login failed` (or `imap login failed`, `pop3 login failed`) with `remote_ip`, the client address, and the attempt number; **after repeated failures the address is limited**: try five wrong passwords from the PC and see the limit, then check that the right one works from the phone's address.

## 9. Calendars and contacts on a phone (CalDAV and CardDAV)

**Do:**
1. **iPhone:** Settings, Calendar (and Contacts), Accounts, Add Account, Other, *Add CalDAV Account* (and *Add CardDAV Account*): server `mail.example.com`, the user name and an app password. (The mailbox needs its "CalDAV and CardDAV" checkbox on.) Or scan the mailbox's set-up profile QR code (one use, 10 minutes: a profile signed by the mail host's certificate shows as *Verified*).
2. **Android:** DAVx5, *Login with URL and user name*, `https://mail.example.com`, the same login. Or from the address alone (it reads the SRV and TXT records).
3. Make an event with a reminder and a repeat on the phone; make a contact with a photo and two addresses. See both in Thunderbird (the "Add calendar" network setup: `https://mail.example.com/dav/`).
4. Send an invitation to `bob@example.com`; accept it as bob; see it on the phone.
5. Delete the event and the contact on the phone; they go from the other client.
6. **A to-do that rings (#2271), on the iPhone:** in the CalDAV account turn on *Reminders*. Let an assistant connected to the mailbox (`/jmap/mcp`) make a to-do due in 15 minutes. It shows in the Reminders app, in the list *Tasks*. Lock the phone: it alerts at that time. Then let it make one due in 15 minutes with `reminders: []`: it shows, and note whether it stays silent.

**Pass:** all of the above, with no "cannot verify server identity". The recurring event shows on the right days; the photo is kept.
**Look at:** `curl -si https://mail.example.com/.well-known/caldav` and `/carddav` answer a redirect; `php bin/client-discovery alice@example.com` ends with no failed step; the log of the 4xx and 5xx of `/dav/`.

## 10. An extension's device check

Only where the image is built with an extension that serves devices of its own. Its docs hold the steps, what a pass looks like and what to read; the core has none (#1491). Without such an extension, mark it not run.

## 11. The web client on the host

**Do:**
1. `php bin/webmail-check https://mail.example.com` from a computer.
2. Open `https://mail.example.com/` in a browser, sign in as `alice@example.com` with the mailbox's own password (not an app password). Read, write, reply, search, flag, move; attach a file of 20 MB; drag a message into a folder.
3. Open the account page `https://mail.example.com/jmap/account`: change the password and make and revoke an app password. Making one asks for the current password: try a wrong one first, and an app password.
4. Sign out; the browser's back button shows no mail.

**Pass:** the check exits 0; the page loads over https with no mixed content warning; the placeholder says "The route works" if no release of the client is built in; sending works (test 2); a wrong password or an app password makes no app password, and the form says why; a session ends at sign-out.
**Look at:** the browser's console (no failed request, no CORS error: one origin), the log of `/jmap/auth/`, and the audit log of the tenant (sign-in and password change are recorded under the mailbox's address).

## 12. A shared mailbox, and send as

**Do:**
1. Create a shared mailbox `team@example.com` in the tenant, with `alice@example.com` as a member and `bob@example.com` not.
2. Send to `team@example.com` from Gmail: it appears in alice's client under the shared folder (Thunderbird, IMAP: the shared mailbox is a namespace of its own) and in the web client; not for bob.
3. As alice, send **as** `team@example.com` (choose it as the From) to Gmail. Then as bob try to do the same.
4. Give bob the right "post" on the shared Inbox (or add him as a member), send as the team again; take the right away and try once more.

**Pass:**
- The mail from alice has From `team@example.com`; Gmail shows `dkim=pass` and `dmarc=pass`; a copy is in the shared mailbox's Sent folder.
- Bob's first attempt is refused (`553 5.7.1` on submission, `forbiddenFrom` over JMAP), and again after the right is taken away, at once.
- Mail for the team is not seen by anyone who is not a member.
**Look at:** the trace says "send as" and names who; the log names who sent as whom; the audit trail shows the membership changes.

## 13. Retention and a litigation hold

**Do:**
1. Set the tenant's retention: Trash emptied after 1 day (`mail_trash_days`), and for the test a mail age of 7 days (`mail_days`) — in a **throw-away mailbox** `retention@example.com`, never alice's mail you want to keep. The mail server applies the policy every hour, from the date a message was **put there**; put messages in with a back-dated `Date:` and `APPEND` only tests the *Trash* rule. Say in the report how the age was made.
2. Put a message in Trash, wait one sweep (an hour) or restart mk-mail, see it go. A message in Junk goes the same after `mail_junk_days`.
3. **Place a litigation hold** on `retention@example.com` (a reason is required). Delete a message from Inbox over IMAP, and another over JMAP (the web client); empty Trash.
4. Remove the hold; wait 24 hours (the kept messages are released then). Placed by the tenant's own owner, it is lifted by a platform operator (or, in a child tenant, by its managing tenant), with the mailbox's address typed in the box under the reason (#969). Try lifting it as the owner who placed it first: refused.
5. Try to erase the mailbox while it is on hold.

**Pass:** step 2: the Trash message is gone after the sweep, Inbox mail stays. Step 3: the messages vanish from every client **but are kept in the hold area** (visible in the store and in a backup: `mk-admin backup` then `verify-backup` counts `held=…`; the line `backup … held=N` shows them); the quota does not count them. Step 4: the owner's lift is refused, naming who may; the operator's is taken; they are released after 24 hours. Step 5: refused.
**Look at:** the audit events `mailbox.hold_placed` and `mailbox.hold_removed`; mk-mail's log of the sweep (counts, no message content); `/healthz` of mk-mail on the internal port. While the control plane cannot be reached mk-mail treats every mailbox as on hold: stop `web` for a minute (`docker compose stop web`, then `start`) during a delete and see it kept.

## 14. Import of a mailbox from a real IMAP account

**State of the code at the time of writing (see docs/PROGRESS.md):** the import engine is in (slice I2) and the Microsoft 365 source is next (I3); **the IMAP source (I5) is not built, and the "Import mail" page (I4) is not either.** A creation of an import answers `503 source_unavailable` today. So this test is **not runnable yet**; check PROGRESS.md and `nx backlog` before the test day. When the IMAP source is in:

**Do:** with a real IMAP account that has mail (a test account on any provider; not a mailbox you cannot lose), create an import into `alice@example.com` (the mailbox's *Imports*, or `POST /v1/tenants/{tenant}/mailboxes/{mailbox}/imports`): give the source host, user and an app password for it. Watch its progress. Run it a second time; pause and resume it; restart mk-mail in the middle.

**Pass:** folders map to Inbox, Sent, Drafts, Trash, Junk and the others as folders; flags (read, flagged, answered) and dates are kept; the count of messages in the source and in Mailkern is equal (compare per folder, by IMAP `STATUS`); a second run adds nothing twice; a message deleted afterwards does not come back; a full quota pauses it (`quota_full`) and resume goes on; a restart goes on where it stopped.
**Not runnable yet, fallback:** copy a folder from a real account with a mail client (drag a folder in Thunderbird between accounts), which exercises IMAP `APPEND` over the same store; say so in the report.
**Look at:** the progress counts in the admin UI, the audit events `mailbox.import_*`, mk-mail's log of the engine. No refresh token or password in any log.

## 15. Backup and restore of a tenant

**Do:**
1. Note the state of `alice@example.com`: the folder list with the message count of each (IMAP `STATUS`), one message's checksum.
2. `docker compose exec -T mk-mail /mk-admin backup`: one line per tenant: `backup <tenant> <file> mailboxes=… folders=… messages=… held=… bytes=… vanished=… unknown=…`.
3. `docker compose exec -T mk-mail /mk-admin verify-backup -store /var/lib/mailkern-mail -tmp /var/lib/mailkern-mail/backups /var/lib/mailkern-mail/backups/<file>`.
4. Restore (OPERATIONS.md, "One tenant, the server otherwise fine"): stop mk-mail; **move the tenant's directory aside** (`tenants/<tenant id>` to `tenants-aside/<tenant id>-<date>`: the owner's step, it is a move in the volume); run `restore` with the image; start mk-mail. On this single test server you may try the whole case, "The whole server lost", into an empty volume on a **second** machine; say which one you did.
5. Log in as alice again; compare the folders, counts and the checksum.

**Pass:** the backup exits 0 with every tenant; `verify-backup` reports `missing` 0 (or a few that were expunged during the backup), `damaged` 0; after the restore every folder and message is as before, UIDs and flags kept (the client does not re-download everything: UIDVALIDITY is unchanged).
**Look at:** the report's counts, the log of the restore, `/healthz` after the start. Write the date and the counts in `mailserver/README.md`, "Backups", as OPERATIONS.md asks.

## 16. A restart under load

**Do:**
1. Start a stream of mail: from a shell, `for i in $(seq 1 200); do printf 'Subject: load %s\n\nbody\n' "$i" | swaks --to alice@example.com --from sender@example.net --server mail.example.com --port 25 --data - ; done` from an outside machine (this uses port 25, a real sender address of your own; stop it at once if anything looks wrong), and at the same time have a client with IDLE open and the web client open.
2. In the middle: `docker compose restart mk-mail` (it gets 30 seconds to stop). Then once more with `docker kill -s KILL <mk-mail container>` for a crash (**only on this test server**).
3. Wait for the stream to end; count.

**Pass:** the number of messages in alice's Inbox equals the number sent (accepted with `250` and not lost): messages that got a `250` are all there, exactly once; the others were refused or deferred (`421`, `451`) and the sender would have tried again, so the script's non-`250` count plus the Inbox count is 200; no corrupt folder (`mk-admin` or IMAP `SELECT` of every folder works); IDLE clients reconnect; held Pings (test 10) end and phones ping again; after the crash the spool is replayed at start (`spool/inbound/` is empty within a minute).
**Look at:** the log at stop (open SMTP sessions told `421`) and at start (the spool replayed), `/healthz` `spool` counts and the age alarm, the trace of the messages around the restart (no message with a delivery event twice).

## Report

| # | Test | Result | Time | Notes (trace id, log line, what failed) |
|---|---|---|---|---|
| 1 | The machine's checks | | | |
| 2 | Mail out, Gmail and Outlook.com | | | |
| 3 | Mail in, Gmail and Outlook.com | | | |
| 4 | TLS on port 25 | | | |
| 5 | STARTTLS and TLS versions | | | |
| 6 | Spam score (score to beat: 9 of 10) | | | |
| 7 | DKIM, SPF, DMARC and alignment | | | |
| 8 | Real clients, IMAP and submission, POP3 | | | |
| 9 | CalDAV and CardDAV on a phone | | | |
| 10 | An extension's device check | | | |
| 11 | The web client | | | |
| 12 | Shared mailbox and send as | | | |
| 13 | Retention and litigation hold | | | |
| 14 | Import from a real IMAP account | | | |
| 15 | Backup and restore of a tenant | | | |
| 16 | A restart under load | | | |

Report a failure to Nexus with the test number, the time (with the time zone), the trace id and the log lines; do not paste a password, an app password, a token or a message body.
