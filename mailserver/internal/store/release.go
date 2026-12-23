package store

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
)

// Released is a released message in its folder.
type Released struct {
	Folder string
	Message
}

// ErrNotHeld is a release or a removal of a message the mailbox's quarantine does not hold (any more).
var ErrNotHeld = errors.New("store: the quarantine does not hold this message")

// releaseRef is the spool reference a released copy carries in the Inbox's index, so a release that is repeated
// after a crash finds the copy it already made instead of making a second one.
func releaseRef(blob string) string { return "release:" + blob }

// Release delivers a message held in the mailbox's quarantine (M1.11 part 3) into its Inbox, within its quota,
// and then removes it from the quarantine. The copy in the Inbox keeps the blob id and is dated when the message
// was held. Each step can be repeated: a release that stopped after the copy was made answers that copy. A
// message the quarantine does not hold and the Inbox never got from it is ErrNotHeld; one that no longer fits the
// mailbox is ErrOverQuota, and it stays held.
func (s *Store) Release(mb Mailbox, blob string) (Released, error) {
	held, err := s.Quarantined(mb, blob)
	if err != nil {
		return Released{}, err
	}
	h, err := s.Open(mb)
	if err != nil {
		return Released{}, err
	}
	inbox := h.Inbox()
	if !held {
		// a release that stopped after the Inbox's record and before the removal is done; anything else is not ours
		if done, err := h.HasSpoolRef(inbox, releaseRef(blob)); err != nil || !done {
			if err != nil {
				return Released{}, err
			}
			return Released{}, ErrNotHeld
		}
		m, err := h.AddBlob(inbox, blob, s.now(), 0, nil, releaseRef(blob))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrNoMessage) {
			return Released{}, ErrNotHeld // released before, and since then expunged
		}
		return Released{inbox, m}, err
	}
	p, _ := Path(s.root, Loc{Kind: KindQuarantined, Mailbox: mb, Blob: blob})
	info, err := s.fs.Lstat(p)
	if err != nil {
		return Released{}, fmt.Errorf("store: %w", err)
	}
	if done, err := h.HasSpoolRef(inbox, releaseRef(blob)); err != nil {
		return Released{}, err
	} else if !done {
		if have, err := s.Has(mb, blob); err != nil {
			return Released{}, err
		} else if !have && !h.Fits(info.Size()) {
			return Released{}, fmt.Errorf("%w: mailbox %s", ErrOverQuota, mb.ID)
		}
		f, err := s.fs.Open(p)
		if err != nil {
			return Released{}, fmt.Errorf("store: %w", err)
		}
		_, err = s.Deliver(mb, blob, nil, f)
		_ = f.Close()
		if err != nil {
			return Released{}, err
		}
	}
	m, err := h.AddBlob(inbox, blob, info.ModTime(), 0, nil, releaseRef(blob))
	if err != nil {
		return Released{}, err
	}
	if err := s.removeHeld(mb, p); err != nil {
		return Released{}, err
	}
	return Released{inbox, m}, nil
}

// DeleteHeld removes a message from the mailbox's quarantine for good (M1.11 part 3): false when it holds none.
func (s *Store) DeleteHeld(mb Mailbox, blob string) (bool, error) {
	held, err := s.Quarantined(mb, blob)
	if err != nil || !held {
		return false, err
	}
	p, _ := Path(s.root, Loc{Kind: KindQuarantined, Mailbox: mb, Blob: blob})
	if err := s.removeHeld(mb, p); err != nil {
		return false, err
	}
	return true, nil
}

// ReadHeld reads at most max bytes from the start of a message the mailbox's quarantine holds (M6.3): enough for
// its header section, which the quarantine screen shows. ErrNotHeld when it holds none.
func (s *Store) ReadHeld(mb Mailbox, blob string, max int64) ([]byte, error) {
	if max < 1 {
		return nil, errors.New("store: ReadHeld needs a positive limit")
	}
	held, err := s.Quarantined(mb, blob)
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, ErrNotHeld
	}
	p, _ := Path(s.root, Loc{Kind: KindQuarantined, Mailbox: mb, Blob: blob})
	f, err := s.fs.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotHeld // released or removed just now
	}
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max))
	if err != nil {
		return nil, fmt.Errorf("store: read: %w", err)
	}
	return b, nil
}

func (s *Store) removeHeld(mb Mailbox, p string) error {
	s.heldMu.Lock()
	info, statErr := s.fs.Lstat(p)
	err := s.fs.Remove(p)
	switch {
	case err == nil && statErr == nil:
		s.heldChanged(mb.Tenant, -info.Size()) // #1549: the tenant's held total
	case err == nil:
		delete(s.heldBytes, mb.Tenant) // size unknown: counted again on next use
	}
	s.heldMu.Unlock()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: remove: %w", err)
	}
	if err := s.fs.SyncDir(filepath.Dir(p)); err != nil {
		return fmt.Errorf("store: sync directory: %w", err)
	}
	return nil
}
