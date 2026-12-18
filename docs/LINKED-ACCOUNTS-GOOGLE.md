# Linked Gmail accounts that sign in with Google (work item #1036, slice L6)

The owner decided on 2026-12-12 that both ways ship. The first is **Google OAuth, with each person's own Google app**:
Mailkern ships no Google app, so Mailkern passes no Google verification. The second is the **app password**, for
accounts with 2-step verification (L1). This page has three parts: the finding from Google's own documents, which the
plan asked for before anything was built; how the sign-in works; and what the webmail gets.

## 1. The finding (read from Google's documents on 2026-12-13)

| Question | Google's answer | So Mailkern |
|---|---|---|
| Which setting keeps a refresh token alive? | **External in Testing:** it expires 7 days after consent. The only exception is for name, email and profile scopes, so it does not cover Gmail.<br>**External in production, not verified:** it does not expire for that reason, but Google shows its "unverified app" screen and caps the app at 100 new users.<br>**Internal (Workspace):** only for members of the app's Cloud Organization, with no verification and no unverified screen.<br>**Personal (new):** only for the Google account that made the app, with no verification, no unverified screen, no user cap and no 7-day expiry. | The guide sends a Gmail account to **Personal mode**, a Workspace account to **Internal**, and warns against Testing. |
| When does a token stop working anyway? | When the person revoked access; when it went unused for six months; **when the person changed their password (the token has Gmail scopes)**; when there are more than 100 live tokens for one client; when time-based access ran out; when an admin restricted the service. Each shows as `invalid_grant`. A deleted client fails too. | An `invalid_grant` (or a client Google no longer takes) turns the account to **sign in again**. It never just stops. |
| What is the scope for IMAP and SMTP? | `https://mail.google.com/`. The narrower Gmail API scopes do not work over IMAP or SMTP. The login is SASL **XOAUTH2**: `base64("user=" address "^Aauth=Bearer " token "^A^A")`. A refusal is a challenge holding base64 JSON, which the client answers with an empty line, and then `NO` or `535`. The person can untick the scope on Google's screen. | It asks for exactly that scope, checks that the token answer granted it, and logs in with XOAUTH2 to IMAP and SMTP. |
| Which redirect address does the person register? | An exact match, with the same scheme, case and trailing slash. It must be HTTPS (localhost aside), with no raw IP address, no fragment, no `/..`, no wildcard and no userinfo. | `https://<the Mailkern host>/oauth/google/callback`, from `MAILSERVER_OAUTH_BASE_URL` when it is set, else from `PUBLIC_URL`. An installation with no HTTPS address from either does not offer Google sign-in. |
| Can a Workspace account use an Internal app without the unverified screen? | Yes, for members of the organization. If the admin has set Gmail to Restricted, they must check **Trust internal apps** (Admin console, Security, API controls). A personal Gmail account has no organization. | The guide's Workspace part says this. |

Sources: Google's OAuth 2.0 overview (developers.google.com/identity/protocols/oauth2, "Refresh token expiration" and
"Token size"); "Using OAuth 2.0 for Web Server Applications" (developers.google.com/identity/protocols/oauth2/web-server:
the parameters, the token exchange, "Redirect URI validation rules", revocation); the PKCE parameters
(developers.google.com/identity/protocols/oauth2/native-app); Gmail's "OAuth 2.0 Mechanism"
(developers.google.com/workspace/gmail/imap/xoauth2-protocol); Google Cloud Help "Manage App Audience"
(support.google.com/cloud/answer/15549945), "Quick setup for personal use (Personal mode)" (answer/15544987) and
"Unverified apps" (answer/7454865); Google Workspace Admin Help "Control which third-party & internal apps access
Google Workspace data" (support.google.com/a/answer/7281227). The full note is in the vault:
`10 - Deliveries/Mailkern/2026-12-13 Mailkern - Google OAuth with the user's own app - finding (#1036).md`.

**Not verified here:** whether the Gmail API must be turned on in the person's project (Google's XOAUTH2 page names
none), and whether the Personal mode page shows exactly these steps. Both are for the real sign-in on the owner's
throwaway Google app, which the plan requires before L6 is called done.

## 2. How the sign-in works

