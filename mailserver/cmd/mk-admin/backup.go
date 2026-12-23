package main

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	bk "github.com/sitepointsystems/mailkern-server/mailserver/internal/backup"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/backupstatus"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// davFlags are -calendars and -contacts: the calendar and contact storages' roots, by default STORE/calendars and
// STORE/contacts as mk-mail keeps them (MK_MAIL_CALDAV_DIR and MK_MAIL_CARDDAV_DIR change that), "off" for none.
type davFlags struct {
	cal, card *string
}

func addDAVFlags(fs *flag.FlagSet) davFlags {
	return davFlags{
		cal:  fs.String("calendars", "", "the calendars' root (default STORE/calendars; off for none)"),
		card: fs.String("contacts", "", "the contacts' root (default STORE/contacts; off for none)"),
	}
}

// roots resolves the flags against the store's root.
func (d davFlags) roots(root string) (cal, card string, err error) {
	resolve := func(v, def string) (string, error) {
		switch v {
		case "off":
			return "", nil
		case "":
			return filepath.Join(root, def), nil
		}
		return absClean(v)
	}
	if cal, err = resolve(*d.cal, store.BackupCalendars); err != nil {
		return "", "", err
	}
	if card, err = resolve(*d.card, store.BackupContacts); err != nil {
		return "", "", err
	}
	if cal != "" && cal == card {
		return "", "", errors.New("-calendars and -contacts are the same directory")
	}
	return cal, card, nil
}

// readKeyFile reads a backup key from a file; "" is no key. The key is never taken from the command line, where
// other users and the shell's history see it.
func readKeyFile(p string) (*bk.Key, error) {
	if p == "" {
		return nil, nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	// the key's line; empty lines and comments (# ..., as backup-key prints) are passed over
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, err := bk.ParseKey(line)
		if err != nil {
			return nil, err
		}
		return &k, nil
	}
	return nil, errors.New("the file holds no backup key")
}

// Backups (docs/MAILSERVER.md, section 2; decision D6): mk-admin backup writes one gzipped tar per tenant into a
// directory that the host's six-hourly backup picks up. It runs next to mk-mail (docker exec into its container)
// while mk-mail serves, and only reads the store. No credential is involved: the host's job carries the files
// off the machine.

const (
	backupPrefix = "mailkern-mail-"
	backupSuffix = ".tar.gz"
	partialAge   = 24 * time.Hour
)

func absClean(p string) (string, error) {
	if p == "" {
		return "", errors.New("an empty path")
	}
	a, err := filepath.Abs(p)
	return filepath.Clean(a), err
}

func quietLog(stderr io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// backup makes a backup file of each tenant (or one), then keeps the newest -keep of each tenant.
func backup(args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storeDir := fs.String("store", store.DefaultRoot, "the mail store")
	outDir := fs.String("out", "", "where the backup files go (default STORE/backups)")
	keep := fs.Int("keep", 2, "backup files kept per tenant, the newest; 1 to 1000")
	tenant := fs.String("tenant", "", "back up only this tenant (its store id)")
	dav := addDAVFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *keep < 1 || *keep > 1000 || (*tenant != "" && !store.ValidStoreID(*tenant)) {
		fmt.Fprint(stderr, "mk-admin backup: [-store DIR] [-out DIR] [-keep N] [-tenant ID] [-calendars DIR] [-contacts DIR]\n\n"+usage)
		return 2
	}
	root, err := absClean(*storeDir)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup: %v\n", err)
		return 2
	}
	cal, card, err := dav.roots(root)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup: %v\n", err)
		return 2
	}
	opts := store.BackupOptions{CalDAVRoot: cal, CardDAVRoot: card}
	out := filepath.Join(root, backupstatus.Dir)
	if *outDir != "" {
		if out, err = absClean(*outDir); err != nil {
			fmt.Fprintf(stderr, "mk-admin backup: %v\n", err)
			return 2
		}
	}
	if !store.BackupDirAllowed(root, out) {
		fmt.Fprintln(stderr, "mk-admin backup: -out must not be the store or one of its working directories (tenants, tmp, spool, acme)")
		return 2
	}
	st, err := store.OpenForBackup(root, quietLog(stderr))
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup: %v\n", err)
		return 1
	}
	// Every run over all tenants is recorded, a failed one too (internal/backupstatus). A run for one tenant is not:
	// it says nothing of the others.
	begun := time.Now()
	record := func(b backupstatus.Backup, failed []string) {
		if *tenant != "" {
			return
		}
		b.Started, b.Finished = now, now.Add(time.Since(begun))
		if err := backupstatus.RecordBackup(root, b, failed); err != nil {
			fmt.Fprintf(stderr, "mk-admin backup: warning: the backup status was not recorded: %v\n", err)
		}
	}
	tenants := []string{*tenant}
	if *tenant == "" {
		if tenants, err = st.Tenants(); err != nil {
			fmt.Fprintf(stderr, "mk-admin backup: %v\n", err)
			record(backupstatus.Backup{}, nil)
			return 1
		}
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		fmt.Fprintf(stderr, "mk-admin backup: %v\n", err)
		record(backupstatus.Backup{Tenants: len(tenants)}, tenants)
		return 1
	}
	removeStalePartials(out, now)
	code := 0
	var failed []string
	var written int64
	for _, t := range tenants {
		name, stats, err := backupTenant(st, t, out, now, opts)
		if err != nil {
			fmt.Fprintf(stderr, "mk-admin backup: tenant %s: %v\n", t, err)
			failed = append(failed, t)
			code = 1
			continue
		}
		if info, err := os.Stat(name); err == nil {
			written += info.Size()
		}
		fmt.Fprintf(stdout, "backup %s %s mailboxes=%d folders=%d messages=%d held=%d bytes=%d vanished=%d unknown=%d%s\n",
			t, filepath.Base(name), stats.Mailboxes, stats.Folders, stats.Blobs, stats.Quarantined, stats.Bytes, stats.Vanished, stats.Unknown, davCounts(stats))
		if err := prune(out, t, *keep); err != nil {
			fmt.Fprintf(stderr, "mk-admin backup: tenant %s: removing old backups: %v\n", t, err)
			code = 1
		}
	}
	if len(tenants) == 0 {
		fmt.Fprintln(stdout, "backup: the store holds no tenant")
	}
	record(backupstatus.Backup{OK: len(failed) == 0, Tenants: len(tenants), Bytes: written}, failed)
	return code
}

