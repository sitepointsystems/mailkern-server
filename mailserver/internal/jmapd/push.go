// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Push to devices (work item #689; RFC 8620, 7.2): PushSubscription/get and PushSubscription/set, and the
// dispatcher that sends a StateChange to each verified subscription when a state it watches changes. The event
// source (eventsource.go) stays: a page that is open uses it; a push subscription reaches the browser (or, later,
// a phone) when no page is.
//
//   - The transport is a push.Transport (SetPush): web push for browsers (package webpush) now; APNs and FCM later
//     behind the same interface. Without SetPush the methods still answer, and a create is refused (forbidden).
//   - A subscription belongs to the mailbox (not to one password): every login of the mailbox sees and manages
//     them. They are kept in the mailbox's "push" setting, so they are backed up and removed with the mailbox.
//   - The handshake: a create sends a PushVerification with a new random code to the URL at once; nothing else
//     is pushed until the client sets verificationCode to that code (a wrong code is invalidProperties). The
//     code is never shown by /get before it was set, so a client that cannot read the push messages cannot
//     verify, and the server cannot be made to post to a URL whose owner did not ask for it more than once.
//   - url, keys and deviceClientId are fixed at create; url and keys are never returned (RFC 8620). types is null
//     (all types) or a list; names this server does not push are kept and ignored.
//   - expires is at most maxPushExpiry ahead, and that when the client gives none or more; the server's value is
//     returned in created and updated. A client keeps a subscription by updating expires.
//   - Clean-up: an expired subscription, and one not verified within pushVerifyTime, is dropped whenever the
//     account's subscriptions are read (its next change or PushSubscription call); one whose push service says
//     it is gone (404, 410) or refuses it (another 4xx) is dropped at once; one that fails maxPushFailures times
//     in a row (network, 5xx, 429), with waits that grow from 30 seconds to an hour, is dropped then.
//   - Limits: maxPushSubscriptions per account; maxPushCreatesPerHour creates per account (each posts to a URL
//     the client chose); a StateChange to one subscription at most every pushInterval (changes in between become
//     one message, with the newest states); maxPushSending messages in flight in all; a service's Retry-After is
//     honoured. The push service's own Topic header ("state") lets it replace a message a device has not
//     fetched yet.
//   - The StateChange carries the account id and state strings only, never a subject or an address; web push
//     encrypts it for the browser.
//   - Logged: a create, a verification, a destroy and a drop, with the account and the subscription id; never
//     the URL (it is a bearer address at the push service) or the keys.

const (
	pushSetting           = "push"
	maxPushSubscriptions  = 16
	maxPushCreatesPerHour = 10
	maxPushExpiry         = 30 * 24 * time.Hour
	pushVerifyTime        = time.Hour
	pushInterval          = 5 * time.Second
	pushTTL               = 24 * time.Hour
	pushVerifyTTL         = time.Hour
	maxPushSending        = 32
	maxPushFailures       = 10
	maxPushBackoff        = time.Hour
	maxPushTypes          = 64
	maxDeviceClientID     = 255
	maxPushURL            = 2048
	maxPushKey            = 128 // base64url characters of p256dh or auth
)

var pushSubscriptionProperties = []string{"id", "deviceClientId", "verificationCode", "expires", "types"}

// pushSub is one subscription as stored.
type pushSub struct {
	ID             string    `json:"id"`
	DeviceClientID string    `json:"deviceClientId"`
	URL            string    `json:"url"`
	P256DH         string    `json:"p256dh,omitempty"`
	Auth           string    `json:"auth,omitempty"`
	Code           string    `json:"code"` // the verification code sent
	Verified       bool      `json:"verified"`
	Expires        time.Time `json:"expires"`
	Types          []string  `json:"types"` // nil: every type
	Created        time.Time `json:"created"`
}

// pushAccountInfo is the account as the dispatcher needs it for the states (the identities depend on the aliases),
// from the last request that wrote the setting.
type pushAccountInfo struct {
	Address string   `json:"address"`
	Aliases []string `json:"aliases,omitempty"`
	Tenant  string   `json:"tenant,omitempty"`
}

type pushFile struct {
	Version       int             `json:"version"`
	Account       pushAccountInfo `json:"account"`
	Subscriptions []pushSub       `json:"subscriptions"`
}

