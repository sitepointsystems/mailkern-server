# The local demo: a real mail client against Mailkern's own IMAP and SMTP

This is how to try Mailkern's mail server from a mail client on this PC: Thunderbird, Outlook, or Apple Mail on a Mac. Everything runs in the local compose stack, and **nothing is published beyond 127.0.0.1**. The certificate is a self-signed one made on this machine. Real certificates (ACME), DNS, the public ports and sending to the outside world come later, with the owner's approvals.

Work item #483. The design is [`MAILSERVER.md`](MAILSERVER.md); what is built is in [`PROGRESS.md`](PROGRESS.md).

## 1. Start it

You need Docker Desktop. Run one command in the repository's folder:

```
docker compose -p mailkern-demo -f compose.local.yml --profile mailserver up -d --build --wait web-internal mk-mail-live
```

It builds the images and starts MariaDB, Redis, the control plane's internal API (`web-internal`) and the mail server (`mk-mail-live`). Before the mail server starts, two one-shot steps run:

- **`dev-cert`** runs `mk-admin dev-cert` to make a self-signed certificate for `localhost`, `127.0.0.1` and `::1`, valid for 30 days, in `var/dev-tls/`.
  - A certificate that is still valid for another day is kept, so a client that trusted it once keeps trusting it.
  - The key never leaves `var/dev-tls/key.pem`.
- **`demo-seed`** runs `php bin/mailkern mail:demo-setup` to make the tenant **MailKern**, the mail domain and two mailboxes, **demo1** and **demo2**.
  - Their passwords are written to **`var/demo/mailboxes.txt`**, under the date. They are not shown anywhere else, not even in the container log.
  - Running it again changes nothing that exists, and the passwords stay those of the first run.

**The domain** is `example.com` unless you give another. To use your own domain:

- in PowerShell, run `$env:MAILKERN_DEMO_DOMAIN = "mailkern.com"` before the command;
- in Git Bash, put `MAILKERN_DEMO_DOMAIN=mailkern.com` in front of it.

The domain is only a name inside this stack: no DNS is changed and no mail leaves the PC.

**The certificate's fingerprint**, to compare when the client asks you to trust it:

```
docker compose -p mailkern-demo -f compose.local.yml logs dev-cert
```

**The passwords:** open `var/demo/mailboxes.txt`. The last block that says `Added mailbox … Password: …` for demo1 and demo2 is current.

## 2. Client settings

| | Incoming (IMAP) | Outgoing (SMTP submission) |
|---|---|---|
| Server | `127.0.0.1` (or `localhost`) | `127.0.0.1` (or `localhost`) |
| Port and security | **1993, SSL/TLS** (993 inside), or 1143 with STARTTLS (143 inside) | **1465, SSL/TLS** (465 inside), or 1587 with STARTTLS (587 inside) |
| User name | the whole address, such as `demo1@example.com` | the same |
| Password | from `var/demo/mailboxes.txt` | the same |
| Authentication | normal password (PLAIN or LOGIN, only inside TLS) | the same |

