package store

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
)

// digestRef is the spool reference a quarantine digest carries in the Inbox's index, so a digest that is sent
// again (a retry after a crash or a lost answer) finds the copy it already made instead of making a second one.
func digestRef(id string) string { return "digest:" + id }

// Digest is a delivered quarantine digest in the Inbox. Repeated is true when it was there already; UID is 0 when
// that copy has since been expunged (the user read and deleted it: it is never delivered again).
type Digest struct {
	Folder   string
	UID      uint32
	Repeated bool
}

// DeliverDigest puts a quarantine digest (M6.4), a message the control plane wrote, into the mailbox's Inbox
// within its quota, once: id names it (a blob id the control plane derives from the mailbox and the period), and
// a repeat answers the copy already made. The caller checks the message (quarantine.CheckDigest); the store
// writes it as any delivery: the temporary file, fsync, rename, then the Inbox's record. A mailbox without room
// is ErrOverQuota, and nothing is written.
func (s *Store) DeliverDigest(mb Mailbox, id string, msg []byte) (Digest, error) {
	if !ValidBlobID(id) {
		return Digest{}, errors.New("store: a digest id is a blob id")
	}
	if len(msg) == 0 {
		return Digest{}, errors.New("store: an empty digest")
	}
	h, err := s.Open(mb)
	if err != nil {
		return Digest{}, err
	}
	inbox := h.Inbox()
	if done, err := h.HasSpoolRef(inbox, digestRef(id)); err != nil {
		return Digest{}, err
	} else if done {
		m, err := h.AddBlob(inbox, id, s.now(), 0, nil, digestRef(id))
		if errors.Is(err, ErrNoMessage) || errors.Is(err, fs.ErrNotExist) {
			return Digest{Folder: inbox, Repeated: true}, nil
		}
		if err != nil {
			return Digest{}, err
		}
		return Digest{Folder: inbox, UID: m.UID, Repeated: true}, nil
	}
	have, err := s.Has(mb, id)
	if err != nil {
		return Digest{}, err
	}
	if !have {
		if !h.Fits(int64(len(msg))) {
			return Digest{}, fmt.Errorf("%w: mailbox %s", ErrOverQuota, mb.ID)
		}
		if _, err := s.Deliver(mb, id, nil, bytes.NewReader(msg)); err != nil {
			return Digest{}, err
		}
	}
	// a delivery that stopped after the file and before the record finishes here, with the file it wrote
	m, err := h.AddBlob(inbox, id, s.now(), 0, nil, digestRef(id))
	if err != nil {
		return Digest{}, err
	}
	return Digest{Folder: inbox, UID: m.UID}, nil
}
