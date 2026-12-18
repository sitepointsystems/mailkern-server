// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	bk "github.com/sitepointsystems/mailkern-server/mailserver/internal/backup"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Backup sets (work item #1146, internal/backup): one set of every tenant's file at one time, on a target, kept
// for a number of days. The control plane's schedule comes later; until then these commands write and list sets
// on a target by hand or from a cron line: a local directory (DIR), or any target described in a file
// (-target-file: a Storage Box over WebDAV, S3-compatible storage, or a local path; internal/backup, config.go).

const targetUsage = "DIR | -target-file FILE"

// maxTargetFile bounds what is read of a target file; a real one is a few hundred bytes.
const maxTargetFile = 64 << 10

// readTargetFile reads a target's JSON from a file. The file holds a password or secret key, so like an SSH key
// it must be this user's (or root's) and not readable by other users; its content is never printed. It is opened
// once and the open file is checked, so it cannot be swapped between the check and the read. On Windows the mode
// and owner are not checked (the file's ACL is the operator's to set).
func readTargetFile(p string) (bk.TargetConfig, error) {
	f, err := os.Open(p)
	if err != nil {
		return bk.TargetConfig{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return bk.TargetConfig{}, err
	}
	if !info.Mode().IsRegular() {
		return bk.TargetConfig{}, fmt.Errorf("%s is not a regular file", p)
	}
	if err := checkPrivateFile(p, info); err != nil {
		return bk.TargetConfig{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTargetFile+1))
	if err != nil {
		return bk.TargetConfig{}, err
	}
	if len(data) > maxTargetFile {
		return bk.TargetConfig{}, fmt.Errorf("%s is larger than a target file can be", p)
	}
	return bk.ParseTargetConfig(data)
}

// targetArg is the target of a command: -target-file FILE or the one argument DIR (a local target), not both.
// guard checks a local target's directory (backup-set: not inside the store).
func targetArg(fs *flag.FlagSet, targetFile string, guard func(dir string) error) (bk.Target, error) {
	var c bk.TargetConfig
	switch {
	case targetFile != "" && fs.NArg() == 0:
		var err error
		if c, err = readTargetFile(targetFile); err != nil {
			return nil, fmt.Errorf("-target-file: %w", err)
		}
	case targetFile == "" && fs.NArg() == 1:
		dir, err := absClean(fs.Arg(0))
		if err != nil {
			return nil, err
		}
		c = bk.TargetConfig{Type: bk.TypeLocal, Path: dir}
	default:
		return nil, errUsage
	}
	if c.Type == bk.TypeLocal && c.Path != "" {
		// the guard sees the path OpenTarget uses: "/data/store/" and "/data/store/../store/tenants" are the store
		// (a relative path stays relative, and OpenTarget refuses it)
		c.Path = filepath.Clean(c.Path)
	}
	if c.Type == bk.TypeLocal && guard != nil {
		if err := guard(c.Path); err != nil {
			return nil, err
		}
	}
	return bk.OpenTarget(c, nil)
}

var errUsage = errors.New("usage")

// backupSet writes one set to a target and removes the sets retention no longer keeps.
func backupSet(args []string, stdout, stderr io.Writer, now func() time.Time) int {
	fs := flag.NewFlagSet("backup-set", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storeDir := fs.String("store", store.DefaultRoot, "the mail store")
	days := fs.Int("days", bk.DefaultDays, "keep the sets of this many days (never fewer than 3 sets)")
	keyFile := fs.String("key-file", "", "the file that holds the backup key; without it the set is not encrypted")
	targetFile := fs.String("target-file", "", "the file that describes the target (JSON); instead of DIR")
	dav := addDAVFlags(fs)
	const use = "mk-admin backup-set: [-days N] [-key-file FILE] [-store DIR] [-calendars DIR] [-contacts DIR] " + targetUsage + "\n\n"
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *days < 1 || *days > bk.MaxDays {
		fmt.Fprint(stderr, use+usage)
		return 2
	}
	root, err := absClean(*storeDir)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-set: %v\n", err)
		return 2
	}
	cal, card, err := dav.roots(root)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-set: %v\n", err)
		return 2
	}
	tg, err := targetArg(fs, *targetFile, func(dir string) error {
		if !store.BackupDirAllowed(root, dir) || dir == cal || dir == card {
			return errors.New("the target must not be the store or one of its working directories")
		}
		return nil
	})
	if errors.Is(err, errUsage) {
		fmt.Fprint(stderr, use+usage)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-set: %v\n", err)
		return 2
	}
	key, err := readKeyFile(*keyFile)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-set: -key-file: %v\n", err)
		return 2
	}
	st, err := store.OpenForBackup(root, quietLog(stderr))
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-set: %v\n", err)
		return 1
	}
	res, err := bk.Run(context.Background(), tg, bk.Options{
		Source: st, DAV: store.BackupOptions{CalDAVRoot: cal, CardDAVRoot: card}, Key: key, Days: *days, Now: now, Log: quietLog(stderr),
	})
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-set: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "set %s tenants=%d bytes=%d encrypted=%t\n", res.Set.ID, len(res.Set.Files), res.Set.Size(), res.Set.Encrypted)
	for _, id := range res.Pruned {
		fmt.Fprintf(stdout, "removed %s\n", id)
	}
	if res.PruneErr != nil {
		fmt.Fprintf(stderr, "mk-admin backup-set: the set is written, but removing old sets failed: %v\n", res.PruneErr)
		return 1
	}
	return 0
}