- **Host ports:** the host ports start with 1 so they do not clash with anything on the PC. To use the standard ports, set `MK_LIVE_IMAPS_PORT=993`, `MK_LIVE_IMAP_PORT=143`, `MK_LIVE_SUBMISSIONS_PORT=465`, `MK_LIVE_SUBMISSION_PORT=587` and `MK_LIVE_SMTP_PORT=25` (each optional) before the command. They are still published on 127.0.0.1 only.
- **SMTP receive** (what another server would use) is on 127.0.0.1:2525, without a login.
- **Sending to the outside:** mail to another domain goes out through the tenant's own SES connection (M2.3), from a verified sending domain only. The demo tenant has no SES connection and no sending domain, so the message is refused after it is written: `550 5.7.1 Not sent: example.com is not one of this tenant's sending domains. …`. Nothing leaves the PC.

### Thunderbird, from the address alone (work item #515)

The control plane answers Thunderbird's autoconfig. On the internet Thunderbird finds it under `autoconfig.<domain>` or the MX host's domain. This PC has no DNS for that, so you point Thunderbird at the local answer once. Thunderbird then needs only the address and the password: no server fields.

1. Start the stack with `web` as well: add `web` to the command of section 1 (`… --wait web web-internal mk-mail-live`). Check that it answers by opening `http://127.0.0.1:8080/autoconfig/v1.1/example.com` in a browser. It shows the servers `127.0.0.1`, 1993 and 1465.
2. In Thunderbird, open *Settings*, then *Config Editor* at the bottom of *General*. Search for `mailnews.auto_config_url` and set it to `http://127.0.0.1:8080/autoconfig/v1.1/`. This is the address of the settings database Thunderbird asks, here the local stack instead of Mozilla's.
3. *Add mail account*: a name, `demo1@example.com` and its password, *Continue*. Thunderbird says it found a configuration (in its words, from the ISP database) with IMAP `127.0.0.1:1993` SSL/TLS and SMTP `127.0.0.1:1465` SSL/TLS. Choose *Done*.
4. **The one step left: the certificate.** The demo's certificate is self-signed, so Thunderbird asks to trust it, as in step 3 of the manual set-up below. With a real certificate (ACME, #422) this step goes away.
5. Afterwards, set `mailnews.auto_config_url` back to `https://autoconfig.thunderbird.net/v1.1/` (right-click, *Reset*).

Outlook (classic) asks Autodiscover at `autodiscover.<domain>`, which this PC cannot route either, so Outlook stays manual in the demo. You can see its answer with:

```
curl -s -X POST http://127.0.0.1:8080/autodiscover/autodiscover.xml -H "Content-Type: text/xml" --data "<Autodiscover><Request><EMailAddress>demo1@example.com</EMailAddress></Request></Autodiscover>"
```

### Thunderbird, set up by hand

1. Account settings, then *Add mail account*. Enter a name, `demo1@example.com` and its password, then *Configure manually*.
2. Fill in the table above. Incoming: IMAP, `127.0.0.1`, 1993, SSL/TLS, normal password. Outgoing: `127.0.0.1`, 1465, SSL/TLS, normal password. The user name is the full address. Click *Re-test* if you like, then *Done*.
3. Thunderbird says the certificate is not trusted. Choose *View certificate* and compare its SHA-256 fingerprint with the `dev-cert` log. Then choose *Confirm security exception* (keep *Permanently store this exception* ticked). Sending may ask once more for the outgoing server.
4. Add `demo2@example.com` the same way, as a second account.

