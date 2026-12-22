// Command mk-admin is the mail server's administration tool (docs/MAILSERVER.md, section 1). It is not a
// server. Its store commands so far are backup, restore and verify-backup (M1.22), and search-check and
// search-rebuild for the word index; check, inspect and reindex
// come later:
//
//	mk-admin version                print the version
//	mk-admin parse FILE             parse a message file and print its description as JSON
//	mk-admin hash-password          read a password on standard input, print its hash for the mailbox file
//	mk-admin new-id                 print a new random store id for a tenant or mailbox in the mailbox file
//	mk-admin vapid-keys             print a new VAPID key pair for web push (MK_MAIL_PUSH_VAPID_PRIVATE_KEY)
//	mk-admin check-mailboxes FILE   check a mailbox file as mk-mail will load it
//	mk-admin backup [-store DIR] [-out DIR] [-keep N] [-tenant ID]
//	                                a gzipped tar per tenant in DIR (default STORE/backups), the newest N kept
//	mk-admin restore [-store DIR] FILE
//	                                restore a tenant from a backup into a store without it, and check it
//	mk-admin verify-backup [-tmp DIR] [-key-file FILE] [-store DIR] FILE
//	                                restore a backup into a scratch store, check it and remove it; with
//	                                -store the result is recorded there (#1719)
//	mk-admin backup-set [-days N] [-key-file FILE] DIR | -target-file FILE
//	                                a backup set on a target, the sets of N days kept (#1146)
//	mk-admin backup-sets DIR | -target-file FILE
//	                                list the sets on a target
//	mk-admin backup-target-check DIR | -target-file FILE
//	                                write, list, read back and remove a file on a target
//	mk-admin backup-key             print a new backup key
//	mk-admin search-check [-store DIR] [-tenant ID [-mailbox ID]]
//	                                check the word index of each mailbox (or one) against its messages
//	mk-admin search-rebuild [-store DIR] [-tenant ID [-mailbox ID]]
//	                                make it anew from the messages
//	mk-admin outbound-damaged [-dir DIR]
//	                                list the outbound spool's damaged entries (#1553)
//	mk-admin dev-cert [-dir DIR] [-days N] [-force]
//	                                make a self-signed certificate for localhost and 127.0.0.1 (the local demo)
//	mk-admin help                  print this list
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/directory"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/passhash"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/webpush"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/version"
)

