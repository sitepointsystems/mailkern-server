// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"strings"
	"sync"
	"time"
)

// seenDomains remembers when the control plane last said a domain is ours (#1553): a domain's answer, a mailbox's
// answer or "unknown_recipient" for an address in it. While the control plane does not answer, RCPT on submission
// counts a domain not seen as ours in the last hour (staleMax) as outside, so a mailbox's mail to it can wait in the
// outbound spool. It is kept apart from the answer caches because the change feed drops those to have them asked
// again, which says nothing about whether a domain is ours. It is safe for concurrent use.
type seenDomains struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (s *seenDomains) mark(domain string, now time.Time) {
	if domain == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at == nil {
		s.at = map[string]time.Time{}
	}
	if _, ok := s.at[domain]; !ok && len(s.at) >= MaxEntries {
		for d, t := range s.at {
			if now.Sub(t) >= staleMax {
				delete(s.at, d)
			}
		}
		if len(s.at) >= MaxEntries {
			clear(s.at) // forgetting only turns a later outage's RCPT for these domains into outside mail, sent at hand-over
		}
	}
	s.at[domain] = now
}

func (s *seenDomains) forget(domain string) {
	s.mu.Lock()
	delete(s.at, domain)
	s.mu.Unlock()
}

func (s *seenDomains) seen(domain string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.at[domain]
	return ok && now.Sub(t) < staleMax
}

// SeenLocal reports whether the control plane said in the last hour that domain is one of ours (#1553). The RCPT of
// a submission asks it when the control plane does not answer: a domain not seen as ours then counts as outside.
func (c *Client) SeenLocal(domain string) bool {
	return c.seen.seen(strings.ToLower(domain), c.now())
}