// target is the subscription as a transport sees it; mb is the account it belongs to.
func (p pushSub) target(mb store.Mailbox) (push.Subscription, error) {
	sub := push.Subscription{URL: p.URL, Owner: accountID(mb)}
	var err error
	if p.P256DH != "" {
		if sub.P256DH, err = decodeB64URL(p.P256DH); err != nil {
			return sub, err
		}
	}
	if p.Auth != "" {
		if sub.Auth, err = decodeB64URL(p.Auth); err != nil {
			return sub, err
		}
	}
	return sub, nil
}

func decodeB64URL(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func (p pushSub) object() map[string]any {
	var code any
	if p.Verified {
		code = p.Code
	}
	var types any
	if p.Types != nil {
		types = p.Types
	}
	return map[string]any{"id": p.ID, "deviceClientId": p.DeviceClientID, "verificationCode": code,
		"expires": p.Expires.UTC().Format(time.RFC3339), "types": types}
}

// watched are the types a subscription is pushed, of those the server pushes.
func (p pushSub) watched() []string {
	if p.Types == nil {
		return pushTypes
	}
	var out []string
	for _, t := range pushTypes {
		if slices.Contains(p.Types, t) {
			out = append(out, t)
		}
	}
	return out
}

// pusher sends the StateChanges.
type pusher struct {
	s        *Server
	t        push.Transport
	appKey   string
	interval atomic.Int64 // a time.Duration; tests shorten it
	backoff  atomic.Int64 // the first wait after a failure, a time.Duration; tests shorten it
	nowFn    atomic.Pointer[func() time.Time]
	sem      chan struct{}
	wake     chan struct{}
	fileMu   sync.Mutex // one read-modify-write of a push setting at a time

	mu       sync.Mutex
	ctx      context.Context
	dirty    map[store.Mailbox]bool
	accounts map[store.Mailbox]Account
	subs     map[string]*pushRuntime
	creates  map[store.Mailbox][]time.Time
}

// pushRuntime is what the dispatcher remembers of a subscription between messages.
type pushRuntime struct {
	last     accountStates // the states last sent, by account (nil: none since the server started)
	next     time.Time     // no message before
	failures int
	busy     bool // a message is on its way
	again    bool // a change came while it was
	timer    bool // a wake-up is set for next
}

// SetPush turns push subscriptions on, with the transport for their messages and the key a browser subscribes
// with (the VAPID public key, base64url; "" when the transport needs none). Call it before Handler.
func (s *Server) SetPush(t push.Transport, applicationServerKey string) {
	if t == nil {
		return
	}
	p := &pusher{s: s, t: t, appKey: applicationServerKey,
		sem: make(chan struct{}, maxPushSending), wake: make(chan struct{}, 1), ctx: context.Background(),
		dirty: map[store.Mailbox]bool{}, accounts: map[store.Mailbox]Account{}, subs: map[string]*pushRuntime{},
		creates: map[store.Mailbox][]time.Time{}}
	p.interval.Store(int64(pushInterval))
	p.backoff.Store(int64(30 * time.Second))
	p.setNow(s.now)
	s.push = p
	s.hub.onSignal = p.changed
}

func (p *pusher) setNow(f func() time.Time) { p.nowFn.Store(&f) }

func (p *pusher) clock() time.Time { return (*p.nowFn.Load())() }

// CapPush is Mailkern's capability that tells a client the key to subscribe with: the session's "capabilities"
// holds {"applicationServerKey": "<base64url>"} when push is on.
const CapPush = "https://mailkern.com/jmap/push"

// RunPush sends the StateChanges until ctx ends. Serve runs it; a caller that serves Handler itself runs it too.
func (s *Server) RunPush(ctx context.Context) {
	if s.push != nil {
		s.push.run(ctx)
	}
}

func (p *pusher) run(ctx context.Context) {
	p.mu.Lock()
	p.ctx = ctx
	p.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		}
		p.mu.Lock()
		dirty := p.dirty
		p.dirty = map[store.Mailbox]bool{}
		p.mu.Unlock()
		// A change of a mailbox is a change of the shared accounts of those it shares with (shared.go): their
		// subscriptions are looked at too, and send only what they may see.
		if p.s.sharing != nil {
			var viewers []store.Mailbox
			for mb := range dirty {
				viewers = append(viewers, p.s.sharing.Viewers(mb)...)
			}
			for _, v := range viewers {
				dirty[v] = true
			}
		}
		for mb := range dirty {
			if ctx.Err() != nil {
				return
			}
			p.dispatch(ctx, mb)
		}
	}
}

