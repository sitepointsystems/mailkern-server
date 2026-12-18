// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Folders changed at the other server follow here (#1155, S3a), with our own IMAP server as the other server.

// add puts a message into a folder of the side, made when missing; id is its Message-ID.
func (s side) add(folder, subject, id string) {
	s.t.Helper()
	raw := "From: sender@example.org\r\nTo: " + user + "\r\nMessage-ID: <" + id + ">\r\nSubject: " + subject + "\r\n\r\nThe text of " + subject + ".\r\n"
	if _, err := s.handle().Append(s.folder(folder), strings.NewReader(raw), time.Now().UTC().Add(-time.Hour), 0, nil); err != nil {
		s.t.Fatal(err)
	}
}

// named is the folder of that name, and whether there is one.
func (s side) named(name string) (store.FolderInfo, bool) { return s.handle().FolderByName(name) }

// byID is the name of the folder with that id, "" for none.
func (s side) byID(id string) string {
	fi, _ := folderByID(s.handle(), id)
	return fi.Name
}

// booked waits until the sync's folder book holds each of the other server's folders.
func booked(t *testing.T, p *Puller, names ...string) {
	t.Helper()
	eventually(t, "the folders in the sync's book", func() bool {
		data, err := p.st.ReadImportLog(linkedMB, bookKey(linkedMB, Origin(linkedAccount())))
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if !strings.Contains(string(data), `"`+n+`"`) {
				return false
			}
		}
		return true
	})
}

// A label made there is made here; renamed there, with its sublabel, its folders here are renamed: the same folders,
// with their mail, and no new folder.
func TestALabelRenamedThereRenamesItsFolderHere(t *testing.T) {
	t.Parallel()
	here, there, p, _ := linkedPair(t, "inbox mail")
	there.add("Work", "work mail", "work@example.org")
	there.add("Work/Sub", "sub mail", "sub@example.org")
	there.folder("Empty")
	eventually(t, "the labels here", func() bool {
		_, empty := here.named("Empty")
		return here.in("Work", "work mail") && here.in("Work/Sub", "sub mail") && empty
	})
	work, _ := here.named("Work")
	sub, _ := here.named("Work/Sub")
	booked(t, p, "Work", "Work/Sub")

	w, _ := there.named("Work")
	if err := there.handle().RenameFolder(w.ID, "Projects"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the rename here", func() bool {
		return here.byID(work.ID) == "Projects" && here.byID(sub.ID) == "Projects/Sub" && here.in("Projects", "work mail") && here.in("Projects/Sub", "sub mail")
	})
	settled()
	if _, ok := here.named("Work"); ok {
		t.Error("the old folder is still here")
	}
	if !here.in("Projects", "work mail") || !here.in("Projects/Sub", "sub mail") || !here.in("Inbox", "inbox mail") {
		t.Errorf("the mail moved: %v", here.all())
	}
	if here.byID(work.ID) != "Projects" || here.byID(sub.ID) != "Projects/Sub" {
		t.Error("the folders here were made anew")
	}
}

// A label deleted there removes its folder here; its mail is not deleted with it: a message that is still in another
// folder there (as Gmail keeps every message in All Mail) is in that one here, and the folder is gone.
func TestALabelDeletedThereRemovesItsFolderHereAndKeepsTheMail(t *testing.T) {
	t.Parallel()
	here, there, p, _ := linkedPair(t, "inbox mail")
	there.add("Old", "keep me", "keep@example.org")
	eventually(t, "the label here", func() bool { return here.in("Old", "keep me") })
	there.add("Archive", "keep me", "keep@example.org") // the same message, still there without the label
	booked(t, p, "Old", "Archive")

	old, _ := there.named("Old")
	if err := there.handle().DeleteFolder(old.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the folder gone here, its mail in the Archive", func() bool {
		_, ok := here.named("Old")
		return !ok && here.in("Archive", "keep me")
	})
	settled()
	if _, ok := here.named("Old"); ok || !here.in("Archive", "keep me") || !here.in("Inbox", "inbox mail") {
		t.Errorf("after the delete: %v", here.all())
	}
}

