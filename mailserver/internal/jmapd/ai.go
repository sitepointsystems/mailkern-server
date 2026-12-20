// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// AI assist over the mailbox's own session (work item #1467, plan #1433 S3): the capability urn:mailkern:params:jmap:ai
// and the methods Ai/translate, Ai/rewrite, Ai/summarize, Ai/draftReply, Ai/suggestSubject, AiSettings/get and
// AiSettings/set, by which the webmail (and the apps that wrap it) asks for a translation, a rewrite, a summary, a
// reply or a subject, and keeps the user's own switch.
//
// The control plane holds the tenant's OpenRouter key, the model, the cap, the limits, the user's switch and the
// statement they read first, and the audit; it is the only one that calls OpenRouter. This server checks the login and
// the accountId and hands each call on (AI), with the mailbox that signed in. So:
//
//   - The capability is on the session only when SetAI gave an AI and the control plane offers it for the mailbox
//     (its tenant has a key). It carries the model, its provider, the statement, the sizes, the styles, a short list
//     of languages and the user's setting. With the user's switch off it stays, so Settings keeps the switch; every
//     Ai/ method is then aiNotAvailable. It is asked again at most every aiCapFresh, and at once after AiSettings/set.
//   - Ai/translate, Ai/rewrite and Ai/suggestSubject take the text the user selected or wrote; AiSettings/* nothing
//     but the setting. Their accountId is the session's own: AI assist is its own person's, and a shared account is
//     accountNotSupportedByMethod.
//   - Ai/summarize {accountId, emailIds} and Ai/draftReply {accountId, emailId, instruction} never take text from the
//     client: this server builds it (aithread.go) from messages the session may read, with the same account rights as
//     Email/get (a shared account's readable folders only). An email it cannot read is notFound, and then nothing goes
//     to the control plane. The answer says whether the text was cut (truncated).
//   - The text is handed on and never logged, and no error holds it. The refusals are the control plane's, in its
//     words: aiNotAvailable, noticeRequired, rateLimit with retryAfter, capReached, tooLarge, providerKey, …

// CapAI is AI assist's capability, on the mailbox's own session.
const CapAI = "urn:mailkern:params:jmap:ai"

// Limits of the AI calls: the capability is asked again after aiCapFresh, or aiCapRetry after it could not be asked,
// and one known is kept aiCapStale while it cannot be, for at most aiCapCached mailboxes; a call may take aiCallTimeout
// (the model up to a minute, and the control plane its time), and its arguments maxAIArgs (the control plane takes
// 512 KiB). The built text of a summary or a reply is at most maxAIThread characters (the control plane's limit).
const (
	aiCapFresh    = time.Minute
	aiCapRetry    = 30 * time.Second
	aiCapStale    = time.Hour
	aiCapCached   = 10_000
	aiCapTimeout  = 3 * time.Second
	aiCallTimeout = 95 * time.Second
	maxAIArgs     = 480 << 10
	maxAIThread   = 60_000
)

// AI is AI assist: the control plane, adapted by the daemon.
type AI interface {
	// Capability is the capability as the mailbox's own account carries it, or nil when the mailbox's tenant offers
	// none.
	Capability(ctx context.Context, acc Account) (json.RawMessage, error)
	// Call runs one Ai/ or AiSettings/ method of acc's own person with the arguments; a *Refused when the mailbox may
	// not use AI assist.
	Call(ctx context.Context, acc Account, method string, args json.RawMessage) (LinkedAnswer, error)
}

// aiCaps is the capability as last asked, per mailbox.
type aiCaps struct {
	mu sync.Mutex
	m  map[store.Mailbox]aiCap
}

type aiCap struct {
	value   json.RawMessage
	offered bool
	at      time.Time // when it was last known
	next    time.Time // when to ask again
}

// SetAI turns AI assist on (#1467). Call it before Handler.
func (s *Server) SetAI(a AI) {
	s.ai = a
}

