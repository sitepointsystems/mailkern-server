# Mail server operations runbook

How `mk-mail` is backed up, restored and checked in production. The design is [`MAILSERVER.md`](MAILSERVER.md) (section 2 "Backup and restore", section 6 "Operations", decision D6). Steps marked **owner** change the production host or Coolify, and are applied by the owner, never by this repository.

## What holds state

Everything `mk-mail` keeps is on its volume, mounted at `/var/lib/mailkern-mail`:

| Path under the volume | What | In a backup |
|---|---|---|
| `tenants/` | the mail store: per tenant its mailboxes (messages, folders, indexes) and its quarantine | **yes**, one file per tenant |
| `spool/inbound/` | mail acknowledged with `250` and not yet copied into mailboxes; normally empty within seconds | no: transient. After a crash `mk-mail` replays it at start |
| `spool/outbound/` | mailboxes' sent mail waiting while the control plane did not answer (#1553); empty once it answers | no: transient. After a crash `mk-mail` replays it at start and hands it over; `damaged/` holds entries it could not read |
| `spool/forward/` | copies waiting to be sent to their mailboxes' outside addresses (#1718); `done/` holds an empty file for each finished one for 14 days, `damaged/` what could not be read | no: transient, and the mailbox has its own copy. After a restart `mk-mail` goes on with what waits |
| `spool/trace/` | the mail trace's journal before it is shipped to the control plane | no: the control plane's database holds the trace, and the host backup dumps that database |
| `spool/log/` | mk-mail's own log, the lines `docker logs` shows, kept over a redeploy (#2621) | no: it is for finding out what happened, and is removed after 14 days |
| `acme/` | the ACME account key and the certificate | no: it holds a private key, and a lost certificate is issued again at start |
| `backups/` | the backup files `mk-admin backup` writes (the default `-out`), `status.json`, how the last run and the last restore check went, and `offsite.json`, how the last copy off the server went ("The off-site copy" below) | they are the backup |
| `tmp/` | files being written | no |

One part of `tenants/` is not in a backup: each mailbox's `search/`, its word index, which is made again from the messages.

Tenants, mailboxes, addresses and passwords live in the control plane's MariaDB database, which the host's six-hourly backup already dumps (plan decision 12). A restore of mail needs that database restored to the same point or later, so the logins find their mailboxes. The same dump holds each mailbox's settings document (`mailbox_settings`, #2235): it needs no backup of its own, and restoring an older dump brings back the settings of that time.

## mk-mail's log after a redeploy (#2621)

`docker logs` shows the running container's lines only: a redeploy makes a new container, and the old one's log goes with it. So mk-mail also writes each line to files on the mail volume, `spool/log/mk-mail-<UTC day>-<number>.log`. A new file starts each day (UTC) and at 16 MiB. Files are removed after 14 days, and the oldest ones when they are together above 256 MiB.

- **Reading them.** The image has no shell. Copy them out, also from a stopped container, and delete the copy afterwards:

  ```bash
  docker cp <mk-mail container>:/var/lib/mailkern-mail/spool/log ./mk-mail-log
  grep -h '"level":"ERROR"' mk-mail-log/*.log
  ```

- **What is in them.** The same as in `docker logs`: addresses and IP addresses at logins, never a password, a subject or a mail's text. Files are readable by mk-mail's user only (0600) and are not in a backup. After a mailbox or tenant is erased, its address can still be in these files until they are 14 days old.
- **Setting.** `MK_MAIL_LOG_DIR` names another directory, or `off` for none. `docker-compose.yml` does not pass it on, so it needs a line there; the default needs nothing.
- **When the disk fails or is full,** mail goes on. Lines are then on standard error alone, an error line there says so, and the files are tried again every minute.

## Backups (decision D6)

`mk-admin backup` writes one gzipped tar per tenant, `mailkern-mail-<tenant id>-<UTC time>.tar.gz`, mode 0600, into `/var/lib/mailkern-mail/backups`. It keeps the newest two per tenant (`-keep`). The host's six-hourly backup carries them off the machine to the Storage Box. No backup credential is in this repository or in the container.

- **Safe while `mk-mail` runs.** It only reads the store, in an order that keeps each backup consistent:
  - first each folder's index, read again if a snapshot happens in between;
  - then the messages. A message delivered during the backup is in the next one. A message expunged during it is counted as missing by the restore check.
  - It never touches `tmp/`.
- **Output.** One line per tenant:
  `backup <tenant> <file> mailboxes=… folders=… messages=… held=… bytes=… vanished=… unknown=…`.
  The exit status is 0 only when every tenant was backed up.
