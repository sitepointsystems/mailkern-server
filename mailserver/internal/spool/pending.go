package spool

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
)

// The reading side, for the delivery into mailboxes (docs/MAILSERVER.md, section 2, steps 3 and 4): the
// entries waiting, each one's envelope and message, and their removal once every recipient has its copy.

// ErrNoEntry is returned for an id the spool does not hold.
var ErrNoEntry = errors.New("spool: no such entry")

// Pending returns the ids of the complete entries, oldest first.
func (s *Spool) Pending() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.entries))
	for id := range s.entries {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		if c := s.entries[a].received.Compare(s.entries[b].received); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	})
	return ids
}

// Notify is signalled after every committed message, so a delivery worker need not poll; it holds at most one
// signal.
func (s *Spool) Notify() <-chan struct{} { return s.notify }

// Read returns an entry's envelope and its message, which the caller closes. The envelope is read and checked
// again from disk, so the delivery uses exactly what the replay would accept.
func (s *Spool) Read(id string) (Envelope, io.ReadSeekCloser, error) {
	s.mu.Lock()
	_, ok := s.entries[id]
	s.mu.Unlock()
	if !ok || !ValidID(id) {
		return Envelope{}, nil, ErrNoEntry
	}
	data, err := s.fs.ReadFile(s.envPath(id), MaxEnvelopeBytes)
	if err != nil {
		return Envelope{}, nil, fmt.Errorf("spool: %w", err)
	}
	env, err := ReadEnvelope(data)
	if err != nil {
		return Envelope{}, nil, err
	}
	if env.ID != id {
		return Envelope{}, nil, errors.New("spool: the envelope names another id")
	}
	f, err := s.fs.Open(s.emlPath(id))
	if err != nil {
		return Envelope{}, nil, fmt.Errorf("spool: %w", err)
	}
	rs, ok := f.(io.ReadSeekCloser)
	if !ok {
		_ = f.Close()
		return Envelope{}, nil, errors.New("spool: the message file cannot seek")
	}
	return env, rs, nil
}

// Remove drops a delivered entry: the envelope first, then the message, then the directory is fsynced. A
// crash in between leaves a message without an envelope, which the replay drops.
func (s *Spool) Remove(id string) error {
	s.mu.Lock()
	e, ok := s.entries[id]
	s.mu.Unlock()
	if !ok {
		return ErrNoEntry
	}
	if err := s.drop(id); err != nil {
		return fmt.Errorf("spool: %w", err)
	}
	if err := s.fs.SyncDir(s.cfg.Dir); err != nil {
		return fmt.Errorf("spool: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, still := s.entries[id]; still {
		delete(s.entries, id)
		s.bytes -= e.size
		s.removed++
		s.checkAlarm()
	}
	return nil
}