// davCounts is the calendars' and contacts' part of a backup line: the accounts and files of each.
func davCounts(st store.BackupStats) string {
	var b strings.Builder
	if st.Calendars != nil {
		fmt.Fprintf(&b, " calendar-accounts=%d calendar-files=%d", st.Calendars.Accounts, st.Calendars.Files)
	}
	if st.Contacts != nil {
		fmt.Fprintf(&b, " contact-accounts=%d contact-files=%d", st.Contacts.Accounts, st.Contacts.Files)
	}
	return b.String()
}

// backupTenant writes NAME.partial, fsyncs it, renames it to NAME and fsyncs the directory.
func backupTenant(st *store.Store, tenant, out string, now time.Time, opts store.BackupOptions) (string, store.BackupStats, error) {
	name := filepath.Join(out, backupPrefix+tenant+"-"+now.UTC().Format("20060102T150405Z")+backupSuffix)
	partial := name + ".partial"
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", store.BackupStats{}, err
	}
	zw := gzip.NewWriter(f)
	stats, err := st.BackupTenantWith(tenant, zw, opts)
	if err == nil {
		err = zw.Close()
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		if _, serr := os.Lstat(name); serr == nil {
			err = errors.New("a backup of this second exists")
		}
	}
	if err == nil {
		err = os.Rename(partial, name)
	}
	if err != nil {
		_ = os.Remove(partial)
		return "", stats, err
	}
	return name, stats, syncDir(out)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// backupFiles lists a tenant's backup files in out, oldest first (the names sort by time).
func backupFiles(out, tenant string) ([]string, error) {
	entries, err := os.ReadDir(out)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(n, backupPrefix+tenant+"-") && strings.HasSuffix(n, backupSuffix) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names, nil
}

func prune(out, tenant string, keep int) error {
	names, err := backupFiles(out, tenant)
	if err != nil {
		return err
	}
	for len(names) > keep {
		if err := os.Remove(filepath.Join(out, names[0])); err != nil {
			return err
		}
		names = names[1:]
	}
	return nil
}

// removeStalePartials removes what an interrupted run left, once it is a day old (a run in progress is younger).
func removeStalePartials(out string, now time.Time) {
	entries, err := os.ReadDir(out)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasPrefix(e.Name(), backupPrefix) || !strings.HasSuffix(e.Name(), backupSuffix+".partial") {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > partialAge {
			_ = os.Remove(filepath.Join(out, e.Name()))
		}
	}
}

