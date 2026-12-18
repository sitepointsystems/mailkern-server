// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// What a linked account's sync last agreed on with the other server (sync.go), one JSON object a line in a log beside
// the pull's ledger (store.AppendImportLog), the last line of a message counting:
//
//	{"b":"<blob>","r":"<remote folder>","v":<uidvalidity>,"u":<uid>,"f":<flags>}  the message is there, with those flags
//	{"b":"<blob>","a":true,"f":<flags>}  it is in the other server's All Mail only
//	{"b":"<blob>","x":true}              the two sides have parted: nothing more is written either way
//	{"b":"<blob>","p":<unix time>}       sent from here then; to be found, or put, in Sent there
//
// A message without a line is as the pull's ledger has it: where it was pulled from, with the flags it came with. The
// log is written anew, with one line a message, once most of its lines are outdated.

type syncRecord struct {
	Blob     string     `json:"b"`
	Remote   string     `json:"r,omitempty"`
	Validity uint32     `json:"v,omitempty"`
	UID      uint32     `json:"u,omitempty"`
	Flags    store.Flag `json:"f,omitempty"`
	Archived bool       `json:"a,omitempty"`
	Parted   bool       `json:"x,omitempty"`
	Sent     int64      `json:"p,omitempty"`
}

type syncState struct {
	st  *store.Store
	mb  store.Mailbox
	key string

	mu    sync.Mutex
	recs  map[string]syncRecord
	lines int
}

func syncKey(mb store.Mailbox, origin string) string {
	sum := sha256.Sum256([]byte("mailkern linked sync v1\x00" + mb.Tenant + "\x00" + mb.ID + "\x00" + origin))
	return hex.EncodeToString(sum[:16])
}

func openSyncState(st *store.Store, mb store.Mailbox, origin string) (*syncState, error) {
	s := &syncState{st: st, mb: mb, key: syncKey(mb, origin), recs: map[string]syncRecord{}}
	data, err := st.ReadImportLog(mb, s.key)
	if err != nil {
		return nil, err
	}
	for n := 1; len(data) > 0; n++ {
		line, rest, whole := bytes.Cut(data, []byte("\n"))
		data = rest
		if !whole {
			// torn by a crash: written anew without it, so the next line does not join it
			s.lines = -1
			break
		}
		var r syncRecord
		if err := json.Unmarshal(line, &r); err != nil || !store.ValidBlobID(r.Blob) {
			return nil, fmt.Errorf("linked: the sync's log is damaged at line %d", n)
		}
		s.recs[r.Blob] = r
		s.lines++
	}
	if s.lines < 0 {
		return s, s.rewrite()
	}
	return s, nil
}

func (s *syncState) get(blob string) (syncRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[blob]
	return r, ok
}

// put keeps records, durable before it returns; one that says what is known is not written again.
func (s *syncState) put(recs ...syncRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var buf bytes.Buffer
	var fresh []syncRecord
	for _, r := range recs {
		if old, ok := s.recs[r.Blob]; ok && old == r {
			continue
		}
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		buf.Write(append(line, '\n'))
		fresh = append(fresh, r)
	}
	if len(fresh) == 0 {
		return nil
	}
	if err := s.st.AppendImportLog(s.mb, s.key, buf.Bytes()); err != nil {
		return err
	}
	for _, r := range fresh {
		s.recs[r.Blob] = r
	}
	if s.lines += len(fresh); s.lines > 2*len(s.recs)+1000 {
		return s.rewrite()
	}
	return nil
}

// rewrite writes the log anew; s.mu is held, or s is not shared yet.
func (s *syncState) rewrite() error {
	var buf bytes.Buffer
	for _, r := range s.recs {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		buf.Write(append(line, '\n'))
	}
	if err := s.st.ReplaceImportLog(s.mb, s.key, buf.Bytes()); err != nil {
		return err
	}
	s.lines = len(s.recs)
	return nil
}

// state is the sync state of an account's store mailbox, read on first use and kept while the account is listed.
func (p *Puller) state(a Account) (*syncState, error) {
	key := syncKey(a.Store, Origin(a))
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	if s := p.states[key]; s != nil {
		return s, nil
	}
	s, err := openSyncState(p.st, a.Store, Origin(a))
	if err != nil {
		return nil, err
	}
	p.states[key] = s
	return s, nil
}

func (p *Puller) forgetState(a Account) {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	delete(p.states, syncKey(a.Store, Origin(a)))
}

func (p *Puller) noteSent(a Account, blob string, at time.Time) error {
	s, err := p.state(a)
	if err != nil {
		return err
	}
	return s.put(syncRecord{Blob: blob, Sent: at.Unix()})
}

// BeforeRemoval is told of messages a rule of this installation (the retention policy) is about to remove from a store
// mailbox. In a linked account's copy that is not the person's wish for their mail at the other server: the messages
// are left as they are there. An error means they must not be removed now.
func (p *Puller) BeforeRemoval(mb store.Mailbox, msgs []store.Message) error {
	p.mu.Lock()
	a, ok := p.byStore[mb]
	listed := p.listed
	p.mu.Unlock()
	if !listed {
		return errors.New("linked: the linked accounts are not known yet")
	}
	if !ok {
		return nil
	}
	s, err := p.state(a)
	if err != nil {
		return err
	}
	recs := make([]syncRecord, len(msgs))
	for i, m := range msgs {
		recs[i] = syncRecord{Blob: m.Blob, Parted: true}
	}
	return s.put(recs...)
}