// backupSets lists the sets on a target, newest first.
func backupSets(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup-sets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetFile := fs.String("target-file", "", "the file that describes the target (JSON); instead of DIR")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	tg, err := targetArg(fs, *targetFile, nil)
	if errors.Is(err, errUsage) {
		fmt.Fprint(stderr, "mk-admin backup-sets: "+targetUsage+"\n\n"+usage)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-sets: %v\n", err)
		return 2
	}
	sets, incomplete, err := bk.Sets(context.Background(), tg)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-sets: %v\n", err)
		return 1
	}
	for _, s := range sets {
		fmt.Fprintf(stdout, "set %s tenants=%d bytes=%d encrypted=%t", s.ID, len(s.Files), s.Size(), s.Encrypted)
		if s.KeyID != "" {
			fmt.Fprintf(stdout, " key=%s", s.KeyID)
		}
		fmt.Fprintln(stdout)
	}
	for _, id := range incomplete {
		fmt.Fprintf(stdout, "incomplete %s\n", id)
	}
	return 0
}

// backupTargetCheck proves a target works: write, list, read back and remove a small file. It says which step
// failed and why (the login, the certificate, the address, the space).
func backupTargetCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup-target-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetFile := fs.String("target-file", "", "the file that describes the target (JSON); instead of DIR")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	tg, err := targetArg(fs, *targetFile, nil)
	if errors.Is(err, errUsage) {
		fmt.Fprint(stderr, "mk-admin backup-target-check: "+targetUsage+"\n\n"+usage)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-target-check: %v\n", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := bk.CheckTarget(ctx, tg); err != nil {
		fmt.Fprintf(stderr, "mk-admin backup-target-check: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "ok %s: a file was written, listed, read back and removed\n", tg)
	if note := bk.CheckNotTried(tg); note != "" {
		fmt.Fprintf(stdout, "note: %s\n", note)
	}
	return 0
}

// backupKey prints a new backup key. It is the only copy: whoever runs this keeps it, out of the backups.
func backupKey(stdout io.Writer) int {
	k := bk.NewKey()
	fmt.Fprintf(stdout, "%s\n# key id %s: keep this key outside the backups; without it an encrypted set cannot be opened\n", k, k.ID())
	return 0
}