// changed marks an account for the dispatcher. It never blocks.
func (p *pusher) changed(mb store.Mailbox) {
	p.mu.Lock()
	p.dirty[mb] = true
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// seen remembers the account of a request, for the states of later pushes.
func (p *pusher) seen(acc Account) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.accounts) >= 100000 {
		clear(p.accounts) // the file holds a copy; this is a cache
	}
	p.accounts[acc.Mailbox] = acc
}

// load reads an account's subscriptions and drops the expired and the stale unverified ones (writing the
// setting back when it dropped any). The caller holds fileMu.
func (p *pusher) load(mb store.Mailbox) (pushFile, error) {
	var f pushFile
	if p.s.store == nil {
		return f, errors.New("jmapd: the mail store is not available")
	}
	data, err := p.s.store.ReadSetting(mb, pushSetting)
	if errors.Is(err, fs.ErrNotExist) {
		return pushFile{Version: 1}, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &f)
	}
	if err != nil {
		p.s.log.Warn("jmap push subscriptions unreadable", "account", accountID(mb), "error", err.Error())
		return pushFile{Version: 1}, nil // the next write replaces it
	}
	now := p.clock()
	kept := f.Subscriptions[:0]
	var dropped []string
	for _, sub := range f.Subscriptions {
		if !now.Before(sub.Expires) || !sub.Verified && now.Sub(sub.Created) > pushVerifyTime {
			dropped = append(dropped, sub.ID)
			continue
		}
		kept = append(kept, sub)
	}
	f.Subscriptions = kept
	if len(dropped) > 0 {
		if err := p.save(mb, f, nil); err != nil {
			return f, err
		}
		for _, id := range dropped {
			p.forget(id)
			p.s.log.Info("jmap push subscription dropped", "account", accountID(mb), "subscription", id, "reason", "expired")
		}
	}
	return f, nil
}

