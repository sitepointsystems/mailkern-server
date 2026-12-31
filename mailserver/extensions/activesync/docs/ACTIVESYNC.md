# ActiveSync

> **Using ActiveSync is at your own risk: Microsoft holds patents on the ActiveSync protocol, and you should obtain a licence from Microsoft before you use it.**

Mailkern can answer Exchange ActiveSync, the protocol phones use for an "Exchange" account. It is **off by default everywhere**: for every mailbox, on every installation, including Mailkern's own service. Nothing is served until a tenant member turns it on for a mailbox. Mailkern itself holds no licence from Microsoft for ActiveSync, and neither turning it on nor the AGPL gives you one: [LICENSING.md](../LICENSING.md).

This is work items #778, #809, #779 (the mail class), #780 (contacts, calendars, meetings and the directory), #781 (notes and tasks), #782 (push, out of office and the device list) and #783 (Android, Outlook mobile, the set-up page and the device test sheet), the ActiveSync slices #778 to #783. The rules above were set on 2026-12-10.

## Turning it on for a mailbox

What the installation needs first (the proxy route and two settings) is in [OPERATIONS.md](OPERATIONS.md).

1. Read the statement at the top of this page. You decide whether to obtain a licence from Microsoft.
2. In the admin, open the tenant, its **Mailboxes** tab, the mailbox, then **Edit**.
3. Under **May log in with**, tick **Exchange ActiveSync**. The same statement is shown next to the checkbox.
4. Save. Within a minute the mail server lets that mailbox log in with ActiveSync.

Through the API, list `activesync` in the mailbox's `protocols`, for example `{"protocols": ["imap", "smtp", "jmap", "caldav", "activesync"]}` in `PATCH /v1/tenants/{tenant}/mailboxes/{mailbox}`. A new mailbox without `protocols` gets every protocol but `activesync`.

To turn it off again, untick it (or leave `activesync` out of `protocols`). The phone's next request is answered 404.

While it is on, the mailbox's **Set up on a phone or computer** page (and `GET /v1/tenants/{tenant}/mailboxes/{mailbox}/setup`, in the list `extensions`) also offers ActiveSync: the server and the user name, and the same statement as next to the switch. While it is off, the page does not mention it at all and the list does not hold it.

