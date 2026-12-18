package store

// Move (M4.4): a message changes folder and keeps its file, so its blob id, and with it the JMAP Email id, stay
// the same (IMAP MOVE copies, as RFC 6851 allows).
//
// The destination's record is written first, then the source's expunge. A crash between them leaves the message
// in both folders, sharing one file, and never in neither. That is why Expunge and DeleteFolder remove a file
// only when no folder names it any more: a message counted twice is the worst a crash can do.

// Move moves message uid of folder from to folder to, with its flags, keywords and internal date, under a new UID
// there. It returns the message as it is in to. A move to the same folder returns the message as it is.
func (h *Handle) Move(from string, uid uint32, to string) (Message, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	src, err := h.folder(from)
	if err != nil {
		return Message{}, err
	}
	i, ok := src.find(uid)
	if !ok {
		return Message{}, ErrNoMessage
	}
	m := src.msgs[i]
	if from == to {
		return m, nil
	}
	dst, err := h.folder(to)
	if err != nil {
		return Message{}, err
	}
	if len(dst.msgs) >= MaxMessagesPerFolder || dst.uidNext == ^uint32(0) {
		return Message{}, ErrFolderFull
	}
	kw, err := dst.checkKeywords(m.Keywords)
	if err != nil {
		return Message{}, err
	}
	add := record{T: recAppend, UID: dst.uidNext, Blob: m.Blob, Size: m.Size, Date: m.InternalDate.Unix(), Added: h.s.now().Unix(), Flags: m.Flags, Keywords: kw, ModSeq: dst.highest + 1}
	m.threadFields(&add) // the same thread, for good
	if err := dst.checkAppend(add, false); err != nil {
		return Message{}, err
	}
	if err := h.writeRecords(dst, []record{add}); err != nil {
		return Message{}, err
	}
	if err := dst.apply(add, false); err != nil {
		delete(h.folders, dst.id)
		return Message{}, err
	}
	moved := dst.msgs[len(dst.msgs)-1]
	h.changes.note(&h.changes.emails, m.Blob, evUpdated, to, from) // a move is an update: the id stays
	// The thread is the same, but an account that sees only some folders (changes.go, View) may see it come or go.
	h.changes.note(&h.changes.threads, m.Thread, evUpdated, to, from)
	h.maybeSnapshot(dst)

	gone := record{T: recExpunge, UID: uid, ModSeq: src.highest + 1}
	if err := h.writeRecords(src, []record{gone}); err != nil {
		// The message is in both folders, sharing its file; the caller is told, and a retry finds it moved. The
		// thread index counts both copies, as it would after a reload.
		if h.threads != nil {
			h.threads.add(moved)
		}
		return Message{}, err
	}
	if err := src.apply(gone, false); err != nil {
		delete(h.folders, src.id)
		return Message{}, err
	}
	h.maybeSnapshot(src)
	return moved, nil
}

// blobsInUse returns which of blobs some folder still names. A folder whose index cannot be read counts as
// naming every one, so nothing is removed that it might hold. Call it with h.mu held.
func (h *Handle) blobsInUse(blobs []string) map[string]bool {
	used := map[string]bool{}
	if len(blobs) == 0 {
		return used
	}
	want := map[string]bool{}
	for _, b := range blobs {
		want[b] = true
	}
	for _, fi := range h.list.Folders {
		f, err := h.folder(fi.ID)
		if err != nil {
			for _, b := range blobs {
				used[b] = true
			}
			return used
		}
		for _, m := range f.msgs {
			if want[m.Blob] {
				used[m.Blob] = true
			}
		}
	}
	return used
}
