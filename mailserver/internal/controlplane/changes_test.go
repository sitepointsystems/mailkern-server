// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	feedTenant  = "11111111-1111-4111-8111-111111111111"
	feedMailbox = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	feedOther   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	feedTenant2 = "22222222-2222-4222-8222-222222222222"
)

// feed is a change feed served beside the fake control plane: rows by id, a head, a switch to answer out of form,
// to be down or to reset, and the cursors asked.
type feed struct {
	mu     sync.Mutex
	rows   []map[string]any
	bad    bool
	down   bool
	reset  bool
	none   bool // no feed at all: 404
	asked  []string
	served int
}

func (fd *feed) add(kind, tenant string, mailbox, domain, address any) {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	fd.rows = append(fd.rows, map[string]any{"id": len(fd.rows) + 1, "kind": kind, "tenant_store_id": tenant, "mailbox_store_id": mailbox, "domain": domain, "address": address})
}

func withFeed(t *testing.T) (*fake, *Client, *feed) {
	f, c := newFake(t)
	fd := &feed{}
	orig := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/changes" {
			orig.ServeHTTP(w, r)
			return
		}
		fd.mu.Lock()
		defer fd.mu.Unlock()
		after, limit := r.URL.Query().Get("after"), r.URL.Query().Get("limit")
		fd.asked = append(fd.asked, after)
		switch {
		case fd.none:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"not_found"}`)
			return
		case fd.down:
			w.WriteHeader(502)
			return
		case fd.bad:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"changes":[{"id":1,"kind":"mailbox.exploded","tenant_store_id":"`+feedTenant+`","mailbox_store_id":null,"domain":null,"address":null}],"next_cursor":1,"more":false,"reset":false}`)
			return
		}
		head := len(fd.rows)
		answer := map[string]any{"changes": []any{}, "next_cursor": head, "more": false, "reset": false}
		if after != "latest" {
			n, _ := strconv.Atoi(after)
			max, _ := strconv.Atoi(limit)
			switch {
			case fd.reset || n > head:
				answer["reset"] = true
				fd.reset = false
			default:
				page := []any{}
				for _, row := range fd.rows[n:] {
					if len(page) == max {
						break
					}
					page = append(page, row)
				}
				answer["changes"] = page
				answer["next_cursor"] = n + len(page)
				answer["more"] = n+len(page) < head
				fd.served += len(page)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(answer)
	})
	return f, c, fd
}

type heard struct {
	mu      sync.Mutex
	changes []Change
	resets  int
}

