// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// Linked accounts over the mailbox's own session (work item #1060; the contract is mailkern-client's
// docs/LINKED-ACCOUNTS.md): the capability urn:mailkern:params:jmap:linkedaccounts and the methods LinkedAccount/get,
// /set and /check, by which the person signed in to a mailbox lists, tests, adds, pauses, resumes and removes the
// mailbox's linked accounts (another provider's mailbox, Gmail or any IMAP and SMTP server).
//
// The control plane holds the accounts, their sealed passwords and L1's rules; this server checks the login and the
// accountId and hands each call on (LinkedAccounts), with the mailbox that signed in. So:
//
//   - The capability is on the session only when SetLinkedAccounts gave a LinkedAccounts and the control plane offers
//     it (it has a mail server to test accounts with); the session's own account is its primary account. A shared
//     mailbox never signs in, so it never has the capability, and a shared account of the session is
//     accountNotSupportedByMethod: its linked accounts are its own person's.
//   - A call's arguments may hold a password, or for LinkedAccount/signIn (#1036, Google sign-in with the person's own
//     OAuth client) a client secret. They are handed on and never logged, and no answer holds them: the control plane
//     answers the objects without them.
//   - The limit and the port policy of #1054 are the control plane's, counted per mailbox, tenant and installation; a
//     limited call is rateLimit with retryAfter in seconds.

// CapLinkedAccounts is the capability of the linked accounts, on the mailbox's own session.
const CapLinkedAccounts = "urn:mailkern:params:jmap:linkedaccounts"

// Limits of the linked accounts' calls: the capability is asked again after linkedCapFresh, or linkedCapRetry after
// it could not be asked, and one known is kept linkedCapStale while it cannot be; a call may take linkedCallTimeout
// (a test logs in to two servers within 25 seconds), and its arguments maxLinkedArgs (the control plane takes 16 KiB).
const (
	linkedCapFresh    = 5 * time.Minute
	linkedCapRetry    = 30 * time.Second
	linkedCapStale    = time.Hour
	linkedCapTimeout  = 3 * time.Second
	linkedCallTimeout = 50 * time.Second
	maxLinkedArgs     = 14 << 10
)

// LinkedAccounts holds the mailboxes' linked accounts: the control plane, adapted by the daemon.
type LinkedAccounts interface {
	// Capability is the capability as the primary account's accountCapabilities carry it; ErrLinkedNotOffered when
	// this installation offers none.
	Capability(ctx context.Context) (json.RawMessage, error)
	// Call runs one LinkedAccount method of acc's own person with the arguments; a *Refused when the mailbox may
	// not link accounts.
	Call(ctx context.Context, acc Account, method string, args json.RawMessage) (LinkedAnswer, error)
}

// ErrLinkedNotOffered: this installation offers no linked accounts.
var ErrLinkedNotOffered = errors.New("jmapd: linked accounts are not offered")

// LinkedAnswer is a call's response arguments, or its method error.
type LinkedAnswer struct {
	Response json.RawMessage
	Error    *LinkedError
}

// LinkedError is a method error of a linked accounts call.
type LinkedError struct {
	Type        string
	Description string
	Properties  []string
	RetryAfter  int
}

// linkedCap is the capability as last asked.
type linkedCap struct {
	mu      sync.Mutex
	value   json.RawMessage
	offered bool
	at      time.Time // when it was last known
	next    time.Time // when to ask again
}

// SetLinkedAccounts turns the linked accounts on (#1060). Call it before Handler.
func (s *Server) SetLinkedAccounts(l LinkedAccounts) {
	s.linked = l
	s.linkedCap = &linkedCap{}
}

// linkedCapability is the capability to offer, and whether to offer it: asked at most every five minutes; while it
// cannot be asked, the one known is kept for an hour, and none is offered before one is known.
func (s *Server) linkedCapability(ctx context.Context) (json.RawMessage, bool) {
	if s.linked == nil {
		return nil, false
	}
	lc := s.linkedCap
	lc.mu.Lock()
	defer lc.mu.Unlock()
	now := s.now()
	if now.Before(lc.next) {
		return lc.value, lc.offered
	}
	cctx, cancel := context.WithTimeout(ctx, linkedCapTimeout)
	v, err := s.linked.Capability(cctx)
	cancel()
	switch {
	case err == nil:
		lc.value, lc.offered, lc.at, lc.next = v, true, now, now.Add(linkedCapFresh)
	case errors.Is(err, ErrLinkedNotOffered):
		lc.value, lc.offered, lc.next = nil, false, now.Add(linkedCapFresh)
	default:
		s.log.Warn("jmap linked accounts capability could not be asked", "error", err.Error())
		if lc.offered && now.Sub(lc.at) > linkedCapStale {
			lc.value, lc.offered = nil, false
		}
		lc.next = now.Add(linkedCapRetry)
	}
	return lc.value, lc.offered
}