const usage = `mk-admin: the mail server's administration tool

  mk-admin version                print the version
  mk-admin parse FILE             parse a message file and print its description as JSON
  mk-admin hash-password          read a password on standard input, print its hash for the mailbox file
  mk-admin new-id                 print a new random store id for a tenant or mailbox in the mailbox file
  mk-admin vapid-keys             print a new VAPID key pair for web push: the private key is the
                                  secret MK_MAIL_PUSH_VAPID_PRIVATE_KEY, the public key is shown to
                                  browsers by mk-mail itself
  mk-admin check-mailboxes FILE   check a mailbox file as mk-mail will load it
  mk-admin backup [-store DIR] [-out DIR] [-keep N] [-tenant ID] [-calendars DIR] [-contacts DIR]
                                  write a gzipped tar of each tenant (or one) to DIR (default
                                  STORE/backups; STORE default /var/lib/mailkern-mail) and keep the
                                  newest N (default 2) per tenant; safe while mk-mail runs. Each holds
                                  the tenant's mail, calendars and contacts (default STORE/calendars
                                  and STORE/contacts; off for none). A run over every tenant is
                                  recorded in STORE/backups/status.json, which mk-mail reports on
                                  /healthz; a run for one tenant is not
  mk-admin restore [-store DIR] [-calendars DIR] [-contacts DIR] [-key-file FILE] [-erased FILE] FILE
                                  restore a tenant from a backup file into a store that does not hold
                                  it, check every mailbox, folder, calendar and address book, and
                                  print the report as JSON; an encrypted file needs its key's file.
                                  An erased tenant or mailbox is never restored (skipped_erased): by
                                  the store's tombstones, or the -erased list of bin/mailkern
                                  mail:erased-store-ids when the tombstones are lost too
  mk-admin verify-backup [-tmp DIR] [-key-file FILE] [-store DIR] FILE
                                  the same into a scratch store in DIR, which is removed afterwards;
                                  with -store the result is recorded in that store's
                                  backups/status.json, which mk-mail reports on /healthz
  mk-admin backup-set [-days N] [-key-file FILE] [-store DIR] [-calendars DIR] [-contacts DIR]
                      DIR | -target-file FILE
                                  write a backup set (every tenant's file and set.json) to a target: the
                                  local directory DIR, or the target FILE describes as JSON (a Storage
                                  Box over WebDAV, S3-compatible storage, a local path; mode 600, it
                                  holds the password or secret key). Encrypted with the key in -key-file
                                  when one is given. Then remove the sets older than N days (default
                                  14), keeping at least 3
  mk-admin backup-sets DIR | -target-file FILE
                                  list the sets on the target, newest first
  mk-admin backup-target-check DIR | -target-file FILE
                                  write, list, read back and remove a small file on the target, and say
                                  which step failed and why
  mk-admin backup-key             print a new backup key; keep it outside the backups
  mk-admin search-check [-store DIR] [-tenant ID [-mailbox ID]]
                                  read the word index of each mailbox (or one) whole, compare it with
                                  the messages and print a line for each; changes nothing, and is safe
                                  while mk-mail runs
  mk-admin search-rebuild [-store DIR] [-tenant ID [-mailbox ID]]
                                  make the word index anew from the messages, then check it
  mk-admin outbound-damaged [-dir DIR]
                                  list the entries mk-mail moved to the outbound spool's damaged/ (DIR
                                  default /var/lib/mailkern-mail/spool/outbound): never sent and never
                                  deleted by mk-mail; changes nothing
  mk-admin dev-cert [-dir DIR] [-days N] [-force]
                                  make a self-signed certificate for localhost and 127.0.0.1 (the local
                                  demo only) in DIR (default var/dev-tls); a valid one is kept
  mk-admin help                  print this list
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "parse":
		return parse(args[1:], stdout, stderr)
	case "check-mailboxes":
		return checkMailboxes(args[1:], stdout, stderr)
	case "backup":
		return backup(args[1:], stdout, stderr, time.Now())
	case "restore":
		return restore(args[1:], stdout, stderr)
	case "verify-backup":
		return verifyBackup(args[1:], stdout, stderr)
	case "backup-set":
		return backupSet(args[1:], stdout, stderr, time.Now)
	case "backup-sets":
		return backupSets(args[1:], stdout, stderr)
	case "backup-target-check":
		return backupTargetCheck(args[1:], stdout, stderr)
	case "search-check":
		return searchIndexes(args[1:], stdout, stderr, false)
	case "search-rebuild":
		return searchIndexes(args[1:], stdout, stderr, true)
	case "outbound-damaged":
		return outboundDamaged(args[1:], stdout, stderr)
	case "dev-cert":
		return devCert(args[1:], stdout, stderr, time.Now())
	}
	if len(args) > 1 {
		fmt.Fprintf(stderr, "mk-admin %s: unexpected argument %q\n", args[0], args[1])
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, "mk-admin", version.String())
		return 0
	case "hash-password":
		return hashPassword(stdin, stdout, stderr)
	case "new-id":
		fmt.Fprintln(stdout, newID())
		return 0
	case "backup-key":
		return backupKey(stdout)
	case "vapid-keys":
		priv, pub, err := webpush.GenerateKey()
		if err != nil {
			fmt.Fprintf(stderr, "mk-admin vapid-keys: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "MK_MAIL_PUSH_VAPID_PRIVATE_KEY=%s\n# public key (applicationServerKey): %s\n", priv, pub)
		return 0
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "mk-admin: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

// parse runs the strict parse of mimeparse on a message file, with the default limits, so a person
// can see what the pipeline will see. The description holds header values (subject, addresses) of the
// message: it goes to standard output for the person who asked, never to a log.
func parse(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprint(stderr, "mk-admin parse: give one message file\n\n"+usage)
		return 2
	}
	m, err := mimeparse.ParseFile(args[0], mimeparse.DefaultLimits())
	var refusal *mimeparse.Refusal
	switch {
	case errors.As(err, &refusal):
		fmt.Fprintf(stderr, "mk-admin parse: refused: %s in part %d at byte %d (the SMTP answer will be %d %s once the pipeline parses, M1.9)\n",
			refusal.Name, refusal.Part, refusal.Offset, mimeparse.RefusalCode, mimeparse.RefusalStatus)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "mk-admin parse: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		fmt.Fprintf(stderr, "mk-admin parse: %v\n", err)
		return 1
	}
	return 0
}

// hashPassword reads one line from standard input, never from the command line (which other users and the
// shell history can see), and prints its hash. The password itself is never printed.
func hashPassword(stdin io.Reader, stdout, stderr io.Writer) int {
	line, err := bufio.NewReaderSize(io.LimitReader(stdin, passhash.MaxPassword+2), passhash.MaxPassword+2).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintf(stderr, "mk-admin hash-password: %v\n", err)
		return 1
	}
	if !strings.HasSuffix(line, "\n") && len(line) > passhash.MaxPassword {
		fmt.Fprintln(stderr, "mk-admin hash-password: the password is longer than 1024 bytes")
		return 1
	}
	pw := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	h, err := passhash.Default.Hash(pw)
	if err != nil {
		fmt.Fprintln(stderr, "mk-admin hash-password: give a password of 1 to 1024 bytes on standard input")
		return 1
	}
	fmt.Fprintln(stdout, h)
	return 0
}

// newID returns a random UUID (version 4) in lower case, the form of a store id.
func newID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func checkMailboxes(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprint(stderr, "mk-admin check-mailboxes: give one mailbox file\n\n"+usage)
		return 2
	}
	d, err := directory.Load(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin check-mailboxes: %v\n", err)
		return 1
	}
	domains := d.Domains()
	slices.Sort(domains)
	fmt.Fprintf(stdout, "ok: %d mailboxes in %d domains: %s\n", d.Len(), len(domains), strings.Join(domains, ", "))
	return 0
}
