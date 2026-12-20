# Real-browser proofs

Each proof is a script in this folder that headless Chrome runs against the app on throw-away data; `bin/proof` runs one and removes everything it started (see "Running a proof" below).

## The row menus

Headless Chrome (the `ghcr.io/puppeteer/puppeteer` image) opens each list page with a row menu: tenants, users, API keys, members, your sessions and a user's sessions, plus the read-only audit log. It does this with 1, 3 and 20 rows, at a desktop width (1366 × 900) and a phone width (390 × 844, touch). On each page it opens the last row's menu and checks:

- the menu is fully inside the window;
- the browser shows the menu itself at its centre, so it is not clipped or covered;
- no box around the menu has an overflow rule;
- the table's card has no vertical scrollbar;
- the page is no wider than the window;
- the focus is inside the menu.

Then, on the tenants list, it checks the menu's behaviour:

- the arrow keys, Home and End move through the items;
- Escape and Tab close the menu and give the focus back to its button;
- a click outside closes it, and so do scrolling and resizing;
- only one menu is open at a time;
- Delete opens the in-app modal, with no browser dialog.

Everything runs on throw-away data in the test image's own database, and no real account is touched. The screenshots and reports of the run for the pull request are in `docs/screenshots/2026-12-03-row-menus/`.

## Running a proof

From the repository root, with Docker running:

```sh
php bin/proof kebab-proof.mjs 1 /tmp/mk-proof-1      # the row menus, with 1, 3 and 20 rows
php bin/proof add-member-proof.mjs 20 /tmp/mk-proof-am
php bin/proof ses-connections-proof.mjs 3 /tmp/mk-proof-ses
php bin/proof domains-proof.mjs 3 /tmp/mk-proof-dom
php bin/proof suppressions-proof.mjs 3 /tmp/mk-proof-sup
php bin/proof messages-proof.mjs 3 /tmp/mk-proof-msg
php bin/proof feedback-proof.mjs 3 /tmp/mk-proof-fb
php bin/proof webhooks-proof.mjs 3 /tmp/mk-proof-wh
php bin/proof usage-proof.mjs 3 /tmp/mk-proof-usage
php bin/proof child-tenants-proof.mjs 3 /tmp/mk-proof-children
php bin/proof view-as-proof.mjs 3 /tmp/mk-proof-view-as
php bin/proof retention-proof.mjs 3 /tmp/mk-proof-retention
php bin/proof notices-proof.mjs 3 /tmp/mk-proof-notices
php bin/proof smtp-proof.mjs 3 /tmp/mk-proof-smtp
php bin/proof mail-domains-proof.mjs 1 /tmp/mk-proof-mail-domains
php bin/proof mailboxes-proof.mjs 1 /tmp/mk-proof-mailboxes
php bin/proof mailbox-page-proof.mjs 1 /tmp/mk-proof-mailbox-page
php bin/proof mailbox-import-proof.mjs 1 /tmp/mk-proof-import
php bin/proof import-sources-proof.mjs 1 /tmp/mk-proof-import-sources   # "Import sources" (work item #1095): the Microsoft 365 app refused, tested, saved and taken away, with Microsoft as a fake; the run is in docs/screenshots/2026-12-14-import-sources/
php bin/proof mail-traces-proof.mjs 1 /tmp/mk-proof-mail-traces
php bin/proof spam-proof.mjs 1 /tmp/mk-proof-spam
php bin/proof virus-proof.mjs 1 /tmp/mk-proof-virus        # virus scanning in the admin UI (work item #1100, slice V5): the Spam tab's card and modal, the quarantine's badge, Virus tab and two-step release, the trace, the mailbox page, the platform dashboard; mk-mail is tests/Fakes/ProofMailServer.php; the run is in docs/screenshots/2026-12-16-virus-scanning/
php bin/proof shell-proof.mjs 3 /tmp/mk-proof-shell        # the shell (work items #719 and #742) at 1440, 768 and 390 wide; the #742 run is in docs/screenshots/2026-12-10-navigation/
php bin/proof dashboard-proof.mjs 3 /tmp/mk-proof-dash        # the tenant dashboard (work item #738): busy owner, viewer, empty tenant, Check now, dark; the run is in docs/screenshots/2026-12-11-tenant-dashboard/
php bin/proof platform-dashboard-proof.mjs 4 /tmp/mk-proof-platform  # the platform dashboard (work item #739): worth a look, tenants, messages, limits, health, feedback lag, dark; the run is in docs/screenshots/2026-12-11-platform-dashboard/
php bin/proof visual-pass-proof.mjs 3 /tmp/mk-proof-visual   # the visual pass (work item #740) at 1440, 768 and 390 wide: type scale, cards, table rows, status dots, empty states with their next step, dialog motion and reduce motion, dark, the sidebar folding away and remembering it; the run is in docs/screenshots/2026-12-11-visual-pass/
php bin/proof sign-in-proof.mjs 1 /tmp/mk-proof-sign-in   # the sign-in in the webmail's look (work item #1447) at 1440 and 390 wide, light and dark: empty, signed out, expired, signing in, wrong password, too many attempts, a keyboard-only sign-in, no CSP report; the run is in docs/screenshots/2026-12-19-sign-in/
php bin/proof profile-picture-proof.mjs 1 /tmp/mk-proof-picture  # the profile picture (work item #737) at 1440, 768 and 390 wide: preview, save, header, menu, refusal, remove; the run is in docs/screenshots/2026-12-10-profile-picture/
php bin/proof logo-proof.mjs 1 /tmp/mk-proof-logo   # the logo and favicon (work item #1440): the mark's colours in the light and dark theme (system and chosen), the sidebar header's height, /favicon.svg and a drawn tab strip; the run is in docs/screenshots/2026-12-17-logo/
php bin/proof accent-proof.mjs 3 /tmp/mk-proof-accent   # the violet-blue accent (work item #1444) at 1440 wide, light and dark: dashboard, table, form with a validation message, dialog, info badge, sign-in; the primary button, the info tint and the 14-day bars computed; the run is in docs/screenshots/2026-12-20-accent/
```