// A message made here in a folder whose label is deleted there goes to the Archive here; nothing of it is sent there.
func TestAFolderDeletedThereKeepsTheMailMadeHere(t *testing.T) {
	t.Parallel()
	here, there, p, _ := linkedPair(t, "inbox mail")
	there.add("Notes", "from there", "there@example.org")
	eventually(t, "the label here", func() bool { return here.in("Notes", "from there") })
	there.add("Archive", "from there", "there@example.org")
	booked(t, p, "Notes", "Archive")
	here.add("Notes", "made here", "here@example.org") // a copy put into the folder here, never there

	notes, _ := there.named("Notes")
	if err := there.handle().DeleteFolder(notes.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the folder gone here", func() bool {
		_, ok := here.named("Notes")
		return !ok && here.in("Archive", "made here") && here.in("Archive", "from there")
	})
	if len(there.all()["made here"]) != 0 {
		t.Error("the message made here went there")
	}
}

// Gmail's own folders, and a folder with a role, are never removed here, whatever happens to them there.
func TestGmailsOwnFoldersAreNeverRemovedHere(t *testing.T) {
	t.Parallel()
	here, there, p, _ := linkedPair(t, "inbox mail")
	there.add("[Gmail]/Starred", "starred", "starred@example.org")
	there.add("[GoogleMail]/Notes", "noted", "noted@example.org")
	there.folder("Plain")
	eventually(t, "the folders here", func() bool {
		_, plain := here.named("Plain")
		return here.in("[Gmail]/Starred", "starred") && here.in("[GoogleMail]/Notes", "noted") && plain
	})
	booked(t, p, "[Gmail]/Starred", "[GoogleMail]/Notes", "Plain")
	for _, name := range []string{"[Gmail]/Starred", "[GoogleMail]/Notes", "Plain"} {
		f, _ := there.named(name)
		if _, err := there.handle().Expunge(f.ID, uidsOf(t, there, f.ID)); err != nil {
			t.Fatal(err)
		}
		if err := there.handle().DeleteFolder(f.ID); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the plain folder gone here", func() bool { _, ok := here.named("Plain"); return !ok })
	settled()
	for _, name := range []string{"[Gmail]/Starred", "[GoogleMail]/Notes"} {
		if _, ok := here.named(name); !ok {
			t.Errorf("%s was removed here", name)
		}
	}
	for _, fi := range here.handle().Folders() {
		if fi.Role != "" && !kept(fi, "") {
			t.Errorf("a folder with a role is not kept: %s", fi.Name)
		}
	}
}

func uidsOf(t *testing.T, s side, folder string) []uint32 {
	t.Helper()
	msgs, err := s.handle().Messages(folder)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]uint32, len(msgs))
	for i, m := range msgs {
		out[i] = m.UID
	}
	return out
}

// More than half of the folders gone at once is not followed: the folders here stay.
func TestMostFoldersGoneAtOnceRemoveNoFolderHere(t *testing.T) {
	t.Parallel()
	here, there, p, _ := linkedPair(t, "inbox mail")
	labels := []string{"One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight"}
	for _, l := range labels {
		there.folder(l)
	}
	eventually(t, "the labels here", func() bool {
		for _, l := range labels {
			if _, ok := here.named(l); !ok {
				return false
			}
		}
		return true
	})
	booked(t, p, labels...)
	// the other server has 6 default folders and the 8 labels: 8 of 14 gone is more than half
	for _, l := range labels {
		f, _ := there.named(l)
		if err := there.handle().DeleteFolder(f.ID); err != nil {
			t.Fatal(err)
		}
	}
	settled()
	for _, l := range labels {
		if _, ok := here.named(l); !ok {
			t.Errorf("%s was removed here", l)
		}
	}
}