// aiCapability is the capability to offer the session, and whether to offer it: asked at most every minute per
// mailbox; while it cannot be asked, the one known is kept for an hour, and none is offered before one is known.
func (s *Server) aiCapability(ctx context.Context, acc Account) (json.RawMessage, bool) {
	if s.ai == nil {
		return nil, false
	}
	c := &s.aiCaps
	now := s.now()
	c.mu.Lock()
	e, known := c.m[acc.Mailbox]
	c.mu.Unlock()
	if known && now.Before(e.next) && !now.Before(e.at) {
		return e.value, e.offered
	}
	cctx, cancel := context.WithTimeout(ctx, aiCapTimeout)
	v, err := s.ai.Capability(cctx, acc)
	cancel()
	switch {
	case err == nil:
		e = aiCap{value: v, offered: v != nil, at: now, next: now.Add(aiCapFresh)}
	default:
		var refused *Refused
		if errors.As(err, &refused) {
			e = aiCap{at: now, next: now.Add(aiCapFresh)}
			break
		}
		s.log.Warn("jmap AI capability could not be asked", "account", acc.Address, "error", err.Error())
		if !known || now.Sub(e.at) > aiCapStale {
			e.value, e.offered = nil, false
		}
		e.next = now.Add(aiCapRetry)
	}
	c.mu.Lock()
	if c.m == nil || len(c.m) >= aiCapCached {
		c.m = map[store.Mailbox]aiCap{}
	}
	c.m[acc.Mailbox] = e
	c.mu.Unlock()
	return e.value, e.offered
}

// aiForget drops the capability kept for a mailbox, after its user changed the setting it carries.
func (s *Server) aiForget(mb store.Mailbox) {
	s.aiCaps.mu.Lock()
	delete(s.aiCaps.m, mb)
	s.aiCaps.mu.Unlock()
}

// aiOwnAccount checks that the call names the session's own account.
func aiOwnAccount(c *call, raw json.RawMessage, ok bool) *methodError {
	var acct string
	if !ok || json.Unmarshal(raw, &acct) != nil {
		return invalidArguments("accountId is required.")
	}
	if acct != accountID(c.account.Mailbox) {
		if c.srv.sharedAccount(c.account, acct) != nil {
			return &methodError{Type: "accountNotSupportedByMethod", Description: "AI assist is the signed-in mailbox's own: use its own account."}
		}
		return &methodError{Type: "accountNotFound"}
	}
	return nil
}

// aiTextMethod is one of the methods whose arguments go on as they are, but the accountId: Ai/translate, Ai/rewrite,
// Ai/suggestSubject, AiSettings/get and AiSettings/set.
func aiTextMethod(name string) func(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return func(c *call, args map[string]json.RawMessage) (any, *methodError) {
		if c.srv.ai == nil {
			return nil, &methodError{Type: "unknownMethod"}
		}
		raw, ok := args["accountId"]
		if e := aiOwnAccount(c, raw, ok); e != nil {
			return nil, e
		}
		rest := make(map[string]json.RawMessage, len(args))
		for k, v := range args {
			if k != "accountId" {
				rest[k] = v
			}
		}
		return c.aiHandOn(name, accountID(c.account.Mailbox), rest, nil)
	}
}