If Thunderbird finds no settings, keeps asking about the certificate, or never logs in, see [section 7](#7-troubleshooting).

### Outlook (classic, on Windows)

*File*, *Add account*, *Advanced options*, *Let me set up my account manually*, *IMAP*. Use the same servers and ports, with *SSL/TLS* as the encryption method, and the full address as the user name. Outlook warns about the certificate; choose to continue. It has no fingerprint check: compare with the `dev-cert` log through *View certificate*.

### Apple Mail (on a Mac running the stack)

Add an *Other mail account*. When the automatic setup fails, enter the servers and ports by hand. Apple Mail asks to trust the certificate: *Show certificate*, compare the SHA-256 fingerprint, tick *Always trust "localhost"*, and confirm with your Mac password.

## 3. The step list

Do these in the client, with both accounts set up:

1. Both accounts show their folders: INBOX (and any folder you create).
2. Open demo2's INBOX and leave the client open. It waits in IMAP IDLE.
3. As demo1, write to demo2 and send. Within a few seconds demo2's INBOX shows the new message without a click (IDLE).
4. Open it. In *View source* (Thunderbird: Ctrl+U), the top of the message shows:
   - `Return-Path: <demo1@…>`;
   - `Authentication-Results: localhost; auth=pass smtp.auth=demo1@…; spf=pass (authenticated submission) …`;
   - `Received: from … by localhost (Mailkern) with ESMTPSA id tr_….1`. The `tr_…` is the message's trace id; it also appears in the mail server's log.
   - Thunderbird adds its own Date and Message-ID; a client that leaves them out gets them from the server.
5. Change demo1's outgoing server to the other port (1587 with STARTTLS, or 1465 with SSL/TLS) and send again. It arrives the same way.
6. Mark a message as starred or flagged, and as unread and read again. The flag stays after a restart of the client.
7. Create a folder under demo2's account, move a message into it, then delete another message. Empty the trash if the client keeps deleted messages there.
8. From a terminal, send a message as another server would, to port 2525 (no login). It lands in demo2's INBOX with `Received: … with ESMTP id tr_…`. Python is used here only as an example sender:

   ```
   python -c "import smtplib; s=smtplib.SMTP('127.0.0.1',2525); s.sendmail('sender@example.org',['demo2@example.com'],b'Subject: Over 25\r\n\r\nHello.\r\n'); s.quit()"
   ```

9. Try to send from demo1 to an outside address: the recipient is taken, and after the message the client shows the refusal, `550 5.7.1 Not sent: example.com is not one of this tenant's sending domains. Add it under Domains first.` The demo has no SES connection, so nothing is sent.

### The operators' Backups page (work item #1724)

1. Start the stack with `web` as well (`… --wait web web-internal mk-mail-live`), and sign in once with demo1 in a mail client, so the mail server holds a tenant.
2. Make an operator. The command prints a first password; sign in with it at `http://127.0.0.1:8080` and choose your own:

   ```
   docker compose -p mailkern-demo -f compose.local.yml exec web php bin/mailkern user:create-operator operator@example.com "Operator"
   ```

3. Open *Backups* in the platform menu (`http://127.0.0.1:8080/platform/backups`). It says that no backup has been recorded yet.
4. Take a backup, in PowerShell (Git Bash needs `//mk-admin`), and load the page again. It shows the time, *Complete* and *1 of 1* tenants:

   ```
   docker compose -p mailkern-demo -f compose.local.yml --profile mailserver exec mk-mail-live /mk-admin backup
   ```

5. *Off-site copy* says *Not reported*. To see a failed copy (#1720), save this as `var/demo/offsite.json`, with times of the last hours, and give it to the mail server (Git Bash or `cmd`; its store is a tmpfs, so the file goes in through its process):

   ```json
   {"version":1,"last_copy":{"finished_at":"2026-12-07T12:25:10Z","ok":false,"backup_finished_at":null},"last_good_copy":null}
   ```

   ```
   docker run --rm -i --network none --user 10001:10001 --pid container:mailkern-demo-mk-mail-live-1 alpine sh -c "cat > /proc/1/root/var/lib/mailkern-mail/backups/offsite.json" < var/demo/offsite.json
   ```

   Load the page again: it says that the last copy failed, and the dashboard's "Worth a look" names it. The format is in [OPERATIONS.md](OPERATIONS.md), "The off-site copy".

The backups are on the same tmpfs as the mail: they are gone when `mk-mail-live` stops, and the page then says again that none is recorded.

## 4. Stop it

- `docker compose -p mailkern-demo -f compose.local.yml --profile mailserver down` stops it all. The mailboxes and their passwords stay in the database for the next start.
- **The messages do not stay.** The mail store is on a tmpfs in the container, so they are gone when `mk-mail-live` stops. Persistent storage comes with the deploy slice.
- `… down -v` also empties the database. The next start then makes new mailboxes with new passwords, appended to `var/demo/mailboxes.txt`.
- Delete `var/demo/mailboxes.txt` when you are done with the demo.

## 5. What is not in the demo

- No real certificate, no DNS, no public port, no MX.
- No sending to the outside: the path exists (M2.3), but the demo has no SES connection or verified sending domain, and should not get one. No spam checks or SPF/DKIM/DMARC checks on received mail (M1.9 onwards).
- No POP3 (M3) and no JMAP (M4).
- Aliases do not exist yet, so a mailbox sends only from its own address.
- A copy of a sent message in *Sent* is saved by the client itself over IMAP, as usual.
- Mail is kept only while `mk-mail-live` runs.

## 6. The agent's run of this list

The run is recorded below, as it went.

### 2026-12-06, 07:10 UTC, by the `mailkern` agent (work item #483)

**How it was run:** this repository at the #483 branch, Docker Desktop on Windows, the domain `example.com`. The agent cannot drive a desktop mail client, so it ran the step list with a script: Python 3.12, standard library `imaplib` and `smtplib`. The script trusts only `var/dev-tls/cert.pem` and reads the passwords from `var/demo/mailboxes.txt` without printing them. **The first run with a real desktop client is the owner's.**

**The start:** the one command, with the project name `mailkern-live-483` (`-p mailkern-live-483` instead of `mailkern-demo`; the agent's runs use their own names).
- It built the images and started MariaDB and Redis. Then it ran `dev-cert` and `demo-seed`, both exiting 0.
- It started `web-internal` and `mk-mail-live`, and `--wait` returned with all of them healthy.
- `dev-cert` logged: `made /out/cert.pem and /out/key.pem for localhost, 127.0.0.1, ::1: valid until 2027-01-05, SHA-256 fingerprint AD:E1:02:…:3E:80`.
- `demo-seed` logged only `demo-seed: done for example.com; …`. `var/demo/mailboxes.txt` held the tenant MailKern, the domain `example.com` and the passwords of demo1 and demo2. No password was in any container log.
- All five ports were published on 127.0.0.1 only: 2525, 1143, 1993, 1587 and 1465.

**The steps**, 19 checks, all passed:

| # | Step | Result |
|---|---|---|
| 1 | demo1 logs in on 1143 after STARTTLS and lists its folders | ok: INBOX, Archive, Drafts, Junk, Sent, Trash |
| 2 | demo2 logs in on 1993 (TLS), opens INBOX and waits in IDLE | ok |
| 3 | demo1 sends to demo2 on 1587 (STARTTLS, AUTH PLAIN) | ok; demo2 saw `* 1 EXISTS` during IDLE, and DONE ended it with `OK` |
| 5 | demo1 sends to demo2 on 1465 (TLS from the first byte) | ok |
| 8 | a scripted sender delivers to demo2 on 2525 without a login | ok; three messages in demo2's INBOX |
| 4 | the headers of the two submitted messages | `Received: from client.example.org ([…]) by localhost (Mailkern) with ESMTPSA id tr_….1`; `Authentication-Results: localhost; auth=pass smtp.auth=demo1@example.com; spf=pass (authenticated submission) …`; Date and Message-ID `<tr_…@localhost>` added |
| 8 | the headers of the message received on 25 | `Received: … with ESMTP id tr_….1`, `Return-Path: <sender@example.org>`, no `Authentication-Results` |
| 6 | read a message (sets `\Seen`), then flag it | ok: `FLAGS (\Seen \Flagged)` |
| 7 | create the folder "Demo folder", move the flagged message into it (MOVE), delete another (`\Deleted` and EXPUNGE) | ok: one message in the folder, one left in INBOX; the folder shows in the list |

**The mail server's log:** 39 lines, with no error, no warning, no panic and no password.

**Not run in this session:**
- Step 9, the refusal of an outside recipient. The #427 live run checked it (`550 5.7.1`).
- A second `up` on the same database, to see that the passwords stay. The unit tests of `mk-admin dev-cert` and of the demo setup cover that.
- Thunderbird, Outlook and Apple Mail themselves.

### 2026-12-06, 08:05 CET, by the owner, with Thunderbird

The first run with a real desktop client. An IMAP login on 1993 worked, and a message delivered through port 2525 appeared in demo1's INBOX. What it took is in section 7.

## 7. Troubleshooting

These come from the owner's first run with Thunderbird.

**Thunderbird finds no settings for `example.com`.**
- It looks the domain up on the internet, and the demo's domain is only a name inside this stack, so the automatic setup fails.
- Choose *Configure manually* (or *Manual configuration*) and fill in the servers from section 2 by hand: incoming `127.0.0.1`, 1993, SSL/TLS; outgoing `127.0.0.1`, 1465, SSL/TLS; normal password; the full address as the user name.

**The certificate needs an exception for each host and port.**
- The certificate is self-signed, and Thunderbird stores an exception per host *and* port. You need one for `127.0.0.1:1993` (IMAP) and one for `127.0.0.1:1465` (sending). Using STARTTLS instead, you need one for `127.0.0.1:1143` and one for `127.0.0.1:1587`.
- If Thunderbird does not offer the exception itself, add it by hand:
  1. Go to *Settings*, *Privacy & Security*, *Manage Certificates*, the *Servers* tab, *Add Exception*.
  2. Enter `127.0.0.1:1993` as the location and choose *Get Certificate*.
  3. Choose *View* and compare the SHA-256 fingerprint with the `dev-cert` log (section 1).
  4. Keep *Permanently store this exception* ticked and choose *Confirm Security Exception*.
  5. Do the same for the other ports.
- If you used `localhost` instead of `127.0.0.1` in the account, add the exceptions for `localhost:…`: they are separate entries.

**After adding the exception, the account never logs in.**
- On the first run, Thunderbird kept two idle connections open that never logged in. Nothing showed in the inbox and no error appeared.
- Close Thunderbird completely and open it again. It then logged in at once.
- In the server log this looks like `imap session started` followed, much later, by `imap session ended` with `"logged_in":false,"login_attempts":0`: the client connected but never sent a login.

**Reading the mail server's log:**

```
docker compose -p mailkern-demo -f compose.local.yml logs -f mk-mail-live
```

- `imap TLS handshake failed` with `bad certificate` (or `unknown certificate`): the client has not accepted the certificate yet. Add or confirm the exception for that host and port.
- `imap login` with `"account":"demo1@example.com"`: the client logged in.
- `imap login failed` with an `attempt` number: a wrong user name or password. The user name is not logged when a login fails, because it may be a password typed into the wrong field. Check the password in `var/demo/mailboxes.txt` and that the user name is the full address.
- `imap session ended` says for every session whether it logged in (`logged_in`), how many logins it tried (`login_attempts`) and how many failed (`failed_logins`).
- Passwords are never in the log.

## 8. The control-plane demo for screenshots (work item #1490)

`php bin/mailkern demo:control-plane-seed` fills a stack with the fictional company **Brightlane**, for the marketing screenshots of the control plane:

- three mail domains under `.example` (reserved, never real): `brightlane.example` with every DNS record found, `brightlane-studio.example` without its DMARC record, and `brightlane-labs.example` not checked yet. The checks answer from a made-up zone in the process (`src/MailServer/DemoZone.php`), never from the network;
- ten mailboxes, among them `maya` and `sam`, the webmail demo's own;
- four members: Maya Ellis (owner), Sam Reyes and Jonas Berg (member), Lea Moreau (viewer);
- a litigation hold on `billing@brightlane.example`, placed by the owner;
- two Microsoft 365 imports: maya's finished and included the Online Archive, sam's is running. Their rows are written as if the import engine had reported them: no sign-in starts and Microsoft is never called;
- the audit log of all of it, with the owner as the actor from a documentation address (`203.0.113.24`).

No password is printed: the people and mailboxes get passwords that are thrown away. Running it again changes nothing. It refuses to touch a tenant called Brightlane that has a domain outside `.example`.

Run it in the web container, for example `docker compose -p mailkern-live-<digits> -f compose.local.yml exec web php bin/mailkern demo:control-plane-seed`. The scheduled DNS check re-checks the domains against real DNS, where `.example` has no records: start the stack without the scheduler while you take the screenshots.