**The user name is the full address** (#1426). iOS fills the Username field with the part before the @ alone, and the server refuses that (401): type the whole address there, and leave Domain empty. The one-account profile already writes the full address as `UserName`.

The server does **not** accept a bare local part. On a shared mail host, the host name says nothing about the domain, so `alice` could be a mailbox in any domain of any tenant. Picking one would sign a phone in to a guessed account, or let a password be tried against several. IMAP, SMTP, CalDAV and CardDAV take the full address only too, so the login is the same everywhere.

### The profile as one Exchange account (#1420)

The page's Apple profile, with separate accounts, holds three account payloads: IMAP and SMTP, CalDAV and CardDAV. iOS lists each one as an account of its own, so it adds three accounts. While ActiveSync is on, the page offers two profiles, and the person picks one:

- **One Exchange account (iPhone, iPad):** one `com.apple.eas.account` payload (`EmailAddress`, `Host`, `SSL`, `UserName`, `Password`), and nothing beside it. iOS shows it as one account with Mail, Contacts, Calendars, Reminders and Notes, as for iCloud or Exchange. The statement at the top of this page is shown next to it, on the set-up page and on the page the link opens.
- **Separate accounts (iPhone, iPad, Mac):** the profile as before.

Apple's Device Management reference (`mdm/profiles/com.apple.eas.account.yaml`) gives the Exchange payload for iOS, iPadOS and visionOS only. On macOS it is `n/a`, so a Mac takes the separate accounts.

Both kinds have the same profile identifier. Installing one on a device replaces the other there, so the mail is never there twice. Both use the one-time link and an app password made for that device alone, as before.

Through the API: `POST .../setup/profile-links` takes `kind`, `separate` (the default) or `exchange`. `exchange` is refused with 409 `profile_unavailable` while ActiveSync is off for the mailbox, and checked again when the link is opened. `GET .../setup` lists it in `profile.kinds`, with whether it can be made now. With ActiveSync off, nothing changes: one profile, as before.

The installation also needs the proxy to send `/Microsoft-Server-ActiveSync` on the mail host to mk-mail's JMAP listener ([OPERATIONS.md](OPERATIONS.md)). mk-mail serves ActiveSync only with the control plane (`MK_MAIL_CONTROL_PLANE_URL`); with a mailbox file it does not serve it at all.

## What it serves now

| Part | State |
|---|---|
| The switch: the `activesync` mailbox protocol, off for every mailbox | Built (#778) |
| HTTP ([MS-ASHTTP]): `OPTIONS` and `POST` on `/Microsoft-Server-ActiveSync`, the plain query and the base64 query, versions 14.0, 14.1, 16.0 and 16.1 | Built (#778) |
| WBXML ([MS-ASWBXML]): the codec, with the code pages AirSync, FolderHierarchy, Provision and Settings | Built (#778) |
| WBXML for mail: Email, Email2, AirSyncBase, Tasks (a message's flag), Move, GetItemEstimate, ItemOperations, ComposeMail, Search and Find | Built (#779) |
| Provision ([MS-ASPROV]): an empty policy and the policy key handshake | Built (#778) |
| Settings: device information (stored per device) and user information | Built (#778, #809) |
| FolderSync ([MS-ASCMD] 2.2.1.5): the IMAP folders and the standard folders, with sync keys and changes (Add, Update, Delete) | Built (#809) |
| FolderCreate, FolderUpdate and FolderDelete on IMAP folders, the standard folders protected | Built (#809) |
| Per-device state in the mailbox store: device information, folder hierarchy sync keys, folder id map | Built (#809) |
| A one-minute login cache, so a polling phone does not reach the control plane on every request | Built (#809) |
| The mobile Autodiscover: the POX mobilesync answer and JSON `Protocol=ActiveSync` | Built (#809) |
| Sync of mail ([MS-ASEMAIL]): adds, read and flag changes, deletes, both ways; filter type and window size; plain, HTML and MIME bodies with truncation and preview; attachments | Built (#779) |
| GetItemEstimate, MoveItems, ItemOperations (a whole message, an attachment, EmptyFolderContents) | Built (#779) |
| SendMail, SmartReply and SmartForward through the submission path, with SaveInSentItems | Built (#779) |
| Search of the mailbox (Store `Mailbox`), and Find (16.1) | Built (#779) |
| Drafts (16.0 and 16.1): a draft added, changed or sent from the device | Built (#779) |
| WBXML for contacts and calendars: Contacts, Contacts2, Calendar, MeetingResponse, ResolveRecipients and GAL | Built (#780) |
| Sync of contacts ([MS-ASCNTC]) on the CardDAV store and of calendars ([MS-ASCAL]) on the CalDAV store, both ways, every address book and calendar a folder | Built (#780) |
| Meeting requests in the Inbox, and MeetingResponse (accept, tentative, decline) | Built (#780) |
| ResolveRecipients and the address book search (Search `GAL`, Find), from the tenant's directory and the mailbox's contacts | Built (#780) |
| WBXML for notes: Notes (Tasks was there already) | Built (#781) |
| Sync of notes ([MS-ASNOTE]) on the one notes store (the IMAP Notes folders, which IMAP and JMAP read), both ways | Built (#781) |
| Sync of tasks ([MS-ASTASK]) on the CalDAV to-dos (VTODO), both ways, every task list a folder; task lists made, renamed and deleted | Built (#781) |
| WBXML for push: Ping | Built (#782) |
| Ping ([MS-ASCMD] 2.2.1.13): push, woken by the same change notifications as JMAP push and IMAP IDLE | Built (#782) |
| Settings: out of office, from and to the mailbox's vacation response | Built (#782) |
| The device list on the mailbox page and in the API, with "Remove device" | Built (#782) |
| SmartReply and SmartForward add the original's text, as Exchange does (Android's clients rely on it) | Built (#783) |
| Android's Exchange clients: recorded walks of the AOSP client at 14.1 and of Samsung Email at 16.1 | Built (#783), see "Android" |
| The Exchange account route on the set-up page, only while the switch is on | Built (#783) |
| Remote wipe | Not offered (see "Devices") |

Every command not served answers HTTP 501 (ValidateCert, GetAttachment and the like). `OPTIONS` lists only the commands that are served (`MS-ASProtocolCommands: Provision,Settings,FolderSync,FolderCreate,FolderUpdate,FolderDelete,Sync,GetItemEstimate,ItemOperations,MoveItems,SendMail,SmartReply,SmartForward,Search,Find,MeetingResponse,ResolveRecipients,Ping`). A phone gets through the account set-up, reads, files and sends mail, keeps its contacts, calendars, notes and tasks with the same ones the web, IMAP, JMAP, CalDAV and CardDAV clients see, and is told of new mail, events, contacts, notes and tasks at once (Ping).

## Mail

Mail is the mailbox's IMAP folders, read and changed in place: there is no second copy, so a change on one side shows on the other.

- **Ids.** An item's server id (and a search result's long id) is `<collection id>:<UID>`. An attachment's file reference is `<collection id>:<UID>:<part>`. A message moved to another folder gets a new id there, as it gets a new UID.
- **Server to device.** Sync sends what the device is missing since its sync key: deletes, changes of the read state and the flag, and new messages (the newest first, only those inside the filter: 1 day, 3 days, a week, 2 weeks or a month).
- **The mail window** (#2623). A phone gets at most a month of mail, also when it asks for everything ("No limit", or no filter): whole mailboxes of tens of thousands of messages made Mail on the iPhone slow. A phone set to less gets less. Older mail leaves the phone as SoftDeletes, after the new mail and the read marks, and **stays in the mailbox**; search on the server finds it. Drafts and calendars are not capped. The operator changes it with `MK_EXT_ACTIVESYNC_MAIL_WINDOW` in the environment of mk-mail: 1, 3, 7, 14 or 31 days, or 0 for no cap (`docker-compose.yml` does not pass it on; [OPERATIONS.md](OPERATIONS.md) says how to set it). The Apple profile sets the phone's "Mail Days to Sync" to the same.
- **Options** ([MS-ASCMD] 2.2.3.125.6). The options of a Sync are kept for the ones after it, and new ones replace them whole: without a FilterType the device has no filter of its own. The options of a Sync that only fetches items count for that answer alone (#2622). A message the device has that falls outside the filter is a `SoftDelete`. A message marked `\Deleted` on IMAP counts as deleted. `WindowSize` (100 by default, at most 512) bounds a collection and the whole request; so do 2 MiB and 5 seconds of work, after at least one item, so that a phone on a slow line gets every answer whole (#2483). The rest is `MoreAvailable`. The device's own changes are not sent back to it.
- **Device to server.** Read and unread, flag and unflag set `\Seen` and `\Flagged`. Delete moves the message to the Trash, or removes it when it is in the Trash, when the device sends `DeletesAsMoves` 0, or when there is no Trash. `Fetch` returns one message.
- **Bodies.** The device's `BodyPreference` decides: HTML where it asks for HTML (a plain message comes as HTML), plain text where it asks for that (an HTML-only message is made text), and the whole MIME message when it asks for MIME and allows it with `MIMESupport` 2 (or 1, for S/MIME messages). `TruncationSize`, `AllOrNone` and `Preview` (at most 255 characters) are honoured. A mail made of several texts shows them all, in order: an empty text part before the HTML, Apple Mail's text before and after a file, a mailing list's footer. Of a `multipart/alternative` the form asked for is shown, or the other one when that is blank. A text with a file name stays an attachment. A mail beyond the parser's limits shows what follows its header, as it is in the file (#2483). The options a device sent are remembered, so a later Sync may leave them out.
- **Sync keys.** Each collection has its own: 0 starts over, the current key goes on, and the key before is answered again from where it was (a lost answer). Any other key is status 3, and the device starts the collection over.
- **An empty Sync** repeats the device's last full Sync with the current keys; a `Partial` one adds the collections it names. Without a full Sync before, it gets status 13.
- **Wait and HeartbeatInterval.** A Sync with either is held while nothing has changed in its folders, for at most 45 seconds, then answered with no changes. It looks again when the stores tell of a change (as Ping does) and every 2 seconds besides. Real push is Ping, below.
- **Not mail.** Contacts, calendars, notes and tasks are below. The Outbox syncs empty, and a device's change there is refused (status 6).
- **GetItemEstimate** counts what the next Sync would send, without a window.
- **MoveItems** moves between IMAP mail folders, and an event between calendars (#2486) (status 3, with the new id). The device's state follows the move, so neither a Delete nor an Add comes back for it.
- **ItemOperations.** Fetch of a message by collection and server id, or by a search result's long id, with the body options of Sync. Fetch of an attachment by file reference, base64 in the answer (at most 32 MiB decoded; a larger one is fetched with `Range`). Multipart answers are not offered. `EmptyFolderContents` empties a mail folder, and with `DeleteSubFolders` removes the folders below it that are not standard ones.
- **Sending.** SendMail, SmartReply and SmartForward go down the same submission path as port 587 and JMAP: the same recipient checks, limits, DKIM signing and outbound path. Every From and Sender must be the mailbox's address or one of its aliases; a message without From gets the mailbox's address. The recipients are To, Cc and Bcc; Bcc is taken out of the message sent and kept in the copy `SaveInSentItems` puts in Sent. SmartReply and SmartForward add the original below the device's text, as [MS-ASCMD] says the server does and Exchange does (#783): a line `-----Original message-----`, the original's From, Sent, To, Cc and Subject, and its text, in the message's text part and in its HTML part (before `</body>`, the original's HTML there). A forward with no text part at all gets one. This is left out when the device sends `ReplaceMime`, when the device's text already holds the start of the original's text (a device that quoted it itself; quote marks and line breaks do not matter), and for a part in a charset Mailkern does not decode. SmartReply adds `In-Reply-To` and `References` when they are missing, and marks the original answered. SmartForward adds the original's attachments, unless the device sends `ReplaceMime`, and marks the original `$Forwarded`. A `ClientId` sent again within a day is not sent twice (status 118). A refused recipient is status 116, a message too large 122, a refused sender or another refusal 120, a temporary failure 111.
- **Search and Find** look for the text in the folders named (and those below with `DeepTraversal`) or in every mail folder, the newest first. Results come 100 at a time, fewer when their bodies reach the 2 MiB or 5 seconds of a Sync answer (Search; the `Range` answered says how far it came), and the total counts every message that matches.
  - **Matching** is that of the webmail's search (decision D15, [SEARCH-INDEX.md](../../../../docs/SEARCH-INDEX.md), "5.6 as built"): each word from the start of a word, in any case and any order, in the subject, the addresses (Bcc too, on mail the person sent) or the text. Words in quotes have to stand together.
  - **The word index answers.** A message it does not hold yet is read instead, so a search finds the same while the index is being built, only slower. The limits of 5,000 messages and 20 seconds are gone.
  - **Limits:** 256 bytes and 16 words of text; more is answered as a bad request, as before. Words in quotes are checked in the newest 2,000 messages that have them all.
  - A search of the address book (`GAL`) is under "The directory", below.
- **Drafts (16.0, 16.1).** A draft added on the device (recipients, subject, importance, a plain or HTML body, new attachments) becomes a message in the IMAP Drafts folder, `\Draft` and `\Seen`. A draft changed on the device is made again with a new id, because an IMAP message cannot change; its next Sync tells it the old one is gone and the new one is there. `Send` sends it through the submission path and files it in Sent. 14.x devices do not add drafts (status 6).
- **State.** Each device's mail state is in the same `settings/activesync.json`: per collection, the sync keys, the UIDs the device has (as ranges), the last change sent, and its options. If the file would grow over the store's 4 MiB limit for a setting, the oldest snapshots, then the mail state of the device seen longest ago, are dropped; that device resyncs its mail.

### Not verified, and the device check

Built from Microsoft's specifications and the published token tables, tested with recorded exchanges and round trips against the IMAP store, **not yet tried on a device**. Points that only a device can settle:

- whether iOS uses Find or Search for a server search (both are served);
- whether iOS quotes the original itself under a SmartReply (Mailkern then adds nothing, as it finds the quote) or leaves it to the server (Mailkern adds it). Android's AOSP client leaves it to the server; that is settled from its code (#783);
- the order of elements in a Sync answer, which the specification does not fix (Mailkern sends SyncKey, CollectionId, Status, Responses, MoreAvailable, Commands).

The check on an iPhone, with ActiveSync turned on for a test mailbox:

1. Add the account (Settings, Mail, Accounts, Add Account, Microsoft Exchange) with the mailbox address and an app password. Mail is listed with its switch.
2. The Inbox shows the last messages. Open one with an attachment: the text and the attachment open.
3. Mark a message read, and another unread; flag one. Check in the webmail or an IMAP client that the same happened. Mark one read there: within a fetch the iPhone shows it read.
4. Move a message to Archive; delete one (it goes to Trash, and is in Trash in the webmail).
5. Send a new message to an outside address, and reply to a message with an attachment added. Both arrive; both are in Sent.
6. Forward a message with an attachment: the attachment arrives with it.
7. Search the mailbox for a word in an older message: it is found.

For what does not work, look at the mail server's log at that time ("The request log", below).

## Contacts and calendars

Contacts are the mailbox's CardDAV address books and calendars its CalDAV calendars: the same objects CardDAV, CalDAV and JMAP clients and the web read and change, with no second copy. Each address book is a contacts folder and each calendar that holds events a calendar folder; the default ones are the device's main Contacts and Calendar.

- **Ids.** An item's server id is `<collection id>:<JMAP id>`, the id the object keeps on JMAP as well.
- **Changes are merges.** When a device changes an item, each field it sent is compared with that field as Mailkern showed it, and only a field that differs touches the stored vCard or iCalendar object. A contact or event a device sends back unchanged is not written at all, and the stored object stays byte for byte as it was. What ActiveSync cannot say (other vCard properties, attachments, X- properties, a second alarm, a recurrence rule it has no form for) stays as it is. A field the device leaves out is removed, unless the device listed the fields it supports (`Supported`, sent with sync key 0) and that one is not among them. The notes of a contact and the description of an event are the exception: left out, they stay (devices leave out a text they did not edit, or got truncated); sent empty, they are cleared.
- **Both ways.** Sync sends what changed since the device's key (Add, Change, Delete), and takes the device's Add, Change, Delete and Fetch. The device's own changes are not sent back to it. An Add sent again (a lost answer) does not make a second item. The calendar filter (2 weeks to 6 months back; 0 is everything) leaves out events that ended before it; a recurring event without an end is always in.
- **Contacts ([MS-ASCNTC]).** The names, company, department and job title, three e-mail addresses, the phone numbers by kind (mobile, two work, two home, work and home fax, pager, car, company main), the work, home and other address, birthday and anniversary, categories, web page, notes, nickname, spouse, assistant, manager, three IM addresses, the phonetic names, and the photo when it is at most 48 KiB (a larger photo is not given to the device, and the device's change does not remove it). A contact added on the device becomes a vCard 3.0 in the address book.
- **Calendars ([MS-ASCAL]).** Subject, location, description, start and end, all-day events, the time zone (the device's 172-byte time zone is turned into a named zone, or into a VTIMEZONE of its own when it matches none), busy status, sensitivity, the first reminder, categories, organizer and attendees with their answers, and recurrence: daily, weekly, monthly by day or by weekday, yearly by day or by weekday, each with interval, count or end. Exceptions are a deleted instance (EXDATE) or a changed one (an override with its own time, subject, location, description, reminder, busy status). An event added on the device becomes an iCalendar object in the calendar.
- **Meetings the account organizes.** A change that matters to the attendees (time, subject, location, attendees, recurrence) raises the event's SEQUENCE. On 16.x the server sends the invitations, updates and cancellations, through the same scheduling as CalDAV (inside the tenant at once, outside by iMIP). On 14.x the device sends them itself with SendMail, so the server sends nothing, and nothing goes twice. An attendee's device cannot change the attendee list of someone else's meeting.

## Meetings

- **In the Inbox.** An invitation is already in the calendar, waiting for an answer: CalDAV scheduling puts it there (from a mailbox of the tenant at once, from elsewhere when the iMIP mail is delivered). The mail is shown to the device as a meeting request (`IPM.Schedule.Meeting.Request`, with its time, place, organizer and recurrence), so the phone offers Accept, Tentative and Decline. A cancellation and an answer are shown as such. The mail names its event, so the phone can connect the two ([MS-ASEMAIL] 3.1.4.7): from 16.0 by `calendar:UID`, the UID of the event in the calendar, before that by `GlobalObjId`. Until #2563 the mail had `GlobalObjId` at every version, which 16.x does not have, so an iPhone on 16.1 got no id it could compare.
- **MeetingResponse** answers for the mailbox, on the invitation in the Inbox or on the event in the calendar: the mailbox's PARTSTAT becomes ACCEPTED, TENTATIVE or DECLINED, through the same write a CalDAV client makes. A declined meeting leaves the calendar, as on Exchange; one instance of a series (`InstanceId`) is answered on its own. An invitation that is not in the calendar yet is put there when accepted, also one sent to an address the mailbox does not have (one that forwards here, a list): the mailbox then joins as an attendee of its own, as on Exchange (#2486). Before, that answer was refused (status 2) and the meeting was on the phone only. The request may name the mail by a search result's `LongId`, and the one instance of a meeting that is no series. The answer to the organizer: on 16.x the server sends it when the device asks (`SendResponse`); on 14.x the device sends it itself.
- **Answers without MeetingResponse** end in the calendar too (#2486). A reply the device sends to the organizer by mail (`METHOD:REPLY`, from one of the mailbox's own addresses) sets the answer of the event, or makes the event from the reply when it is not there. A meeting of another organizer that the device adds to its calendar stays that organizer's, with the answer the device gives, and nothing is sent for it. An event that still waits for an answer takes the one a device's change carries; an answer given before is changed by MeetingResponse or a reply only, so a phone's older copy does not undo it.
- **A meeting moved to another calendar** on the phone is moved here too, once (#2486). A phone does that with an Add in the one calendar and a Delete in the other, in either order, or with MoveItems. An Add whose `UID` is in another calendar of the mailbox moves that event: it keeps its series, its answers and what a phone cannot say, and the Delete that follows finds nothing. Before, the Add was refused and the Delete done, and the meeting was gone. Nothing is sent for a move; an event of the mailbox's own tells its attendees at 16.x when the phone changed it with the move. A calendar of another account on the phone (iCloud and the like) is not known to Mailkern.
- **A series** is answered whole with one MeetingResponse, on the mail or in the calendar (#2490); one occurrence is answered on its own with `InstanceId`.
- **Known limit.** The mail server puts an invitation in the calendar on delivery only when it names the address it was delivered to. One that names another address waits in the mail until it is answered, and a later change of it by the organizer is not applied by itself. When mail for such an address comes in regularly, make it an alias of the mailbox.
- **Meetings accepted before #2486** that are on the phone only: open the invitation again (in the Trash when the phone moved it there; move it back to the Inbox) and accept it once more, or ask the organizer to send it again. Do that before the account or its Calendars switch is turned off on the phone, which removes what only the phone has.

## The directory

The address book search (Search with Store `GAL`, and Find in 16.1) and ResolveRecipients look in the **tenant's directory**: the live mailboxes of the mailbox's own tenant, found by a part of their address or of one of their aliases. Another tenant's mailboxes are never found; the control plane answers only for the tenant of the login (`GET /internal/v1/tenants/{tenant}/directory`). At most 100 results.

ResolveRecipients also looks in the mailbox's own contacts. An exact address is resolved (status 1), a part of a name or an address with several matches is ambiguous (status 2, with up to `MaxAmbiguousRecipients` of them), nothing found is status 4. Certificates are not kept, so a request for them gets none (status 7); free and busy times (`Availability`) are not given.

### Not verified, and the device check

Built from Microsoft's specifications, tested with conversion round trips (with fuzzing), recorded exchanges against the real CardDAV and CalDAV stores, and round trips between those stores and a device (unchanged is byte-stable), **not yet tried on a device**. Points that only a device can settle:

- whether iOS sends `Supported` for contacts, and which fields; without it, a field iOS does not show could be removed when it changes a contact;
- how iOS sends a birthday (Mailkern reads a time from 13:00 UTC on as the next day);
- whether iOS sends the time zone of an event as one of the zones Mailkern names, or one of its own;
- whether iOS on 16.1 sends the meeting answer through MeetingResponse with `SendResponse`, as the specification says, or by mail as well. Both end in the calendar; the log line `activesync meeting answer` says which it was (`via`). Seen on 2026-12-29: MeetingResponse on the mail (`via` `mail`), and the reply sent by the server;
- whether Apple's Calendar sends Accept at once and announces an unanswered invitation, now that the mail names its event (#2563). Before, one Accept was sent only after a manual refresh in the calendar list. Check with a **new** invitation (a mail the phone has already is not sent again): the log should have a Sync with `sent` `mail:Add=1`, one with `calendar:Add=1` and `meetings` `3/5/1`, then the command `MeetingResponse` within seconds of the tap.

The check on an iPhone, with ActiveSync on for a test mailbox, and the same mailbox in the webmail and a CalDAV/CardDAV client (for example the Mac's Calendar and Contacts):

1. In Settings, Mail, Accounts, the account: turn on Contacts and Calendars. The address books and calendars of the mailbox are listed.
2. Add a contact on the iPhone with a name, a mobile number, an e-mail address and a birthday. It shows in the webmail and the CardDAV client. Change its job title there: the iPhone shows the change.
3. Add an event on the iPhone, weekly with a reminder. It shows in the webmail and the CalDAV client at the same local time. Move one instance there: the iPhone shows that instance moved.
4. Invite the test mailbox from another address (outside the tenant). The invitation is in the Inbox with Accept, Maybe, Decline; accept it on the iPhone. The organizer gets the acceptance, and the event shows as accepted in the webmail.
5. Write a new message and type the first letters of another mailbox of the same tenant: it is offered. A mailbox of another tenant is not.

## Notes

Notes are the mailbox's one notes store (work item #730, [JMAP-NOTES.md](../../../../docs/JMAP-NOTES.md)): the messages in Apple's format in the IMAP folder `Notes` and the folders below it. The iPhone's Notes app reads them over IMAP, JMAP clients and the web read them as Note objects, and ActiveSync reads the same messages. There is no second copy.

- **Folders.** `Notes` is the device's Notes folder (type 10) and each folder below it a user notes folder (type 17). A mailbox without a `Notes` folder shows a stand-in; the first note a device adds there makes the folder.
- **Ids.** An item's server id is `<collection id>:<note id>`, the note id being the one JMAP gives the note, from its `X-Universally-Unique-Identifier`. It stays the same when the note is edited, whichever protocol edits it.
- **Fields.** Subject (the title), the body, `MessageClass` `IPM.StickyNote`, `LastModifiedDate` (the `Date` field) and Categories. The body is the note's HTML when the device's preferences ask for HTML before plain text, else its plain text (a line per block, as JMAP's `text`), truncated as the device asks.
- **Categories** are kept in the note message's `Keywords` field, as JMAP's `categories` ([JMAP-NOTES.md](../../../../docs/JMAP-NOTES.md)). The Notes app does not know that field: a note it edits loses its categories.
- **Changes are merges.** The subject, body and categories a device sends are compared with the note as the device was shown it. A note sent back unchanged is not written. A changed one is written the way the Notes app writes an edit: a new version under the same identifier, with its creation time, flags and keywords, and the older versions expunged. A body changed in plain text becomes HTML a `<div>` per line. While the title is the note's first line, it follows the first line. A body left out stays.
- **Not edited** (status 6): a note with attachments (Apple's attachment format is not verified, and an edit would lose them), one without an identifier, and one larger than 1 MiB. They are shown, and they can be deleted.
- **Add** makes a note in Apple's format in the collection's folder, with a new upper-case identifier, as JMAP and the Notes app write them.
- **Delete** removes every version of the note.

### Not verified, and the device check

Built from Microsoft's specifications, tested with recorded exchanges in which one note goes from ActiveSync to IMAP and JMAP and back, **not yet tried on a device**. Points that only a device can settle:

- whether iOS asks for notes in HTML or in plain text (both are served), and whether it sends the subject or leaves the title to the first line;
- whether iOS shows the user notes folders below Notes.

The check on an iPhone, with ActiveSync on for a test mailbox:

1. In Settings, Mail, Accounts, the account: turn on Notes.
2. Make a note on the iPhone in the account's notes, with a first line and a second line. Within a fetch it shows in the web client (the mailbox's notes) and on a second device that has the mailbox's notes (another phone over IMAP, or a JMAP client).
3. Edit that note in the web client or on the second device. The iPhone shows the edit.
4. Delete it on the iPhone: it is gone on the other two.

## Tasks

Tasks are the to-dos (VTODO) of the mailbox's CalDAV calendars, the same objects the iPhone's Reminders and other CalDAV clients keep. There is no second copy.

- **Folders.** The default task list is the device's Tasks folder (type 7): the first calendar that takes to-dos only, else the default calendar. Every other calendar that takes to-dos only, and every other calendar that takes events too and holds a to-do, is a user tasks folder (type 15). FolderCreate with type 15 makes a calendar for to-dos only; FolderUpdate renames one and FolderDelete deletes one with its to-dos. A calendar that also takes events is neither renamed nor deleted as a task list (FolderUpdate 2, FolderDelete 3).
- **Ids.** An item's server id is `<collection id>:<id>`, the to-do's stable id in the calendar store.
- **Fields.**

  | VTODO | Tasks |
  |---|---|
  | SUMMARY, DESCRIPTION | Subject, the body |
  | DTSTART, DUE | StartDate and UtcStartDate, DueDate and UtcDueDate: the instant in UTC, and its wall clock in the time's zone written as if it were UTC (Exchange's form). A date is its midnight in both. |
  | STATUS, COMPLETED | Complete, DateCompleted |
  | PRIORITY | Importance: 1 to 4 high, 5 or none normal, 6 to 9 low; written back as 1, none and 9, as Reminders writes them |
  | CLASS | Sensitivity |
  | CATEGORIES | Categories |
  | the first VALARM | ReminderSet and ReminderTime, from an absolute trigger or one relative to the start or the due time; written back as an absolute trigger in UTC |
  | RRULE | Recurrence, when ActiveSync has a form for it (as for events); Regenerate and DeadOccur are always 0 |

- **Dates from a device.** A date at local midnight is written as a date (`VALUE=DATE`), another time as UTC. When the start and the due date would be one a date and the other a time, both are written as times, as RFC 5545 requires.
- **Changes are merges**, as for events: only a field that differs from what the device was shown is written; a task sent back unchanged stays byte for byte; what ActiveSync cannot say (Apple's X- properties, a second alarm, relations, a rule it has no form for) stays. A body left out stays.
- **A recurring task completed on the device** is not completed as a whole, as on Exchange: the occurrence is kept as a completed task of its own (a copy without the rule, with a new UID), and the task moves on to its next occurrence (DTSTART and DUE, a COUNT one less). The device gets both in the answer. With no occurrence left, the task itself is completed.
- **Not scheduled.** A to-do with attendees is not sent to anyone from here.

### Not verified, and the device check

Built from Microsoft's specifications, tested with conversion round trips (with fuzzing: any to-do sent back as shown is not rewritten) and recorded exchanges against the real CalDAV store, **not yet tried on a device**. Points that only a device can settle:

- whether iOS's Reminders sends a due date as local midnight (read as a date) and the reminder's time in ReminderTime;
- whether iOS, completing a recurring reminder, expects the server to move it on (as Exchange does and Mailkern does) or sends the next occurrence itself (there would then be one completed copy too many);
- whether iOS shows the user task lists.

The check on an iPhone, with ActiveSync on for a test mailbox, and the same mailbox in a CalDAV client (for example the Mac's Reminders):

1. In Settings, Mail, Accounts, the account: turn on Reminders. The task lists of the mailbox are listed in Reminders.
2. Add a reminder on the iPhone with a due date and an alert time. It shows in the CalDAV client with that date and alert.
3. Complete it in the CalDAV client: the iPhone shows it completed. Add one there: it shows on the iPhone.
4. Make a weekly reminder on the iPhone and complete it: it comes back for next week, and this week's shows completed.

## Push (Ping)

A phone keeps one Ping open: it names the folders to watch and a heartbeat, and the request is held until one of those folders has something for it, or the heartbeat runs out. Then it syncs and pings again. This is what makes new mail show on a locked phone within seconds.

- **What wakes it.** The same change notifications that wake JMAP's event source and IMAP IDLE: the mail store's (notes are messages there, so a note changed over IMAP, JMAP or ActiveSync counts), the address books' and the calendars' (to-dos included). A folder counts as changed when the next Sync would send the phone something there, the same count GetItemEstimate gives. So the phone's own changes do not wake it, and a change in a folder it does not watch does not either. Changes that come in a burst within 0.2 seconds are looked at once.
- **Changes already waiting** (mail that came between the phone's last Sync and its Ping) answer the Ping at once.
- **The answer.** Status 2 with the folders that changed, or status 1 when the heartbeat ran out with nothing new.
- **Bounds.** The heartbeat is 60 to 3,540 seconds (Exchange's defaults). Outside that, status 5 with the nearest one allowed. At most 200 folders (status 6 with the limit). A Ping that leaves out the heartbeat or the folders takes them from the phone's last Ping, which is kept in its device state; without one, status 3. A folder its hierarchy does not know is status 7, and the phone runs FolderSync again.
- **Open requests.** One Ping per device: a new one ends the old one with status 1. At most 10 devices of a mailbox and 20,000 in all hold a Ping (or a Sync with Wait) at once. Past that, the answer is HTTP 503 with `Retry-After: 60`, and the phone tries again later. Logged as "activesync ping refused: too many open".
- **Timeouts.** A held Ping moves its connection's read and write deadlines to the heartbeat plus 30 seconds, so the listener's one-minute timeouts do not cut it. **The proxy in front needs a read timeout above 3,540 seconds** for `/Microsoft-Server-ActiveSync`, and no response buffering: `proxy_read_timeout 1h; proxy_buffering off;` in nginx ([OPERATIONS.md](OPERATIONS.md)). With nginx's default of 60 seconds, every Ping is cut with a 504 and the phone falls back to fetching on its own schedule.
- **Shutdown.** When mk-mail stops, every held Ping and every held Sync with Wait is answered with HTTP 503 and `Retry-After: 60` (#2624), so the phones come back when the new process is there. A Sync that brings a change of the phone's is never held, so its answer is not lost. While no mk-mail runs, the proxy answers: see [OPERATIONS.md](OPERATIONS.md) for its 503.
- **Removed device.** A Ping held by a device that is removed from the list ends with status 144, and the phone sets the account up again.
- **Turning ActiveSync off** for the mailbox does not end a held Ping. The phone's next request, at the latest when the heartbeat runs out, gets 404.

## Out of office

Settings' `Oof` reads and sets the mailbox's vacation response: the one JMAP's `VacationResponse` and the webmail's automatic replies use, and the one the delivery sends from. There is no second copy.

- **Read.** Off when the response is off. On with dates (`OofState` 2) when it has a start or an end; an open end is shown as 2099-12-31 23:59:59 and an open start as 2000-01-01, because ActiveSync needs both. Otherwise on (`OofState` 1). The same reply is given as all three messages (internal, known external, unknown external), as text or HTML as the phone asks. A reply kept only as HTML is made plain text for a phone that asks for text.
- **Set.** 0 turns it off; its text and dates stay for next time. 1 turns it on with no dates. 2 turns it on from `StartTime` to `EndTime` (the end after the start, else status 5). Mailkern sends one reply to everyone, so the reply kept is the first enabled message in the order internal, known external, unknown external. A reply the phone sends as HTML is kept as plain text, so no device can put active content into a reply. With no enabled message, the text stays as it is. The subject stays (ActiveSync has none).
- Each change is logged ("activesync out-of-office updated", whether it is on), never its text.

## Devices

The mailbox's page lists the phones that set it up over ActiveSync, while ActiveSync is on for it: the device (the name its owner gave it, else its model), its type, its OS and its last sync (to the minute). The same statement as next to the switch stands above the list. The API has `GET /v1/tenants/{tenant}/mailboxes/{mailbox}/extensions/activesync/devices` (mailboxes:read) and `DELETE …/devices/{device}` (mailboxes:write), each an MCP tool (`extension_devices_list`, `extension_devices_delete`). The IMEI, phone number and mobile operator a phone sends are kept in its device state but never shown or given by the API.

**Remove device** (in the device's row menu, behind a modal that says what happens): the mail server forgets the device at once: its information, its folder and sync state, and its key. A Ping it holds ends, its next request is refused (status 144), and the phone sets the account up again and then syncs everything from the start. It is recorded in the tenant's audit log. Its login is not changed: to keep a phone out, revoke its app password or change the mailbox's password too.

**Remote wipe** is not offered: Provision never asks a phone to wipe itself, and removing a device wipes nothing on it. 

The list needs no database table: it is the device state in the mailbox's store (below), read through mk-mail's internal API (`/internal/v1/ext/activesync/devices` and `/remove`). On a mail server built without the ActiveSync extension (the control plane reads mk-mail's `GET /internal/v1/extensions`), nothing offers it at all: see [MAILSERVER.md](../../../../docs/MAILSERVER.md), "Extensions in the control plane".

### Not verified, and the device check

Built from Microsoft's specifications and tested with recorded exchanges: a Ping woken by a new message, a changed event, a changed note and a new to-do; the bounds and statuses; a held Ping that outlives the listener's timeouts; the limits; a load of 300 idle Pings where a message to one mailbox answers only that Ping, and the hub at its full 20,000. **Not yet tried on a device.** Points that only a device can settle:

- which heartbeat iOS asks for, and whether it lowers it after a status 5;
- whether iOS sends an empty Ping (Mailkern keeps the last one for it) or the whole request each time;
- whether iOS reads the out-of-office from Settings (it does on Exchange) and how it shows a timed one.

The check on an iPhone, with ActiveSync on for a test mailbox, and the proxy's read timeout for `/Microsoft-Server-ActiveSync` at an hour:

1. In Settings, Mail, Accounts, Fetch New Data: Push on for the account.
2. Lock the phone. Send a mail to the mailbox from another address. **It shows on the lock screen within seconds.**
3. Change an event and a note in the web client: the phone shows both within seconds (open Calendar and Notes to see).
4. In Settings, Mail, Accounts, the account, Automatic Reply: turn it on with an end date and a text. The webmail's automatic replies show the same; mail from another address gets the reply.
5. On the mailbox page in the admin: the iPhone is listed with its model and last sync. Remove it: the phone asks for the account again (or shows an error and then sets up again), and then has all its mail back.

## Android

Work item #783. Two Android clients matter: the **Gmail app's Exchange account** (Gmail's "Exchange and Office 365"), which grew from the AOSP Exchange client, and **Samsung Email**. Neither is a Mailkern-specific app; both speak the same protocol as the iPhone.

### What was checked, and how

The AOSP Exchange client is open source (`platform/packages/apps/Exchange`). Its code was read on 2026-12-11 and its exchanges are rebuilt as a recorded walk (`TestAndroidAOSPExchangeWalk` in `mailserver/extensions/activesync/android_test.go`). Samsung Email is not open source: its walk (`TestSamsungEmailWalk`) follows the protocol at 16.1 with the device information it sends, not its code. No code of it is used or copied here. **Neither walk is a capture from a phone.**

| Point | The AOSP client (Gmail's Exchange account) | Mailkern |
|---|---|---|
| Versions | 14.1 at most (it knows 2.5, 12.0, 12.1, 14.0, 14.1) and takes the highest the server offers | Offers 14.0 to 16.1, so it speaks 14.1. Whether today's Gmail app speaks 16.x is **not verified**. |
| The login | Basic, the login as typed. Android's "Domain\Username" field often holds `\user@example.com` | A `DOMAIN\` prefix is dropped, an empty one too |
| The query | `DeviceType=Android`, `DeviceId=androidc` and digits, `User=` the login | Served |
| Provision | `X-MS-PolicyKey: 0`, the device information inside Provision (14.1), then the acknowledgement | Served; the device is listed with its model and OS |
| The policy | Its parser refuses a policy that limits Bluetooth (anything but 2), turns off any of eleven features, asks for S/MIME, device encryption it cannot do, or body truncation (anything but -1) | Mailkern's empty policy has none of these, checked rule by rule in the test |
| Folders | Keeps mail folders, the calendars and the address books; ignores tasks and notes folders | Tasks and notes are offered; the Gmail app does not show them |
| Sync | The first Sync of a folder with no options; then `DeletesAsMoves`, `GetChanges`, a window of 10, HTML bodies cut at 200,000 bytes | Served |
| Ping | A heartbeat of 8 minutes at first, at most 28 | Inside Mailkern's 1 to 59 minutes |
| Attachments | ItemOperations with the file reference (14.0 and later) | Served |
| Meetings at 14.1 | Sends invitations and answers itself by mail | Mailkern sends none at 14.x, so nothing goes twice |
| SmartReply, SmartForward | Cuts its quoted text off and expects the server to add the original; a forward re-sends only new attachments | **Fixed in #783**: Mailkern adds the original's text (and, as before, its attachments). Before, the recipient got the reply without what it answered. |

Samsung Email, in its walk at 16.1: its device information (friendly name, model, user agent; IMEI and number kept but never shown), the folder list with tasks and notes, contacts with a `Supported` list and an address sent as `"Name" <address>` (stored as the bare address), and a Ping over mail, calendar and contacts that a contact made elsewhere wakes for the contacts folder only.

### Not verified, and the device check

Points only a phone can settle: which version today's Gmail app and Samsung Email choose; whether Samsung Email shows the notes and tasks folders (it has offered tasks on some models); how both show a timed out-of-office; whether either sends an empty Ping.

## Outlook for iOS and Android

Outlook mobile does not connect from the phone. For an Exchange account on a server that is not Exchange Online, **Microsoft's cloud is the ActiveSync client**: it logs in to the server with the mailbox's password, copies the mail (Microsoft documents four weeks of it), the calendars and the contacts into Microsoft's cloud, and the phone talks to Microsoft. So the mail and the password pass through Microsoft, and the login comes from Microsoft's addresses, not the phone's. Source: Microsoft Learn, "Using basic authentication with Outlook for iOS and Android" (read 2026-12-10).

Whether it accepts Mailkern at all is **not tested**: testing it means giving Microsoft a mailbox's password, so try it with a test mailbox only. Nothing in Mailkern works around it, and nothing is built for it.

## Which device does what

What is built and what a device has confirmed. "Built" is tested with recorded exchanges and round trips; "device" says what was seen on a real one.

| | iPhone, iPad | Android, Gmail app | Android, Samsung Email | Outlook mobile |
|---|---|---|---|---|
| Account set-up from the address | Built | Built | Built | Not tested (through Microsoft) |
| Mail: read, flags, move, delete | Built | Built | Built | Not tested |
| Send, reply, forward | Built | Built (with the #783 fix) | Built | Not tested |
| Contacts | Built | Built | Built | Not tested |
| Calendars, meeting answers | Built | Built (14.1: the phone sends the answers) | Built | Not tested |
| Reminders, tasks | Built | Not shown by the app | Built; shown on some models (not verified) | No |
| Notes | Built | Not shown by the app | Built; not verified that it shows them | No |
| Push | Built | Built | Built | Microsoft's own |
| Out of office | Built | Not verified | Not verified | Not tested |
| Confirmed on a device | Not yet | Not yet | Not yet | Not yet |

## Folders

| Folder | Type announced | Protected |
|---|---|---|
| INBOX | 2, Inbox | yes |
| Drafts (role drafts) | 3, Drafts | yes |
| Trash (role trash) | 4, Deleted Items | yes |
| Sent (role sent) | 5, Sent Items | yes |
| Junk, Archive (their roles) | 12, user mail | yes |
| Outbox (not an IMAP folder; mail is sent with SendMail, so it stays empty) | 6, Outbox | yes |
| The default calendar, the default address book (from the CalDAV and CardDAV stores) | 8, Calendar; 9, Contacts | yes |
| Every other calendar that holds events, every other address book | 13, user calendar; 14, user contacts | no |
| The default task list (from the CalDAV store; a stand-in without it) | 7, Tasks | yes |
| Every other task list | 15, user tasks | no (only one for to-dos only is renamed or deleted) |
| Notes: the IMAP folder `Notes`, where the notes are kept (Apple's IMAP notes); a stand-in while the mailbox has none | 10, Notes | yes |
| Folders below `Notes` | 17, user notes | no |
| Every other IMAP folder | 12, user mail | no |

- A folder's server id is a short number from the device's folder id map. It stays the same through renames and moves, and through a FolderSync from key 0.
- FolderSync works out its changes against what the device was told at its sync key. A device whose answer was lost and that asks again with its previous key gets the same changes again. Any other key gets status 9, and the device starts over from 0.
- FolderCreate makes a mail folder (type 1 or 12) at the top or inside an IMAP folder, or a notes folder (type 17) inside `Notes`, or a calendar (type 13), an address book (type 14) or a task list (type 15) at the top; FolderUpdate renames those, and FolderDelete deletes them with their contents. FolderUpdate renames or moves a folder. FolderDelete deletes a folder, every folder below it and their messages, as Exchange does. Each answer carries a new sync key; changes made elsewhere meanwhile come with the next FolderSync.
- Until a device has the final policy key, the folder commands answer status 142 (not provisioned) or 144 (wrong key), like Settings.

## Device state

Each mailbox with ActiveSync keeps its devices in its own mail store directory, `settings/activesync.json`. It is backed up and restored with the mailbox's mail and removed with it, and no database table is involved. Per device id it holds:

- the device type, and when the device was first and last seen (to the hour);
- the device information that Provision and Settings send: model, IMEI, friendly name, OS, OS language, phone number, user agent, mobile operator and outbound SMS. A value over 1 KiB is not stored;
- the folder hierarchy: the current and the previous sync key, what the device knows at each, and the folder id map;
- the mail Sync state of each collection it synced, and its last full Sync request (see Mail, above);
- its key epoch: a random value drawn when it starts Provision, part of its policy key (below); when it last ran Sync, to the minute; and its last Ping's heartbeat and folders (#782).

A mailbox keeps at most 100 devices; the one seen longest ago goes first (and has to set up again). A mailbox without ActiveSync never gets the file. Removing a device (above) deletes its entry.

## How it behaves

- **Who it answers.** A request needs HTTP Basic with the mailbox address (a `DOMAIN\` prefix is ignored) and its password or an app password, over TLS (`X-Forwarded-Proto: https` from the proxy, 403 otherwise). The control plane checks the login with protocol `activesync`:
  - right password, ActiveSync on: the request is served;
  - right password, ActiveSync not on: **404, as if ActiveSync were not built**;
  - mailbox paused or tenant suspended: 403;
  - wrong or missing credentials: 401 with a Basic challenge. After 20 failed logins from one address (an IPv6 /64) in 15 minutes, further logins get 429 until the window ends. Every failure waits 2 seconds.

  A request without credentials cannot tell whose mailbox it is, so it gets 401, not 404. That is the one place where an installation shows that the path exists.

  A right login is remembered for one minute, as an HMAC of the address and the password under a key made when mk-mail starts (never the password itself). Turning ActiveSync off, pausing the mailbox or changing the password therefore reaches a phone within a minute.
- **Policy.** Provision gives a policy that asks for nothing: no device password, no encryption, everything allowed. It never asks a device to wipe itself, and a remote wipe acknowledgement is answered as a protocol error. The policy keys are an HMAC of the mailbox, the device id, the device's key epoch and the stage under the service token. The epoch is drawn when the device starts Provision and kept in its device state, so removing the device ends its key. A device not in the state, or without an epoch (one that provisioned before #782), is answered status 144 and provisions again by itself; so does every device when the service token changes. Until a device has the final key, Settings answers status 142 (not provisioned) or 144 (wrong key).
- **Limits.** A request body is at most 36 MiB for SendMail, SmartReply, SmartForward and Sync (they carry a message of up to 25 MiB, the submission limit), and 256 KiB for every other command. The WBXML decoder refuses anything ActiveSync does not use: another version or charset, a string table, attributes, entities, unknown code pages or tokens, strings that are not UTF-8, more than 32 levels, more than 20,000 elements, and bytes after the document. `FuzzDecode` and `FuzzParseQuery` fuzz the decoder and the query parser; `FuzzParseState` and `FuzzParseSyncKey` fuzz the device state reader and the sync key parser; `FuzzParseUIDSet` and `FuzzItemIDs` the known-message sets and the item ids; `FuzzTaskConversion` the to-do conversion both ways, and `FuzzCategories` (package applenote) the notes' categories.
- **Logs.** Logins (once a minute per phone, because of the cache), refusals, provisioned and removed devices, Pings refused at the limits, out-of-office changes, folders made, emptied or deleted, messages sent (with the number of recipients) and drafts saved are logged with the address and the client's IP. Passwords, policy keys, folder names, device information, recipients' addresses, subjects, reply texts and message text are never logged.
- **The request log.** Each request of a signed-in device is also one line, `activesync request` (#2483), a warning when the answer was cut or is HTTP 500 or above. It holds no address, no IP and nothing of the mail:

  | Field | What it says |
  |---|---|
  | `tenant`, `mailbox` | the ids in the store |
  | `device`, `device_type`, `version` | the last 6 characters of the device id, the kind of device, the protocol version |
  | `command`, `http_status`, `statuses` | the command and how it ended: the ActiveSync statuses in the answer, each once (`Ping:2`, `Collection:1`, `Fetch:6`) |
  | `duration_ms` | how long it took, with the time a Ping or a Sync with Wait was held |
  | `bytes_in`, `bytes_out` | the size of the request and of what was written |
  | `items`, `more` | items sent, and whether the device was told there are more |
  | `classes` | of a Sync: the classes of the collections it names, each once (`calendar,mail`; `unknown` for a folder the device does not have) (#2551) |
  | `received`, `sent` | of a Sync: what the device sent and what it was sent, by class and operation (`calendar:Change=1`, `calendar:Add=2`) |
  | `meetings` | of a Sync: `MeetingStatus/ResponseType/ResponseRequested` of the meetings sent, each once: `3/5/1` is an invitation that waits for an answer and asks for one, `3/3/1` an accepted one |
  | `collections` | of a Sync: each collection it names, at most 20 (#2620); see below |
  | `ping`, `heartbeat` | of a Ping: why it ended (`changes waiting`, `changes`, `heartbeat`, `newer ping`, `device removed`, `phone gone`, `stopping`, `refused`) and the seconds it asked for |
  | `state_bytes` | of a Sync or Ping: the size of the mailbox's device state (at most 4 MiB) |
  | `body_forms` | the bodies sent, by type, form and whether they were cut: `4:opaque=1,2:text:cut=3` is one MIME message as opaque data and three HTML bodies as text, cut |
  | `bodies`, `empty_bodies` | bodies sent, and those that show nothing |
  | `cut` | the answer could not be written whole: the phone went away or was too slow |

  Each entry of `collections` holds numbers and fixed words:

  | Field | What it says |
  |---|---|
  | `folder_type` | the folder's type in the protocol: 2 Inbox, 3 Drafts, 4 Trash, 5 Sent, 8 calendar, 9 contacts, 12 a folder the person made; 0 one the device does not have. Never its name |
  | `key_in`, `key_out` | the sync key it came with and the one it was given. A `key_in` of 0 again and again is a phone that starts over |
  | `filter_asked` | the FilterType of the request, or `no options`, `no filter` (Options without a FilterType, which means everything), `not valid`, `repeat` (an empty or partial Sync) |
  | `filter_stored`, `filter_used` | the filter kept for the collection after the request, and the one used with the mail window's cap |
  | `body_asked`, `body_stored` | the body preferences of the request and those kept, as `type:truncation` |
  | `mime`, `window` | MIMESupport as stored, and the WindowSize used |
  | `fetch_only` | the request only fetched items, so its Options were not stored (#2622) |
  | `known` | the items the phone has after the answer |

  `activesync device state was over its limit; sync state was dropped` is a warning of its own: the devices concerned sync those folders again from the start.

  A phone that "keeps checking for mail" shows as the same Sync again and again, with `cut` true or the same `items`; an empty mail as `empty_bodies` above 0. A text that could not be read from the store is a warning of its own, `activesync message text could not be read`, with the message's UID.

  To follow a meeting answered on a phone (#2551): `sent` with `calendar:Add` or `calendar:Change`, and `meetings`, say how the phone got it. An answer comes as the command `MeetingResponse` or `SendMail`, or as `received` with `calendar:Change` or `calendar:Add`. When none of these follows, the phone sent nothing. A `calendar:Change` with no line `activesync meeting answer` did arrive, but held no answer that Mailkern took.
- **Meeting answers and refused items** (#2486), without an address or anything of the meeting. `activesync meeting answer`: `via` (`mail`, `calendar`, `sent reply`), `answer`, `status` and `result` in fixed words (`created`, `updated`, `removed`, `mail not found`, `not an attendee`, ...). `activesync item refused`: the `kind` of item, the `command` and the `status` of each change of a device that a Sync refused; the phone keeps such an item for itself.
- **Moved events** (#2486): `activesync event moved to another calendar`, with `via` (`add`, `move`).
- **Time to answer.** An answer has a minute to reach the phone from when it is ready, and a second more for each 16 KiB, at most 15 minutes. The listener's own write timeout of a minute runs from the request, so it used to cut a large answer on a slow line.

## The Autodiscover parts

The ActiveSync part of Autodiscover follows the same rule: it answers only for a mailbox that has ActiveSync turned on, active and in an active tenant.

- **POX** (`POST /autodiscover/autodiscover.xml`): a request for the mobilesync response schema (`http://schemas.microsoft.com/exchange/autodiscover/mobilesync/responseschema/2006`) gets the mobilesync answer, with server type `MobileSync` and the URL `https://<client host>/Microsoft-Server-ActiveSync`. For every other address it gets error 601, as before. The outlook schema still answers IMAP and SMTP, also for a mailbox with ActiveSync on.
- **JSON** (`GET /autodiscover/autodiscover.json/v1.0/<address>?Protocol=ActiveSync`): `{"Protocol":"ActiveSync","Url":"https://<client host>/Microsoft-Server-ActiveSync"}`. For every other address it is 404 `ProtocolNotSupported`, as before.

Autodiscover asks for no password, as before. Only the address's mailbox is looked up, never a password checked, so Autodiscover cannot be used to guess passwords. The trade-off is that the answer shows anyone who asks whether an address has ActiveSync turned on. Addresses without ActiveSync, which is every address by default, answer exactly as they did before. Using ActiveSync is at your own risk: Microsoft holds patents on the ActiveSync protocol, and you should obtain a licence from Microsoft before you use it.

## Licence

Mailkern's code for ActiveSync is under the same licence as the rest (AGPL-3.0-only). That licence covers Mailkern's code, not Microsoft's patents, and Mailkern holds no licence from Microsoft that it could pass on. Using ActiveSync is at your own risk, and you should obtain a licence from Microsoft before you use it: [LICENSING.md](../LICENSING.md).