// restoreFile restores one backup file (a tenant's file of mk-admin backup, or of a backup set, encrypted or not)
// into the store at root, its calendars and contacts under dav's roots, and returns the check's report.
func restoreFile(root, file string, key *bk.Key, dav store.RestoreOptions, stderr io.Writer) (store.RestoreReport, error) {
	f, err := os.Open(file)
	if err != nil {
		return store.RestoreReport{}, err
	}
	defer f.Close()
	r, err := bk.Reader(f, key)
	if err != nil {
		return store.RestoreReport{}, err
	}
	// the gzip stream's own check (its CRC and length) comes at its end: RestoreFrom reads it
	return bk.RestoreFrom(root, r, dav, quietLog(stderr))
}

func printReport(stdout io.Writer, rep store.RestoreReport) {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(rep)
}

// restore puts a tenant from a backup file into a store that does not hold it.
func restore(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storeDir := fs.String("store", store.DefaultRoot, "the mail store to restore into")
	keyFile := fs.String("key-file", "", "the file that holds the backup key of an encrypted backup")
	erasedFile := fs.String("erased", "", "the control plane's list of erased store ids (bin/mailkern mail:erased-store-ids): never restored")
	dav := addDAVFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, "mk-admin restore: [-store DIR] [-calendars DIR] [-contacts DIR] [-key-file FILE] [-erased FILE] FILE\n\n"+usage)
		return 2
	}
	var erased *store.ErasedIDs
	if *erasedFile != "" {
		data, err := os.ReadFile(*erasedFile)
		if err == nil {
			erased, err = store.ParseErasedIDs(data)
		}
		if err != nil {
			fmt.Fprintf(stderr, "mk-admin restore: -erased: %v\n", err)
			return 2
		}
	}
	root, err := absClean(*storeDir)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin restore: %v\n", err)
		return 2
	}
	cal, card, err := dav.roots(root)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin restore: %v\n", err)
		return 2
	}
	key, err := readKeyFile(*keyFile)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin restore: -key-file: %v\n", err)
		return 2
	}
	rep, err := restoreFile(root, fs.Arg(0), key, store.RestoreOptions{CalDAVRoot: cal, CardDAVRoot: card, Erased: erased}, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin restore: %v\n", err)
		return 1
	}
	printReport(stdout, rep)
	if len(rep.Damaged) > 0 {
		fmt.Fprintln(stderr, "mk-admin restore: restored, but some folders did not load; see damaged")
		return 1
	}
	return 0
}

// verifyBackup restores a backup file into a scratch store, reports, and removes the scratch store. With -store the
// result is recorded in that store's backup status, which mk-mail reports.
func verifyBackup(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify-backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tmp := fs.String("tmp", "", "where the scratch store goes (default the system's temporary directory)")
	keyFile := fs.String("key-file", "", "the file that holds the backup key of an encrypted backup")
	storeDir := fs.String("store", "", "the mail store to record the result in; without it nothing is recorded")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, "mk-admin verify-backup: [-tmp DIR] [-key-file FILE] [-store DIR] FILE\n\n"+usage)
		return 2
	}
	key, err := readKeyFile(*keyFile)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin verify-backup: -key-file: %v\n", err)
		return 2
	}
	recordIn := ""
	if *storeDir != "" {
		if recordIn, err = absClean(*storeDir); err != nil {
			fmt.Fprintf(stderr, "mk-admin verify-backup: -store: %v\n", err)
			return 2
		}
	}
	// a mistyped name is not a failed restore check
	if _, err := os.Stat(fs.Arg(0)); err != nil {
		fmt.Fprintf(stderr, "mk-admin verify-backup: %v\n", err)
		return 1
	}
	begun := time.Now()
	scratch, err := os.MkdirTemp(*tmp, "mailkern-verify-")
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin verify-backup: %v\n", err)
		return 1
	}
	defer os.RemoveAll(scratch)
	root, err := absClean(filepath.Join(scratch, "store"))
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin verify-backup: %v\n", err)
		return 1
	}
	dav := store.RestoreOptions{CalDAVRoot: filepath.Join(root, store.BackupCalendars), CardDAVRoot: filepath.Join(root, store.BackupContacts)}
	rep, err := restoreFile(root, fs.Arg(0), key, dav, stderr)
	if recordIn != "" {
		c := backupstatus.Check{Started: begun, Finished: time.Now(), OK: err == nil && len(rep.Damaged) == 0, Missing: rep.Missing, Damaged: len(rep.Damaged)}
		if err := backupstatus.RecordCheck(recordIn, c); err != nil {
			fmt.Fprintf(stderr, "mk-admin verify-backup: warning: the result was not recorded: %v\n", err)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin verify-backup: %v\n", err)
		return 1
	}
	printReport(stdout, rep)
	if len(rep.Damaged) > 0 {
		fmt.Fprintln(stderr, "mk-admin verify-backup: some folders did not load; see damaged")
		return 1
	}
	return 0
}