func (h *heard) MailChanged(c Change) { h.mu.Lock(); h.changes = append(h.changes, c); h.mu.Unlock() }
func (h *heard) MailReset()           { h.mu.Lock(); h.resets++; h.mu.Unlock() }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestDecodeChanges(t *testing.T) {
	ok := `{"changes":[{"id":5,"kind":"alias.added","tenant_store_id":"` + feedTenant + `","mailbox_store_id":"` + feedMailbox + `","domain":null,"address":"sales@mail.example.com"},` +
		`{"id":7,"kind":"domain.changed","tenant_store_id":"` + feedTenant + `","mailbox_store_id":null,"domain":"mail.example.com","address":null}],"next_cursor":7,"more":true,"reset":false}`
	p, err := DecodeChanges([]byte(ok), 4)
	if err != nil || len(p.Changes) != 2 || p.NextCursor != 7 || !p.More || p.Changes[0].Mailbox.ID != feedMailbox || p.Changes[0].Mailbox.Tenant != feedTenant || p.Changes[1].Domain != "mail.example.com" {
		t.Fatalf("%+v %v", p, err)
	}
	for name, bad := range map[string]string{
		"unknown kind":          strings.Replace(ok, "alias.added", "alias.exploded", 1),
		"id not after cursor":   strings.Replace(ok, `"id":5`, `"id":4`, 1),
		"ids not rising":        strings.Replace(ok, `"id":7`, `"id":5`, 1),
		"mailbox missing":       strings.Replace(ok, `"mailbox_store_id":"`+feedMailbox+`"`, `"mailbox_store_id":null`, 1),
		"domain where none":     strings.Replace(ok, `"domain":null,"address":"sales`, `"domain":"x.example","address":"sales`, 1),
		"upper-case address":    strings.Replace(ok, "sales@", "Sales@", 1),
		"bad store id":          strings.Replace(ok, `"tenant_store_id":"`+feedTenant+`"`, `"tenant_store_id":"../../etc"`, 1),
		"cursor not the last":   strings.Replace(ok, `"next_cursor":7`, `"next_cursor":9`, 1),
		"unknown field":         strings.Replace(ok, `"reset":false`, `"reset":false,"extra":1`, 1),
		"no reset":              strings.Replace(ok, `,"reset":false`, ``, 1),
		"reset with changes":    strings.Replace(ok, `"reset":false`, `"reset":true`, 1),
		"cursor moves, nothing": `{"changes":[],"next_cursor":9,"more":false,"reset":false}`,
		"not json":              `<html>`,
	} {
		if _, err := DecodeChanges([]byte(bad), 4); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a reset may move the cursor anywhere, latest (-1) to the head
	if p, err := DecodeChanges([]byte(`{"changes":[],"next_cursor":2,"more":false,"reset":true}`), 9); err != nil || !p.Reset {
		t.Fatal(err)
	}
	if p, err := DecodeChanges([]byte(`{"changes":[],"next_cursor":12,"more":false,"reset":false}`), -1); err != nil || p.NextCursor != 12 {
		t.Fatal(err)
	}
	var many []string
	for i := 1; i <= MaxChanges+1; i++ {
		many = append(many, fmt.Sprintf(`{"id":%d,"kind":"tenant.changed","tenant_store_id":"%s","mailbox_store_id":null,"domain":null,"address":null}`, i, feedTenant))
	}
	if _, err := DecodeChanges([]byte(`{"changes":[`+strings.Join(many, ",")+`],"next_cursor":501,"more":false,"reset":false}`), 0); err == nil {
		t.Fatal("more than 500 changes were read")
	}
}

func FuzzDecodeChanges(f *testing.F) {
	f.Add([]byte(`{"changes":[{"id":1,"kind":"tenant.changed","tenant_store_id":"`+feedTenant+`","mailbox_store_id":null,"domain":null,"address":null}],"next_cursor":1,"more":false,"reset":false}`), int64(0))
	f.Add([]byte(`{"changes":[],"next_cursor":3,"more":false,"reset":true}`), int64(-1))
	f.Fuzz(func(t *testing.T, data []byte, after int64) {
		p, err := DecodeChanges(data, after)
		if err != nil {
			return
		}
		if len(p.Changes) > MaxChanges || p.NextCursor < 0 {
			t.Fatalf("%+v", p)
		}
		last := after
		for _, c := range p.Changes {
			if _, ok := changeShape[c.Kind]; !ok || c.ID <= last {
				t.Fatalf("%+v", c)
			}
			last = c.ID
		}
	})
}

// The poller starts from latest, moves its cursor only on a good answer, pages through more, and a reset drops all.
func TestThePollerFollowsTheFeed(t *testing.T) {
	_, c, fd := withFeed(t)
	fd.add(ChangeTenantChanged, feedTenant, nil, nil, nil) // before the start: never replayed
	h := &heard{}
	p := NewPoller(c, quiet(), h)
	p.Poll(ctx)
	if s := p.Status(); s.State != "ok" || s.Cursor != 1 || fd.asked[0] != "latest" {
		t.Fatalf("%+v %v", s, fd.asked)
	}
	for range 3 {
		fd.add(ChangeMailboxCredentials, feedTenant, feedMailbox, nil, nil)
	}
	p.Poll(ctx)
	if len(h.changes) != 3 || p.Status().Cursor != 4 {
		t.Fatalf("%d changes, %+v", len(h.changes), p.Status())
	}
	// a bad answer changes nothing and counts as a failure
	fd.add(ChangeSharingChanged, feedTenant, nil, nil, nil)
	fd.mu.Lock()
	fd.bad = true
	fd.mu.Unlock()
	p.Poll(ctx)
	if s := p.Status(); s.Cursor != 4 || s.Failures != 1 || s.State != "failing" || len(h.changes) != 3 {
		t.Fatalf("%+v", s)
	}
	// down, then back: the missed rows are replayed exactly once
	fd.mu.Lock()
	fd.bad, fd.down = false, true
	fd.mu.Unlock()
	p.Poll(ctx)
	fd.add(ChangeTenantChanged, feedTenant2, nil, nil, nil)
	fd.mu.Lock()
	fd.down = false
	fd.mu.Unlock()
	p.Poll(ctx)
	if s := p.Status(); s.Cursor != 6 || s.State != "ok" || len(h.changes) != 5 || h.changes[3].Kind != ChangeSharingChanged || h.changes[4].Tenant != feedTenant2 {
		t.Fatalf("%+v %+v", s, h.changes)
	}
	// a reset drops everything and goes on from the head
	if _, err := c.Recipient(ctx, "one@mail.example.com"); err != nil {
		t.Fatal(err)
	}
	fd.mu.Lock()
	fd.reset = true
	fd.mu.Unlock()
	p.Poll(ctx)
	if c.recipients.len() != 0 || h.resets != 1 || p.Status().Resets != 1 {
		t.Fatalf("%d entries, %d resets", c.recipients.len(), h.resets)
	}
	// a restart starts from latest again: nothing in memory can be stale
	p2 := NewPoller(c, quiet())
	p2.Poll(ctx)
	if fd.asked[len(fd.asked)-1] != "latest" || p2.Status().Cursor != 6 {
		t.Fatalf("%v", fd.asked)
	}
}

func TestThePollerPagesThroughMore(t *testing.T) {
	_, c, fd := withFeed(t)
	p := NewPoller(c, quiet())
	p.Poll(ctx)
	for range MaxChanges*2 + 3 {
		fd.add(ChangeTenantChanged, feedTenant, nil, nil, nil)
	}
	p.Poll(ctx)
	if s := p.Status(); s.Cursor != MaxChanges*2+3 || s.Applied != MaxChanges*2+3 {
		t.Fatalf("%+v", s)
	}
}

func TestNoFeedIsNotAFailure(t *testing.T) {
	_, c, fd := withFeed(t)
	fd.none = true
	p := NewPoller(c, quiet())
	p.Poll(ctx)
	if s := p.Status(); s.State != "no_feed" || s.Failures != 0 || s.Behind {
		t.Fatalf("%+v", s)
	}
}

// The drops (S4): after mailbox.credentials the next login asks the control plane again within one poll, with no
// wait for the 5 minutes; another mailbox's entries stay; tenant.changed drops every cache of that tenant only.
func TestAChangeDropsExactlyWhatItNames(t *testing.T) {
	f, c, fd := withFeed(t)
	p := NewPoller(c, quiet())
	p.Poll(ctx)
	login := func() {
		t.Helper()
		if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "imap", ""); err != nil {
			t.Fatal(err)
		}
	}
	login()
	login()
	if f.count("POST /internal/v1/auth") != 1 {
		t.Fatal("not cached")
	}
	// another mailbox's change: nothing of this one goes
	fd.add(ChangeMailboxCredentials, feedTenant, feedOther, nil, nil)
	p.Poll(ctx)
	login()
	if f.count("POST /internal/v1/auth") != 1 {
		t.Fatal("another mailbox's change dropped this login")
	}
	fd.add(ChangeMailboxCredentials, feedTenant, feedMailbox, nil, nil)
	p.Poll(ctx)
	login()
	if f.count("POST /internal/v1/auth") != 2 {
		t.Fatal("the login was not asked again after its credentials changed")
	}

	// recipients: a mailbox change drops its answer and its aliases'; another tenant's change does not
	c.Recipient(ctx, "one@mail.example.com")
	c.Recipient(ctx, "nobody@mail.example.com") // a negative answer
	c.Domain(ctx, "mail.example.com")
	fd.add(ChangeTenantChanged, feedTenant2, nil, nil, nil)
	p.Poll(ctx)
	if c.recipients.len() != 2 || c.domains.len() != 1 || c.auth.len() != 1 {
		t.Fatalf("another tenant's change dropped entries: %d %d %d", c.recipients.len(), c.domains.len(), c.auth.len())
	}
	fd.add(ChangeMailboxAccess, feedTenant, feedMailbox, nil, nil)
	p.Poll(ctx)
	if _, ok := c.recipients.get("one@mail.example.com"); ok || c.auth.len() != 0 {
		t.Fatal("mailbox.access kept the mailbox's answers")
	}
	// a new mailbox or alias drops the negative answer for its address
	fd.add(ChangeAliasAdded, feedTenant, feedMailbox, nil, "nobody@mail.example.com")
	p.Poll(ctx)
	if _, ok := c.recipients.get("nobody@mail.example.com"); ok {
		t.Fatal("the negative answer stayed after alias.added")
	}
	// tenant.changed: every answer of the tenant, in every cache
	login()
	c.Recipient(ctx, "one@mail.example.com")
	fd.add(ChangeTenantChanged, feedTenant, nil, nil, nil)
	p.Poll(ctx)
	if c.recipients.len() != 0 || c.auth.len() != 0 || c.domains.len() != 0 {
		t.Fatalf("tenant.changed kept entries: %d %d %d", c.recipients.len(), c.auth.len(), c.domains.len())
	}
	// domain.changed: the domain and everything in it; dkim.changed: the keys
	c.Recipient(ctx, "nobody@mail.example.com")
	c.Domain(ctx, "mail.example.com")
	c.DKIMKeys(ctx, "mail.example.com")
	fd.add(ChangeDKIMChanged, feedTenant, nil, "mail.example.com", nil)
	p.Poll(ctx)
	if c.dkim.len() != 0 || c.domains.len() != 1 {
		t.Fatal("dkim.changed dropped the wrong entries")
	}
	fd.add(ChangeDomainChanged, feedTenant, nil, "mail.example.com", nil)
	p.Poll(ctx)
	if c.domains.len() != 0 || c.recipients.len() != 0 {
		t.Fatal("domain.changed kept the domain's answers")
	}
}