// save writes an account's subscriptions; acc, when given, replaces the account copy. The caller holds fileMu.
func (p *pusher) save(mb store.Mailbox, f pushFile, acc *Account) error {
	f.Version = 1
	if acc != nil {
		f.Account = pushAccountInfo{Address: acc.Address, Aliases: acc.Aliases, Tenant: acc.Tenant}
	}
	if f.Subscriptions == nil {
		f.Subscriptions = []pushSub{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(f); err != nil {
		return err
	}
	return p.s.store.WriteSetting(mb, pushSetting, buf.Bytes())
}

func (p *pusher) forget(id string) {
	p.mu.Lock()
	delete(p.subs, id)
	p.mu.Unlock()
}

// drop removes one subscription, for the reason given (logged).
func (p *pusher) drop(mb store.Mailbox, id, reason string) {
	p.fileMu.Lock()
	defer p.fileMu.Unlock()
	p.forget(id)
	f, err := p.load(mb)
	if err != nil {
		return
	}
	i := slices.IndexFunc(f.Subscriptions, func(s pushSub) bool { return s.ID == id })
	if i < 0 {
		return
	}
	f.Subscriptions = slices.Delete(f.Subscriptions, i, i+1)
	if err := p.save(mb, f, nil); err != nil {
		p.s.log.Error("jmap push subscription could not be dropped", "account", accountID(mb), "subscription", id, "error", err.Error())
		return
	}
	p.s.log.Info("jmap push subscription dropped", "account", accountID(mb), "subscription", id, "reason", reason)
}

// dispatch sends a StateChange to each verified subscription of the account whose states changed.
func (p *pusher) dispatch(ctx context.Context, mb store.Mailbox) {
	p.fileMu.Lock()
	f, err := p.load(mb)
	p.fileMu.Unlock()
	if err != nil || len(f.Subscriptions) == 0 {
		return
	}
	p.mu.Lock()
	acc, ok := p.accounts[mb]
	p.mu.Unlock()
	if !ok {
		acc = Account{Address: f.Account.Address, Aliases: f.Account.Aliases, Tenant: f.Account.Tenant, Mailbox: mb}
	}
	states := map[string]accountStates{} // by the joined type list
	for _, sub := range f.Subscriptions {
		if !sub.Verified {
			continue
		}
		types := sub.watched()
		if len(types) == 0 {
			continue
		}
		key := strings.Join(types, ",")
		now, ok := states[key]
		if !ok {
			now = p.s.pushStates(acc, types)
			states[key] = now
		}
		p.consider(ctx, mb, sub, now)
	}
}

// consider sends one subscription its changes, unless it is busy or must wait.
func (p *pusher) consider(ctx context.Context, mb store.Mailbox, sub pushSub, now accountStates) {
	p.mu.Lock()
	rt := p.subs[sub.ID]
	if rt == nil {
		rt = &pushRuntime{}
		p.subs[sub.ID] = rt
	}
	if rt.busy {
		rt.again = true
		p.mu.Unlock()
		return
	}
	changed := changedStates(rt.last, now)
	if len(changed) == 0 {
		p.mu.Unlock()
		return
	}
	if wait := rt.next.Sub(p.clock()); wait > 0 {
		if !rt.timer {
			rt.timer = true
			time.AfterFunc(wait, func() {
				p.mu.Lock()
				rt.timer = false
				p.mu.Unlock()
				p.changed(mb)
			})
		}
		p.mu.Unlock()
		return
	}
	rt.busy = true
	rt.next = p.clock().Add(time.Duration(p.interval.Load()))
	p.mu.Unlock()

	body, _ := json.Marshal(map[string]any{"@type": "StateChange", "changed": changed})
	go func() {
		err := p.send(ctx, mb, sub, push.Message{Body: body, TTL: pushTTL, Urgency: push.UrgencyNormal, Topic: "state"})
		p.mu.Lock()
		rt.busy = false
		again := rt.again
		rt.again = false
		var drop string
		var rl *push.RetryLater
		switch {
		case err == nil:
			rt.last = now
			rt.failures = 0
		case errors.Is(err, push.ErrGone):
			drop = "gone"
		case errors.Is(err, push.ErrRefused), errors.Is(err, push.ErrNoTransport):
			drop = "refused"
		default:
			rt.failures++
			wait := min(time.Duration(p.backoff.Load())<<min(rt.failures-1, 20), maxPushBackoff)
			if errors.As(err, &rl) {
				wait = max(wait, rl.After)
			}
			rt.next = p.clock().Add(wait)
			again = true
			if rt.failures >= maxPushFailures {
				drop = "failing"
			}
		}
		p.mu.Unlock()
		if err != nil {
			p.s.log.Info("jmap push not sent", "account", accountID(mb), "subscription", sub.ID, "error", err.Error())
		}
		if drop != "" {
			p.drop(mb, sub.ID, drop)
			return
		}
		if again {
			p.changed(mb)
		}
	}()
}

// send sends one message within the limit of messages in flight.
func (p *pusher) send(ctx context.Context, mb store.Mailbox, sub pushSub, msg push.Message) error {
	target, err := sub.target(mb)
	if err != nil {
		return push.ErrRefused
	}
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-p.sem }()
	return p.t.Send(ctx, target, msg)
}

// verify sends the PushVerification of a new subscription, trying three times over about half a minute.
func (p *pusher) verify(mb store.Mailbox, sub pushSub) {
	p.mu.Lock()
	ctx := p.ctx
	p.mu.Unlock()
	body, _ := json.Marshal(map[string]any{"@type": "PushVerification", "pushSubscriptionId": sub.ID, "verificationCode": sub.Code})
	go func() {
		wait := time.Duration(p.backoff.Load()) / 6
		for attempt := 1; ; attempt++ {
			err := p.send(ctx, mb, sub, push.Message{Body: body, TTL: pushVerifyTTL, Urgency: push.UrgencyHigh})
			switch {
			case err == nil:
				return
			case errors.Is(err, push.ErrGone), errors.Is(err, push.ErrRefused), errors.Is(err, push.ErrNoTransport), attempt == 3:
				p.s.log.Info("jmap push verification not sent", "account", accountID(mb), "subscription", sub.ID, "error", err.Error())
				p.drop(mb, sub.ID, "verification not delivered")
				return
			}
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return
			}
			wait *= 6
		}
	}()
}

// allowCreate counts a create against the account's hourly limit.
func (p *pusher) allowCreate(mb store.Mailbox) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock()
	list := p.creates[mb][:0]
	for _, t := range p.creates[mb] {
		if now.Sub(t) < time.Hour {
			list = append(list, t)
		}
	}
	if len(list) >= maxPushCreatesPerHour {
		p.creates[mb] = list
		return false
	}
	if len(p.creates) >= 100000 {
		clear(p.creates)
	}
	p.creates[mb] = append(list, now)
	return true
}

// ---- The methods ----

func pushSubscriptionGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, pushSubscriptionProperties, "PushSubscription")
	if e != nil {
		return nil, e
	}
	if a.IDs != nil && len(*a.IDs) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge"}
	}
	list, notFound := []map[string]any{}, []string{}
	var subs []pushSub
	if p := c.srv.push; p != nil && c.srv.store != nil {
		p.fileMu.Lock()
		f, err := p.load(c.account.Mailbox)
		p.fileMu.Unlock()
		if err != nil {
			return nil, c.storeFailed(err)
		}
		subs = f.Subscriptions
	}
	if a.IDs == nil {
		for _, s := range subs {
			list = append(list, only(s.object(), props))
		}
	} else {
		seen := map[string]bool{}
		for _, id := range *a.IDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			i := slices.IndexFunc(subs, func(s pushSub) bool { return s.ID == id })
			if i < 0 {
				notFound = append(notFound, id)
				continue
			}
			list = append(list, only(subs[i].object(), props))
		}
	}
	return map[string]any{"list": list, "notFound": notFound}, nil
}

func pushSubscriptionSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		Create  map[string]map[string]json.RawMessage `json:"create"`
		Update  map[string]map[string]json.RawMessage `json:"update"`
		Destroy []string                              `json:"destroy"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	p := c.srv.push
	created, updated, destroyed := map[string]any{}, map[string]any{}, []string{}
	notCreated, notUpdated, notDestroyed := map[string]setError{}, map[string]setError{}, map[string]setError{}
	if p == nil || c.srv.store == nil {
		off := setError{Type: "forbidden", Description: "Push is not set up on this server; use the event source."}
		for cid := range a.Create {
			notCreated[cid] = off
		}
		for id := range a.Update {
			notUpdated[id] = setError{Type: "notFound"}
		}
		for _, id := range a.Destroy {
			notDestroyed[id] = setError{Type: "notFound"}
		}
		return pushSetResult(created, updated, destroyed, notCreated, notUpdated, notDestroyed), nil
	}
	mb := c.account.Mailbox
	p.fileMu.Lock()
	defer p.fileMu.Unlock()
	f, err := p.load(mb)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	now := p.clock()
	var toVerify []pushSub
	var verified []pushSub
	dirty := false

	cids := make([]string, 0, len(a.Create))
	for cid := range a.Create {
		cids = append(cids, cid)
	}
	sort.Strings(cids)
	for _, cid := range cids {
		sub, se := p.newSubscription(mb, a.Create[cid], now)
		switch {
		case se != nil:
			notCreated[cid] = *se
			continue
		case len(f.Subscriptions) >= maxPushSubscriptions:
			notCreated[cid] = setError{Type: "overQuota", Description: "This account has the most push subscriptions it may have; destroy one first."}
			continue
		case !p.allowCreate(mb):
			notCreated[cid] = setError{Type: "rateLimit", Description: "Too many push subscriptions were made in the last hour."}
			continue
		}
		f.Subscriptions = append(f.Subscriptions, sub)
		c.created[cid] = sub.ID
		created[cid] = map[string]any{"id": sub.ID, "expires": sub.Expires.UTC().Format(time.RFC3339)}
		toVerify = append(toVerify, sub)
		dirty = true
	}

	ids := make([]string, 0, len(a.Update))
	for id := range a.Update {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, ref := range ids {
		id, ok := c.resolveID(ref)
		i := slices.IndexFunc(f.Subscriptions, func(s pushSub) bool { return s.ID == id })
		if !ok || i < 0 {
			notUpdated[ref] = setError{Type: "notFound"}
			continue
		}
		next, server, se := patchPushSubscription(f.Subscriptions[i], a.Update[ref], now)
		if se != nil {
			notUpdated[ref] = *se
			continue
		}
		if next.Verified && !f.Subscriptions[i].Verified {
			verified = append(verified, next)
		}
		f.Subscriptions[i] = next
		updated[ref] = orNil(server)
		dirty = true
	}

	for _, ref := range a.Destroy {
		id, ok := c.resolveID(ref)
		i := slices.IndexFunc(f.Subscriptions, func(s pushSub) bool { return s.ID == id })
		if !ok || i < 0 {
			notDestroyed[ref] = setError{Type: "notFound"}
			continue
		}
		f.Subscriptions = slices.Delete(f.Subscriptions, i, i+1)
		destroyed = append(destroyed, ref)
		p.forget(id)
		c.srv.log.Info("jmap push subscription destroyed", "account", c.account.Address, "tenant", c.account.Tenant, "subscription", id)
		dirty = true
	}

	if dirty {
		if err := p.save(mb, f, &c.account); err != nil {
			return nil, c.storeFailed(err)
		}
	}
	for _, sub := range toVerify {
		c.srv.log.Info("jmap push subscription created", "account", c.account.Address, "tenant", c.account.Tenant, "subscription", sub.ID)
		p.verify(mb, sub)
	}
	for _, sub := range verified {
		c.srv.log.Info("jmap push subscription verified", "account", c.account.Address, "tenant", c.account.Tenant, "subscription", sub.ID)
		// From now on changes are pushed: the client fetches the states it has after verifying.
		st := c.srv.pushStates(c.account, sub.watched())
		p.mu.Lock()
		p.subs[sub.ID] = &pushRuntime{last: st}
		p.mu.Unlock()
	}
	return pushSetResult(created, updated, destroyed, notCreated, notUpdated, notDestroyed), nil
}

func pushSetResult(created, updated map[string]any, destroyed []string, notCreated, notUpdated, notDestroyed map[string]setError) map[string]any {
	var d any
	if len(destroyed) > 0 {
		d = destroyed
	}
	return map[string]any{"created": orNil(created), "updated": orNil(updated), "destroyed": d,
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed)}
}

// newSubscription checks a create and makes the subscription, with a new id and verification code.
func (p *pusher) newSubscription(mb store.Mailbox, obj map[string]json.RawMessage, now time.Time) (pushSub, *setError) {
	var bad []string
	sub := pushSub{Created: now, Expires: now.Add(maxPushExpiry)}
	for k, raw := range obj {
		switch k {
		case "deviceClientId":
			if json.Unmarshal(raw, &sub.DeviceClientID) != nil || sub.DeviceClientID == "" || len(sub.DeviceClientID) > maxDeviceClientID {
				bad = append(bad, k)
			}
		case "url":
			if json.Unmarshal(raw, &sub.URL) != nil || sub.URL == "" || len(sub.URL) > maxPushURL {
				bad = append(bad, k)
			}
		case "keys":
			if string(raw) == "null" {
				continue
			}
			var keys map[string]string
			if json.Unmarshal(raw, &keys) != nil || len(keys) != 2 || len(keys["p256dh"]) > maxPushKey || len(keys["auth"]) > maxPushKey {
				bad = append(bad, k)
				continue
			}
			pk, err1 := decodeB64URL(keys["p256dh"])
			ak, err2 := decodeB64URL(keys["auth"])
			if err1 != nil || err2 != nil || len(pk) == 0 || len(ak) == 0 {
				bad = append(bad, k)
				continue
			}
			sub.P256DH, sub.Auth = base64.RawURLEncoding.EncodeToString(pk), base64.RawURLEncoding.EncodeToString(ak)
		case "expires":
			exp, ok := pushExpires(raw, now)
			if !ok {
				bad = append(bad, k)
			}
			sub.Expires = exp
		case "types":
			types, ok := pushTypeList(raw)
			if !ok {
				bad = append(bad, k)
			}
			sub.Types = types
		case "verificationCode":
			if string(raw) != "null" {
				bad = append(bad, k)
			}
		default:
			bad = append(bad, k) // id and anything unknown
		}
	}
	if sub.DeviceClientID == "" && !slices.Contains(bad, "deviceClientId") {
		bad = append(bad, "deviceClientId")
	}
	if sub.URL == "" && !slices.Contains(bad, "url") {
		bad = append(bad, "url")
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return pushSub{}, &setError{Type: "invalidProperties", Properties: bad}
	}
	target, _ := sub.target(mb)
	if err := p.t.Check(target); err != nil {
		props := []string{"url"}
		if len(target.P256DH) > 0 || len(target.Auth) > 0 || strings.Contains(err.Error(), "key") {
			props = []string{"keys", "url"}
		}
		return pushSub{}, &setError{Type: "invalidProperties", Properties: props, Description: "This push subscription cannot be used: " + printable(err.Error(), 200) + "."}
	}
	sub.ID = "P" + randomToken(15)
	sub.Code = randomToken(18)
	return sub, nil
}

// patchPushSubscription applies an update: verificationCode, expires and types may change. It answers the
// subscription after it and the properties whose value the server chose.
func patchPushSubscription(cur pushSub, patch map[string]json.RawMessage, now time.Time) (pushSub, map[string]any, *setError) {
	next := cur
	server := map[string]any{}
	var bad []string
	for k, raw := range patch {
		switch k {
		case "verificationCode":
			var code *string
			if json.Unmarshal(raw, &code) != nil {
				bad = append(bad, k)
				continue
			}
			if code == nil {
				if cur.Verified {
					bad = append(bad, k) // a verified subscription stays verified
				}
				continue
			}
			if subtle.ConstantTimeCompare([]byte(*code), []byte(cur.Code)) != 1 {
				return cur, nil, &setError{Type: "invalidProperties", Properties: []string{"verificationCode"}, Description: "The verification code does not match the one sent."}
			}
			next.Verified = true
		case "expires":
			exp, ok := pushExpires(raw, now)
			if !ok {
				bad = append(bad, k)
				continue
			}
			next.Expires = exp
			var given *string
			_ = json.Unmarshal(raw, &given)
			if given == nil || *given != exp.UTC().Format(time.RFC3339) {
				server["expires"] = exp.UTC().Format(time.RFC3339)
			}
		case "types":
			types, ok := pushTypeList(raw)
			if !ok {
				bad = append(bad, k)
				continue
			}
			next.Types = types
		case "id", "deviceClientId", "url", "keys":
			if !sameJSON(raw, cur.object()[k]) || k == "url" || k == "keys" {
				bad = append(bad, k) // fixed at create; url and keys are never shown, so never matched
			}
		default:
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return cur, nil, &setError{Type: "invalidProperties", Properties: bad}
	}
	return next, server, nil
}

// pushExpires reads expires: null or a UTCDate in the future, cut to maxPushExpiry from now.
func pushExpires(raw json.RawMessage, now time.Time) (time.Time, bool) {
	limit := now.Add(maxPushExpiry).Truncate(time.Second)
	var s *string
	if json.Unmarshal(raw, &s) != nil {
		return time.Time{}, false
	}
	if s == nil {
		return limit, true
	}
	t, ok := utcDate(*s)
	if !ok || !t.After(now) {
		return time.Time{}, false
	}
	if t.After(limit) {
		return limit, true
	}
	return t, true
}

// pushTypeList reads types: null, or a list of type names.
func pushTypeList(raw json.RawMessage) ([]string, bool) {
	if string(raw) == "null" {
		return nil, true
	}
	var list []string
	if json.Unmarshal(raw, &list) != nil || list == nil || len(list) > maxPushTypes {
		return nil, false
	}
	out := []string{}
	for _, t := range list {
		if t == "" || len(t) > 64 || printable(t, 64) != t {
			return nil, false
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out, true
}

// pushCapability is the CapPush capability: the key a browser subscribes with.
func (s *Server) pushCapability() map[string]any {
	return map[string]any{"applicationServerKey": s.push.appKey}
}

// randomToken is n random bytes in base64url.
func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
