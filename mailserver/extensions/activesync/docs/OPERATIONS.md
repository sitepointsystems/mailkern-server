# Turning ActiveSync on

> **Using ActiveSync is at your own risk: Microsoft holds patents on the ActiveSync protocol, and you should obtain a licence from Microsoft before you use it.** Mailkern holds no such licence, and the AGPL gives you none ([LICENSING.md](../LICENSING.md)).

`mk-mail` has ActiveSync built in, and it is off for every mailbox. While it is off, a mailbox's right password gets 404 at ActiveSync's path. You turn it on for one mailbox at a time.

## 1. The settings

Most installations have these already, from [OPERATIONS.md](../../../../docs/OPERATIONS.md), "Run the mail server where the standard ports are taken":

| Variable | Value | Why |
|---|---|---|
| `MK_MAIL_JMAP_ADDR` | `:8443` | ActiveSync is served on the JMAP listener. Without it, ActiveSync does not start. |
| `MK_MAIL_CONTROL_PLANE_URL`, `MAILSERVER_SERVICE_TOKEN` | as in the runbook | mk-mail asks the control plane who may log in. Without them, ActiveSync does not start. |
| `MAILSERVER_URL` | as in the runbook | The control plane asks mk-mail which extensions it has. Without it, the admin does not offer the switch. |
| `MK_MAIL_CALDAV_ADDR`, `MK_MAIL_CARDDAV_ADDR` | `:8444`, `:8445` | For calendars, tasks and contacts on the phone. Without them, a phone gets mail and notes only. |

One optional setting, `MK_EXT_ACTIVESYNC_MAIL_WINDOW`, is how many days of mail a phone gets at most: 1, 3, 7, 14 or 31, or 0 for no limit. Unset, it is 31. `docker-compose.yml` does not pass it on: add it to the `environment` of `mk-mail` in a Compose override file of your own.

## 2. The proxy route

One more route on the mail host name, besides those of the runbook's step 7:

| Path on the mail host | To | Listener |
|---|---|---|
| `/Microsoft-Server-ActiveSync` | mk-mail 8443 | `MK_MAIL_JMAP_ADDR` |

ActiveSync's push (Ping, #782) holds a request open for up to 3,540 seconds, so the route needs a read timeout of an hour and no response buffering. In nginx, inside the `server` block of the mail host, next to the `/jmap/` route:

```nginx
    location = /Microsoft-Server-ActiveSync {
        proxy_pass http://127.0.0.1:18443;      # MK_MAIL_PUBLISH_JMAP
        proxy_buffering off;                    # a held Ping is answered when mail comes
        proxy_read_timeout 1h;                  # above the longest heartbeat, 3,540 s
        error_page 502 504 = @mk_mail_restarts; # no mk-mail: a redeploy (#2624)
    }
    location @mk_mail_restarts {
        add_header Retry-After 60 always;
        return 503;
    }
```

- With nginx's default read timeout of 60 seconds, every Ping is cut with a 504 and phones fall back to fetching on their own schedule (no push).
- **During a redeploy** (#2624) mk-mail tells the phones it holds to come back in a minute: HTTP 503 with `Retry-After: 60`. From then until the new container listens, only the proxy can answer. The `error_page` rule gives the same answer in place of nginx's 502; mk-mail's own 503 passes through unchanged.

**Check it:** `curl -i https://<mail host>/Microsoft-Server-ActiveSync -X OPTIONS` answers 401. A 404 means the route goes elsewhere, or mk-mail did not start the extension: its log says why.

## 3. The mailbox

In the admin: the tenant, **Mailboxes**, the mailbox, **Edit**, and under **May log in with** tick **Exchange ActiveSync**. The switch can take a minute to appear after mk-mail starts. More, and the API: [ACTIVESYNC.md](ACTIVESYNC.md), "Turning it on for a mailbox".

## 4. The phone

- **iPhone, iPad:** Settings, Mail, Accounts, Add Account, Microsoft Exchange. Or install the "One Exchange account" profile from the mailbox's set-up page.
- **Android:** the Gmail app's or Samsung Email's Exchange account.
- **The user name is the whole address.** Leave Domain empty. Use an app password.

Then go through the check lists in [ACTIVESYNC.md](ACTIVESYNC.md) ("Not verified, and the device check"). For push: lock the phone and send it a mail; it shows within about ten seconds.

**Look at:** mk-mail's log lines that begin with "activesync" ("activesync request" is one line for each request: ACTIVESYNC.md, "The request log"), the mailbox's device list, and the proxy's error log for 504 (a Ping cut at 60 seconds means the timeout is missing).

## Turning it off

Untick **Exchange ActiveSync** on the mailbox. The phone's next request gets 404, within a minute. The mail stays in the mailbox.