// linkedMethod is one of the LinkedAccount methods: the session's own account only, handed on to the control plane.
func linkedMethod(name string) func(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return func(c *call, args map[string]json.RawMessage) (any, *methodError) {
		s := c.srv
		if s.linked == nil {
			return nil, &methodError{Type: "unknownMethod"}
		}
		var acct string
		if raw, ok := args["accountId"]; !ok || json.Unmarshal(raw, &acct) != nil {
			return nil, &methodError{Type: "invalidArguments", Description: "accountId is required."}
		}
		if acct != accountID(c.account.Mailbox) {
			if s.sharedAccount(c.account, acct) != nil {
				return nil, &methodError{Type: "accountNotSupportedByMethod", Description: "Linked accounts are the signed-in mailbox's own: use its own account."}
			}
			return nil, &methodError{Type: "accountNotFound"}
		}
		if name == "LinkedAccount/set" {
			if e := c.linkedCreationRefs(args); e != nil {
				return nil, e
			}
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, &methodError{Type: "serverFail"}
		}
		if len(raw) > maxLinkedArgs {
			typ := "invalidArguments"
			if name == "LinkedAccount/set" {
				typ = "requestTooLarge"
			}
			return nil, &methodError{Type: typ, Description: "The arguments are too large."}
		}
		ctx := c.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		ctx, cancel := context.WithTimeout(ctx, linkedCallTimeout)
		defer cancel()
		ans, err := s.linked.Call(ctx, c.account, name, raw)
		var refused *Refused
		switch {
		case errors.As(err, &refused):
			return nil, &methodError{Type: "forbidden", Description: "This mailbox may not link accounts."}
		case err != nil:
			// never the arguments: they may hold a password
			s.log.Warn("jmap linked accounts call failed", "method", name, "account", c.account.Address, "error", err.Error())
			return nil, &methodError{Type: "serverUnavailable", Description: "The linked accounts cannot be reached now. Try again in a minute."}
		case ans.Error != nil:
			e := ans.Error
			return nil, &methodError{Type: e.Type, Description: e.Description, Properties: e.Properties, RetryAfter: e.RetryAfter}
		}
		if name == "LinkedAccount/set" {
			c.noteLinkedCreated(ans.Response)
		}
		return ans.Response, nil
	}
}

// linkedCreationRefs puts the ids made earlier in the request for the creation ids an update or a destroy names as
// "#<creation id>" (RFC 8620, 5.3). One that is not known goes on as it is, and is notFound.
func (c *call) linkedCreationRefs(args map[string]json.RawMessage) *methodError {
	resolve := func(id string) string {
		if strings.HasPrefix(id, "#") {
			if made, ok := c.created[id[1:]]; ok {
				return made
			}
		}
		return id
	}
	if raw, ok := args["update"]; ok && !isNull(raw) {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return &methodError{Type: "invalidArguments", Description: "update is null or an object."}
		}
		out := make(map[string]json.RawMessage, len(m))
		for k, v := range m {
			out[resolve(k)] = v
		}
		args["update"], _ = json.Marshal(out)
	}
	if raw, ok := args["destroy"]; ok && !isNull(raw) {
		var ids []string
		if json.Unmarshal(raw, &ids) != nil {
			return &methodError{Type: "invalidArguments", Description: "destroy is null or a list of ids."}
		}
		for i, id := range ids {
			ids[i] = resolve(id)
		}
		args["destroy"], _ = json.Marshal(ids)
	}
	return nil
}

// noteLinkedCreated keeps the ids a LinkedAccount/set made, for later calls of the request.
func (c *call) noteLinkedCreated(resp json.RawMessage) {
	var r struct {
		Created map[string]struct {
			ID string `json:"id"`
		} `json:"created"`
	}
	if json.Unmarshal(resp, &r) != nil {
		return
	}
	for cid, made := range r.Created {
		if validID(cid) && validID(made.ID) {
			c.created[cid] = made.ID
		}
	}
}

func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }
