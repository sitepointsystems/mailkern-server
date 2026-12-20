// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package sessions keeps the open sessions of the mailboxes (IMAP, POP3 and JMAP's event-source streams), so a
// change in the control plane's feed can end the ones it revoked (work item #1548, slice S5, decision C2): a password
// changed, an app password revoked, a mailbox paused or deleted, a protocol taken away, a tenant suspended or deleted.
//
// A session is added when its login succeeds and removed when it ends. It records how it logged in: when, and with
// which app password (by its selector, the first group, kept in clear by the control plane), or with the mailbox's
// own password. Ending a session is its protocol's own goodbye (IMAP BYE, POP3 closes, the event source ends); the
// registry only calls the function each session gave it. Nothing here holds a password.
package sessions

import (
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Info is how a session logged in.
type Info struct {
	Mailbox  store.Mailbox
	Address  string // the mailbox's address, lower case
	Protocol string // imap, pop3, jmap
	Selector string // the app password's selector, or "" for the mailbox's own password
	LoginAt  time.Time
}

// Session is one open session in the registry.
type Session struct {
	Info
	end  func()
	once sync.Once
}

// End ends the session with its protocol's goodbye, once.
func (s *Session) End() { s.once.Do(s.end) }

// Registry holds the open sessions by mailbox. It is safe for concurrent use; a nil *Registry holds nothing.
type Registry struct {
	mu sync.Mutex
	m  map[store.Mailbox]map[*Session]struct{}
}

// New makes an empty registry.
func New() *Registry { return &Registry{m: map[store.Mailbox]map[*Session]struct{}{}} }

// Add records a session; end is called (once, from another goroutine) to end it. The returned function removes it
// when the session ends by itself.
func (r *Registry) Add(info Info, end func()) (remove func()) {
	if r == nil {
		return func() {}
	}
	s := &Session{Info: info, end: end}
	r.mu.Lock()
	set := r.m[info.Mailbox]
	if set == nil {
		set = map[*Session]struct{}{}
		r.m[info.Mailbox] = set
	}
	set[s] = struct{}{}
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if set := r.m[info.Mailbox]; set != nil {
			delete(set, s)
			if len(set) == 0 {
				delete(r.m, info.Mailbox)
			}
		}
	}
}

// Of returns the open sessions of the mailboxes for which match is true.
func (r *Registry) Of(match func(store.Mailbox) bool) []*Session {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*Session
	for mb, set := range r.m {
		if !match(mb) {
			continue
		}
		for s := range set {
			out = append(out, s)
		}
	}
	return out
}

// Len is the number of open sessions.
func (r *Registry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, set := range r.m {
		n += len(set)
	}
	return n
}

// appAlphabet is the alphabet of the control plane's generated passwords (Auth\InitialPassword::PATTERN): no 0, 1,
// I, O or l.
const appAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// Selector is the selector of password when it has the form of an app password (five groups of four, joined by
// hyphens), and "" when it does not, which is the mailbox's own password. A mailbox's own password may happen to
// have that form; its sessions then count as that selector's, and end with it, which is the safe way round.
func Selector(password string) string {
	if len(password) != 24 {
		return ""
	}
	for i := 0; i < 24; i++ {
		c := password[i]
		if i%5 == 4 {
			if c != '-' {
				return ""
			}
			continue
		}
		if strings.IndexByte(appAlphabet, c) < 0 {
			return ""
		}
	}
	return password[:4]
}
