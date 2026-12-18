// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"slices"
	"testing"
)

// #1231: a folder list whose file is in place, but whose directory could not be synced afterwards, is the mailbox's
// list from then on, in memory as on disk. Before, memory kept the old list: a folder whose delete failed so stayed
// open, took mail that a restart lost, and the next write of the list brought it back on disk.
func TestAnUnsyncedFolderListIsTheListInMemoryToo(t *testing.T) {
	f := &failFS{}
	s := newTestStore(t, f)
	h := open(t, s, mbA)
	idOf := func(name string) string {
		for _, fi := range h.Folders() {
			if fi.Name == name {
				return fi.ID
			}
		}
		return ""
	}
	archive := idOf("Archive")
	appendText(t, h, archive, "kept until the folder goes")
	appendText(t, h, h.Inbox(), "stays")
	plans, err := h.CreateFolder("Plans")
	if err != nil {
		t.Fatal(err)
	}
	// A creation syncs the new folder's directory first and the list's last: the step to fail is its last syncdir.
	f.mu.Lock()
	f.steps = nil
	f.mu.Unlock()
	if _, err := h.CreateFolder("Probe"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	lastSync := -1
	for i, op := range f.steps {
		if op == "syncdir" {
			lastSync = i
		}
	}
	f.mu.Unlock()
	if lastSync < 0 {
		t.Fatal("a creation syncs no directory")
	}
	failSync := func() { f.failOn = "syncdir" }
	failListSync := func() { f.at = f.n + lastSync + 1 }

	state := func(h *Handle) (folders []string, live []string) {
		for _, fi := range h.Folders() {
			on := "off"
			if fi.Subscribed {
				on = "on"
			}
			folders = append(folders, fi.Name+"/"+fi.ID+"/"+on)
		}
		live, _ = h.LiveBlobs()
		slices.Sort(live)
		return folders, live
	}
	for _, step := range []struct {
		name string
		fail func()
		do   func() error
		done func(folders []string) bool
	}{
		{"delete", failSync, func() error { return h.DeleteFolder(archive) }, func([]string) bool { return idOf("Archive") == "" }},
		{"create", failListSync, func() error { _, err := h.CreateFolder("Later"); return err }, func([]string) bool { return idOf("Later") != "" }},
		{"rename", failSync, func() error { return h.RenameFolder(plans.ID, "Projects") }, func([]string) bool { return idOf("Projects") == plans.ID }},
		{"subscribe", failSync, func() error { return h.Subscribe(plans.ID, false) }, func(fs []string) bool {
			return slices.Contains(fs, "Projects/"+plans.ID+"/off")
		}},
	} {
		f.mu.Lock()
		step.fail()
		f.mu.Unlock()
		err := step.do()
		f.mu.Lock()
		f.failOn, f.at = "", 0
		f.mu.Unlock()
		if !errors.Is(err, errUnsynced) {
			t.Fatalf("%s: %v, not the unsynced list told", step.name, err)
		}
		memFolders, memLive := state(h)
		if !step.done(memFolders) {
			t.Fatalf("%s: memory does not have the change: %v", step.name, memFolders)
		}
		diskFolders, diskLive := state(open(t, reopenStore(t, s), mbA))
		if !slices.Equal(memFolders, diskFolders) || !slices.Equal(memLive, diskLive) {
			t.Fatalf("%s: memory and disk part:\nmemory %v %v\ndisk   %v %v", step.name, memFolders, memLive, diskFolders, diskLive)
		}
	}
	// the deleted folder's message went with it, and the inbox's stayed
	if _, live := state(h); len(live) != 1 {
		t.Fatalf("%v", live)
	}
	if rep, err := s.CheckSearch(mbA); err != nil || rep.Messages != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
}