// aiSummarize is Ai/summarize {accountId, emailIds}: the text of the emails, built here, summarised.
func aiSummarize(c *call, args map[string]json.RawMessage) (any, *methodError) {
	if c.srv.ai == nil {
		return nil, &methodError{Type: "unknownMethod"}
	}
	var a struct {
		AccountID *string   `json:"accountId"`
		EmailIDs  *[]string `json:"emailIds"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.AccountID == nil {
		return nil, invalidArguments("accountId is required.")
	}
	if a.EmailIDs == nil || len(*a.EmailIDs) == 0 {
		return nil, invalidArguments("emailIds names the emails of the thread to summarise.")
	}
	if len(*a.EmailIDs) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet emails."}
	}
	text, truncated, e := c.aiThread(*a.AccountID, *a.EmailIDs)
	if e != nil {
		return nil, e
	}
	return c.aiHandOn("Ai/summarize", *a.AccountID, map[string]json.RawMessage{"text": aiJSONString(text)}, &truncated)
}

// aiDraftReply is Ai/draftReply {accountId, emailId, instruction}: a reply to the email, built here, as the user says.
func aiDraftReply(c *call, args map[string]json.RawMessage) (any, *methodError) {
	if c.srv.ai == nil {
		return nil, &methodError{Type: "unknownMethod"}
	}
	var a struct {
		AccountID   *string         `json:"accountId"`
		EmailID     *string         `json:"emailId"`
		Instruction json.RawMessage `json:"instruction"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.AccountID == nil {
		return nil, invalidArguments("accountId is required.")
	}
	if a.EmailID == nil {
		return nil, invalidArguments("emailId names the email to reply to.")
	}
	text, truncated, e := c.aiThread(*a.AccountID, []string{*a.EmailID})
	if e != nil {
		return nil, e
	}
	rest := map[string]json.RawMessage{"text": aiJSONString(text)}
	if a.Instruction != nil {
		rest["instruction"] = a.Instruction // the control plane checks it, and names it when it is wrong
	}
	return c.aiHandOn("Ai/draftReply", *a.AccountID, rest, &truncated)
}

// aiThread is the text of the emails the session may read in the account, built as aithread.go says; an email it
// cannot read is notFound, and then nothing is built.
func (c *call) aiThread(acct string, ids []string) (string, bool, *methodError) {
	m, e := c.mailAccount(&acct)
	if e != nil {
		return "", false, e
	}
	ix, err := m.index()
	if err != nil {
		return "", false, c.storeFailed(err)
	}
	var missing []string
	locs := make([]emailLoc, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		real, ok := c.resolveID(id)
		loc, there := ix.byBlob[blobOf(real)]
		if !ok || !there {
			missing = append(missing, printable(id, 100))
			continue
		}
		locs = append(locs, loc)
	}
	if missing != nil {
		return "", false, &methodError{Type: "notFound", Description: "These emails are not found: " + strings.Join(missing, ", ") + "."}
	}
	msgs := make([]threadMessage, 0, len(locs))
	for _, loc := range locs {
		tm, err := readThreadMessage(m.h, loc.msg)
		if err != nil {
			// the file went between the index and the read (an expunge), or cannot be read: not found
			return "", false, &methodError{Type: "notFound", Description: "These emails are not found: " + emailID(loc.msg.Blob) + "."}
		}
		msgs = append(msgs, tm)
	}
	text, truncated := buildThread(msgs, maxAIThread)
	return text, truncated, nil
}

// aiHandOn hands one call to the control plane, with the arguments it takes, and answers its response with the
// accountId (and truncated, for a text built here) or its method error.
func (c *call) aiHandOn(name, acct string, rest map[string]json.RawMessage, truncated *bool) (any, *methodError) {
	s := c.srv
	raw, err := json.Marshal(rest)
	if err != nil {
		return nil, &methodError{Type: "serverFail"}
	}
	if len(raw) > maxAIArgs {
		return nil, &methodError{Type: "requestTooLarge", Description: "The arguments are too large."}
	}
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, aiCallTimeout)
	defer cancel()
	ans, err := s.ai.Call(ctx, c.account, name, raw)
	var refused *Refused
	switch {
	case errors.As(err, &refused):
		return nil, &methodError{Type: "forbidden", Description: "This mailbox may not use AI assist."}
	case err != nil:
		// never the arguments: they hold the user's text
		s.log.Warn("jmap AI call failed", "method", name, "account", c.account.Address, "error", err.Error())
		return nil, &methodError{Type: "serverUnavailable", Description: "AI assist cannot be reached now. Try again in a minute."}
	case ans.Error != nil:
		e := ans.Error
		return nil, &methodError{Type: e.Type, Description: e.Description, Properties: e.Properties, RetryAfter: e.RetryAfter}
	}
	if strings.HasPrefix(name, "AiSettings/set") {
		s.aiForget(c.account.Mailbox) // the capability carries the setting
	}
	var resp map[string]json.RawMessage
	if json.Unmarshal(ans.Response, &resp) != nil || resp == nil {
		return nil, &methodError{Type: "serverFail"}
	}
	resp["accountId"] = aiJSONString(acct)
	if truncated != nil {
		resp["truncated"], _ = json.Marshal(*truncated)
	}
	return resp, nil
}

func aiJSONString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}