// A feed outage keeps today's stale answers: the feed only ever drops entries earlier (C1).
func TestAFeedOutageKeepsTheStaleWindow(t *testing.T) {
	f, c, fd := withFeed(t)
	p := NewPoller(c, quiet())
	p.Poll(ctx)
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "imap", ""); err != nil {
		t.Fatal(err)
	}
	fd.mu.Lock()
	fd.down = true
	fd.mu.Unlock()
	f.setDown(true)
	p.Poll(ctx)
	f.advance(30 * 60e9)
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "imap", ""); err != nil {
		t.Fatalf("the stale login is gone while the feed is down: %v", err)
	}
}

func TestTheTaggedCacheKeepsItsIndexTidy(t *testing.T) {
	c := newTaggedCache(2, mailboxTags(true))
	put := func(addr, mailbox string) {
		var m Mailbox
		m.Store.Tenant, m.Store.ID, m.Address = feedTenant, mailbox, addr
		c.put(addr, entry[Mailbox]{val: m})
	}
	put("a@x.example", feedMailbox)
	put("b@x.example", feedOther)
	put("c@x.example", feedOther) // pushes one out
	put("c@x.example", feedMailbox)
	if c.len() != 2 {
		t.Fatal(c.len())
	}
	if n := c.dropTag(tagMailbox + feedOther); n > 1 {
		t.Fatalf("%d dropped", n)
	}
	c.dropTag(tagTenant + feedTenant)
	if c.len() != 0 || len(c.idx) != 0 || len(c.of) != 0 {
		t.Fatalf("left: %d %v %v", c.len(), c.idx, c.of)
	}
}