- **The status (#1719).** Each run over every tenant is recorded in the store's `backups/status.json` (mode 0600), also when `-out` puts the files elsewhere: when it started and ended, whether every tenant was backed up, how many tenants there are, the size of the files written, and the store ids of the tenants that failed (the first 1,000). No address or name is in it.
  - **A failed run** is recorded too, and the last good run is kept beside it. A run that was killed is not recorded: the last one just gets older.
  - **A run with `-tenant`** is not recorded, because it is not a full backup.
  - **A status that cannot be written** is a warning on stderr. The backup and its exit status stay as they were.
  - **`mk-mail` reports it** on the internal `/healthz` under `backups`: `state` is `recorded`, `none` (nothing recorded yet) or `unreadable`, with `last_backup`, `last_good_backup`, `last_check` and `last_good_check`, and at most 20 failed ids (`failed` counts them all). A late or failed backup never changes `status` from `ok`.
  - **Platform operators see it** at `/platform/backups` (`platform_backups.get`, #1724), read at `MAILSERVER_URL`: the last run, the tenants it covered, the failed ones by name, and the last restore check. The page and the dashboard's "Worth a look" warn when the last complete backup is over 7 hours old (red over 13), when the last run failed or none is recorded, and when the last restore check failed or none has passed for 35 days.
  - **It does not say** whether the files left the server. That is the off-site copy's own report, below.
- **Owner: the schedule.** A root cron line on the host, 15 minutes before each run of the host backup (which runs at 00, 06, 12 and 18):

  ```
  45 5,11,17,23 * * * docker exec "$(docker ps -q -f label=coolify.serviceName=mk-mail)" /mk-admin backup >> /var/log/mailkern-mail-backup.log 2>&1
  ```

  The image has no shell; `docker exec` runs `/mk-admin` directly. Container names change on every deploy, so the label finds the container. Check the service name label once after the first deploy.
- **Owner: what the host backup copies.** The host backup mirrors every Docker volume by default, so the mail volume's `backups/` reaches the Storage Box with no change. It also mirrors the live store next to it, a second, raw copy that is not consistent while mail arrives and doubles the space used. Two ways forward, for the owner to choose:
  1. **Leave it as it is.** This works today; it only costs space.
  2. **A volume of its own for the backups.** Mount one at, say, `/var/backups/mailkern-mail`, pass `-out` to `mk-admin backup`, and add the live mail volume to the host backup's `VOLUME_EXCLUDES`. This is a compose change and waits for the owner's approval.
- **Retention.** Two files per tenant on the volume, plus the host backup's own generations and the Storage Box's daily snapshots (20 kept). The newest backup is at most six hours old. Mail that arrives between backups is lost with the host, unless senders still hold it: they retry for days while the server is down.

### The off-site copy (`offsite.json`, #1720)

Mailkern has no access to the place the backups are copied to, and gets no password for it. The script that makes the copy says how it went, in one small file in the mail volume: `backups/offsite.json`, beside `status.json`. mk-mail reads it at each `/healthz`, and the Backups page, the API and the dashboard show it. Without the file they say *not reported*, never ok.

This is the whole format. Two copies are described: the last one, and the last good one, which a failed copy leaves as it was.

```json
{
  "version": 1,
  "last_copy": {
    "finished_at": "2026-12-07T12:25:10Z",
    "ok": false,
    "backup_finished_at": null
  },
  "last_good_copy": {
    "finished_at": "2026-12-07T06:25:10Z",
    "ok": true,
    "backup_finished_at": "2026-12-07T05:46:30Z"
  }
}
```

| Field | Type | What |
|---|---|---|
| `version` | number, required | `1` |
| `last_copy` | object, required | the copy that ended last, good or failed |
| `last_good_copy` | object or `null` | the last copy that succeeded; `null` or left out when there has been none. When `last_copy` is good, the two hold the same values |
| `finished_at` | time, required in both | when the copy ended |
| `ok` | `true` or `false`, required in both | whether the whole copy reported success. Always `true` in `last_good_copy` |
| `backup_finished_at` | time or `null` | when the Mailkern backup inside that copy ended; `null` or left out when the copy holds none. Always `null` when `ok` is `false`. Never after `finished_at` |

- **A time** is a string in UTC with whole seconds and a `Z`: `YYYY-MM-DDTHH:MM:SSZ`, as `date -u +%Y-%m-%dT%H:%M:%SZ` prints it. An offset such as `+00:00`, a fraction, or a time more than 5 minutes ahead of the server's clock makes the file unreadable.
- **The backup's time comes from the copy, not from the live volume:** read `last_good_backup.finished_at` in the `backups/status.json` that was copied, and write it unchanged. The live file may already tell of a newer backup, which is not in the copy. No such file or no `last_good_backup` in it: `null`. With `mk-admin backup -out` elsewhere, the copy must hold that directory too, or the time says nothing of the files.
- **Size:** at most 4 KiB (4,096 bytes). UTF-8 JSON, one object. Fields not named here are ignored. Put no address, name, host or error text in it.
- **The file:** a regular file, not a link, that mk-mail's user (uid 10001) can read; the directory is that user's, mode 0700. When another user writes it, mode 0644.
- **Writing it:** write a new file in `backups/` and rename it to `offsite.json`, so half a file is never read. The container controls that directory, so a script that runs as root first checks that `backups/` is no link. After a failed copy, carry `last_good_copy` over from the file that is there; when that cannot be read, write `null`.
- **When to copy:** soon after `mk-admin backup`. The limits below are on the backup's age, so with both every 6 hours, a copy that ends more than an hour after its backup is late just before the next one.

What becomes of it:

- **On `/healthz`** it is `backups.offsite`: `state` is `recorded`, `none` (no file) or `unreadable` (too large, not JSON, a field missing or wrong, a link), with `last_copy` and `last_good_copy` as in the file. It never changes `status` from `ok`.
- **In the API** (`platform_backups.get`, `offsite_copy`) and on the page:

| State | When | Level |
|---|---|---|
| `ok` | the last copy is good, and the backup in it is at most 7 hours old | ok |
| `late` | the last copy is good, and the backup in it is over 7 hours old | warning; critical over 13 hours |
| `failed` | the last copy failed | warning; critical when the backup in the last good copy is over 13 hours old, or there is none |
| `no_backup` | the last copy is good and holds no backup of every tenant | critical |
| `not_reported` | no file, or a mail server from before #1720 | warning |
| `unreadable` | the file is damaged | warning |
| `unknown` | no mail server is set, or it does not answer | warning |

  While no tenant has mail on the server there is nothing to back up. Then a missing report or backup is no warning, but the page still does not show it as ok.
- **The dashboard's "Worth a look"** names each of these that is not ok; `unknown` is under the backup's own line.
- **What it proves:** that the copy reported success. Not that it can be restored: only a restore from it does ("Checking a backup" below).

### Calendars and contacts (format version 2)

Since #1146 each tenant's file holds its calendars and contacts too, read from `STORE/calendars` and `STORE/contacts`. If `MK_MAIL_CALDAV_DIR` or `MK_MAIL_CARDDAV_DIR` puts them elsewhere, pass `-calendars DIR` and `-contacts DIR`; `off` leaves one out. `restore` puts them back under the same flags' roots and checks them. It refuses a calendar or contact root that already holds the tenant. The backup line ends with `calendar-accounts=… calendar-files=… contact-accounts=… contact-files=…`.

### Backup sets (work item #1146; the control plane's schedule comes later)

`mk-admin backup-set DIR` writes one set into DIR, a local directory such as a mounted disk. `mk-admin backup-set -target-file FILE` writes it to the target FILE describes instead (see "Backup targets" below):

- **What a set is:** a directory named by the UTC time, with every tenant's file and `set.json` (each file's size and SHA-256). A directory without `set.json` is a failed run, not a set.
- **Retention:** the sets of the last `-days` days (default 14) are kept, and never fewer than 3. Older ones are removed only after a new set has been written and checked, so a failed day never removes the last good one.
- **Encryption:** `-key-file FILE` encrypts every file with the backup key in FILE. Make a key once with `mk-admin backup-key`, and keep it outside the backups and outside the server, in the password manager. **Without the key an encrypted set cannot be opened.** The key is never given on the command line. `restore` and `verify-backup` take the same `-key-file`.
- `mk-admin backup-sets DIR` (or `-target-file FILE`) lists the sets, newest first, and the failed runs.

#### Backup targets

A set can go to three kinds of target. A target file describes one as JSON:

| Type | The file | Notes |
|---|---|---|
| A local path | `{"type":"local","path":"/mnt/backup"}` | A mounted disk. The same as giving DIR. |
| A Hetzner Storage Box, or another WebDAV server | `{"type":"webdav","url":"https://uNNNNN-subN.your-storagebox.de/mailkern","user":"uNNNNN-subN","password":"..."}` | Over HTTPS. |
| S3-compatible storage (Hetzner Object Storage and others) | `{"type":"s3","endpoint":"https://fsn1.your-objectstorage.com","region":"fsn1","bucket":"...","prefix":"mailkern","accessKey":"...","secretKey":"..."}` | The bucket is addressed by path. `region` is the store's location name, or `us-east-1` when it has none. |

- **The Storage Box over WebDAV:**
  - **Switch WebDAV on** in the box's settings in Hetzner Console. It takes a few minutes before it answers. From outside Hetzner's network, "External Reachability" has to be on as well.
  - **Give Mailkern a sub-account of its own,** so its password cannot reach the host backup's files on the same box.
  - **Use the box's own name** (`uNNNNN.your-storagebox.de`): a CNAME to it does not work with WebDAV.
  - **Free space:** the box does not report it over WebDAV. Watch the usage in Hetzner Console.
  - **How an upload works:** the base path's directories are made on the first run. Each file goes up under a hidden name and is then moved into place, so a broken upload never looks like a file.
- **S3-compatible storage:** make the bucket first, and give its key the right to read, write, list and delete in it.
  - **How an upload works:** a file of 16 MiB or more goes up in parts of 16 MiB, held in memory one at a time. An upload that fails is aborted, and the object appears only when it is whole.
  - **Size limit:** 10,000 parts, so up to about 156 GiB per tenant's file.
  - **Stray multipart uploads:** when the abort itself fails (the network dropped), the uploaded parts stay in the bucket. No object listing shows them, but the store keeps them and bills them. mk-admin says so in the run's error, with the object's key and the upload id. Remove them with any S3 client, for example the AWS CLI with the same endpoint and key:
    - list them: `aws s3api list-multipart-uploads --endpoint-url https://fsn1.your-objectstorage.com --bucket BUCKET`
    - abort one: `aws s3api abort-multipart-upload --endpoint-url https://fsn1.your-objectstorage.com --bucket BUCKET --key KEY --upload-id ID`
    - Or give the bucket a lifecycle rule that aborts incomplete multipart uploads after a few days, if the store supports it.
- **The file holds a password or secret key:**
  - Keep it on the mail volume with mode 600, owned by the user that runs mk-admin (or root). mk-admin refuses a file other users may read or that another user owns. On Windows it checks neither: set the file's access rights yourself.
  - Never put it in the repository or the container's environment.
  - It is a stopgap until the control plane keeps the targets, sealed like the linked accounts' passwords (plan #1146, slice S3). mk-admin never prints the password or key.
- **Addresses:** only `https://` is accepted, with no user or password in the address. Redirects are not followed, so a credential is never sent to another host; the error names where the server redirects to.
- **Names:** a WebDAV base path and an S3 prefix are parts joined by `/`. Each part holds only letters, digits, `.`, `_` and `-`, and starts with a letter or a digit. Set names and file names follow the same rule.
- **No proxy:** the proxy environment variables (`HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`) are ignored. The target must be reachable directly.
- **A stalled transfer ends:** a connection on which nothing moves for 5 minutes, either way, fails the run. That covers a server that stops reading an upload or stops sending a download. A run has no overall time limit otherwise, because a large tenant takes as long as it takes.
- **Check a target before relying on it:** `mk-admin backup-target-check -target-file FILE` writes a small file, lists it, reads it back and removes it. The file goes up the way a tenant's file does, chunked on WebDAV, so a server that refuses chunked uploads fails the check. On S3 it does not try a multipart upload (a file of 16 MiB or more), and its output says so. It prints `ok` or which step failed and why. For example:
  - "the login was refused; check the user and the password"
  - "the server's TLS certificate is not for this name"
  - "the connection was refused; check the address and the port, and that the service is switched on"
  - "the secret key does not match the access key (or the region is wrong)"
  - "the bucket does not exist; make it first"
  - "the target is full"

## Checking a backup (the restore drill)

```
docker exec "$(docker ps -q -f label=coolify.serviceName=mk-mail)" /mk-admin verify-backup -store /var/lib/mailkern-mail -tmp /var/lib/mailkern-mail/backups /var/lib/mailkern-mail/backups/<file>
```

- **What it does:** restores the file into a scratch store, opens every mailbox, loads every folder, and checks that every indexed message has its file. It prints the report as JSON and removes the scratch store.
- **`-store`:** the store the result is recorded in (`backups/status.json`, "The status" above): the time, passed or not, and the `missing` and `damaged` counts. The store's mail is not touched. Passed is exit status 0, so look at `missing` too. Without the flag nothing is recorded. Only the last check and the last passed one are kept, so when you check several files, look at each one's exit status.
- **`-tmp`:** the scratch store needs room for one tenant's mail. It must sit on the volume, because the container's root filesystem is read-only.
- **The report:**
  - `messages`: what the indexes hold.
  - `missing`: indexed messages without their file. Expunges during the backup make a few; many mean something is wrong.
  - `orphans`: files no index names (deliveries during the backup); harmless.
  - `damaged`: folders that did not load. The exit status is 1 when any did.
- **Owner: when.** Once after the first deploy, and then monthly. Write the date and the report's counts in `mailserver/README.md` under "Backups".

## The backup gate before real mail (go-live plan #1689, stage 1 step 2; #1694)

No real mail is copied into the production `mk-mail` until all four hold, in this order. Every step on the host is the owner's.

1. **The cron line is in place:** the root crontab holds the line of "Backups" above, unchanged, and the next run's line in `/var/log/mailkern-mail-backup.log` names every tenant with exit status 0.
2. **The volume is in the host backup:** the next host backup after that run has the mail volume's `backups/` on the Storage Box (the host backup mirrors every Docker volume, "What the host backup copies" above). Check that the newest `mailkern-mail-<tenant id>-….tar.gz` is there.
3. **`verify-backup` passes** on each tenant's newest file, as in "Checking a backup" above: exit 0, `missing` 0, no `damaged`.
4. **A restore is tried on a copy,** never on the live volume: an empty volume of its own, with the live volume mounted read-only beside it:

   ```
   docker volume create mailkern-mail-drill
   docker run --rm --entrypoint /mk-admin -v <mail volume>:/live:ro -v mailkern-mail-drill:/var/lib/mailkern-mail <mk-mail image> restore /live/backups/<file>
   ```

   The empty volume is mounted where the image keeps the store, so Docker gives it the image's owner (user 10001) and the restore can write. Repeat the `docker run` for each tenant's file. Each report must show the `messages` of that file's backup line, `missing` 0 and no `damaged`, and the exit status must be 0. Then remove the copy with `docker volume rm mailkern-mail-drill`, and write the date and the counts in `mailserver/README.md` under "Backups".

`TestRestoreDrillOnACopyOfTheVolume` in `mailserver/cmd/mk-admin/drill_test.go` runs the same drill on every test run: it copies a store, backs up the copy with the cron line's command, verifies each file with its scratch store on the volume, restores every tenant into an empty store and compares the folders, messages (bytes and flags), held mail and contacts with the copy. It also checks that neither the live store nor the copy's store is changed.

## Restoring

`mk-admin restore` puts one tenant from a backup file into a store that does not hold it.

- **How it works:** it writes into a staging directory under `tmp/` and checks every mailbox and folder there. Only then does it move the tenant into place with one rename, and it prints the same report as `verify-backup`.
- **What it refuses:** a store that already holds the tenant, and a file that is cut, damaged or holds anything but the store's own files.
- **What it never brings back (work item #1572):** erased mail. A tenant erased since the backup was made (its tombstone `erased/<tenant>.json` is in the store) is not restored at all, and with `-erased FILE` every tenant and mailbox on the control plane's list is left out. The report names them under `skipped_erased`. Backups themselves keep erased mail until they rotate (14 days by default); none is rewritten. Tombstones are kept for the retention plus 30 days (44 by default) and then pruned by mk-mail's daily sweep.

- **Stop `mk-mail` before any database restore** (the control plane's MariaDB), and start it again only when the right database is back and checked. mk-mail's sweep, at each start and once a day, erases stores older than 24 hours that the control plane does not know. As a safety net (work item #1772) it erases nothing when more than 2 stores and more than 10 % of them are unknown, or when nothing at all is known: it logs an error, and `/healthz` shows `too_much_unknown` as the `alarm` of `erasure_sweep`. A few mailboxes made after an older dump can still be within that limit, and would be erased for good.

### One tenant, the server otherwise fine

1. **Pick the file:** the newest good backup of the tenant, checked first with `verify-backup` as above.
2. **Stop `mk-mail`** in Coolify. SMTP senders retry, so mail waits in their queues.
3. **Owner: move the broken tenant aside** on the host, inside the volume's directory: rename `tenants/<tenant id>` to `tenants-aside/<tenant id>-<date>`. Keep it until the restore is confirmed.
4. **Restore** with the image itself, since the container is stopped:

   ```
   docker run --rm --entrypoint /mk-admin -v <mail volume>:/var/lib/mailkern-mail <mk-mail image> restore /var/lib/mailkern-mail/backups/<file>
   ```

5. **Start `mk-mail`.** Check `/healthz`, then log in to one of the tenant's mailboxes over IMAP and see the folders and the newest messages.

### The whole server lost

1. **Restore the control plane's database first,** from the host backup's dump, as for the web app.
2. **Deploy `mk-mail`** with an empty volume. Do not let it receive mail yet: keep port 25 closed in the firewall until step 4.
3. **Copy each tenant's newest backup file** from the Storage Box into the new volume's `backups/`. mk-mail's tombstones are lost with the server, so first write the control plane's list of erased store ids into the volume: `php bin/mailkern mail:erased-store-ids > <mail volume>/backups/erased.json` (in the web container, ids only). Restore each with `mk-admin restore -erased /var/lib/mailkern-mail/backups/erased.json` (step 4 above), so no erased tenant or mailbox comes back. Read every report.
4. **Open port 25.** Senders' retries arrive. Check `/healthz`, then IMAP, POP3 and JMAP logins for one mailbox per tenant.

## The word index of a mailbox

Each mailbox has a word index in `search/` ([`SEARCH-INDEX.md`](SEARCH-INDEX.md)). mk-mail makes it in the background and keeps it up to date; the searches of JMAP (the webmail), IMAP and any extension use it. Messages it does not hold yet are searched by reading them, so a search is slower, never incomplete, until `waiting` is 0. The index is made from the messages, so nothing is lost with it, and mk-mail repairs a damaged one by itself.

- **The first start with the indexer** reads every message of every mailbox once, at up to about a millisecond each (more from a cold disk), and writes about 3% of the mail's size into `search/`. `search_indexing` in `/healthz` shows how far it is: `waiting` is 0 when it is done.
- **What to look at in `search_indexing`:** `failing` and `last_error` (a disk that is full, usually), `damaged`, and `purge_overdue`, which must be 0: it counts the mailboxes where words of a removed message are on disk for more than an hour.
- **Memory:** `MK_MAIL_SEARCH_MEMORY`, in bytes, is the budget for the open indexes (default 268435456, 256 MiB). The production compose file does not pass it yet; the default holds until it does.

- **`mk-admin search-check [-store DIR] [-tenant ID [-mailbox ID]]`** reads each index whole, every byte against its checksum, and compares it with the mailbox's messages. It changes nothing and is safe while `mk-mail` runs. One line per mailbox:
  - `exists`: the mailbox has an index. None is no damage.
  - `messages`, `indexed`, `dead`: the mailbox's messages, those the index holds, and removed messages still in its files.
  - `segments`, `fresh`, `bytes`: its segment files, the messages in its journal, and the size of both.
  - `dropped_bytes`, `leftover`: what a crash left in the journal and as files; the next open of the index removes it.
  - `unknown`: files in `search/` that are not the store's. They stay there.
  - `unreadable`: messages a rebuild could not read.
  - `damaged`: damaged parts of the index, and folders that cannot be read, each on a line of its own on standard error.
- **`mk-admin search-rebuild`**, with the same options, makes the index anew from the messages and then checks it. It can run next to `mk-mail`, which leaves the index alone meanwhile and goes on from the new one at the mailbox's next change.
- **The exit status** is 1 when anything is damaged or a mailbox could not be done; the other mailboxes are done all the same.

## After every deploy

From section 6 of the design (the 502 trap):

1. The web app opens.
2. `https://mail.mailkern.example/.well-known/jmap` answers 401 without credentials (not 502).
3. `http://mx.mailkern.example/.well-known/acme-challenge/mailkern-probe` answers our 404 (not the proxy's).
4. `docker exec … /mk-mail healthcheck` exits 0.
5. Where the mail host serves the web client: `php bin/webmail-check https://mail.mailkern.example` exits 0 ("Serve the web client").
6. The next scheduled backup line in `/var/log/mailkern-mail-backup.log` shows every tenant.

## The quarantine cap (work item #1549)

Each tenant's quarantine is capped (the tenant's `limits.quarantine_bytes`, else `MAILSERVER_QUARANTINE_CAP_BYTES`, default 1 GiB; docs/MAILSERVER.md section 4). Above the cap the control plane evicts the oldest held copies, at most 200 per tenant a run.

- **Before the deploy that brings the cap**, count what it will do: `php bin/mailkern mail:quarantine-usage` in the web container. It is read only and prints how many tenants hold quarantined mail, which are over their cap (by tenant id) and by how many bytes, never an address.
- A tenant far over goes down over hours, 200 copies a run, never all at once. To keep one tenant's held mail, an operator raises its cap on the tenant's limits form first.
- mk-mail's backstop needs no step: it counts the held files itself. Above 1.5 times the cap, a spam copy goes into Junk and a virus copy is refused at the end of DATA.

## The outbound spool (work item #1553)

While the control plane does not answer, a logged-in mailbox's mail for other domains waits in mk-mail's outbound spool (`spool/outbound/`, `MK_MAIL_OUTBOUND_SPOOL_DIR`, `off` to switch it off) instead of getting `451`. An API key's mail still gets `451`. Details: docs/MAILSERVER.md section 1, "The outbound spool".

- **A control-plane restart needs no step.** Once it answers, mk-mail hands the waiting mail over, at most 10 a second, each mailbox's in the order it was sent. A repeat after a crash stores nothing new.
- **Watch** `spool.outbound` in mk-mail's `/healthz`: files, bytes, the oldest, `damaged` and `alarm` (at 80 % of 1 GiB or 10,000 messages). When it is full a mailbox gets `452` and its client tries again.
- **Mail not handed over in 24 hours** is not sent: the sender gets a "Not sent" report in their own Inbox. So is mail the control plane refuses at hand-over (a paused mailbox, a send limit, a suspended tenant).
- **Damaged entries** are never sent and never deleted by mk-mail. `mk-admin outbound-damaged` in the mk-mail container lists them; look at them and remove them by hand.
- **Deploy mk-mail before the control plane** for this release: the control plane's mailbox answer gains `send_limit_hour`, which an older mk-mail refuses.

## Forwarding to outside addresses (work item #1718)

A mailbox or a shared mailbox can also send its mail to one outside address. `mk-mail` sends the message as it came, with its original sender, straight to the mail servers of that address's domain on port 25. The mailbox always keeps its own copy. Only domains on the operators' list are ever sent to, and the list starts empty. How the sender works: `mailserver/README.md`, "Forwarding to an outside address".

### Before the first forward

- **Deploy mk-mail before the control plane.** An older mk-mail refuses the recipients answer's `forward_to`, and mail to a forwarding mailbox would wait.
- **The PTR.** The IPv4 address that mk-mail's container leaves from needs a PTR record with the name in `MK_MAIL_HOSTNAME`, and that name must resolve back to the same address. It is set at the hosting provider, by the owner. mk-mail does not start sending with a host name that is not a full domain name: the forwards then wait, and `spool.forward.error` in `/healthz` says why.
- **Outgoing port 25** must be open from mk-mail's container. Some providers block it until asked. While it is blocked every try ends as `forward_waiting` with the reason `connect` in the mail trace.
- **SPF and DMARC at the receiver.** The original sender is kept, so SPF fails there for mail from outside. DMARC still passes when the sender's DKIM signature does, since the message is not changed. A receiver that refuses on SPF alone must be told to accept this server's address.

### Turn it on

1. As a platform operator, open **Forwarding domains** (`/platform/forward-domains`) and add the domain of the outside address. The match is exact: a subdomain is a domain of its own.
2. On the mailbox or shared mailbox, set **Forward to** (`forward_to` over the API and MCP).
3. Send one mail to the mailbox from outside and open its mail trace: `To be forwarded`, then `Forwarded` with the mail server that took it.

### What is forwarded

- **Forwarded:** mail the spam and virus checks accept, to the mailbox's own address or to an alias of it.
- **Not forwarded:** mail that goes to Junk or quarantine, also when it is released later; mail the domain's catch-all took; mail a rule forwarded from another mailbox; mail whose From is the mailbox itself or one of its aliases; mail that had been delivered to the mailbox before, or that has passed 25 servers. The last three are in the trace as `Not forwarded`, except a rule's copy, which leaves no event.
- **A copy over 25 MiB** fails at once.

### Switch it off

No step needs a deploy or a restart, and each also stops what already waits: the control plane is asked again before every try, and a forward that is no longer allowed is dropped as `Not forwarded`.

- **One mailbox:** empty its **Forward to**.
- **One domain:** remove it on **Forwarding domains**. The page first says how many mailboxes forward there. They keep the address, so adding the domain again turns them on again.
- **Everything:** remove every domain on the list.

A message already on its way to the other server when this is done may still arrive.

### Watch it

- **`spool.forward` in mk-mail's `/healthz`:** `files` and `oldest_age_seconds` are what waits. `sent`, `skipped`, `failed` and `last_failed_at` count since mk-mail started.
- **`alarm`** is on for 24 hours after a forward failed, at 80 % of the spool (1 GiB or 10,000 messages), and while forwards wait that cannot be sent at all. The counts and the 24 hours are in memory: a restart clears them. The trace and the notice stay.
- **A forward that failed** puts a notice in the mailbox, with the sender, the subject and the reason, and `Forward failed` in the trace. It is not tried again; the mailbox has the mail. A refusal (5xx) fails at once, everything else after three days of tries.
- **When the spool is full** the mail for forwarding mailboxes waits in the inbound spool, copy and all, until there is room. Look at why the other server does not take mail, or switch the domain off.
- **While the control plane does not answer** the forwards wait. mk-mail never sends on an older answer.
- **A duplicate** can reach the outside address when a connection drops after the message went over and before the answer came. It has the same Message-ID.

## Health and alarms

The web app's own `/healthz` answers everyone with the status alone: `{"status":"ok"}` with 200, or `{"status":"unavailable"}` with 503 when the database, a migration or Redis is not right. That is all an uptime check or a deploy script needs. The checks behind it (the database `schema_version`, pending migrations, timings and the reason a dependency failed) are shown only on the internal port (`MAILSERVER_INTERNAL_PORT`, 8081, when `MAILSERVER_SERVICE_TOKEN` is set) and to an operator signed in to the admin UI, who can open `https://<app host>/healthz` in the same browser (work item #709). The schema version tells an outsider which release runs, so it is no longer public.

mk-mail's `/healthz` on its internal port reports the listeners, the spool (with the outbound spool and the forwards to outside addresses under it), the delivery, the trace, the certificates, the word indexes (`search_indexing`) and, with a scanner set, the virus scanner (`virus_scanning`: its state, engine, signatures and their age). Its warnings are `scan_unreachable` (away for more than 5 minutes) and `scan_signatures_stale` (signatures older than 48 hours); neither makes mk-mail unhealthy. The alarms of section 6 (disk below 15 %, spool older than 15 minutes, certificate under 14 days, and the rest) go to the stack's monitoring once the owner chooses the channel. A backup cron line that fails writes to its log; wiring that log into the alarms is part of that choice.

**Mail traces that come late (#2358)** are named on the operators' *Platform mail trace* page, with since when and why. The web app's log has the error when it fails on a batch. An event it keeps failing on is set aside in `spool/trace/aside/` on the mail server's volume: mk-mail logs `a trace event the control plane fails on is set aside` with its trace id and counts it in `/healthz` (`trace.shipping.set_aside`). The file holds the event's address in clear, like the journal, and goes after 30 days.

The virus scanner, `clamav` (docs/VIRUS-SCANNING.md), is used by mk-mail once `MK_MAIL_SCAN_ADDR` is set (`tcp://clamav:3310`), for mail received on port 25. **From then on mail depends on it:** while clamd is away, mail to every tenant that scans and defers (the default) is answered `451` and waits at its senders. To let mail through without it, empty `MK_MAIL_SCAN_ADDR` and redeploy mk-mail. `docker ps` shows it `healthy` about a minute after a start. When clamd or freshclam ends (a crash, or running out of memory), the container ends with it and Docker starts it again (#1183). Mail is deferred meanwhile, for the half minute to a minute clamd takes to load its signatures, and the container's restart count goes up by one. A count that keeps rising is a scanner that cannot stay up: its log says which daemon ended (`mailkern-start: clamd ended`). When it stays `unhealthy` with both daemons running, clamd is up but not answering: restart the `clamav` container. Its volume, `clamav-db`, holds only signatures, which are fetched again; it needs no backup.

### Reverse DNS and blocklists (#1554)

mk-mail checks each port 25 client's reverse DNS and, when lists are set, asks DNS blocklists about it (`docs/MAILSERVER.md` section 4, "Connect-time checks"). A slow or broken DNS never costs mail: an error never scores or refuses.

- **Reverse DNS** is on by default and only scores. `MK_MAIL_RDNS_POLICY=log` turns the scores off; `reject_none` refuses clients without reverse DNS at RCPT (`550 5.7.25`). Before choosing `reject_none`, look for a while at the mail traces' `rdns` events with the result `none` (the admin UI's trace pages; refused connections are in `mail_connection_events`): some small but legitimate senders have no PTR record.
- **Blocklists** are off by default. `MK_MAIL_DNSBL` names them, for example `bl.example.org=score:3.0,other.example.net=reject`. Each list's terms must be read before it is turned on:
  - **Spamhaus** asks commercial mail services for a paid data feed subscription, and its free mirrors refuse queries sent through big public resolvers. Turning it on is a cost, so it is the owner's decision (R3).
  - **SpamCop** names no fee, and itself advises scoring listed mail, not refusing it. Use `score:`.
  - **Barracuda**: its terms were not verified; read them first.
- **The resolver:** without `MK_MAIL_DNSBL_RESOLVER` the lists are asked through the container's resolver, like SPF and DKIM. A list that refuses public resolvers answers `127.255.255.254`. mk-mail then counts the answer as an error, not a listing, and shows an `alarm` for the zone on `/healthz` `dnsbl`. Point `MK_MAIL_DNSBL_RESOLVER=<ip:port>` at a recursive resolver of your own to fix it.
- **The counters:** `/healthz` `dnsbl` shows each zone's `queries_today` (UTC), which is the volume a list's terms speak of. `dnscheck.skipped` counts the lookups skipped because 200 were already in flight; a rising count means the DNS is slow.
- **Undo:** empty `MK_MAIL_DNSBL` (or set a list to `log`) and redeploy mk-mail. A setting that is not valid stops mk-mail at start, and its log says which one.
- **Not passed yet:** the production compose file does not pass `MK_MAIL_RDNS_POLICY`, `MK_MAIL_DNSBL` or `MK_MAIL_DNSBL_RESOLVER` to mk-mail yet. Until it does, the defaults hold: reverse DNS scores, and no list is asked.

## Run the mail server where the standard ports are taken

For a server where another program already holds ports 25, 465, 587 and 993, such as a staging environment on a host that runs another mail server. Mail apps then reach Mailkern's mail server (`mk-mail`) on other ports of the same address. Production's go-live on the standard ports is a separate step (work item #369).

`docker-compose.yml` has the `mk-mail` service. With none of the settings below it runs idle: only its internal port 8025 on the compose network, no mail listener. Its mail ports and its HTTP listeners for the proxy go to a random port on `127.0.0.1` only, so nothing is reachable from the network. Everything below is set as the deployment's environment variables (in Coolify, or the `.env` next to the compose file), never in the repository. The compose file itself is not edited and needs no override file (#663, #684).

### 1. The settings

Set these as the application's environment variables:

| Variable | Value | What it does |
|---|---|---|
| `MAILSERVER_SERVICE_TOKEN` | a secret: `openssl rand -hex 32` | Shared by web and mk-mail. It turns on the internal API on the web's port 8081 (compose network only). Keep it as a secret in Coolify. |
| `MK_MAIL_CONTROL_PLANE_URL` | `http://web:8081` | mk-mail looks up mail domains, mailboxes and logins here. |
| `MAILSERVER_URL` | `http://mk-mail:8025` | The app releases and deletes held messages through mk-mail. |
| `MAILSERVER_CLIENT_HOST` | the mail host, like `mail.mailkern.example` | mk-mail's name in SMTP and in its certificate; the name mail apps connect to. It also makes the mail domain page suggest SRV records, see "What does not work". |
| `MK_MAIL_SUBMISSION_ADDR` | `:587` | Sending from mail apps, STARTTLS. |
| `MK_MAIL_SUBMISSIONS_ADDR` | `:465` | Sending from mail apps, TLS from the start. |
| `MK_MAIL_IMAPS_ADDR` | `:993` | Reading mail, TLS from the start. |
| `MK_MAIL_SMTP_ADDR` | `:25` | **Required** with IMAP or submission on: they hand messages to SMTP's spool, and mk-mail refuses to start them without it. Whether port 25 is reachable from outside is `MK_MAIL_PUBLISH_SMTP` (step 2); unset, it stays on loopback. |

Plus the certificate, step 3. IMAP on 143 stays off (decision D8).

These are optional, each off while empty (#684 passes them through the compose file):

| Variable | Value | What it does |
|---|---|---|
| `MK_MAIL_POP3S_ADDR` | `:995` | Reading mail over POP3, TLS from the start. Same certificate and logins as IMAP; a mailbox's POP3 checkbox (protocol `pop3`) allows it. |
| `MK_MAIL_POP3_ADDR` | `:110` | POP3 with `STLS`; `USER` is refused until `STLS`. |
| `MK_MAIL_JMAP_ADDR` | `:8443` | JMAP, plain HTTP for the proxy (step 7). A mailbox's JMAP checkbox (protocol `jmap`) allows it. |
| `MK_MAIL_JMAP_URL` | `https://<MAILSERVER_CLIENT_HOST>` | The https origin JMAP clients use; the session's URLs start with it. Empty: the request's Host. |
| `MK_MAIL_CALDAV_ADDR` | `:8444` | Calendars (#657), plain HTTP for the proxy (step 7). |
| `MK_MAIL_CARDDAV_ADDR` | `:8445` | Contacts (#683), plain HTTP for the proxy (step 7). Needs CalDAV on, because one principal serves both. |
| `MK_MAIL_PUSH_VAPID_PRIVATE_KEY` | from `mk-admin vapid-keys` | Optional, a secret: turns on JMAP push subscriptions with web push for browsers (#689). Empty: off, and clients use the event source. Changing it ends every browser's subscription; the web client subscribes again. |
| `MK_MAIL_PUSH_VAPID_SUBJECT` | `mailto:postmaster@<mail domain>` | Required with the key: how a push service (Google, Mozilla, Apple) reaches the operator. |
| `MK_MAIL_PUSH_APNS_*` | five settings | Push to the iPhone app: see "Push to the iPhone app" below. |

Web push: mk-mail posts each push message to the push service the browser chose (such as `fcm.googleapis.com`, `updates.push.services.mozilla.com` or `web.push.apple.com`) on port 443, so the container needs outbound https. It never posts to a private, loopback or link-local address, whatever the subscription says. The two variables are not passed to the mk-mail service in `docker-compose.yml` yet: turning push on in production is a compose change (two `environment:` lines) for the owner, with the key kept with the other secrets of the deployment. Push to the iPhone app has settings of its own, which the compose file does pass: "Push to the iPhone app" below. Android's (`MK_MAIL_PUSH_FCM_SERVICE_ACCOUNT_FILE`) is not passed yet.

Calendars and contacts: a mailbox's "CalDAV and CardDAV" checkbox (protocol `caldav`) allows both. The proxy forwards `X-Forwarded-Proto: https` to JMAP, CalDAV and CardDAV; without it, a login is refused. Address books and calendars, with the todos and their comments, are in `mk-admin backup` since #1146 ("Calendars and contacts (format version 2)" above).

### 2. The ports

Each mail port has a setting for its host side: a port number publishes on every address of the host, and an address and a port (`127.0.0.1:1993`) publishes on that address only. Unset, the port stays on a random loopback port, unreachable from the network.

| Variable | Alternative-port value | Container port |
|---|---|---|
| `MK_MAIL_PUBLISH_SMTP` | `2525` | 25 |
| `MK_MAIL_PUBLISH_SUBMISSION` | `1587` | 587 |
| `MK_MAIL_PUBLISH_SUBMISSIONS` | `1465` | 465 |
| `MK_MAIL_PUBLISH_IMAPS` | `1993` | 993 |
| `MK_MAIL_PUBLISH_POP3S` | `1995` | 995 |
| `MK_MAIL_PUBLISH_POP3` | `1110` | 110 |

The HTTP listeners are plain HTTP, so they are never published beyond `127.0.0.1`: their setting is the host port alone, and the compose file puts `127.0.0.1` in front of it. A proxy on the host itself (step 7) reaches them there; a proxy on the container network (Coolify's) reaches `mk-mail:8443`, `:8444` and `:8445` directly and needs none of them.

| Variable | Value for a proxy on the host | Container port |
|---|---|---|
| `MK_MAIL_PUBLISH_JMAP` | `18443` | 8443 |
| `MK_MAIL_PUBLISH_CALDAV` | `18444` | 8444 |
| `MK_MAIL_PUBLISH_CARDDAV` | `18445` | 8445 |

Before #684, `MK_MAIL_PUBLISH_CALDAV` and `MK_MAIL_PUBLISH_CARDDAV` took an address too (`127.0.0.1:8444`). That form now fails the deploy with an invalid port; set the port alone.

These are the same numbers as the local live runs. `MK_MAIL_PUBLISH_SMTP` is optional: SMTP must be on for IMAP and submission, but its port only needs publishing for tests that send to 2525 (see "What does not work"). Docker publishes on every address of the host and passes the host's own firewall rules, so the provider's firewall must allow exactly the ports set here and nothing else of mk-mail. The internal port 8025 and the web's 8081 are never published: the compose file has no setting for them, and a test keeps it so.

### 3. The certificate

Mail apps check the certificate against `MAILSERVER_CLIENT_HOST`, so mk-mail needs a real certificate for that name. Use one of these; with none, a TLS listener does not start.

**The certificate as variables, for a platform that keeps secrets as variables** (Coolify):
- `MK_MAIL_TLS_CERT_PEM`: the full chain as PEM text, the server's certificate first.
- `MK_MAIL_TLS_KEY_PEM`: its private key as PEM text. Keep it as a secret.
- The text may have real newlines, or the two characters `\n` between its lines (one line). A trailing newline does not matter.
- mk-mail checks that the key belongs to the certificate when it starts. Its start line says `"tls_source":"environment"`, never the text. Each value may be at most 64 KiB.
- mk-mail reads them when it starts: after renewing the certificate (at least every 90 days for a Let's Encrypt certificate), set the new text and restart mk-mail. Production's route for this, renewed every 60 days, is "The certificate and its renewal" below.

**Certificate files on the volume:**
- Put the chain and its key in the `mk-mail-data` volume, for example under `tls/` in it.
- Set `MK_MAIL_TLS_CERT_FILE=/var/lib/mailkern-mail/tls/cert.pem` and `MK_MAIL_TLS_KEY_FILE=/var/lib/mailkern-mail/tls/key.pem`.
- The files must be readable by uid 10001. When both the files and the text are set, the files win (`"tls_source":"files"`).
- After replacing them, restart mk-mail.

**ACME through Coolify's proxy is not proven, and this file sets up no route for it.** mk-mail can get its own certificate (`MK_MAIL_ACME_DIRECTORY_URL`, `MK_MAIL_ACME_NAMES`, `MK_MAIL_ACME_AGREE_TERMS=yes`), but the CA must reach `http://<MAILSERVER_CLIENT_HOST>/.well-known/acme-challenge/…` on port 80, and mk-mail answers it on its internal port 8025. Two reasons it is left out:
- A Coolify domain on the `mk-mail` service (a `SERVICE_FQDN_MKMAIL_8025` marker) routes the whole host name to port 8025, including `/healthz` and the quarantine calls. Those are protected by the token, but the internal port is not meant for the internet.
- Coolify's proxy (Traefik) answers `/.well-known/acme-challenge/` on port 80 itself, for its own certificates. mk-mail's challenge then probably never arrives.

Test before relying on it: step 3 of "After every deploy" (`http://<host>/.well-known/acme-challenge/mailkern-probe` must answer mk-mail's 404, not the proxy's). If it answers the proxy's, use the variables or the files.

### 4. A mail app

Set the app up by hand. Automatic setup suggests the standard ports.
- **Incoming:** IMAP, server `MAILSERVER_CLIENT_HOST`, port **1993**, SSL/TLS.
- **Outgoing:** SMTP, the same server, port **1465** with SSL/TLS, or **1587** with STARTTLS.
- **Login:** the mailbox's address as the user name, and an app password (or the mailbox's password).

### 5. The SMTP page

A tenant's **SMTP** tab shows these settings to the people who set up mail apps (#707): the server name (`MAILSERVER_CLIENT_HOST`) and SMTP on 465 (SSL/TLS) and 587 (STARTTLS), IMAP 993, POP3 995, CalDAV and CardDAV, each with a copy button. It reads the same variables as `mk-mail`; nothing extra is set for it, and no host name is written into the code:

- A listener that is off (`MK_MAIL_<NAME>_ADDR` empty or `off`) is shown as "Not offered by this installation".
- A listener that runs shows the port mail apps reach: `MAILSERVER_CLIENT_SUBMISSIONS_PORT`, `MAILSERVER_CLIENT_SUBMISSION_PORT`, `MAILSERVER_CLIENT_IMAPS_PORT` or `MAILSERVER_CLIENT_POP3S_PORT` when set (a port forwarded somewhere else), otherwise the host side of its `MK_MAIL_PUBLISH_<NAME>`.
- A listener whose port is not published (`MK_MAIL_PUBLISH_<NAME>` unset, or on `127.0.0.1` only) is shown as "Runs on this server, but this installation does not publish its port".
- CalDAV and CardDAV are listed as `https://<MAILSERVER_CLIENT_HOST>/.well-known/caldav` and `/carddav` when their listener is on, because the proxy serves them on 443.
- POP3 on 995 shows as offered once `MK_MAIL_POP3S_ADDR` is set and its port published (`MK_MAIL_PUBLISH_POP3S`).

On the alternative ports of this section the page lists 1465, 1587, 1993 and 1995 by itself, as long as the publish variables are set as in step 2.

### 6. Set-up on phones and computers

Each mailbox has a set-up page (#728), linked from its page as "Set up on a phone or computer". It needs nothing new beyond the settings above, but these routes must reach the right service:

- **On the app's host (`PUBLIC_URL`):** `/setup/profile/<token>` and `/setup/profile/<token>/download`. These pages need no session. The token is the only key. It works once and expires after 10 minutes. The QR code and the link are built from `PUBLIC_URL`, so that must be the address a phone can reach.
- **The discovery answers** are served by the app, not by mk-mail. They are autoconfig (`/.well-known/autoconfig/mail/config-v1.1.xml`, `/mail/config-v1.1.xml`), Autodiscover POX (`/autodiscover/autodiscover.xml`) and Autodiscover JSON (`/autodiscover/autodiscover.json/v1.0/<address>`). Route `autoconfig.<domain>` and `autodiscover.<domain>` to the app where a tenant points those names at it.
- **On the mail host,** `/.well-known/caldav`, `/.well-known/carddav` and `/dav/` go to mk-mail, as in step 7.
- **The profile is signed by mk-mail**, on its internal port (`POST /internal/v1/profiles/sign`, with the service token). It uses mk-mail's own TLS certificate (ACME, files or variables, step 3). The key never leaves mk-mail. Without `MAILSERVER_URL`, or without a certificate, the profile is served unsigned: the device shows it as "Not verified" but installs it. The response header `X-Mailkern-Profile-Signed: yes|no` says which.
- **DNS:** with CalDAV or CardDAV on, the mail domain page also suggests `_caldavs._tcp` and `_carddavs._tcp` SRV records (`0 1 443 <MAILSERVER_CLIENT_HOST>.`) and TXT `path=/dav/` (RFC 6764). They are optional. Thunderbird and DAVx5 use them to find calendars and contacts from the address alone. Domain Connect does not set them, so the page lists them under "by hand".

**Check it from outside** with `php bin/client-discovery <address>`. It walks each client's discovery the way the client does: Thunderbird's autoconfig order and its DAV lookup, Outlook's Autodiscover, and the iPhone's and DAVx5's DAV lookup. With `--profile-link=<url>` it also opens a set-up link and checks that a second download gets a 410. Note that this uses up the link. Use `--connect-to=<host>:443:<ip>:443` to test a host before its DNS points there, and `--json` for a machine-readable report. The exit code is 0 when no step failed and 1 when one did.

### 7. Proxy routes for JMAP, CalDAV and CardDAV

JMAP, CalDAV and CardDAV are plain HTTP listeners (step 1). A proxy ends TLS on 443 for the mail host name (`MAILSERVER_CLIENT_HOST`, the name in mk-mail's certificate) and routes these paths to them:

| Path on the mail host | To | Listener |
|---|---|---|
| `/.well-known/jmap` | mk-mail 8443 | `MK_MAIL_JMAP_ADDR` |
| `/jmap/` (API, upload, download, event source) | mk-mail 8443 | `MK_MAIL_JMAP_ADDR` |
| `/push/apns/` (the iPhone app registers for push) | mk-mail 8443 | `MK_MAIL_JMAP_ADDR` |
| `/push/fcm/` (the Android app registers for push) | mk-mail 8443 | `MK_MAIL_JMAP_ADDR` |
| `/.well-known/caldav` | mk-mail 8444 | `MK_MAIL_CALDAV_ADDR` |
| `/dav/` | mk-mail 8444 | `MK_MAIL_CALDAV_ADDR` |
| `/.well-known/carddav` | mk-mail 8445 | `MK_MAIL_CARDDAV_ADDR` |
| `/dav/addressbooks/` (the longer path wins over `/dav/`) | mk-mail 8445 | `MK_MAIL_CARDDAV_ADDR` |

The two push routes answer 404 while their push is off ("Push to the iPhone app" below), so they may be there from the start. Without them an app's registration gets the web client's page, and the phone gets no notification. Route these two prefixes only, not all of `/push/`.

An extension may need one more route on this host name for the protocol it serves. The extension's own docs name it, with what it needs of the proxy; the core needs none. (#1491) ActiveSync, which is built in and off for every mailbox, needs one only where you turn it on: [its OPERATIONS.md](../mailserver/extensions/activesync/docs/OPERATIONS.md), and read the patent warning there first.

What every route needs:
- **`X-Forwarded-Proto: https`.** The listeners take a password only with it (JMAP answers 403 without it, CalDAV and CardDAV refuse the login). Only the proxy may set it: never route these listeners without TLS in front.
- **A body of up to 30 MB** (`client_max_body_size 30m`): a JMAP upload may be 25 MiB (`maxSizeUpload`), and a large contact photo or calendar import is sent in one request.
- **Request buffering off** (`proxy_request_buffering off`), so a large upload streams to mk-mail, which checks the size and the login itself; and **response buffering off** with a long read timeout for the JMAP event source (`/jmap/eventsource`), which stays open and sends a ping now and then.
- **The `Host` header kept**, so the session's URLs and CalDAV's redirects name the mail host. With `MK_MAIL_JMAP_URL` set, JMAP's URLs come from it anyway. The browser sign-in (#687) compares a request's `Origin` with that origin too, so a proxy that rewrites `Host` without `MK_MAIL_JMAP_URL` set breaks the sign-in.
- **The `Origin`, `Cookie` and `X-Mailkern-CSRF` headers passed on unchanged** (nginx does by default). The mailbox owner's account page is `https://<mail host>/jmap/account` and the web client's sign-in is under `/jmap/auth/`. Both are inside the `/jmap/` route, so no new route is needed. They work only with the control plane (`MK_MAIL_CONTROL_PLANE_URL`); with a mailbox file they answer 404.
- Nothing else of mk-mail on this host name: `/healthz` and the internal port 8025 stay off the public route.

**nginx on the host** (aaPanel, as on the temporary test server of 2026-12-09, where POP3, JMAP and CalDAV passed 41 protocol checks through this block). The listeners are published on loopback with step 2's `MK_MAIL_PUBLISH_JMAP=18443`, `MK_MAIL_PUBLISH_CALDAV=18444` and `MK_MAIL_PUBLISH_CARDDAV=18445`. The certificate is Let's Encrypt's for the mail host (certbot with a webroot; the same files can feed mk-mail's certificate, step 3). In aaPanel, put the file in `/www/server/panel/vhost/nginx/<mail host>.conf` (a site of its own, not one of the panel's sites) and reload nginx:

```nginx
server {
    listen 80;
    server_name mail.example.com;
    # Let's Encrypt renewals (certbot --webroot -w /www/wwwroot/mail.example.com)
    location ^~ /.well-known/acme-challenge/ { root /www/wwwroot/mail.example.com; }
    location / { return 301 https://$host$request_uri; }
}

server {
    listen 443 ssl;
    http2 on;
    server_name mail.example.com;

    ssl_certificate     /etc/letsencrypt/live/mail.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/mail.example.com/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;

    client_max_body_size 30m;
    proxy_request_buffering off;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header Connection "";

    # JMAP (MK_MAIL_PUBLISH_JMAP)
    location = /.well-known/jmap { proxy_pass http://127.0.0.1:18443; }
    location /jmap/ {
        proxy_pass http://127.0.0.1:18443;
        proxy_buffering off;        # the event source streams
        proxy_read_timeout 1h;
    }

    # Push to the phone apps, on the JMAP listener
    location /push/apns/ { proxy_pass http://127.0.0.1:18443; }
    location /push/fcm/  { proxy_pass http://127.0.0.1:18443; }

    # CalDAV (MK_MAIL_PUBLISH_CALDAV) and CardDAV (MK_MAIL_PUBLISH_CARDDAV)
    location = /.well-known/caldav   { proxy_pass http://127.0.0.1:18444; }
    location /dav/                   { proxy_pass http://127.0.0.1:18444; }
    location = /.well-known/carddav  { proxy_pass http://127.0.0.1:18445; }
    location /dav/addressbooks/      { proxy_pass http://127.0.0.1:18445; }

    location / { return 404; }
}
```

With the web client served (#688), the last line sends `/` to the `webmail` service instead: see "Serve the web client" below. `proxy_pass` without a path passes the request's path unchanged, which mk-mail expects. Leave out the CardDAV lines while `MK_MAIL_CARDDAV_ADDR` is off (`/dav/addressbooks/` then goes to CalDAV, which answers 404). With Coolify instead, its proxy reaches the container network: route the same paths of the mail host to `mk-mail` on 8443, 8444 and 8445 and leave the publish settings empty.

**Check it:** `curl -si https://mail.example.com/.well-known/jmap` answers 401 with a `WWW-Authenticate` challenge; `curl -si https://mail.example.com/.well-known/caldav` and `/.well-known/carddav` answer a redirect to `/dav/`; `php bin/client-discovery <address>` walks the DAV lookup as clients do.

**DNS for discovery.** Clients that read SRV records find the server from the address alone (RFC 6186, RFC 8314, RFC 6764). At each mail domain:

| Record | Value | Suggested on the mail domain page |
|---|---|---|
| SRV `_submissions._tcp` | `0 1 465 <MAILSERVER_CLIENT_HOST>.` | yes, once `MAILSERVER_CLIENT_HOST` is set (port from `MAILSERVER_CLIENT_SUBMISSIONS_PORT`) |
| SRV `_imaps._tcp` | `0 1 993 <MAILSERVER_CLIENT_HOST>.` | yes, likewise (port from `MAILSERVER_CLIENT_IMAPS_PORT`) |
| SRV `_pop3s._tcp` | `0 1 995 <MAILSERVER_CLIENT_HOST>.` | yes, once `MAILSERVER_CLIENT_HOST` is set, always on 995 and whether POP3 is on or not |
| SRV `_caldavs._tcp` | `0 1 443 <MAILSERVER_CLIENT_HOST>.` | yes, while `MK_MAIL_CALDAV_ADDR` is on (#728) |
| TXT `_caldavs._tcp` | `path=/dav/` | yes, with the SRV record above |
| SRV `_carddavs._tcp` | `0 1 443 <MAILSERVER_CLIENT_HOST>.` | yes, while `MK_MAIL_CARDDAV_ADDR` is on (#728) |
| TXT `_carddavs._tcp` | `path=/dav/` | yes, with the SRV record above |

All of them are optional: a missing one does not make the domain incomplete, and the page checks each against DNS. JMAP has no SRV record: clients find it at `https://<host>/.well-known/jmap` (RFC 8620 section 2.2), so the mail host name is all they need.

### Push to the iPhone app

The app shows "New mail" and the unread number through Apple's push service (APNs). mk-mail sends them itself, over outbound https to `api.push.apple.com`, and never sends a sender, a subject or an address. It needs JMAP on (step 1), the `/push/apns/` route (step 7) and an APNs key. The key comes from the Apple developer account that publishes the app, so this is for whoever publishes a build of it under their own bundle id.

| Variable | Value |
|---|---|
| `MK_MAIL_PUSH_APNS_KEY_SOURCE` | the key's path **on the host**, like `/etc/mailkern/apns/AuthKey.p8` |
| `MK_MAIL_PUSH_APNS_KEY_FILE` | its path **in the container**, always `/run/mailkern-push/apns.p8` |
| `MK_MAIL_PUSH_APNS_KEY_ID` | the key's id, 10 letters and digits |
| `MK_MAIL_PUSH_APNS_TEAM_ID` | the developer team's id, 10 letters and digits |
| `MK_MAIL_PUSH_APNS_TOPIC` | the app's bundle id |

**Set all five or none.** With JMAP on, mk-mail does not start when one is missing or the key cannot be used, and then no mail is served. So place the key, try it, and only then set the variables.

**1. Place the key.** Apple lets you download the `.p8` file once: keep the master copy somewhere safe off the server. Copy the file to the host by path, never pasted, printed or put in a variable. Then, as root:

```sh
install -d -o root -g root -m 0700 /etc/mailkern/apns
install -o 10001 -g 10001 -m 0600 <the copied file> /etc/mailkern/apns/AuthKey.p8
stat -c '%a %u %n' /etc/mailkern/apns/AuthKey.p8
```

`stat` says `600 10001`: uid 10001 is mk-mail's user, and mk-mail refuses a key that others may read. Remove the copied file afterwards. Do not put the key on the `mk-mail-data` volume, because a backup of the volumes would take it along. If the host's backup copies `/etc`, leave this folder out of it.

**2. Try it beside the running server.** This starts mk-mail's image once more with the key, an empty store in memory and no network, so it touches neither the mail nor Apple. The token is a dummy. SMTP, JMAP and the control plane's address are set because mk-mail reads the push settings only with them:

```sh
docker run -d --name mailkern-push-trial --network none --read-only --cap-drop ALL \
  --security-opt no-new-privileges:true \
  --tmpfs /var/lib/mailkern-mail:uid=10001,gid=10001,mode=0700,size=64m \
  --mount type=bind,source=/etc/mailkern/apns/AuthKey.p8,target=/run/mailkern-push/apns.p8,readonly \
  -e MK_MAIL_HOSTNAME=mail.example.com -e MK_MAIL_SMTP_ADDR=:25 -e MK_MAIL_JMAP_ADDR=:8443 \
  -e MK_MAIL_CONTROL_PLANE_URL=http://127.0.0.1:8081 \
  -e MAILSERVER_SERVICE_TOKEN=trial-only-not-a-real-token-0123456789 \
  -e MK_MAIL_PUSH_APNS_KEY_FILE=/run/mailkern-push/apns.p8 \
  -e MK_MAIL_PUSH_APNS_KEY_ID=<key id> \
  -e MK_MAIL_PUSH_APNS_TEAM_ID=<team id> \
  -e MK_MAIL_PUSH_APNS_TOPIC=<bundle id> \
  <mk-mail's image>
sleep 10
docker ps -a --filter name=mailkern-push-trial --format '{{.Status}}'
docker logs mailkern-push-trial 2>&1 | grep -E '"level":"ERROR"|mk-mail started'
docker rm -f mailkern-push-trial
```

- **Good:** the status is `Up … (healthy)` and the log has `mk-mail started` and no `ERROR` line. (Its warnings that the control plane is not available are expected.)
- **A key others may read:** the status is `Exited (1)` and the log says `the key file may be read by others`.
- **A missing file:** Docker refuses to start it with `bind source path does not exist`.

It proves the file, its mode and that the settings belong together. It does not prove that Apple accepts the key: only the first real notification does.

**3. Switch it on.** Set the five variables together and deploy.

**Check:** `curl -s -o /dev/null -w '%{http_code}\n' https://mail.example.com/push/apns/d/x/verification` answers `401`. A `404` means push is off in mk-mail; a `200` is the web client's page, so the proxy's route is missing. When a phone registers, mk-mail logs `apns device registered`.

**Replace the key:** place the new file under a new name, try it as in step 2, set `MK_MAIL_PUSH_APNS_KEY_SOURCE` and `MK_MAIL_PUSH_APNS_KEY_ID` together and deploy. Once a notification has arrived, revoke the old key at Apple and delete its file. Phones stay registered.

**Withdraw it, or undo:** empty all five variables and deploy. The routes answer 404 again and the rest works as before. Then delete the file, and revoke the key at Apple if it may have leaked. Do not delete the file first: mk-mail does not start while `MK_MAIL_PUSH_APNS_KEY_SOURCE` names a file that is gone.

### What does not work

- **Mail from other mail servers.** They deliver only to port 25 of the MX host, and another program holds port 25 on this address. `2525` serves only tests that are told to use it.
- **An MX record** for a tenant's domain pointing at this address, while another program holds port 25 here. Mail would go to that program.
- **Automatic setup.** The SRV records the mail domain page suggests once `MAILSERVER_CLIENT_HOST` is set name the standard ports (465 and 993). Do not publish them for a host that uses the other ports.
- **Sending** goes through the tenant's own sending (SES), as from the API: submission on 1587 or 1465 does not deliver directly to other servers.

## Build the mail server with an extension

ActiveSync needs none of this: it is in this repository and built in since #2873, off for every mailbox. This section is for an extension in a repository of its own.

An extension is compiled into `mk-mail` ([ARCHITECTURE.md](ARCHITECTURE.md), "How to add an extension"), so a deployment that wants one builds `mk-mail` from the extension's own repository (#1815). Two settings do it, and nothing else in the compose file changes: the same ports, volume, hardening and environment.

| Variable | Secret | Value |
|---|---|---|
| `MK_MAIL_BUILD_CONTEXT` | | the extension's repository with a branch or tag, `https://github.com/<owner>/<repository>.git#main`. Empty: the core, from `./mailserver` |
| `MK_MAIL_BUILD_TOKEN` | secret | only for a private repository: a token that can read the contents of that one repository. Empty: none |

- **What the repository must have:** a `Dockerfile` at its top with a stage named `runtime`, made like `mailserver/Dockerfile`. It gets the core as the build context `core`: `COPY --from=core . /core/`.
- **Which core is built in:** the `mailserver` folder of the commit being deployed, so `mk-mail` and the control plane are always from the same release, whatever tag the extension's `go.mod` names. Test the extension against a release before deploying it.
- **The token** is a build secret under the name `GIT_AUTH_TOKEN`, which BuildKit uses to fetch the repository. It is not a build argument and is not in the image or its history. When it expires, the next deploy fails while building and the running containers are not replaced by that build.
- **Docker Compose 2.17 or newer** on the host that builds.
- **A new commit in the extension's repository does not deploy by itself.** Deploy the application again.
- **Check:** ask a path the extension serves, on the JMAP listener's loopback port. An `mk-mail` without it answers 404 there.
- **Undo:** empty `MK_MAIL_BUILD_CONTEXT` and deploy. The store is the same for both.

## Serve the web client

The web client (the `sitepointsystems/mailkern-client` repository) is a set of static files. Mailkern serves them from the `webmail` service of `docker-compose.yml` (work item #688): nginx on plain HTTP port 8080, for the proxy that ends TLS for the mail host. The proxy sends the mail host's `/jmap/` and `/.well-known/jmap` to mk-mail, as in step 7 above, and **everything else of the mail host to `webmail`**. The client and JMAP then share one origin (`https://<mail host>`). That is what the browser sign-in (#687) needs: its cookie is `__Host-`, `SameSite=Strict`, and it is sent only to the origin that set it. There is no cross-origin traffic and no CORS.

Until a release of the client is built in, `webmail` serves a **placeholder page**. It signs a mailbox owner in with the mailbox's own password and shows that mailbox's JMAP session. It says "The route works" when the page and JMAP share one origin, and names the setting to fix when they do not.

### 1. The settings

`webmail` runs in every deployment, like mk-mail. Coolify starts every service, and serving a few static files costs nothing. Nothing reaches it until the proxy routes the mail host to it. Everything is set as the deployment's environment variables; the compose file itself is not edited.

| Variable | Value | What it does |
|---|---|---|
| `WEBMAIL_PUBLISH` | a host port, like `18080` | For a proxy on the host itself. It publishes port 8080 on `127.0.0.1` only, whatever is set, because it is plain HTTP. Unset: a random loopback port. A proxy on the container network (Coolify's) reaches `webmail:8080` there and needs none. |
| `WEBMAIL_RELEASE_URL` | an `https` address of a `webmail-<sha>.tgz` | It builds that release of the client into the image, in place of the placeholder. Empty: the placeholder. |
| `WEBMAIL_RELEASE_SHA256` | the tarball's SHA-256, 64 lowercase hex characters | Required with the URL. The build stops when the download does not match it. |

What the client needs from mk-mail, all from step 1 and step 7 above:
- `MK_MAIL_JMAP_ADDR=:8443`.
- **`MK_MAIL_JMAP_URL=https://<mail host>`**, exactly the origin the browser shows. The sign-in compares the request's `Origin` with it, and the session's URLs start with it. The placeholder warns when they differ.
- `MK_MAIL_CONTROL_PLANE_URL`. Without it, `/jmap/auth/` answers 404 and nobody can sign in.

### 2. Which files are served

The image is built with one of these, the first that is given:

1. **A release from a URL:** `WEBMAIL_RELEASE_URL` with `WEBMAIL_RELEASE_SHA256`, set before the build (in Coolify, then redeploy). The URL must be reachable without a login. A release of a private repository needs a token, and a token must never be a build argument, because it stays in the image's history. For a private repository, use the next route.
2. **A release file:** one `webmail-<sha>.tgz` in `webmail/release/` (git-ignored) of the checkout that is built, for a build on the host itself (`docker compose build webmail`). Coolify builds from a fresh clone, so this route is for a host-side build only.
3. **Neither:** the placeholder (`webmail/placeholder/`).

`docker exec <webmail container> cat /etc/nginx/webmail/bundle.txt` says which one the running image holds, with the tarball's SHA-256.

**The bundle the image accepts** (the hosting side of the client's `docs/SERVING.md`; the build refuses anything else):
- a gzipped tar with `index.html` at its top, or in its one top directory (Vite's `dist/`);
- only files and directories: no links, no device, no absolute path, no `..`;
- an `index.html` with no inline `<script>`: the content security policy below would block it;
- the build's hashed files under `assets/` (Vite's default). They are cached for a year, so a file's content must never change under the same name.

### 3. What the browser gets

| Path | Answer | Cache-Control |
|---|---|---|
| `/` and `/index.html` | the entry page | `no-cache`: asked again every time (cheap with the ETag), so a deploy takes effect at the next load |
| `/assets/<hashed name>` | the file | `public, max-age=31536000, immutable` |
| a missing `/assets/…` | 404 | `no-store`, so a deploy that is still rolling out leaves no 404 in a cache |
| other files at the top (icons, the manifest, a service worker) | the file | `no-cache` |
| any other path | the entry page (the client's own routes) | `no-cache` |
| `/jmap/`, `/.well-known/…`, `/dav/` | 404 | these belong to mk-mail. Reaching `webmail` with them means the proxy is wrong, and the 404 shows it |
| any method but GET and HEAD | 405 | |
| `/healthz` | `ok` | the container's health check |

Every page and file carries these headers (`webmail/security-headers.conf` explains each directive):
- `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self'; connect-src 'self'; media-src 'self' blob:; frame-src 'self' blob:; worker-src 'self'; manifest-src 'self'; form-action 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'`
  - No inline script and no eval.
  - JMAP only on this origin.
  - Message bodies go in a sandboxed `srcdoc` iframe, which inherits this policy. That is why inline styles are allowed: HTML mail is styled inline. It is also why `https:` images are allowed: the client blocks remote images until the reader allows them for a sender.
- `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer` (links in mail do not tell other sites which mail host was reading).
- `Cross-Origin-Opener-Policy: same-origin`, `Cross-Origin-Resource-Policy: same-origin`, a `Permissions-Policy` that turns off the camera, microphone, location and payment.
- `Strict-Transport-Security: max-age=31536000`.

The container runs as uid 101 with a read-only root, no capabilities and its scratch files on a tmpfs.

### 4. The proxy block

**nginx on the host**, as in step 7, with `WEBMAIL_PUBLISH=18080`. It is step 7's block with the last line changed: `/` goes to `webmail` in place of the 404.

```nginx
server {
    listen 80;
    server_name mail.example.com;
    location ^~ /.well-known/acme-challenge/ { root /www/wwwroot/mail.example.com; }
    location / { return 301 https://$host$request_uri; }
}

server {
    listen 443 ssl;
    http2 on;
    server_name mail.example.com;

    ssl_certificate     /etc/letsencrypt/live/mail.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/mail.example.com/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;

    client_max_body_size 30m;
    proxy_request_buffering off;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header Connection "";

    # JMAP and the browser sign-in (MK_MAIL_PUBLISH_JMAP)
    location = /.well-known/jmap { proxy_pass http://127.0.0.1:18443; }
    location /jmap/ {
        proxy_pass http://127.0.0.1:18443;
        proxy_buffering off;        # the event source streams
        proxy_read_timeout 1h;
    }

    # Push to the phone apps, on the JMAP listener
    location /push/apns/ { proxy_pass http://127.0.0.1:18443; }
    location /push/fcm/  { proxy_pass http://127.0.0.1:18443; }

    # CalDAV (MK_MAIL_PUBLISH_CALDAV) and CardDAV (MK_MAIL_PUBLISH_CARDDAV)
    location = /.well-known/caldav   { proxy_pass http://127.0.0.1:18444; }
    location /dav/                   { proxy_pass http://127.0.0.1:18444; }
    location = /.well-known/carddav  { proxy_pass http://127.0.0.1:18445; }
    location /dav/addressbooks/      { proxy_pass http://127.0.0.1:18445; }

    # Everything else of the mail host: the web client (WEBMAIL_PUBLISH)
    location / { proxy_pass http://127.0.0.1:18080; }
}
```

The security and cache headers come from `webmail`; the proxy adds none and must not strip them. Keep `/.well-known/acme-challenge/` on port 80 as it is: it never reaches `webmail`.

**With Coolify instead,** its proxy reaches the container network. Route the mail host's `/jmap`, `/push/apns`, `/push/fcm`, `/.well-known/jmap`, `/.well-known/caldav`, `/.well-known/carddav` and `/dav` to `mk-mail` (8443, 8444, 8445, as in step 7), and the rest of the host to `webmail` on 8080. This file sets no route itself (no `SERVICE_FQDN_*` marker), so nothing is exposed by a deploy alone. Path routes on one host name through Coolify's proxy are **not proven**. Test them with the check below before relying on them, and use nginx on the host if they fail.

### 5. Check it

- `php bin/webmail-check https://mail.example.com` checks, from outside:
  - the headers and cache rules above;
  - that a client route gets the entry page and a missing asset gets a 404;
  - that POST is refused;
  - that `/.well-known/jmap` and `/jmap/auth/session` are mk-mail's answers (401), not the client's.

  The exit code is 0 when every check passed. Add `--json` for a report.
- `php bin/webmail-check http://127.0.0.1:18080 --direct` checks the container alone. There the JMAP paths must be its 404.
- In a browser: open `https://mail.example.com`, sign in with a mailbox's own password, and see "The route works" and the mailbox's session. Sign out.

**Locally,** `compose.local.yml` has the same arrangement: `mail-host-live` is this block with the stack's names (`webmail/local-mail-host.conf`) and dev-cert's certificate, in front of `webmail-live` and `mk-mail-live`:

```
docker compose -p mailkern-demo -f compose.local.yml --profile mailserver up -d --build --wait mail-host-live
```

Then open `https://localhost:8443` (`MK_LIVE_HTTPS_PORT`) and sign in with a demo mailbox from `var/demo/mailboxes.txt`. `tests/Browser/webmail-proof.mjs` is the real-browser proof of this route (38 checks at 1280 and 390 wide). Its run of 2026-12-10 is in `docs/screenshots/2026-12-10-webmail-route/`.

### 6. Undo

Route the mail host's `/` back to a 404, as in step 7's block. `webmail` keeps running and is reached by nothing. JMAP, CalDAV, CardDAV and the account page at `/jmap/account` are not affected either way.

## Take over the standard ports from another mail server on the same host

For a host where another mail server (the "old server") holds 25, 465, 587 and 993 and Mailkern replaces it on the same address. Every step on a production host is the owner's yes, applied by the operator; this file applies nothing. The staging above ("Run the mail server where the standard ports are taken") is stage 1.

### Before any step: what Mailkern must offer that the old server does

Read the old server's settings first (accounts, aliases, lists, catch-alls, scripts, routing) and compare. As of this file (2026-12-22), Mailkern does **not** have:
- **Mailing lists:** one address that sends each mail on to several members. A mailbox forwards to one outside address at most (below).

If the old server uses this, that is built first.

Built since the first version of this list, so no longer in the way:
- **Forwarding to an outside address** (#1718): one address per mailbox or shared mailbox, in a domain the operators allow. It needs the PTR and the outgoing port 25; see "Forwarding to outside addresses" above.
- **A catch-all per mail domain** (#1704, #1705): set on the mail domain's page, or as `catch_all_mailbox_id` through the API and MCP. Mail to an address of the domain that is no mailbox and no alias goes to that mailbox, one copy per address it was sent to. A domain without one keeps answering `550 5.1.1`. What to know before turning one on:
  - The address and aliases of a deleted mailbox stay refused until the mailbox is erased.
  - When the catch-all mailbox is full, the sender gets `452 4.2.2` and tries again. Its mail follows the tenant's spam policy, so what reads the mailbox must read Junk too, and held mail is in the quarantine.
  - Catch-all mail never gets a vacation reply. Its `stored` event in the mail trace says `via: catch_all`.
  - Turning it off reaches mk-mail within seconds, through the change feed.
- **The original recipient on every delivered copy** (#1695): `X-Original-To` is the address the mail was sent to and `Delivered-To` the mailbox's own address, right after `Return-Path`. A program that files mail by address takes the first `X-Original-To`: the sender may have written one of its own further down.
- **STARTTLS on port 25 with any certificate** (#682): port 25 offers `STARTTLS` with the certificate files, the PEM variables or the ACME certificate alike (step 3 of the section above), as soon as one is loaded.
- **The IMAP import** (M8.5 slice I5, #899) copies mailboxes in from any server over IMAPS, read only at the source, and a second run brings only what is new (`mailserver/README.md`, "Importing from any other server over IMAP"). Use an app password made at the old server, never the account's own password.
- **The ban tool's log line** (#1689 S1): a failed login on submission, IMAP and POP3 writes one fixed line with the client address and never the user name or password. The jail is in "The ban tool (fail2ban)" below.

### The stages

1. **Beside the old server** on the temporary ports (the section above), with the tenant, domains, mailboxes, aliases, the tenant's SES connection (its sending domain with Easy DKIM verified; Mailkern adds no DKIM signature on the SES path) and a copy of every mailbox.
2. **Proven there:** inbound through the temporary port 25 (SPF, DKIM, DMARC in the trace, STARTTLS offered), IMAP with the certificate valid for the name clients already use, submission through SES with SES's aligned DKIM signature passing at an outside receiver and no `mailkern-*` signature in the original, sending as an alias, and the exposure checks (TLS before AUTH, no open relay, a forged From refused, failed-login limits, send caps, no VRFY or EXPN, the pause switch).
3. **One switch in a window:** a final copy, then stop the old server (stop, never delete), then mk-mail on the standard ports, then the checks of step 2 again on the standard ports.
   - **If the MX host name already points at this address, the MX does not change**, and neither does its rollback.
   - Clients keep their settings when Mailkern's certificate names the host they already use.
4. **Rollback for at least 30 days:**
   - put mk-mail back on the temporary ports, then start the old server;
   - copy any mail that arrived in Mailkern meanwhile back into the old server.

   The old server's volumes and its compose stay untouched until the owner says otherwise.

## Production on one shared host (go-live, #1689)

The production host runs Mailkern beside other Coolify applications on one IPv4 address. Mailkern takes the standard mail ports over from the old server there ("option C" of the firewall and exposure design: no second address). This section is what the operator sets up for that. Every step on the production host is the owner's yes and is applied by the operator; this file applies nothing. `<HOST_IPV4>` stands for the host's public address and `mail.example.com`, `mail.example.net` for the mail host names; the real ones are in the go-live plan in the vault, not here.

### The production variables

Names only. Values live in Coolify's variables for the production application and nowhere else: never in the repository, a note, a ticket or a chat. **Secret** marks a value that is kept as a secret in Coolify (a "locked" variable) and never shown in a log, a screenshot or a pull request.

The control plane (web, worker, scheduler):

| Variable | Secret | Set for go-live |
|---|---|---|
| `APP_KEY` | secret | required, already set |
| `DB_PASSWORD`, `DB_ROOT_PASSWORD` | secret | required, already set |
| `REDIS_PASSWORD` | secret | required, already set |
| `DB_NAME`, `DB_USER` | | default `mailkern` |
| `LOG_LEVEL`, `WORKER_LEASE_SECONDS`, `JOBS_RETENTION_DAYS` | | defaults |
| `PUBLIC_URL`, `MAILSERVER_OAUTH_BASE_URL` | | as today |
| `DOMAIN_CONNECT_PRIVATE_KEY` | secret | as today |
| `DOMAIN_CONNECT_KEY_ID` | | as today |
| `MAILSERVER_MX_HOST`, `MAILSERVER_CLIENT_HOST` | | the MX host and the host mail apps use |
| `MAILSERVER_CLIENT_IMAPS_PORT`, `MAILSERVER_CLIENT_SUBMISSIONS_PORT`, `MAILSERVER_CLIENT_SUBMISSION_PORT`, `MAILSERVER_CLIENT_POP3S_PORT` | | empty on the standard ports; the temporary ports while mk-mail runs on them |
| `MAILSERVER_SERVICE_TOKEN` | secret | required, shared with mk-mail |
| `MAILSERVER_URL` | | `http://mk-mail:8025` |

The mail server (`mk-mail`):

| Variable | Secret | Set for go-live |
|---|---|---|
| `MK_MAIL_CONTROL_PLANE_URL` | | `http://web:8081` |
| `MK_MAIL_SMTP_ADDR`, `MK_MAIL_SUBMISSION_ADDR`, `MK_MAIL_SUBMISSIONS_ADDR`, `MK_MAIL_IMAPS_ADDR` | | `:25`, `:587`, `:465`, `:993` |
| `MK_MAIL_POP3S_ADDR`, `MK_MAIL_POP3_ADDR` | | empty (POP3 off) unless the owner turns it on |
| `MK_MAIL_PUBLISH_SMTP`, `MK_MAIL_PUBLISH_SUBMISSION`, `MK_MAIL_PUBLISH_SUBMISSIONS`, `MK_MAIL_PUBLISH_IMAPS` | | the temporary ports first (stage 1 and 2), then `25`, `587`, `465`, `993` at the switch |
| `MK_MAIL_PUBLISH_POP3S`, `MK_MAIL_PUBLISH_POP3` | | empty |
| `MK_MAIL_TLS_CERT_PEM` | | the certificate chain (public, but set together with the key) |
| `MK_MAIL_TLS_KEY_PEM` | secret | its private key |
| `MK_MAIL_TLS_CERT_FILE`, `MK_MAIL_TLS_KEY_FILE` | | empty (they would win over the PEM variables) |
| `MK_MAIL_ACME_DIRECTORY_URL`, `MK_MAIL_ACME_NAMES`, `MK_MAIL_ACME_AGREE_TERMS`, `MK_MAIL_ACME_CONTACT` | | empty: the certificate comes from the renewal job below, not from mk-mail's own ACME client |
| `MK_MAIL_SCAN_ADDR` | | `tcp://clamav:3310` (see "Health and alarms") |
| `MK_MAIL_SCAN_TIMEOUT`, `MK_MAIL_SCAN_MAX_BYTES`, `MK_MAIL_SCAN_CONCURRENCY` | | defaults |
| `MK_MAIL_JMAP_ADDR`, `MK_MAIL_JMAP_URL`, `MK_MAIL_CALDAV_ADDR`, `MK_MAIL_CARDDAV_ADDR`, `MK_MAIL_PUBLISH_JMAP`, `MK_MAIL_PUBLISH_CALDAV`, `MK_MAIL_PUBLISH_CARDDAV` | | empty at go-live: no proxy route on the mail host yet (decision D-6) |
| `MK_MAIL_M365_CLIENT_ID`, `MK_MAIL_M365_TENANT` | | as today (the Microsoft 365 import) |
| `MK_MAIL_LINKED_MAX_SYNCED` | | empty: 500 linked accounts synced at once (raise it when the platform page "Linked accounts" shows accounts waiting; restart mk-mail) |

The web client: `WEBMAIL_PUBLISH`, `WEBMAIL_RELEASE_URL`, `WEBMAIL_RELEASE_SHA256`, empty at go-live.

The renewal job's own secret, the DNS token, is **not** a Coolify variable: see "The certificate and its renewal". A tenant's SES key is not a variable either: it is a tenant secret, entered in the admin UI.

### The firewall limits (DOCKER-USER, option C)

Docker publishes container ports past ufw, so the limits go in the `DOCKER-USER` chain. Packets reach it after Docker's address translation, so the rules match the address and port the client asked for with `--ctorigdst` and `--ctorigdstport`. They match only `<HOST_IPV4>` on Mailkern's ports and end in `RETURN`, so Coolify's proxy (80, 443) and every other container pass as before.

- **Submission, 587 and 465:** at most 20 new connections a minute per address, burst 40, and at most 10 open at once.
- **Port 25:** at most 20 open connections per address, and no rate drop: other mail servers send in bursts, and a dropped SYN there costs a delay, not a refusal.
- **993** has no connection limit; its abuse is password guessing, which the ban tool below handles.

Kept in `/etc/ufw/after.rules`, so it survives a ufw reload, a Docker restart and a reboot. Append this block to the end of the file, with the real address in place of `<HOST_IPV4>`. This is the block for the standard ports:

```
# BEGIN nexus: Mailkern limits (25, 587, 465 on HOST_IPV4, option C)
*filter
:DOCKER-USER - [0:0]
-A DOCKER-USER -p tcp -m conntrack --ctstate NEW --ctorigdst <HOST_IPV4> --ctorigdstport 587 -m hashlimit --hashlimit-name mk587 --hashlimit-mode srcip --hashlimit-above 20/minute --hashlimit-burst 40 -j DROP
-A DOCKER-USER -p tcp -m conntrack --ctstate NEW --ctorigdst <HOST_IPV4> --ctorigdstport 465 -m hashlimit --hashlimit-name mk465 --hashlimit-mode srcip --hashlimit-above 20/minute --hashlimit-burst 40 -j DROP
-A DOCKER-USER -p tcp -m conntrack --ctorigdst <HOST_IPV4> --ctorigdstport 587 -m connlimit --connlimit-above 10 --connlimit-mask 32 -j REJECT --reject-with tcp-reset
-A DOCKER-USER -p tcp -m conntrack --ctorigdst <HOST_IPV4> --ctorigdstport 465 -m connlimit --connlimit-above 10 --connlimit-mask 32 -j REJECT --reject-with tcp-reset
-A DOCKER-USER -p tcp -m conntrack --ctorigdst <HOST_IPV4> --ctorigdstport 25 -m connlimit --connlimit-above 20 --connlimit-mask 32 -j REJECT --reject-with tcp-reset
-A DOCKER-USER -j RETURN
COMMIT
# END nexus
```

**While mk-mail runs on the temporary ports** (stage 1 and 2 of "Take over the standard ports", the old server still on the standard ones), the same block goes in first with the host side of the temporary ports in `--ctorigdstport`: the value of `MK_MAIL_PUBLISH_SUBMISSION` for 587, `MK_MAIL_PUBLISH_SUBMISSIONS` for 465 and `MK_MAIL_PUBLISH_SMTP` for 25. At the switch the three port numbers change to 587, 465 and 25, in the same window as the publish variables. The old server on the standard ports is not limited by it before the switch.

Apply and check:

```
sudo iptables-restore --test --noflush < /etc/ufw/after.rules
sudo ufw reload
sudo iptables -S DOCKER-USER
sudo iptables -L DOCKER-USER -v -n
```

The first line must print nothing. Before and after each change: the port table from outside the private network (22, 80, 443, 8080, 25, 465, 587, 993 and the temporary ports, and every other port the host's security audit lists), an application behind Coolify's proxy answering 200, and the running containers compared with the list before. The counters of the last command show the rules at work.

- `ufw reload` declares `DOCKER-USER` again and so empties it before the block is applied. That also removes the ban tool's jump: run `sudo fail2ban-client reload --restart mailkern` after every `ufw reload`.
- The block is IPv4 only. When mk-mail's ports are published on an IPv6 address too, the same block goes in `/etc/ufw/after6.rules` with that address.
- **Undo:** delete the lines from `# BEGIN nexus: Mailkern limits` to `# END nexus` from `/etc/ufw/after.rules`, then `sudo ufw reload` and the fail2ban line above.

### The ban tool (fail2ban)

mk-mail writes one JSON line on its standard error per failed login, in this fixed shape (since #1689 S1), and never the user name or the password:

```
{"time":"…","level":"INFO","msg":"smtp login failed","trace_id":"tr_…","remote_ip":"192.0.2.7","attempt":1,"mechanism":"PLAIN"}
{"time":"…","level":"INFO","msg":"imap login failed","trace_id":"tr_…","remote_ip":"192.0.2.7","attempt":1,"client_name":"Example Mail","client_version":"4.2"}
{"time":"…","level":"INFO","msg":"pop3 login failed","trace_id":"tr_…","remote_ip":"192.0.2.7","attempt":1}
```

`smtp` is submission on 587 and 465 (port 25 takes no login). `msg`, `trace_id` and `remote_ip` always come in this order, which the tests of `internal/smtpd`, `internal/imapd` and `internal/pop3d` hold. `jmap login failed` and `dav login failed` are not matched: those go through the proxy on 443, where `remote_ip` is the proxy's.

`client_name` and `client_version`, also on the `imap login` line of a login that works, say which mail program it is: the `name` and `version` it gave with the IMAP command `ID`, printable ASCII without quotes and backslashes, at most 40 characters each. Nothing else of `ID` is logged. Both are empty when the program sends no `ID`, or sends it only after the login. They are what the program claims, not a proof: never ban or allow by them.

The jail reads Docker's log files of the containers, where each line is wrapped once more as JSON (its quotes then come as `\"`); the filter matches both forms.

`/etc/fail2ban/filter.d/mailkern.conf`:

```ini
[Definition]
# mk-mail's failed-login line (#1689 S1), raw or inside Docker's json-file log, where quotes come as \".
failregex = "msg\\?":\\?"(?:smtp|imap|pop3) login failed\\?",\\?"trace_id\\?":\\?"[^"\\]*\\?",\\?"remote_ip\\?":\\?"<HOST>\\?"
ignoreregex =
```

`/etc/fail2ban/jail.d/mailkern.local`:

```ini
[mailkern]
enabled   = true
filter    = mailkern
backend   = auto
logpath   = /var/lib/docker/containers/*/*-json.log
maxretry  = 3
findtime  = 10m
bantime   = 1h
# Container traffic never passes INPUT: ban in DOCKER-USER, before Docker's own rules.
banaction = iptables-multiport
chain     = DOCKER-USER
# The container ports: after Docker's translation these are 25, 465, 587, 993, 995 and 110, also while
# mk-mail is published on the temporary ports. 80 and 443 are not banned.
port      = 25,465,587,993,995,110
protocol  = tcp
```

- **logpath** is a pattern: fail2ban resolves it when the jail starts, and Coolify makes a new container (a new directory) at every deploy of mk-mail. After every mk-mail deploy, run `sudo fail2ban-client reload --restart mailkern`. The pattern also reads the other containers' logs; only mk-mail writes this line. Docker's json-file logging driver is the default on the host; with another driver the path differs.
- **Check the filter** before turning the jail on: `sudo fail2ban-regex /var/lib/docker/containers/<mk-mail container id>/<id>-json.log /etc/fail2ban/filter.d/mailkern.conf` counts the lines it matches.
- **Proof:** three failed logins from a test address are banned (`sudo fail2ban-client status mailkern` lists it, `sudo iptables -S DOCKER-USER` shows the `f2b-mailkern` jump), the same address still reaches 443, and `sudo fail2ban-client set mailkern unbanip <address>` lets it in again.
- **Undo:** `enabled = false` in the jail file and `sudo fail2ban-client reload`; fail2ban removes its rules.

### The certificate and its renewal

The default route (decision D-9 of the go-live plan): one Let's Encrypt certificate for both mail host names (`mail.example.com` and `mail.example.net` here), issued by **DNS-01** and renewed **every 60 days** by a scheduled job on the production host. It goes into mk-mail as `MK_MAIL_TLS_CERT_PEM` and `MK_MAIL_TLS_KEY_PEM` (step 3 of "Run the mail server where the standard ports are taken").

- **Why DNS-01:** it needs no route on port 80. HTTP-01 through Coolify's proxy is not proven (its Traefik answers `/.well-known/acme-challenge/` itself), so it is only the second choice. mk-mail's own ACME client (`MK_MAIL_ACME_*`) uses HTTP-01 and stays off in production.
- **The DNS token:** a Cloudflare API token limited to Zone.DNS edit on the zones of the two names and nothing else. It is stored only in the renewal job's credentials file on the production host (readable by root alone), never in Coolify, the repository or a note. Making it is the owner's step.
- **The job:** an ACME client with a Cloudflare DNS plugin (for example certbot's `dns-cloudflare` or lego), run by a timer every 60 days: a Let's Encrypt certificate lives 90 days, so 60 leaves 30 days to notice a failed run. It writes the full chain and the key, sets them as the two variables of the production application, and redeploys mk-mail only. mk-mail reads the certificate when it starts, so a renewal is a restart of about a second for each port.
- **The first run is proved before go-live** with Let's Encrypt's staging directory (a short-lived test certificate that no client trusts) on the temporary ports, then repeated once with the real directory.
- **Check:** `openssl s_client -connect <host>:25 -starttls smtp -servername mail.example.com`, and the same on 465, 587 (`-starttls smtp`) and 993, show both names in the certificate, its new end date, and TLS 1.2 or newer. mk-mail's start line says `"tls_source":"environment"`.
- **The alarm:** mk-mail's `/healthz` `certificates` alarm (14 days before expiry) belongs to its own ACME client and does **not** watch a certificate given as variables or files. Until it does, the host's monitoring checks the end date from outside (the `openssl` line above, `-enddate`) and alarms 14 days before it.
- **Undo:** set the variables back to the previous certificate (the job keeps the last one) and redeploy mk-mail.

## The admin UI: where things are (work items #719, #742 and #740)

- **"/" leads to a dashboard.** An operator lands on the platform dashboard (`/dashboard`). A member lands on the dashboard of their first tenant (`/tenants/<id>`). A person with no tenant lands on their profile. A click on a tenant's name anywhere (the Tenants list, Child tenants, the tenant switcher, the header) opens that tenant's dashboard.
- **The left menu is the primary menu of where you are, and only that.** On a platform page (Dashboard, Tenants, Users, Usage, Audit log, Feedback events, and for an operator also Your profile and Sessions) an operator sees the platform menu. On a tenant page (any page of one tenant) everyone sees that tenant's sections under its name, Dashboard first, and the "Sent today" box at the bottom. Someone who is not an operator never sees the platform menu; on their profile and sessions pages the left menu holds the sections of the tenant they last worked in (or their first), and with no tenant at all just Your profile and Sessions. On a phone the left menu is the sheet the Menu button opens; Escape, the × button and the backdrop close it.
- **The tenant switcher is in the header**, on the open tenant's name ("Choose a tenant" when none is open). For an operator its panel has the search "Find a tenant" (Enter opens the Tenants list filtered by name or id; typing narrows the recent list at once), the five tenants they opened last, and All tenants. For a member of more than one tenant it lists their tenants; a member of one tenant sees just its name, which opens its dashboard. The open tenant is marked. A child tenant reached through its parent stays under the parent's entry, and a child's own people see nothing of the parent. The panel opens and closes like the account menu: Escape closes it and gives the focus back, arrow keys move between the entries, the search has the focus as it opens.
- **The tenant dashboard (work item #738)** is what `/tenants/<id>` shows. It holds: messages sent today against the daily limit; the last 14 days as bars (messages SES accepted, per UTC day); the shares of those 14 days' messages that were delivered, bounced or drew a complaint, and the share of today's messages held by the limit. Health lists the SES connections, sending domains and mail domains, worst first, with what each state means. "Check now" opens the same dialog as on the section's own page, and the result shows on that page. Mailboxes shows how many there are, which are paused and which are paused for sending. Quarantine shows the messages waiting, counted up to 100. Last come the ten newest mail traces and audit entries. A tenant that does not yet have a mail domain, a mailbox and an API key also gets a Get started checklist. Everything is read through the API as the signed-in person. A part their role cannot read is left out: a viewer sees no quarantine or traces (those are for owners) and no "Check now". Each tile links to its section. Quota use per mailbox is not on the dashboard yet: the control plane does not get it from the mail server. Nothing new is stored and no migration was needed.
- **The platform dashboard (work item #739)** is what `/dashboard` shows an operator. "Worth a look" comes first and lists the open items, worst first: feedback events that are not arriving, feedback events that failed or matched no message (counted up to 100), tenants with a failing domain or connection, mail held by a tenant's daily limit, and open notices per tenant. When nothing waits, it says so. Then come: the tenants by status (active, suspended, deleted, each linked to its list); the messages SES accepted today and over the last 14 days for every tenant, as bars, with the shares delivered, bounced and complained; the active tenants that have used 80 % or more of their daily limit today, or have mail held by it; the tenants with a sending domain, mail domain or SES connection in a failing state (failing DNS, invalid key, degraded); and the time since the last feedback event arrived. That last tile turns amber when mail went out today and the last event is more than 6 hours old, and red when mail went out in the last two days and none came for over 24 hours (or none ever came), so a silent feedback pipeline shows here. Everything is read through the API as the operator. The limit, health and notice checks go tenant by tenant over the first 200 live tenants, and the page says so when there are more. Nothing new is stored and no migration was needed. Since #961 the result of those checks is kept in Redis for a minute, per operator and per tenant list (a tenant created, changed or deleted starts a new check at once), and the page then says how old it is ("as of 40 seconds ago"); the rest of the page is read at every load. With 200 tenants a reload within the minute took 27 ms instead of 1.1 to 1.3 s in the test container. Redis being away only makes the page slower.
- **The account menu** under the name in the upper right holds everything about the signed-in person: Your profile, Sessions, the theme (light, dark, same as the system) and Sign out. While an operator works inside a tenant it also holds the platform menu, as a section headed "Platform" above Your profile; on platform pages that section is not repeated (it is the left menu there). While an operator views as a user, the menu has "Return to my account" in place of Sign out, no theme (that is the user's to change) and no platform section (the viewed user is not an operator).
- **The look (work item #740).** Pages are cards on a quiet background with one spacing rhythm and a type scale (page title, section title, 14 px body text). The palette keeps the brand blue and the dark theme; every text colour stays above 4.5:1 on every surface in both themes, and `tests/Architecture/ThemeTest.php` fails the build when a colour change breaks that. Table rows have more room and a hover. States show as a badge with a small dot in its colour and always a word beside it. An empty list says what will show there and offers the next step: create the first one, clear the search, or open the section that feeds it. Menus, dialogs and toasts move in briefly; with "reduce motion" set in the system nothing moves. The stylesheet is still Tailwind, built from `resources/css/app.css` with the image; there is no new front-end dependency.
- **The sidebar folds away on a wide screen.** The button left of the tenant's name in the header hides it and shows it again; its name ("Hide the menu", "Show the menu") and `aria-expanded` follow. The choice is kept in the browser in a cookie, `mk_nav=collapsed`, for a year. The server reads it to draw the next page folded from the start. The cookie is a display preference only: it holds nothing about the person, and clearing it brings the sidebar back. On a phone the button is not shown and the sidebar stays the sheet the Menu button opens. While it is folded the tenant's name and the account menu stay in the header.
- **Recently opened tenants** are kept in Redis per person (`mk:recent-tenants:<user id>`: the public id and name of the last five, for 30 days): an operator's fill the switcher; a member's say which tenant's sections their account pages show (only tenants they still belong to count). Nothing is recorded during a view-as. Nothing else is stored for the shell, and losing Redis only empties the list. A deleted tenant leaves the list when it is opened again.
- **Profile pictures (work item #737).** A person uploads one on their profile page: PNG, JPEG or WebP up to 2 MB, with the type read from the bytes. Mailkern keeps only its own 256 by 256 WebP of the centre square, re-encoded by PHP's gd with no metadata (about 10 to 30 KB). It is stored in the database (`user_avatars`, one row per person), so it is in the database backup and needs no volume. It is served at `/profile/picture/<version>`, only to the signed-in person, cached privately for a year. The version is random per upload, so a new picture is a new URL. Without a picture the header, the menu and the profile show the person's initials on a disc whose colour is fixed by their id. It is all made on the server, with no third-party service. The picture is deleted when the person is permanently deleted. A tenant erase deletes the pictures of the people it leaves without any tenant (not operators, not people who still belong to another tenant). An operator viewing as a user sees the user's picture and cannot change it.
- **Migration `0036_user_avatars`** adds that one table and changes nothing else. It applies at the next start of the image, like every migration. To undo it, go back to an image from before #737 and run `database/rollbacks/0036_user_avatars.sql` with the mariadb client. That drops the table and the migration's record, and everyone's pictures are lost. A release that carries it is the owner's to approve.
- **Mailbox sign-in in a browser (work item #687).** A mailbox owner signs in at `https://<mail host>/jmap/account` with the mailbox's address and its own password (an app password does not sign in there). They change the password and manage app passwords there, and the web client signs in the same way. Sessions are kept in the database (`mailbox_web_sessions`, only a SHA-256 of each token). A session ends after 12 hours unused, after 14 days at most, at sign-out, or when the password changes. A password set by a tenant member or an operator ends all of the mailbox's browser sessions at once. Sign-ins, the owner's password changes and app passwords made or revoked are in the tenant's audit trail under the mailbox's address. Details and the security review: `docs/MAILSERVER.md`, M4, "browser sign-in".
- **Migration `0037_mailbox_web_sessions`** adds that one table and changes nothing else. To undo it, go back to an image from before #687 and run `database/rollbacks/0037_mailbox_web_sessions.sql` with the mariadb client. Every browser session ends. A release that carries it is the owner's to approve.
- **The audit log (work item #709).** Operators open the platform's log under *Audit log* (`/audit`). A tenant's own log is its *Audit log* tab (`/tenants/<id>/audit`), for operators and for members whose role includes `audit:read`. Someone else who opens `/audit` gets the 403 page. The filters are: Who (part of a name, an address, an API key's name or `system`); Action (one action such as `api_key.created`, or a kind of record such as `api_key` for all of its actions); Tenant (platform log only, by name); and From and Until, in UTC. The search matches a record id or its start, an action, the kind of record and who. Each row shows the tenant and the record by name, with the id under it, and opens the full entry: who, from which IP address, what, the record, the tenant and every detail the event recorded. Back returns to the same filters. Nothing on these pages changes the log. No migration was needed.
- **A tenant's erasure in the audit log (work item #709).** Erasing a tenant erases its own audit trail. The platform's log keeps `platform.tenant_created` (written when the tenant is made) and `tenant.erased` for good: the tenant's id and name at the time, who and when, and no other personal data. The hourly retention purge never deletes these two records. Tenants made before #709 have only the erasure record, which also says when the tenant was made. The privacy side is in the README, "Retention".
