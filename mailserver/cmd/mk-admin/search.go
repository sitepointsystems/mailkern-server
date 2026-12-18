// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"io"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// searchIndexes runs search-check (rebuild false) or search-rebuild over the word indexes of the store's mailboxes
// (docs/SEARCH-INDEX.md, section 4), one line each. It exits with 1 when an index or a folder is damaged, or a
// mailbox could not be done; the others are done all the same.
func searchIndexes(args []string, stdout, stderr io.Writer, rebuild bool) int {
	name, do := "search-check", (*store.Store).CheckSearch
	if rebuild {
		name, do = "search-rebuild", (*store.Store).RebuildSearch
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	storeDir := fs.String("store", store.DefaultRoot, "the mail store")
	tenant := fs.String("tenant", "", "only this tenant (its store id)")
	mailbox := fs.String("mailbox", "", "only this mailbox of the tenant (its store id)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *tenant != "" && !store.ValidStoreID(*tenant) || *mailbox != "" && (*tenant == "" || !store.ValidStoreID(*mailbox)) {
		fmt.Fprintf(stderr, "mk-admin %s: [-store DIR] [-tenant ID [-mailbox ID]]\n\n%s", name, usage)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "mk-admin %s: %v\n", name, err)
		return 1
	}
	root, err := absClean(*storeDir)
	if err != nil {
		return fail(err)
	}
	st, err := store.OpenForBackup(root, quietLog(stderr))
	if err != nil {
		return fail(err)
	}
	tenants := []string{*tenant}
	if *tenant == "" {
		if tenants, err = st.Tenants(); err != nil {
			return fail(err)
		}
	}
	code, found := 0, 0
	for _, t := range tenants {
		ids, err := st.MailboxIDs(t)
		if err != nil {
			return fail(err)
		}
		for _, id := range ids {
			if *mailbox != "" && id != *mailbox {
				continue
			}
			found++
			rep, err := do(st, store.Mailbox{Tenant: t, ID: id})
			if err != nil {
				code = fail(fmt.Errorf("mailbox %s: %w", id, err))
				continue
			}
			fmt.Fprintf(stdout, "search %s %s exists=%t messages=%d indexed=%d dead=%d segments=%d fresh=%d bytes=%d dropped_bytes=%d leftover=%d unknown=%d unreadable=%d damaged=%d\n",
				t, id, rep.Exists, rep.Messages, rep.Indexed, rep.Dead, rep.Segments, rep.Fresh, rep.Bytes, rep.DroppedBytes, rep.Leftover, rep.Unknown, rep.Unreadable, len(rep.Damaged))
			for _, d := range rep.Damaged {
				code = fail(fmt.Errorf("mailbox %s: %s", id, d))
			}
		}
	}
	if found == 0 {
		if *tenant != "" {
			return fail(fmt.Errorf("no such mailbox in this store"))
		}
		fmt.Fprintln(stdout, "search: the store holds no mailbox")
	}
	return code
}
