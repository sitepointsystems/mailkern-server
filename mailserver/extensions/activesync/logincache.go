// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"sync"
	"time"
)

// loginCache remembers right logins for a short while, like JMAP's (package jmapd): a phone polls often, and without
// it every request is a call to the control plane. An entry is keyed by an HMAC of the lower-cased name and the
// password under a key made at start, so neither is held in clear text, and only a login the control plane accepted
// (ActiveSync on, mailbox usable) is kept. A full cache drops expired entries, then any one.
type loginCache struct {
	mu   sync.Mutex
	ttl  time.Duration
	max  int
	m    map[[sha256.Size]byte]cachedLogin
	hkey []byte
}

type cachedLogin struct {
	acc Account
	at  time.Time
}

func newLoginCache(ttl time.Duration, max int) *loginCache {
	k := make([]byte, 32)
	_, _ = rand.Read(k) // crypto/rand.Read does not fail (Go 1.24 and later)
	return &loginCache{ttl: ttl, max: max, m: map[[sha256.Size]byte]cachedLogin{}, hkey: k}
}

func (c *loginCache) key(user, pass string) [sha256.Size]byte {
	m := hmac.New(sha256.New, c.hkey)
	m.Write([]byte(strings.ToLower(user)))
	m.Write([]byte{0})
	m.Write([]byte(pass))
	var out [sha256.Size]byte
	copy(out[:], m.Sum(nil))
	return out
}

func (c *loginCache) get(user, pass string, now time.Time) (Account, bool) {
	if c.ttl <= 0 {
		return Account{}, false
	}
	k := c.key(user, pass)
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok || now.Sub(e.at) >= c.ttl || now.Before(e.at) {
		delete(c.m, k)
		return Account{}, false
	}
	return e.acc, true
}

func (c *loginCache) put(user, pass string, acc Account, now time.Time) {
	if c.ttl <= 0 {
		return
	}
	k := c.key(user, pass)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= c.max {
		for key, e := range c.m {
			if now.Sub(e.at) >= c.ttl {
				delete(c.m, key)
			}
		}
		for key := range c.m {
			if len(c.m) < c.max {
				break
			}
			delete(c.m, key)
		}
	}
	c.m[k] = cachedLogin{acc: acc, at: now}
}