The arguments are the script in `tests/Browser`, the rows per list for the seed, and an out folder; the screenshots and the script's `report-….json` land in `<out>/shots`. The last line is the verdict, `MAILKERN-PROOF: status=passed|failed …`, and the exit code is 0 only when every check passed.

`bin/proof` cleans up after itself, as `bin/test` does:

- every run is a compose project of its own, `mailkern-proof-<8 random hex characters>`, and its two containers carry that name: `<project>-web` (PHP's built-in server with `router.php`, AWS as the scripted fake) and `<project>-chrome` (headless Chrome);
- when the proof ends, fails or is interrupted with Ctrl+C, it removes both containers, the project's network, its volumes and the image built for it;
- a proof that runs longer than 20 minutes is stopped;
- at its start it removes what crashed proofs left: only projects named `mailkern-proof-…` whose containers are all older than 30 minutes, and their volumes. A proof's web server never ends by itself, so here age alone decides; the 20-minute limit keeps a live proof from ever looking like a leftover. Nothing without the prefix is touched, and nothing is pruned.

## The architecture pictures

`architecture-proof.mjs` (work item #1434) needs no app, so it does not run through `bin/proof`. Headless Chrome opens `docs/architecture.svg` and `docs/architecture-dark.svg`, checks that each parses, that every box's text lies inside its box and that the "coming" boxes are dashed, and writes each as a PNG at twice its size. After a change to the SVG, run it and copy the two PNGs into `docs/`:

```sh
MSYS_NO_PATHCONV=1 docker run --rm -v "$PWD/docs:/docs:ro" -v "$PWD/tests/Browser:/home/pptruser/proof:ro" \
  -v "$PWD/var/architecture:/out" ghcr.io/puppeteer/puppeteer:latest node /home/pptruser/proof/architecture-proof.mjs /docs /out
cp var/architecture/architecture.png var/architecture/architecture-dark.png docs/
```

The run for the pull request is in `docs/screenshots/2026-12-19-architecture/`.

## Add member for someone without an account

`add-member-proof.mjs` runs on the same seed and the same server. Use enough rows for the members page to scroll; the pull request used 20. Every address it adds is `mailkern-proof-<width>@example.com`. At a desktop and a phone width it does this:

1. Scrolls the members list down 240 px and marks the row nearest the window's middle. It records the window's scroll position and that row's position on screen (`measurements` in the report).
2. Clicks *Add member*. The form opens in the in-app modal and the address and a name are entered. Then it checks that the list behind has not moved: the same scroll position and the same row position.
3. Submits the form. The answer replaces the form in the same modal: *Member added: give them this*, the e-mail address and a generated password (20 characters, no look-alike characters) in two boxes, and the invitation text with the page's own sign-in address. Then it checks again that the list has not moved and that the modal fits the window.
4. Checks that *Copy* for the address, *Copy* for the password and *Copy invitation text* each put exactly that text on the clipboard. Chrome treats the plain-HTTP proof server as a secure origin, as HTTPS is in production.
5. Clicks *I have copied it*. The list refreshes in place with the new row and its *Invited, has not chosen a password* badge. It checks that the window kept its scroll position, that the marked row moved down only by the height of the inserted row, and that the page did not load at any point from opening to closing.
6. Runs the row menu's *New initial password* through its confirmation and gets a different password.
7. In a second browser context without a session: the replaced password is refused, and the new one signs in to *Choose your password*. Every other page sends the person back there. The initial password cannot be chosen as the new one. A good password lands the person in the app.
8. In a third context: the initial password is refused, and the chosen one signs in straight to the app.
9. Back in the list: the badge and *New initial password* are gone, and no browser dialog appeared at any step.

Its screenshots and `report-add-member.json` for the pull request are in `docs/screenshots/2026-12-04-initial-password/`. The run of the first version, which used set-password links, is in `docs/screenshots/2026-12-03-add-member/`.

## SES connections

`ses-connections-proof.mjs` (any N; the pull request used 3). AWS is the scripted fake of `tests/Fakes/RecordingSesClient.php`, so no real key or AWS account is involved: a key ID starting `AKIAREFUSED` is refused, one containing `PROD` has production access, any other is in the sandbox. At a desktop and a phone width it does this:

1. Opens the tenant's *SES connections* tab.
2. On the form: checks that the secret field hides what is typed and that the region defaults to `eu-west-1`. Checks that the IAM policy beside the form is valid JSON and that *Copy policy* puts exactly that on the clipboard. The proof's server is plain HTTP, so Chrome is told to treat it as a secure origin, as HTTPS is in production.
3. Creates a connection with a key. It checks the landing on the connection's page, the toast, the *Sandbox* state with what to do next, the account, the quota and the feedback topic, and that the secret appears nowhere on the page.
4. Checks the row's state and quota in the list, and the row menu (*Edit*, *Check now*, *Delete*). It runs *Check now* through the in-app modal and checks the toast.
5. Gives the connection a production key through *Edit*: the key fields start empty, and the connection becomes *Ready*.
6. Creates a connection with a refused key: *Key refused*, AWS's reason made plain, and an error toast.
7. Deletes it from the row menu through the in-app modal.
8. Checks at every step that the page fits the window, and that no browser dialog appeared.

Its screenshots and `report-ses-connections.json` for the pull request are in `docs/screenshots/2026-12-03-ses-connections/`.

## Sending domains

`domains-proof.mjs` (any N; the pull request used 3). AWS and DNS are the scripted fakes of `tests/Fakes/RecordingSesClient.php` and `tests/Fakes/FakeDnsResolver.php`, so no AWS account and no real DNS lookup is involved: a domain whose name contains `published` has its records in the fake DNS and SES sees them; any other has none. The domains are named `mailkern-proof-<width>.example` and `mailkern-proof-<width>-published.example`. At a desktop and a phone width it does this:

1. Creates an SES connection to send through, then opens the tenant's *Domains* tab.
2. On the form: checks that the connection picker offers the tenant's connections with their region, and that an e-mail address instead of a domain is refused under the field.
3. Creates the domain. It checks the landing on the domain's page, the toast, the *Verifying* state with what to do next, the six records (three DKIM, MAIL FROM MX and SPF, DMARC), each looked up and missing, and that *Copy* puts the DKIM value on the clipboard (Chrome treats the plain-HTTP proof server as a secure origin, as HTTPS is in production).
4. Checks the row's connection, state and "0 of 3 found", and the row menu (*Edit*, *Check now*, *Delete*). It runs *Check now* through the in-app modal and checks the toast.
5. Creates the published domain: *Verified*, every record found, "3 of 3 found" in the list.
6. Edits the MAIL FROM domain (the domain name itself is not on the edit form) and checks that the MAIL FROM records follow.
7. Creates an API key restricted to the verified domain from the key form's domain boxes.
8. Deletes the first domain from the row menu, then deletes it permanently from the *Deleted* tab; the preview says the records go and the SES identity stays.
9. Checks at every step that the page fits the window, and that no browser dialog appeared.

Its screenshots and `report-domains.json` for the pull request are in `docs/screenshots/2026-12-03-domains/`.

## Suppressions

`suppressions-proof.mjs` (any N; the pull request used 3). Every address is `mailkern-proof-<width>…@example.com`, and nothing is sent. At a desktop and a phone width it does this:

1. Opens the tenant's *Suppressions* tab and checks *Import CSV*, *Export CSV* and *Create suppression* beside the title.
2. On the form: checks that an address without a real domain is refused under the field and that the note typed stays. Then it suppresses the address typed in capitals and checks that the row shows it in lower case, with the reason and source.
3. Checks the row menu (*Edit*, *Delete*). On *Edit* it checks that the address is not on the form, and changes the reason and the note.
4. Releases the address from the row menu through the in-app modal, which says the address is released. It checks the *Deleted* tab's menu (*Restore*, *Delete permanently*), restores the address and checks that the reason is back.
5. Imports a CSV file chosen in the file picker. The file's text appears in the box. The report shows 4 rows, 2 added, 1 already suppressed and 1 skipped; the skipped row is listed with its line, value and why. The list shows the imported addresses with their source and reasons.
6. Fetches *Export CSV* and checks the attachment headers, the CSV header and every active address.
7. Releases one imported address and deletes it permanently. The preview says the address itself goes, and the button works only once the address is typed.
8. Checks at every step that the page or modal fits the window, and that no browser dialog appeared.

Its screenshots and `report-suppressions.json` for the pull request are in `docs/screenshots/2026-12-04-suppressions/`.

## Messages

`messages-proof.mjs` (any N; the pull request used 3). AWS and DNS are the scripted fakes, so nothing is sent: the fake SES accepts every address except one containing `rejected`, which it refuses as an illegal address. The proof's server has no worker container, so `router.php` runs the `delivery` lane at the start of every request, as the worker would between two clicks. At a desktop and a phone width it does this:

1. Creates the SES connection `mailkern-proof-<width>` (production key) and the verified domain `mailkern-proof-<width>-published.example` through their forms.
2. Opens the tenant's *Messages* tab and checks *Send message* beside the title.
3. On the form: checks that a from address on none of the tenant's domains is refused under the field and that what was typed stays. Then it sends one message to a reader and to an address the fake refuses.
4. Checks the toast saying two messages were queued, one per recipient, and the submission's list (filtered by its id): one *Accepted*, one *Rejected*.
5. Opens the refused message: the reason `invalid_recipient`, the timeline (queued, the refused call, rejected), and its menu (*All recipients of this submission*, *Delete*).
6. Filters the list by *Accepted*.
7. Sends a scheduled message to one recipient and lands on its page, *Queued*, whose menu offers *Edit* and *Cancel sending*. Edits its tags, checks the row menu (*Edit*, *Cancel sending*, no *Delete*), and cancels it through the in-app modal, which says it will not be sent.
8. Hides the cancelled message from the row menu, restores it from the *Deleted* tab, hides it again and deletes it permanently. The preview says the MIME goes, and the button works only once the recipient's address is typed.
9. Checks at every step that the page or modal fits the window, and that no browser dialog appeared.

Its screenshots and `report-messages.json` for the pull request are in `docs/screenshots/2026-12-04-messages/`.

## SES feedback

`feedback-proof.mjs` (any N; the pull request used 3). AWS, DNS and Amazon SNS are fakes, so nothing leaves the containers. `router.php` plays SNS at `POST /_proof/sns`: it builds the SNS message, signs it with `tests/Fakes/FakeSns.php`'s key (made when the server starts, never stored), and posts it through the real endpoint, `POST /v1/feedback/ses/<token>`. So the signature, the certificate, the topic and the ledger are checked exactly as in production. The route exists only in the proof's router. The router also gives Mailkern a made-up public address, so a check asks SNS for the subscription. At a desktop and a phone width the proof does this:

1. Creates the SES connection `mailkern-proof-<width>-feedback` through its form. Its page shows the subscription *waiting for Amazon SNS to confirm*.
2. Has SNS confirm the subscription; the page now shows *Confirmed* and, for the operator, a link to the connection's feedback events.
3. Adds the verified domain `mailkern-proof-<width>-feedback-published.example` and sends one message to a bounce address and a complaint address. SES accepts both.
4. Has SNS report a hard bounce for one and a complaint for the other (both *processed*), and posts an unsigned message to an unknown token, which gets the neutral `403 not_accepted`.
5. Opens the bounced message: *Hard bounce*, and the timeline's bounce with SES's diagnostic written out. Opens *Suppressions*: both addresses, as *Hard bounce* and *Complained*.
6. Has SNS report an event for a message Mailkern never sent: *unmatched*.
7. Opens *Feedback events* from the sidebar, filtered to the connection: four events, newest first. Filters by *Unmatched*, checks the row menu (*Open*, *Replay*, nothing else), replays it through the in-app modal, and reads the toast and the replay count.
8. Opens the bounce's event: the SES record decoded, the body as SNS sent it with its signature, and no actions.
9. Checks at every step that the page or modal fits the window, and that no browser dialog appeared.

Its screenshots and `report-feedback.json` for the pull request are in `docs/screenshots/2026-12-04-feedback/`.

## Webhooks

`webhooks-proof.mjs` (any N; the pull request used 3). No webhook request leaves the containers: `router.php` gives Mailkern `tests/Fakes/FakeWebhookHttp.php`, which answers by the URL's path (`/ok` 200, `/fail` 500), and the scripted DNS gives names under `mailkern-proof.example` a public address (TEST-NET-3), so the SSRF guard checks them as it would a real host. Like the worker between two clicks, each request first hands the outbox's events to the endpoints and runs the default lane. Every endpoint is named `mailkern-proof-<width> …`. At a desktop and a phone width the proof does this:

1. Opens the tenant's *Webhooks* tab: *Add endpoint* beside the title.
2. Adds an endpoint at a private address (`https://10.0.0.5/hook`): the SSRF guard's refusal is under the URL field, and the form keeps what was typed.
3. Adds `mailkern-proof-<width> orders` for two events. The signing secret is shown once, in a modal; the list opened again does not hold it. The row shows the URL, the events and *Active*, and its menu offers *Edit*, *Send test event*, *Rotate secret*, *Pause* and *Delete*.
4. Opens the endpoint's page and sends a test event from its menu through the in-app modal: the toast says the endpoint answered 200, and the delivery's page shows the attempt, the endpoint's answer and the body sent.
5. Redelivers it from the delivery's menu: a new delivery that links to the original and succeeds; the endpoint's page lists both, the redelivery first.
6. Rotates the secret: the new one once, with the note that the old one signs for 24 hours.
7. Adds `mailkern-proof-<width> flaky` at a URL that answers 500 and tests it from the row menu: *not delivered*, the delivery is *Pending* with the 500 and the answer's body, and the endpoint's page shows the failure streak.
8. Pauses it (the list shows *Paused*, the menu offers *Resume*) and resumes it.
9. Deletes it (the modal says pending deliveries wait), restores it from the Deleted tab, deletes it again and erases it: the preview counts its deliveries, and the button works once its name is typed.
10. Checks at every step that the page or modal fits the window, and that no browser dialog appeared.

Its screenshots and `report-webhooks.json` for the pull request are in `docs/screenshots/2026-12-04-webhooks/`.

## Usage and the daily limit

`usage-proof.mjs` (any N; the pull request used 3). SES and DNS are the scripted fakes, as in the messages proof, and the router runs the delivery lane before each request, so a message sent in one request has its outcome, or its hold, on the next page. Each width makes its own tenant, `mailkern-proof-<width>-usage`, so the two runs do not share a limit. At a desktop and a phone width the proof does this:

1. Creates the tenant on the tenant form with a *Daily message limit* of 2 (a number field), then an SES connection and a verified sending domain through their forms.
2. Sends one message to three recipients: two are *Accepted*, the third stays *Queued* with *Waiting for the daily limit* on its row.
3. Opens the held message: the reason in words (`Held: the tenant's daily limit is reached (2 of 2 messages today, UTC). …`) and the timeline *queued*, *held*.
4. Opens the tenant's *Usage* tab: today reads 2 sent of 2, none left, 1 waiting, with the note that nothing is dropped; the six totals (2 accepted, SMTP 0); one row per day of the last 30.
5. Reads the sidebar usage box (on a phone, in the opened menu): *2 of 2*, a full bar, *1 waiting for the limit*.
6. Follows *Change the limit* to the tenant's form, which shows 2, raises it to 3, and finds 3 and 1 left on the tab and *2 of 3* in the box.
7. Asks for a backwards range: the page says why and shows the default range.
8. Opens *Usage* for operators: the tenant's day with its 2 accepted.
9. Checks that each page fits the window, and that no browser dialog appeared.

Its screenshots and `report-usage.json` for the pull request are in `docs/screenshots/2026-12-04-usage/`.

## Parent tenants

`child-tenants-proof.mjs` (any N; the pull request used 3). Each width makes its own tenants, `mailkern-proof-<width>-parent` with the children `…-child-one` (a daily limit of 200) and `…-child-two`, and its own people, `mailkern-proof-<width>-parent-owner@example.com` and `…-child-owner@example.com`. At a desktop and a phone width the proof does this:

1. As an operator: creates the parent with a daily limit, opens its *Child tenants* tab and creates both children on its form; the operators' tenant list marks them *Child tenant*, and a child's breadcrumb reads *Tenants / parent / child*.
2. Adds an owner to the parent and one to the first child with *Add member*; each signs in with the initial password in a context of their own and chooses a password.
3. As the parent's owner: the sidebar holds the parent and no child; the tab lists both children and offers *Create*; a child's page has the parent in the breadcrumb, linked to the tab, and no *Child tenants* tab of its own. The owner creates an API key in the first child, suspends the second (its row reads *Suspended*), finds the first child's own limit on its form, and reads the parent's limit on its *Usage* tab.
4. As the child's owner: the sidebar holds the child only; its API keys, Members, Usage and Audit log pages hold nothing of the parent or the sibling (names and ids) and no *Child tenants* tab; the parent's pages, its Child tenants tab and the sibling's pages are *not found*.
5. Checks that each page fits the window, and that no browser dialog appeared.

The first run failed two checks, one per width: the child's audit log named the parent's owner (by an address holding the parent's name) as the one who made the child's API key. Records of a child now name a parent's key or person as "API key of the managing tenant" or "Member of the managing tenant" (`Tenancy\Actor::labelIn`). Its screenshots and `report-child-tenants.json` for the pull request are in `docs/screenshots/2026-12-04-child-tenants/`.

## Password as text and view as

`view-as-proof.mjs` (any N; the pull request used 3), work item #334. Each width creates its own user, `mailkern-proof-<width>@example.com`. At a desktop and a phone width the proof does this:

1. As the seed's operator, on *Users* → *Create user*: the form has no password field. The answer is the modal *User created: give them this* with the password as text (20 characters, no look-alikes), the invitation with the sign-in address, the address and the password, and *Check sign-in*. *Copy* puts exactly the address and the password on the clipboard.
2. *Check sign-in* opens *Choose your password* as the new user would see it, with the form off and the banner "You are signed in as <user>, by operator@example.com · ends HH:MM UTC" on top, naming no tenant. *Continue as them* goes on; there is no *Tenants* or *Users* entry. Saving the user's profile is refused with *Not while viewing as this user*. *Return to my account* brings the operator back to *Users* with a notice.
3. The operator adds the user to the seed's tenant with *Add member*, opens the user's row menu (*New initial password* and *View as* are there), confirms *View as* in the modal (which says what stays off and the 30-minute limit), and lands on the tenant as the user.
4. As the user, the operator suppresses an address (it is made), and creating an API key is refused with *Not while viewing as this user*, the banner still on top. Then *Return to my account*.
5. The operator's audit log holds `user.view_as_started`, `user.view_as_ended` and the suppression by "operator@example.com as <user>", and not the password.
6. The user signs in in a context of their own with the password from the modal, is asked for their own password (no banner), chooses it and lands on the tenant.
7. Checks that each page fits the window, and that no browser dialog appeared.

The first run stopped before any check: the clipboard permissions need Chrome to treat the plain-HTTP proof server as secure, as `add-member-proof.mjs` does. The second run passed all 61 checks. The screenshots show a generated password of a throw-away account in the proof's own database, which `bin/proof` removed with its containers. They and `report-view-as.json` for the pull request are in `docs/screenshots/2026-12-04-view-as/`.

## Retention settings

`retention-proof.mjs` (any N; the pull request used 3), slice 13, work item #27. At a desktop and a phone width the proof does this:

1. As the seed's operator, *Tenants* has a *Kept* column; the seed tenant shows Mailkern's defaults, "Bodies 3 d · ledger 30 d". Its *Edit tenant* form has the two number fields *Keep message bodies (days)* and *Keep the ledger (days)*, both empty.
2. Bodies longer than the ledger (40 and 20 days) are refused with "Message bodies cannot be kept longer than the ledger they belong to." under the field, and what was typed stays.
3. A valid setting (7 and 90 days on the desktop, 5 and 60 on the phone) is saved: the list shows it, and the form shows it again.
4. Under *Child tenants* the form says an empty field keeps the parent's setting. A new child, `mailkern-proof-<width>-child`, shows its parent's setting; given a ledger of 14 days of its own, it shows its parent's bodies and its own ledger.
5. Emptying the tenant's fields brings back the defaults, for the next width.
6. Checks that each page fits the window, and that no browser dialog appeared.

The first run passed all 35 checks. Its screenshots and `report-retention.json` for the pull request are in `docs/screenshots/2026-12-04-retention/`.

## Notices when a webhook endpoint is disabled

`notices-proof.mjs` (any N; the pull request used 3), work item #304. It is the first proof with a seed of its own, `notices-proof.seed.php`, which `bin/proof` runs after `seed.php`: two endpoints of the seed tenant, *Orders* and *Billing*, whose URLs end in `/fail` and carry a token, are put one failure short of their streak; one delivery each then fails (the proof's fake receiver answers 500) and Mailkern disables them the real way, which opens their notices. The notice e-mail job runs and is skipped: the seed tenant has no sending of its own. At a desktop and a phone width the proof does this:

1. As the seed's operator, an owner of the seed tenant, the *Messages* tab shows the open notices above the tabs, newest first, each saying why and what to do; no URL and no token on the page.
2. *Open endpoint* opens that endpoint's page, which shows it disabled; the banner is there too.
3. *Dismiss*, from the *Messages* tab, comes back to that tab with the toast "Notice dismissed." and the other notice left (desktop dismisses *Orders*); on the phone, dismissing *Billing* leaves no banner.
4. Checks that each page fits the window, and that no browser dialog appeared.

The first run stopped in the seed: the proof seed loaded `tests/bootstrap.php`, which empties the database `seed.php` had filled, and then the URL check needed the fake DNS of `router.php`. The first full run passed all 31 checks, and its phone screenshot showed the buttons squeezing the text into a narrow column; the banner now stacks them under the text on narrow screens, and the run after that passed all 31 checks. Its screenshots and `report-notices.json` for the pull request are in `docs/screenshots/2026-12-04-notices/`.

`smtp-proof.mjs` (any N; the pull request used 3), slice 11, work item #25. Nothing is sent: signing in and sending over SMTP is the mail server suite's (`php bin/test --testsuite mailserver-e2e`, `SmtpIntakeTest`, since M2.8). At a desktop and a phone width the proof does this:

1. Opens the seed tenant's *SMTP* tab: it is marked among the tabs, shows port 587, STARTTLS and "an API key with Send by SMTP" as the password, no key that can sign in yet (desktop), and fits the width.
2. Follows *Create an SMTP key* to the API keys form: named SMTP, with only `smtp:send` ticked. Names the key `mailkern-proof-<width>-smtp` and creates it.
3. Sees the secret once (`mk_…`).
4. Finds the key on the *SMTP* tab among the keys that can sign in, the page still fitting the width, with no script error.

The first run could not start: Docker had no network address range free while the full suite ran. The next run passed all 25 checks. Its screenshots and `smtp-report.json` are in `docs/screenshots/2026-12-05-smtp/`, without the two of step 3, which show the new key's secret.

## Mail domains

`mail-domains-proof.mjs` (any N; the pull request used 1), M5.1, work item #444. DNS is the scripted fake: `router.php` publishes the DKIM, SPF and DMARC records of a mail domain whose name contains `published`, with the keys Mailkern made for it; any other has none. The domains are named `mailkern-proof-<width>.example` and `mailkern-proof-<width>-published.example`. At a desktop and a phone width it does this:

1. Adds a mail domain on the tenant's *Mail domains* tab. The row shows inbound mail *On* and the records *Not checked yet*, and the row menu offers *Check now*, *Turn inbound mail off* and *Rotate DKIM keys*.
2. On the domain's page: inbound on, the records not checked yet, and the note that Mailkern checks them on its own. *Check now* makes them *Incomplete*, with when they were checked, and every record missing.
3. Turns inbound mail off from the page's own menu (the *Inbound mail* card points to it), through the in-app modal that says what happens (the mailboxes still log in). The page and the toast say it is off.
4. In the list, the row shows *Off* and *Incomplete*; the row menu now offers *Turn inbound mail on*, and its modal turns it on again.
5. Adds the published domain and checks it: *All found* on the page, in the toast and in the list.
6. Checks that each page and modal fits the window, and that no browser dialog appeared.

The first run passed all 44 checks with a button on the card; the architecture rule allows a modal only from a row menu, so the switch moved into the page's menu, and the run after that passed all 46 checks. Its screenshots and `report-mail-domains.json` for the pull request are in `docs/screenshots/2026-12-07-mail-domains/`.

## Mailboxes: aliases and app passwords

`mailboxes-proof.mjs` (any N; the pull request used 1), M5.2, work item #445. The mail domain is `mailboxes-proof-<width>.example`. At a desktop and a phone width it does this:

1. Adds the mail domain, then a mailbox with two aliases (one typed in capitals), a quota of 512 MiB and IMAP and SMTP only. The *Aliases* field says they only receive. The row shows both aliases in lower case, the quota and the protocols; the row menu offers *Edit*, *App passwords* and *Delete*.
2. Edits it: an alias in a domain that is not the tenant's is named on the *Aliases* field; then the aliases, the quota (1 GiB) and the protocols (POP3 added) change, and the row shows them.
3. Opens *App passwords* from the row menu: the page of that mailbox, empty. Makes one named *Phone*: the modal shows it once, in five groups of four. Opened again, the page no longer has it, and the row says *Never* used.
4. Revokes it from its row menu, through the in-app modal that says what happens; the toast says so and the list is empty again.
5. Checks that each page and modal fits the window, and that no browser dialog appeared.

The first run stopped at step 4: reloading the page that showed the password sent its form again and made a second app password, whose modal covered the menu. The proof now opens the page with a GET, and that run passed all 36 checks. Its screenshots and `report-mailboxes.json` are in `docs/screenshots/2026-12-07-mailboxes/`.

## A mailbox's page and its switches

`mailbox-page-proof.mjs` (any N; the pull request used 1), M5.3, work item #446. The mail domain is `mailbox-page-proof-<width>.example`. At a desktop and a phone width it does this:

1. Adds the mail domain and a mailbox with send limits of 40 an hour and 300 a day.
2. Opens the mailbox's page from its address in the list. The three meters (this hour, today, new recipients this hour) stand at 0 of 40, 300 and 200. It sent nothing in the last 24 hours. Logins are active with every protocol, and there are no app passwords.
3. Makes two app passwords, then pauses the mailbox from the page's menu. The modal says what happens and offers to revoke both app passwords; with that ticked, the toast says both are revoked. The page shows the banner, and no app password is left.
4. Resumes it from the page's menu.
5. From the row menu in the list, pauses its sending: the modal says it still logs in and receives, and the list, where it comes back to, shows the row paused for sending. It then resumes sending there; the modal names why it was paused.
6. Makes one more app password and revokes it with *Revoke all app passwords*. That modal counts them and says the mailbox's own password keeps working.
7. Checks that each page and modal fits the window, and that no browser dialog appeared.

The first run passed all 42 checks. Its screenshots and `report-mailbox-page.json` are in `docs/screenshots/2026-12-07-mailbox-page/`.

## Import mail

`mailbox-import-proof.mjs` (any N; the pull request used 1), M8.5 slice I4, work item #898. Its own seed, `mailbox-import-proof.seed.php`, gives the seed tenant the mail domain `import-proof.example` and, for each width, five mailboxes with an import in a different state, made through the import service with fake sources (no network, no real account). The page's server has no mail server, so a start from the browser is refused. At 1440 and 375 px it does this:

1. Opens *Import mail* from the mailbox's page: the two ways to start, and the page fits.
2. Sends the IMAP form with an address as the server: refused under the field, the rest kept, the password not.
3. Sends it with a server name: refused on top, because the source is not available on this installation; no import made.
4. Opens an import waiting for its sign-in: the code, the address in a new tab, a copy button, until when, no form. At 1440 px it waits for the page to reload itself.
5. Opens a running import: folders 5 of 12 with a meter, 1,234 messages, 5 MiB, 2 errors and the last error. Pauses it, resumes it (queued), and cancels it from the card's ⋮ menu through the in-app modal, which says the 1,234 messages stay; each with its toast. The report then offers *Start again*.
6. Opens an import paused because the mailbox is full: it says so, and what to do.
7. Opens a finished import: its report with the errors, both imports in the list, and *Catch up*, which fills in the account and asks for the password.
8. Checks that every page and modal fits, and that no browser dialog appeared.

The last run passed all 78 checks (Cancel import sits in the ⋮ menu, which the architecture rules ask of a destructive action). Its screenshots and `report-import.json` are in `docs/screenshots/2026-12-12-mailbox-import/`.

## Mail traces

`mail-traces-proof.mjs` (any N; the pull request used 1), M5.4, work item #447. Its own seed, `mail-traces-proof.seed.php`, gives the seed tenant the mail domain `trace-proof.example.com` with the mailbox `one@`. It then puts in, through `MailTrace::ingest`, the trace of one connection that brought three messages: one tagged as spam and stored in Junk (with SPF, DKIM, DMARC, three scored rules and a refused second recipient), one quarantined, and one refused at DATA. At a desktop and a phone width the proof does this:

1. Opens the *Mail traces* tab: it is marked, it lists the three messages newest first with sender, recipient, outcome badge and score, and the page fits.
2. Types a sender in another case and searches (one message; the box keeps what was typed; *Clear* is offered). Then it picks the outcome *Rejected* (the refused one).
3. Opens a search the API refuses, as a link would, since the browser's own checks stop it in the form. It answers 422, with each error on its field and no list.
4. Opens the tagged message from its row. The page shows the refused recipient, the mailbox it was stored for (linked), three passing checks, the rules highest first, the thresholds, and a 13-event timeline. One event's raw data is folded until clicked.
5. Opens the quarantined message by typing its id in the id box.
6. Checks that each page fits the window, and that no browser dialog or script error appeared.

The first run failed 4 of 58 checks, all in the proof itself. It read a folded `<details>` with `offsetParent`, which Chrome does not clear for folded content, so the proof now reads `open`. It also counted the console line of the 422 it asks for on purpose, so it now counts script errors only. The next run passed all 58. Its phone screenshot showed the From and To columns breaking a letter per line, so on narrow screens they now fold under the time. The run after that passed all 58 checks, and its screenshots and `report-mail-traces.json` are in `docs/screenshots/2026-12-07-mail-traces/`.
