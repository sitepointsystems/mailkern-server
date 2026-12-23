// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/searchindex"
)

// What mk-admin search-check and search-rebuild do. They run next to mk-mail, in another process, so they read the
// folders from their files as a backup does (readIndex): opening the mailbox would cut the end off a journal that
// mk-mail is writing to.

// SearchReport is the state of a mailbox's word index.
type SearchReport struct {
	// Exists: the mailbox has an index. One that was never indexed has none, which is no damage.
	Exists bool
	// Messages are the mailbox's messages, Indexed those of them the index holds; the others are searched by reading
	// them. Dead are messages the index holds and the mailbox does not.
	Messages, Indexed, Dead int
	Segments, Fresh         int // the segments, and the messages in the journal
	Bytes                   int64
	// DroppedBytes is the end of the journal that cannot be read, as a crash leaves it. Leftover counts segment files
	// that are no part of the index, Unknown what is not the store's. The next open of the index drops the first two.
	DroppedBytes      int64
	Leftover, Unknown int
	// Unreadable counts the messages a rebuild could not read.
	Unreadable int
	// Damaged says what is damaged: parts of the index, and folders whose messages are therefore not known.
	Damaged []string
}

// CheckSearch reads a mailbox's whole index, every byte against its checksum, and compares it with the mailbox's
// messages. It changes nothing. Messages that come or go meanwhile show as not indexed or dead.
func (s *Store) CheckSearch(mb Mailbox) (SearchReport, error) {
	var rep SearchReport
	live, damaged, err := s.savedBlobs(mb)
	if err != nil {
		return rep, err
	}
	rep.Messages, rep.Damaged = len(live), damaged
	files, err := s.readSearchStable(mb)
	if err != nil {
		return rep, err
	}
	defer files.close()
	rep.Exists = files.manifest != nil || len(files.damaged) > 0
	rep.Damaged = append(rep.Damaged, files.damaged...)
	rep.Leftover, rep.Unknown = len(files.extra), files.unknown
	if !files.valid {
		return rep, nil
	}
	held := map[searchindex.ID]struct{}{}
	for _, sg := range files.segments {
		if err := sg.Check(); errors.Is(err, searchindex.ErrCorrupt) {
			rep.Damaged = append(rep.Damaged, "segment "+sg.id+": "+err.Error())
			continue
		} else if err != nil {
			return rep, fmt.Errorf("store: %w", err)
		}
		rep.Segments++
		rep.Bytes += sg.size
		for n := range sg.Len() {
			held[sg.ID(n)] = struct{}{}
		}
	}
	for _, r := range files.records {
		id, _ := searchID(r.Blob)
		if _, ok := held[id]; !ok {
			held[id] = struct{}{}
			rep.Fresh++
		}
	}
	rep.Bytes += files.logGood
	rep.DroppedBytes = max(files.logSize, 0) - files.logGood
	for _, blob := range live {
		id, _ := searchID(blob)
		if _, ok := held[id]; ok {
			rep.Indexed++
		}
	}
	rep.Dead = len(held) - rep.Indexed
	return rep, nil
}

// readSearchStable is readSearch of an index that can be changing: the manifest is the same before and after, so
// the segments and the journal belong together.
func (s *Store) readSearchStable(mb Mailbox) (*searchFiles, error) {
	p, err := Path(s.root, Loc{Kind: KindSearchManifest, Mailbox: mb})
	if err != nil {
		return nil, err
	}
	for range indexRetries {
		files, err := s.readSearch(mb)
		if err != nil {
			return nil, err
		}
		if files.manifest == nil {
			return files, nil
		}
		if now, err := s.readFile(p, maxSearchManifest+1); err == nil && bytes.Equal(now, files.manifest) ||
			err != nil && !errors.Is(err, fs.ErrNotExist) {
			return files, nil // also one that cannot be read whole, which is in its damage
		}
		files.close()
	}
	return nil, errors.New("store: the search index kept changing while it was read; try again")
}

// RebuildSearch makes a mailbox's index anew from its messages, newest first, and checks it. One that stops half-way
// leaves an index of the messages it came to. It can run next to mk-mail, which leaves the index alone until this is
// done and then reads it anew; a change that mk-mail is making is waited for.
func (s *Store) RebuildSearch(mb Mailbox) (SearchReport, error) {
	// this process may not have read which mailboxes are being removed
	if _, err := s.readRemoval(mb); err == nil {
		return SearchReport{}, ErrGone
	} else if !errors.Is(err, fs.ErrNotExist) {
		return SearchReport{}, err
	}
	if _, err := s.Erased(mb); err == nil {
		return SearchReport{}, ErrGone
	} else if !errors.Is(err, fs.ErrNotExist) {
		return SearchReport{}, err
	}
	x, err := s.searchOf(mb)
	if err != nil {
		return SearchReport{}, err
	}
	unlock, err := s.lockSearch(mb, true)
	if err != nil {
		return SearchReport{}, err
	}
	defer unlock()
	defer s.CloseSearch(mb)
	x.write.Lock()
	x.locked = true
	x.write.Unlock()
	// Only now, under the lock: what mk-mail indexed and removed until here is in it.
	live, _, err := s.savedBlobs(mb)
	if err != nil {
		return SearchReport{}, err
	}
	err = x.Reset()
	if errors.Is(err, searchindex.ErrCorrupt) || errors.Is(err, errSearchReplaced) { // told once, and nothing done
		err = x.Reset()
	}
	if err != nil {
		return SearchReport{}, err
	}
	unreadable := 0
	for _, blob := range live {
		r, err := s.searchRecordOf(mb, blob)
		if err != nil {
			unreadable++
			continue
		}
		if err := x.add(r); err != nil {
			return SearchReport{}, err
		}
	}
	if err := x.Flush(); err != nil {
		return SearchReport{}, err
	}
	rep, err := s.CheckSearch(mb)
	rep.Unreadable = unreadable
	return rep, err
}

// savedBlobs is Handle.LiveBlobs from the files alone, none of them changed; damaged says which folders cannot be
// read.
func (s *Store) savedBlobs(mb Mailbox) (blobs, damaged []string, err error) {
	p, err := Path(s.root, Loc{Kind: KindFolderList, Mailbox: mb})
	if err != nil {
		return nil, nil, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return nil, nil, err
	}
	data, err := s.readFile(p, maxFolderList)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil // never opened
	}
	if err != nil {
		return nil, nil, err
	}
	list, err := parseFolderList(data)
	if err != nil {
		return nil, nil, err
	}
	var msgs []Message
	for _, fi := range list.Folders {
		f := newFolder(fi.ID)
		snap, log, ok, err := s.readIndex(mb, fi.ID)
		if err == nil && !ok {
			continue // removed meanwhile
		}
		if err == nil && snap != nil {
			_, _, err = readFrames(bytes.NewReader(snap), false, func(r record) error { return f.apply(r, true) })
		}
		if err == nil {
			_, _, err = readFrames(bytes.NewReader(log), true, func(r record) error { return f.apply(r, false) })
		}
		if err == nil && !f.header {
			err = errCorrupt
		}
		if err != nil {
			damaged = append(damaged, "folder "+fi.ID+": "+err.Error())
			continue
		}
		msgs = append(msgs, f.msgs...)
	}
	return newestFirst(msgs), damaged, nil
}