**The address.** `MAILSERVER_OAUTH_BASE_URL` (#1093) is optional: an https address without a path or a closing slash,
such as `https://app.example.com`. Anything else stops the start. It sets the redirect address, and so whether the
sign-in is offered, and nothing else.
- When it is empty, Mailkern's own address is used: `PUBLIC_URL`, or the one Coolify gives the web service.
- It is for a server whose `PUBLIC_URL` must stay empty, such as a test copy of production, because `PUBLIC_URL` also
  subscribes SES feedback.
- A new address is a new redirect address, which each person must register in their OAuth client before signing in again.

1. **The webmail starts it:** `LinkedAccount/signIn` with the account (`address`, and optionally `displayName` and
   `historyMonths`) or the `id` of one to sign in again, and the person's `clientId` and `clientSecret`.
   - Signing in again may leave out the client: the account's own is used.
   - The control plane (`MailServer\Linked\LinkedAccountOAuth`) keeps a sign-in for 10 minutes in
     `linked_account_sign_ins`: the SHA-256 of a random state, a PKCE verifier (sealed) and the client secret (sealed).
   - At most 5 sign-ins of a mailbox are open at once.
   - The answer is the Google address to open: `response_type=code`, the scope, `access_type=offline`,
     `prompt=consent`, the state, `code_challenge` with S256, and `login_hint`.
2. **Google sends the browser back** to `GET /oauth/google/callback` (`GoogleOAuthCallback`).
   - It needs no session: the state is the handle, and each sign-in is taken once.
   - It is public, so a client address may call it 30 times a minute (#1073). Over that, the page is a 429 with
     `Retry-After` and the same headers, and nothing is looked up. Sign-ins past their time end as expired, and
     ended ones are removed an hour on, at most once a minute. A state past its time is never taken in between.
   - The code is exchanged at `oauth2.googleapis.com/token` (`LinkedAccountTokens`, `CurlGoogleOAuthHttp`). The call
     is HTTPS only, to that one address, follows no redirect and gives up after 10 s.
   - The scope must be granted and a refresh token must come.
   - mk-mail then logs in to `imap.gmail.com:993` and `smtp.gmail.com:465` with XOAUTH2. The test is counted as any
     other (#1054).
   - Only then is the account made, or the existing one signed in again. It has `auth: oauth`, the gmail preset and
     the address as its user name.
   - The page says how it ended in plain words. It quotes nothing from the address, keeps no cache, sends no Referer
     and allows no frame.
3. **The webmail asks `LinkedAccount/signInStatus`.** The answer is `pending`, `linked` (with the account), or
   `failed` (with the reason and its words):
   - `declined`, `client_refused`, `grant_refused`
   - `scope_not_granted`, `no_refresh_token`
   - `google_unavailable`, `expired`, `unknown`
   - `rate_limited`, `not_linkable`
   - the check's own reasons
   A sign-in that did not link keeps nothing, and its sealed values are blanked at once.
4. **Every login after that** asks `LinkedAccountTokens::accessToken()`. This is the connection test and the pull
   (L2, through `POST /internal/v1/linked-accounts/{id}/secret`) and the sending (L3). Gmail ends an IMAP
   connection when its token runs out; mk-mail then asks for a new one and goes on. When Gmail refuses a token, Google
   is asked with the refresh token whether the sign-in has ended (`sign_in_again`) or not (`sign_in_refused`).
   - The kept access token is used while it has more than a minute left. Otherwise a new one comes with the refresh
     token.
   - **`invalid_grant`, or a client Google no longer takes:** the account is paused with `state_reason: sign_in_again`.
     The refresh and access tokens go, the client stays, and `mailbox.linked_account_sign_in_needed` goes in the audit.
     Resuming is refused (`signInAgain`) until the person signs in again.
   - **Google cannot be reached:** nothing changes, and the call is `serverUnavailable`.

**Sealed and never shown:**
- The client secret, the refresh token (in `password_sealed`, for the purpose `refresh_token`), the access token, the
  PKCE verifier and the state's hash.
- None of them is in an answer, a page, a log line, the audit or an error. The client's id is not secret and is shown
  (`oauthClientId`, the console's `oauth.client_id`).
- Deleting the mailbox drops every token, the secret and any open sign-in.
- An OAuth account's password, user name and servers do not change by an update (`signsInWithGoogle`). Its name and
  how far back the pull goes do.

**Audit:**
- `mailbox.linked_account_created` with `auth: oauth` and `oauth_client`
- `mailbox.linked_account_signed_in`
- `mailbox.linked_account_sign_in_failed` with the reason
- `mailbox.linked_account_sign_in_needed`, with the system as the actor
- `mailbox.linked_account_tested` for a refused login

**Not in this slice:**
- A Google sign-in started from the console. It is the mailbox's own person's, from the webmail. The console sees,
  tests, pauses and removes these accounts.
- Revoking the grant at Google when an account is removed. Google's revocation ends every grant of the person's
  project, so it is left to the person (Google account, Security, Third-party apps).
- DPoP-bound tokens, which are optional at Google.

## 3. What the webmail gets (additions to mailkern-client's `docs/LINKED-ACCOUNTS.md`)

- **The capability.** `authMethods` is `["password", "oauth"]` where Google sign-in is offered, and
  `oauth.google` holds:
  - `preset: "gmail"`
  - `redirectUri`, the address to register, exactly
  - `scope: "https://mail.google.com/"`
  - `signInMinutes: 10`
  - `guide: {steps, workspace, notes}`, the step-by-step text in plain words (`GoogleOAuth::guide`)
- **`LinkedAccount/signIn`.** It takes `{accountId, account: {address, displayName?, historyMonths?} | id, clientId?,
  clientSecret?}` and answers `{accountId, signInId, url, expiresAt}`. The webmail opens `url` in a new tab.
  - The method errors are `invalidArguments` (with `properties`: `clientId`, `clientSecret`, `account/address`, …),
    `ownAddress`, `alreadyLinked`, `limitReached`, `rateLimit` with `retryAfter` (5 open sign-ins), and
    `serverUnavailable` (no Google sign-in here).
- **`LinkedAccount/signInStatus`.** It takes `{accountId, signInId}` and answers `{accountId, signInId, state,
  linkedAccountId, reason, description}`. An ended sign-in is kept for an hour.
- **The LinkedAccount object** gains `oauthClientId` (null for a password account), and `auth` may be `oauth`.
  - `stateReason` may be `sign_in_again`. The webmail then offers "Sign in with Google again" (`signIn` with `id`).
- **New SetError types:** `signInAgain` (a resume of such an account) and `signsInWithGoogle` (an update of its
  password, user name or servers).
  - `LinkedAccount/check` with `id` answers the method error `signInAgain` once Google no longer takes the sign-in.
  - A `/set` create with `auth: "oauth"` is `invalidProperties`: such an account is made by `signIn`.

## 4. The guide (shown on the add-account screen)

The text is the server's (`GoogleOAuth::guide`, in the capability), with the installation's own redirect address in
it:

1. Sign in to Google with the Gmail account you are linking. Then open Google Cloud's Personal mode page:
   https://console.cloud.google.com/auth/overview/personal
2. Create a project when it asks. The name it suggests is fine.
3. Under Application type, choose Web application. Under Authorized redirect URIs, add exactly this address:
   `https://<the Mailkern host>/oauth/google/callback`
4. Accept the terms and choose Continue. Copy the Client ID and the Client secret. Google shows the secret only this
   once.
5. Paste both here and choose Sign in with Google. On Google's screen, allow access to your Gmail: Mailkern needs it
   to read and send your mail over IMAP and SMTP.

**For a work or school account (Google Workspace):**
- Make the app in your organisation's Google Cloud project instead. Set its audience to Internal, and make a Web
  application client with the same redirect address.
- If your organisation restricts Gmail for apps, an admin must tick Trust internal apps.

**Notes:**
- A Personal mode app works only for the Google account that made it.
- Do not use an External app that is still in Testing: its sign-ins end after 7 days.
- Changing your Google password, or removing Mailkern's access, ends the sign-in. The account then asks you to sign in
  again.

## 5. The calendar of a linked Gmail account (work item #1418, slice S1)

The plan: `10 - Deliveries/Plans/2026-12-17 Mailkern - a linked Gmail account's calendars under Calendars, both ways - plan (#1418)` in the business vault. S1 is the sign-in and the switch. Nothing reads a Google calendar yet: that is S2 (Google to Mailkern) and S3 (the way back).

**The sign-in.**
- `LinkedAccount/signIn` takes `calendar` (true or false). With true, the one consent asks for Gmail's scope and the calendar's two:
  - `https://www.googleapis.com/auth/calendar.events.owned`, the events of the calendars the person owns
  - `https://www.googleapis.com/auth/calendar.calendarlist.readonly`, the list of their calendars
- Calendars the person only subscribes to are left out (decision 4 of the plan).
- Left out, a new account is without the calendar, and an account signed in again keeps what it had. So signing in again never drops a calendar that is on.
- "Add calendar" on a linked Gmail account is `signIn` with its `id` and `calendar: true`. It also moves an app-password Gmail account to the Google sign-in.
- The account keeps the scopes Google granted (`linked_accounts.oauth_scopes`). Google lets the person untick the calendar on its screen. The mail is then linked all the same, and the calendar says `scope_missing`. The callback page says so too.

**What the webmail gets.**
- The capability's `oauth.google` gains `calendarScopes` (the two above) and `guide.calendar`, the steps for the calendar: enable the Google Calendar API in the same project, and add the two scopes on the consent screen (Google Auth Platform, Data access). `scope` stays Gmail's, which every sign-in asks for.
- The LinkedAccount object gains `calendar: {enabled, state, reason, calendars, skipped}`.
  - `state` is `off`, `pending` (on, with the scopes; the sync has not read it yet), `scope_missing`, `sign_in_again`, `needs_google_sign_in` (a Gmail account linked with an app password) or `unavailable` (another provider).
  - `reason` is the words for it, null when there is nothing to say.
  - `calendars` and `skipped` are null until the sync has read the calendar (S2).
- An update takes `calendar: {enabled: true|false}`, or the patch path `calendar/enabled`. Turning it on without the calendar's scopes is the SetError `calendarSignInNeeded` (properties `["calendar"]`); the webmail then offers Add calendar. Another provider's account is `invalidProperties`. Turning it off always works.
- The console's API and MCP have the same `calendar` on the linked account, and the same switch on its update (409 `calendar_sign_in_needed`, 422 `not_offered`).

**Audit.**
- `mailbox.linked_account_calendar_enabled` and `mailbox.linked_account_calendar_disabled`, with `via` (`sign_in` or `update`) and the state.
- `mailbox.linked_account_created` and `mailbox.linked_account_signed_in` carry `scopes`, and signed_in also `scopes_added` and the calendar's state before. No event is ever audited.

**Deploy order.** This control plane asks Google for the calendar only when a sign-in says `calendar: true`. The webmail must not send it before mk-mail with the sync (S2) is released (the plan's rule, the lesson of #1094). Until then no calendar is asked for.
