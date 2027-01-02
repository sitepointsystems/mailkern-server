# Mailkern progress

Short and true. Updated by every pull request.

## Status, 2027-01-02

**Mailkern is open source and self-hosted only** (this pull request; the owner's decision of 2027-01-02, [PLAN.md](PLAN.md), section 11, decision 6).
- **Was:** the README said that Mailkern would also be offered as a hosted service, and the plan kept its pricing open.
- **Now:** you run it on your own server. Companies can ask for an enterprise licence through [mailkern.com/contact](https://mailkern.com/contact).
- **"Enterprise licence" is the new name** for the commercial licence in the texts a customer reads. The draft's terms in [COMMERCIAL-LICENSE.md](../COMMERCIAL-LICENSE.md) did not change.
- **Texts only.** Running several customers on one installation works as before.

## Status, 2027-01-01

**An open session ends after a password change, also when the web app was slow to answer** (work item #2913; [MAILSERVER.md](MAILSERVER.md), "The change feed").
- **Was:** the mail server asked the web app once, for at most 3 seconds, whether the mailbox's open sessions must end. Without an answer they stayed open, and nothing asked again. New logins with the old password were refused as they should be.
- **Now:** it asks again until there is an answer. The same goes for a revoked app password, a pause, a deletion and a suspended tenant.
- **Found by** the end-to-end test of a new password, which failed once in the daily run and passed on the next.
- **No migration, no new setting.** Only the mail server changes.

## Status, 2026-12-31

**The Backups page tells of the copy off the server** (work item #1720, slice S1; [OPERATIONS.md](OPERATIONS.md), "The off-site copy").
- **Was:** the page said that Mailkern does not check that copy.
- **Now:** the script that makes the copy can leave a small file in the mail volume, `backups/offsite.json`. mk-mail checks and reports it, and the API, the page and the dashboard show it.
- **The limits are the backup's,** 7 and 13 hours, measured on the backup inside the copy. A fresh copy of an old backup is late.
- **Without the file it says "not reported",** a warning once a tenant has mail. So an installation shows that warning until its copy script writes the file. Writing it is slice S2, which is not in this repository.
- **No migration, no new setting.** The control plane and the mail server change together; with an older mail server the page says "not reported".

**ActiveSync is part of the open source mail server** (work item #2873; [its README](../mailserver/extensions/activesync/README.md)).
- **Was:** the extension for Exchange ActiveSync was in a repository of its own, and `mk-mail` here was built without it.
- **Now:** it is in `mailserver/extensions/activesync` under the AGPL, and `mk-mail` is built with it.
- **Off by default for every mailbox.** Microsoft holds patents on the protocol: obtain a licence before use. Mailkern holds none and the AGPL gives none. The readme, `LICENSING.md`, the third-party list and the admin say so.
- **No new dependency, no migration, no new required setting.** A deployment that sets `MK_MAIL_BUILD_CONTEXT` goes on building from that repository.

## Status, 2026-12-30

**The API gives a contact's photo** (work item #2759; [MAILSERVER.md](MAILSERVER.md), "A contact's photo").
- **Was:** a contact only said whether its card holds a photo.
- **Now:** `GET …/contacts/{contact}/photo` gives it, with the key and scope that read the contact. `photo_version` in the contact and the list says when to fetch it again.
- **Only a photo inside the card.** One at an outside address is never fetched, and `has_photo` is now false for it.
- **No migration, no new setting.** The control plane and the mail server change together. While only one of them is new, contacts show no photo.

## Status, 2026-12-29

**The mail server's log survives a redeploy** (work item #2621; [OPERATIONS.md](OPERATIONS.md), "mk-mail's log after a redeploy").
- **Was:** the log went with the container, so after a redeploy nobody could see what happened before it.
- **Now:** the same lines are also in files on the mail volume, for 14 days and at most 256 MiB.
- **No migration.** One new setting, `MK_MAIL_LOG_DIR`, with a default. Only the mail server changes.

**Meeting messages name Mailkern as the program that made them** (work item #2569; [MAILSERVER.md](MAILSERVER.md), "iMIP, RFC 6047").
- **Was:** an answer to an invitation repeated the PRODID of the organizer's calendar, such as Google's.
- **Now:** invitations, cancellations and answers carry Mailkern's own.
- **Not proven to be why Google Calendar did not show an answer.** That cause is still being looked for.
- **No migration, no new setting.** Only the mail server changes.

**A forwarded invitation is in the calendar, waiting for an answer** (work item #2510; [MAILSERVER.md](MAILSERVER.md), "An invitation that names another address").
- **Was:** an invitation sent to an old address that forwards here was only in the mail until the person accepted it.
- **Now:** it is placed in the default calendar when the mail proves the organizer. Nothing is sent before the person answers.
- **From a list it stays in the mail,** as one mail would else reach the calendar of every member. A list that does not say it is one gets through.
- **No migration, no new setting.** Only the mail server changes. The webmail's card still offers "add" for it, not an answer.

**A meeting in the calendar follows its organizer, whichever address was invited** (work item #2509; [MAILSERVER.md](MAILSERVER.md), "Changes of a meeting that is in the calendar").
- **Was:** someone who accepted an invitation sent to an old address that forwards here, or to a list, kept the old time when the organizer moved the meeting.
- **Now:** a change or cancellation applies when the mail proves the organizer. The person's answer and alarms stay, and nothing new appears by itself.
- **An older mail changes nothing,** for all invitations by mail. Before, an old invitation that came late or was sent again could set a meeting back or cancel it.
- **Not covered:** a mail that lost its proof on the way (some forwarding and lists change it), and an old invitation sent again after the whole meeting was cancelled: it is placed as a new one.
- **No migration, no new setting.** Only the mail server changes.

**The log says which mail program an IMAP login comes from** (work item #2488; [OPERATIONS.md](OPERATIONS.md), "The ban tool (fail2ban)").
- **Was:** `imap login failed` gave the address and the attempt, not the program that tries.
- **Now:** it and `imap login` also hold `client_name` and `client_version`, as the program gave them with the IMAP command `ID`. Nothing else of `ID` is logged.
- **Empty** when a program sends no `ID` before it logs in. The value is a claim, not a proof.
- **No migration, no new setting.** Only the mail server changes.

**A change of one occurrence by mail no longer takes the whole series away** (work items #2490 and #2486; [MAILSERVER.md](MAILSERVER.md), "CalDAV scheduling, RFC 6638").
- **Was:** when an organizer outside changed one occurrence of a recurring meeting, that occurrence replaced the whole series in the calendar, and each next one had to be accepted by itself.
- **Now:** only that occurrence changes. The series, its other occurrences, their answers and alarms stay. One that was cancelled and is invited again is back.
- **New invitations go into the default calendar** the person chose, no longer into the first one. An event that is there already stays where it is.
- **Mail that does not prove its organizer** cannot change or cancel an occurrence a proven organizer made, also not inside a series that is marked unverified.
- **Not repaired:** a series that was replaced before. The organizer sends it again, or it is accepted again from the first invitation.
- **No migration, no new setting.** Only the mail server changes.

## Status, 2026-12-28

**One bad event cannot hold up the mail traces, and the platform page says when they are late** (this pull request, work item #2358; [MAILSERVER.md](MAILSERVER.md), section 3, "Storage path").
- **Was:** a batch the web app failed on was sent again for ever, and all later traces of every tenant waited behind it. Only a log line said so.
- **Now:** the later traces go on. The batch is split until the one bad event is found, which is set aside on the mail server for 30 days and logged without its content. While the web app is away, nothing is set aside.
- **The page:** *Platform mail trace* says when traces are late, since when and why. The same is in the API and MCP (`platform_mail_trace_status.get`), for operators only.
- **Tested together for the first time:** a message goes into a real mail server, and its trace is on the tenant's page (end-to-end test 41).
- **No migration, no new setting.** Until the mail server is updated too, the page can say that traces are late but not since when or why.

**Linking several accounts in a row no longer ends in "Too many tries"** (work item #2221; [MAILSERVER.md](MAILSERVER.md), "Calls that dial a typed server").
- **Was:** every sign-in test counted, also when it worked, and the webmail tests an account twice. The fifth account in a few minutes was refused.
- **Now:** a test that works gives its try back, and so does a lookup that finds servers. Failed ones stay limited as before: 10 an hour for a mailbox, 20 for a tenant, 100 for the installation.
- **New ceiling:** 60 tests an hour for a mailbox, worked or not, and as many lookups.
- **No migration, no new setting,** and no change in the webmail or the apps.

**The empty Mail traces page says a new message can take up to a minute to show** (work item #2357).
- **Was:** the page said "No messages yet" shortly after a message was delivered, which looked like a fault.
- **Production showed none:** that message's trace came in about half a minute after the mail, as designed. No event since 2026-12-23 took longer than 35.4 seconds, and none was dropped since the last restart.
- **Only the text changes.** What happens to a batch that keeps failing, and saying when traces are late, is the next slice (#2358).

**A shared Microsoft 365 mailbox comes over once, also by another of its addresses** (work item #2219; [MAILSERVER.md](MAILSERVER.md), "A shared mailbox by another of its addresses").
- **Was:** an import by the main address and one by an alias brought every message twice.
- **Now:** the second import leaves out what the first brought into the same folder, known by its Message-ID and the time it was received. It works with imports from before too.
- **Can still come twice:** a message without a Message-ID (some drafts), one moved to another folder between the imports, and a mailbox imported both by its own sign-in and as a shared one.
- **Not tried against Microsoft yet:** one import by each address into a throwaway mailbox on the test server, before the release.
- **No migration, no new setting.** Only the mail server changes, and the texts of the page and the API.

## Status, 2026-12-27

**A mailbox over MCP, the fourth step: to-dos and contacts** (work item #2271; [MAILSERVER.md](MAILSERVER.md), "A mailbox over MCP").
- **Now:** an assistant can find, read, make, change, complete and delete to-dos, with their tags, subtasks and comments; and find, read, make and change contacts.
- **Reminders:** a to-do with a time it is due gets a reminder at that time. It is stored as an alarm in the to-do, in the form an iPhone writes itself. For a to-do due on a day, the assistant must say when to remind, or that it should not.
- **Not tried on a real iPhone yet.** Public reports say it rings for such an alarm, and not for a deadline alone. The test is step 6 of part 9 in [TEST-SHEET.md](TEST-SHEET.md).
- **Deleting a to-do is for good**, after a preview and a token, as for an event. No tool deletes a contact.
- **New in the JMAP to-dos too:** the property `reminders` ([TODOS.md](TODOS.md), "Reminders"). The API of the control plane does not have it yet.
- **Not yet:** changing or deleting a comment, changing a to-do that repeats, a choice of address book.
- **No migration, no new setting.** Only the mail server changes.

**A mailbox over MCP, the third step: the calendar** (work item #2270; [MAILSERVER.md](MAILSERVER.md), "A mailbox over MCP").
- **Now:** an assistant can list the mailbox's calendars, find and read events, and create, change and delete them. In a repeating event it can change or delete one occurrence.
- **Alerts:** an event it creates carries an alert 15 minutes before it starts, or at the times it is told. The alert is stored in the event as any calendar program stores one, so a phone that syncs the calendar gets it. **Not tried on a real iPhone yet.**
- **Deleting is for good** (the owner's answer of 2026-12-27), as the calendars have no Trash. It asks first, as sending does: a preview with a token, then the deletion.
- **Nobody is mailed.** An event with other people in it can be read, but not changed or deleted this way; so can a copy that a calendar copy rule keeps.
- **Not yet:** inviting people, making an event that repeats, moving a whole series in time.
- **No migration, no new setting.** Only the mail server changes.

**A mailbox over MCP, the second step: write mail** (work item #2269; [MAILSERVER.md](MAILSERVER.md), "A mailbox over MCP").
- **Now:** an assistant can write a draft or a reply, send it, flag messages, mark them read or unread, move them, and move them to Trash.
- **Sending and Trash ask first:** the first call only shows what would happen and gives a token; the second, with the token, does it. A token works once, for 10 minutes. The server cannot see whether the assistant asked the person, so its own program should ask as well.
- **No tool deletes mail for good.** Trash is emptied by the tenant's retention, as before.
- **One mailbox only**, as for reading, and mail goes out only as its own address or an alias.
- **Not yet:** attachments and formatted text in a draft.
- **No migration, no new setting.** Only the mail server changes.

**A mailbox over MCP, the first step: sign in and read mail** (work item #2268; [MAILSERVER.md](MAILSERVER.md), "A mailbox over MCP").
- **Now:** an assistant can list the folders of one mailbox, search its mail and read a message, at `/jmap/mcp` on the mail host. Reading does not mark a message read.
- **Sign-in:** the mailbox's address and an app password. The mailbox's own password and API keys do not work there.
- **One mailbox only:** not a colleague's, not a shared one, not a linked account.
- **No migration, no new setting, no new proxy route.** Deploy the control plane before the mail server; the other way round, only this new path fails until both are there.

**Settings sync, the server's second step: the client API** (work item #2236; [MAILSERVER.md](MAILSERVER.md), "A mailbox's settings document").
- **Now:** a signed-in mailbox can read and save its own settings document over JMAP: `MailboxSettings/get` and `MailboxSettings/set`, with the capability `urn:mailkern:params:jmap:mailboxsettings`. No call reaches another mailbox's document.
- **Two devices:** a save names the version it was made from. If another device saved since, it is refused and nothing changes.
- **Nothing uses it yet:** the webmail and the apps are #2234. No migration.

**Settings sync, the server's first step: one settings document per mailbox** (work item #2235; [MAILSERVER.md](MAILSERVER.md), "A mailbox's settings document").
- **What it is for:** the look and layout choices of the webmail and the apps will follow the mailbox from device to device. Today each device keeps its own.
- **Now:** the server can store them, with known keys only and at most 64 KB.- **Deleting:** a deleted mailbox keeps its settings for a restore; erasing it erases them. They are in the database's backup.
- **Migration 0074** only adds an empty table, with `database/rollbacks/0074_mailbox_settings.sql`.

**Linked accounts: no limit, unless the platform sets one** (this pull request, work item #2240; [MAILSERVER.md](MAILSERVER.md), "How many linked accounts").
- **The fault:** a mailbox could have 10 linked accounts and no more, and nothing but a code change could raise it.
- **Now:** any number. A new page, Linked accounts, in the platform menu sets a limit for every mailbox, or none. It counts at once. A lower limit keeps the accounts there are; only new ones are refused.
- **The mail server** syncs up to 500 linked accounts at once, all mailboxes together (100 before): `MK_MAIL_LINKED_MAX_SYNCED`. Active accounts past it wait; the page shows how many and the mail server logs it.
- **A second limit found on the way:** the mail server read at most 64 KiB of the list of accounts, about 100 to 150 of them on the whole server. Past that no change of any linked account would have reached it. It now reads all 10,000 the list can hold.
- **Migration 0073**, additive. **Deploy the mail server (`mk-mail`) before the control plane:** an older one refuses the answer without a number, and the webmail then loses its Linked accounts until it is updated.

**AI assist and Domain icons say it when a key was not saved** (this pull request, work item #2228), on the platform's pages and the tenants' own.
- **The fault:** a refused save emptied the key field without a word, so the next save could switch the setting on without a key.
- **Now:** after a refused save that carried a key, the key field says that the key was not saved and must be typed again. The key is never sent back to the page.
- **On, but serving no one** is a warning on the page that names what is missing, no longer a muted line.
- **No migration, no new setting.**

**Domain icons: the platform's key serves every tenant that never chose** (this pull request, work item #2227; [MAILSERVER.md](MAILSERVER.md), "One icon store per logo.dev account").
- **The fault:** the platform's domain icons were on with a key, but no tenant got any, as each owner had to switch them on first.
- **Now:** a tenant that never chose counts as switched on, as with AI assist. Without a key of its own it runs on the platform's key while that is on. From then on the domain names of its senders and contacts go to logo.dev.
- **What stays:** a tenant that switched icons off stays off. A key of its own stays on its own account, also when logo.dev refused it.
- **Before the platform's key is set:** the tenant's page shows the switch as on, and says that nothing is looked up without a key.
- **A tenant's permanent erase** now asks the mail server to remove its icons first for every tenant, once the platform's setting was ever saved.
- **No migration, no new setting.** It starts at the next run after the deploy, within about 15 minutes.

## Status, 2026-12-25

**A signed-out session is gone at once** (this pull request, work item #2033; [MAILSERVER.md](MAILSERVER.md), M4, "The owner's list").
- **The fault:** when an app or browser made another request during its sign-out, the session could stay usable for up to a minute. Seen in the Mac app, which showed the Inbox again after signing out.
- **Now:** logout, "Sign out" in the list of signed-in devices, and a password change take effect in `mk-mail` at once, whatever else is under way. An app's cookie is not renewed while its session is being signed out.
- **No migration, no new setting, nothing to change in the apps.**

## Status, 2026-12-24

**Mailkern's own DKIM records are optional on a mail domain** (this pull request, work item #1863; [MAILSERVER.md](MAILSERVER.md), "DKIM signing").
- **The fault:** a domain that was set up correctly stayed "Incomplete" until two DKIM records were published that no mail uses. Mail goes out through SES, which signs with its own key.
- **Now:** MX (where it is shown), SPF and DMARC decide. The two records stay on the domain's page, marked optional, and the API gives them `required: false`. The message after a check says where the DKIM that counts is: "DKIM in SES", under Sending domains.
- **Connect your DNS** no longer adds the two records (the owner's choice).
- **Domains that are incomplete only for this** become complete at their next automatic check, within about 10 minutes of the deploy.
- **No migration, no new setting. Deploy in either order.**

## Status, 2026-12-23

**AI assist on one key of the platform, the second half: the pages and the API** (this pull request, work item #1884, slice S2 of the plan #1880; [AI-ASSIST.md](AI-ASSIST.md), "The platform's key").
- **For the platform operator:** a new page, AI assist, in the platform menu, and `platform_ai.*` in the API: the switch, the key (never shown again), the model, the shared cap, the ceiling per tenant, and who spent what this month.
- **For a tenant:** its AI assist page says when the platform provides AI assist, and has a button that turns AI assist off for everyone in it. Its spend on its own key and on the platform's are shown apart.
- **For users:** whoever accepted the statement under the tenant's own key reads it again once the tenant is on the platform's key.
- **It starts only when the operator sets it up:** a key, a model and a shared cap, and the switch on. From then on every tenant without a key of its own has AI assist.
- **No migration, no new setting.**

**AI assist on one key of the platform, the first half** (this pull request, work item #1880, slice S1 of its plan; [AI-ASSIST.md](AI-ASSIST.md), "The platform's key").
- **What it will do:** a tenant without an OpenRouter key of its own gets AI assist on the platform operator's key. A tenant's own key always wins, and a tenant can switch AI assist off.
- **Built:** the setting and its sealed key, which key a call runs on, the shared monthly cap and the ceiling per tenant ($10 to start). The shared cap has no default: until the operator sets it, the key serves no one.
- **Nothing changes yet for anyone:** the operator's page and API and the tenant's switch on its page are slice S2.
- **Migration 0071** adds one table and three columns, with a rollback. **No new setting. Deploy in either order.**

**A linked account on this installation's own mail server can be tested and used** (this pull request, work item #1875; [MAILSERVER.md](MAILSERVER.md), "Mailkern as a provider").
- **The fault:** in production `mk-mail` could not reach its own public address from inside its container, so adding a Mailkern mailbox as a linked account ended with "The mail server could not be asked to test the account".
- **Now:** for its own host and public ports it connects to its own listeners, for the test, the pull and sending. The certificate is still checked against the public name; every other host is reached as before.
- **Also:** a test that runs out of time says the server is unreachable. It used to get no answer at all.
- **No migration, no new setting:** `docker-compose.yml` passes the existing `MAILSERVER_CLIENT_*_PORT` settings to `mk-mail` too. Not yet run in production.

**Import from a Microsoft 365 shared mailbox** (this pull request, work item #1855, slice 3 of the plan #1852; [MAILSERVER.md](MAILSERVER.md), "A shared mailbox in the Microsoft 365 import").
- **On the import page:** type the shared mailbox's address, then a person with full access to it signs in. Folders and messages come over; contacts, calendars, notes and the Online Archive do not (the owner's choice).
- **Catch up** brings only new mail. Without access the import ends and says so.
- **Migration 0070** adds one column, `source_mailbox`, with a rollback. **Deploy `mk-mail` first or together with the control plane.**
- **For the owner:** the app in Microsoft Entra needs the delegated permission `Mail.Read.Shared`.
- **Tested with the fake Microsoft 365.** Not yet run against a real shared mailbox.

**The check before an import over IMAP always gets its answer** (this pull request, work item #1876).
- **The fault:** the check may take 25 seconds, but `mk-mail`'s internal port cut its answer off after 10. A slow or silent mail server gave an empty reply.
- **Now:** the check has its own read and write deadlines, and a server that does not answer in time is `source_unavailable`. The port's limits stay for the other calls.
- **No migration, no new setting.**

**One person's wrong passwords no longer pause other people's linked accounts** (this pull request, work item #1850; [MAILSERVER.md](MAILSERVER.md), "Mailkern as a provider").
- **The fault:** `mk-mail` signs in to a linked account on this installation from its own address, and its servers close an address after a few wrong logins (5 on SMTP, 10 on IMAP). A person who typed wrong passwords in Add account closed it for everyone's linked accounts here, and each was paused as if its own password was wrong.
- **Now:** the control plane answers a wrong login at our own host itself, for the preset and for a host typed by hand, and `mk-mail` never tries it. A kept password that no longer works here pauses its own account the same way.
- **Also:** an IMAP server that says it takes no login now is tried again later. It used to pause the account, at any provider, and to end an import.
- **As before:** each try is counted before its password is looked at, within the same limits; app passwords still work; a mailbox that does not exist is answered as a wrong password.
- **For the release notes:** this goes out in the same production release as #1840, never after it, because Mailkern as the first provider makes the fault easier to reach.
- **No migration, no new setting. Deploy in either order.**

**Mailkern as a provider in Add account: the server's side** (this pull request, work item #1840, slice S1 of its plan; [MAILSERVER.md](MAILSERVER.md), "Mailkern as a provider").
- **The preset `mailkern`,** first in the list and without servers: a linked account needs only the address and the password. The servers are this installation's own for a domain it serves, else the domain's autoconfig, then its SRV records.
- **`LinkedAccount/lookup`** answers the servers before the password is sent, for the form of slice S2.
- **An account on this installation follows it:** no copy of the servers is kept, and a changed host or port copies no mail a second time.
- **Refused:** a lookup that points at a private address. A mailbox that does not exist is answered as a wrong password.
- **Tested with fakes** for DNS, HTTPS and the login. Not yet tried against a real installation, and the add screen is S2 (mailkern-client).
- **No migration, no new setting. Deploy `mk-mail` before the control plane:** an older one refuses the pull list once an account on this installation is in it.

**The release to `main` is merged and answers in production** (PR 43, work item #1815, migrations 0060 to 0069).
- **Tests on its commit, `91a6b67`:** PHP 1909, Go 2074 and the image check pass. `TestCrashDuringDelivery` failed in one of the full Go runs because the machine was done before the test's kill came; the test's timing is work item #1823.
- **Seen from outside after the deploy:** `/healthz` and `/sign-in` 200, `/v1/tenants` 401 without a key, and this release's new API paths are there. The containers, their ports and the proxy's labels are checked on the host.
- **Next:** the tag `mailserver/v0.3.0`, the build setting below, then #1823.

**The mail server can be built from an extension's repository** (this pull request, work item #1815; [OPERATIONS.md](OPERATIONS.md), "Build the mail server with an extension").
- **Two settings,** both empty by default: `MK_MAIL_BUILD_CONTEXT` names the repository, `MK_MAIL_BUILD_TOKEN` (a secret) reads a private one. Empty, `mk-mail` is built from the core as before.
- **The core built in is the deployed commit's,** so `mk-mail` and the control plane are from the same release.
- **Tried** with `docker compose build` against a local Git server that wants a token: the right token builds, a wrong one stops the build, and the token is not in the image, its history or the build log. Not yet tried in Coolify.
- **No port, route, volume or migration changes.**

## Status, 2026-12-22

**A browser session cannot become a device session** (this pull request, work item #1774; [MAILSERVER.md](MAILSERVER.md), "Only the password makes a device session").
- **The hole:** a live browser session became a device session, without an end, when a request said it came from an app. Only the User-Agent said so, so a stolen browser cookie could be made to last. It came with #1648 and was never released.
- **Now:** only signing in with the mailbox's password makes a device session. A check never changes a session, and mk-mail no longer sends the platform with it.
- **Who notices:** an app that was signed in before it had the app marker asks for the password once, when its browser session ends.
- **Migration 0069** signs out once the sessions that were already converted, by the audit log. It changes no table; its rollback brings nothing back. **Deploy in either order.**

**A new app password asks for the current password** (PR 45, work item #1778; [MAILSERVER.md](MAILSERVER.md), "Security review" of the browser sign-in).
- **The hole:** whoever held a live web session could make an app password, which has no end date and outlives the session and a password change.
- **Now:** the account page's form and `POST /jmap/auth/app-passwords` ask for the mailbox's current password. An app password does not count, and a wrong one counts as a failed login. Listing and revoking are unchanged.
- **Not changed:** app passwords made before this keep working, also after a password change; the dashboard's own way to make them is as it was.
- **No migration. Deploy `mk-mail`, then the control plane, straight after each other.** Either order is safe: in between, making an app password on the web is refused.

**The notes in the Microsoft 365 import** (PR 40, work item #1770, slice S2b and the notes' part of S4 of the plan #1697; [MAILSERVER.md](MAILSERVER.md), "Notes from the Microsoft 365 import").
- **The notes:** Outlook's sticky notes come into Notes with their text, categories and dates. A second run adds nothing, and a note changed at Microsoft replaces the one here, also one edited here.
- **The tick:** Notes under Calendar on the import page, on when it opens; `notes` in `brings` over the API and MCP. The sign-in then asks `ShortNotes.Read`; an import without the notes asks nothing new.
- **The report:** `progress.notes`, in words on the page. Colours are not brought (Microsoft does not give them), nor are pictures, which are counted.
- **A mail folder called Notes** at the top of the source mailbox is left out of the mail while the notes are brought, so no note comes twice. Ordinary mail in it is left out too, and the report says so.
- **Fixed:** the notes view could fail on a note with certain letters (such as the Kelvin sign).
- **For the owner:** the Entra app needs the delegated permission `ShortNotes.Read`. Tested against a fake Graph only.
- **No migration. Deploy mk-mail first or together with the control plane:** an older one refuses the queue while an import with the notes is in it.
- **Not yet:** the run with every tick on the test tenant (S5).

**Forwarding to an outside address, end to end** (PR 39, work item #1755, slice S3, the last of the plan #1718, gap G1 of the go-live plan #1689; [OPERATIONS.md](OPERATIONS.md), "Forwarding to outside addresses").
- **It works now:** mail to a mailbox or shared mailbox with an outside address, also through an alias, is sent on with its original sender, and the mailbox keeps its copy. Junk, quarantined and catch-all mail is not, nor is mail from the mailbox itself. With no address set the delivery is as before.
- **Once, through a crash:** the forward is queued before the copy is filed, and a repeated delivery makes neither twice.
- **Switched off at once:** the control plane is asked before every try, so taking the address or its domain away also stops what waits.
- **Seen:** five trace events (`forward_queued`, `forward_sent`, `forward_waiting`, `forward_failed`, `forward_skipped`), in words on the trace page; `spool.forward` in `/healthz` with what waits, the oldest, the failures and an alarm for a day after one; and a notice in the mailbox when a forward fails. The alarm is in memory, so a restart clears it.
- **Tested over real SMTP** against a fake mail server on loopback. No outside server has been contacted yet.
- **No migration, no new setting. Deploy `mk-mail` before the control plane.** Before the first forward the server's address needs its PTR, and outgoing port 25 must be open.

**Forwarding to an outside address: the setting and the allowed domains** (PR 38, work item #1754, slice S2 of the plan #1718, gap G1 of the go-live plan #1689).
- **The setting alone:** `mk-mail` read the address and did nothing with it until S3 (above).
- **The setting:** `forward_to` on a mailbox and a shared mailbox, one outside address or none, over the API, MCP and both forms ("Forward to"). An address in a domain that is not on the list, or in one that receives its mail on this Mailkern, is refused on the field with the reason.
- **The list:** Forwarding domains in the platform menu, `/platform/forward-domains`, and `platform_forward_domains.list`, `.create` and `.delete`, for platform operators only. Empty at first; the match is exact. Removing a domain first shows how many mailboxes forward to it.
- **What `mk-mail` is told:** `forward_to` in the recipients answer, only while its domain is on the list. A removed domain takes it out at once, and adding the domain again brings it back. A change of an address or of the list reaches `mk-mail` through the change feed as `mailbox.changed`.
- **Audited:** each address with from and to, and each domain added or removed with the number of mailboxes.
- **Migration 0068** only adds (a nullable column and an empty table), with a rollback. **Deploy `mk-mail` before the control plane:** an older one refuses the unknown field, so mail to a forwarding mailbox would wait.

**The backup status page for operators** (this pull request, work item #1724, slice S2, the last of the plan #1719; [OPERATIONS.md](OPERATIONS.md), "Backups").
- **The page:** Backups in the platform menu, `/platform/backups`: the last run with its time, size and result, the tenants covered, the failed ones by name, and the last restore check. Read-only, for platform operators; anyone else gets 403.
- **The API:** `platform_backups.get`, also an MCP tool, with a state and a level for the backup and for the check.
- **The warnings,** on the page and under the dashboard's "Worth a look": amber when the last complete backup is over 7 hours old, red over 13; red when the last run failed or none is recorded; amber when the last restore check failed or none has passed for 35 days; amber when the mail server cannot be asked. A missing record is no warning while no tenant has mail on the server.
- **What the page says it cannot tell:** whether the copy on the Storage Box arrived, and an earlier failed check on another tenant's file.
- **No migration, no new setting.** Not yet seen with a real backup on the test server.
- **Fixed after the merge:** in the local stack the page said that no mail server is set up, beside a running one, because `compose.local.yml` did not give `web` its address. It does now, and [DEMO.md](DEMO.md) has the steps to try the page with a real backup.

**Forwarding to an outside address: the sender and its spool** (PR 34, work item #1718, slice S1 of its plan, gap G1 of the go-live plan #1689; [mailserver/README.md](../mailserver/README.md), "Forwarding to an outside address").
- **The sender alone,** called by nothing until S3 (above): `internal/forward` delivers a message straight to the mail servers of one allowed outside address, with the original sender, over TLS with a verified certificate or not at all.
- **One way in for a recipient:** the mailbox's saved address, asked for again before every try. The forward spool holds no recipient, and a test fails when another package starts to use the sender.
- **The forward spool** keeps a message of up to 25 MiB, 1 GiB in all, through a crash at any step, and queues a delivery that is repeated once. Retries for three days; 200 an hour per mailbox; 2 connections per domain.
- **Tested** against a fake mail server on loopback only: 20 MiB and 8-bit text byte for byte, a second mail server, private addresses, missing or wrong TLS, every kind of answer, the retries, the limits and the erasure.
- **No migration, no new setting.**

**The mail server records and reports its backups** (this pull request, work item #1719, slice S1 of its plan; [OPERATIONS.md](OPERATIONS.md), "Backups").
- **The record:** `mk-admin backup` over every tenant writes how it went to the store's `backups/status.json`: times, result, tenant count, size and the failed tenants' store ids. A failed run keeps the last good one beside it. A run for one tenant is not recorded.
- **The restore check:** `verify-backup` has a new flag, `-store DIR`, for the store it records its result in. The runbook's command has it now.
- **`/healthz`** has a `backups` part with at most 20 failed ids. A late or failed backup never changes `status`.
- **No migration, no new setting.** The cron line stays as it is.
- **Not yet:** the API, the operators' page and the dashboard's warning (S2).

**The calendars in the Microsoft 365 import: sign-in, tick and report** (this pull request, work item #1709, slice S4a of the plan #1697; [MAILSERVER.md](MAILSERVER.md), "The calendar's sign-in, tick and report").
- **The tick:** Calendar beside Mail and Contacts on the import page, on when it opens; `calendar` in `brings` over the API and MCP. The sign-in then asks `Calendars.Read`, and the token's refresh asks exactly what the import signed in for. An import from before asks nothing new.
- **The report:** `progress.calendar` counts the events, with what was left out, lost or skipped by name, and the page says it in words.
- **For the owner:** the Entra app needs the delegated permission `Calendars.Read`. Not run against a tenant yet.
- **No migration. Deploy mk-mail first or together with the control plane:** an older one refuses the queue while an import with the calendars is in it.
- **The notes** came with S2b (above).

**Catch-all delivery in mk-mail** (PR 32, work item #1705, slice S3, the last of the plan #1695).
- **One copy per original recipient:** a mail to two unknown addresses of a domain with a catch-all gives its mailbox two copies, each with its own `X-Original-To`. A delivery repeated after a crash, or with a recipient that could not be looked up the first time, makes each copy once. A mailbox's own address and its aliases still share one copy.
- **No vacation reply** goes to catch-all mail. The mailbox's rules run on each copy.
- **The trace:** the `stored` event says `via: catch_all`, and the trace page says it in words.
- **Tested over real SMTP and IMAP** (`TestTheDaemonDeliversToACatchAll`): the copies and their headers, `452 4.2.2` for a full catch-all mailbox, and `550 5.1.1` once the catch-all is turned off, through the change feed.
- **No migration, no new setting.**

## Status, 2026-12-21

**The catch-all in the control plane** (PR 30, work item #1704, slice S2 of the plan #1695; S1, the two headers, is in PR 28).
- **The setting:** `catch_all_mailbox_id` on a mail domain, off by default: a live mailbox or shared mailbox of the same tenant, in any of its mail domains. It is set at create or with `mail_domains.update`, over MCP, or on the domain's page through a modal. A change is audited and reaches mk-mail through the change feed's `domain.changed`.
- **The lookup:** `GET /internal/v1/recipients/{address}` tries the mailbox, then the alias, then the domain's catch-all (`via: catch_all`). The address and aliases of a deleted mailbox stay refused until it is erased. A deleted catch-all mailbox catches nothing until it is restored; erasing it turns the catch-all off, and the preview says so.
- **Migration 0067** adds `mail_domains.catch_all_mailbox_id`, with `database/rollbacks/0067_mail_domain_catch_all.sql`. **Deploy mk-mail with S1 first:** an older one refuses the answer's fields.

## Status, 2026-12-20

**The mail server change feed, S2 to S6** (this pull request, work item #1548, in the bundle #1654; [MAILSERVER.md](MAILSERVER.md), "The change feed (as built)"). S1, the feed itself, was already on develop.
- **Every change writes its row (S2):** the audit trail tells `MailChangeRecorder` of each action, in its transaction. One map turns the mail services' actions into feed rows (a password, a pause, aliases, quotas, send limits, sender rules, spam and virus policy, domains, DKIM, tenants and their children, shared mailboxes). `MailChangesRecordedTest` runs each operation and checks its rows. It also fails for an audit action that is neither mapped nor named "not cached".
- **mk-mail follows it (S3, S4):** `controlplane.Poller` (every 5 s, pages, `latest` at start, reset, `/healthz` `changes`), and `DecodeChanges` with `FuzzDecodeChanges`. Each change drops what it names from the client's caches (indexed by store id and domain) and from the JMAP and DAV login caches. A feed that cannot be read changes nothing (C1).
- **Open sessions end (S5):** the registry `internal/sessions`. An IMAP session gets BYE, a POP3 session `-ERR`, and a JMAP event source ends. Revoking one app password ends only its own sessions, using the new internal call `GET /internal/v1/stores/{tenant}/mailboxes/{mailbox}/credentials` (selectors and when the password changed, never a hash). A pause, a protocol taken away, a deletion, or a suspended or deleted tenant ends the mailbox's sessions.
- **The live test (S6):** `ChangeFeedLiveTest` (tests 36 and 37) against a real mk-mail. Within 10 s, an old password fails over IMAP and JMAP and an open IMAP session ends, while another mailbox's stays. A removed alias is refused and a suspended tenant's mail waits (451).
- **No migration.** It writes into `mail_changes` (0058, S1). The one new call is internal only.

**Reverse DNS and DNS blocklists at connect, S1 to S6** (this pull request, work item #1554, in the bundle #1654; [MAILSERVER.md](MAILSERVER.md) section 4, "Connect-time checks (as built)").
- **Reverse DNS (S1, S2):** `internal/rdns` checks the PTR of each port 25 client and forward-confirms up to 3 names, within 3 s, cached. The check runs beside the session, so the greeting never waits; a test with a resolver that hangs checks this. New rules: `rdns_none` +1.0, `rdns_mismatch` +0.5, `helo_is_our_name` +2.5, `helo_not_fqdn` +0.5. `MK_MAIL_RDNS_POLICY` is `score` (default), `log` or `reject_none` (`550 5.7.25`). A DNS error never scores and never refuses.
- **Blocklists (S3, S4):** `internal/dnsbl` with `MK_MAIL_DNSBL` (none by default) and `MK_MAIL_DNSBL_RESOLVER`. A list set to reject refuses at RCPT (`550 5.7.1`), except for postmaster@ and a sender the recipient allows. A list set to score adds its points. A list's error codes raise an alarm on `/healthz` `dnsbl`, which also shows `queries_today` per zone. At most 200 lookups are in flight (`dnscheck.skipped`).
- **The trace (S5):** new events `rdns` and `dnsbl`. `helo` gains `is_ip_literal`, `fqdn`, `our_name` and `matches_rdns`. The control plane keeps their typed fields only and names them in words on the trace page. `docs/OPERATIONS.md` covers the lists' terms and the resolver.
- **The daemon test (S6):** over real SMTP, a listed client is refused at RCPT, postmaster@ gets through, and a hanging DNS does not delay the greeting.
- **No migration, no new module.**

**Spam: the subject tag on request** (this pull request, work item #1555, in the bundle #1654).
- **The setting:** the spam policy's `subject_tag`, such as `[SPAM]`, is off by default. It takes 1 to 32 printable ASCII characters. It is set through `spam_policy.update`, over MCP, or on the Spam screen, and is audited with the policy.
- **In mk-mail:** the recipients answer carries `subject_tag`. At delivery, a copy whose own verdict is tag gets the tag in front of its Subject, or a Subject field when it has none. A subject that already starts with the tag is not tagged twice. The spooled message and its checksum stay as they came. The tag is added after DKIM was checked and is never signed.
- **Migration 0063** adds the column `mail_spam_policies.subject_tag` (NULL is off), with `database/rollbacks/0063_spam_subject_tag.sql`, on the owner's yes (#2403). **Deploy mk-mail first:** an older mk-mail refuses a recipients answer with a field it does not know.

**Erase an erased mailbox or tenant from mk-mail, S2 to S7** (this pull request, work items #1569 to #1574, the bundle #1652; [MAILSERVER.md](MAILSERVER.md), "Erasing a mailbox or a tenant").
- **Tenant erase in the Go store (#1569):** `BeginTenantErasure` and `FinishTenantErasure` (`mailserver/internal/store/erase_tenant.go`) with a root tombstone `erased/<tenant>.json`. The tenant's directory moves to `trash/` and is removed, and its calendars and contacts go with it. A hold refuses it. It is crash-safe at every step.
- **The internal call and the arrival race (#1570):** `POST/GET /internal/v1/erasures` (`mailserver/internal/erasure`). mk-mail first asks the control plane whether the id is still known (`GET /internal/v1/store-ids/...`), and refuses if it is. Mail arriving for an erased mailbox is discarded with the trace event `discarded`, reason `mailbox_erased`. An open IMAP session reads nothing more.
- **The PHP side (#1571):** migration 0062 `mail_store_erasures`. A permanent erase of a mailbox, a shared mailbox, a domain's mailboxes or a tenant writes the row in the same transaction. The task `mail_store.erase` (every minute) sends it with backoff, keeps the counts, and audits `mailbox.store_erased` or `tenant.store_erased` with no address. The erase preview now says the mail server's data is erased. An erasure waiting over an hour shows under *Worth a look* on the platform dashboard, through the operator-only `mail_store_erasures.late` (MCP `mail_store_erasures_late`), a count only.
- **Backups and restore (#1572):** a restore skips erased tenants and mailboxes, by tombstone and by `mk-admin restore -erased FILE` (from `bin/mailkern mail:erased-store-ids`). Docs: MAILSERVER.md, OPERATIONS.md, README.md.
- **The daily sweep (#1573):** once a day, mk-mail erases leftovers older than 24 hours that the control plane does not know and that hold nothing. It stops the round when the control plane does not answer. Tombstones older than the backup days plus 30 are pruned.
- **The live test (#1574):** `MailboxErasureLiveTest` (test 35 of MAILSERVER.md section 8) erases a mailbox against a real mk-mail. It checks that nothing is left under its store id, that its held message is gone, that the IMAP, POP3 and JMAP logins fail, and that the audit is written.

**Erase an erased mailbox from mk-mail's store, S1** (this pull request, work item #1546, slice S1 of its plan; S2 to S7 are items #1569 to #1574).
- **What it does:** the Go store learns a third kind of removal, an erasure (`Removal.Erase`, `mailserver/internal/store/erase.go`), with no owner and nothing moved. It removes the word index, the mailbox's directory (messages, folders, settings, imports), its uploads, its quarantine, its hold directory, and its calendar and contacts accounts (`CountAccount` and `RemoveAccount` in `caldav` and `carddav`, set with `SetAccountStorages`).
- **A hold stops it:** a mailbox on litigation hold, or one whose hold area is not empty, is refused with `ErrOnHold`, at the beginning and again before anything is removed.
- **The tombstone:** `tenants/<tenant>/erased/<mailbox>.json` (`KindErasures`, `KindErased`) keeps the erasure's id, its dates and counts (messages, bytes, folders, quarantine copies, calendar objects, contacts, seconds), never a name, subject or address. It closes the mailbox at every start, so nothing is made under its id again. A second erasure is no error.
- **Crash-safe:** every step can be done again. A crash at any step of the beginning or the removal, then a start, ends with nothing of the mailbox left.
- **Also:** `Quarantine` now refuses a removed or erased mailbox (`ErrGone`), as `Deliver` does, and `RebuildSearch` refuses an erased one.
- **Not yet:** nothing calls it. The internal call, the wiring of the DAV storages into mk-mail and the arrival race are S3 (#1570); the PHP table and job are S4 (#1571).

**Domain icons: Remove icons** (this pull request, work item #1495, decision 5 of the plan #1425; [MAILSERVER.md](MAILSERVER.md), "Remove icons").
- **What an owner gets:** a *Remove icons* section on the Domain icons page while icons are stored, with a box to tick, and `domain_icons.remove_icons`. Removing also turns the setting off (the owner's answer A to question 2310). The page says it is permanent, and that turning icons on again fetches them anew and spends credits again.
- **What goes:** in mk-mail, the tenant's lookup state and every icon in its own store; in the shared store of the operator key, only the icons no other tenant references. Nothing of the tenant's own icons is left on disk. A running lookup job is stopped and waited for first, so nothing writes back over it.
- **Audit:** `domain_icons.disabled`, then `domain_icons.removed` with the count, never a domain.
- **A tenant's permanent erase** removes its icons first; when mk-mail does not answer, nothing is erased.
- **No migration**, setting or dependency. New internal call on mk-mail: `POST /internal/v1/domain-icons/remove`.

## Status, 2026-12-18

**Domain icons S3: the JMAP capability that serves the icons** (this pull request, work item #1481, slice S3 of the plan #1425; [JMAP-RULES.md](JMAP-RULES.md), "Domain icons").
- **What the webmail gets:**
  - the capability `urn:mailkern:params:jmap:domainicons`, with the own account as its primary account;
  - `DomainIcon/get` `{accountId, domains}` → `{list: [{domain, blobId|null}]}`;
  - the PNG through the normal download URL, as `image/png` with `nosniff`, kept by the browser for a day.
  - This is the contract mailkern-client's S4 (PR 153) already builds on. A full domain such as `mail.example.com` is matched to `example.com` here.
- **When it is offered:** while the tenant holds any stored icon, the owner's answer to question 1821 (plan decision 5). Turning the setting off keeps them shown. A "Remove icons" button is a later item.
- **Tenants stay apart:** a tenant's icons are read only from its own `icons/` directory. Another tenant's icon is `null` and its blob id 404.
- **No migration**, setting or dependency. New store calls: `HasIcon`, `HasIcons` and `ReadIconByKey`.

**Litigation hold follow-ups: who may lift a hold, child tenants, old Trash mail** (this pull request, work item #969, from the review of M8.3; the owner's yes to question 1795).
- **Who may lift:** only someone at a level above whoever placed the hold. The levels, from the held tenant: its own members and API keys, its managing tenant's, a platform operator. A platform operator may lift any hold. So a top-level tenant's own hold on a mailbox is lifted by an operator, and a hold a managing tenant placed on its child too. Refused: 403 `hold_lift_level`, naming who may. The resource shows `litigation_hold.placed_from` (`tenant`, `managing_tenant`, `operator`); the audit events `hold_placed` and `hold_removed` carry it. Changing the reason is as before.
- **The typed confirmation:** lifting needs `litigation_hold.confirm`, the mailbox's address or the tenant's name (case aside), else 422 `confirm_mismatch`. The edit forms have the box, and say who may lift.
- **Child tenants:** a tenant's hold covers its own mailboxes only. The tenant forms and the API description say so: hold each child tenant on purpose.
- **Old Trash and Junk mail:** a message indexed before M8.3 has no time it came into its folder. Its Trash or Junk days now count from the mailbox's first sweep, kept in the mailbox's new setting `retention` (`first_sweep`), not from its date. The first sweep no longer empties the Trash of an existing mailbox. The test host was not looked at (that needs ssh).
- **eDiscovery** (M8.4) already reads the hold areas: nothing to do.
- **Schema change (the owner's yes, question 1795).** Migration `0049_litigation_hold_level.sql`, additive: `mailboxes.hold_by_level` and `tenants.mail_hold_by_level`, NULL for every hold from before (they count as placed by the tenant itself). Rollback in `database/rollbacks/0049_litigation_hold_level.sql`.

## Status, 2026-12-17

**Linked accounts: the Google sign-in can ask for the calendar too, and the calendar switch** (this pull request, work item #1418, slice S1 of its plan; [LINKED-ACCOUNTS-GOOGLE.md](LINKED-ACCOUNTS-GOOGLE.md), section 5).
- **The sign-in:** `LinkedAccount/signIn` takes `calendar: true`. Google is then asked, in one consent, for Gmail's scope and the calendar's two (`calendar.events.owned`, `calendar.calendarlist.readonly`). Without it only Gmail's, as before. Left out, a new account is without the calendar and an account signed in again keeps what it had. "Add calendar" is a sign-in again with the account's id and `calendar: true`.
- **What is kept:** the scopes Google granted, and whether the calendar is on. `calendar` on the account (API, MCP, JMAP): `enabled`, `state` (`off`, `pending`, `scope_missing`, `sign_in_again`, `needs_google_sign_in`, `unavailable`), `reason` in words, and `calendars` and `skipped`, null until the sync reads the calendar (S2). A consent that leaves the calendar out links the mail and says `scope_missing`. A Gmail account linked with an app password says `needs_google_sign_in`.
- **The switch:** an update takes `calendar: {enabled}`; JMAP also takes `calendar/enabled`. On without the calendar's scopes is 409 `calendar_sign_in_needed` (JMAP `calendarSignInNeeded`). Audit: `mailbox.linked_account_calendar_enabled` and `_disabled`. The scopes a sign-in added are in `mailbox.linked_account_signed_in`.
- **The capability:** `oauth.google.calendarScopes`, and `guide.calendar` (enable the Calendar API, add the two scopes on the consent screen). `scope` stays Gmail's one scope, so the webmail of today shows what it showed.
- **Schema change (the owner's go on the plan, question 1652).** Migration `0046_linked_account_calendar.sql`, additive. On `linked_accounts`: `oauth_scopes`, `calendar_enabled` (default 0), `calendar_state` and `calendar_state_reason`. On `linked_account_sign_ins`: `calendar` (default 0). Rollback in `database/rollbacks/0046_linked_account_calendar.sql`.
- **Not yet:** nothing reads a Google calendar. That is S2 (Google to Mailkern), S3 (the way back) and S4 (the webmail).

## Status, 2026-12-16

**IMAP: a long answer no longer ends the session after a wait** (this pull request, work item #1221).
- **What was wrong.** IMAP's write deadline was set when a reply was flushed, and it held until the next flush. A reply longer than the 4 KiB buffer is partly written before it is flushed. When the command came, or its search ended, more than a minute (`WriteTimeout`) after the reply before it, that write had already run out of time. The session ended silently, and the client read EOF instead of an answer. This is what ended IMAP's `SENTSINCE` over 100,000 messages in the measurement of #989: the answer was about 8 KB, after a cold search of minutes. It hit any client too that waited over a minute between commands and then got a long `SEARCH`, `LIST` or `EXPUNGE` answer. `FETCH` already set the deadline per message.
- **Now** every reply line gets its own `WriteTimeout`, as `WriteTimeout` says ("writing one reply").
- `SENTSINCE` is back in the measurement. No setting, schema change or dependency.

**Labels, the server's part of rules and of "label an address"** (work item #1157, slices S4 and S5 of the labels plan; [JMAP-RULES.md](JMAP-RULES.md), "Labels in rules" and "Labelling a sender's mail").
- **Rules (S4):** the rules at delivery already add and remove a label, with `addflag` / `removeflag "label/<id>"`. A delivery test now proves it, and the docs give the webmail the Sieve for **Add label** and **Remove label**.
- **Label an address (S5):** `Label/applyToSender` counts the mail from an address or a domain (`onlyCount`) and labels it in the background; `Label/applyToSenderStatus` gives the progress. Every folder but Junk and Trash, the From address or its domain exactly, this account only, not linked accounts (the owner's answer of 2026-12-16). A message that has the label is left alone, so a second run changes nothing; 5,000 messages are labelled while the mailbox answers (test).
- New store call `Handle.AddKeyword`: adds one keyword and keeps what a message has now. **No migration**, no setting, no dependency.

**Labels, step 0: the label list on the server** (this pull request, work item #1197, slice S0 of the labels plan #1157; [JMAP-RULES.md](JMAP-RULES.md), "Labels").
- `Label/get` and `/set` under `urn:mailkern:params:jmap:labels`: each label's name (any text, `/` nests it), colour from a fixed palette of 12, and order, kept in the mailbox's `settings/labels.json`, so every device shows the same labels and backup and restore carry them.
- The mail carries the keyword `label/<id>`, not the name, so a rename changes only the list. Limits: 200 labels, 128 characters a name, unique without case, 64 KiB. A shared mailbox has its own list, changed with the `w` right; push type `Label`.
- **No migration:** the list is a settings file. No dependency. The webmail's label list (#1189) builds on this.

**Virus scanning, step 5: the admin UI, the quarantine's reason and release, the trace, usage and the digest** (this pull request, work item #1100, slice V5; [VIRUS-SCANNING.md](VIRUS-SCANNING.md), "V5 as built").
- **Spam tab:** a *Virus scanning* card with the four settings, changed in a modal that says what each choice does to mail, the scanner being away included; the scanner's state (engine, signatures and their age, away or not) from mk-mail's `/healthz` through the new `virus_scanner.get` (`GET /v1/virus-scanner`, MCP `virus_scanner_get`); and the last 7 days' scans. Without a scanner on the platform the card says so and greys the settings out.
- **Quarantine:** each held message has `reason` (`spam` or `virus`) and `virus_names`, and the list filters on `reason`. The tab shows **Virus: `<name>`** with a red badge, has a *Virus* tab, and a held virus's page shows the names, engine and signatures in place of the rules. Releasing a virus hold asks twice (D25): the modal names the virus and has a box to tick, and the API refuses it without `confirm_virus` (409) and always with `allow_sender`. The audit names the virus. The digest lists it as "Held: virus", without the name.
- **Trace:** the `virus_verdict` row ("Virus scan: infected, … (ClamAV 1.5.5, signatures 28196), 23 ms"), a *Virus scan* card, a virus badge on search rows (`virus` in each row) and the `virus` outcome filter.
- **Mailbox page:** the sent messages refused for a virus in the last 30 days, each linked to its trace. **Usage:** `virus_scanned`, `virus_infected` and `virus_unscanned` per tenant and day, counted when the trace comes in. **Platform dashboard:** a *Virus scanner* tile, and stale signatures or a scanner away for over five minutes under *Worth a look*.
- **No migration:** why a message is held is kept in the quarantine row's existing `verdict` column (`virus` besides `quarantine`). No dependency or setting.

**Virus scanning, step 4: mail the mailboxes send** (pull request 220, work item #1099, slice V4; [VIRUS-SCANNING.md](VIRUS-SCANNING.md), "V4 as built"). A message sent on 587 and 465, by JMAP and by the other senders through the same path (extensions, calendar invitations, vacation replies) is scanned before it is handed over. An infected one is refused with `554 5.7.1` and the virus's name, and nothing goes out or is stored. When the scanner is away it is deferred with `451`, or sent as it is, as the tenant chose for received mail.
- **Each tenant's policy:** `virus_outbound` (on by default, D18) now has its effect. It travels to mk-mail in `virus_policy`, also in an API key's login answer.
- **To see:** `virus_verdict` with direction `outbound` in the sender's tenant's trace, and on the mailbox's send usage (`GET …/send-usage`, MCP `mailboxes_send_usage`) `virus_outbound`: the messages refused in the last 30 days, with their traces. Nothing pauses the mailbox (D19). The screen comes in V5.
- **Deploy order:** mk-mail before the control plane; an older mk-mail refuses the new `outbound` field. No schema change, dependency or setting.

**Linked accounts: how far the copy has got, and 12 months of history by default** (this pull request, slice S4 of its plan; [MAILSERVER.md](MAILSERVER.md) section 7, "How far a linked account has got, and its history").
- **What was wrong.** Settings, Accounts could not show how far a linked account's copy had got. A new account linked without a history choice got all of its mail: the add screen sent an empty value, and the control plane took that as "all".
- **Now** `LinkedAccount/get` has `progress`, for "Copying: 7,620 of about 19,000. Changes are kept in step meanwhile.":
  - `state` is `starting`, `copying` or `inStep`;
  - `pulled` is the messages in the copy;
  - `total` is the messages at the other server within the history (Gmail's All Mail);
  - `lastSync` is when the last sync ended.
  The control plane asks mk-mail for it (`linked-accounts/progress`), which keeps it in memory, so no migration is needed. A new account without a choice (left out, null or empty) gets **12 months**, and **0** asks for all of it. An account already linked with all of it keeps that until it is changed.
- **For the webmail** (mkclient's part): show the line from `progress`, and send `0` for "All of it" (it sent null). The contract is in MAILSERVER.md.
- **Tests:** in Go, against our own IMAP server, the pull held after its first page: "copying" with the counted total of the history; then "in step" with every message and the last sync; and the call for the person's own mailbox only, with the service token. In PHP: the property as mk-mail tells it, null when mk-mail does not answer or answers what does not read, asked once a get and only when shown; and the history rules for create and update. Each fails with its part taken out. No migration, dependency or setting.
- **Next:** S5 is the owner's own test on his real Gmail.

**Linked accounts: folders created, renamed or deleted here follow at Gmail** (pull request 218, slice S3b of its plan; [MAILSERVER.md](MAILSERVER.md) section 7, "Folders changed here", and the JMAP contract for the webmail beside it).
- **What was wrong.** A folder made, renamed or deleted here stayed here only. A folder deleted here came back at the next pull, and one renamed here came back under its old name beside it. JMAP let a linked account's Inbox-like folders and Gmail's own be renamed or destroyed.
- **Now** a folder **made** here is made at the other server. One **renamed** or moved here is renamed there, with its sublabels. One **deleted** here deletes the label there, the deepest first, and only the label: Gmail keeps its mail in All Mail, and any other server gets it moved to its Archive first. A deleted folder does not come back. `Mailbox/set` destroy on a linked account moves the folder's mail to the Archive here and destroys it; folders with a role and `[Gmail]`/`[GoogleMail]` folders have `mayRename` and `mayDelete` false and answer `forbidden`.
- **Refused or unreachable:** a delete or rename the other server refuses is undone here once (the folder comes back empty, or gets its old name back), and a refused create stays here only; nothing loops. Unreachable: the change stays here and is tried at each sync. More than half of the folders deleted or renamed here at once is not carried out there.
- **Tests** against our own IMAP server as the other server, with a proxy that refuses chosen commands: create, rename and delete with sublabels and the mail kept; each refusal undone once; protected folders; the mass guard; and the JMAP destroy and rights. Each fails with its part taken out. No schema change, dependency or setting.

**Linked accounts: labels created, renamed or deleted at Gmail follow here** (pull request 217, slice S3a of its plan; [MAILSERVER.md](MAILSERVER.md) section 7, "Folders changed at the other server").
- **What was wrong.** A pull placed folders by name each time, and nothing recorded the folders seen. A label renamed at Gmail became a new folder here, and the old one stayed. A label deleted at Gmail left its folder here for good.
- **Now** the sync keeps the other server's folders with their folder here and UIDVALIDITY. A label **renamed** there renames its folder here (with its sublabels): the same folder, its mail and id kept. A label **deleted** there removes its folder here once its mail has gone where it still is: another folder, the Archive (Gmail's All Mail), or away when the other server does not have it any more. What was made here goes to the Archive. A label **created** there is made here, as before.
- **Never removed or renamed here:** folders with a role, `[Gmail]` and `[GoogleMail]` folders, and nothing at all when more than half of the folders are gone at once.
- **The other way round** (a folder changed here following at Gmail) is S3b, above.
- **Tests** against our own IMAP server as the other server: rename with a sublabel, delete with the mail kept, mail made here kept, Gmail's own folders kept, and most folders gone at once. Each fails with its part taken out. No schema change, dependency or setting.

**Calendar: an invitation sent to an alias gets its reply, from the alias, and shows as answered on the phone** (pull request #216, work items #1229 and #1230; [MAILSERVER.md](MAILSERVER.md) section 7, CalDAV scheduling).
- **What was wrong.** The calendar server's account had no aliases. An invitation to one of the account's aliases could be answered from a phone, but no reply reached the organizer, from a phone with send-a-response on or from a calendar program. The phone also showed the meeting as not answered.
- **Now** the calendar account carries its aliases (CalDAV login, JMAP, extensions). The account is the attendee by its own address when the event names it, else by the alias the invitation named. The answer is set and read there, and the reply goes **from that alias** (attendee, From and envelope sender), as Exchange does. Inside the server the organizer's copy now takes that reply too.
- **Tests:** by mail from outside, answered from a calendar program and by `Answer`; a colleague inside the server; the phone's answer read on the alias. Each fails with its part taken out. Local test accounts only. No schema change, dependency or setting.

**Sharing: a right of a mailbox deleted since can be taken away** (pull request #215, work items #1218 and #1219; `mailserver/README.md`, "Shared mailboxes and delegation").
- **What was wrong.** A right given to a mailbox stays stored when that mailbox is deleted, and taking it away was refused because the address no longer exists. Since a change of `shareWith` is all or nothing, `shareWith` null or a new whole map then changed nothing on such a folder, and IMAP `DELETEACL` answered `[NONEXISTENT]`.
- **Now** no rights for an address the folder already holds is taken without looking it up. Giving rights is as strict as before, and an address the folder does not hold, another tenant's too, gets the same answer as before.
- **Tests** in `internal/acl`, IMAP and JMAP, each failing with the change taken out. No schema change, dependency or setting.

**Calendars: copy rules stored and run, over the API, MCP and JMAP** (work item #1144, slice S2 of its plan; `src/MailServer/CalendarCopyRuleService.php`, `mailserver/internal/pim/copyrules.go`, `mailserver/internal/jmapd/copyrules.go`).
- **Schema:** the new table `calendar_copy_rules` (migration 0061, additive; to undo it, `database/rollbacks/0061_calendar_copy_rules.sql`). A rule is between two calendars of one mailbox that hold events. Only one rule per pair is allowed, whichever way round, and a mailbox has at most 20. Its settings: direction `a_to_b`, `b_to_a` or `both`; detail `busy` (the default) or `whole`; `all_day`; state `active` or `paused`.
- **API and MCP:** `calendar_copy_rules.list`, `.get`, `.create`, `.update` (If-Match) and `.delete`, each an MCP tool. They need calendars:read or calendars:write, which owners hold. A calendar the mailbox does not have, another mailbox's too, is 422 `not_found`. The calendars of a rule never change.
- **JMAP:** the capability `urn:mailkern:params:jmap:calendarcopyrules`, offered with the calendars, adds the methods `CalendarCopyRule/get` and `CalendarCopyRule/set`. mk-mail passes them to the control plane (`/internal/v1/calendar-copy-rules/jmap`), and a mailbox can reach only its own rules.
- **Runs:** an active rule runs as soon as it is made or changed, and again every 5 minutes (the task `calendar_copy_rules.run`). The control plane calls mk-mail's `calendars/copy-rules/run`. The result is kept on the rule as `last_run`: the counts, or the reason the run failed. A direction the rule no longer has loses its copies. A paused rule leaves its copies as they are. Removing a rule removes its copies first (`calendars/copy-rules/remove`); when mk-mail cannot do that, the rule is kept.
- **Audit:** a rule made, changed, paused, resumed or removed is audited, with the two calendars' names and the direction, never an event. A rule never changes a calendar's `includeInAvailability` (the owner's answer to question 2375). Google calendars come in through #1418's linked accounts, so this slice stores no connections. No dependency or setting.

**Calendars: the engine that copies events between two calendars of one account** (pull request #214, work item #1144, slice S1 of its plan; `mailserver/internal/caldav/copyrule.go`).
- **A rule** is between two calendars of one account: one way, either direction, or both ways, with a detail level. *Busy only* (the default) copies an event as "Busy" with its times and nothing else. *Whole event* adds the title, place, description and video link. A private or confidential event is always copied as busy only, and a copy never has attendees, an organizer or alarms.
- **Which events:** an event is copied unless it is cancelled, marked free (`TRANSP:TRANSPARENT`) or declined by the account. A tentative event counts as busy. An all-day event is copied only when it is marked busy (`TRANSP:OPAQUE`, written out), and a rule can leave all-day events out. Only events from 7 days back to 12 months ahead are copied, a window the caller can change.
- **A copy** is an event of its own with its own UID (`mkcopy-…`, a hash that names nothing of the original), linked to its original in `copies.json` in the account's calendar directory. A copy is never copied again, so a both-ways rule cannot loop. A recurring event is copied as one series: a moved instance is an override, and a declined or cancelled one is an EXDATE. Copies follow their originals: changed, removed, and put back when changed or removed by hand. Nothing is sent: copies are written to the storage as the file import writes them, not by a PUT. A second run changes nothing.
- **Not yet** (done since in slice S2, above): nothing runs a rule by itself and no rule is stored. Rules, the API, MCP, JMAP and the audit come in slice S2. No schema change, dependency or setting.

**Linked accounts: the review of the faster flag changes** (pull request #213, work item #1324; [MAILSERVER.md](MAILSERVER.md) section 7, "Changes at the other server, how fast").
- **A safety rescan with CONDSTORE.** A folder whose change counter did not move was never listed again. Now every folder is listed whole once an hour all the same, so a server that does not count some change is caught within the hour.
- **A large Inbox without CONDSTORE** is no longer listed whole every minute: only up to 5,000 messages (about 240 MB a day at most). A larger one is listed every five minutes, and at once when new mail arrives. Every minute, an Inbox of 50,000 would have used all of Gmail's 2,500 MB a day.
- **The cost of the checks, measured and written down:** about 112 commands per check for an account with 30 labels, mostly opening each folder twice. That is tens of MB a day, against Gmail's 2,500.
- **Tests for the ways a server offers CONDSTORE:** without ENABLE; an ENABLE that enables nothing, which leaves it off; a folder with NOMODSEQ, which takes the timed scan; and a counter that does not move. No schema change, dependency or setting.

## Status, 2026-12-15

**Linked accounts: flag changes at the other server arrive within a minute** (pull request #211, work item #1155, slice S2 of its plan; [MAILSERVER.md](MAILSERVER.md) section 7, "Changes at the other server, how fast").
- **What was slow.** A worker waited in IDLE up to ten minutes, and IDLE wakes only for new mail. Flags in a folder were listed again every ten minutes. So a message read at Gmail outside the Inbox could take up to twenty minutes to show here.
- **Now** a waiting worker pulls and syncs at least every minute. Where the server offers **CONDSTORE**, mk-mail turns it on after the login. A folder whose change counter did not move is then not listed at all, and one whose counter moved is asked only for what changed (`CHANGEDSINCE`). So a change in any folder is here within the minute, cheaply. **Without CONDSTORE** the Inbox is listed again every minute and the other folders every five.
- **Once a sign-in** the server's capabilities are logged in one line, with `condstore=true|false`. The first sign-in on the test server tells whether Gmail offers CONDSTORE after sign-in, which the S0 finding could not check without an account.
- **Tests:** a fake provider with CONDSTORE in front of our own server, where a change in a folder other than the Inbox is here within the minute and was asked for with `CHANGEDSINCE`; and without CONDSTORE, the Inbox each minute. The test's minute is a second and its scan an hour, so no clock decides a result. Each fails with its change taken out. No schema change, dependency or setting.

**Linked accounts: the review of the sync during a pull, done** (pull request #209, work item #1318, which follows #1155 S1; [MAILSERVER.md](MAILSERVER.md) section 7, "During a long pull").
- **Nothing is removed for good there during a pull.** A message removed here that would leave the other server for good (it is in its Trash, or the server has none) now waits for the sync after a pull that listed every folder. Before, the docs said "never for good" but the code did it in that case.
- **A sync during the pull that fails no longer stops the pull.** It is logged and the pull goes on; a refused sign-in still pauses the account. Before, a sync that failed every time let a first pull move on one page per backoff (a minute, doubling to an hour).
- **The timing, said the same in code and docs:** the first sync during a pull comes a minute into it, then at least a minute after the last one, at the next page. A short pull of new mail has none, just the sync after it; before, a wait of a minute or more meant two syncs per wake.
- **Tests that do not race a clock:** the tests of the sync during a pull hold the pull between pages on purpose, then let it go. That was the CI failure of #208, where a fast runner ended the pull first. New tests cover the risky branches:
  - a removal here goes to the Trash there and never for good during the pull;
  - a message not pulled yet is never touched there;
  - the limit on mail gone here holds in a partial round;
  - a failing sync during the pull does not stop it, and a fatal one pauses the account.
  Each fails with its change taken out.
- **The cost of the listings,** measured: about 33 bytes a message, flags only. On Gmail (CONDSTORE) a folder is listed again only when it changed or every ten minutes. No schema change, dependency or setting.

**Linked accounts: the two-way sync runs while a long first pull is under way** (pull request #208, work item #1155, slice S1 of its plan; [MAILSERVER.md](MAILSERVER.md) section 7, "During a long pull").
- **What was wrong.** The sync ran only after a whole pull. A first pull of years of Gmail takes hours, so for those hours a message read or flagged at either side stayed as it was at the other.
- **Now** the pull calls the sync between its pages (100 messages each), at most once a minute (`SyncDuring`). It covers the folders pulled so far: read, flagged, answered, moves and removals go both ways as after a pull.
- **Partial means careful:** a message here that the sync does not find there is not removed while folders are still unlisted; that waits for the first sync after a pull that listed every folder. No folder is made at the other server meanwhile, and a removal goes to its Trash, never away for good.
- **A restart half-way through** goes on from the last stored page: nothing is lost and nothing stored twice.
- **Tests:** a fake server of 5,000 messages, where changes at both sides travel while the pull is still running; a message removed there that goes here only after the whole listing; a restart half-way. The engine calls `Job.Between` after each stored page, and an error there stops the run like a source error. The existing sync tests pass unchanged. No schema change, dependency or setting.

**Backups: calendars and contacts in the backup, and backup sets kept for N days, optionally encrypted** (this pull request, work item #1146, slice S1 of its plan; [MAILSERVER.md](MAILSERVER.md) "Backups", [OPERATIONS.md](OPERATIONS.md) "Backup sets").
- **Calendars and contacts** are in each tenant's backup file now (format version 2). They are read consistently while mk-mail writes, restored with the mail, and checked: every calendar, address book, event and card against its index. A restore still never overwrites: a store, calendar root or contact root that holds the tenant is refused. Version 1 files still restore.
- **A backup set** (`mailserver/internal/backup`) is one directory per run on a target, with every tenant's file and `set.json` last. A failed run removes what it wrote and leaves the older sets alone. Retention keeps N days (default 14), never fewer than 3 sets, and removes old ones only after a new set has been written and checked.
- **Encryption** with the installation's backup key (AES-256-GCM in chunks, a key per file, standard library only). Without the key a set cannot be read, and with another key it is named as the wrong key.
- **Targets:** an interface, with the local path in this slice. `mk-admin backup-set`, `backup-sets` and `backup-key` use it until the control plane runs the schedule.
- **Not yet:** the Storage Box over WebDAV and S3 (S2); the schedule, targets, sealed credentials, the database dump, notices, API and MCP in the control plane (S3); the page (S4); the weekly restore check (S5). No schema change, no dependency, no setting.

**eDiscovery: search and export the mail of a whole tenant for a case** (pull request #203, work item #469, M8.4; [MAILSERVER.md](MAILSERVER.md) section 7, "M8.4 status").
- **Search** (`POST /v1/tenants/{tenant}/discovery/searches`, MCP tool `discovery_search`): all the tenant's mailboxes and shared mailboxes at once, deleted ones too until they are erased, or the ones listed. Words anywhere, from, to, subject, a date range, and what litigation holds kept (searched too, alone, or left out). A page at a time with a cursor.
- **Export** (`POST /v1/tenants/{tenant}/discovery/exports`): the same query as a ZIP, streamed through PHP, never held in memory: every message byte for byte, then `manifest.json` with each message's mailbox, folder, dates, size and SHA-256, and where the next part starts. Not an MCP tool.
- **Who:** the new scope `discovery:read`, the tenant's owners only and a key only when it names it (the owner's yes of 2026-12-15). Every search and export needs a case reference and is in the audit log as `discovery.searched` or `discovery.exported`, with the case, the query and the counts, never a message's content.
- **The page:** a tenant's new *eDiscovery* section, with the form, the results, Next and Export as ZIP.
- **The mail server:** `mailserver/internal/discovery`, two calls on the internal port. Each call is bounded (messages looked at and read, time, and bytes for an export) and goes on with a cursor; it never makes a mailbox or changes one. Fuzz targets `FuzzDecode` and `FuzzCursor`.
- No schema change, dependency or setting; no Dockerfile, compose or CI change.

**Mail store: a folder change that fails at the very end no longer splits memory from disk** (pull request #201, work item #1231).
- **What was wrong.** When saving the folder list failed only at its last step (the sync of the directory), the new list was already on disk but the open mailbox kept the old one. After a failed folder delete, the folder stayed visible and took new mail, which a restart would have lost. The search index's long test found it as four "dead" messages: they were that folder's messages.
- **Now** the open mailbox takes the list that is on disk, the error is still reported, and a delete removes the folder's files. A test fails each kind of list change that way and checks memory against a restart. The test's seed 1958 runs in every test run.
- **Search was never wrong:** a removed message cannot show in a search, because a search answers only for the messages the mailbox lists. The purge, its timer and the index are unchanged.
- After the fix, 5,000 sequences passed on 2026-12-15 in 708 s, run as the test binary itself; the race detector finds no race in the store (122 tests). No schema change, dependency or setting.

**Go's race detector over the store, health and mk-mail** (pull request #200, work item #1143; [MAILSERVER.md](MAILSERVER.md) section 0, "The race detector").
- **New:** `php bin/test --go-race`, a local lane only: no workflow runs it, so it costs no CI minutes. The Go image gets a fourth stage, `race`, with a pinned C compiler, which the race detector needs. Nothing is built from it, so the mail server's image does not change.
- **No data race** in the 212 tests of the store, health and mk-mail.
- **The long differential runs of the search index finish**, and can be repeated with `MK_INDEX_DIFF_RUNS` and `MK_INDEX_DIFF_SEED`. 1,500 sequences passed in 171 s. A run of 2,500 found a fault at seed 1958: four removed messages were not purged from the index an hour later. It is filed as #1231 and not fixed here.
- A Dockerfile and compose change (a new stage and a new local service), merged with the owner's yes.

**The device sync extension** (pull request #199, work item #891): its notes moved with the extension (#1491).

**Microsoft 365 import: the default app's tenant setting, said the same everywhere** (pull request #198, work item #1086). The owner's Entra app is single tenant, and Microsoft refuses a single-tenant app asked at `organizations`, which is what an empty `MK_MAIL_M365_TENANT` means.
- **Now** `.env.example`, `mailserver/README.md`, `docs/MAILSERVER.md` and `docs/TEST-SERVER.md` say the same: the default app is registered in the operator's tenant; a single-tenant app needs its Directory (tenant) ID in `MK_MAIL_M365_TENANT` and imports only that tenant's mailboxes; empty works only for a multitenant app. Microsoft's documents are cited, and what they do not say is marked as not verified.
- **The Import mail page**, when Microsoft does not start a sign-in with the mail server's app, now names the tenant setting as the likely cause instead of only "try again in a minute". Wording only; a test checks it.
- Customers are not offered an import from their own Microsoft 365 by this. No schema change, dependency or new setting; `.env.example` changed (comments only).

**Platform dashboard: a big platform loads fast** (pull request #197, work item #961). The dashboard checked the limits, health and open notices of up to 200 tenants on every load, about five calls a tenant.
- **Now** that check is kept for a minute, per operator, and the page says how old it is ("as of 40 seconds ago"). A tenant created, changed or deleted starts a new check at once. Mail sent today, feedback and the tenant counts are still read at every load.
- **Measured** with 200 seeded tenants in the test container: 1.1 to 1.3 s per load before; 27 ms for a reload within the minute after, and 1.2 s when the minute is over.
- No schema change, dependency or setting; kept in Redis, and without Redis the page is only slower.

**Linked accounts: a read of a stored password shows in the log** (pull request #196, work item #1067). mk-mail asks for a linked account's password at every sign-in, and that call was neither audited nor logged, so a stolen service token could read every app password without a trace.
- **Now** each read is a log line with the linked account's id, and nothing else: never the password, the address or the login.
- **A warning** when one account is read more than 30 times in an hour; the pull signs in a few times an hour.
- **Nothing is refused or slowed**, and nothing is audited. Counted in Redis; when Redis is down, that is a warning of its own.
- No schema change, dependency or setting.

**Search: measured again with the index** (pull request #195, work item #989, slice 5.7 of [SEARCH-INDEX.md](SEARCH-INDEX.md), "5.7 as built"). The searches of the first measurement, run again on 10,000 and 100,000 generated messages, over the webmail's JMAP and IMAP.
- **A text search over 100,000 messages** takes at most 298 ms, where it took 27 to 30 seconds before the index, and at most 595 ms right after a restart. The design's limits (300 ms, and 1 s after a restart) hold.
- **Until a mailbox is indexed** a search still reads every message, as before: 26 to 34 seconds for a word at 100,000 on this busy machine. The indexer does 100,000 messages in about a minute after a start.
- **The index** of 100,000 messages takes 53.8 MiB on disk.
- **Measured on generated mail only**, on the development machine with other work running, not on the test server.
- **Open:** IMAP's search by sent date over 100,000 messages ended the session once; not explained yet, item #1221.
- The measurement stays as a test behind `MK_SEARCH_SCALE=1`. No code change outside the tests, no schema change, dependency or setting.

## Status, 2026-12-14

**Sharing: four follow-ups from the review of pull request #145** (pull request #194, work item #944).
- **Other organisations stay hidden:** sharing a folder over IMAP with an address of another tenant now gets the same answer as an address that does not exist.
- **One right, one answer:** over JMAP, `mayRename` and `mayDelete` are the same right. A change that turns one on and the other off is refused with `invalidProperties`; until now chance decided.
- **All or nothing:** a JMAP change of `shareWith` for several people is checked first and written once. Until now a failure on the third left the first two written.
- **No waiting on the disk:** the first question about a large tenant no longer holds up every other tenant while its mailboxes' rights are read.
- No schema change, dependency or setting; the stored rights are unchanged.

**Search: phones and mail programs search the word index** (pull request #193, work item #988, slice 5.6 of [SEARCH-INDEX.md](SEARCH-INDEX.md), "5.6 as built"). IMAP's SEARCH and an extension's search now answer from the same index as the webmail, so they find the same mail.
- **Phones (an extension's search):** a search covers the whole mailbox. Until now it stopped at the newest 5,000 messages or after 20 seconds.
- **Matching changes for both, as decided (D14, D15):** a word is found from its start, no longer in the middle of another word. Words may stand apart; quotes ask for them together.
- **While an index is being built** nothing is missed: messages it does not hold yet are read, which is slower.
- **Still read message by message:** IMAP's HEADER and SENT date keys.
- No schema change, dependency or setting. **Next:** the measurement on the built index (5.7).

**Virus scanning: a dead clamd is restarted** (work item #1183; [VIRUS-SCANNING.md](VIRUS-SCANNING.md), "The start, as built"). The scanner's container runs a start of our own in place of the image's. When clamd or freshclam ends, from a crash or a lack of memory, the container ends with it and Docker starts it again. Until now it stayed up, unhealthy, and mail waited with `451` until someone restarted it.
- **What it costs:** scanned mail is deferred while clamd loads its signatures again, about half a minute.
- **Checked by** `php bin/test --clamav-image`, which kills each daemon in turn and waits for the container to be healthy again.
- **Changes the Dockerfile** of `docker/clamav` (the start and its entrypoint) and comments in `docker-compose.yml`. No setting, schema change or dependency.
- This closes the item left open in steps 2 and 3 below, before scanning is turned on.

**Virus scanning, step 3: mail received on port 25** (pull request #192, work item #1098, slice V3; [VIRUS-SCANNING.md](VIRUS-SCANNING.md), "V3 as built"). mk-mail has each message scanned before it accepts it. An infected one is refused with `550` and the virus's name, or held in quarantine, as the tenant chose. When the scanner is away, the mail is deferred with `451`, or delivered and marked as unscanned.
- **Off until it is turned on:** nothing is scanned until `MK_MAIL_SCAN_ADDR` is set on mk-mail. From then on scanning is on for every tenant, with refuse and defer as the defaults.
- **Each tenant's policy:** `virus_scan`, `virus_action`, `virus_unscanned` and `virus_outbound` in `spam_policy.get` and `.update`, in the API and MCP, audited.
- **To see:** the `virus_verdict` event in the mail trace, the reason on a held message's event, `X-Mailkern-Virus` on delivered mail (a sender's own is removed), and the scanner's state in mk-mail's `/healthz`.
- **Schema change:** migration 0045 adds four columns to `mail_spam_policies`, with a rollback file. No dependency.
- **Open, before it is turned on:** a dead clamd is not restarted by Docker (see step 2), and all scanned mail would then wait.
- **Not yet:** sent mail (V4), and the admin UI's settings, quarantine reasons and counts (V5).

**Linked accounts: a lost copy here no longer empties the mailbox at the provider** (pull request #191, work item #1105). When 100 or more messages and more than half of a linked account's mail are gone here at once, the sync removes nothing at the provider and logs a warning with the counts. Those messages stay at the provider only. Someone who does want that much gone deletes it at the provider, or here in steps ([MAILSERVER.md](MAILSERVER.md), section 7). No schema change, dependency or setting.

**Virus scanning, step 2: the ClamAV container** (pull request #190, work item #1097, slice V2; [VIRUS-SCANNING.md](VIRUS-SCANNING.md), "V2 as built"). The stack gets a `clamav` service: ClamAV 1.5.5, pinned by digest, with our settings, kept current by its own freshclam. No mail is scanned yet: mk-mail starts using it in step 3 (V3).
- **On the next release** it starts with the stack and takes about 1 GiB of memory, about 2 GiB while new signatures load, limited to 3 GiB (decisions D15 and D24), and about 110 MB on a new volume. No port is published, and no other service waits for it.
- **New check:** `php bin/test --clamav-image` starts the production service without a network and checks its permissions, its processes and clamd's answers. The other suites do not run it.
- **Open, before scanning is turned on:** when clamd dies, its container stays up as `unhealthy` and Docker does not restart it.
- **New image:** `clamav/clamav`, a separate program (GPL-2.0). No code dependency, no schema change. The four `MK_MAIL_SCAN_*` settings are described in `.env.example` and do nothing yet.

**Todos, step 3: JMAP** (pull request #189, work item #1082, slice T3; [TODOS.md](TODOS.md), "As built: JMAP"). Everything the webmail needs for its todo screens is there over the mailbox's own session: the capability `https://mailkern.com/jmap/todos` with `Todo` and `TodoComment`, the views and the tag counts in the person's time zone, subtasks made in the same call as their parent, and comments.
- **Changes and push:** a change by any protocol (the webmail, the API, a calendar program, a phone over an extension) is in `Todo/changes` and is pushed to open screens. A new comment is too, and is told apart from a change of the todo.
- **Who may:** the mailbox's own person. A shared mailbox and a linked account have no todos. A comment is signed by the login, and only its author can change it.
- **Unchanged:** JMAP for calendars. No schema change, dependency or setting.
- **Not yet:** the webmail's screens (T4). No real JMAP client has been tried.

**Todos, step 2: the API and the MCP tools** (pull request #188, work item #1081, slice T2; [TODOS.md](TODOS.md), "As built: the API and MCP"). A tenant's owners, and an API key that was given the scope, can list, make, change, complete, reopen and delete a mailbox's todos, read the tags with their counts, and comment, over `/v1` and with 12 MCP tools. Comments can be asked for since a moment, so an agent can follow a conversation without reading every todo.
- **Who may:** the new scopes `todos:read` and `todos:write` work like the calendars': members and viewers hold neither, and a key only when it is named.
- **Comments are signed by the login:** one made through a key carries the key's label, and only its author can change it.
- **Audit:** every write is recorded with the ids, never with a title, a description, a tag or a comment's text.
- **No** schema change, dependency or setting. The store in mk-mail is unchanged.
- **Not yet:** the webmail (T4).

**Import from Microsoft 365 with an app per company, step 2 of 2: the setting and its page** (pull request #187, work item #1095; [MAILSERVER.md](MAILSERVER.md), "The app per company"). A company's owners enter their own Microsoft 365 app (client ID and tenant ID) once, on the new page "Import sources", and import any number of mailboxes with it. Nothing is redeployed or restarted.
- **Test button:** asks Microsoft about the IDs as typed and names the likely cause when the app does not work, with Microsoft's own error. It cannot tell whether the app allows public client flows or may have Mail.Read; those show at the first sign-in, and the page says so.
- **Safe to change:** an import keeps the app it started with. One company's app is never shown to or used by another, nor by its child tenants. A company without one uses the mail server's (`MK_MAIL_M365_CLIENT_ID`), as before.
- **API and MCP:** `import_settings.get`, `.update` and `.test_app`, for owners, under the imports' scopes. Each change is audited with both IDs.
- **Schema change:** migration `0044_tenant_import_settings` adds one table and two nullable columns on `mailbox_imports`, with a rollback. No dependency, no setting.
- **Not yet:** a real import with a company's own app.

**Todos, step 1: the store in mk-mail** (pull request #186, work item #1080, slice T1; [TODOS.md](TODOS.md), "As built: the store"). mk-mail lists, makes, changes, completes, reopens and deletes todos on the VTODO objects CalDAV and extensions already share, with tags and their counts, subtasks, and the views Today, Overdue, Tomorrow, Coming, No deadline and Done in the person's time zone. Comments are kept beside the todo and go when it goes, whichever protocol deletes it. The control plane reaches all of it through 12 internal calls; nobody else can use it before T2 (API and MCP) and T3 (JMAP).
- **Checked with a real client:** Thunderbird 162, both ways: every field, the tags and the subtask relation survive, and comments stay when it rewrites a to-do. An iPhone's Reminders is not checked yet.
- **A gap against the plan:** comments are not in `mk-admin backup`, because calendars, and so the todos themselves, are not in it yet.
- **Also changed:** an iCalendar line may be 192 KiB long (64 KiB before), for a description at its limit; comments count in the mailbox's 256 MiB of calendar storage. No dependency, no schema change, no setting.

**Search: the webmail searches the word index** (pull request #185, work item #987, slice 5.5 of [SEARCH-INDEX.md](SEARCH-INDEX.md), "5.5 as built"). JMAP's `Email/query` answers its text, address and subject conditions, `hasAttachment` and the sorts by sender, recipient, subject and date from each mailbox's word index, and opens no message for them. At 100,000 generated messages a text search takes 76 to 113 ms warm and 211 to 227 ms cold, instead of 28 s and 61 s; the latency test (`MK_SEARCH_SCALE=1`) holds it under 300 ms and 1 s. Messages not indexed yet are read and match the same, so a search is complete while the index is being built. Matching follows decision D15: words from their start, anywhere in the message, quotes for words together; a match inside a word (`rapport` in `kvartalsrapport`) no longer counts. The webmail's lookup of a message by its Message-ID reads only that message. A shared account still sees only its folders. IMAP and extensions still scan, until slice 5.6. No dependency, no schema change, no setting.

**Import from Microsoft 365 with an app per company, step 1 of 2: mk-mail** (pull request #184, work item #1094). The sign-in, its poll and the token refresh use the app (client ID and tenant) that the call or the import names, so imports with different apps run side by side without a restart. `MK_MAIL_M365_CLIENT_ID` and `MK_MAIL_M365_TENANT` stay as the default when none is named. A bad client ID or tenant is refused before anything is sent to Microsoft. Nothing changes for anyone yet: the control plane names no app until step 2 (#1095), which brings the setting, its page and the migration. No schema, setting or dependency here.

**Search: the indexer** (pull request #183, work item #986, slice 5.4 of [SEARCH-INDEX.md](SEARCH-INDEX.md), "5.4 as built"). mk-mail now makes a word index for every mailbox in the background, the newest messages first, and keeps it up to date from the change log. It gives way to requests and adds no fsync to a delivery. The words of an expunged message leave the index files after 5 quiet minutes and at the latest an hour after the expunge (decision D13, now in section 2 of MAILSERVER.md); words found at a start go at once. The open indexes stay within `MK_MAIL_SEARCH_MEMORY` (256 MiB by default), `/healthz` shows `search_indexing`, and `mk-admin search-rebuild` can run next to mk-mail. A test of random changes, crashes, failed writes and rebuilds compares the index with a scan after every step; it found two bugs, which are fixed. Searches do not use the index yet, so a search does and costs what it did. The first start after the release reads every stored message once. No dependency, no schema change. Next is slice 5.5, `Email/query` on the index.

**The Import mail page reloads by GET** (pull request #182, work item #1058). While an import is under way the page asks for itself again by GET instead of reloading, and the page that answers a refused start no longer reloads itself. Before, that reload made the browser ask to send the form again, with its password. No schema, setting or dependency.

**Search: the index in the store** (pull request #181, work item #984, slice 5.3 of [SEARCH-INDEX.md](SEARCH-INDEX.md), "5.3 as built"). `internal/store` keeps a word index for a mailbox in `search/`: a manifest, segment files and a journal. A test fails every write, fsync, rename, cut and removal of a flush, a merge and a purge in turn; after each, the index opens, finds what it lacks and answers as the messages do. Damage costs only the indexing of the messages it held. A backup leaves the index out, and removing a mailbox removes it. `mk-admin search-check` checks an index next to a running mk-mail, and `search-rebuild` makes it anew. mk-mail does not open an index yet, so a search does and costs what it did. The purge of removed messages' words is built and has no timer: that waits for decision D13. No dependency, no schema change. Next is slice 5.4, the indexer.

**An import no longer hangs on a message Microsoft never gives** (pull request #179, work item #1133). A message Microsoft Graph answers with a 5xx is tried in 3 runs and then left out and counted as an error, so its folder and the import can finish; before, it was tried for ever and the import ended as failed after 8 runs. It counts only when Graph gives another, known message right after it, so nothing is left out while Microsoft is down. The count is in the import's ledger and survives a restart. A finished import says how many messages were left out. Only mk-mail changes: no schema, setting or dependency. An mk-mail from before this change cannot read a ledger with the new lines (`ledger_damaged`). **Not yet:** a list of the messages left out on the import page, which shows their number.

**Search: the segment file** (pull request #178, work item #983, slice 5.2 of [SEARCH-INDEX.md](SEARCH-INDEX.md), "5.2 as built"). `internal/searchindex` writes, reads, checks and merges the files the word index will be made of. Nothing calls it yet, so a search does and costs what it did. At 100,000 generated messages a segment is 65.6 MiB (the design measured 65), and a purge of one message rewrites it in under a second. Every byte is under a checksum that is checked before the byte is used, so a damaged file gives an error and never a wrong answer. No dependency, no schema change. Next is slice 5.3, the index in the store.

**Search: text, words and the query parser** (pull request #177, work item #982, slice 5.1 of [SEARCH-INDEX.md](SEARCH-INDEX.md), "5.1 as built"). `internal/mailtext` is the one place that says what a search reads of a message; JMAP, IMAP and extensions use it, and what matches does not change. It also holds the tokenizer and the query parser the index will use, which nothing calls yet. Opening a stored message no longer decodes its attachments to check them (`mimeparse.ParseStructure`): a message with a 100 KB attachment parses about 6 times faster. Two kinds of crafted message that made `jmapd` panic, and so failed every text search of their mailbox, now read like any other. A text search still reads every message until slice 5.5. No dependency, no schema change.

**Search: the cheap conditions first** (pull request #176, work item #981, slice 5.0 of [SEARCH-INDEX.md](SEARCH-INDEX.md)). `Email/query` evaluates a filter from memory first (folder, keyword, date, size, thread keywords), then from the message's summary, and opens the file only when the answer still depends on it, whatever the order the filter is written in. So a text search within one month reads that month's messages, not the mailbox. What matches does not change. An extension's search already worked that way; a test now holds it to it. A text search with no other condition costs what it did: that takes the index (slices 5.1 to 5.5). No dependency, no schema change.

**Todos, step 0: the contract** (pull request #175, work item #1079, slice T0; [TODOS.md](TODOS.md)). Documentation only, nothing is built. The page sets the data model over the VTODO objects the calendar storage already keeps, the views in the person's time zone, subtasks, comments, the JMAP capability `https://mailkern.com/jmap/todos`, the API routes and MCP tools, the scopes `todos:read` and `todos:write`, and the limits. Checked the same day: there is no JMAP standard for tasks, only Internet-Drafts.

**Google sign-in has an address setting of its own** (pull request #174, work item #1093): `MAILSERVER_OAUTH_BASE_URL`, an https address without a path, sets the redirect address and whether the sign-in is offered. Empty, it is `PUBLIC_URL` as before. So a test copy of production can offer the sign-in while `PUBLIC_URL` stays empty and SES feedback stays with production. A bad value stops the start. `docker-compose.yml` passes it, empty by default, to `web`, `worker` and `scheduler`.

**Linked accounts, step 3: sending, two-way changes and removal** (pull request #173, work item #1033, slice L3):
- **What there is now.**
  - The person sends as a linked address: an active linked account is an Identity of the mailbox, and the message goes out through that account's own SMTP server, with the linked address as From and MAIL FROM. The submission exists only once that server took the message; any refusal leaves the draft in Drafts. The sent message is in the linked account's own Sent, once.
  - Reading, flagging, answering, moving and deleting go both ways. The other server wins when both sides moved or removed a message, and a change made here does not come back.
  - Removing an account carries out the choice for its copied mail: into a folder named after the address in the own mailbox, or deleted for good. Nothing of the copy or its quota is left. The console keeps the mail.
- **Safe.** A message deleted here goes to the other server's Trash, never straight away. One that seems gone there is looked for twice and by its Message-ID before it is removed here, and most of the mail gone at once is not believed. Retention here never deletes there. A removal survives a restart half-way, and a litigation hold keeps its messages.
- **New internal call:** `POST /internal/v1/linked-accounts/remove` (mk-mail's). `GET /internal/v1/linked-accounts/pull` also names the SMTP server and the display name. No schema change, no new scope, no dependency.
- **Not yet.** The webmail's composer with the linked Identity (mkclient, from the contract). Keywords other than read, flagged and answered stay on one side; drafts made in a linked account's folders are not uploaded.
- **Tests.** Go: sending against scripted and own SMTP servers with every refusal, the Identity per state, Sent never missing, the sync both ways with clashes, refusals, lost connections and mass removals, the removal with both choices, a crash half-way, a hold, no room and wrong ids. PHP: the choice handed to mk-mail before the account goes, every refusal leaving the account, another mailbox's account, the console.

**Linked accounts, step 2: the continuous pull** (pull request #169, work item #1032, slice L2):
- **What there is now.** mk-mail pulls each active linked account's mail (Gmail or any IMAP server) into the account's own copy and serves it over the owner's JMAP session as an account of its own (`urn:mailkern:params:jmap:linkedaccount`, `mailAccountId` on the LinkedAccount). The last 12 months unless the account says otherwise (a wider window later fetches the older mail too), Gmail's All Mail skipped, a message under several labels stored once (Gmail's message id, or the Message-ID), Inbox first. New mail in the Inbox comes within moments (IDLE), elsewhere within 10 minutes (a minute where the server has no IDLE). A restart goes on where it stopped and stores nothing twice.
- **Never a silent stop.** A refused sign-in, a bad certificate, a full copy and the like pause the account with that reason, audited by the system; the person sees it and signs in again or makes room, then resumes. A server that is down is tried again, from a minute to an hour.
- **Safe.** The password is asked for at every sign-in and kept in memory for that connection only, never logged or audited. The pull only reads at the other server. The copy has a quota of its own, the size of the mailbox's.
- **New internal calls:** `GET /internal/v1/linked-accounts/pull`, `POST /internal/v1/linked-accounts/{id}/secret` and `/pause`. No schema change, no new scope, no dependency.
- **Not yet.** Changes both ways, sending and carrying out `onDestroyKeepMail` came with L3, Google OAuth with L6.
- **Tests.** Go: the pull from our own IMAP server end to end, the refused sign-in, workers stopping and starting, dedupe, the window, IDLE, the JMAP account, the control plane's list. PHP: the three internal calls (what is listed and when, the password only while pulled, the pause with its audit and a resume), `mailAccountId`.

**Linked Gmail accounts that sign in with Google, with the person's own OAuth client** (pull request #172, work item #1036, slice L6; docs/LINKED-ACCOUNTS-GOOGLE.md):
- **The finding first.** What Google's own documents say about token lifetime by audience and publishing status, the scope, the redirect address and Internal apps is section 1 of the doc and a note in the vault. The main correction to the plan: Google now has a **Personal** mode, in which a person's own app has no 7-day expiry and no unverified screen. The guide recommends it over publishing an External app.
- **What there is now.**
  - From the webmail, the person starts a sign-in with their own client id and secret (`LinkedAccount/signIn`) and allows access at Google.
  - Google sends them back to `/oauth/google/callback` on the Mailkern host. The code is exchanged with PKCE, the Gmail scope is checked, both logins are tested with XOAUTH2, and the account is made with `auth: oauth`.
  - `LinkedAccount/signInStatus` says how it ended.
  - Access tokens are refreshed when they run out. A revoked or expired sign-in pauses the account with `sign_in_again` (audited), and signing in again makes it active.
  - The pull works with these accounts too: mk-mail is given an access token at each sign-in, and a new one when Gmail ends the connection as the token runs out. If Gmail refuses a token, Google is asked whether the sign-in has ended.
  - The capability carries the redirect address and the step-by-step guide.
- **Safe.** The client secret, the refresh token, the access token, the PKCE verifier and the state are sealed or hashed, and are in no answer, page, log line, audit entry or error. Each sign-in is taken once, within 10 minutes, at most 5 open a mailbox. A failed sign-in keeps nothing.
- **Schema change:** migration 0043 (OAuth columns on `linked_accounts`, the table `linked_account_sign_ins`), with `database/rollbacks/0043_linked_account_oauth.sql`. The internal check call takes `access_token` in place of `password`. No new scope, no dependency.
- **Also fixed:** the pull (L2) did not take an app password with a space in it, as Google shows them, and tried again for ever without pausing the account.
- **Not yet.**
  - The real sign-in on the owner's throwaway Google app (the plan's condition for done).
  - The webmail's Google button: mkclient, from this contract.
  - A sign-in started from the console.
- **Tests.**
  - PHP: the whole flow against a fake Google OAuth server, including:
    - the authorization address
    - a replay
    - each failure keeping nothing: declined, scope unticked, wrong secret, no refresh token, XOAUTH2 refused, Google down, expired, unknown state
    - the refresh, Google busy, revoked → sign in again → active again
    - field rules, the open sign-in limit, updates refused, the mailbox's deletion
    - no secret anywhere
  - Unit: PKCE against RFC 7636's own example, the refusal mapping, the guide.
  - Go: XOAUTH2 matching Google's documented example, against scripted IMAP (with and without SASL-IR) and SMTP servers that answer as Gmail does, including the error challenge and its empty reply. Also our own servers (no XOAUTH2, so refused), the token rules, the check call with `access_token`, the capability's `oauth` part, and the two methods handed on. The pull from our own IMAP server behind a front that takes XOAUTH2 only and ends the connection with the token.

**Linked accounts from the webmail, over the mailbox's own JMAP session** (pull request #168, work item #1060; the contract is mailkern-client's `docs/LINKED-ACCOUNTS.md`):
- **What there is now.** The person signed in to a mailbox lists, tests, adds, pauses, resumes and removes that mailbox's linked accounts over JMAP: the capability `urn:mailkern:params:jmap:linkedaccounts` with the presets, and `LinkedAccount/get`, `/set` (with `onDestroyKeepMail`) and `/check`. The webmail's Settings, Accounts shows once the session offers it. The console's `linked_accounts.*` are unchanged.
- **Safe.** Only the mailbox's own login, only its own accounts, only a mailbox of kind user (a shared one never has the capability). The password is in no answer, log line, audit entry or error. Every test that dials is counted for the mailbox (10 an hour, presets too) as well as for the tenant and the installation (#1054), and a limited call is `rateLimit` with `retryAfter`; the port policy of #1054 holds (`allowAnyPort`).
- **New internal calls:** `GET /internal/v1/linked-accounts/capability` and `POST /internal/v1/linked-accounts/jmap`. No schema change, no new scope, no dependency.
- **Not yet.** The `linkedaccount` capability on a linked account's own mail account came with L2 (#1032); OAuth with L6.
- **Tests.** PHP: the whole flow over the internal call, every refusal as the contract's SetError leaving nothing behind, another mailbox's accounts never reached, shared, paused and JMAP-less mailboxes and tenant members refused, the per-mailbox limit with its retry time, the password in no answer, log or audit. Go: the session's capability (own account only, none for a shared account, none without the control plane's offer), the methods handed on with the mailbox, the errors with `retryAfter`, creation ids in one request, the password in no answer or log line; the control plane client.

**Calendar and contact import from ICS and VCF files** (this pull request, work item #471, M8.6):
- **What there is now.** On a mailbox's Calendar or Contacts page, owners import a .ics or .vcf file (up to 10 MB) into a calendar or address book, the default one, or a new one (a calendar is named after the file unless named here). The page says what became of it: added, already there, replaced, and what was left out and why. The same through the API (`calendars.import`, `address_books.import`) and MCP, under `mailbox_imports:write`.
- **Safe to repeat.** An event or contact already there is left as it is (or replaced, when asked), and those without a UID get one made from their content, so importing the same file twice adds nothing. Nothing is sent: an imported meeting invites nobody and answers no one.
- **Fast enough.** The objects are stored with the same checks as a calendar or contacts program's own writes, but in one go: about 5 s for 10,000 events here.
- **New internal calls:** `POST /internal/v1/calendars/import` and `/internal/v1/contacts/import` (mk-mail). No schema change, no new scope, no dependency.
- **Not yet.** vCard 2.1 (Outlook's own vCard export) and CSV contacts; calendars and contacts from Microsoft 365 or another CalDAV/CardDAV server; files larger than one call stores within 55 s.
- **Tests.** Go: the file cutter (an export with time zones, a recurring event with an override, to-dos, events without UID, free-busy, several VCALENDARs, vCard 3.0, 4.0 and 2.1, refusals that never quote the file, the limits), the batch stores (outcomes, repeat, replace, one UID per mailbox, nothing sent, limits, all or nothing, 10,000 events and 20,000 cards in time), the internal calls with the real stores, the daemon; three fuzz targets 60 s each. PHP: API with scopes, mapping, validation, mk-mail's refusals, shared and deleted mailboxes, audit without content, MCP; the upload forms.

**Linked accounts, step 1: the model, the sealed password and the connection test** (pull request #164, work item #1031, slice L1 of the live linked accounts):
- **What there is now.** An owner links another provider's mailbox to a mailbox: the address and display name (its Identity), the servers (the Gmail, iCloud Mail or Fastmail preset, or any IMAP and SMTP server typed by hand) and an app password. The mail server logs in to both servers first, over TLS only; a wrong password is refused under its field and nothing is kept. The account can be tested before saving and again later, changed (a new password or server is tested first), paused, resumed and removed. New operations `linked_accounts.*`, each with an MCP tool; new owners-only scopes `linked_accounts:read` and `:write`.
- **Safe.** The password is sealed to its account and in no answer, log line, audit entry or error. TLS from the first byte or STARTTLS, the certificate checked against the host name, no address that is not on the internet. Deleting the mailbox pauses its linked accounts and drops their passwords.
- **Schema change:** migration 0042 adds the table `linked_accounts`; undo with `database/rollbacks/0042_linked_accounts.sql`. New internal call `POST /internal/v1/linked-accounts/check` (mk-mail).
- **Not yet.** Nothing is fetched or sent through a linked account until L2 (the pull) and L3 (write back and send through its SMTP); the add-account screen is mkclient's (L4); Google OAuth with the user's own app is L6. Outlook.com is no preset (Microsoft is ending password logins for personal accounts).
- **Tests.** Go: the SMTP login against our own submission server on 465 and 587 (right and wrong password, certificates for another name or nobody's, clear text, no STARTTLS, loopback refused), a scripted server (AUTH LOGIN only, no password login, a busy server, replies that are not SMTP), and the check call against our own IMAP and SMTP servers at once with the password in no answer or log line. PHP: the account from the test to its removal, every refusal leaving nothing, validation field by field, the limits, the mailbox's deletion and restore, the sealed password per account, MCP, tenant isolation and the role checks of every operation.

**The "Import mail" page on the mailbox, step 4 of 5** (this pull request, work item #898, M8.5 slice I4):
- **What there is now.** From the mailbox's page, owners open "Import mail": start from Microsoft 365 (the code, where to enter it and until when, with a copy button) or from an IMAP server (a form; refusals under their field, the password never put back); progress (folders done of all, messages, size, errors, last error) with Pause, Resume and Cancel (in the ⋮ menu, behind an in-app modal); a pause for a full mailbox said as such; the report of the last import with its errors, without content; "Catch up" to bring only what is new; every import of the mailbox. The page reloads itself while something is under way.
- **Through the API only.** No new operation, no schema change. Members and viewers neither see the link nor reach the page (403).
- **Tests.** `tests/Ui/MailboxImportPagesTest.php` (owners only, the Microsoft 365 import from the code to Catch up and Cancel, the IMAP refusals and Catch up, a second import refused, the account read back). Browser proof `tests/Browser/mailbox-import-proof.mjs` at 1440 and 375 px: 78 of 78 checks, screenshots in `docs/screenshots/2026-12-12-mailbox-import/`.
- **Not yet.** Progress broken down per folder (messages and bytes per folder): the engine reports totals; a breakdown needs a schema change. The real runs on the test host (Microsoft 365 after the owner's Entra app; an outside IMAP server).

**Importing mail from any other server over IMAP, step 5 of 5** (PR #162, work item #899, M8.5 slice I5):
- **What there is now.** An owner creates an import with `source: imap` and the account (host, port, user name, password or app password). The mail server checks the login at once, then imports the whole mailbox on the same engine as Microsoft 365: every folder and subfolder (the special ones by their special use or their usual names), each message as it is, read state, flag, answered, draft and received time. Go standard library only.
- **Safe.** TLS from the first byte only, the certificate checked against the host name, and no address that is not on the internet. Nothing changes at the source: folders are opened read only and messages fetched without marking them read. The password is sealed on the control plane while the import runs and dropped when it ends; mk-mail keeps it in memory for one run. It is in no answer, log line, audit entry or error.
- **Same dedupe and catch-up.** Running it again for the same account brings over only what is new (per folder, the highest UID read).
- **New internal call:** `POST /internal/v1/imports/imap/check` (mk-mail). The runner now runs without a Microsoft 365 app too. No schema change.
- **Not yet.** The page (I4); a real run against an outside IMAP server on the test host.
- **Tests.** Go: imports from our own IMAP server over TLS through the real engine (flags, dates, nested and non-ASCII folders, paging, a deleted message, nothing changed at the source, a repeat and a catch-up), a wrong password, bad certificates, clear text, localhost; a scripted server for other servers' ways; the parser with a fuzz target; the check call; the runner closing its source. PHP: create, validation field by field, every refusal, the sealed password through the queue and token calls to its end, the audit, MCP.

**Importing mail from Microsoft 365, step 3 of 5: the Microsoft Graph source** (this pull request, work item #897, M8.5 slice I3):
- **What there is now.** With an app registered in Microsoft Entra (`MK_MAIL_M365_CLIENT_ID`, `MK_MAIL_M365_TENANT` on mk-mail), creating an import gives the owner of the Microsoft 365 mailbox a code to enter at microsoft.com/devicelogin. Once they approve, mk-mail imports the whole mailbox over Microsoft Graph: every folder and subfolder, each message as it is (MIME), read state, flag, draft and received time. Go standard library only.
- **Catch-up.** Each folder is read by its delta query, so running the import again for the same account brings over only what is new.
- **Gentle with Microsoft.** At most 4 requests at once per mailbox; a 429 waits for its Retry-After; the access token is refreshed before it expires and when Graph refuses it.
- **It gives up when it should.** A run that keeps leaving messages behind, or a Microsoft that cannot be reached, is retried with a backoff (1 minute up to 1 hour) and fails the import after 8 tries, so a full folder no longer repeats for ever (from the I2 review). A sign-in Microsoft has revoked fails the import at once (`sign_in_revoked`).
- **Secrets.** The refresh token stays sealed on the control plane and dropped when the import ends; mk-mail gets it for each run over a new internal call and keeps it in memory only. No token, code, address, folder name or Microsoft error text is in any log line or error.
- **New internal calls:** `GET /internal/v1/mailbox-imports` and `POST /internal/v1/mailbox-imports/{id}/token` (control plane), `POST /internal/v1/imports/microsoft365/sign-in` and `.../poll` (mk-mail). No schema change.
- **Not yet.** The owner registers the Entra app (the steps come from Nexus), then a real run on a test mailbox on the test host. Then the page (I4).
- **Tests.** Go: a fake Microsoft identity platform and Graph behind the real engine and store: sign-in in every state, folders, a whole import, catch-up by delta (with a forgotten delta link and a deleted message), throttling, token expiry with a rotating refresh token, a revoked sign-in, a message deleted mid-run, a 64 MiB message, the 4-at-once limit, a link outside Graph; the runner's backoff and give-up; the new client calls. PHP: the queue and token calls in every state, the Go example against the contract, and the Microsoft 365 source's answers.

**Real life testing, prepared** (work item #998, for #665; documents and one script, no change in the mail server):
- **`docs/TEST-SERVER.md`** is the runbook for a fresh test server on the standard ports: the machine, the ports and the firewall, the DNS records, the compose variables for every listener, the certificate (ACME inside mk-mail through a path route of the host's nginx, certbot for nginx), the first start, the first operator, tenant, domain and mailbox. Walked through on paper against `docs/OPERATIONS.md` and `docker-compose.yml`; **not run on a server**.
- **`docs/TEST-SHEET.md`** has 16 tests with steps, what a pass looks like and what to read in the trace and the logs: mail to and from Gmail and Outlook.com, TLS on 25, a TLS checker, the spam score (9 of 10 to beat), DKIM/SPF/DMARC alignment, four real clients, CalDAV and CardDAV, an extension's device check, the web client, a shared mailbox with send as, retention and hold, import, backup and restore, a restart under load.
- **`bin/test-server-check`** (core PHP, no dependency) checks ports that must and must not answer, the greeting and TLS of each mail port, certificate chain, names and dates, TLS 1.1 refusal, open relay, the proxy routes, DNS (A, PTR, MX, SPF, DMARC) and, with an API key, every record the control plane lists for the domain against DNS, and one loopback message by submission and IMAP. Tried here against closed ports, a fake SMTP server and the real DNS of a public name; **its TLS, IMAP and loopback paths have not met a real mk-mail yet**.
- **Found while writing it:** (1) STARTTLS on port 25 comes only from the ACME certificate, so the ACME route is needed for the TLS tests; it is unproven. (2) The compose file publishes no port of `web`, so a host nginx reaches it by the container's address. (3) Import from a real IMAP account cannot be tested yet: the IMAP source (I5) and the page (I4) are not built. (4) Mail to other servers needs the tenant's SES connection out of the sandbox. No Dockerfile, compose or `.github` change.

**Importing mail from Microsoft 365, step 2 of 5: the import engine** (this pull request, work item #896, M8.5 slice I2):
- **What there is now.** A new Go package, `mailserver/internal/migrate`, brings a mailbox over from any source: it maps the folders, writes each message into its folder, keeps a ledger, and reports its progress to the control plane. Microsoft 365 (I3) and IMAP (I5) will be two sources on it.
- **Folders.** Inbox, Sent Items, Drafts, Deleted Items, Junk Email and Archive go into the mailbox's own folders for those roles, even if they have been renamed. Every other folder keeps its name and place, nested folders included. Names the store cannot take are cleaned up, and two that clash get " (2)".
- **Messages** keep their read state, flag, answered and draft state, and their received time. They are written straight into the store, **never through delivery**: no spam filter, rule or automatic reply sees them, and nothing is sent. Nothing is deleted, in the mailbox or at the source.
- **Stored once, resumes after a restart.** Every message that came over is recorded in a ledger in the mailbox, with each folder's position. A run that stops, or a server that restarts, goes on where it stopped, and an import run again for the same account adds nothing twice. A message the person deleted after the import does not come back.
- **A full mailbox pauses the import** (`quota_full`). Resume goes on from there.
- **Progress to the control plane.** A new internal call, `POST /internal/v1/mailbox-imports/{id}/progress`, stores the counts and the state (running, paused for the quota, finished, failed). Finished and failed drop the refresh token at once. A person's pause or cancel stops the engine at its next report. New audit event: `mailbox.import_finished`; the quota pause is `mailbox.import_paused` by the system.
- **Not usable yet.** Nothing in mk-mail starts the engine yet. That comes with the Microsoft 365 source (I3), together with the call that hands the engine its token. No schema change.
- **Tests.** Go: a fake source with the Exchange folders, nested folders and every flag; a restart in the middle of a folder with no duplicates; a crash between the store and the ledger; the quota pause and resume; a person's stop; errors that are retried and ones that are not; a damaged and a torn ledger; a listing that never ends; a mailbox with a "discard everything" rule and a vacation reply on, which gets all its mail and sends no reply; fuzz targets `FuzzMapFolders` and `FuzzLedger`. PHP: the progress call in every state, the audit, the token dropped, and the refusals.

**Send as: the answer after a revoke, worded right** (this pull request, from mkclient #979 on #943):
- A submission with a delegated Identity whose right was just taken away gets `invalidProperties` on `identityId`, the same answer as an id that never existed. That was already how it worked, and it is intended. Only the description was wrong ("identityId is one of the account's identities"). It now reads "identityId must be one of the account's identities."
- The send-as test now checks the exact answer after a revoke, and that the account's own identity with the revoked mailbox still as From gets `forbiddenFrom`. `mailserver/README.md` says which answer comes when. The `submission` struct in `jmapd/submission.go` is gofmt-aligned.
- Tests: `php bin/test --go` passed (1220). The full PHP suite result is given in the pull request.

**Importing mail from Microsoft 365, step 1 of 5: the model and the API** (this pull request, work item #470, M8.5 slice I1):
- **What there is now.** An import of mail belongs to a mailbox. Owners create one, see it and list them, and can pause, resume and cancel it, over the API (`/v1/tenants/{tenant}/mailboxes/{mailbox}/imports`) and over MCP (`mailbox_imports_*`). Creating one starts a sign-in: the owner of the Microsoft 365 mailbox gets a code to enter at Microsoft and approves read access there. Mailkern checks every 5 seconds whether they did.
- **Owners only.** Two new scopes, `mailbox_imports:read` and `mailbox_imports:write`, work like `notes:read`: only the tenant's owners hold them, and an API key holds them only when they are named.
- **The token is sealed.** The refresh token from the sign-in, and the sign-in's own handle, are stored encrypted and tied to their import. No API answer, log line or audit event shows them. They are dropped as soon as the import ends, is cancelled, or its mailbox is deleted.
- **Audit:** `mailbox.import_created`, `.import_signed_in`, `.import_paused`, `.import_resumed`, `.import_cancelled`, `.import_failed`.
- **Schema change (needs the owner's yes before it merges).** Migration `0041_mailbox_imports.sql` adds one new table, `mailbox_imports`. Its rollback is `database/rollbacks/0041_mailbox_imports.sql`. No existing table changes.
- **Not usable yet.** There is no Microsoft 365 connection yet, so creating an import answers 503 `source_unavailable`. The tests use a fake source. Next: the import engine in the mail server (I2), then the Graph source (I3), then the page (I4).
- **Tests.** PHP: who may do what (owners, named keys, members, viewers, other tenants), every state change, the sealed token (it opens only for its own import, is gone after cancel, and appears in no answer, audit event or summary), a declined, expired or tampered sign-in, a source that cannot be reached, the mailbox being deleted and erased, and the MCP tools. The tenant isolation sweep now covers another tenant's import. No Go change.
- **Also fixed: an address with a newline in it.** The full run caught a real bug through the alias fuzz test. A mailbox address or alias such as `"name\n@example.com"` was accepted, because the address checks ended in `$`, and in PHP `$` also matches before a final newline. Both checks (`MailDirectory::validLocalPart` and `validDomain`) now end in `\z`, and a fixed test covers it. Whitespace around the whole address is still trimmed as before.

**Security updates before release 3** (this pull request, for work item #970; question 1039, answered "Fix first"):
- **guzzle 8.6.2 to 8.6.4** (with guzzle/psr7 3.6.0 to 3.6.1, which it requires). This fixes GHSA-q8xj-qg45-4pvq (low severity).
- **Go 1.27.4 to 1.27.5** in `mailserver/go.mod` and the pinned toolchain image (`golang:1.27.5-alpine3.24`, by digest). This fixes the Go standard library advisories govulncheck reported against go1.27.4: GO-2026-7037, -7038, -7049, -7051 and -7052.
- Tests: `php bin/test --go` passed (1220), and so did `php bin/test --go-image` (15), both on the new image. The full PHP suite result is given in the pull request.
- No other change: `THIRD-PARTY-LICENSES.md` is regenerated, and the container rule test and `mailserver/README.md` name the new image.
- **Next:** release 3 (#970) runs again on the tree with this merged.

**Retention policies and litigation hold** (this pull request, work item #468, M8.3):
- **Retention for mailboxes.** Three new settings in a tenant's retention: empty Trash after `mail_trash_days` and Junk after `mail_junk_days` (30 days by default, counted from when a message was put there), and delete any mail older than `mail_days` (not set by default: mail outside Trash and Junk is kept for good). A child tenant inherits its parent's. The mail server applies them every hour, at most 5,000 messages a mailbox a run.
- **Litigation hold** on a mailbox, a shared mailbox or every mailbox of a tenant (`litigation_hold`: on, with a reason). While it is on, the mail server keeps every message the mailbox loses, deleted by a person over any protocol or by retention, in a hold area no mail program sees; it is in backups and not in the quota. If a message cannot be kept, it is not removed. While the mail server cannot read a tenant's policy it treats every mailbox as on hold. A hold lifted keeps what it kept for 24 hours more. A mailbox, shared mailbox or tenant on hold cannot be erased. Audit events `mailbox.hold_placed`, `.hold_updated`, `.hold_removed`, the same for `shared_mailbox.` and `tenant.mail_hold_`. On the API, MCP and the edit pages; no new scope.
- **Schema change (the owner's yes of 2026-12-12, question #1036).** Migration `0040_litigation_hold.sql`: `mailboxes.hold_at`, `hold_reason`, `hold_by_label` and `tenants.mail_hold_at`, `mail_hold_reason`, `mail_hold_by_label`, all empty for existing rows. Rollback in `database/rollbacks/0040_litigation_hold.sql`. The retention days are keys of the existing `tenants.retention`.
- **mk-mail.** New package `internal/retention` and `GET /internal/v1/stores/{store tenant}/retention`; the store's hold area (`internal/store/hold.go`), and an `added` time on each index record. No Dockerfile or compose change.
- **Not yet:** eDiscovery (search and export across a tenant, the next slice); calendars, contacts and notes under hold.
- **Tests.** Go: the hold area (expunge, folder delete, kept once, no hard links, refused when nothing can be kept, release, backup and restore), the sweep, stale and unknown policies, the 24-hour release, the answer's decoding; fuzz target `FuzzDecodeRetention`. PHP: the internal answer and its isolation, the holds over HTTP and MCP with audit events and refused erasures, the forms, the retention keys.

**Send as and on behalf of a shared mailbox** (work item #943, M8.2d):
- **Who may.** A shared mailbox's members, and anyone a mailbox gives "p" (Post) on its Inbox, may send as that mailbox or on its behalf. Never across tenants, only the mailbox's own address, checked again for every message, so a member taken off or a right taken away counts at once.
- **Everywhere the same.** SMTP submission, JMAP and an extension's sending take the shared address as From (send as), or as From with the sender as Sender (on behalf of), with the shared address as the envelope sender. Anyone without the right gets the same answer as for an address they do not own. JMAP lists the mailboxes the account may send as among its identities.
- **What happens to the message.** The control plane sends it from the shared mailbox's address, so its domain's key signs it, with the sender's send limits (new optional header `Mailkern-Sent-As` on the internal outbound call). A copy goes into the shared mailbox's Sent folder. The trace says "send as" or "on behalf of", and the mail server's log names who sent as whom.
- **Changed for everyone:** SMTP submission now checks a mailbox's From and Sender at the end of DATA, as JMAP already did: a From the mailbox does not own is refused with `553 5.7.1`. A message without From still passes.
- **Tests.** Go: the rule and the header reading, the right (member, "p" on the Inbox and elsewhere, revoked, another tenant), SMTP and the submission path as and on behalf of with every refusal, the Sent copy, trace and log, JMAP identities and submissions with a revoke and another tenant, an extension, the outbound header, mk-mail's delegation; new fuzz target `FuzzSenders`. PHP: the outbound call with `Mailkern-Sent-As`, another tenant's and a deleted mailbox. No Dockerfile or compose change.

**JMAP shared accounts** (work item #942, M8.2c):
- **Another mailbox's mail over JMAP.** A shared mailbox the account is a member of, and a mailbox that shares a folder with it, are accounts of its JMAP session, so the webmail can show them. Every Mailbox, Email and Thread method, Email/copy, Blob/copy, upload and download take their accountId and see only the folders the account may read, with the same rights as IMAP, read again at every call; every write checks its right. What the account may not know of answers as what does not exist. A folder made in another mailbox gets its parent's grants (JMAP and IMAP), so its maker sees it.
- **States and push per account.** A shared account's states move only with the folders it sees (new per-folder change counters in the store), and a change of its rights makes the old states unknown, so the client fetches again. The event source and push subscriptions send the shared accounts' changes.
- **Sending.** From a folder with "p", as the account's own address. Sending as the shared mailbox's address is not offered yet.
- **Tests.** Go: the session, shown and hidden folders, every write and its right, states and changes, a right revoked mid-session and within one request, another tenant's mailbox answering as none, a member sending and copying, push; the store's views; `Inherit`, `Viewers`; IMAP CREATE inheriting. Fuzz targets `FuzzSharedAccountCalls` and `FuzzSharedState`. No compose or Dockerfile change.

**Sharing with the control plane's mailboxes** (work item #941, M8.2b):
- **Shared mailboxes as a resource.** `shared_mailboxes.*` on `/v1/tenants/{tenant}/shared-mailboxes`: list, create, get, update (quota, the whole list of members), add and remove one member, delete, restore, erase; an MCP tool for each, audit events `shared_mailbox.*`, and a *Shared mailboxes* page in the tenant's section. A shared mailbox receives mail and never logs in; its members are the tenant's own mailboxes that log in, at most 1,000. It is not one of the `mailboxes.*` resource's, and a mailbox erased names its memberships in the preview.
- **Schema change (needs the owner's yes before it merges).** Migration `0039_shared_mailboxes.sql`: `mailboxes.kind` (`user` or `shared`, every existing row `user`) and the table `mailbox_members`. Rollback in `database/rollbacks/0039_shared_mailboxes.sql`.
- **mk-mail.** `controlplane.PrincipalDirectory` is `internal/acl`'s directory with the control plane, from the new `GET /internal/v1/stores/{store tenant}/principals` (`openapi/internal.yaml`), kept 60 s, so a change of members or a deleted mailbox counts within a minute; a list seen in the last hour holds while the control plane is down. `internal/acl` reads a mailbox's grants at the first question about it and looks the tenant through every 30 s, so a mailbox added or restored while mk-mail runs is found and its grants are never written over. No compose or Dockerfile change.
- **Tests.** Go: the principals' decoding, cache, staleness and size, `internal/acl` over the control plane (a member taken off and a shared mailbox deleted lose access after the cache time), a mailbox that appears late keeps its grants; fuzz target `FuzzDecodePrincipals`. PHP: the resource over HTTP and MCP with every status, the scopes, the internal answer and its isolation, the page, and the tenant isolation sweep.

**Shared mailboxes and delegation over IMAP ACL and JMAP sharing** (work item #467, M8.2):
- **Shared mailboxes.** A mailbox file entry with `"shared": true` and its `members` receives mail like any mailbox, never logs in, and each member reaches its folders over IMAP under `Shared Folders/<address>/` with every right but changing the rights.
- **Delegation.** A mailbox shares a folder with another mailbox of its tenant over IMAP (`SETACL INBOX two@example.com lr`, RFC 4314) or JMAP (`Mailbox/set` of `shareWith`, RFC 9670); the other mailbox finds it under `Other Users/<address>/`. Each command checks its right (read, seen, flags, delete, insert, create, rename, expunge, administer) at once, so a right taken away counts at the next command. Never across tenants, never to `anyone`.
- **Where it is kept.** The owner's `settings/acl.json` in the mail store, so backup and restore carry it. No database change. On only with the mailbox file; with the control plane nothing changes yet.
- **JMAP.** The principals capability (`Principal/get`, `/query`, `/changes`, `/queryChanges`) lists the tenant's mailboxes; `Mailbox` has `shareWith` and `myRights.mayShare`.
- **Not yet:** reading another account's mail over JMAP, sending as or on behalf of a shared mailbox, sharing with the control plane's mailboxes. Listed in `docs/MAILSERVER.md`, "M8.2 status".
- **Tests.** The rights and their store, the mailbox file's shared entries, every IMAP right check, a shared mailbox worked end to end over IMAP, JMAP principals and `shareWith`; fuzz targets `FuzzParseDocument`, `FuzzParseRights` and `FuzzLocate`.

**The device sync extension** (work item #783): its notes moved with the extension (#1491).

**The device sync extension** (work item #782): its notes moved with the extension (#1491).

**The device sync extension** (work item #779): its notes moved with the extension (#1491).

**Vacation response over JMAP** (this pull request, work item #836, #794 parts 3 and 4, for the webmail's "Automatic replies"):
- **What a client can do now.** `VacationResponse/get` and `/set` (RFC 8621, `urn:ietf:params:jmap:vacationresponse`): on or off, from and to dates, a subject, and a text and an HTML body. The contract, with who gets a reply and the errors, is the new "vacation response" section of `docs/JMAP-RULES.md`, which also lists everything the webmail can now build for rules, automatic replies and signatures.
- **Who gets a reply.** The sender of mail the mailbox keeps, once per 7 days while the response is unchanged. Never: Junk or quarantined mail, a discarded or forwarded copy, an envelope sender without a login here or an SPF pass for MAIL FROM (a DMARC pass alone does not count; no backscatter to forged addresses), the null sender, no-reply and system addresses, lists, bulk and automatic mail, reports, or mail that does not name the address in To or Cc.
- **How it is sent.** As mail the mailbox sends, down the same submission path as JMAP's EmailSubmission: local mailboxes through the spool, other domains through the control plane's sending path with the mailbox's send limits, pause, suppressions and the tenant's sending connection. Without the control plane, a reply to another domain is refused. No new outside send is switched on. A reply is recorded before it is sent, so a crash never makes it go twice.
- **Where it is kept.** The mailbox's `settings/vacation.json` and `settings/vacation-replies.json` in the mail store, so backup and restore carry them. No database change. Each change is logged without the text; each reply or reason for none is logged without an address.

## Status, 2026-12-10

**The device sync extension** (work item #809): its notes moved with the extension (#1491).

**Mail rules at delivery over JMAP for Sieve** (this pull request, work item #835, #794 part 2 of 4, for the webmail's rules):
- **What a client can do now.** Read and write the account's Sieve scripts with JMAP for Sieve (RFC 9661, `urn:ietf:params:jmap:sieve`): `SieveScript/get`, `/changes`, `/query`, `/queryChanges`, `/set` with activation, and `/validate`. The content goes up through the upload endpoint. A script with a mistake gets `invalidSieve` with its line and reason. The contract, with the Sieve for each condition and action of an Outlook-style rules list, is in `docs/JMAP-RULES.md`.
- **What the server does.** The active script runs on each message headed for the Inbox, before it is filed. Conditions: From, To/Cc, Subject, any header, body words, has an attachment, size over or under. Actions: file into a folder (also by its JMAP id, and made if asked), mark read, flag or keyword, delete (discard), forward a copy, stop. Junk and quarantined mail do not run rules.
- **Forwarding only inside the organisation.** A redirect to an address that is not a mailbox of the same tenant is refused when the script is saved, and not done at delivery. No outside send is switched on.
- **Never a lost message.** A failing or broken script, a missing folder or a redirect that cannot be done files the message in the Inbox and logs why. Limits: 64 KiB per script, 2000 commands, 4 redirects, one second and a bounded amount of work per message, 16 scripts per account.
- **Where they are kept.** In the mailbox's `settings/sieve.json` in the mail store, so backup and restore carry them. No database change. Each change is logged without the script's text.
- **Not yet:** the vacation response (#836).

**Signatures on identities** (this pull request, work item #794 part 1 of 4, for the webmail's settings):
- **What a client can do now.** `Identity/set` changes an identity's `name`, `textSignature` and `htmlSignature`. The identities are still the mailbox's address and its aliases; their address, `replyTo` and `bcc` stay what the control plane says. `Identity/get` returns the values, and the state and push follow them.
- **Where they are kept.** In the mailbox's new `settings/identities.json` in the mail store, so `mk-admin backup` and restore carry them. No database change.
- **Limits.** Name 256 bytes. Text signature 16 KiB. HTML signature 64 KiB, with active content refused (scripts, frames, forms, event handlers, `javascript:` URLs, also when encoded). The webmail still renders the signature through its own sanitiser.
- **Audit.** Each update is logged as `jmap identity updated`, with the property names and never the text.
- **Not yet (#794):** rules at delivery over JMAP for Sieve, the vacation response, and `docs/JMAP-RULES.md`.

**The device sync extension** (work item #778): its notes moved with the extension (#1491).

**Client checks for calendars and contacts** (this pull request, work item #465, M7.10):
- **What it checks.** Seven tests in `mailserver/cmd/mk-mail/davclients_test.go` replay what the common programs send, against the daemon behind a proxy that routes one host name as production does. The programs: the calendar and contacts apps of macOS and iOS, Thunderbird's calendar and address book, DAVx5's calendars and contacts, and GNOME Evolution. Each test covers discovery, sync and writes. Sync is by CTag, then ETags, then a multiget, because we have no sync-collection. Writes use `If-None-Match` and `If-Match`. The objects are written the way each program writes them: Apple's `ACTION:NONE` alarm, structured location, `item1.X-ABLabel`, inline photo, birthday without a year and `X-ADDRESSBOOKSERVER-KIND` group; Thunderbird's `X-MOZ-*` and tasks; DAVx5's all-day events, task calendar, `KIND:group` and `BDAY:--0512`; Evolution's `/freeassociation.sourceforge.net/` time zones.
- **Result.** All seven pass against the server as it is. No server change was needed. The bodies were written for these tests, not captured from devices.
- **Manual checks.** Section 8 of `docs/MAILSERVER.md` now has M7 rows for real devices. They follow the device test sheet in the vault (*Mailkern - native client set-up - device test sheet*). None has been run yet.
- **Known limits a device may show:** no sync-collection (RFC 6578), so clients poll by CTag. A card is served in the vCard version it was stored in, so an iPhone gets a 4.0 card that Thunderbird or DAVx5 wrote.

**Serving the web client** (this pull request, work item #688, server prerequisite P2 of the client plan):
- **What runs now.** A `webmail` service in `docker-compose.yml`: nginx (the official `nginx:1.30-alpine`, pinned by digest, the one new image) serves the client's static files on plain HTTP port 8080. The proxy sends the mail host's `/jmap/` and `/.well-known/jmap` to mk-mail and everything else to `webmail`, so the client and JMAP share one origin and the #687 cookie works with no CORS. It runs read-only, as uid 101, with no capabilities. It has a health check and is published on `127.0.0.1` only (`WEBMAIL_PUBLISH`, a random port by default). The file sets no route, so a deploy alone exposes nothing.
- **Which files.** Until the client repository has a release, a placeholder page: it signs a mailbox in and shows its JMAP session, and says whether the route is one origin. `WEBMAIL_RELEASE_URL` plus `WEBMAIL_RELEASE_SHA256` (both empty by default), or a `webmail-<sha>.tgz` in `webmail/release/`, builds a release in. The build refuses a tarball with links, absolute or `..` paths, or an inline script.
- **Headers and caching.** A strict CSP: `script-src 'self'` with no inline script and no eval, `connect-src 'self'`, and `frame-ancestors 'none'`. Inline styles and `https:` images are allowed because message bodies sit in a sandboxed `srcdoc` frame that inherits the policy. There are also nosniff, `no-referrer`, DENY, COOP, CORP, a Permissions-Policy and HSTS. Hashed `assets/` files are cached for a year. The entry page and everything else is revalidated. A missing asset is a 404 that is not cached.
- **Runbook and checks.** `docs/OPERATIONS.md`, "Serve the web client", has the nginx block, the settings, the bundle contract and the undo. `php bin/webmail-check <url>` checks a deployment from outside. `compose.local.yml` has a local mail host (`mail-host-live`). `tests/Browser/webmail-proof.mjs` passed 38 checks in headless Chrome against it. Its screenshots are in `docs/screenshots/2026-12-10-webmail-route/`.
- **Not yet:** Coolify path routing on one host is not proven (nginx on the host is), and the client's own `docs/SERVING.md` does not exist yet. The bundle contract is written from this side, to Vite's default layout.

**Mailbox sign-in for the web client** (this pull request, work item #687, server prerequisite P1 of the client plan):
- **What a person can do now.** A mailbox owner opens `https://<mail host>/jmap/account`, signs in with the mailbox's address and its own password, changes the password, and lists, makes and revokes app passwords. A web page on the mail host signs in at `POST /jmap/auth/login` and then uses JMAP (API, upload, download, event source) with an HttpOnly session cookie instead of HTTP Basic. HTTP Basic stays for apps.
- **The design: a session cookie on the JMAP host,** not a bearer token. The event source and download links cannot send a header, and an HttpOnly cookie cannot be read by script. Sessions live in the control plane (migration `0037_mailbox_web_sessions`, only a SHA-256 of each token), so a password change ends them in the same transaction.
- **Security.** Only the mailbox's own password signs in, never an app password. The token is new at every sign-in, so a session cannot be fixed in advance. Writes need a CSRF header and the same origin, on a SameSite=Strict cookie. The sign-in uses HTTP Basic's failure counts and waits (429 past the limit). Sessions end after 12 hours idle, 14 days at most, at sign-out, or on a password change. No password or token is logged. The full review is in `docs/MAILSERVER.md`, M4, "browser sign-in".
- **No proxy change:** all of it sits under `/jmap/`. No compose, Dockerfile or `.env.example` change.
- **Not yet:** a second factor and OAuth (out of scope), a list of one's own sessions, and serving the web client (#688, next).

**Profile picture** (this pull request, work item #737, slice 2 of the admin UI redesign):
- **Upload.** The profile page has a picture card with a preview of the chosen file, *Save picture* and *Remove picture*. PNG, JPEG and WebP up to 2 MB are taken. The type is read from the bytes. GD decodes the file, and Mailkern stores only its own 256 by 256 WebP of the centre square, with no metadata. A photo's EXIF orientation is applied to the pixels first. A file that does not decode is refused.
- **Where it shows.** The picture shows in the header, the account menu and on the profile page. People without one still see their initials. During a view-as the operator sees the user's picture but cannot change it.
- **Served** at `/profile/picture/<version>`, only to the signed-in person, with `Cache-Control: private, max-age=31536000, immutable`. The version is random per upload. The API has `GET`, `PUT` and `DELETE /v1/me/picture` and `GET /v1/me/picture/image`. None of them is an MCP tool.
- **Deleted** with the person (foreign key) and in a tenant erase for the people it leaves without any tenant. Both previews list it.
- **Migration** `0036_user_avatars` (one new table). The undo is `database/rollbacks/0036_user_avatars.sql`, run by hand. The image gains PHP's gd with libpng, libjpeg-turbo and libwebp (the owner's yes to question 798).

**Notes on the admin mailbox page** (this pull request, work item #741):
- **Who may read them.** A new scope, `notes:read`, works like `contacts:read`: the tenant's owners only, and an API key only when it is named. The owner approved it in question 789.
- **Where.** The mailbox's page links to *Notes* next to Calendar and Contacts. The API has `GET …/mailboxes/{mailbox}/notes` and `…/notes/{note}`, and MCP has `notes_list` and `notes_get`. Notes are read only and shown as plain text, never as HTML.
- **mk-mail.** New internal calls `/internal/v1/notes/list` and `/get` read the same Notes folders as JMAP's Note type. They work without the JMAP or CalDAV listeners.

**Notes as a first-class store** (this pull request, work item #730):
- **One store.** Notes are the messages in Apple's IMAP notes format in `Notes` and the folders below it. The iPhone's Notes app reads them over IMAP and JMAP clients over the new notes capability. They are also plain Emails in the Notes mailbox. An extension (#729) is to use the same messages.
- **JMAP.** No JMAP notes standard exists (checked against IANA and the IETF drafts). The notes are therefore Mailkern's capability `https://mailkern.com/jmap/notes`, a URL because RFC 8620 requires one for a vendor extension. It has `Note/get`, `/changes`, `/query`, `/queryChanges`, `/set` and push. The specification is in `docs/JMAP-NOTES.md`.
- **Edits keep the id.** An edit made in the Notes app or through JMAP keeps the note's id. A note written through JMAP is byte for byte the message the Notes app writes, and IMAP serves it unchanged.
- **Not yet:**
  - Writing attachments.
  - Notes on the admin mailbox page, which needs a read scope (put to the owner). Done in #741, above.
  - An extension's notes.
  - A device check.

## Status, 2026-12-09

**Admin UI redesign, slice 1 of 5: the shell** (this pull request, work item #719):
- **"/" leads to a dashboard.** Operators land on the platform dashboard and members on their first tenant's dashboard (`/tenants/<id>`), not on API keys. A tenant's name opens its dashboard everywhere. For now the dashboards show today's sending against the limit and a tile per section; their figures are slices 3 and 4.
- **The sidebar holds all navigation.** It has the platform's pages for an operator, then the tenant switcher (a member's tenants; an operator's last five opened tenants and a search), then the current tenant's sections under its name. The tab bar across the tenant pages is gone. The header names the current tenant.
- **One account menu under the name, with a picture.** For now the picture is the person's initials on a coloured disc; the upload is slice 2. The menu holds Your profile, Sessions, the theme and Sign out, or "Return to my account" during a view-as. It is a menu button with `aria-expanded`, arrow keys, Escape and focus back to the button, built on the row menus' code.
- **The phone menu (QA report 18):** Escape, the × button and the backdrop close the sheet. The Menu button's `aria-expanded` follows, and the focus goes back to it.
- **Still to come:** slice 2 (the profile picture, with its migration), slice 3 (the tenant dashboard), slice 4 (the platform dashboard) and slice 5 (the visual pass, including a sidebar that remembers being collapsed).

**Native client set-up: no URLs to type** (this pull request, work item #728, which replaces #466):
- **A set-up page per mailbox.** It is linked from the mailbox as "Set up on a phone or computer". It has a one-time link and a QR code for the Apple profile, which holds mail, notes, calendars and contacts. It also has the manual values, each with a copy button.
- **How the profile link works.** The link creates nothing until it is opened. Opening it creates an app password named for that one device, "iPhone, set up 2026-12-09", which can be revoked like any other. The link works once and expires after 10 minutes. Access is checked again when it is opened.
- **Signing.** mk-mail signs the profile with its own TLS certificate, so nothing had to be bought. Without a certificate the profile is served unsigned.
- **DNS discovery (RFC 6764).** The domain page and "Check now" now include the optional CalDAV and CardDAV SRV and TXT records.
- **Discovery answers.** Autoconfig gains the calendar and contacts entries, though Thunderbird ignores them and uses the DNS records instead. Autodiscover now also answers JSON.
- **IMAP Notes in Apple's format** is proven against our IMAP server and not yet on a device.
- **Checking it.** `bin/client-discovery` walks every client's discovery from outside. A device test sheet for the owner is in the vault.
- **Database.** Migration 0035 widens the record purposes.

**Admin UI fixes from the browser QA, item A** (this pull request, work item #707, QA reports 1 to 5):
- **Every form acts once.** Each POST form carries a one-time token; the first POST spends it for the session (in Redis, a day). A repeat (a double click, a second submit, Back and submit) does nothing again: it goes where the first went with "This form was sent already, so it was not sent again.", or gets that sentence in place (a modal, a page that showed a one-time secret). A form with errors leaves its token usable. The browser also marks the form busy and disables its buttons on the first submit. HTML pages were `no-store` already; the send-message form also asks the browser not to restore its fields.
- **Dialogs fit the window.** A dialog is never taller than the window less 2 rem; longer content scrolls inside it, so the title, the confirm field and both buttons stay reachable by mouse and keyboard (all dialogs share the one panel style).
- **One password rule** for people and mailboxes (`Users\PasswordRule`): 12 characters, and not the address or its part before the @, the name (also typed more than once), the tenant's name, one character or a short pattern repeated, or a plain sequence (alphabet, digits, keyboard rows, either way). A hint beside the field says the same while typing; the server decides. On the profile the new password must differ from the current one, and "Current password" is `autocomplete="current-password"`.
- **The SMTP page** shows the server name, SMTP 465 and 587, IMAP 993, POP3 995, CalDAV and CardDAV, each with a copy button and the user name rule, from the same settings that start and publish mk-mail's listeners (`docs/OPERATIONS.md`, "The SMTP page"). A way in that is off or not published says so. `docker-compose.yml` passes those settings to the app containers too (read only), so this pull request waits for the owner's yes.
- **The last-owner rule** is one class (`Memberships\LastOwnerRule`): removing the membership, changing its role and now also deleting the owner's account are refused with the same sentence, under a lock on the tenant's row taken first, so two owners removing each other at once leave one.

**JMAP for contacts** (this pull request, work item #463, M7.8, RFC 9610): a JMAP client reads and changes the same address books as a CardDAV client. It has `AddressBook/get`, `/changes` and `/set`, and `ContactCard/get`, `/changes`, `/query` and `/set` with patches. Each card stays a vCard on disk and is converted to JSContact by RFC 9555 in a new package, `internal/jscontact`; what does not map is kept, so nothing is lost. A change made over CardDAV shows in JMAP's `/changes` and in push, and the other way round. Cards have stable ids, also across a move between address books. It needs the CalDAV listener on, like CardDAV. Tried: package tests, an end-to-end test against the daemon (CardDAV in, JMAP out and back; another mailbox sees nothing), and three fuzz targets, each run for 60 s without a finding. Not built: photos as blobs, `/queryChanges` (the client queries again), sharing, and `ContactCard/copy`. No real JMAP contacts client has been tried.

**STARTTLS on port 25 with the certificate files** (this pull request, work item #682): the temporary server answered EHLO on 25 without `STARTTLS`, so other mail servers delivered in clear text, although 993 and 465 served the certificate. Cause: port 25 only took the ACME client's certificate; `MK_MAIL_TLS_CERT_FILE`/`MK_MAIL_TLS_KEY_FILE` and the PEM text (#663) went to IMAP, POP3 and submission only. Now port 25 offers `STARTTLS` with them too (offered, never required), a certificate setting that cannot be used stops the daemon, and the start line has `smtp_starttls`. Tried: Go tests start the daemon with the files and with the PEM text, check `STARTTLS` in the EHLO on 25, deliver a message over STARTTLS into the mailbox (`with ESMTPS` in our `Received`), and a clear-text delivery still works.

**A mail client sets itself up from the address: autoconfig and Autodiscover** (this pull request, work item #515, slice 2 of 5). The control plane now answers Thunderbird's autoconfig (and that of Thunderbird for Android, FairEmail, Evolution and the others that read the format) at all of its URLs, and Outlook's Autodiscover with IMAP and SMTP. Only for a domain the mail server serves, and with one answer per domain, so nobody can use it to test which mailboxes exist. No answer carries a password. The servers come from one value, the clients' host and its ports, which the domain's SRV records use too, so the three cannot disagree. In the local demo, Thunderbird given only `demo1@example.com` and the password finds the servers with no manual fields (docs/DEMO.md); the self-signed certificate is the one step left until ACME (#422). The contract for Mailkern's own client is written (`openapi/client-discovery.yaml`), not built. Still to come: the Apple profile with a QR code, and the autoconfig and Autodiscover names on the domain page. In production nothing answers until the owner routes `autoconfig.` and `autodiscover.` names to the app, with their certificates.

**No Mailkern DKIM signature on the SES path** (work item #670): Gmail's original of the owner's third test showed SPF, DKIM and DMARC passing, but our own signature (`s=mailkern-…`) as `dkim=fail`, because SES rewrites `Message-ID` and `Date` after we sign; SES's Easy DKIM signature is the aligned one that passes. The outbound path in `mk-mail` no longer signs, and the control plane removes every `mailkern-*` signature just before SES while keeping any other (a customer's own). The keys, their DNS records, rotation and the key screens stay for direct delivery later. The mail domain page now says SES signs with Easy DKIM and calls the Mailkern keys "ready", not "signing". Showing the Easy DKIM state on the mail domain page itself is proposed as its own slice.

**Plan: Mailkern takes over the standard mail ports from another mail server on the same host** (this pull request, work item #542, research). This is a report, not code. The full plan for the owner's host is in the owner's notes. `docs/OPERATIONS.md` gains the generic runbook, "Take over the standard ports from another mail server on the same host". It lists what Mailkern does not do yet that such a server may: forwarding to outside addresses and lists, catch-alls with the original recipient, STARTTLS on 25 from certificate files, the client address on submission's failed-login log line, and an IMAP import. It also gives the stages: beside the old server on temporary ports, proven there, one switch in a window, and a 30-day rollback. Those gaps are the next slices before any switch. Nothing was deployed, and no code, migration, `.env.example`, compose, Dockerfile or `.github` changed.

**One DKIM signature on the way to SES** (work item #664): SES refuses a message with two `DKIM-Signature` fields, which the first live send from the mail server showed ("Duplicate header 'DKIM-Signature'"). The outbound path now signs with the domain's RSA key only, and the control plane keeps at most one signature, the RSA one, just before SES. Both key pairs and their DNS records stay; dual signing (RFC 8463) stays for any future direct delivery.

## Status, 2026-12-08

**The mail server in the compose file** (this pull request, work item #646): `docker-compose.yml` now has the `mk-mail` service, hardened, with its store on a named volume. It **publishes no port**, and with none of its new settings it runs idle (only its internal port, no mail listener). So production behaves as before. The web container serves the mail server's internal API on 8081, on the compose network only, and only when the service token is set. `docs/OPERATIONS.md`, "Run the mail server where the standard ports are taken", is the runbook for a host whose ports 25, 465, 587 and 993 are taken. It covers the settings, the `ports:` lines (2525, 1587, 1465, 1993) the deployment's own compose adds, the certificate, a mail app's setup, and what does not work. ACME through Coolify's proxy is not proven; the runbook recommends certificate files and says how to test the proxy route. The go-live on the standard ports (#369) stays blocked.

**Connect your DNS** (this pull request, work item #602, the owner's priority): **a mail domain's records can be added at the DNS provider without an API key, as Microsoft 365 does.** The domain page has a *Connect your DNS* button. It sends the user to their DNS provider's own page (Cloudflare and others that support Domain Connect). There they sign in, see every record and confirm. The provider adds the records and sends them back, and Mailkern checks.
- **No credential anywhere:** Mailkern holds no API key or password for anyone's DNS. The link is signed with Mailkern's own key, so nobody else can send a customer a link in Mailkern's name.
- **Only what is missing** is asked for: MX, SPF (merged into an existing SPF record, never a second one), the two DKIM keys, DMARC (only when the domain has none; a wrong one is left to fix by hand) and the mail app records. If the domain receives mail elsewhere today, its MX records change only when the user confirms at the provider.
- **When the provider cannot do it**, the page says why (no Domain Connect, the template not enabled there yet, not reachable), and the records stay to copy by hand as before.
- **The same link through the API and MCP** (`mail_domains.dns_connect`, `mail_domains_dns_connect`).
- **Off until the owner acts:** it needs the signing key as a secret, its public key published in DNS, the template merged into the public Domain Connect repository, and Cloudflare enabling it after an email. Both the pull request text and the email are prepared (`docs/domain-connect/`), and the full list is in `docs/DOMAIN-CONNECT.md`. That document also says what the sources confirm and what could not be confirmed.
- **Tried:** PHP tests with a fake DNS provider and fake DNS:
  - the template writes exactly the records the domain page lists;
  - the link's parameters, escaping and signature, checked as a provider checks it;
  - discovery at the zone and below it, and every reason the provider cannot do it, including a record pointing at a private address;
  - only the missing groups, the fallback, the way back (cancelled and applied), scopes, MCP and the page;
  - the key script.
- **Not yet:** no real provider has been asked and no real zone changed. The template linter and the Domain Connect editor were not run; both are steps before the public pull request.
- No migration. Two new settings in `.env.example` (`DOMAIN_CONNECT_PRIVATE_KEY`, `DOMAIN_CONNECT_KEY_ID`), so this pull request waits for the owner's yes. Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

**The mail server, M5 slice 7** (PR #88, merged into `develop` as `d9e0dc8`, work item #450): **the domain page shows the records that let mail apps set themselves up.** A mail app that knows these records finds the server from the email address alone, so a user does not have to type in a server name and ports.
- **Three records per domain**, for sending, IMAP and POP3, each pointing at the mail server's shared client host on its encrypted port (465, 993, 995). Copy buttons and "Check now" work as for the other records.
- **Optional**: mail works without them, so a domain without them still counts as complete. The page marks them and explains how to enter them at a DNS host. A record that points elsewhere or says the service is not offered is shown with what to fix.
- **Only once the host name is set**: a new setting, `MAILSERVER_CLIENT_HOST`, names the host mail apps connect to. Until the owner sets it, the page shows no such records.
- **Autoconfig and Autodiscover** (how Thunderbird and Outlook look a server up) come with M8, from the mail server's own address, so customers will not need a record for them. The owner chose this (question 596).
- **Tried:** PHP tests of judging what DNS shows (with random answers too), of the records through the API with and without the setting, of the domain staying complete without them, and of the page.
- **Not yet:** the tests use a stand-in for DNS, and no customer domain has these records yet. No browser proof was run (the PHP page test covers the table).
- One migration (`0031`) and one new setting in `.env.example`, both approved in question 596; the `.env.example` change means this pull request waits for the owner's yes. Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

**The mail server, M5 slice 6** (PR #87, merged into `develop` as `6525525`, work item #449): **customers can send DMARC reports on the mail they receive.** A domain's DMARC record can ask receiving servers for a daily summary of who sent mail in its name; big mail providers send these, and now a Mailkern customer can too.
- **Off until a customer turns it on**, on the *Spam* tab or through the API or MCP, because it sends mail to other companies in the customer's name. Mailkern has no mail of its own, so the reports go through the customer's own Amazon SES, from `dmarc-reports@` its oldest verified sending domain, counted in its usage like any message (question 591, answered by Nexus under the overnight delegation).
- **What goes out:** once a day, for each domain that asks for reports, one compressed report in the standard format: the sending servers' addresses, how many messages each sent, whether SPF and DKIM passed, and what was done with them. Never a recipient, a subject or a message.
- **Where it goes:** to the report addresses in the domain's DMARC record, at most two. An address at another company only when that company publishes that it accepts them, and never a report larger than an address says it takes.
- **Each day once:** the *Spam* tab and the API list every report with what happened, including why one was not sent (no report address, no address that accepts it, the customer's own sending not set up, DNS not answering for more than a day).
- **Left out, with reasons:** MTA-STS, as the owner decided on 2026-12-07, and TLS-RPT with it: without MTA-STS a sending server has no TLS policy of ours to report on, so the reports would say almost nothing.
- **Tried:** PHP tests from received mail to a sent report (decompressed and checked), sending each day once, every reason not to send, DNS that does not answer, the switch and the list over the API, MCP and the page, and another customer's reports out of reach; fuzzing of the report addresses and of the report's data; Go tests that the mail server records the domain's policy for the report and never its report addresses.
- **Not yet:** no report has reached a real receiver.
- One migration (`0030`), approved. `.env.example`, Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

## Status, 2026-12-07

**The mail server, M5 slice 5** (PR #86, merged into `develop` as `868fdbe`, work item #448): **the spam policy and the allow and block lists have a screen.** Until now a customer could only set them through the API or MCP.
- **The Spam tab** (after *Mail traces*) shows the policy as plain bands: below which score a message goes to the Inbox, from which it goes to Junk, is held in quarantine, or is refused. An owner types the three scores (a comma works as the decimal point), ticks *Off* for an outcome it does not want, or goes back to the defaults (5, 10, 15) with one button. A change someone else made meanwhile is never overwritten: the page says so and shows the policy as it is now.
- **The lists, on the same tab:** every rule with its sender, Allow or Block, and whether it is for the whole tenant or one mailbox (linked, and marked when that mailbox is deleted), with who added it and when. An owner adds a rule in one line and deletes one from its row menu, through a dialog that says what changes. A filter shows the tenant's own rules or one mailbox's, and each mailbox's page links to its rules. The count against the limit of 200 is shown.
- **Who:** owners and operators change them; members and viewers see the same page without the forms. Another customer's people get "not found".
- **Mistakes are explained on the form**, keeping what was typed: a score out of range, scores in the wrong order, a sender that is not an address or a domain, a sender that already has a rule.
- **Tried:** PHP tests of the bands, of setting the policy (off, a decimal comma, the defaults, every refusal, a stale page), of adding, filtering and deleting rules (every refusal, a deleted mailbox), and of who may see and change what. The browser proof passed 46 of 46 checks at desktop and phone width (screenshots in `docs/screenshots/2026-12-08-spam/`). Its first run had 6 failures, all from the proof's own way of clearing a field, not the screen. The phone screenshot showed the *For* column breaking words, so on a phone it now folds under the sender.
- No migration and no API change. `.env.example`, Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

**The mail server, M5.2b** (PR #85, merged into `develop` as `1914df1`, work item #537): **a mailbox can send as its aliases.** Since M5.2 mail to an alias lands in its mailbox; now the mailbox can also answer from it.
- **Mail programs (SMTP):** a mailbox may give any of its aliases as the sender, as well as its own address. Any other address is still refused.
- **JMAP:** each alias is an identity the mail program can pick, next to the mailbox's own address. The message's From must be one of the mailbox's addresses.
- **Mailkern checks again** before sending to other domains: the sender must be the mailbox or one of its aliases, and the alias's domain must be a domain the customer sends from. An alias in a deleted domain, or another mailbox's alias, is refused. What is sent as an alias counts in the mailbox's own sending limits.
- **Limits, honestly:** a mail program that is already logged in sees a new or removed alias only when the mail server's login cache runs out (at most five minutes).
- **Tried:** PHP tests of the answer the mail server gets and of sending as an alias, with every refusal; Go tests of reading the answer (fuzzed too), of SMTP and JMAP sending as an alias, and of the whole mail server taking an alias from Mailkern's answer.
- No migration. `.env.example`, Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

**The mail server, M1.11 part 3** (PR #84, merged into `develop` as `cbc5b13`, work item #529): **customers allow and block senders, and see and release what the spam filter held.**
- **Allow and block lists:** a customer allows or blocks a sender for all its mailboxes or for one mailbox. A sender can be an address, or a domain together with its subdomains.
  - An allowed sender's mail goes to the Inbox whatever its spam score. The GTUBE test message is still handled by the spam policy, and a forged author whose domain says "reject" is still refused.
  - A blocked sender's mail is refused. If the same message also goes to other recipients who take it, the blocked mailbox's copy is held in quarantine instead.
  - The limit is 200 rules a customer. A mailbox's own rule decides before the customer's.
- **The quarantine:** messages the filter held now show in a list, through the API, MCP and a new *Quarantine* tab. Each can be released into its Inbox or deleted. A release can also allow its sender from then on.
  - The release is done by the mail server itself, through a new internal call that only Mailkern can make. It respects the mailbox's quota, and the message's trace shows who released it.
  - Only owners see the quarantine, through three new permissions: read, release and delete.
- **Tried:**
  - a new end-to-end test against a real mail server (allowed, blocked, held, released, deleted);
  - PHP tests of the rules, the list and every refusal;
  - another customer's rules and held mail stay out of reach;
  - Go tests and fuzzing of the lists, the release and the new internal call.
- **Not yet:**
  - On a live system, release needs `MAILSERVER_URL` (the mail server's internal address). No compose file sets it before the mail server's go-live (#369). Until then a release answers "mail server unavailable".
  - Held mail is not yet removed after 30 days.
  - ~~The lists get their screen with the spam policy screen (#448).~~ Built in M5 slice 5.
- **Deploy order:** the mail server first, then Mailkern; an older mail server refuses the new field.
- One migration (`0029`). No package was added, no compose or Docker file changed, and nothing was deployed.

**The mail server, M2.8** (PR #83, merged into `develop` as `accb03f`, work item #434, decision D12): **Haraka is gone; the mail server takes SMTP logins with API keys.** Apps and devices that sent through Haraka with an API key as the SMTP password now sign in to the mail server the same way, on 587 (STARTTLS) or 465. The owner chose to do both steps in this one pull request (answer A to question 550).
- **Same promises as before:** only a key with the scope *Send by SMTP* gets in, with any user name; a deleted key stops at once (the mail server asks every time and never remembers a key); `250` comes only after Mailkern stored the message; while Mailkern is down, a message gets "try again later" and nothing is lost.
- **Removed:** Haraka with its plugins and image (`smtp/`), its service in both compose files, its own test suite, and with it the last Node.js program in the product (Node stays only to build the styles).
- **One answer differs:** a customer that may not send right now (blocked or suspended) gets a permanent `550` where Haraka said "try again later" (`450`). That is how the mail server already answers mailboxes.
- **Not live yet:** production has no SMTP server now. The mail server joins the production stack with its go-live (#369), which waits for the owner. Haraka never had a published port, so no customer loses anything.
- **Tried:** Haraka's three end-to-end tests now run against a real mail server: sign-in rules, `250` only after storing (and the worker sending through fake SES), and an outage mid-session. New PHP tests cover a key's login and its send through the internal API, and new Go tests the key's login (fuzzed), its domains at MAIL FROM, and the hand-over.
- No migration. `.env.example` is unchanged; it still names Haraka's port and certificate in two commented lines, which the owner may want removed. The compose files change (the owner's approval). No package was added and nothing was deployed.

**The mail server, M1.11 part 2** (PR #82, merged into `develop` as `2124ed9`, work item #528): **each customer sets its own spam policy.** Until now every message was judged by the same fixed scores: tagged into Junk from 5 points, quarantined from 10, refused from 15.
- **The policy:** a customer chooses the score for each of the three, or turns any of them off. GTUBE, the standard test message, scores 1000 and so always reaches the strictest outcome that is on. A customer that sets nothing keeps 5, 10 and 15.
- **Through the API and MCP:** `spam_policy.get` and `spam_policy.update`, with new scopes `spam:read` (owners, members and viewers) and `spam:write` (owners). Each change is audited with the scores before and after. The screen came with #448 (M5 slice 5).
- **The mail server applies it per recipient**, within a minute of a change (its cache). One message to people at two customers with different policies is refused only when both policies refuse it. Otherwise it is taken, and a recipient whose policy refuses gets it in quarantine, so a strict customer never sees it in a mailbox. The trace shows each customer its own copy's outcome, not the other's policy.
- **Tried:** the PHP tests cover the defaults, setting with its version, every rule a policy must keep (with a fuzz pass), who may read and set it, MCP, another tenant, and the policy in the answer the mail server gets. The Go tests cover the rule for mixed recipients (with a fuzz pass of its guarantees), the answer's checks (fuzzed), the spool and delivery of a copy each. A new end-to-end test sends the test message to a real mail server under three customers' policies (tag only, quarantine, the defaults), and one message to two customers with different policies.
- One new database migration (one table). `.env.example`, Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

**The mail server, M5 slice 4** (PR #81, merged into `develop` as `c18bdac`, work item #447): **mail traces have screens.** A tenant's owners can now see what the mail server did with each message it received, without the API.
- **Search:** the new *Mail traces* tab lists the tenant's messages, newest first. Each row shows when it came, who sent it, which of the tenant's addresses it was for, what happened (accepted, tagged as spam, quarantined, refused) and its spam score. Search by recipient, sender, Message-ID, outcome or time. A box opens a trace straight from its id, as it appears in the server's reply and in bounces.
- **One message:** its page shows the envelope (refused recipients marked, with why), the connection it came on, where it went (which mailbox and folder, or quarantine), the SPF, DKIM and DMARC results, and the spam verdict: each rule that scored, highest first, against the thresholds. Below that is a timeline of every event, each with the raw data the server recorded, folded until opened.
- **Who sees it:** owners and operators. Members and viewers are told it is for owners, because traces name who wrote to whom. Each tenant sees only its own recipients of a message that went to several.
- **API too:** the search's rows now carry the sender, up to 10 of the tenant's recipients with their count, the Message-ID and the score.
- **Tried:** tests cover the new row fields (a refused recipient not counted, another tenant's not shown, the cap of 10), the search and each filter, errors shown on the form, paging, the trace page's every section, who may look, another tenant, and a fuzz pass of odd and hostile searches and event data. The browser proof passed 58 of 58 checks at desktop and phone width. Its first run had 4 failures, all in the proof's own checks, not the screens. Its phone screenshot showed the address columns breaking a letter per line, so on a phone From and To now fold under the time.
- No migration. `.env.example`, Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

**The mail server, M5 slice 3** (PR #80, merged into `develop` as `e49f0a2`, work item #446): each **mailbox has its own page** now, with its settings, how much it is sending, and the switches to stop it.
- **The page:** click a mailbox's address in the list. It shows whether the mailbox may log in and with what, its app passwords, the addresses it receives for, its quota and its sending.
- **Sending at a glance:** how many recipients on other domains it wrote to this hour and today, against its limits, and how many were new this hour, against the rule that pauses it. Hour by hour for the last 24 hours, with the hours its limit stopped it. Also in the API and MCP (`mailboxes.send_usage`).
- **Switches, each behind a window that says what happens first:** pause or resume the mailbox (no logins, mail still arrives), pause or resume its sending, and revoke all its app passwords at once. Pausing a mailbox offers to revoke its app passwords in the same step: the design's one action for a mailbox someone may be misusing. They are on the page's ⋮ menu and in the row menu of the list. Revoking all is also a new API operation and MCP tool.
- **Limits, honestly:** a mail client that is already logged in keeps its session until the mail server's login cache runs out (at most five minutes); cutting sessions at once needs the change feed, which is not built. Sending as an alias is still backlog #537. While building the meters I noticed that the bar of the sidebar's "Sent today" box sets its width with an inline style, which the page's security policy refuses, so it likely never fills; not checked in a browser and left as it was. The new meters avoid that.
- **Tried:** tests cover the usage counts (hours, a new day, the 24-hour window, the pause and its reason), revoking all (only that mailbox, its own password kept, the audit, a viewer, another tenant), and the page and its switches (where each comes back to, a stale window, a viewer, another tenant). A real-browser proof at desktop and phone width passed 42 of 42 checks; its screenshots are in `docs/screenshots/2026-12-07-mailbox-page/`.
- No migration. `.env.example`, Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

**The mail server, M5 slice 2** (PR #79, merged into `develop` as `25596b1`, work item #445): the **mailbox screens** gain **aliases** and **app passwords**, beside the quotas and protocols they already had.
- **Aliases:** a mailbox can have up to 20 other addresses, in any of the customer's mail domains, whose mail lands in it. They are set on the mailbox form, one per line, and shown in the list. An address is never an alias and a mailbox at the same time, nor an alias of two mailboxes. A deleted mailbox keeps its aliases until it is restored or erased.
- **App passwords:** each phone, laptop or mail app can get its own password for a mailbox, up to 10. Mailkern makes it and shows it once. It logs in wherever the mailbox's own password does, and the page says when it was last used. Lose a device and you revoke only its password; the others keep working. Only a hash is kept, and a login checks one hash, not all ten.
- **Through the API and MCP too:** the aliases are a field of the mailbox, and app passwords have three new operations (list, create, revoke), each also an MCP tool.
- **Limits, honestly:** aliases only receive. Sending *as* an alias needs the mail server's sending checks to learn about aliases, and that is not in this slice. A reloaded page right after making an app password sends the form again and makes a second one, as with API keys. No real mail program has logged in with an app password yet; the tests log in through the same check the mail server calls.
- **Tried:** tests cover the alias rules (with a fuzz pass), delivery to an alias, the answer the mail server checks, logins with app passwords (protocols, a paused mailbox, the hourly "last used", revoking), the API, the MCP tools, the screens, and another tenant reaching none of it. A real-browser proof at desktop and phone width passed 36 of 36 checks; its screenshots are in `docs/screenshots/2026-12-07-mailboxes/`.
- One new database migration (two new tables). `.env.example`, Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

**The mail server, M5 slice 1** (PR #78, merged into `develop` as `8cdb0bd`, work item #444): the **mail domain screens** now show at a glance whether a domain is set up, and switch its incoming mail on or off.
- **Set up or not:** each mail domain says whether all its DNS records are in place, are incomplete, or have not been checked yet, and when they were last checked. It shows in the list and on the domain's page.
- **Checked on its own:** Mailkern now checks every domain's records by itself: every 10 minutes while something is missing, hourly once all is in place. A record someone removes shows up within the hour, without anyone pressing "Check now". Only a change goes to the audit log.
- **Inbound mail on or off:** one button on the domain's page or in its row menu, with a window that says what happens first. Turned off, the mail server refuses new mail for the domain within five minutes; the mailboxes keep their mail and still log in and send.
- **Limits, honestly:** MTA-STS and TLS-RPT records come in M5.6, and the client set-up (SRV) records in M5.7. The checks ran against a fake DNS, not real DNS.
- **Tried:** tests cover the status rules, the scheduled check (when a domain is due, deleted domains and tenants left alone, the audit, the version), and the switch (the window, a stale page, a viewer, another tenant). A real-browser proof at desktop and phone width passed 46 of 46 checks; its screenshots are in `docs/screenshots/2026-12-07-mail-domains/`.
- One new database migration (two columns on the mail domains). `.env.example`, Dockerfiles, compose files and `.github` are unchanged. No package was added and nothing was deployed.

**The mail server, M4 slice 7** (PR #77, merged into `develop` as `d17f664`, work item #443): the mail server's **end-to-end tests now run against the real mail server**, and the last two that milestone M4 named are green.
- **The test stack:** a test run now starts the real mail server beside the tests, as the owner approved: hardened like the other mail server containers, cut off from the internet, with nothing reachable from outside this machine and nothing left behind after the run.
- **One message, three ways:** a message with accents, a long subject and an attachment is delivered, then read over IMAP, POP3 and JMAP. All three return exactly the same bytes, and the bytes are exactly what lies on disk.
- **Two customers on one server:** each customer's password fails on the other's mailbox in all three protocols. One customer's message numbers and ids find nothing in the other's mailbox. Each customer's mail trace shows only their own mail, and each message's files lie in its own customer's folder only.
- **Limits, honestly:** the other end-to-end tests (spam, SPF, DKIM, DMARC and the rest) are still waiting for their milestones. The test mail server cannot look anything up on the internet, so those tests will need a test DNS zone when they come.
- **Tried:** the three tests passed against the real mail server, and the same checks run on the mail server alone in Go.
- `compose.local.yml` has the two new services, as the owner approved ("yes, add the two services"). `.env.example`, the Dockerfiles and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M4 slice 6** (PR #76, merged into `develop` as `5c31a81`, work item #442): JMAP clients can now **attach files, download them, and hear about new mail at once**.
- **Attachments:** a client uploads a file and attaches it to a message it writes, or imports a whole message it has. Uploads are kept for two hours and limited per mailbox, so they cannot fill the disk.
- **Downloads:** a client downloads a message, an attachment or an upload. A download is always offered as a file, never shown inside the server's web address, so HTML in a mail cannot run there.
- **Push:** a client keeps one connection open and is told the moment anything in the mailbox changes (new mail, a flag, a folder, a sent message), instead of asking every few minutes.
- **Limits, honestly:** no real mail program has tried these yet; push over WebSocket is left out until a client needs it, as the design says.
- **Tried:** tests cover uploads (limits, other accounts, expiry), downloads (headers, ranges, decoded parts, deleted mail), uploads in new and imported messages, push (only the types asked for, other accounts, long polling, pings, limits, shutdown), and a full test on the real mail server: upload, import, the push arriving, the download. A fuzz target ran 60 s without a failure.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M4 slice 5** (PR #75, merged into `develop` as `1caeaf1`, work item #441): JMAP clients now see **conversations, and only what changed**.
- **Conversations:** a reply is grouped with the message it answers, as mail programs show it, also when it sits in another folder or arrived first. Two messages are grouped only when one refers to the other and their subjects match apart from "Re:" and "Fwd:", so unrelated mail is never lumped together. A message stays in its conversation for good, also after a move or a restart. Folders show how many conversations they hold and how many are unread, and a client can list one message per conversation.
- **Only what changed:** a client that has synced can ask what changed since, and gets just the new, changed and removed messages and conversations, instead of fetching the whole mailbox again.
- **Limits, honestly:**
  - The change list lives in memory: after a restart (a deploy) clients fetch their mailbox once more, as they already do for the folder list.
  - Mail stored before this change stays one conversation per message. Nothing is in production yet, so no real mailbox is affected.
  - "What changed in this search" still makes the client run the search again; the standard allows that.
- **Tried:** tests cover replies in and out of order, other subjects, moves, a restart, the counts, every search and sort over conversations, and every change case including paging and too-old states. Two fuzz targets ran 60 s each without a failure.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M4 slice 4** (PR #74, merged into `develop` as `c38547d`, work item #440): JMAP clients can now **write drafts, file mail and send**.
- **Writing:** a client can write a message with text, HTML and attachments, save it as a draft, set flags such as read or flagged, move mail between folders and delete it. A moved message keeps its id, so a client does not see it as a new one.
- **Sending:** a message sent from a JMAP client takes exactly the same road as one sent from a desktop mail program: the same checks, the same limits, the same send limits and suppressions, and the same way out through the customer's own sending connection. A mailbox can only send as its own address, and Bcc recipients are not shown in the message. After sending, the client can move the draft to Sent in the same step.
- **Limits, honestly:**
  - Messages are sent at once; there is no "send later" or "undo send" yet.
  - A mailbox has one sending identity, its own address.
  - Attachments can only come from mail already in the mailbox until file uploads come (M4.6).
  - The list of sent submissions is kept in memory and forgotten on restart; the sent mail itself is kept.
- **Tried:**
  - Tests cover every way of writing a message, every refusal, and moving mail.
  - A full test runs the real mail server: a message written and sent over JMAP reached the other mailbox through the real delivery, without its Bcc line, and the draft moved to Sent.
  - Fuzz targets ran 60 s each on the message builder, the write methods and the sending path, without a failure.
- **A POP3 fix found by CI on this pull request:** when a POP3 session ended, the server closed the connection first and only then let go of the mailbox. A mail program that logged in again at once could be told "another session has this mailbox". The server now lets go of the mailbox before it sends the session's last reply. A new test checks this 50 times in a row; it fails on the old order and passes now, and the POP3 tests passed 200 runs in a row.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M4 slice 3** (PR #73, merged into `develop` as `01fa447`, work item #439): JMAP clients can now **read and search mail**.
- **Reading:** a client can fetch a message's sender, recipients, subject, date, any header in the forms the standard defines, its text and HTML parts, its attachments and a short preview. Body text is capped so that a single request cannot pull gigabytes.
- **Searching and sorting:** a client can search by folder, date, size, flags, attachments, sender and recipients, subject, any header and the text, combined with AND, OR and NOT. It can sort by date, size, sender, recipient, subject or flag, and page through the results 1000 at a time at most.
- **Limits, honestly:** there is no search index yet. Searching the text reads every message it has to, which is fine for normal mailboxes and slow for very large ones. Header details are kept in a bounded memory cache. Conversations (threads) come in M4.5; until then each message stands alone.
- **Tried:** tests with a real multipart message (text, HTML, an inline image and a PDF) for every property, filter, sort and paging case. Three fuzz targets ran 60 s each without a failure.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 22** (PR #72, merged into `develop` as `f876835`, work item #424): backups. **The mail can now be backed up while the server runs, and a backup can be checked and restored.** This follows the owner's decision D6: a command writes one backup file per customer, and the host's existing six-hourly backup carries the files to the off-site storage. No backup password is in the code.
- **How:** `mk-admin backup` writes the files; `mk-admin verify-backup` restores one into a scratch area, checks every folder and message, and throws the copy away; `mk-admin restore` puts a customer's mail back.
- **Safety:** a restore never overwrites mail that is there. It builds the copy aside, checks it, and only then moves it into place. Cut or damaged files, and anything in a file that is not the server's own, are refused; a fuzz target tried 60 s of random files without a failure. The backup never touches files the server is writing.
- **Tried:** a test ran the real mail server, delivered 80 messages over SMTP while making 10 backups, and restored every one with nothing missing or damaged; the last restored every message byte for byte.
- **For the owner:** `docs/OPERATIONS.md` is the runbook. Two steps are the owner's on the production host: a cron line that runs the backup 15 minutes before each host backup, and a choice about whether the host keeps copying the live mail folder as well (it works as it is, at the cost of space). The first real restore drill belongs to the first deploy.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M4 slice 2** (PR #71, merged into `develop` as `c62b135`, work item #438): JMAP folders. **A JMAP client can now see and manage the mailbox's folders: list them with their message and unread counts, make, rename, move and remove them, and ask what changed since it last looked.** Messages themselves come in the next slice.
- **How:** the folders are the same ones IMAP and POP3 see. A folder's JMAP name is the last part of its path, and its parent is the folder above. Each change of a mailbox now moves a mailbox-wide counter, so a client can ask only for what changed. Searching and sorting folders works as the standard describes.
- **Safety:** every call checks that the account is the logged-in one, ids are looked up only inside that mailbox, and a folder with mail or with folders below it is only removed when the client says so. Changes per call are limited, and a new fuzz target sends random calls to a real mailbox for 60 s without a failure.
- **One choice made, for the record:** the change counter lives in memory, so after a restart (a deploy) clients fetch their folder list again, which is cheap. Keeping it on disk is a later step if that ever costs too much.
- **Not in it, honestly:** clients cannot set folder roles or their own order yet, each message counts as its own conversation until threads come, and no real JMAP client has been tried.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M4 slice 1** (PR #70, merged into `develop` as `3cf8c86`, work item #437): JMAP's front door. **JMAP, the modern web-friendly mail protocol, now answers: a client can find the server, log in, and send requests.** The mail itself (folders, messages, sending) arrives in the next JMAP slices; for now the only method is the protocol's echo test.
- **How:** `mk-mail` gets a JMAP listener of its own (`MK_MAIL_JMAP_ADDR`, off by default) for the web proxy, which handles https. A client asks `/.well-known/jmap` with the mailbox address and password and gets its session: the account, the limits and the addresses to call. Requests to the API are checked and run in order, and one call can use another's result, as the standard requires.
- **Safety:** credentials are only accepted when the proxy says the connection was encrypted. Wrong passwords wait a second and are counted per address and per account, as in IMAP and POP3. Requests have size, call-count, nesting and at-once limits, the nesting checked before anything is decoded. Passwords are never logged.
- **One choice for the owner:** the design put JMAP on the mail server's internal port; this puts it on a port of its own, so the public web route can never reach the internal health page. Nothing is published either way; the route is the owner's change.
- **Tested:** the session, logins of every kind with the per-address and per-account limits, https only, the login cache, the API's request errors and limits, result references, the daemon serving it, bad settings and the control-plane mapping. `FuzzParseRequest`, `FuzzEvalPointer` and `FuzzCheckDepth` ran 60 s each with no failure.
- **Not in it, honestly:** no mail methods yet, no upload, download or push (those paths answer "not built yet"), and no real JMAP client tried.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M3 slice 2 of 2** (PR #69, merged into `develop` as `3702834`, work item #436): POP3 on its ports. **The mail server can now be used by a mail client in POP3 mode, on port 995 (encrypted from the start) or 110 (encrypted with STLS), and a message downloaded over POP3 is byte for byte the one IMAP shows.** Both ports are off by default and nothing is published beyond this machine.
- **How:** `MK_MAIL_POP3S_ADDR` and `MK_MAIL_POP3_ADDR` turn the ports on, with the same certificate and logins as IMAP. The control plane is asked with protocol `pop3`, so a mailbox with POP3 turned off cannot log in. New commands: `TOP` (headers and the first lines, for clients that preview) and `STLS`. Downloading a message marks it as read, as reading it in IMAP would.
- **Safety:** a password is never taken before encryption; on 110 the client is told to start TLS first, and commands slipped in before the handshake end the session. The limits are IMAP's: connections per address, failed logins per address and per account (a slow-down, never a lock-out), and a command rate. Both ports share one budget, and one POP3 session per mailbox across both.
- **Tested:** the read-back (a message with 8-bit text, a folded encoded subject, lines starting with "." and an attachment, received over SMTP, gives the same bytes and size over IMAP and POP3), both ports in the daemon, the shared one-session lock, read flags, deleting over POP3 seen by IMAP, STLS and its pipelining guard, implicit TLS, TOP, every limit, the control-plane mapping and bad settings. `FuzzCopyTop`, `FuzzParseCommand` and `FuzzDotWriter` ran 60 s each (3.6 to 5.4 million inputs) with no failure.
- **Not in it, honestly:** no real POP3 client (such as Thunderbird) has been tried; the PHP end-to-end read-back waits for JMAP (M4). The ports are not published: that needs the owner's compose and DNS decisions.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M3 slice 1 of 2** (PR #68, merged into `develop` as `30605b9`, work item #435): POP3 core. **The mail server now speaks POP3, the older protocol mail clients use to download mail and delete it from the server.** It is the protocol part only: the POP3 port is not open in the daemon yet (part 2).
- **How:** `mailserver/internal/pop3d` serves a mailbox's Inbox: log in, count and list the messages, fetch them, mark them for deletion. The marked messages are removed only when the client says QUIT, exactly as RFC 1939 says; a dropped connection deletes nothing. Each message keeps the same unique id in every session, so a client set to "leave mail on the server" does not download it twice.
- **Safety:** a password is taken only over TLS, and the client is stopped before it would send one in clear text. Wrong passwords wait a second and three end the session; passwords and failed names are never logged. Lines have a length limit, and malformed ones end the session. Only one POP3 session per mailbox at a time, so two clients cannot delete from the same list at once.
- **Tested:** the whole round over loopback (list, unique ids, fetch with lines starting with "." and bare line feeds, delete, reset, quit, and the same ids in the next session), login only over TLS with a certificate made by the test, every login answer, the one-session rule, a message removed over IMAP meanwhile, strict commands, long lines and bare line feeds, timeouts, shutdown and the connection limit. `FuzzParseCommand` and `FuzzDotWriter` ran 60 s each with no failure.
- **Not in it, honestly:** the POP3 ports (995, and 110 with STLS), `TOP`, the limits per address and per account that IMAP has, marking a fetched message as read, the daemon wiring and the check that POP3 and IMAP return the same bytes. All of that is M3.2 (#436). No Thunderbird test yet.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

## Status, 2026-12-06

**The mail server, M1 slice 21, part 2 of 2** (PR #67, merged into `develop` as `5472ae7`, work item #423): the ACME client's storage and renewal. **The mail server can now keep its own certificate: it stores it, renews it a month before it runs out, and serves the new one on every mail port without a restart.** It is off by default: switching it on is the owner's decision.
- **How:** with `MK_MAIL_ACME_DIRECTORY_URL`, `MK_MAIL_ACME_NAMES` and `MK_MAIL_ACME_AGREE_TERMS=yes`, `mk-mail` makes an account key once, orders a certificate when it has none, and keeps both in one private directory (`MK_MAIL_ACME_DIR`). Port 25's STARTTLS, submission and IMAPS all use it. A renewal uses a new key; the new certificate is saved before it is served, and a failed renewal keeps the old one and tries again after 15 minutes, doubling up to 12 hours.
- **Safety:** the files are written so a crash leaves the old pair or the new one, never a mismatched key. Files or a directory others can read, links and oversized files are refused. A stored certificate that is expired or for other names is not served. Port 25 offers STARTTLS only once a certificate exists. `/healthz` shows the certificate and raises an alarm 14 days before it runs out, or while there is none.
- **Tested:** the store (keys kept, bad directories and files refused), the manager against the local test CA (first order, renewal when due, a failed renewal that backs off and keeps serving, a stored certificate it cannot use), a real TLS handshake through the manager, the renewal windows, and the daemon: STARTTLS with the stored certificate, no STARTTLS without one, the alarm, and bad settings stopping it. `FuzzParseBundle` ran 60 s, about 3.7 million inputs, with no failure.
- **Not in it, honestly:**
  - No real CA has been called, staging or production: that is the public internet, and agreeing to the CA's terms is the owner's decision.
  - The proxy route for `/.well-known/acme-challenge/` and a volume for the store are compose and Coolify changes that wait for the owner.
  - Port 25 gets TLS only from ACME, not from the certificate files that IMAP and submission can use.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 20, part 1 of 2** (PR #66, merged into `develop` as `ab399e2`, work item #422): the ACME client for the mail ports (decision D2). **The mail server can now get its own TLS certificate from a certificate authority such as Let's Encrypt, by itself, with code we wrote on the Go standard library.** It is not switched on yet: part 2 stores and renews the certificate and gives it to the mail ports.
- **How:** `mailserver/internal/acme` speaks ACME (RFC 8555). It creates an account, orders a certificate for the mail host names, proves it controls them through the HTTP-01 challenge (the CA fetches a short text from `/.well-known/acme-challenge/…`, which the proxy will route to the mail server's internal port), sends a certificate request for a separate key and downloads the certificate chain. The signing (JWS, ES256) is our own code.
- **Safety:** everything the CA sends is treated as untrusted. Sizes are capped, only https addresses are followed, redirects are not, polling has a limit and stops on shutdown. The downloaded certificate must be for our key and our names, valid now, and correctly signed down the chain. The challenge page answers only while a name is being proved and holds nothing secret.
- **Tested:** against a small ACME server in the tests, over TLS, that checks every signature and nonce as a real CA does and validates the challenge through our responder. Covered: the whole order, a reused account, a retried nonce, a failed challenge, bad settings and names, a non-https address, a redirect, an oversized answer, a certificate for another key, a cancelled wait. Also the chain and object checks and the JWS and thumbprint. `FuzzDecodeOrder`, `FuzzDecodeAuthorization` and `FuzzParseChain` ran 60 s each, about 5 million inputs each, with no failure. The internal port's challenge path has its own test.
- **Not in it, honestly:**
  - Nothing in `mk-mail` uses it yet: no keys or certificates on disk, no renewal (30 days before expiry, alarm at 14), no hot reload into SMTP STARTTLS, IMAP and submission, no settings. That is M1.21.
  - No real CA has been called, staging or production: that is the public internet and waits for the owner. Agreeing to the CA's terms (the client's `AgreeTerms`) will be the owner's decision when part 2 switches it on.
  - The proxy route for `/.well-known/acme-challenge/` on the mail host names is a deployment change for later.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 13** (PR #65, merged into `develop` as `b01bf9b`, work item #415): the mail trace, the PHP half. **A tenant's owner can now look up any message that reached the tenant's mailboxes and see every step it took, by recipient, sender, Message-ID, outcome or time, in the API and through MCP.**
- **How it gets there:** with the control plane, `mk-mail` posts its trace journal's closed segments every 5 s to `POST /internal/v1/trace-events` (at most 500 events and 1 MiB a call) and removes each segment once it is in. While the control plane is away nothing is lost up to the journal's cap; the next rounds wait longer, up to 5 minutes. `/healthz` shows the shipping under `trace.shipping`.
- **What the control plane keeps:** each event once, by its trace id and number, so posting again adds nothing. An event that is not valid is skipped and counted, never the whole batch. Addresses are stored only as a keyed hash (for search) and encrypted (for display), never in clear. A message is copied to each tenant it reached, with its connection's events: a recipient that is one of the tenant's mailboxes and was accepted, a copy stored or quarantined for it, or a login of its mailbox. A message to two tenants is in both, each reading only its own copy, which holds its own recipients and deliveries but not the other tenant's (like Bcc, the envelope is not shared). What reached no tenant (a scanner, an unknown recipient) stays the platform's for 30 days.
- **Reading it:** `GET /v1/tenants/{tenant}/mail-traces` (newest first, filters, cursor) and `GET /v1/tenants/{tenant}/mail-traces/{trace}` (the events in order, with the connection's), MCP `mail_traces_search` and `mail_traces_get`. The new scope `mail_traces:read` is for owners only: the trace shows who wrote to whom. Read-only; nothing edits or deletes an event.
- **Retention:** the tenant setting `trace_days` (30 to 3,650, default 30, never less than 30), in the API, MCP and the tenant form. Only the retention job deletes, through `AppendOnlyPurge`, and its audit record carries the count; the architecture test now covers `mail_trace_events` as well.
- **Tested:** `Contract\MailTraceApiTest` (the Go client's example request and answer against `openapi/internal.yaml`, idempotency, skipped events, 400/413/415/422/401, attribution across batches and to two tenants, the mailbox's public id, every filter, the cursor, the detail, 403 for other scopes, members and viewers, MCP, retention and the platform's purge), `Isolation\MailTraceIsolationTest`, `Architecture\CodeRulesTest`; Go: `controlplane` (`TraceEvents`, the answers, the limits; `FuzzDecodeTraceResult` 60 s), `traceship` (order, removal, backoff, a removal that fails, a refused batch, the bound per round, batches by count and size, the real journal), `cmd/mk-mail` (`trace.shipping` in `/healthz`).
- **Not in it, honestly:**
  - No end-to-end run of `mk-mail` shipping into the real PHP control plane: the two sides are tested against the same example files, not against each other.
  - No screen (M5), and platform operators have no view of the platform's trace events yet.
  - Still not recorded: DNSBL, reverse DNS, and the events of the quarantine API and IMAP.
- `.env.example`, Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 12** (PR #64, merged into `develop` as `829a3a0`, work item #414): the mail trace, the Go half. **Every connection and message on the mail server now leaves a record of what happened to it, step by step, under the trace id the sender is given, from the first contact to the mailbox.**
- **What is recorded:** the connection (address, TLS, HELO, logins), then per message the sender, SPF, each recipient with our answer, the size, DKIM, DMARC, the spam verdict with every rule, and whether it was accepted or refused with the code; the delivery adds where each copy went (mailbox, folder, UID) or that it was quarantined. Submissions record the login, `submitted` and the hand-over to the sending path. Never the message body; the addresses are kept apart so the control plane can store them hashed and encrypted.
- **Where it goes:** a journal on the mail server's disk (`spool/trace/`), written in batches every 200 ms so mail never waits for it. When it is full or slow, events are dropped and counted, never mail. `/healthz` shows its counts and an alarm above 80 % of its 256 MiB cap.
- **Tested:** `trace` (numbering, encoding, the limits, segments, rotation, the cap, a full queue, a restart after a crash; `FuzzReadSegment` 60 s), `smtpd` (the events of a port 25 message in order with their data, refusals, a refused connection, a submission with a failed and a good login), `delivery` (stored and quarantined with their numbers, nothing twice), and `cmd/mk-mail` end to end: a message's whole trace is in the journal, from MAIL FROM to the mailbox.
- **Not in it, honestly:**
  - **Nothing leaves the mail server yet.** The shipper, the control plane's ingestion, the search API and the MCP tools are #415. Until then the journal fills up to its cap and then drops new events; nobody can search a trace except on disk.
  - Not recorded yet: DNSBL results (there is no DNSBL check), reverse DNS, the DKIM selector a submission was signed with, the sending path's message ids, and the events of the quarantine API and IMAP (`released`, `read`, `moved`, `flagged_spam`, `flagged_ham`, `deleted`).
- `.env.example` is unchanged: the new setting `MK_MAIL_TRACE_DIR` is documented in `mailserver/README.md` and has a default. Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 11, part 1 of 3** (PR #63, merged into `develop` as `96fd995`, work item #413): the spam verdict. **Mail that arrives on port 25 is now parsed, scored and sent where its score says: the Inbox, the Junk folder, the quarantine or back with a refusal.**
- **How:** at the end of DATA, the message as written to the spool is parsed strictly; one beyond the parser's limits is refused with `554 5.6.0`. Then the rules score it (`mailserver/internal/spam`, our own code): GTUBE in any decoded part (1000 points, never off), and 17 rules of 0.1 to 5 points on the header, the HTML, links whose text shows another domain, executable attachments (also inside disk images), charsets, null senders, SPF and DMARC.
- **What it does:** with the design's defaults for every recipient, a score of 5 is tagged and delivered into Junk, 10 is held in the tenant's quarantine (outside the mailbox), 15 is refused with `550 5.7.1 Message refused as spam`, and nothing is stored. Every delivered message says `X-Mailkern-Spam: no, score=…` or `yes, score=…, rules=…`; a sender's own field of that name is dropped. Submissions are not judged.
- **Limits:** at most 1 MiB decoded a part and 8 MiB a message, 200,000 HTML tokens and 1,000 links a part.
- **Tested:** `spam` (each rule on its own message, GTUBE across a quoted-printable soft break and in base64, the HTML reader, the budget, the thresholds; `FuzzEvaluate` 60 s), `smtpd` (reject refused and aborted, the parse refusal, tag and accept in the envelope, DMARC quarantine scored, submission and unreadable deliveries not judged), `spool` (the message read before the commit, the block checked; `FuzzReadEnvelope` 60 s with a new seed), `store` (the quarantine), `delivery` (Junk by role, the Inbox without one, quarantine for two tenants, nothing twice), and `cmd/mk-mail` end to end: GTUBE gets `550`, an executable goes to Junk, an executable and a disk image to quarantine.
- **Not in it, honestly:**
  - **The tenant's own policy** (thresholds, turning outcomes off, the rule for recipients with different policies) is part 2; **allow and block lists and the quarantine list and release API** are part 3. Until then the defaults apply to everyone, and a held message can only be seen on disk.
  - No trace event yet (#414, #415). Nothing ran against real mail or real DNS.
- Also: the PEM header in `tests/Integration/DkimKeysTest.php` is now built from parts, for the merge gate's secret scan.
- Dockerfile, compose files, `.env.example` and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 10** (PR #62, merged into `develop` as `5179cfd`, work item #412): DMARC, the last of the three receiving checks. **A domain that publishes `p=reject` is now protected here: mail that claims to be from it in the From field, without SPF or DKIM aligned with it, is refused.**
- **How it decides** (`mailserver/internal/dmarc`, RFC 9989, the revision of DMARC published this year): for each domain in the From field, the policy record is found by walking up the DNS name (decision D5, answered today: no Public Suffix List). The Organizational Domains are found the same way. The message passes when SPF for the MAIL FROM domain or a DKIM signature that passed is aligned with the From domain, strictly or relaxed as the record says. The policy is `p`, or `sp` for a subdomain, or `np` for a name that does not exist, one step softer under `t=y`.
- **What it does:** a fail under `reject` is refused with `550 5.7.1` and nothing is stored. `quarantine` is recorded; the Junk folder comes with the verdict (#413). A From field that could hide a forged author (two From fields, one that does not parse, more than 4 domains, a header section beyond the parser's limits) is refused with `554 5.6.0`. A message without a From field shows no author, so it is recorded as `dmarc=permerror` and taken. The result is written as `dmarc=pass (p=reject dis=none) header.from=…` in our `Authentication-Results`, kept in the spool entry, counted and logged.
- **Limits:** at most 8 names a walk, 40 lookups and 4 author domains a message, all cached, 10 s. A DNS failure or a spent budget is a temperror, never a pass.
- **Tested:** `dmarc` (records, the walk, Organizational Domains with `psd`, strict and relaxed alignment, look-alike names, `sp`, `np`, `t=y`, DNS failures, the budget; `FuzzParseRecord` and `FuzzCheck` 60 s each), `smtpd` (authors read across writes, refusals for unreadable From fields, reject refused, quarantine recorded, the real checker on a zone), `spool` (the block checked; `FuzzReadEnvelope` 60 s with a new seed), `delivery`, and `cmd/mk-mail` end to end: DMARC passes through aligned SPF, a forged From under `p=reject` gets `550`, two From fields get `554`.
- **Not in it, honestly:**
  - The tenant's own policy (to quarantine instead of reject, say) and delivery into Junk come with the verdict (#413). Until then the domain's reject applies to every tenant.
  - No aggregate reports (M5). No trace event yet (#414, #415). Nothing ran against real DNS.
  - Only SPF's MAIL FROM identity counts for alignment; a bounce (null sender) passes only through DKIM.
- Dockerfile, compose files, `.env.example` and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 9** (PR #61, merged into `develop` as `ec94141`, work item #411): DKIM verify on receipt, the second of the three receiving checks. **Mail that arrives on port 25 now says, for each DKIM signature it carries, whether the signing domain really signed it.**
- **How:** as the message arrives, every byte also goes to the DKIM verifier (package `dkim`, M2.2) through a pipe, so the message is read once and never held. The signatures are checked on the message as the sender sent it, before our own changes. At the end of DATA the keys are looked up in DNS through the same resolver as SPF, at most 15 s for the message. At most 5 signatures are checked.
- **What it writes:** one `dkim=` result for each signature in our `Authentication-Results`, in the same field as `spf=`, with `header.d`, `header.s`, `header.a` and the reason as a comment: `dkim=pass header.d=example.org header.s=s1 header.a=ed25519-sha256`. A message without a signature gets `dkim=none`. Results are kept in the spool entry, counted (`dkim_pass`, …) and logged. Long results are folded; every outside value is cut, made printable and quoted.
- **Tested:** `smtpd` (the verifier sees the message as sent, the mailbox gets it without forged results, values cleaned, the 15 s limit, an aborted message, a header DKIM cannot read, submission not verified), `DKIMWithDNS` against a fake zone (pass, missing key, DNS failure), `spool` (the block checked, never on a submission; a new fuzz seed, `FuzzReadEnvelope` 60 s), `delivery` (the field, folding, quoting), `FuzzVerify` 60 s, and `cmd/mk-mail` end to end: a message signed at run time with a generated Ed25519 key passes, the same message changed fails.
- **Not in it, honestly:**
  - **Nothing is refused on DKIM.** DMARC (#412) and the verdict use the results.
  - No `header.b` in the results, so two signatures by the same domain and selector cannot be told apart in the header.
  - No trace event yet (#414, #415). Nothing ran against real DNS.
- Dockerfile, compose files, `.env.example` and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 8** (PR #60, merged into `develop` as `e9bea32`, work item #410): the SPF check, the first of the three receiving checks. **Mail that arrives on port 25 now carries SPF's answer: was this client allowed to send for the sender's domain.**
- **The DNS code** (`mailserver/internal/dnsq`): TXT, A and AAAA, MX and PTR questions through Go's own resolver with the system's settings, 5 s per question, at most 100 answers and 64 KiB of TXT. "No such name" and "no answer" are told apart from failures, as SPF's void-lookup limit needs. The tests use a fake zone and never ask the internet.
- **The check** (`mailserver/internal/spf`, RFC 7208): all eight mechanisms with qualifiers, `redirect`, dual CIDR lengths, the macros, and the limits: 10 DNS-querying terms, 2 void lookups, 10 names from an MX or PTR answer, 15 s per check. Syntax errors and too many records give permerror, DNS failures temperror. It runs at MAIL FROM on port 25 only; the null sender is checked as `postmaster@<HELO name>`; an address literal as HELO gives none.
- **What it writes:** the result is kept in the spool entry and written at delivery as `Authentication-Results: <our host>; spf=<result> smtp.mailfrom=…` and `Received-SPF: <result> (<why>) client-ip=…; envelope-from=…; helo=…; receiver=…; identity=…; mechanism=…`. Every outside value is quoted or escaped. On such mail, any `Authentication-Results` naming our host is removed first, so a sender cannot fake our verdict. Each result is counted (`spf_pass`, …) and logged with the domain, the mechanism and the lookups.
- **Tested:** `spf` (mechanisms, records, include and redirect, the limits, DNS failures, ptr and exists, the RFC's macro examples, syntax errors; `FuzzCheck` 60 s), `dnsq`, `smtpd` (checked at MAIL FROM, carried along, forged results removed, a fail not refused), `spool` (the envelope's SPF block checked, none on a submission), `delivery` (the headers, quoting), and `cmd/mk-mail` end to end: a message on port 25 is delivered with `spf=pass`.
- **Not in it, honestly:**
  - **Nothing is refused on SPF yet.** Rejecting `-all` fails is a tenant policy and comes with the verdict slice.
  - `exp=` is parsed but never fetched; `%{p}` expands to `unknown` without a PTR lookup (RFC 7208 discourages it).
  - No trace event yet (#414, #415); the result is in the log and the headers.
  - Nothing ran against real DNS. In production the system's resolver answers; our own resolver is decision D4.
- Dockerfile, compose files, `.env.example` and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M2 slice 7** (PR #59, merged into `develop` as `8fc9a0e`, work item #433): the SPF, DKIM and DMARC records on the mail domain page. **A tenant now sees on one page every DNS record its mail domain needs, the value to publish, and whether DNS has it.**
- **The records** (`src/MailServer/MailDomainRecords.php`, migration 0024 `mail_domain_records`), next to the DKIM records of M2.2:
  - **MX** `10 <mail host>.`, shown only when the new setting `MAILSERVER_MX_HOST` names the mail host (the production name is the owner's to choose);
  - **SPF** at the domain: `v=spf1 include:amazonses.com -all`, or, when the tenant already has an SPF record, theirs with `include:amazonses.com` added, because a name may have only one;
  - **DMARC** at `_dmarc.<domain>`: `v=DMARC1; p=none; rua=mailto:dmarc@<domain>` to start, the same value the sending domain page advises. Any DMARC record with a policy counts; the tenant chooses it.
- **"Check now"** looks all of them up with the DKIM records and keeps the result: found, missing or a different value, what DNS showed, and a note in words. The notes cover two SPF records, more than 10 SPF lookups, `p=none` (move to quarantine once the reports are clean), two DMARC records, and other MX hosts. The check's audit event lists every status. What DNS showed is cut to 1000 characters and stripped of control characters.
- **API and MCP:** `records[]` on the mail domain (`MailDomainDnsRecord` in `openapi/mailkern.yaml`); the page has a new card with copy buttons, and the check's message names each record's status.
- **Tested:** `Unit\MailDomainRecordsTest` (the SPF merge, lookups, look-alikes, control characters, MX and DMARC judgements), `Contract\MailResourcesApiTest` (records over HTTP against the schema, the check, the audit, a bad `MAILSERVER_MX_HOST` stopping the start) and `Ui\MailPagesTest`.
- **Not in it, honestly:**
  - **SPF at the domain matters little for DMARC today:** with SES's default MAIL FROM, receivers check SPF on SES's domain, so DMARC passes through DKIM. The record is there because the design asks for it and some receivers check it; a custom MAIL FROM's SPF stays on the sending domain page.
  - The SPF lookup count covers the record's top level only; nested includes are not followed.
  - No MX record without `MAILSERVER_MX_HOST`. MTA-STS, TLS-RPT and the client SRV records come with M5.
  - Nothing ran against real DNS: the checks use the fake resolver.
- Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M2 slice 6** (PR #58, merged into `develop` as `20f80b1`, work item #432): per-mailbox send limits and the pause for sending. **A mailbox whose password was stolen can no longer send without bounds: it hits its own limits, and the mail server pauses it for sending when it behaves like a spammer.**
- **The limits:** each mailbox may send to at most 500 recipients on other domains an hour and 2,000 a day (UTC), on top of the tenant's daily limit. They are set per mailbox (at most 10,000 and 100,000) in the API, MCP and the Mailboxes screen; null or an empty field is the default. A message that does not fit is refused as a whole: `429 send_limit` from the control plane, `452 4.5.3` with the reason to the client, which keeps it and tries later.
- **The pause for sending:** a mailbox refused for its hourly limit in three clock hours running, or that would write to more than 200 recipients it never wrote to before in one hour, is paused for sending. Every message is then refused (`403 sending_paused`, `550 5.7.1` with the reason) until a person resumes it. A person can also pause it. The pause is an audit event (`mailbox.sending_paused`, by the system, or by the person), the reason is shown in words on the mailbox and in the screen's "Sending" column, and the resume is audited too. **The mailbox still logs in and reads its mail**: this is not the mailbox's own `paused` state.
- **How it counts** (`src/MailServer/SendLimits.php`, migration 0023 `mailbox_send_hours`, counts only, no addresses): recipients per mailbox and UTC hour, kept two days. A recipient is "new" when the ledger has no earlier message from this mailbox to that address. The mailbox row is locked while a submission is checked, so parallel sessions cannot both take the last place. The count is in the same transaction as the send, so a send that fails takes it back, and a repeated call (the same trace id) is counted once.
- **Tested:** `Integration\SendLimitsTest` (the hourly and daily limits, the three-hour pause, the 200-new-recipient pause, the resume and a manual pause, a failed send not counted), the screen in `Ui\MailPagesTest`, and in Go the relay's `452 4.5.3` and the 429 as a refusal, end to end through `mk-mail`'s submission port.
- **Not in it, honestly:**
  - The control plane sees the message only after DATA, so a message is refused whole, not recipient by recipient at RCPT.
  - Only recipients on other domains count; local delivery is not limited.
  - A recipient whose earlier messages the retention erased counts as new again.
  - **Revoking all sessions and app passwords of a paused mailbox in one action** (design section 6) waits for app passwords and the change feed. For now a person changes the password.
  - Nothing ran against real SES or a real client; no live stack was needed.
- Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M2 slice 5** (PR #57, merged into `develop` as `a3dfdd5`, work item #431): delivery reports for mailbox senders. **When a message a mailbox sent does not arrive, the sender now finds a bounce in their Inbox, the way mail clients expect.**
- **Which reports:**
  - **failed:** a hard bounce, an SES rejection, or a send the worker gave up on;
  - **delayed:** SES still reporting a delay 24 hours or more after the message was sent.
  - There is at most one of each per message, so an event that arrives twice reports once. Complaints and soft bounces are not reported, and messages from people and API keys get none (they keep their webhooks).
- **The control plane** (`src/MailServer/MailboxReports.php`, migration 0022): an outbox subscriber files the reports in `mailbox_reports`, with the provider's status code (RFC 3463) and its explanation; for a failed send, only the worker's reason code. `GET /internal/v1/reports` answers the waiting ones (at most 50 and 56 KiB), with the recipient read from the encrypted message and the original header section while it is still stored (up to 8 KiB). `POST /internal/v1/reports/{id}/done` confirms one. A report whose mailbox was deleted or whose message was erased is closed.
- **`mk-mail`:**
  - **`internal/reports`** polls every 30 s. It writes each report with **`internal/dsn`** as an RFC 3464 `multipart/report` from `MAILER-DAEMON@<host>`: a short text, `message/delivery-status`, and the original header section as `text/rfc822-headers`, or `message/global-headers` when it is UTF-8. `Auto-Submitted: auto-replied` and `In-Reply-To` the original are set.
  - It puts the report into the inbound spool from `<>` to the mailbox, and only then confirms it. The delivery then files it in the Inbox, with the quota, like received mail.
  - Every outside value is checked or cleaned, so nothing can add a header field or a part. The fuzz targets `FuzzBuild` and `FuzzDecodeReports` ran 60 s each without a finding.
- **Tested end to end in Go:** `mk-mail` with a fake control plane spools a report, confirms it, and the report is in mailbox one's store with `Return-Path: <>`. In PHP, SES feedback goes through the fake SNS to the reports and the internal API.
- **Not in it, honestly:**
  - **At least once:** if a confirmation is lost, the next poll sends the report again, so the sender may get it twice, never none.
  - Up to 30 s of wait for the poll. A full mailbox makes the report wait in the spool; a mailbox whose domain has inbound mail off does not get it.
  - Nothing was run against real SES or a real client, and no live stack was needed. The demo has no SES connection, so it makes no reports.
- Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M2 slice 3** (PR #56, merged into `develop` as `ef64c53`, work item #429, decision D7): the outbound path. **A mailbox can now send to addresses on other domains: `mk-mail` signs the message with its domain's DKIM keys and hands it to the control plane's sending path, which sends it through the tenant's own SES connection.**
- **In the session:** on 587 and 465 with the control plane, a recipient on another domain is accepted (at most 50 a message). At the end of DATA the message is handed over first; only when the sending path has stored it is the local copy (for recipients on this server) committed and `250` given. A message for outside recipients may be at most 10 MiB less 64 KiB. With a mailbox file there is no sending path, and outside recipients still get `550 5.7.1`.
- **`mailserver/internal/relay`:** fetches the domain's signing keys (`controlplane.DKIMKeys`), signs (one `DKIM-Signature` per published key; a domain with none published goes unsigned), adds `Received: by <host> (Mailkern) with ESMTPSA id <trace>` without the client's address, and posts it. A refusal becomes `550 5.7.1` with the control plane's reason (`552 5.3.4` when too large); anything else `451 4.3.0`, so the client tries again. It logs `outbound handed` with the trace and submission ids and counts, never the message or an address.
- **`POST /internal/v1/outbound`** (`openapi/internal.yaml`): the body is the message itself (`message/rfc822`, at most 10 MiB, so PHP's 12 MB post limit is not touched), and the envelope is in `Mailkern-Account`, `Mailkern-Mail-From`, `Mailkern-Rcpt-To` and `Mailkern-Trace-Id`. The mailbox must be live and active, may use SMTP, and must be the envelope sender (`403`). Then `MessageService::sendFromMailbox` sends it as a new actor type, **the mailbox** (`Actor::mailbox`, scope `smtp:send` in its own tenant only), through the same path as `smtp.submit`: a verified sending domain of the tenant (`422` otherwise), its own SES connection, suppressions, the ledger, usage and webhooks. The trace id is the idempotency key, so a repeated call stores nothing new (`created: false`). Go's `controlplane.Outbound` checks the answer recipient by recipient (`FuzzDecodeOutbound`).
- **Erasing a mailbox** (or its domain) now detaches it from the messages and audit events it made; they keep its address as a label.
- **Not in it, honestly:**
  - **No outbound spool:** while the control plane does not answer, the client gets `451` and tries again; nothing is held on the server.
  - **Suppressions after DATA:** only a message whose outside recipients are all suppressed is refused (`550 5.7.1`). With some suppressed, the client gets `250` and those are recorded as suppressed, not sent.
  - **Not all or nothing in one case:** if the local copy fails after the sending path stored the message, the client gets `451` and may send again, and outside recipients may then get it twice (logged as an error).
  - **Unverified: whether SES keeps our DKIM signature intact.** The tests verify the signed message as handed over; only a live send through a real SES connection to a real receiver proves the rest, and that needs the owner. No live stack was run: nothing was sent.
  - The message must be 7-bit or UTF-8 (the sending path's rule). No delivery reports to mailbox senders yet, and no per-mailbox send limits (later M2 slices).
  - The demo has no SES connection or verified sending domain, so on the demo an outside recipient is now accepted at RCPT and refused after DATA with `550 5.7.1 Not sent: … is not one of this tenant's sending domains`.
- Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The demo, after the owner's first run with Thunderbird** (2026-12-06, work item #483, PR #55, merged into `develop` as `14c9799` beside #428): an IMAP login on 1993 worked, and mail delivered through 2525 arrived in demo1's INBOX.
- `docs/DEMO.md` gets section 7, *Troubleshooting*: the manual setup, a certificate exception per host and port, a client that holds idle connections without logging in until it is restarted, and how to read the server log.
- `imap session ended` now says whether the session logged in, how many logins it tried and how many failed, and `imap login failed` numbers the attempt.
- Successful logins were already logged with the account (`imap login`). A failed login's user name is still not logged, since it may be a password typed into the wrong field.

**The mail server, M2 slice 2** (PR #55, merged into `develop` as `14c9799`, work item #428): DKIM signing and the key screens. **Every mail domain now has DKIM keys and the records to publish for them, and the mail server's Go code can fetch them and sign with them, but no send path in `mk-mail` does that yet: that comes with M2.3.**
- **`mailserver/internal/dkim`** (standard library only): signs and verifies `rsa-sha256` and `ed25519-sha256` (RFC 6376, RFC 8463).
  - It uses relaxed/relaxed canonicalization, hashes the body as a stream and signs From twice so no second From can be added.
  - When verifying it honours `l=` (never set when signing), `x=`, `i=` and revoked keys, and fails `rsa-sha1`.
  - Limits: a header of 1 MiB, 1,000 fields, 5 signatures checked, 64 tags and 64 signed fields.
  - The RFC 8463 example message verifies with both of its signatures.
  - Three fuzz targets ran 60 s each without a finding.
- **Keys** (`src/MailServer/DkimKeys.php`, migration 0021): each mail domain gets an RSA 2048 and an Ed25519 key when it is added, with selectors `mailkern-YYYYMMr` and `mailkern-YYYYMMe`. A domain from before this slice gets its pair at its first check. Private keys are PKCS #8, encrypted with the domain and selector sealed in, and are never in an answer, a screen, a log or the audit.
- **The API and MCP:** `MailDomain.dkim` lists the TXT records (name, value, status, what DNS showed, which one signs). `POST …/mail-domains/{id}/check` looks them up; `POST …/dkim/rotate` makes a new pair. Both need `mail_domains:write`.
- **Signing:** the Go client gets the keys over `GET /internal/v1/dkim-keys/{domain}` (Go: `controlplane.DKIMKeys`, cached 15 minutes, stale up to 60). Only keys whose record was found are used, the newest per algorithm, so a signature always points at a published key. A domain with nothing found is not signed.
- **Rotation:** a new pair is made. The old pair keeps signing until the new records are found, and is retired after seven days. A second rotation is refused (`409 rotation_pending`) while the old pair is still retiring.
- **The screens:** the domain's page (the name in the list links to it) shows the records with copy buttons, what DNS showed, and which key signs, with "Check now" and "Rotate keys". The list has a "DKIM records" column and both actions in the row menu.
- **Not in it, honestly:**
  - **Nothing is signed yet.** The signer is built and tested, but no send path calls it; mail to outside addresses is still refused until M2.3.
  - No scheduled check: a check runs when someone asks.
  - No DKIM check of received mail (M1.9 onwards).
  - Nothing was run against real DNS or a real receiver; the tests use a fake DNS and the RFC example.
- No live stack was needed. Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The demo** (PR #54, merged into `develop` as `bea1dea`, work item #483): the last item of the demo path. **A person can now start the local mail stack with one command and use it from a real mail client on this PC: [`docs/DEMO.md`](DEMO.md).**
- **One command** (`docker compose -p mailkern-demo -f compose.local.yml --profile mailserver up -d --build --wait web-internal mk-mail-live`) starts everything. `mk-mail-live` now waits for two one-shot services in `compose.local.yml`:
  - **`dev-cert`** runs `mk-admin dev-cert` and makes the certificate.
  - **`demo-seed`** runs `mail:demo-setup` for the tenant MailKern, the domain `MAILKERN_DEMO_DOMAIN` (default `example.com`) and the mailboxes demo1 and demo2. New passwords go to `var/demo/mailboxes.txt` (git-ignored), never to a log.
- **`mk-admin dev-cert [-dir DIR] [-days N] [-force]`:** a self-signed ECDSA P-256 server certificate (a leaf, not a CA) for `localhost`, `127.0.0.1` and `::1`.
  - It is made with the standard library: no openssl is needed any more.
  - It is valid 30 days by default (397 at most).
  - The key is written with mode 0600 through a temporary file and is never printed. The SHA-256 fingerprint is printed, to compare when a client asks for trust.
  - A certificate that matches its key and is valid for another day is kept.
- **`docs/DEMO.md`:** the start, the client settings (IMAP 1993/1143, submission 1465/1587, SMTP 2525, all on 127.0.0.1), Thunderbird, Outlook and Apple Mail, the step list, stopping, what is not in the demo, and the agent's recorded run.
- **Not in it, honestly:**
  - The agent ran the step list with a script (Python `imaplib` and `smtplib`), not with a desktop client: it cannot drive one. The owner's run with Thunderbird is the first real-client check.
  - The mail store is on a tmpfs, so messages are gone when `mk-mail-live` stops; the mailboxes stay.
- `compose.local.yml` changed, which is allowed on its own; Dockerfile, production compose and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M2 slice 4** (PR #53, merged into `develop` as `b326d4a`, work item #430): local delivery for local recipients. Slice 1 already delivered a submitted message to a mailbox on this server through the inbound spool. This slice adds what section 5 ("Relay") says that delivery records.
- **Our verdict:** a message submitted after a login is delivered with `Authentication-Results: <host>; auth=pass smtp.auth=<account>; spf=pass (authenticated submission) smtp.mailfrom=<sender>` (RFC 8601), between `Return-Path` and our `Received`. No SPF lookup is made: the login is the authorization. Mail received on 25 gets no such field yet; its SPF, DKIM and DMARC results come with the pipeline stages (M1.9 onwards).
- **No forged verdicts:** the submission listener removes every `Authentication-Results` field in the submitted header section whose authserv-id is our host name (RFC 8601, section 5). That covers any case, comments, quoted strings and folded lines. Other servers' fields, and the same text in the body, stay.
- **Not in it, honestly:**
  - A header section over 1 MiB is passed on unchanged, so a forged field in it stays, below ours: our field is at the top.
  - Mail received on 25 is not cleaned of forged fields yet: that comes with the stage that writes our verdict for it.
  - The trace events of section 6 are still log lines.
- Dockerfile, compose files and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M2 slice 1** (PR #52, merged into `develop` as `5c86b9f`, work item #427): submission on 587 and 465 with AUTH. **A mail client can now send mail through `mk-mail` to mailboxes on this server: mailbox one writes, and mailbox two reads it over IMAP.**
- **Ports:** 587 with STARTTLS (`MK_MAIL_SUBMISSION_ADDR`) and 465 with TLS from the first byte (`MK_MAIL_SUBMISSIONS_ADDR`, RFC 8314). Both are off unless set, use the IMAP certificate (`MK_MAIL_TLS_CERT_FILE`, `MK_MAIL_TLS_KEY_FILE`), and need SMTP on, since they hand messages to its spool. On 465 a client that does not start TLS is dropped without a word in clear text.
- **AUTH PLAIN and AUTH LOGIN** (RFC 4954), only inside TLS. Before TLS, EHLO does not offer AUTH, AUTH gets `538 5.7.11`, and MAIL gets `530 5.7.0`. CRAM-MD5 and the rest get `504`.
  - The logins are those of IMAP: the mailbox file, or the control plane's `/internal/v1/auth` with protocol `smtp`, so a mailbox without SMTP among its protocols is refused. A paused mailbox gets `535 … may not send`; a control plane that cannot answer gets `454 4.7.0`.
  - **Limits:** 3 failed logins per session (then `421`), each failure answered after 1 s; 5 failures from one address in 15 minutes and that address's logins get `454` unchecked; after 10 failures for one user name from anywhere, a 5 s wait before each attempt for it, never a lock. 587 and 465 share these counts. User names are held only as HMACs, and neither passwords nor failed user names are logged.
- **The envelope sender** must be the account's own address (any case); another one, or `<>`, gets `553 5.7.1`.
- **Recipients:** an address on this server is accepted, and the message goes through the inbound spool and the delivery of slices 2 and 7 into the mailbox. Its `Received` line says `with ESMTPSA` (RFC 3848), and the spool envelope records the account. **An address elsewhere gets `550 5.7.1`**: the way out through the tenant's SES connection is M2.3, not on the demo path.
- **Date and Message-ID** are added at the top when the header section has none (RFC 6409, section 8), with the trace id in the Message-ID. A header section longer than 1 MiB is passed on unchanged.
- **Local stack:** `mk-mail-live` in `compose.local.yml` now also publishes submission on 127.0.0.1:1587 and 1465.
- **Not in it, honestly:**
  - Aliases are not allowed as senders yet (there are no aliases yet), nor are API keys with `smtp:send` (Haraka still takes those).
  - There is no DKIM signing (M2.2) and no outbound path (M2.3).
  - The trace events `auth` and `submitted` of section 6 are log lines only; the trace store does not exist yet.
  - No desktop client has sent mail through it yet (#483).
- **Live checks:** see the test status below.
- Dockerfile, production compose and `.github` are unchanged. `compose.local.yml` changed, which is allowed on its own. No module was added and nothing was deployed. This slice was begun by an earlier run of the daily job in the same worktree; this job finished it, found two bugs in the header fixer (one by fuzzing), and wired it into `mk-mail`.

**The mail server, M1 slice 19** (PR #51, merged into `develop` as `d6ab139`, work item #421): IMAP, part 4 of 4, the limits, the rate limits and the client-quirks regression set. **IMAP for M1 is complete: a mail client can do everything it needs, within limits that one client or one attacker cannot push past.**
- **Sessions per mailbox:** at most 20 logged in at once (`MaxConnectionsPerAccount`, ceiling 200), counted over 143 and 993 together. One more gets `NO [LIMIT]`; a session that ends, however it ends, gives its place back.
- **Failed logins per account:** after 10 failures for one user name within the window, from any address, each further attempt for that name waits 5 seconds before it is checked (`AuthFailuresPerAccount`, `AccountFailureDelay`). It is a slow-down, never a lock, so nobody can lock a user out. The names are held only as HMACs under a key made at start, since a failed user name may be a mistyped password. Slice 16's limit on failed logins per source is now shared by both ports too.
- **Command rate:** each session has a bucket of 500 commands, refilled at 50 a second (`CommandBurst`, `CommandsPerSecond`). A faster client waits; it is never refused, so clients that send a burst at login still work. APPEND counts as a command.
- **IDLE keep-alive:** `* OK Still here` every 2 minutes under IDLE (`IdleKeepalive`, ceiling 29 minutes), so NAT and firewalls keep the line of an idling phone open.
- **Quirks accepted:**
  - `FETCH 1:*`, `*`, SEARCH, STORE and COPY over `1:*` on an empty folder answer OK with nothing. Before, they got `BAD`; a lone number still does.
  - A folder name sent as plain UTF-8 (as some clients do) is taken. It must be valid UTF-8 with no '&' and no control characters, and names are always sent back in modified UTF-7.
  - A sequence set holds at most 1,000 items, as section 4 says (1,024 before).
- **The client-quirks regression set** (`internal/imapd/quirks_test.go`): a desktop client's login and sync, a mobile client's, an empty folder, expunges by another session while the client fetches, UTF-8 and modified UTF-7 names, credentials as literals, partial fetches with CLOSE, and pipelining. The shapes are written from the clients' known behaviour and the RFCs; **they were not captured from the real clients**, which is the Demo item's manual check (#483).
- **Not in it, honestly:**
  - No real desktop or phone client has been tried yet (#483).
  - Per-source connection caps are still per listener (20 on 143 and 20 on 993); failed logins and sessions per mailbox are shared.
  - From one address, the per-source block (10 failures) comes no later than the per-account slow-down (10 failures), so the slow-down only shows when the failures come from several addresses.
  - MULTIAPPEND, CONDSTORE/QRESYNC, BINARY, ESEARCH and NOTIFY are not offered, and IDLE still polls every 2 seconds.
- **Live checks:** see the test status below.
- Dockerfile, production compose, `compose.local.yml` and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 18** (PR #50, merged into `develop` as `d337d30`, work item #420): IMAP, part 3 of 4, APPEND, COPY, MOVE, EXPUNGE and IDLE. **A mail client can now save drafts and sent mail, move and delete messages, and hear of new mail while it waits.**
- **APPEND:** with flags, a date, a synchronising or non-synchronising literal, and the folder name as a literal.
  - The message is streamed from the connection into the store, never held whole in memory.
  - Its size is capped by `MaxAppendBytes`: 25 MiB by default, at most 50 MiB, offered as `APPENDLIMIT`. Too large gets `NO [TOOBIG]` before the client sends anything; over the quota gets `NO [OVERQUOTA]`; an unknown folder gets `NO [TRYCREATE]`.
  - A refused non-synchronising literal is read and dropped, so the session goes on. MULTIAPPEND is not offered; a second message on the line gets `BAD` and nothing is kept.
  - The reply carries `[APPENDUID validity uid]` (UIDPLUS).
- **COPY and UID COPY:** each copy is a new message file with the same flags, keywords and date. It is all or nothing: if one copy fails, the copies already made are removed. The reply carries `[COPYUID ...]`. Copying out of a folder opened with EXAMINE is allowed.
- **MOVE and UID MOVE** (RFC 6851): the copy, an untagged `OK [COPYUID ...]`, then the EXPUNGE responses.
- **EXPUNGE and UID EXPUNGE** (UIDPLUS): only messages flagged `\Deleted`, and for UID EXPUNGE only those in the set. The responses come highest number first, so each number is right when it is read. Under EXAMINE all three get `NO`.
- **IDLE** (RFC 2177): every 2 seconds the session reports new messages (EXISTS), other sessions' expunges (EXPUNGE) and their flag changes (FETCH FLAGS). It ends at DONE (anything else is `BAD`), at the idle timeout (`BYE`), and at shutdown (`BYE`).
- **Flag changes by other sessions** are now reported at NOOP, CHECK and in IDLE. A session's own changes are not repeated back.
- **Capabilities:** `UIDPLUS MOVE IDLE APPENDLIMIT=26214400` are added. New counters: `imap_append_commands`, `imap_copy_commands`, `imap_move_commands` and `imap_expunge_commands`.
- **Not in it, honestly:**
  - The limits slice (command rates, connections per account and per address) and the client-quirks regression set are part 4 (#421).
  - MULTIAPPEND, CONDSTORE/QRESYNC, BINARY, ESEARCH and NOTIFY are not offered. IDLE polls the store every 2 seconds; it is not woken by a delivery.
  - COPY of many large messages writes them one by one; a quota error part-way removes the copies, as above.
- **Live checks:** see the test status below.
- Dockerfile, production compose, `compose.local.yml` and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 17** (PR #49, merged into `develop` as `fcde482`, work item #419): IMAP, part 2 of 4, FETCH, SEARCH, flags and STORE. **A mail client can now read the messages in a folder, mark them and search them.**
- **FETCH and UID FETCH:**
  - FLAGS, UID, INTERNALDATE and RFC822.SIZE, plus the macros ALL, FAST and FULL.
  - ENVELOPE, BODYSTRUCTURE and BODY, from the MIME parser of slices 3 and 4.
  - `BODY[section]<partial>` and `BODY.PEEK[...]`. A section is the whole message, HEADER, TEXT, `HEADER.FIELDS (...)`, `HEADER.FIELDS.NOT (...)`, MIME, or part numbers through nested multiparts and attached messages.
  - RFC822, RFC822.HEADER and RFC822.TEXT.
  - Fetching a body without PEEK sets `\Seen` (not after EXAMINE) and reports the new FLAGS.
  - The data is streamed from the message file; a message is never read whole into memory.
- **STORE and UID STORE:** `FLAGS`, `+FLAGS` and `-FLAGS`, each with or without `.SILENT`, for the system flags and keywords.
  - A keyword keeps the spelling the folder already uses.
  - When the folder's keywords change, the client is told (`FLAGS` and `PERMANENTFLAGS`).
  - At most 32 keywords per message and 256 per folder (`NO [LIMIT]`).
  - `\Recent` and unknown system flags are refused.
- **SEARCH and UID SEARCH:** every RFC 3501 key, with `CHARSET UTF-8` and `CHARSET US-ASCII`.
  - Header keys match the raw value or its decoded RFC 2047 words.
  - BODY and TEXT search the decoded text parts, up to 4 MiB per message.
  - Dates compare calendar days.
  - Limits: 256 keys and a nesting depth of 16.
- **Sequence numbers** are those the client was told about. A number above them gets `BAD`; a UID that is not there is skipped. A message expunged meanwhile by another session is skipped until NOOP reports it.
- **Local live stack:** `compose.local.yml` has a new service `mk-mail-live` (profile `mailserver`).
  - It is mk-mail with its mailboxes from the control plane (`web-internal`), and the store on a tmpfs.
  - It publishes SMTP, IMAP and IMAPS on 127.0.0.1:2525, 1143 and 1993.
  - It uses a self-signed certificate from `var/dev-tls/` (git-ignored, made with openssl as the file describes).
  - The `mk-mail` service that `--go-image` checks is unchanged.
- **Not in it, honestly:**
  - COPY, MOVE, EXPUNGE, APPEND and IDLE (and their UID forms) answer `NO [CANNOT]`; they are part 3 (#420).
  - Flag changes made by another session are not pushed to an open session; that comes with IDLE.
  - CONDSTORE, BINARY and ESEARCH are not offered.
- **Live checks, done** (2026-12-05, approval #330, project `mailkern-live-419`, on this PC):
  - **Setup:** `web-internal` and `mk-mail-live` were started, then `mail:demo-setup example.com` was run. The check was a scripted client using Python's `imaplib` and `smtplib` with the self-signed certificate trusted. All 28 steps passed:
    - **SMTP:** two messages in on 127.0.0.1:2525, both delivered.
    - **IMAPS (1993):** the greeting, AUTH=PLAIN, a wrong login refused, LOGIN, LIST with the special-use folders, STATUS and SELECT.
    - **Reading:** SEARCH UNSEEN; FETCH of UID, FLAGS, RFC822.SIZE, INTERNALDATE, ENVELOPE and BODYSTRUCTURE; BODY.PEEK of a part, of HEADER.FIELDS and of the whole message (with our `Received` line and trace id).
    - **Flags:** `\Seen` left alone by PEEK and set by BODY[TEXT]; UID STORE of `\Flagged` and a keyword; STORE -FLAGS.SILENT.
    - **Searching:** UID SEARCH FLAGGED; SEARCH CHARSET UTF-8 on an encoded subject; SEARCH BODY.
    - **143:** STARTTLS and LOGINDISABLED before TLS, then STARTTLS, LOGIN and EXAMINE; BODY[1] under EXAMINE left the flags alone.
  - The daemon's log held no password, no error and no panic.
  - **Not done:** a run with a desktop mail client (Thunderbird and the like); that is the Demo item (#483).
- Dockerfile, production compose and `.github` are unchanged. `compose.local.yml` changed, which is allowed on its own since 2026-12-05. No module was added and nothing was deployed.

**The mail server, M1 slice 16** (PR #48, merged into `develop` as `286c156`, work item #418): IMAP, part 1 of 4, the connection, the login, the folder list and SELECT. **A mail client can connect to mk-mail over TLS, log in to a mailbox and see its folders and message counts.** It cannot read a message yet; that is #419.
- **The package `mailserver/internal/imapd`** (Go standard library only):
  - **Connections:** 143 with STARTTLS and 993 with implicit TLS, TLS 1.2 at least. Before TLS the server answers `LOGINDISABLED` and refuses a password with `NO [PRIVACYREQUIRED]`. A command pipelined after STARTTLS ends the session (no injected commands).
  - **Logins:** LOGIN and AUTHENTICATE PLAIN (with SASL-IR, a continuation and `*` to cancel), from the mailbox file or the control plane (`/internal/v1/auth`, protocol `imap`).
    - A wrong login gets `[AUTHENTICATIONFAILED]` after a one-second wait.
    - Three failures end the session; ten from one address in ten minutes block that address's logins for the window.
    - A paused mailbox or suspended tenant gets `[AUTHORIZATIONFAILED]`; an unreachable control plane gets `[UNAVAILABLE]`.
    - No password and no failed user name is ever logged.
  - **Commands:** CAPABILITY, NOOP, CHECK, LOGOUT, ID, ENABLE, NAMESPACE, LIST and LSUB (with `\HasChildren` and SPECIAL-USE), STATUS, SELECT, EXAMINE, CREATE, DELETE, RENAME, SUBSCRIBE, UNSUBSCRIBE, CLOSE and UNSELECT. Folder names are modified UTF-7 on the wire; decoding is strict.
    - NOOP and CHECK report new messages (`EXISTS`) and messages removed by another session (`EXPUNGE`).
    - CLOSE removes the messages flagged `\Deleted`, but not after EXAMINE.
  - **Limits:** 64 KiB per command with its literals, 4 KiB per non-synchronising literal (LITERAL-), 1000 connections, 20 per address and 60 new ones a minute, 20 errors per session, two minutes to log in, 30 minutes idle.
- **mk-mail:** `MK_MAIL_IMAP_ADDR` (143) and `MK_MAIL_IMAPS_ADDR` (993), both off unless set, with `MK_MAIL_TLS_CERT_FILE` and `MK_MAIL_TLS_KEY_FILE`. IMAP serves the same store the delivery writes to. It needs SMTP on, the mailbox file or the control plane, and the certificate; without them the daemon does not start. `/healthz` lists the IMAP listeners.
- **Not in it, honestly:**
  - FETCH, UID, SEARCH, STORE, EXPUNGE, COPY, MOVE, APPEND and IDLE answer `NO [CANNOT]`. They are parts 2 to 4 (#419 to #421).
  - No port is published and no compose file sets the IMAP addresses or a certificate.
  - I did not connect a real mail client. The tests use a scripted client over TLS against the real daemon, with a test certificate.
- Dockerfile, compose and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 15** (PR #47, merged into `develop` as `6b7b3f9`, work item #417): mail domains and mailboxes as resources, part 2 of 2. **A tenant's mail domains and mailboxes are managed in the API, MCP and the admin UI, and one command sets up the demo.**
- **API and MCP:** `mail_domains.*` under `/v1/tenants/{tenant}/mail-domains` and `mailboxes.*` under `/v1/tenants/{tenant}/mailboxes`, each with the full lifecycle (list, create, get, update, delete, restore, the permanent-delete preview, delete permanently). 14 MCP tools; the previews have none.
  - New scopes `mail_domains:read|write|delete` and `mailboxes:read|write|delete`. Owners hold all six; members and viewers read.
  - A mailbox takes its address, password, quota (`bytes`, `messages`), protocols and state (`active` or `paused`). The password is write-only: it is stored as an Argon2id hash and is never returned or audited. The audit only records that it changed.
  - A live domain or address belongs to one tenant only (`409 domain_taken`, `address_taken`, `restore_conflict`).
  - Soft-deleting a domain stops its mail and logins until it is restored. Erasing a domain is blocked while it has live mailboxes. Erasing a mailbox leaves its messages in mk-mail's store; the preview says so.
- **Admin UI:** the tabs "Mail domains" and "Mailboxes" for each tenant, with the list, create, edit, delete, restore and delete-permanently pages. A password is never shown, and leaving it empty on edit keeps it.
- **The tenant's erase** now counts its mail domains and mailboxes. This was the open point from #416.
- **The demo setup:** `php bin/mailkern mail:demo-setup DOMAIN ["TENANT NAME"] [MAILBOX ...]`.
  - It makes the tenant (default `MailKern`), the domain given and two mailboxes (default `demo1` and `demo2`).
  - New mailboxes get generated passwords, printed once and stored only as hashes.
  - Running it again reuses what exists and prints no password.
- **Not in it, honestly:**
  - mk-mail sees a change when its cache entry expires: a mailbox after up to 60 s, a login after up to 5 minutes. The change feed comes later.
  - Messages of an erased mailbox stay on disk until the mail server's erasure call (a later slice).
  - Production still does not serve port 8081 (owner's approval).
  - I did not run the demo setup against the local stack. It is tested through the same services in the test database.
- Dockerfile, production compose and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 14** (PR #46, merged into `develop` as `f2322a0`, work item #416): the internal API `/internal/v1`, part 1 of 2. **mk-mail can take its mailboxes from the PHP control plane** instead of the mailbox file.
- **Data:** the tables `mail_domains` and `mailboxes` (migration `0020`).
  - Each tenant and mailbox has a store id that names its directory in mk-mail's store.
  - Mailbox passwords are Argon2id hashes. Quotas and allowed protocols are kept per mailbox.
  - A live domain or address belongs to one tenant only.
- **The internal API** (`src/MailServer/InternalApi.php`, `openapi/internal.yaml`): the login check, the recipient lookup and the domain lookup.
  - It answers only on its own port (8081) and only with the service token. On the public port, `/internal/` does not exist.
  - Refusals never repeat a password. An unknown address and a wrong password get the same answer.
- **The Go client** (`mailserver/internal/controlplane`) caches in memory for the times of the design.
  - While the control plane is down, a known mailbox keeps receiving and a known login keeps working for up to an hour; anything new gets `451`.
  - `mk-mail` uses it with `MK_MAIL_CONTROL_PLANE_URL` and `MAILSERVER_SERVICE_TOKEN`.
- **Not in it, honestly:**
  - **Production does not serve port 8081 yet.** That is a Dockerfile and nginx change and waits for the owner's approval. Locally, `compose.local.yml` has a `web-internal` service for it (profile `mailserver`, not published).
  - The resources, MCP tools and screens for mail domains and mailboxes, and the demo setup, are #417.
  - The change feed, usage, aliases and app passwords come later.
  - I did not run the Go client against the real PHP server over HTTP. Both are tested against the same example answers and the same contract, and the PHP kernel is tested with the port and token. Starting the local stack for a live check was refused by this machine's command guard.
- Dockerfile, production compose and `.github` are unchanged. No module was added and nothing was deployed.

**The mail server, M1 slice 7** (PR #45, merged into `develop` as `c6c76bc`, work item #409): the mail store, part 3 of 3. **The store is complete for M1.**
- **Quotas** per mailbox, in bytes and messages, from the mailbox file (`quota`, or `default_quota`). The usage is summed from the folders' indexes and kept current. A full mailbox gets `452 4.2.2` at RCPT; a copy that does not fit waits in the spool; an append (IMAP APPEND later) gets `store.ErrOverQuota`.
- **Tenant isolation on disk:** no link is followed anywhere along a mailbox's path or at its index files; tests make such links between two tenants.
- **The crash test across processes** (MAILSERVER.md section 9): the delivery is killed with SIGKILL a hundred times inside its work; afterwards every message is in each of its mailboxes exactly once and whole, and nothing is left in the spool or `tmp/`.
- **Not in it, honestly:** the tenant's total cap (with the control plane, #416), the bounce after three days for mail that stays over quota (outbound slices). A folder whose index is damaged is not counted in the usage.
- No Dockerfile, compose or `.github` change, no port, no module, nothing deployed.

**The mail server, M1 slice 6** (PR #44, merged into `develop` as `ab9845a`, work item #408): the mail store, part 2 of 3, the folders and their journaled index. Decision D1 was answered by Nexus for the owner under his overnight delegation: our own files (#487). **A delivered message is now in INBOX with a UID**; no mail client can read it until IMAP (#418 onwards).
- **Folders:** `folders.json` per mailbox, with INBOX, Sent, Drafts, Trash, Junk and Archive and their special-use roles. Folders can be created (with parents), renamed (with children), deleted (with their files) and subscribed. Names are data, never paths.
- **The index:** a journal per folder of `header`, `append`, `flags` and `expunge` records, each framed with its length and a CRC-32C. Snapshots come past 10,000 records or 4 MiB. A torn last record is dropped; other damage stops that folder alone, with an alarm.
- **UIDs, UIDVALIDITY and modseq:** UIDVALIDITY is never repeated in a mailbox, UIDNEXT only grows, and modseq is per folder. Expunge removes the file at once and keeps the UIDs as ranges.
- **Delivery** records each copy with its spool reference: no duplicate after a crash, and a file without its record gets one.
- **The answer on Argon2id** (question 370): decide before the production deploy; PBKDF2 stays until then.
- No Dockerfile, compose or `.github` change, no port, no module, nothing deployed.

**The mail server, M1 slice 5** (PR #43, merged into `develop` as `8ffeadf`, work item #407): the mail store, part 1 of 3. **Mail now reaches a mailbox**: with a mailbox file (`MK_MAIL_MAILBOXES`), a message accepted on port 25 is copied from the spool into each recipient's mailbox, durably, and then removed from the spool.
- **`mailserver/internal/store`:** one file per message under a directory per tenant and mailbox; every path from `store.Path`, from ids only. A copy is written to `tmp/`, fsynced, renamed into place and its directory fsynced, so it is whole or absent.
- **`mailserver/internal/delivery`:** the worker. It prepends `Return-Path` and `Received` with the trace id and checks the size and SHA-256 against the spool envelope. It removes the spool entry only after every copy. After a crash nothing is duplicated or lost, because a copy's blob id comes from the spool id and the mailbox. What cannot be delivered now waits in the spool, with pauses from 1 to 30 minutes.
- **The mailbox file** (`mailserver/internal/directory`) stands in for the control-plane lookup until #417: addresses, store ids and password hashes. Plaintext is refused. Unknown addresses in its domains get `550 5.1.1`.
- **Password hashes** (`mailserver/internal/passhash`): PBKDF2-HMAC-SHA-256 from the standard library (600,000 iterations), behind a small interface. **The design's Argon2id is a module**; it is asked through Nexus (default no), and until the answer PBKDF2 stays.
- **`mk-admin`:** `hash-password` (password on standard input), `new-id`, `check-mailboxes FILE`.
- No Dockerfile, compose or `.github` change, no port, no module, nothing deployed.

**The mail server, M1 slice 4** (PR #42, merged into `develop` as `74259a0`, work item #406): the MIME parser, part 2 of 2. **Still not called on received mail**: that is M1.9. `mk-admin parse FILE` shows the new fields and defects.
- **Bodies:** base64 and quoted-printable are decoded streaming during the parse, to name `bad_base64`, `bad_base64_padding`, `bad_quoted_printable`, `eight_bit_in_seven_bit` and `bad_charset_bytes`; nothing decoded is kept. `DecodeBody` and `DecodeText` decode one part on demand into a buffer bounded by the caller (at most 50 MiB). The decoders are our own; the standard library's encoders are their oracles in the tests and the fuzz target.
- **Attached messages:** a `message/rfc822` or `message/global` part has the attached message's root as its child, one level deeper, within the depth and part limits. Its headers are read on demand (`ParseHeaders`), so a parse stays within 1 MiB of allocation (25 MiB and 500 parts: about 0.6 MiB).
- **For IMAP:** `Envelope` and `BodyStructure` give the `ENVELOPE` and `BODYSTRUCTURE` data of the top level and of every attached message, with line counts and the MIME fields Content-ID, -Description, -MD5, -Language and -Location. Writing them in IMAP syntax is for the IMAP slices.
- **Address bounds:** 1,000 kept per field, 5,000 per message, the rest checked and counted.
- No Dockerfile, compose or `.github` change, no port, no module, nothing deployed.

**The mail server, M1 slice 3** (PR #41, merged into `develop` as `cabcc0a`, work item #405): the MIME parser, part 1 of 2. A person can try it with `mk-admin parse FILE`.
- **`mailserver/internal/mimeparse`** reads a message file line by line with a fixed buffer and returns a description, not a copy: the header block and body of every part as byte ranges in the file.
  - **The header section:** unfolding, field syntax, and the limits of `docs/MAILSERVER.md` section 4 (1 MiB, 1,000 fields, 64 KiB per unfolded field), each a setting with a ceiling. Beyond a limit, or with a NUL in a header, the parse returns a refusal for `554 5.6.0`.
  - **The fields the rules need:** Date, Message-ID, From (all addresses, the count of From fields), Sender, Reply-To, To, Cc, Subject, MIME-Version, and per part Content-Type, Content-Disposition (with RFC 2231) and Content-Transfer-Encoding. A list that does not parse keeps its raw value and is marked. Encoded words are decoded into a 16 KiB buffer, the raw text kept.
  - **The part tree:** exact boundary matching, depth 10, 500 parts.
  - **Named defects** with part, position and count, for the rules of M1.9: `duplicate_from`, `bad_boundary`, `unterminated_multipart`, `header_too_long` and the rest of the list in `defect.go`. Nothing is repaired silently.
  - Our own code except `net/mail.ParseDate`; the package comment says why for each standard-library parser left out.
- No Dockerfile, compose or `.github` change, no port, no module, nothing deployed.

**The mail server, M1 slice 2** (PR #40, merged into `develop` as `7316905`, work item #404): the inbound spool. **An accepted message is on disk, not yet in a mailbox.** The `250` comes only after the message and its envelope are fsynced. Mailboxes are M1.5; until then messages stay in `spool/inbound/`.
- **`mailserver/internal/spool`** is the SMTP server's `Deliverer`, replacing the stub that answered `451 4.3.0`.
  - **The write order:** the message streams into `tmp/<id>.eml`, then is fsynced; the envelope goes to `tmp/<id>.env` and is fsynced; the message is renamed and the directory fsynced; the envelope is renamed and the directory fsynced. Only then is the `250` sent.
  - **The envelope:** recipients, sender, trace ids, received time, size, SHA-256, and a `verdict` that is always `accept` until M1.9.
  - **Ids and modes:** ids are 128 random bits; files are 0600 and the directories 0700.
  - **The cap:** in bytes and files, answering `452 4.3.1` before DATA, with an alarm at 80 %. Disk-full and write errors answer `451 4.3.0` and leave nothing behind.
  - **Replay on start:** interrupted writes are dropped, complete entries kept, and entries older than the age alarm (15 min) reported, not deleted.
  - **Settings with ceilings:** `MK_MAIL_SPOOL_DIR`, `_MAX_BYTES`, `_MAX_FILES` and `_AGE_ALARM`.
- **`/healthz`** reports the spool: state, files, bytes, the oldest age and the alarm.
- **In the container the spool is unavailable**, because the image has no data volume yet (it comes with the deploy slice). There SMTP answers `451 4.3.0` and `/healthz` says why. No Dockerfile, compose or `.github` change, no port, no module, nothing deployed.

**The mail server, M1 slice 1** (PR #39, merged into `develop` as `c202c6e`, work item #403): SMTP receive in `mk-mail`.
- **`mailserver/internal/smtpd`:**
  - **Commands:** EHLO/HELO, MAIL, RCPT, DATA, RSET, NOOP, QUIT, VRFY (`252`) and HELP, with `PIPELINING`, `SIZE`, `8BITMIME` and `ENHANCEDSTATUSCODES`. STARTTLS is offered only when a TLS config is set, and never below TLS 1.2.
  - **Strict parsing:** command lines up to 512 bytes and text lines up to 1000; RFC 5321 paths; exact dot-stuffing. A bare CR or LF ends the session with `521`.
  - **No open relay:** source routes, `%` routes, `!` paths, quoted local parts, address literals and other domains are refused with `550 5.7.1`.
  - **Limits:** connections in total, per source and per minute; commands, messages and recipients; size; the idle, DATA and session times; a tarpit, then a drop. Each limit is a setting with a ceiling, and every refusal is counted.
- **`mailserver/internal/traceid`:** a trace id for each connection when it is accepted, in every log line and in the reply to DATA.
- **`mk-mail`** listens for SMTP on `:25` inside the container (`MK_MAIL_SMTP_ADDR`; `off` turns it off). It takes the local domains from `MK_MAIL_SMTP_DOMAINS` until the control plane answers; with none, every recipient gets `451 4.3.0`. `/healthz` lists `smtp`.
- **Not changed:** no Dockerfile, compose or `.github` change, no port published, no Go module, nothing deployed. No decision (D1 to D5) was needed.

**The mail server, M0 slice 4** (PR #38, merged into `develop` as `a470f33`, work item #402): CI for Go, fuzzing, and the pre-push hook. With it, M0 is complete; `docs/MAILSERVER.md`, section 7, "M0 status", says what is in place and what is not.
- **`.github/workflows/go.yml`** runs `php bin/test --go` on pull requests (not those that change only docs or Markdown) and by hand. A newer run on the same ref cancels the older. It uses only `actions/checkout@v4`, as `ci.yml` does, and the runner's own PHP.
- **`.github/workflows/go-fuzz.yml`** runs nightly at 02:17 UTC and by hand, never on pull requests:
  - `php bin/test --go-fuzz-targets` lists the targets with `go test -list`;
  - one matrix job per target runs `php bin/test --go-fuzz <package> <target> 30`;
  - a failing input is kept as an artifact for 30 days, through `actions/upload-artifact` v7.0.2 pinned by commit (question 355).
- **`.githooks/pre-push`**, the repository's first hook, runs `bin/pre-push` (`Testing\PrePushGoCheck`): `gofmt -l` and `go vet` on the Go packages changed since `origin/develop`.
  - Without Go it prints "Go checks skipped: go not installed" and lets the push go.
  - It never blocks on a check it could not run, or on a failure that is already there on `origin/develop`.
  - It is off until a clone runs `git config core.hooksPath .githooks`.
- **Not changed:** no image, no port, no Go module, nothing deployed.

**The mail server, M0 slice 3** (PR #37, merged into `develop` as `3965452`, work item #401): the mail server's image and its local compose services.
- **`mailserver/Dockerfile`** has three stages:
  - **`toolchain`:** the approved Go image, by tag and digest, the only place it is named.
  - **`build`:** static, no cgo, nothing downloaded.
  - **`runtime`:** `scratch` with only `mk-mail`, `mk-admin`, the CA bundle and a passwd line. It runs as uid 10001 and checks its own health with `/mk-mail healthcheck`.
- **`compose.local.yml`, profile `mailserver`:**
  - `tests-go`, with no network and the module read-only;
  - `mk-mail`, with a read-only root filesystem, every capability dropped, `no-new-privileges`, and only its internal port 8025, never published.
- **`php bin/test --go`** now runs in `tests-go`, in a project of its own that is removed afterwards.
- **`php bin/test --go-image`** builds `mk-mail`, starts it, and checks the running container: healthy, uid 10001, read-only, no capabilities, no shell, no published port.
- **Not changed:** the production `docker-compose.yml`. Nothing is deployed.

**The mail server, M0 slice 2** (PR #36, merged into `develop` as `4e44eac`, work item #400): the Go test guard.
- **`php bin/test --go`** runs the Go tests in the pinned official Go image, with no network and the module read-only. It prints each package's result and the output of every failed test, then the verdict line.
- **It fails** on:
  - a run with no package result, or a package left without one (a killed run);
  - a build failure;
  - a failing, panicking or exiting test;
  - zero tests while test files exist;
  - a non-zero exit.
- **The verdict line** of every run now ends `skipped=<n> reason=…`. The mail server's specification reads `tests=18 assertions=0 skipped=18`. Older lines without the field still parse.
- **Nothing breaks.** The CI workflow greps only `status=passed`, and the merge gate reads only the exit code and a `NO TESTS RAN` line.
- **For the gate to run the Go tests,** its table (`scripts/coding-agents.py`, Nexus's code) needs `php bin/test --go` next to `php bin/test`.
- No Dockerfile, compose or CI change.

**The mail server, M0 slice 1** (PR #35, merged into `develop` as `a7a79c4`, work item #399): the Go module and the two binaries.
- **The module:** `mailserver/`, Go 1.27.4, standard library only.
- **`mk-mail`** serves `/healthz` on its internal port (`:8025` by default, never published). It answers GET and HEAD, refuses other methods with 405 and other paths with 404, has timeouts and an 8 KiB header limit, and stops cleanly on SIGTERM. It has `healthcheck` and `version`.
- **`mk-admin`** has `version` and `help`. Its store commands come with the store in M1.
- **`DEPENDENCIES.md`** is empty, and `go test` fails when `go.mod` or `go.sum` names a module it does not list.
- **Tests:** 28 Go tests and two fuzz targets.
- **Not in this PR:** no mail listener, no Dockerfile, no compose, no CI, and no PHP change. Slices 2 to 4 of M0 follow, one at a time.

**Mailkern's own mail server: the design and the specification** (PR #34, merged into `develop` as `0f8c243`, work item #377). The owner's direction: a complete mail server, with Go for SMTP, IMAP, POP3 and JMAP, PHP for the control plane, and SES only for sending. Nothing from Stalwart is used or run.
- **`docs/MAILSERVER.md`** covers:
  - the principles every later pull request is held to;
  - one Go daemon (`mk-mail`) and an admin tool, with the reasons for not having five;
  - the internal API to PHP, and what happens when PHP is down;
  - the mail store: a file per message, with an index per folder that we write;
  - the mail trace, the spam and authentication pipeline, and outbound through the existing sending path (Haraka is replaced and removed at M2);
  - operations: Hetzner's port-25 block on Cloud servers, Coolify host ports and the 502 trap, our own ACME client;
  - milestones M0 to M8 at about 80 to 110 slices, the risks, and twelve owner decisions (D1 to D12).
- **`docs/PLAN.md` section 14** says where this contradicts the plan.
- **The end-to-end specification** is `tests/MailserverE2e`: 18 tests, all skipped, each naming its milestone (`php bin/test --testsuite mailserver-e2e`, not in the default run). `Architecture\MailserverSpecTest` keeps the suite and the document's table in step.
- **What is not in this pull request:** server code, a Go module, an image, a port, or a compose, Dockerfile or CI change. Nothing on the server.
- **Before M0 starts,** Nexus brings the document to the owner.

**The live SES check script** (PR #33, merged into `develop` as `0b99a3e`, work item #21, plan decision 3). The owner set up the SES side on 2026-12-05 ("ses is done. run the test.").
- **What it is:** `bin/ses-live-check` is the script Nexus runs from the owner's machine against production. It uses a Mailkern API key the owner keeps in a local file. The agent never gets a credential and never calls AWS.
- **What it does, through the public API only:**
  - reads the SES connection's state (`sandbox` or `ready` can send; anything else stops with the reason);
  - checks the quota, the daily limit and that no recipient is already suppressed;
  - sends exactly four messages: to SES's success, bounce and complaint simulator addresses and to the owner's own verified address;
  - polls until each ends, at most 10 minutes;
  - checks the final states, the SES message ids in the ledger and the timeline, the suppressions feedback made, webhook deliveries (skipped without an endpoint), the audit trail and the usage counts.
- **The report:** one line per check, on screen and as markdown with `--report`. It shows the exact API answer for each failure, and how to release the suppressions the run caused. The run deletes nothing.
- **Safety:**
  - The key is read only from a file; a file others can read is refused where there are permissions.
  - The key is never printed, and every address but the simulator ones is masked.
  - It sends only to the hard-coded allowlist plus `--to`, never more than four messages, and asks nothing interactively.
- **Footprint:** it needs PHP 8.4+ with openssl and nothing else (its own autoloader for `src/LiveCheck/`). No new package; no compose, Dockerfile or CI change; no release. README, "Live SES check".

**Earlier the same day (daily run):** phase 1's slices are all built and released. What is left needs the owner's decisions:
- SMTP go-live, #369;
- the licence, #14;
- running this check, now in Nexus's hands.

The set-password link removal (Next, item 3) is not due before 2026-12-07 08:00 UTC. `main` and `develop` hold the same code apart from this pull request.

**Release #368** (`develop → main`: slice 11, PR #31) is merged into `main` as `61db9b7`, on the owner's word ("release mailkern smtp"). At 05:00 UTC `/healthz` answered `ok` at `0019_audit_usage_retention` with nothing pending: the release has no migration. The `smtp` container runs inert, with no certificate, no STARTTLS, no AUTH and no host port, so it takes no mail until #369. Nexus does the post-deploy checks, including Coolify's proxy port label for `web` (8080).

**Slice 11, SMTP intake** is merged into `develop` as `986ba23` (PR #30, work item #25; the owner approved compose changes on 2026-12-04, and Nexus set the terms under the overnight delegation). Apps and mail clients send by SMTP submission: port 587, STARTTLS, an API key with the new scope `smtp:send` as the password. Haraka 3.4.2 runs in its own `smtp` container and keeps no queue. It asks the API whether the key may sign in (`POST /v1/smtp/auth`) and hands each message with its envelope to `POST /v1/smtp/messages`. It answers `250` only once Mailkern stored the message, `550` with the reason for a refusal, and `450` (try again later) when the API is down or the tenant may not send now. A tenant's *SMTP* tab shows the settings and the keys that can sign in. **Production does not change**: `docker-compose.yml` gains the `smtp` service with a TCP health check on 587 and **no host port**, and without a certificate it offers no AUTH, so it takes no mail. Publishing 587 is the owner's decision. New runtime dependencies, approved by Nexus (question 330): Haraka 3.4.2, an override of `tar` to 8.0.2 and `node:24.23.0-alpine3.25`; `npm audit` reports 0 vulnerabilities. It touched the compose files, so it merged on approval #288, not the standing auto-merge.

**Release #363** (`develop → main`: slice 12, #334, slice 13, #291, #304, #345 and #290, PR #29) is merged into `main` as `6b43cf8` and live: production is at `0019_audit_usage_retention`.

**Pass PUBLIC_URL to the worker** is merged into `develop` as `431134e` (PR #28, work item #290; the owner approved the compose change on 2026-12-04). Both compose files now pass `PUBLIC_URL`, empty by default, to `web`, `worker` and `scheduler`. Once it is set in Coolify to the app's domain, the scheduled check of an SES connection subscribes its feedback topic too, not only *Check now*. No code change.

**Audit events and daily usage counts kept 30 days** is merged into `develop` as `1e1f95f` (PR #27, work item #345, the owner's decision of 2026-12-04). They were kept until a tenant was erased. Now the hourly retention job deletes them after 30 days, or after the tenant's own longer setting (`audit_days`, `usage_days`, 30 to 3,650 days, inherited from a parent). It works in batches, through one dedicated path that nothing else in the app has, and it never deletes inside 30 days. Each purge leaves an audit record with counts only, kept for a year. The usage page and `GET /v1/usage` show only the kept days and say from when (`retained_since`), with no zeros for the days that are gone. Erasing a tenant still erases everything at once. The plan's decisions 10 and 11 now say so. No new dependency, no compose change.

**Tell the owners when a webhook endpoint is disabled** is merged into `develop` as `27e366b` (PR #26, work item #304). When Mailkern disables an endpoint after its failure streak, the tenant's owners get a notice: a banner on every page of the tenant until someone dismisses it or the endpoint is resumed or deleted, an audit event, and the notices API and MCP tools. They also get an e-mail, but only when the tenant's own sending is set up: it goes through the tenant's own SES from `notices@` its verified domain and counts like any of its messages. Neither the notice nor the e-mail holds the endpoint's URL, and the e-mail has no link. No new dependency, no compose change.

**Suppress an address after repeated soft bounces** is merged into `develop` as `7664565` (PR #25, work item #291). An address that soft-bounced on 3 different UTC days within 14 days, with no delivery to it in between, is suppressed in the tenant as *Repeated soft bounces* (reason `soft_bounced`, source `feedback`), through the same suppression list as hard bounces. Days rather than bounces are counted, so a one-day burst does not suppress, and releasing the suppression starts the count again. The rule is a per-tenant setting (`soft_bounces`), set like retention: operators on any tenant, a parent on its children, a child without its own keeps its parent's. No new dependency, no compose change.

**`develop` and `main` hold the same code** since release #368 (PR #31).

**Slice 13, retention** is merged into `develop` as `342badf` (PR #24, work item #27, with #303). Every hour the worker purges, tenant by tenant, what the tenant's retention says is old enough: message bodies after 3 days and the ledger after 30 by default (decision 10's proposal), or the tenant's own setting. Operators set it on any tenant, a parent on its children; a child without its own keeps its parent's. When only bodies expire the ledger stays; webhook deliveries go with the ledger (#303). Nothing queued, held, being sent or still pending is touched; each purge is bounded, can run again without harm, and is recorded as `tenant.retention_purged` with counts only. No new dependency, no compose change.

**Operators create users with the password as text, and view as them** is merged into `develop` as `4782b5a` (PR #23, work item #334, the owner's request with full impersonation, question 282). A platform operator creates a user and gets the password as text once, with copy buttons, a ready invitation and **Check sign-in**: no link and no e-mail. Every operator-made password must be replaced at the first sign-in. *View as* signs the operator's browser in as a user who is not an operator, for 30 minutes at most, with a banner and *Return to my account* on every page. The operator may act as the user, recorded as "operator as user", but cannot change the user's password, e-mail address, profile, sessions or API keys, and cannot send mail as them. Start and end are audit events. No new dependency.

**Release #329** (`develop → main`, slices 8 to 10, PR #22) is merged into `main` as `a462f1c`.

**Slice 12, parent tenants** is merged into `develop` as `d60e651` (PR #21, work item #26). A top-level tenant runs child tenants, one level deep, with its own API keys and people: create, edit, suspend, delete, restore and erase them (`/v1/tenants/{tenant}/children`, the `child_tenants_*` MCP tools, a *Child tenants* tab), and work inside each child (its keys, connections, domains, members, messages, usage and audit) with the scopes and roles held in the parent. A child sees only itself. The parent's daily limit covers the family; a suspended or deleted parent stops its children's sending, stated in section 5 of the plan. No new dependency. Slice 11 (SMTP) is skipped on purpose: it touches the compose files and waits for the owner.

**Slice 10, usage** is merged into `develop` as `85d9dfa` (PR #20, work item #24). What each tenant used, by UTC day and metric (messages accepted, delivered, hard-bounced and complained about, API requests, SMTP messages), counted from the ledger once per message and read through `GET /v1/usage`, the MCP tool `usage_list`, a *Usage* tab per tenant, a *Usage* page for operators and a sidebar box. A daily message limit per tenant, set by operators on the tenant: over it, messages are held with the reason shown and go out the next day; none is dropped. No new dependency.

**Slice 9, webhook endpoints and deliveries** is merged into `develop` as `01e96ca` (PR #19, work item #23). A tenant's endpoints receive signed events about its messages (sends, deliveries, bounces, complaints, rejects and more) through an outbox, retried with backoff; failing endpoints are disabled, deliveries are kept append-only and can be redelivered, and an SSRF guard keeps URLs public. Full lifecycle in the API, MCP and a *Webhooks* tab. PHP's curl extension, no new dependency (the owner's answer to question #269).

**Slice 8, feedback ingestion** is merged into `develop` as `06ff1cd` (PR #18).

**Release #17** (`develop → main`) is merged into `main` as `3e49e87`.

**Add member shows an initial password** is merged into `develop` as `8722e6e` (PR #16, work item #33, the owner's fix). *Add member* for an unknown address now creates the account with a generated initial password, shown once in the API, MCP and an in-app modal with copy buttons and a ready invitation text. The person must choose their own password at the first sign-in. No new set-password links are issued. The form and the answer stay in the modal, and the list behind does not move (measured in the browser proof). No new dependency.

**Slice 7, messages and the ledger** is merged into `develop` as `06e065e` (PR #15).

**Release #14** (`develop → main`) is merged into `main` as `f2860e3`. PR #15's progress note did not record this.

**Slice 6, suppressions** is merged into `develop` as `31cb3b0` (PR #13).

**Slice 5, sending domains and DNS records** is merged into `develop` as `32b8c11` (PR #12).

**Slice 4, SES connections** is merged into `develop` as `487d609` (PR #11).

**Add member creates the account** is merged into `develop` as `2f9ab72` (PR #10).

Release #9 (`develop → main`: the row menu fix and the `bin/test` fix) is merged as `e8c0313` and deployed; `/healthz` answered 200 after it. The `bin/test` fix was merged into `develop` as `a8634a6` (PR #8).

## Done

- **Slice 0** (PR #1, merged as `87291d4`): the first plan, the skeleton, `bin/test` with the summary guard.
- **Slice 0b** (PR #2, merged into `develop` as `9e7c13c`): the plan to the quality bar, the image and both stacks, `GET /healthz`, migrations 0001 and 0002, the job queue with worker and scheduler. 54 tests.
- **Release PR #3** (`develop → main`), merged 2026-12-03.
- **Decision 12** (database backups to the Hetzner Storage Box through the host backup), in the README and the plan.
- **Slice 1a** (PR #4, merged into `develop` as `89e4077`): the kernel (`APP_KEY`, router, OpenAPI loader and schema validator, `Api\Api`, the shared resource SQL, problem responses, audit trail, deletion previews with confirmation tokens, MCP on stdio and HTTP, the UI shell with kebab menus and modals); users and sessions, tenants, API keys with scopes, audit events; sign-in with CSRF and a failed sign-in limit; `bin/mailkern user:create-operator`. 200 tests.
- **Slice 2, memberships** (PR #5, merged into `develop` as `a51a001`; `docs/PLAN.md`, section 9):
  - **Resource:** `memberships` (migration `0004_memberships.sql`), one live membership per tenant and person, foreign keys to tenants and users that cascade.
  - **Every layer:**
    - 8 new API operations under `/v1/tenants/{tenant}/members` (40 in all);
    - 7 new MCP tools, `members_*` (36 in all): the preview is returned by `members_delete_permanently` without a token;
    - UI *Members* per tenant, with the list, the add and role forms, and the kebab modals for delete, restore and delete permanently.
  - **Roles:** `owner` (every scope), `member` (API keys without delete, audit, member list), `viewer` (read only). New scopes `members:read`, `members:write`, `members:delete`, which keys can hold too.
  - **Rules:**
    - members are added by the e-mail address of an existing active user;
    - nobody grants, changes or removes a role whose scopes they do not hold in the tenant (`role_escalation`), so only owners and operators manage owners;
    - the last live owner can be neither removed nor demoted (`last_owner`);
    - restore is refused while another membership of the person is live (`restore_conflict`) or the tenant or the person is deleted (`parent_deleted`);
    - removing a membership or deleting the tenant ends access on the next request; restoring gives it back.
  - **Delete rules:** tenant and user hard delete cascade memberships and their previews count them; a membership has no children.
  - **Sending:** `Tenancy\SendingPolicy` decides whether a tenant may send (not when deleted or suspended); every tenant in the API shows it as `sending`.
  - **For members elsewhere:**
    - `GET /v1/me` lists their tenants, roles and scopes;
    - each tenant's audit log is open to members with `audit:read`, plus a new tenant audit page in the UI;
    - the sidebar lists their tenants, the profile shows *Your tenants*, sign-in lands them in their first tenant;
    - pages offer only the buttons their role allows.
  - **Departures from the plan, stated in section 9:**
    - no `TenantContext` class: `Actor` and `Access` already do that work;
    - `SendingPolicy` takes the tenant, not its id;
    - soft-deleting a person who is a last owner is not blocked.

- **First steps after a deploy** (merged with slice 2 in PR #5): a README section on why `/` and `/v1/…` answer 404 on the first release (it holds only `/healthz`), the steps from a fresh deploy to a first sign-in and a first API key, and which key or session is needed for what.
- **Release pull request #6** (`develop → main`, slices 1a and 2): merged into `main` as `460a046` and deployed.
- **The row menu fix, the owner's bug** (PR #7, merged into `develop` as `e3c03aa`):
  - **The bug:** on short lists the kebab menu opened inside the table's card, and a box with `overflow-x: auto` clips vertically too, so the menu was cut off and the card grew scrollbars.
  - **The fix, on every list with a row menu** (tenants, API keys, users, members, your sessions, a user's sessions, and both tabs of each): the row keeps only its button. Every menu is rendered in `#kebab-layer` straight under `<body>`, and the open one is placed at a fixed position from its button, flipping above it or shifting sideways near the window's edge. The table keeps `overflow-x-auto` for wide tables on phones.
  - **Behaviour:** the destructive actions stay in the menu, behind in-app modals. New: Escape or Tab closes the menu and gives the focus back to the button; the arrow keys, Home and End move through the items; a click outside, scrolling the page or the table, and resizing close it; one menu is open at a time.
  - **Found by the browser proof and fixed too:** on phones every table page was wider than the screen and so showed zoomed out. A screen-reader label in the table head escaped the card because the card was not a positioned box; cards are now `relative`.
  - **Tests:**
    - the UI tests check every page they render: a row menu inside an element with an overflow rule, or outside `#kebab-layer`, fails the build (`AppTestCase::browser`, `Ui\RowMenuLayerTest` with 1, 3 and 20 rows, and a planted bad page that must fail);
    - the architecture test refuses a menu rendered outside the `menus` block, the old one-piece macro, and a menu that is not fixed;
    - the real-browser proof, `tests/Browser` (headless Chrome in Docker on throw-away data): 334 checks over 1, 3 and 20 rows at desktop and phone width, all passed; screenshots and reports in `docs/screenshots/2026-12-03-row-menus/`.
  - **Tests no longer collide:** `bin/test` now runs in a compose project of each checkout's own (`mailkern-test-<hash of the path>`) and stops it when the run ends. Before, the merge gate's checkout and this worktree shared the `mailkern-test` project: one run's clean-up stopped the other run's database, which broke the gate's run of PR #6 on 2026-12-03, and parallel runs deadlocked on the same database.
- **Every test run has a project of its own** (PR #8, merged into `develop` as `a8634a6`):
  - **Why:** the per-checkout name of PR #7 still let two runs in one checkout share a project. The release was refused three times because overlapping runs removed each other's MariaDB, Redis and network ("getaddrinfo for mariadb failed").
  - **Own name:** `bin/test` now names every run `mailkern-test-<8 random hex characters>`. It tears down only that project at the end, together with its volumes and the image built for it.
  - **Leftovers:** at its start a run removes the leftovers of crashed runs: only projects named `mailkern-test-…` whose containers are all over 30 minutes old and whose `tests` container no longer runs, and their orphaned volumes after 30 minutes.
  - **Full network pool:** when Docker has no network address range free (about 31 networks per machine, every project counted), the run waits and tries again every 15 seconds for up to 10 minutes.
  - **Code:** the rules are pure functions in `src/Testing/TestProject.php`, tested in `tests/Unit/TestProjectTest.php`. The summary guard and the last `MAILKERN-TESTS` line are unchanged.
- **Release #9** (`develop → main`, PRs #7 and #8): merged as `e8c0313` and deployed.
- **Add member creates the account** (PR #10, merged into `develop` as `2f9ab72`; `docs/PLAN.md`, section 3 "Flows" and section 9):
  - **The problem:** a tenant owner could only add people who already had an account, and only operators create accounts. So adding a colleague took an operator and a password chosen by someone else.
  - **Now:**
    - `POST /v1/tenants/{tenant}/members`, the tool `members_create` and the *Add member* form take `email`, `role` and `name`.
    - A live account is only attached: no link, and no detail about it.
    - An unknown address gets a plain account (never an operator) and the membership in one transaction. Both are audited, and if a step fails neither exists.
    - The answer carries a one-time set-password link, valid 72 hours and stored only as an HMAC under a key derived from `APP_KEY`. It is shown once, in the UI in an in-app modal with a copy button.
  - **The public page** `/set-password/{token}`:
    - it sets the first password under the usual rules and signs the person in;
    - unknown, expired, used or replaced links get one neutral message;
    - failed lookups are limited like sign-in, it sends no referrer, and its form is bound to a cookie of its own.
  - **New set-password link** (kebab action, `POST …/members/{member}/set-password-link`, the tool `members_set_password_link`): replaces the earlier link. It is refused (`409 account_in_use`) for an account that has a password, has signed in, is an operator or belongs to another tenant, so an owner never takes over an account in use.
  - **Members list:** *Invited, has not signed in* is shown as a badge under the address (`invited` in the API), with no extra column.
  - **No e-mail is sent;** the README and the plan say so. They also say that a returned link means the account is new, so whether an address has an account is still learnable by people who may add members, just less than before.
  - **Unchanged:** the model, one live membership per tenant and person, the last-owner rule, delete, restore and the cascades. Removing such a membership leaves the account (an operator deletes it on the Users page); erasing the user erases its link.
  - **Table** `password_tokens` (migration `0005`): a person's, not a tenant's, so it is on the architecture test's list with its reason. A used link is deleted at once, and the hourly prune job deletes expired ones.
  - **Found by the browser proof and fixed:** after a server error on the set-password form, the first click on the button did nothing. The error text vanished when the field lost focus and moved the button away. The field now carries `aria-invalid`, so the message updates while typing, as the other forms do.
  - **Real-browser proof** (`tests/Browser/add-member-proof.mjs`, headless Chrome in Docker on throw-away data): 36 checks at desktop and phone width, all passed. Screenshots are in `docs/screenshots/2026-12-03-add-member/`.
- **Slice 4, SES connections** (PR #11, merged into `develop` as `487d609`; `docs/PLAN.md`, section 9, and the README, "SES connections"):
  - **Resource:** `ses_connections` and `ses_quota_samples` (migration `0006`).
  - **Every layer:**
    - 9 new API operations under `/v1/tenants/{tenant}/ses-connections`, including `check`;
    - 8 new MCP tools, `ses_connections_*`;
    - UI: a *SES connections* tab per tenant, the create and edit forms with the IAM policy and *Copy policy*, a page per connection, and *Check now* from the row menu (in-app modal) and from that page.
  - **Scopes** `ses_connections:read`, `write` and `delete`: owners hold all three, members and viewers read.
  - **The key:** the secret access key is encrypted with a key derived from `APP_KEY` and bound to its connection. It is never returned, logged or audited.
  - **The check** runs on create, on *Check now* and every hour:
    - it checks the key with STS, reads the SES account (sandbox, sending enabled, quota, rate);
    - the first time, it creates the configuration set, SNS topic and event destination (`mailkern-…`) in the tenant's account;
    - it ends in one of seven states, each with a sentence saying what to do next;
    - an unreachable AWS keeps the state, and a change made during a check wins over it.
  - **Delete rules:** soft delete and restore (with name conflicts and a deleted tenant refused); a permanent delete with preview and confirmation removes the stored key and the quota readings; a tenant's permanent delete cascades its connections. What Mailkern created in AWS stays there; the README and the API say so.
  - **Dependency:** `aws/aws-sdk-php` 3.411.1 (Apache-2.0), owner's yes to question 249.
    - Trimmed by the SDK's Composer hook to `SesV2`, `Sns` and `Sts`: 5.8 MB, 446 services removed. `Sts` is kept beside the two named in the question, because it checks the key.
    - Composer resolved Guzzle 8.6.2, which the SDK allows; the question had said Guzzle 7.
    - `composer audit`: no advisories. No Dockerfile or compose change.
  - **No live call in any test:** AWS sits behind Mailkern's own `SesApi` interface. Tests use a recorded fake, the test environment refuses every AWS call, and the real adapter is tested on the SDK with an in-process handler. That handler checks that the calls pass the SDK's API models, are signed with the tenant's key in its region, and never carry the secret.
  - **`bin/proof`** (the owner's request after the add-member proof): the browser proofs run in a compose project of their own, `mailkern-proof-<8 hex>`, with named containers. They remove everything they started when they end, also on a failure or Ctrl+C, stop after 20 minutes, and clear what crashed proofs left after 30 minutes. Nothing without the prefix is touched.
  - **Real-browser proof** (`tests/Browser/ses-connections-proof.mjs`, run with `bin/proof`): 50 checks at desktop and phone width, all passed. Screenshots are in `docs/screenshots/2026-12-03-ses-connections/`.
- **Slice 5, sending domains and DNS records** (PR #12, merged into `develop` as `32b8c11`; `docs/PLAN.md`, section 9, and the README, "Sending domains"):
  - **Resource:** `sending_domains`, `dns_records`, and the API keys' domain restriction in `api_key_domains` (migration `0007`).
  - **Every layer:**
    - 9 new API operations under `/v1/tenants/{tenant}/domains`, including `check`;
    - 8 new MCP tools, `domains_*`;
    - UI: a *Domains* tab per tenant with the state and "X of 3 found" for DKIM; the create form picks one of the tenant's SES connections; a page per domain with the records to publish, a *Copy* button for each name and value, and each record's status; *Check now* from the row menu (in-app modal) and from that page; *Only the sending domains ticked below* on the API key form.
  - **Scopes** `domains:read`, `write` and `delete`: owners hold all three, members and viewers read.
  - **Records:** three DKIM CNAMEs (required), MAIL FROM MX and SPF, DMARC `p=none` (advised), HeySender's set. No SPF on the domain itself: SES sends with the MAIL FROM domain.
  - **The check** runs on create and on changes, on *Check now*, and on its own: every 10 minutes until verified, then hourly. It creates the SES identity if it is missing (also when deleted in the console), sets the MAIL FROM, looks up every record, and ends in `pending`, `verifying`, `verified` (SES and DNS agree) or `failing`, each with what to do next. An unreachable AWS or DNS keeps what was known; a change made during a check wins over it.
  - **The connection's side:** a new key or region on a connection starts its domains again; a connection cannot be erased while any domain uses it, deleted ones included.
  - **Delete rules:** soft delete and restore (name conflicts, a deleted tenant or connection refused); a permanent delete with preview and confirmation removes the records and takes the domain off every key's list, naming keys left with none; a tenant's permanent delete cascades its domains. The SES identity stays in AWS; the README and the API say so.
  - **No live call in any test:** DNS sits behind `Domains\Dns\DnsResolver` (the real one uses PHP's `dns_get_record`), the test environment refuses every lookup, and tests use a fake. SES goes through slice 4's `SesApi`. `Architecture\NoLiveCallsTest` holds both lines.
  - **Found by the browser proof and fixed:** on a phone the records table showed only its *Type* column; the names, values and *Copy* buttons were off to the side. Each record is now a block of its own on narrow screens, and the proof checks that every name, value and *Copy* button is inside the window.
  - **Real-browser proof** (`tests/Browser/domains-proof.mjs`, run with `bin/proof`): 58 checks at desktop and phone width, all passed. Screenshots are in `docs/screenshots/2026-12-03-domains/`.
- **Slice 6, suppressions** (PR #13, merged into `develop` as `31cb3b0`; `docs/PLAN.md`, section 9, and the README, "Suppressions"):
  - **Resource:** `suppressions` (migration `0008`). The address is stored as a keyed hash for lookup and encrypted for display, bound to its row, never in clear. It is suppressed once among a tenant's live rows; another tenant may suppress it too.
  - **Every layer:**
    - 10 new API operations under `/v1/tenants/{tenant}/suppressions`, including `import` and `export`;
    - 9 new MCP tools, `suppressions_*`;
    - UI: a *Suppressions* tab per tenant with the reason as a coloured badge; the create and edit forms (the address is fixed once suppressed); *Import CSV* (paste or choose a file, then a report of every skipped row) and *Export CSV* (a download) beside *Create suppression*.
  - **Scopes** `suppressions:read`, `write` and `delete`: owners hold all three, members suppress and import but cannot release, viewers read and export.
  - **`SuppressionList`** for slices 7 and 8: `hashOf`, `activeReasons` (a plain read, usable in the dispatcher's transaction) and `add`. In `add`, a stronger reason replaces a weaker one, it joins the caller's transaction, and it survives a concurrent insert.
  - **Import and export:** CSV with or without a header, `,` or `;`, quoted cells, other providers' reason words; up to 2 MB and 10,000 rows in one transaction. The export guards spreadsheet formulas and is read back by the import.
  - **Delete rules:** release (soft delete) and restore (refused while the address is suppressed again or the tenant is deleted); a permanent delete with preview and confirmation erases the address; a tenant's permanent delete cascades its suppressions. Audit events never hold the address.
  - **Copied from HeySender** (`7250b5e`): `LookupHasher` and `Shared\Email`. International domains are taken in their `xn--` form, as for sending domains: the image has no `intl` extension, and adding it would be a new dependency.
  - **Found by the browser proof and fixed:** with a sixth tab, the tenant tabs were wider than a phone screen, so every tenant page was too wide and a click in a row menu scrolled it shut. The tabs now wrap.
  - **Real-browser proof** (`tests/Browser/suppressions-proof.mjs`, run with `bin/proof`): 60 checks at desktop and phone width, all passed. Screenshots are in `docs/screenshots/2026-12-04-suppressions/`.
- **Slice 7, messages and the ledger** (PR #15, merged into `develop` as `06e065e`; `docs/PLAN.md`, section 9, and the README, "Sending messages"):
  - **Resource:** `messages`, `message_bodies`, `delivery_attempts`, `delivery_events`, `usage_daily` and `usage_subjects` (migration `0009`). The body and the recipient are encrypted and bound to their row; the recipient also has a keyed hash for lookup and suppression.
  - **Every layer:**
    - 11 new API operations under `/v1/tenants/{tenant}/messages`: `send`, `send_mime`, `list`, `get`, `update`, `timeline`, `cancel`, `delete`, `restore`, the preview and the permanent delete;
    - 10 new MCP tools, `messages_*` (every operation but the preview), with `idempotency_key` on the two sends;
    - UI: a *Messages* tab per tenant with a state filter; *Send message* (recipients one per line, tags as `name=value` lines); a page per message with its state, reason, error, facts and timeline; *Edit* and *Cancel sending* (in-app modal) while queued; delete, restore and delete permanently in the kebab menus.
  - **Sending:** `send` builds the MIME with HeySender's `MimeBuilder`; `send_mime` takes the caller's MIME, adds a missing `Message-ID` and `Date` and removes `Bcc`. Up to 50 recipients and 10 MB. A repeated `Idempotency-Key` returns the same submission; with a different request it is refused (`409 idempotency_conflict`). The from domain must be the tenant's, live and verified, and within a restricted key's domains. A suppressed recipient is recorded as `suppressed` and never queued. Each message and its job commit together.
  - **Delivery:** HeySender's dispatcher, adapted. It claims with a lease, holds while the tenant, connection, domain or quota does not allow sending, rechecks suppression inside the claim, takes platform, tenant and connection rate permits (70 % of SES's rate), calls SES (`SendEmail` with raw content), and backs off, rejects or fails. A timeout waits 15 minutes for feedback, then retries once with the same `Message-ID`. The reconcile task recovers messages of dead workers. Usage counts each accepted message once.
  - **The worker** serves `delivery` before `default` in one process (`bin/worker`), so no compose change was needed.
  - **Scopes** `messages:read`, `write` and `delete`: owners hold all three, members send, edit and cancel, viewers read.
  - **Delete rules:** soft delete is refused while a message may still go out (cancel it first); restore; a permanent delete with preview and confirmation erases the message with its attempts and events, and the body when no other recipient uses it; a tenant's permanent delete cascades its messages and usage and is blocked while one is being sent; erasing a domain detaches its messages and is blocked while one is in flight; erasing a connection detaches them too. Attempts and events are read-only (decision 11, answered yes).
  - **Found and fixed on the way:**
    - HeySender's `RateLimiter::reset()` missed the token bucket's key; fixed here and noted in `docs/REUSE.md` to carry back.
    - Building the API connected to Redis at once, so `/healthz` failed while Redis was down; the rate limiter now connects on first use.
    - A domain-restricted key was compared by row id against the public ids it holds, so it could send from none of its domains; found by `testADomainRestrictedKeyCannotSendFromAnotherDomain`.
    - Attempts and events of the same millisecond came out of order in the timeline; what led up to a call now comes before it.
  - **Real-browser proof** (`tests/Browser/messages-proof.mjs`, run with `bin/proof`): 70 checks at desktop and phone width, all passed on the first run. Screenshots are in `docs/screenshots/2026-12-04-messages/`.
- **Release #14** (`develop → main`): merged into `main` as `f2860e3`.
- **Add member shows an initial password** (PR #16, merged into `develop` as `8722e6e`, work item #33; `docs/PLAN.md`, section 3 "Flows", section 9 and section 12, and the README, "Members"):
  - **Why:** a set-password link had to be copied, explained and opened within 72 hours. Mailkern sends no e-mail yet, and the person adding a member should only have to copy.
  - **Now:**
    - an unknown address gets a plain account (never an operator) and the membership in one transaction, with a generated initial password: 20 characters from a CSPRNG in five groups of four, no look-alike characters, about 117 bits, stored only as an Argon2id hash;
    - it is returned once as `initial_password` in the API and MCP, and is never in the audit trail or the log;
    - the UI shows it once in an in-app modal, *Member added: give them this*: the e-mail address and the password in two boxes with *Copy* each, *Copy invitation text* (the full sign-in address from the page's own origin), and *I have copied it*;
    - an existing account is only attached, as before.
  - **The first sign-in** (migration `0010`, `users.must_change_password`): while the flag is set, the UI shows only *Choose your password* (`/choose-password`) and *Sign out*. The API answers `403 password_change_required` to everything but `GET /v1/me` and the new `POST /v1/me/password` (`me.choose_password`, not an MCP tool). Choosing a password clears the flag, refuses the initial password itself (`422 same`), ends the person's other sessions and is audited. After that the initial password is dead.
  - **New initial password** replaces the kebab action *New set-password link* (`POST …/members/{member}/initial-password`, the tool `members_initial_password`). It replaces the earlier password and any unused link, after a confirmation in the modal. It works only for an account made here whose person has not chosen a password yet. It is refused (`409 account_in_use`) for an account in use, one in another tenant, or an operator.
  - **No page jump:** *Add member* opens its form in the in-app modal, sends it with `fetch` and shows field errors and the answer in the same modal. On close only the list region and the row menus are refreshed, so the window keeps its scroll position. Without scripting the old form page still works.
  - **Members list:** the badge is now *Invited, has not chosen a password*.
  - **Security statements** are in the README and the plan:
    - only an owner, an operator or a key with `members:write` adds members;
    - the person adding never sets or sees the chosen password;
    - an existing account is only attached;
    - the sign-in limits are unchanged;
    - an operator is never made this way;
    - the risk of a password passed on by hand is stated next to what the answer tells about existing accounts.
  - **Set-password links are no longer issued.** Links issued before this change keep working on `/set-password/{token}`.
    - **When the page can go:** 72 hours after this change is deployed to production, no unused link can be left, since a link lives 72 hours and the hourly prune deletes expired ones. Then a follow-up removes the page, `Auth\SetPasswordLinks`, `Users\PasswordTokenRepository`, the legacy branch of `User::awaitingOwnPassword()` and of the `invited` query, and drops `password_tokens` in a new migration.
  - **Real-browser proof** (`tests/Browser/add-member-proof.mjs`, run with `bin/proof` on 20 rows): 60 checks at desktop and phone width, all passed.
    - It measures the list: scrolled to 240 px, the window stayed at 240 px and the marked row at the same place on screen while the form was open and after the answer. After closing, the row moved down by exactly the inserted row's height (65 px on desktop, 101 px on the phone), and the page did not load at any point.
    - A second browser context signs in with the initial password, lands on *Choose your password*, is held there, and chooses a password. A third context finds the initial password refused and the chosen one working.
    - Screenshots are in `docs/screenshots/2026-12-04-initial-password/`.
- **Release #17** (`develop → main`, *Add member* with an initial password and slice 7, the milestone of work item #20): merged into `main` as `3e49e87`.
- **Slice 8, feedback ingestion** (PR #18, merged into `develop` as `06ff1cd`, work item #22; `docs/PLAN.md`, section 9, and the README, "SES feedback"):
  - **The endpoint** `POST /v1/feedback/ses/{token}`, the first public operation (no key, no session, no MCP tool). SNS signatures (versions 1 and 2) are verified with the certificate from `https://sns.<region>.amazonaws.com/` in the topic's own region, and only the connection's own topic is accepted. Every refusal (unknown token, deleted connection or tenant, not SNS, bad signature, other topic) is the same `403 not_accepted` and stores nothing. Over 1 MB is `413`. Applying that fails is `500`, so SNS delivers again.
  - **The subscription:** a connection's check asks SNS to subscribe Mailkern's public address and asks again after 10 minutes without a confirmation; the endpoint opens the `SubscribeURL` of a verified confirmation. The connection shows *Not subscribed yet*, *waiting for Amazon SNS to confirm* or *Confirmed*.
  - **Raw provider events (R10)**, `provider_raw_events` (migration `0011`): every verified SNS message, once per connection and SNS `MessageId`, the body encrypted exactly as received, with its state and what applying it did. Append-only (decision 11): `raw_events.list`, `get` and `replay` for operators, with MCP tools; no edit, no delete.
  - **The ledger:** messages move forward only through the new states *Delayed*, *Delivered*, *Soft bounce*, *Hard bounce* and *Complaint* (and *Rejected* after acceptance), each event once. Late feedback for a send that timed out marks it accepted and counts it once. A message is matched only within the connection's tenant and connection.
  - **Suppressions:** a hard bounce or a complaint suppresses the address in the tenant at once through `Suppressions\SuppressionList` (source *SES feedback*), in the same transaction; a queued message to it is then suppressed. Soft bounces and delays never suppress.
  - **The AnomalyGuard** pauses the connection, with the reason in words, when complaints pass 0.1 % or hard bounces 5 % of its last day (from 50 messages on). Its messages wait until someone unticks *Paused*.
  - **UI:** *Feedback events* for operators (list with a state filter and search, an event's page with the SES record and the body as received, *Replay* through a modal); the new message states and a readable timeline; the connection's subscription and paused reason.
  - **No new dependency:** SNS certificates and confirmations go over PHP's HTTPS streams behind `Feedback\SnsHttp`; tests and the proof use `tests/Fakes/FakeSns.php`, which signs with a key made at test time. No live AWS call.
  - **Found and fixed while proving it:** the event's dedupe key was unique across all tenants, so the same SES record on a second tenant's connection was taken as already applied. It is now bound to the message (`Isolation\FeedbackIsolationTest::testTheSameRecordOnTwoTenantsConnectionsAppliesToEachOnce`).
  - **Departures** (in the plan): the guard pauses the connection, not the domain; the payload is stored encrypted; the subscription does not block sending; no rule yet for repeated soft bounces (work item #291); the worker had no public address until `PUBLIC_URL` was passed to it (work item #290, resolved).
  - **Real-browser proof** (`tests/Browser/feedback-proof.mjs`, run with `bin/proof`): SNS is played by the proof's router, which signs and posts through the real endpoint. 62 checks at desktop and phone width, all passed. Screenshots are in `docs/screenshots/2026-12-04-feedback/`.
- **Slice 9, webhook endpoints and deliveries** (PR #19, work item #23; `docs/PLAN.md`, section 9, and the README, "Webhooks"):
  - **Tables** (migration `0012`): `outbox_events`, `webhook_endpoints` (R8) and `webhook_deliveries` (R8a).
  - **The outbox:** the dispatcher's steps (accepted, rejected, failed, suppressed, cancelled) are published with the ledger row, and SES feedback (delivered, delayed, bounces, complaints, rejects, rendering failures) once applied. The scheduler hands them to the tenant's subscribed endpoints every 15 s. An endpoint only receives its own tenant's events.
  - **Endpoints:** the full lifecycle (create with the signing secret shown once, get, list, update with the version, pause and resume, soft delete, restore, preview and permanent delete), plus *Rotate secret* (the old one signs for 24 hours more) and *Send test event*. At most 50 per tenant. New scopes `webhooks:read`, `write`, `delete`; owners hold all, members and viewers read.
  - **Deliveries:** signed (`Mailkern-Signature: v1=` HMAC-SHA256 of timestamp and body), retried after 1, 5, 15, 60, 240 and 720 minutes, exhausted after 8 attempts; 50 failures in a row or three days of failing disable the endpoint. Append-only: list, get and *Redeliver*, which makes a new delivery of the same event. Bodies are stored encrypted. Deliveries wait while their endpoint is paused, disabled or deleted (or its tenant deleted), and go out on resume or restore; erasing the endpoint, the message or the tenant cascades them.
  - **The SSRF guard:** https only, every resolved address public, the post pinned to the checked address, no redirects; checked on save and on every attempt.
  - **No new dependency:** PHP's curl extension behind `Webhooks\WebhookHttp`, as the owner chose (question #269). The test environment's client posts only to this machine and refuses every other host before connecting (`Architecture\NoLiveCallsTest::testTheTestEnvironmentRefusesNonLocalHosts`); the integration tests post over real HTTP to a receiver they start.
  - **API, MCP and UI:** 13 operations and 12 tools (the preview has none); a *Webhooks* tab with the list, the form, the endpoint's page with its deliveries and a delivery's page, every action in an in-app modal.
  - **Departures** (in the plan): curl instead of Guzzle; redeliver makes a new delivery; bodies encrypted; no notification when an endpoint is disabled; the outbox runs as a scheduler task.
  - **Real-browser proof** (`tests/Browser/webhooks-proof.mjs`, run with `bin/proof`): the router answers webhooks from a fake, so nothing leaves. 86 checks at desktop and phone width, all passed. Screenshots are in `docs/screenshots/2026-12-04-webhooks/`.
- **Slice 10, usage** (PR #20, merged into `develop` as `85d9dfa`, work item #24; `docs/PLAN.md`, section 9, and the README, "Usage and the daily limit"):
  - **Metrics** from the ledger, each message once (slice 7's `usage_subjects`): `messages_accepted` on the day SES accepted it; `messages_delivered`, `messages_bounced` (hard bounces) and `messages_complained` on the day SES says it happened; `api_requests`, every call made with an API key over HTTP or MCP, refused ones too (the admin UI's are not counted); `smtp_messages`, zero until slice 11.
  - **`GET /v1/usage`** (`usage:read`, held by every role), read-only: a range of days (30 by default, at most 366), a metric, paging; totals, rows by day and metric, and for one tenant today against its limit. A key reads its own tenant's, a member one of theirs, operators every tenant's. MCP tool `usage_list`.
  - **The daily message limit** (`tenants.limits`, migration `0013`): set by operators on the tenant form or through `tenants.update`. The dispatcher asks `SendingPolicy::forDispatch` with the tenant's row locked; at the limit the message stays queued with the reason on it and a `held` step in its timeline, and is checked again every 15 minutes, so it goes out the next UTC day or after the limit is raised. Submitting is never refused for the limit.
  - **UI:** a *Usage* tab per tenant (today, the limit and what waits, totals, a row per day, a range), *Usage* for operators, the sidebar box on a tenant's pages, *Daily message limit* on the tenant form, *Waiting for the daily limit* on held rows of the Messages list.
  - **Departures** (in the plan): *bounced* counts hard bounces only; raising the limit releases held messages at the next 15-minute check, not at once; the operators' page names tenants by id.
  - **Real-browser proof** (`tests/Browser/usage-proof.mjs`, run with `bin/proof`): 51 checks at desktop and phone width, all passed; the first run failed one, which found the phone menu fix below. Screenshots are in `docs/screenshots/2026-12-04-usage/`.
  - **Found and fixed while proving it:** on a phone the *Menu* button opened nothing. The rule that shows the sidebar sat in Tailwind's components layer, and the `hidden` utility always wins over that layer. The rule now sits outside the layers (`resources/css/app.css`), and the proof checks that the menu opens.
- **Slice 12, parent tenants** (PR #21, merged as `d60e651`, work item #26; `docs/PLAN.md`, sections 5 and 9, and the README, "Parent tenants"):
  - **Data:** `tenants.parent_tenant_id` (migration `0014`), one level, foreign key `ON DELETE RESTRICT`.
  - **API and MCP:** 8 operations `child_tenants.*` under `/v1/tenants/{tenant}/children` with the full lifecycle, 7 MCP tools (the preview has none). New scopes `tenants:read`, `tenants:write`, `tenants:delete`; owners hold all three, members and viewers read. `tenants.*` stays for operators, who now see `parent_tenant_id`.
  - **Reach:** a parent's API key reaches its live children's operations with its own scopes, and reads a child's usage and audit trail with `?tenant=`; the parent's members reach the children with their role in the parent. A child's keys and people reach only the child; the parent and the siblings are `404`. A child cannot create children (`403 cannot_have_children`).
  - **Limits:** a child's own limit covers the child; a parent's covers the family (`messages_counted` in the usage report and the sidebar box). A child held by its parent's limit is told without the parent's numbers.
  - **The parent's delete and suspension** (plan, section 5): a deleted parent's children are deleted by inheritance (keys `401`, people locked out, nothing checked or delivered, mail held) and come back with it; a suspended parent's children do not send, their own status unchanged; a parent with children, deleted ones included, cannot be erased; a child cannot be restored under a deleted parent.
  - **Audit:** changes through the parent are in the child's trail and the parent's (`child_tenant.*`); no record of a child names the parent's key or people ("API key of the managing tenant", "Member of the managing tenant"), found by the browser proof.
  - **UI:** a *Child tenants* tab on top-level tenants; a child's breadcrumb shows its parent to operators and the parent's people; the operators' list marks children; a child's own people see nothing of the hierarchy.
  - **Departures** (in the plan): three scopes instead of `tenants:write` alone, and the parent's members reach the children too; a child's usage and audit are read with `?tenant=`.
- **Operators create users with the password as text, and view as them** (PR #23, merged as `4782b5a`, work item #334; `docs/PLAN.md`, section 3, "Access", and the README, "Users"):
  - **Every path checked** for a link or an e-mail: none sends either. *Create user*, *New initial password*, an operator's edit of someone else's password and `bin/mailkern user:create-operator` now all end in a password that must be replaced at the first sign-in; *Add member* already did.
  - **The password as text, once:** `users.create` without a password returns `initial_password` once (API and MCP `users_create`); new `users.initial_password` (`POST /v1/users/{user}/initial-password`, MCP `users_initial_password`). Only the Argon2id hash is stored; tests prove the value is in no log, audit event or later answer.
  - **View as:** `users.view_as` returns a one-time start URL, bound to the operator's own UI session and good for two minutes; opening it starts a session of the user marked with its `view_as` row (migration `0015`), 30 minutes at most. Operators only, never as an operator, oneself or a deleted user; not an MCP tool. Full impersonation, recorded as "operator as user"; no change of the user's password, e-mail address, profile, sessions or API keys and no mail sent (`403 not_while_viewing_as`). The banner with *Return to my account* on every page; sign-out returns too. Ends on return, at the time limit (the next request or the prune job) or when the user's password is replaced or the user deleted. `user.view_as_started` and `user.view_as_ended` in the audit log, with the source address.
  - **UI:** *Create user* without a password field, the one-time password modal with **Check sign-in**, row actions *New initial password* and *View as* with confirmation modals, *Choose your password* shown to the operator with the form off.
- **Slice 13, retention** (PR #24, merged as `342badf`, work item #27, with #303; `docs/PLAN.md`, sections 5, 6, 9 and decision 10, and the README, "Retention"):
  - **Data:** `tenants.retention` (JSON, like `limits`) and `message_bodies.purged_at`, with indexes for the purge (migration `0016`).
  - **Settings:** `message_bodies_days` (1 to 365) and `ledger_days` (1 to 3,650), `null` for not set; the tenant's own, else a child's parent's, else 3 and 30 days; bodies never longer than the ledger. Every tenant answer carries `retention` and `retention_effective`; a child is told the numbers, not their source.
  - **Who:** operators through `tenants.create` and `tenants.update` (API, MCP, *Edit tenant*); a parent's keys with `tenants:write` and its owners through `child_tenants.create` and `child_tenants.update` (API, MCP, the *Child tenants* form). A child's own keys and people cannot change it.
  - **The purge** (`Retention\RetentionPurge`, the hourly job `retention.purge`): bodies past their days are emptied, the ledger stays; messages past the ledger go with their attempts, events, outbox events and webhook deliveries, then unused bodies, other webhook deliveries (#303), outbox events, processed raw events and the per-message usage marks. Daily usage counts stay. Never in flight (queued, held, scheduled, preparing, sending) nor pending; the check sits in the deleting statement. 500 rows per statement, 20 batches per kind and tenant per run. One `tenant.retention_purged` audit event per tenant purge, counts and days only.
  - **UI:** the two fields on both tenant forms and a *Kept* column in both lists.
- **Suppress an address after repeated soft bounces** (PR #25, merged as `7664565`, work item #291; `docs/PLAN.md`, section 9, and the README, "SES feedback"):
  - **The rule** (`Feedback\SoftBounceRule`, in `FeedbackProcessor`'s transaction): soft bounces on 3 different UTC days within 14, none delivered in between, counted per tenant after the last delivery and the last release; suppressed with reason `soft_bounced` and source `feedback`, with a note, through `SuppressionList` (audited as `suppression.created` by the system).
  - **Settings:** `tenants.soft_bounces` (migration `0017`), `bounce_days` 2 to 30 and `within_days` 2 to 90, resolved and set like retention; `soft_bounces` and `soft_bounces_effective` on every tenant.
  - **Reason:** `soft_bounced` (*Repeated soft bounces*) in the API, MCP, the import and the suppressions pages, ranked after `hard_bounced`.
- **Tell the owners when a webhook endpoint is disabled** (PR #26, merged as `27e366b`, work item #304; `docs/PLAN.md`, section 9, and the README, "Webhooks"):
  - **Notices** (`notices`, migration `0018`, `Notices\NoticeService`): one open notice per disabled endpoint, opened by `WebhookService` when the streak disables it, with `notice.created`; dismissed by a person (`notice.dismissed`) or resolved by Mailkern on resume or delete (`notice.resolved`). Named by description or host and id, never the URL; a last error that quotes a URL loses it.
  - **E-mail** (`Notices\NoticeEmailHandler`, job `notice.email`): only with a verified domain and sending allowed; from `notices@` that domain through the tenant's own SES to its live owners, plain text without a link, idempotent per notice, `notice.emailed` with counts. Otherwise skipped, with the reason on the notice.
  - **Access:** scopes `notices:read` and `notices:write`, held by owners; a parent reaches its children's notices.
  - **API, MCP, UI:** `GET /v1/tenants/{tenant}/notices`, `GET …/{notice}`, `POST …/{notice}/dismiss`; `notices_list`, `notices_get`, `notices_dismiss`; a banner above the tenant's tabs with *Open endpoint* and *Dismiss*.
  - **Retention and erasure:** closed notices go with the ledger, open ones stay; erasing the tenant takes them (in the preview).
  - **`bin/proof`** runs a proof's own seed, `tests/Browser/<script>.seed.php`, when there is one.
- **Audit events and daily usage counts kept 30 days** (PR #27, merged as `1e1f95f`, work item #345, the owner's decision; `docs/PLAN.md`, section 9 and decisions 10 and 11, and the README, "Retention"):
  - **Settings:** `audit_days` and `usage_days` in `tenants.retention` (no column change; index `0019` on `audit_events (tenant_id, created_at)`). 30 to 3,650 days, 30 by default, inherited from a parent, never read below 30.
  - **Purge:** `RetentionPurge` deletes both per tenant in batches, plus the platform's own audit events after 30 days, through `Retention\AppendOnlyPurge`. That path is the only one that deletes from these tables, and it refuses a cutoff inside 30 days. The purge records (`tenant.retention_purged`, `platform.retention_purged`) are kept 365 days.
  - **Enforced:** an architecture test fails on any other deleting statement for these tables, and a contract test shows no operation or tool deletes them. Erasure still cascades through the foreign keys.
  - **Usage:** `retained_since` and `partial` in `GET /v1/usage` and `usage_list`; the pages say from when counts are kept, and the day table makes up no zeros.
  - **UI:** two fields on both tenant forms. Schema refusals of a number now name the bound.
- **Pass PUBLIC_URL to the worker** (PR #28, merged as `431134e`, work item #290; `docs/PLAN.md`, section 9, `.env.example` and the README, "Deploy with Coolify" and "SES feedback"):
  - **Compose:** `PUBLIC_URL: ${PUBLIC_URL:-}` in the shared environment of both compose files, so `web`, `worker` and `scheduler` get it. Nothing else changes in compose, Dockerfile or CI.
  - **Coolify:** set `PUBLIC_URL` to the web service's domain. `SERVICE_FQDN_WEB_8080` holds the bare domain (Coolify's documentation), which `Services::httpsBase` turns into `https://<domain>`.
  - **Tests:** `Integration\PublicUrlSubscriptionTest`. The scheduler's check subscribes with `PUBLIC_URL` set (a URL or a bare host) and not with it empty, and both compose files pass the variable to all three containers.
- **Slice 11, SMTP intake** (PR #30, merged as `986ba23`, work item #25, released in PR #31; `docs/PLAN.md`, section 9, slice 11; the README, "SMTP submission"):
  - **Haraka** 3.4.2 in `smtp/`: its own image (`node:24.23.0-alpine3.25` by exact tag and digest), `npm ci --omit=dev --omit=optional --ignore-scripts`, `tar` overridden to 8.0.2, and `npm audit` reports 0 vulnerabilities. The plugins are `mailkern-auth` (AUTH PLAIN and LOGIN with an API key, only after STARTTLS unless the local stack allows it) and `mailkern-queue` (at most 50 recipients, the message to the API, `250` only once it is stored). Both are plain JavaScript on Node's `fetch`.
  - **API**: `smtp.auth` (MCP `smtp_auth`) and `smtp.submit`. Both are a new access kind, `key` (an API key only), with the new scope `smtp:send`, which owners and members hold. A submission goes through `MessageService::sendSmtp`, the raw-MIME path, for the key's own tenant. It is audited as `kind: smtp` and counted as `smtp_messages`.
  - **Compose**: `smtp` in both files with a TCP health check on 587. The production file has `expose` only and no `ports`; the local file publishes `127.0.0.1:15870`. The `e2e` and `smtp-e2e` services are in the local file under the profile `e2e`. `bin/test` tears a run down with that profile too, and counts a running `e2e` container as a live run.
  - **UI**: the *SMTP* tab, with *Create an SMTP key* opening the API keys form ready for SMTP. The usage page links to it.
  - **Tests**: `E2e\SmtpIntakeTest` (`php bin/test --testsuite e2e`) with the three tests the plan names, `Integration\MimeIntakeTest`, `Contract\SmtpApiTest`, `Isolation\SmtpIsolationTest`, `Ui\SmtpPagesTest`, `Mcp\McpTest::testAKeyChecksItsSmtpSignInThroughTheTool`, and unit tests of the e2e run's project handling.
- **The live SES check script** (this pull request, work item #21, plan decision 3; the README, "Live SES check"):
  - **Code:** `bin/ses-live-check` and `src/LiveCheck/`.
    - `SesLiveCheck` holds the sequence, `ConnectionVerdict` the state reading, and `SendGuard` with `Recipients` the allowlist and the cap of four.
    - `KeyFile` and `ApiKeySecret` handle the key, and `Masker` masks everything printed or written.
    - `Report` makes the text and markdown, `Plan` the dry run, and `StreamHttp` is the HTTP (PHP's stream wrapper: TLS verified, no redirects followed).
  - **Self-contained:** it loads no Composer autoloader, needs no database and touches nothing outside the API.
  - **Tests, with no live call:**
    - `Unit\SesLiveCheckTest`, against recorded API answers (`Fakes\FakeLiveCheckApi`), covers:
      - the full run, and exactly four sends with the run id;
      - the key only in the Authorization header, and no DELETE ever;
      - the key and the owner's and sender's addresses in no output;
      - every connection state that cannot send, the quota and daily limit, missing scopes and an earlier suppression, each stopping before a send;
      - a bounce that never comes, the wait limit, a refused send, and a send without an answer retried with the same Idempotency-Key;
      - the skipped and failing webhook, audit, suppression and usage checks;
      - the report format.
    - `Unit\SesLiveCheckSafetyTest` covers the key file (permissions, empty, malformed, never echoed), the key object, the masker, the allowlist, the guard and the flags.
    - `Unit\SesLiveCheckScriptTest` runs `bin/ses-live-check` as a process: the dry run, the default key path, a refused key file and a wrong flag (exit 2), and `--help`.
    - `Integration\SesLiveCheckApiTest` runs the whole check against Mailkern's real HTTP kernel. SES is the recorded fake, and SNS feedback answers as the mailbox simulator does. It covers all 15 checks passing, feedback that never comes, and an unverified sender refused at the first send with nothing sent.

## Next

1. **SMTP go-live** (work item #369, blocked on the owner's decisions): a public host name, a firewall rule for 587, a certificate volume for `smtp/config/tls/`, `config/me`, abuse limits (connection and auth-failure rates), and then a `ports:` entry in `docker-compose.yml`.
2. **Set `PUBLIC_URL` in Coolify** to `https://app.mailkern.com`, if it is not set yet (release #363).
3. **Remove set-password links**: due 72 hours after release #17 went live. It merged into `main` on 2026-12-04 at 07:49 UTC, so the removal is due from about 2026-12-07 08:00 UTC; the first daily run after that builds it (see above).
4. **Run the live SES check** (work item #21): PR #33 is merged; Nexus runs `bin/ses-live-check` from the owner's machine against production with his key file, and files the report. A failure found there becomes its own fix.
5. **The mail server.**
   - **M0** (work item #378) is complete: PRs #35 to #38. Running `--go-image` in the gate is work item #475.
   - **M1** (work item #379): slices 1 to 7 and 14 to 19 are merged (PRs #39 to #51); IMAP is complete.
   - **M2** (work item #380): slice 1 (#427, submission) is merged (PR #52). Slice 4 (#430, local delivery: our `Authentication-Results` for a submission and no forged ones) is merged (PR #53); the trace events wait for the trace store. The Demo item (#483) is this pull request, the end of the demo path. After it, the backlog's order: the rest of M1 (the pipeline, M1.9 onwards) and M2.
   - Nexus asks each decision before the slice that needs it: D1 for M1.6, D5 for M1.10, D2 for M1.20, D3 before the deploy, D4 for the rules slice.

## Test status

**Work item #483 (the demo), 2026-12-06:**
- **`php bin/test --go`:** `status=passed tests=294 assertions=0 skipped=0 reason=ok` (291 before); `gofmt -l` and `go vet ./...` clean.
  - `cmd/mk-admin`, `devcert_test.go`:
    - A TLS handshake trusting only the new certificate succeeds for `localhost`, `127.0.0.1` and `::1`, and the certificate is not valid for another name.
    - It is a P-256 server leaf, not a CA, valid about 30 days.
    - The key has mode 0600 and is never printed; the fingerprint is printed; no temporary file is left.
    - A valid certificate is kept byte for byte. One expiring within a day, a damaged or oversized file, or a key that is not its own is replaced. `-force` replaces.
    - Bad arguments exit 2 and write nothing.
  - The help test now runs in a temporary directory, since `dev-cert` writes.
- **`php bin/test --go-image`:** 15 of 15 ok, run alone.
- **`php bin/test`:** `status=passed tests=1004 assertions=16457 skipped=0 reason=ok` (no PHP change); the architecture suite 25 of 25.
- **`docker compose config`:** the file is valid with the two new services.
- **The live run** (project `mailkern-live-483`, approval #359): the one command started everything, with `dev-cert` and `demo-seed` exiting 0 and `--wait` returning healthy. The step list passed 19 of 19: IDLE, sending on 1587 and 1465, receiving on 2525, the headers, flags, a new folder, MOVE and delete. No password was in any log. The record is in `docs/DEMO.md`, section 6. Not run live: a second `up` on the same database, and a desktop client.

**Work item #430 (M2 slice 4, local delivery), 2026-12-06:**
- **`php bin/test --go`:** `status=passed tests=291 assertions=0 skipped=0 reason=ok` (new cases in existing tests), twice in a row; `gofmt -l` and `go vet ./...` clean.
  - `internal/delivery`, `TestPrefixForms`:
    - Our `Authentication-Results` for a submission, exactly.
    - An address with `;`, `(` and `\` written as a quoted string.
    - Without a sender, no `spf=`.
    - Never for mail received on 25.
  - `internal/smtpd`, `TestHeaderFixer`:
    - Forged fields removed, folded and split over writes, in any case, behind nested comments and as quoted strings.
    - Another server's verdict, a longer host name, `X-Authentication-Results`, an unterminated comment and the body left alone.
    - A header-only message.
    - A header over 1 MiB unchanged.
  - `cmd/mk-mail`, `submission_test.go`: both delivered messages start with Return-Path and our verdict and carry only one `Authentication-Results`; the one the client sent under our name is gone.
  - **Fuzz:** the `FuzzHeaderFixer` oracle now allows only whole Authentication-Results fields under our name to be removed, and the target has a new seed. It ran 60 s with no failure.
- **`php bin/test --go-image`:** 15 of 15 ok, run alone.
- **`php bin/test`:** `status=passed tests=1004 assertions=16457 skipped=0 reason=ok` (no PHP change); the architecture suite 25 of 25.
- **Live checks:** none for this slice. The verdict is checked end to end against the real daemon in `cmd/mk-mail`. The #427 live run covered the same submission path. The demo's live run is #483.

**Work item #427 (M2 slice 1, submission on 587 and 465), 2026-12-06:**
- **`php bin/test --go`:** `status=passed tests=291 assertions=0 skipped=0 reason=ok` (281 before), twice in a row; `gofmt -l` and `go vet ./...` clean.
  - `internal/smtpd`, `submission_test.go`:
    - 587: nothing about AUTH before STARTTLS (`538`, `530`), AUTH after it, no AUTH offered once logged in, the sender rule (`553` for another address and for `<>`), outside recipients (`550`), the message with Date and Message-ID added, the envelope's account, no password in the log.
    - 465: TLS first, AUTH LOGIN step by step, STARTTLS refused, a message with its own Date and Message-ID left byte for byte; a client without TLS dropped.
    - Refusals: other mechanisms, bad base64, `*`, a paused mailbox, an unreachable checker, three failures then `421`, no secrets in the log, AUTH on port 25 (`502`).
    - The per-account slow-down shared by two listeners, never a lock; the failure table bounded and keyed by HMAC; the new settings against their ceilings.
    - The header fixer: split writes, fields in any case, folded lines and the body not mistaken for fields, header-only and empty messages, a header over 1 MiB unchanged.
  - `cmd/mk-mail`, `submission_test.go`: the daemon with all five listeners. One message over 587 (STARTTLS, PLAIN) and one over 465, from mailbox one to mailbox two, both delivered with `with ESMTPSA` and `Return-Path`, Date and Message-ID added only when missing; another sender (`553`) and an outside recipient (`550`) refused; mailbox two reads both over IMAPS.
  - `internal/spool`: the envelope's account, refused when it is not an address or comes without TLS.
  - **Fuzz:** the new `FuzzHeaderFixer` found a bug in its first minute: a message starting with a blank line had its body searched for fields. It is fixed and the input kept as a seed; a second bug (a header over 1 MiB changed when its end came in the same write) was found by the unit test. `FuzzHeaderFixer` then ran 60 s, and `smtpd`'s `FuzzParseCommand` 60 s, with no failure.
- **`php bin/test --go-image`:** 15 of 15 ok, run alone.
- **`php bin/test`:** `status=passed tests=1004 assertions=16457 skipped=0 reason=ok` (no PHP change); the architecture suite 25 of 25.
- **Live checks** (project `mailkern-live-427`, approvals #355 and #356, removed afterwards): 16 of 16 passed. Over 127.0.0.1:1587 and 1465, demo1 sent to demo2, and the refusals held (`538`, `530`, `535`, `553`, `550`). Over IMAPS, demo2 read both messages with `with ESMTPSA`, the added Date and Message-ID, and Return-Path demo1. The log had no secret and no error. Not checked live: the failed-login limits under load (unit tests) and a desktop client (#483).

**Work item #421 (M1 slice 19, IMAP part 4 of 4), 2026-12-06:**
- **`php bin/test --go`:** `status=passed tests=281 assertions=0 skipped=0 reason=ok` (266 before), twice in a row; `gofmt -l` and `go vet ./...` clean.
  - `internal/imapd`, `limits_test.go`:
    - Sessions per mailbox across two listeners that share limits, in any case of the address, given back on LOGOUT and on a dropped connection, and not held by a refused login.
    - Failed logins per account from two sessions, the slow-down with the right password still working (no lock), AUTHENTICATE counted as LOGIN is, the names kept only as HMACs, the table bounded.
    - The command rate: the burst, the waits, the log line once, APPEND counted, the bucket refilled up to the burst.
    - The IDLE keep-alive; the new settings checked against their ceilings.
  - `quirks_test.go`: the regression set above, 8 tests. Two server changes came from writing it: `1:*` on an empty folder, and plain UTF-8 folder names. The rest passed against the code as it was.
  - **Fuzz:** `FuzzModifiedUTF7` now also checks that a name read as plain UTF-8 is valid and has no control characters. `FuzzParseCommand`, `FuzzFetchMessage` and `FuzzModifiedUTF7` ran 60 s each with no failure.
- **`php bin/test --go-image`:** 15 of 15 ok, run alone.
- **`php bin/test`:** `status=passed tests=1004 assertions=16457 skipped=0 reason=ok` (no PHP change); the architecture suite 25 of 25.
- **Live checks** (approval #346, project `mailkern-live-421`): 12 of 12 passed.
  - 20 sessions per mailbox over 993 and 143, with a 21st refused on each port.
  - 700 pipelined commands answered in 4.0 s.
  - `1:*` on an empty folder; a UTF-8 folder name; the `UIDNEXT:*` probe; the IDLE keep-alive after 120 s.
  - The log had no error, panic or password. The stack was removed with `down -v` (approval #349). Details are on PR #51.

**Work item #420 (M1 slice 18, IMAP part 3 of 4), 2026-12-06:**
- **`php bin/test --go`:** `status=passed tests=266 assertions=0 skipped=0 reason=ok` (257 before), twice in a row; `gofmt -l` and `go vet ./...` clean.
  - `internal/imapd`:
    - APPEND: flags, keyword and date stored; APPENDUID; EXISTS when appending to the selected folder; non-synchronising literals and the folder as a literal; TRYCREATE, an empty message, `\Recent` and a bad date refused before the data; a refused non-synchronising literal drained; MULTIAPPEND refused with nothing kept; a 1 MiB message streamed and compared byte for byte; TOOBIG.
    - COPY and UID COPY: COPYUID with ranges, flags, keywords and date kept, originals left, EXISTS into the selected folder, TRYCREATE, a bad number, a missing UID, copying under EXAMINE.
    - MOVE and UID MOVE: the untagged COPYUID and EXPUNGE, the moved bytes. EXPUNGE and UID EXPUNGE: only `\Deleted` ones, only the set, highest first, numbers after it; `NO` under EXAMINE.
    - Quota: APPEND over the quota refused before the data (`OVERQUOTA`); a COPY that does not fit keeps none of its copies.
    - Flag changes from another session at NOOP, and not the session's own.
    - IDLE: EXISTS, FETCH FLAGS and EXPUNGE while idling, DONE, a wrong word, the idle timeout and shutdown.
  - **Fuzz:** `FuzzParseCommand` now also covers APPEND's message literal (the reader stops before it) and the APPEND date parser. `FuzzParseCommand`, `FuzzFetchMessage` and `FuzzModifiedUTF7` ran 60 s each with no failure.
- **`php bin/test --go-image`:** 15 of 15 ok, run alone.
- **`php bin/test`:** `status=passed tests=1004 assertions=16457 skipped=0 reason=ok` (no PHP change); the architecture suite 25 of 25.
- **Live checks** (approval #334, project `mailkern-live-420`): all passed with a scripted client over IMAPS. They covered APPEND (flags and date, a 7 MB message, TOOBIG, TRYCREATE), COPY and UID COPY with COPYUID, UID MOVE, EXPUNGE, a flag change from a second session at NOOP, and IDLE hearing another session's new message, flag change and expunge. The log had no error, panic or password. The stack was removed with `down -v` (approval #337). The details are on PR #50.

**Work item #419 (M1 slice 17, IMAP part 2 of 4), 2026-12-05:**
- **`php bin/test --go`:** `status=passed tests=257 assertions=0 skipped=0 reason=ok` (247 before), twice in a row; `gofmt -l` and `go vet ./...` clean.
  - `internal/imapd`:
    - FETCH: every attribute and macro; the exact ENVELOPE of a message with a group and an encoded subject; BODYSTRUCTURE and BODY of a multipart with an attached message.
    - Sections, each against the exact bytes: whole, HEADER, TEXT, part numbers through an attached message, MIME, HEADER.FIELDS and .NOT, partials, parts that do not exist.
    - `\Seen` set by BODY[] and not by PEEK or under EXAMINE. UID FETCH with `*` and with UIDs that are not there. Messages the client has not heard of, and ones expunged meanwhile.
    - STORE in all six forms, keyword spelling and limits, refused flags, read-only.
    - SEARCH: 35 criteria against three messages, UID SEARCH, CHARSET, and malformed criteria.
    - Another mailbox's messages are never reached.
  - **Fuzz:** `FuzzParseCommand` now also runs the FETCH, STORE, SEARCH and sequence-set parsers. The new `FuzzFetchMessage` feeds any message through ENVELOPE, BODYSTRUCTURE and the sections, checking IMAP's shape (balanced lists, closed strings, literals of the right length) and that every piece stays inside the file. `FuzzParseCommand`, `FuzzFetchMessage` (1.5 million inputs) and `FuzzModifiedUTF7` ran 60 s each with no failure.
- **`php bin/test --go-image`:** 15 of 15 ok when run alone. Two runs failed at "mk-mail starts" while the PHP suite ran at the same time; both clean up leftover `mailkern-test-*` projects, so they should not overlap.
- **`php bin/test`:** `status=passed tests=1004 assertions=16457 skipped=0 reason=ok` (no PHP change).

**Work item #418 (M1 slice 16, IMAP part 1 of 4), 2026-12-05:**
- **`php bin/test --go`:** `status=passed tests=247 assertions=0 skipped=0 reason=ok` (219 before), twice in a row; `gofmt -l` and `go vet ./...` clean.
  - `internal/imapd`: the command reader and parser, quoted strings and literals, the LIST pattern match, modified UTF-7 vectors.
    - Sessions over pipes and over loopback TCP: the greeting and capabilities, STARTTLS and implicit TLS, pipelined STARTTLS, every login answer, failures per session and per address, AUTHENTICATE PLAIN, LIST, LSUB, CREATE, RENAME, DELETE, SUBSCRIBE, STATUS, SELECT, EXAMINE, NOOP updates and CLOSE.
    - One mailbox's login never sees another's folders. Also covered: the wire limits, timeouts, the connection limit and shutdown, the config's ceilings, and that no password reaches the log.
  - `cmd/mk-mail`: the daemon with both IMAP listeners; a message sent over SMTP is seen by SELECT over 993; STARTTLS on 143; bad IMAP settings stop the start; the control plane's login answers mapped to IMAP's.
  - **Fuzz:** `FuzzParseCommand` and `FuzzModifiedUTF7`, 60 s each, no failure. The parse target's rate drops to 0/s while Go's engine minimises a large input; a run with `-fuzzminimizetime=0` did 2.6 million inputs in 30 s, and a two-second watchdog per input never fired.
- **`php bin/test --go-image`:** 15 of 15 ok.
- **`php bin/test`:** `status=passed tests=1004 assertions=16457 skipped=0 reason=ok` (no PHP change). After the doc edits, `--testsuite architecture`: 25 tests passed.

**Work item #417 (M1 slice 15, mail domains and mailboxes as resources, part 2 of 2), 2026-12-05:**
- **`php bin/test`:** `status=passed tests=1004 assertions=16457 skipped=0 reason=ok` (993 before).
  - `Contract\MailResourcesApiTest`:
    - the lifecycle of both resources over HTTP, with every status checked against its schema;
    - what mk-mail is told after each change (logins, paused, protocols, quota, inbound off, a deleted domain);
    - one domain and one address per tenant, and the restore conflicts;
    - erasing a domain is blocked while it has live mailboxes;
    - refused passwords are never repeated, and no password or hash appears in the audit;
    - members and viewers read only;
    - the 14 MCP tools.
  - `Isolation\TenantIsolationTest`: the sweeps over HTTP (key and owner) and MCP now cover another tenant's live and deleted mail domains and mailboxes, and the lists.
  - `Contract\OpenApiContractTest`: both resources have the full set of operations; every operation refuses a key or role without its scope.
  - `Ui\MailPagesTest`: the tabs, create with errors, edit without retyping the password, pause, inbound off, a viewer, another tenant's owner.
  - `Integration\DemoSetupTest`: the tenant, domain and two mailboxes that log in; a second run changes nothing; another tenant's domain is refused before anything is made; the usage.
- **`php bin/test --go`:** `status=passed tests=219 assertions=0 skipped=0 reason=ok`, twice in a row (no Go change in this slice); `gofmt -l` and `go vet ./...` clean.
- **`php bin/test --go-image`:** 15 of 15 ok.

**Work item #416 (M1 slice 14, the internal API, part 1 of 2), 2026-12-05:**
- **`php bin/test`:** `status=passed tests=993 assertions=15362 skipped=0 reason=ok` (979 before).
  - `Contract\InternalApiTest`:
    - only the internal port serves `/internal/`, and it serves nothing else but `/healthz`;
    - without a token the API does not exist, and a short token stops the start;
    - five wrong tokens are refused on every call;
    - every operation of the contract is served;
    - the domain and recipient lookups, with inbound off, a suspended and a deleted tenant, and a deleted mailbox;
    - the login: the same `401` for an unknown address and a wrong password, `403` only with the right password, the stored Argon2id hash;
    - six bad bodies refused without echoing them;
    - the Go client's example answers and the server's real answer against the contract;
    - the directory's rules.
  - `Isolation\MailDirectoryIsolationTest`: two tenants, one domain each, no mailbox in another's domain, passwords open their own mailbox only, and a child following its suspended or deleted parent.
  - `Unit\RouterTest`: the local port from `SERVER_PORT`.
- **`php bin/test --go`:** `status=passed tests=219 assertions=0 skipped=0 reason=ok` (204 before), twice in a row.
  - `internal/controlplane`:
    - settings refused;
    - the recipient, domain and login caches, fresh, negative, and stale up to an hour while the control plane is down;
    - a refused login dropping its cache entry;
    - no redirect followed;
    - eight kinds of answers outside the contract;
    - the time budget, the recipient verdicts and the cache cap.
  - `cmd/mk-mail`: the daemon delivering from a fake control plane (`250`, `550 5.1.1`, relaying denied, `451` for the bare `<Postmaster>`), and five bad settings stopping it without logging the token.
- **Fuzzing:** `FuzzDecodeMailbox` and `FuzzDecodeDomain`, 60 s each, clean.
- **`gofmt -l` and `go vet ./...`:** clean. **`php bin/test --go-image`:** 15 of 15 ok.

**Work item #409 (M1 slice 7, quotas, isolation, the crash test), 2026-12-05:**
- **`php bin/test --go`:** `status=passed tests=204 assertions=0 skipped=0 reason=ok` (196 before), twice in a row.
  - `internal/store`: quota accounting across folders, at the byte and the message limit, after a restart, an expunge and a folder delete, with no file left by a refused append; links in place of a mailbox, its `blobs/` and its `folders/` between two tenants refused by `Open`, `Has` and `OpenBlob`; a linked index file stopping that folder; one mailbox id under two tenants kept apart.
  - `internal/directory`: own and default quotas, none, and six kinds of refused quota (negative, over the ceilings, unknown field, wrong type), in `quota` and `default_quota`.
  - `internal/delivery`: `452 4.2.2` for a full mailbox, `451` for an unreadable one, a copy over quota waiting while the other recipient gets theirs, then delivered once there is room. `TestCrashDuringDelivery`: in one run, 100 kills, 66 with some entries done and others not, 99 inside an entry (a file being written, or a copy made and the entry still spooled); then every message exactly once and whole, one file per index record, the spool and `tmp/` empty. The kill follows the child's progress (after 0 to 3 delivered copies and 0 to 15 ms more), because a fixed delay landed before any work on this machine.
- **Fuzzing:** `FuzzParse` with the quota fields, 60 s, 3.6 million runs, clean.
- **`gofmt -l` and `go vet ./...`:** clean. **`php bin/test --go-image`:** 15 of 15 ok. **`php bin/test`:** `status=passed tests=979 assertions=14792 skipped=0 reason=ok` (no PHP changed).

**Work item #408 (M1 slice 6, the store's index), 2026-12-05:**
- **`php bin/test --go`:** `status=passed tests=196 assertions=0 skipped=0 reason=ok` (181 before), twice in a row.
  - `internal/store`:
    - a new mailbox's folders, roles and UIDVALIDITY, the same after a restart;
    - append, flags, a flag change that changes nothing, and expunge with its files removed, all the same after a restart; a UID never given twice;
    - keyword and flag limits;
    - a torn last record in three shapes, dropped, cut off and followed by new records;
    - damage in the middle stopping that folder alone, with an alarm;
    - a snapshot when the log grows, and a crash before the log is cut;
    - failed log writes that change nothing on disk or in memory;
    - folder create, rename, delete, subscribe and the name rules;
    - the folder-list checks, and a delivered file getting its record once, with tenant B not seeing A's file.
  - `internal/delivery`: copies in INBOX with UID 1, the received time and the spool reference; a restart without duplicates in the index; a file without its record.
- **Fuzzing:** `FuzzReplay` (60 s), `FuzzApplyRecords` (90 s, frames each line itself so the fuzzer gets past the checksum) and `FuzzFolderList` (60 s), all clean. Every log that loads gives a snapshot that loads back to the same state, and the log over its own snapshot changes nothing.
- **`gofmt -l` and `go vet ./...`:** clean. **`php bin/test --go-image`:** 15 of 15 ok. **`php bin/test`:** `status=passed tests=979 assertions=14792 skipped=0 reason=ok` (no PHP changed).

**Work item #407 (M1 slice 5, the store, part 1), 2026-12-05:**
- **`php bin/test --go`:** `status=passed tests=181 assertions=0 skipped=0 reason=ok` (150 before), twice in a row. The run before had one flaky failure, the new daemon test reading `/healthz` before the worker had counted the entry as done; the test now waits for it, and the delivery tests then passed 10 times in a row. The race detector could not run (the test image has no cgo).
  - `internal/store`:
    - `store.Path` and the id forms, with `..`, separators, capitals and bad roots refused;
    - delivery, its modes, a repeat that writes nothing, and one tenant not seeing another's message;
    - `tmp/` emptied on start, and a link at a message's path refused;
    - a failure at each of the delivery's steps (no message or the whole one, nothing in `tmp/`, exactly one after the retry);
    - a reader error that leaves nothing, and no other package naming the store's directories.
  - `internal/delivery`:
    - two mailboxes and a postmaster alias with the exact prefix;
    - a missing recipient that waits with growing pauses and no duplicate;
    - a restart that finishes without a duplicate;
    - two kinds of damaged spool file that are never delivered;
    - the worker woken by a commit, the `Received` forms, and logs without addresses.
  - `internal/directory`: the SMTP verdicts, `Resolve`, logins, 20 kinds of refused file (with no secret in an error), and the file's permissions.
  - `internal/passhash`: the format against `crypto/pbkdf2`, the refused forms, and the defaults.
  - `cmd/mk-mail`:
    - from SMTP to both mailboxes, with `550 5.1.1` for an unknown address and `/healthz` counters;
    - bad mailbox settings stop the daemon without logging a secret;
    - an unusable store keeps mail in the spool.
  - `cmd/mk-admin`: `hash-password` (standard input, the limits, never printing the password), `new-id`, `check-mailboxes`.
- **Fuzzing:** `FuzzParse` (mailbox file) and `FuzzVerify` (stored hashes), 60 s each, clean.
- **`gofmt -l` and `go vet ./...`:** clean. **`php bin/test --go-image`:** 15 of 15 ok. **`php bin/test`:** `status=passed tests=979 assertions=14792 skipped=0 reason=ok` (no PHP changed).

**Work item #406 (M1 slice 4, the MIME parser, part 2), 2026-12-05:**
- **`php bin/test --go`:** `status=passed tests=150 assertions=0 skipped=0 reason=ok` (137 before), twice in a row.
  - `internal/mimeparse`:
    - the decoders: base64 and quoted-printable round trips against the standard library's encoders, broken input case by case with the defect it gets, 7bit and 8bit pass-through, charset checks, and the same result however the stream is cut;
    - the defects found during the parse, with part and position; `DecodeBody` and `DecodeText` with their bounds, truncation and the charsets;
    - a forwarded message with an attached multipart: the tree, the decoded texts, both envelopes, the body structure with its extension data;
    - line counts as IMAP counts them, the depth and part limits with attached messages, and the address bounds;
    - the memory budget with body checks: a 25 MiB message of 500 parts about 0.58 MiB, 1,000 header lines of 1 KB about 0.16 MiB.
- **Fuzzing:** the new `FuzzDecodeBody` (round trips through `encoding/base64` and `mime/quotedprintable`, output never longer than input, the same result however the stream is cut), and `FuzzParseHeader` and `FuzzParseStructure`, which now also build `BODYSTRUCTURE`, every `ENVELOPE` and bounded decodes of every part. 60 s each for all five targets, then 600 s for the structure target (8.6 million inputs) and 300 s for the decoder, all clean.
- **`gofmt -l` and `go vet ./...`:** clean. **`php bin/test --go-image`:** 15 of 15 ok. **`php bin/test`:** `status=passed tests=979 assertions=14792 skipped=0 reason=ok` (no PHP changed; the first run was stopped at a 10-minute limit while fuzzing ran alongside, the second passed).

**Work item #405 (M1 slice 3, the MIME parser, part 1), 2026-12-05:**
- **`php bin/test --go`:** `status=passed tests=137 assertions=0 skipped=0 reason=ok` (100 before), twice in a row.
  - `internal/mimeparse`:
    - seven real-world shaped messages in `testdata/messages/` (plain, alternative, mixed with attachments, signed, forwarded `message/rfc822`, folded and encoded headers, a bounce), each parsed without a defect and with its ranges, fields and parameters checked;
    - a test per limit at its exact edge (1 MiB, 1,000 fields, 64 KiB, depth 10, 500 parts) and the NUL refusal;
    - a case per defect, with its part and position, and that legal or obsolete forms are not defects;
    - strict delimiter matching, body ranges, LF-only files, digests;
    - addresses, media types with RFC 2231, encoded words and the decoding bound;
    - the memory budget: at most 1 MiB allocated per parse; a 25 MiB message of 500 parts takes about 0.4 MiB, 1,000 header lines of 1 KB about 0.12 MiB, 1,000 lines of 64 KiB are refused at 1 MiB, and a 25 MiB line costs one line buffer;
    - every description is checked for ranges inside the file and their parents, a consistent tree and unique defects.
  - `cmd/mk-admin`: `parse` prints the description, refuses with the name and position, and its help still lists only what exists.
- **Fuzzing:** `FuzzParseHeader`, `FuzzParseStructure`, `FuzzParseAddressList` and `FuzzParseMediaType`, 60 s each through `php bin/test --go-fuzz`, then 300 s each for the header and structure targets, all clean. The first run found one bug, an inner multipart ending inside its own delimiter line when an outer delimiter follows at once; it is fixed, both inputs are permanent seeds, and a named test covers it.
- **`gofmt -l` and `go vet ./...`:** clean. **`php bin/test --go-image`:** 15 of 15 ok. **`php bin/test`:** `status=passed tests=979 assertions=14792 skipped=0 reason=ok` (no PHP changed).

**Work item #404 (M1 slice 2, the inbound spool), 2026-12-05:**
- **`php bin/test --go`:** `status=passed tests=100 assertions=0 skipped=0 reason=ok`, three runs in a row (81 before).
  - `internal/spool`: 15 tests.
    - The exact write order, the files' contents, modes 0600 and 0700.
    - The `250` held back until the last directory sync.
    - Failure injection at each of the 14 steps: an error, nothing left behind, and the next message accepted.
    - The crash matrix: the writer killed at every step, then a replay. The acknowledged messages survive intact. The interrupted one is gone, or complete only when killed after its last rename.
    - The replay of every broken shape.
    - The cap in files and in bytes, with reservations for messages being written, and `452 4.3.1` to DATA over SMTP.
    - The 80 % alarm.
    - A full disk at write, sync, rename and directory sync answering `451 4.3.0` over SMTP.
    - The bytes spooled equal the bytes received: dot-stuffing, 8-bit, 998-byte lines.
    - 10 concurrent sessions with their own entries.
    - An unusable directory retried and recovering.
    - The ceilings and the ids.
    - The envelope reader, against 30 malformed inputs.
  - `cmd/mk-mail`:
    - the daemon spools accepted mail and `/healthz` shows it;
    - an unusable spool answers `451` and `/healthz` says so;
    - bad spool settings stop the daemon.
  - `internal/health`: 1 new test.
- **Fuzzing:** `FuzzReadEnvelope` starts from 5 seeds in `testdata/fuzz/`. It ran 60 s through `php bin/test --go-fuzz`, about 4.8 million inputs, without a failure.
- **`gofmt -l` and `go vet ./...`:** clean.
- **`php bin/test --go-image`:** `status=passed tests=15`. In the container the spool is unavailable (a read-only root, no volume yet), and the daemon stays healthy.
- **Whole PHP suite:** `status=passed tests=979 assertions=14792 skipped=0 reason=ok`; no PHP changed.

**Work item #403 (M1 slice 1, SMTP receive), 2026-12-05:**
- **`php bin/test --go`:** `status=passed tests=81 assertions=0 skipped=0 reason=ok`, three runs in a row (28 before; the count includes subtests).
  - `internal/smtpd`: 44 tests, over `net.Pipe` and a loopback listener:
    - the parsers;
    - each command and each refusal;
    - the no-open-relay cases of e2e test 3 (13 paths);
    - each limit: connections in total, per source and per minute, the bounded source table, commands, messages, recipients per message and per session, size, line lengths, a line without an end, idle, DATA and session time, the tarpit, the error limit, the early talker;
    - bare CR and LF, including both SMTP smuggling ends;
    - pipelining; STARTTLS with a certificate made in the test, its reset, TLS below 1.2, and commands pipelined behind it;
    - a reply a Deliverer cannot use to inject a line; a panic that ends only its session; shutdown with `421`;
    - a log without addresses or bodies; the config's ceilings.
  - `internal/traceid`: 3 tests. `cmd/mk-mail`: 3 new tests (the daemon speaks SMTP and answers `451`; without domains it defers recipients; a bad host name stops it). `internal/health`: 1 new test.
- **Fuzzing:**
  - `FuzzParseCommand` and `FuzzParseAddress` start from 14 seeds in `testdata/fuzz/`;
  - through `php bin/test --go-fuzz`, each ran 60 s, about 6 million inputs, without a failure;
  - `--go-fuzz-targets` now lists four targets.
- **`gofmt -l` and `go vet ./...`** in the `tests-go` service: clean.
- **`php bin/test --go-image`:** `status=passed tests=15`. The container is healthy only after its SMTP listener is open, so `mk-mail` binds `:25` as uid 10001 with every capability dropped, and no Dockerfile or compose change was needed.
- **Whole PHP suite:** `status=passed tests=979 assertions=14792 skipped=0 reason=ok`; no PHP changed.

**Work item #402 (M0 slice 4, CI for Go, fuzzing and the pre-push hook), 2026-12-05:**
- **Whole suite:** `status=passed tests=979 assertions=14792 skipped=0 reason=ok`. That is 25 new tests:
  - `Unit\PrePushGoCheckTest` (11): Go missing, no `origin/develop`, an unchanged tree, only changed packages checked, a vet failure that blocks, one already red on `develop` that does not, gofmt new and old, a parse error, gofmt missing;
  - `Integration\PrePushHookTest` (5): the hook and `bin/pre-push` without Go, without PHP, and a check that could not run;
  - `Unit\GoTestRunTest` (9): fuzz targets from `go test -list`, the fuzz command, and seven refused arguments.
- **Each suite alone:** unit 486 tests, 2734 assertions; integration 266 tests, 2234 assertions.
- **`php bin/test --go`:** `status=passed tests=28`.
- **Fuzzing through `bin/test`:**
  - `--go-fuzz-targets` found `FuzzParseGoMod` and `FuzzParseDependencies` in `./internal/depspolicy`;
  - `--go-fuzz ./internal/depspolicy FuzzParseGoMod 10` passed;
  - a throw-away target that fails (written, run, then deleted) gave exit 1, and its failing input was copied to the corpus folder.
- **`php bin/pre-push`** on this machine, which has no Go: "Go checks skipped: go not installed", exit 0.
- **The workflows** parse as YAML with the right triggers, concurrency and actions. They are not run by the suite; their first real run is on this pull request.

**Work item #401 (M0 slice 3, the image and the local compose services), 2026-12-05:**
- **Whole suite:** `status=passed tests=954 assertions=14731 skipped=0 reason=ok`. That is 21 new tests: `Unit\MailserverImageCheckTest`, one more in `Unit\GoTestRunTest`, and `Architecture\MailserverContainerRulesTest`.
- **Each suite alone:**
  - unit: 466 tests, 2687 assertions;
  - architecture: 25 tests, 816 assertions;
  - e2e (the SMTP intake, whose tear-down now names the `mailserver` profile too): 3 tests, 45 assertions.
- **`php bin/test --go`** through the `tests-go` service: `status=passed tests=28 assertions=0 skipped=0 reason=ok`.
- **`php bin/test --go-image`:** `status=passed tests=15`, all 15 checks ok:
  - it builds;
  - Docker reports it healthy;
  - the health check is the binary;
  - it runs as 10001:10001, configured and as seen in `docker top`;
  - the root filesystem is read-only;
  - every capability is dropped, and `no-new-privileges` is set;
  - no port is published;
  - `/bin/sh` and `sh` cannot be started;
  - `mk-mail healthcheck` and `mk-admin` run inside the container.
- **The first run found** that `docker top` needs the PID column in a custom format, so the check asks for `pid,uid,args`.
- **No leftovers:** after the runs, no `mailkern-test-…` container, network or volume was left.

**Work item #400 (M0 slice 2, the Go test guard), 2026-12-05:**
- **Whole suite:** `MAILKERN-TESTS: status=passed tests=933 assertions=14668 skipped=0 reason=ok`. That is 16 new unit tests: `Unit\GoTestRunTest` and three in `Unit\TestRunVerdictTest`.
- **Unit alone:** 450 tests, 2660 assertions.
- **`php bin/test --go`:** `status=passed tests=28 assertions=0 skipped=0 reason=ok`.
- **`php bin/test --testsuite mailserver-e2e`:** `status=passed tests=18 assertions=0 skipped=18 reason=ok`.
- **Real failures through `bin/test --go`, each exit 1:**
  - a filter that matches nothing reads `zero-tests: 5 test file(s) exist but no test ran`;
  - a package that does not exist reads `build-failed`;
  - a throw-away test that panicked (written into `internal/version`, run, then deleted) reads `1 test(s) failed: TestProbePanics, with a panic`, with the test's output above the line.

**Work item #399 (M0 slice 1, the Go module), 2026-12-05:**
- **Where the Go tests ran:** the official `golang:1.27.4-alpine3.24` image, pinned by digest `sha256:70bd7dde…b280`, which the owner approved in question 350. It ran with `--network none` and `GOTOOLCHAIN=local`, from `mailserver/`.
- **Format and vet:** `gofmt -l .` listed nothing, and `go vet ./...` was clean.
- **Tests:** `go test ./...` passed 28 top-level tests (58 with subtests) in 5 packages.
- **Fuzzing:** `FuzzParseGoMod` ran 20 s with 4.1 million inputs, and `FuzzParseDependencies` ran 20 s with 5.4 million. Neither crashed.
- **Build:** `go build ./cmd/...` built `mk-mail` (10.7 MB) and `mk-admin` (2.4 MB).
- **PHP suite:** the whole suite is unchanged by this slice and still passes: `MAILKERN-TESTS: status=passed tests=917 assertions=14605 reason=ok`.

**Work item #377 (the mail server's design and specification), 2026-12-05:**
- **The whole suite** ran in the Linux container on this pull request, merged with `develop` and `main`: `MAILKERN-TESTS: status=passed tests=917 assertions=14605 reason=ok`. The 4 new tests are in `Architecture\MailserverSpecTest`.
- **Alone,** architecture passed 20 tests with 780 assertions.
- **The new suite,** `php bin/test --testsuite mailserver-e2e`, reads `status=passed tests=18 assertions=0`. Every one of the 18 tests is skipped, as it should be until its milestone is built (M0 adds a skipped count to that line).
- **The guard was checked by hand:** a test moved to another milestone made it fail, naming the test.

**Work item #21 (the live SES check script), 2026-12-05:** the whole suite ran in the Linux container on this pull request: `MAILKERN-TESTS: status=passed tests=913 assertions=14481 reason=ok`, 45 tests of them new. Alone, architecture passed 16, unit 434 and integration 261; the table has the new unit and integration counts, the other suites are unchanged. The script was also run on this PC: a dry run, and one real request to production with a made-up key, which stopped at `/v1/me` with the 401 problem shown and the key masked. That checks the TLS transport on Windows and the failure report; nothing was sent.

**Daily run, 2026-12-05:** the whole suite ran in the Linux container on `develop` merged with `main` (the same code as release #368): `MAILKERN-TESTS: status=passed tests=868 assertions=14008 reason=ok`. For the release (PR #31) it passed the same on the release commit, with e2e 3/45, `composer audit` clean and `npm audit --omit=dev` in `smtp/` at 0 vulnerabilities.

`php bin/test` runs on the host and builds and runs the Linux test container (PHP 8.5 FPM Alpine, MariaDB 12.3, Redis 8.10). Every suite ran in that container on the working tree of work item #25 (slice 11, SMTP intake), all together and then each alone, and the e2e suite on its own (`php bin/test --testsuite e2e`, which adds the `smtp-e2e` Haraka container):

```
MAILKERN-TESTS: status=passed tests=868 assertions=14008 reason=ok
MAILKERN-TESTS: status=passed tests=3 assertions=45 reason=ok      (e2e)
```

| Suite | Tests | Assertions |
|---|---|---|
| architecture | 25 | 816 |
| unit | 486 | 2734 |
| integration | 266 | 2234 |
| contract | 75 | 3344 |
| isolation | 30 | 2819 |
| mcp | 15 | 736 |
| ui | 82 | 2109 |
| e2e | 3 | 45 |

For #25 the first full run found two UI tests that list the tenant's tabs exactly and now include *SMTP*. The first e2e runs found three things:
- Haraka runs `queue_outbound`, not `queue`, for a signed-in client, so its own outbound queue took the message inside the test container. The store hook now answers both and never falls through.
- Haraka 3.4's envelope address is a property, not a method.
- `compose down` left the `smtp-e2e` service of the profile behind. `bin/test` now names the profile when it tears down.

The proof of the SMTP tab (`tests/Browser/smtp-proof.mjs`, 3 rows) passed all 25 checks; the screenshots are in `docs/screenshots/2026-12-05-smtp/`, without the two that show a key's secret.

For #290 the full suite passed 851 tests, and the first full run passed, with the four tests of `Integration\PublicUrlSubscriptionTest` new; `docker compose config` accepts both compose files. For #345, the first full run passed; before it, focused runs found the existing retention tests that compared the settings with two keys (unit, contract, isolation, UI), a test helper named like PHPUnit's final `count()`, and the schema's generic "is out of range" winning over the 30-day message. Schema refusals of a number now name the bound.

The proof of the retention settings (`tests/Browser/retention-proof.mjs`, run with `bin/proof` on 3 rows) passed all 35 checks again with the two new fields on both forms; no new proof was run for this item, whose UI is two form fields and a line on the usage pages, covered by `Ui\AuditUsageRetentionPagesTest`. For #304 the full suite passed 829 tests and the proof of the notices 31 checks. The proof of password as text and view as passed 61 checks, parent tenants 65. Earlier proofs: usage, 51 checks; webhooks, 86 checks; SES feedback, 62 checks; *Add member* with an initial password, 60 checks; messages, 70 checks; suppressions, 60; sending domains, 58; SES connections, 50; *Add member* with a link, 36; the row menus (PR #7), 334.

## Open questions to the owner

1. **The licence.** Answered 2026-12-09: AGPL-3.0-only plus a commercial licence (`LICENSING.md`, work item #14).
2. **The mail server's decisions D1 to D12** (`docs/MAILSERVER.md`, section 10). Each is needed by a named milestone. The first to matter is D3: whether inbound port 25 reaches `ryzen-prod`. Hetzner blocks 25 and 465 on Cloud servers by default, and it is not yet known whether `ryzen-prod` is a Cloud or a dedicated server.

Decision 11 (append-only records are read-only) was answered yes on 2026-12-04.
