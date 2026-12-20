// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// The copy rules between two calendars over the mailbox's own session (work item #1144, slice S2): the capability
// urn:mailkern:params:jmap:calendarcopyrules and the methods CalendarCopyRule/get and CalendarCopyRule/set, by which
// the webmail keeps the rules that copy the busy time of one of the mailbox's calendars into another.
//
// The control plane keeps the rules and the audit and has mk-mail run them (caldav/copyrule.go); this server checks
// the login and the accountId and hands each call on (CopyRules), with the mailbox that signed in. So:
//
//   - The capability is on the session when SetCopyRules gave the control plane and the calendars are served. It is
//     the same for every mailbox: the most rules a mailbox keeps, the directions, the detail levels and how often an
//     active rule runs (the control plane's CalendarCopyRuleService constants).
//   - A rule is {id, calendarA, calendarB, direction, detail, allDay, state, lastRun, created, updated}: calendarA and
//     calendarB are Calendar ids of this account. The accountId is the session's own: a shared account is
//     accountNotSupportedByMethod.
//   - The refusals are the control plane's, in its words, as SetErrors of /set.

// CapCalendarCopyRules is the copy rules' capability, on the mailbox's own session.
const CapCalendarCopyRules = "urn:mailkern:params:jmap:calendarcopyrules"

// copyRulesTimeout bounds one call: a /set runs the rules it makes or changes before the control plane answers.
const copyRulesTimeout = 60 * time.Second

// CopyRules is the copy rules: the control plane, adapted by the daemon.
type CopyRules interface {
	// Call runs one CalendarCopyRule/ method of acc's own person with the arguments; a *Refused when the mailbox may
	// not keep rules.
	Call(ctx context.Context, acc Account, method string, args json.RawMessage) (LinkedAnswer, error)
}

// SetCopyRules turns the copy rules on (#1144 S2). Call it before Handler.
func (s *Server) SetCopyRules(c CopyRules) {
	s.copyRules = c
}

// copyRulesOffered tells whether the session carries the capability.
func (s *Server) copyRulesOffered() bool { return s.copyRules != nil && s.calendars != nil }

// copyRulesCapability is the capability object: the control plane's limits.
func copyRulesCapability() map[string]any {
	return map[string]any{
		"maxRules":       20,
		"directions":     []string{"a_to_b", "b_to_a", "both"},
		"details":        []string{"busy", "whole"},
		"runEverySeconds": 300,
	}
}

// copyRuleMethod is CalendarCopyRule/get or /set: the arguments go on as they are, but the accountId.
func copyRuleMethod(name string) func(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return func(c *call, args map[string]json.RawMessage) (any, *methodError) {
		s := c.srv
		if !s.copyRulesOffered() {
			return nil, &methodError{Type: "unknownMethod"}
		}
		raw, ok := args["accountId"]
		var acct string
		if !ok || json.Unmarshal(raw, &acct) != nil {
			return nil, invalidArguments("accountId is required.")
		}
		if acct != accountID(c.account.Mailbox) {
			if s.sharedAccount(c.account, acct) != nil {
				return nil, &methodError{Type: "accountNotSupportedByMethod", Description: "Copy rules are the signed-in mailbox's own: use its own account."}
			}
			return nil, &methodError{Type: "accountNotFound"}
		}
		rest := make(map[string]json.RawMessage, len(args))
		for k, v := range args {
			if k != "accountId" {
				rest[k] = v
			}
		}
		body, err := json.Marshal(rest)
		if err != nil {
			return nil, &methodError{Type: "serverFail"}
		}
		ctx := c.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		ctx, cancel := context.WithTimeout(ctx, copyRulesTimeout)
		defer cancel()
		ans, err := s.copyRules.Call(ctx, c.account, name, body)
		var refused *Refused
		switch {
		case errors.As(err, &refused):
			return nil, &methodError{Type: "forbidden", Description: "This mailbox may not keep calendar copy rules."}
		case err != nil:
			s.log.Warn("jmap copy rules call failed", "method", name, "account", c.account.Address, "error", err.Error())
			return nil, &methodError{Type: "serverUnavailable", Description: "The copy rules cannot be reached now. Try again in a minute."}
		case ans.Error != nil:
			e := ans.Error
			return nil, &methodError{Type: e.Type, Description: e.Description, Properties: e.Properties, RetryAfter: e.RetryAfter}
		}
		var resp map[string]json.RawMessage
		if json.Unmarshal(ans.Response, &resp) != nil || resp == nil {
			return nil, &methodError{Type: "serverFail"}
		}
		resp["accountId"] = aiJSONString(acct)
		return resp, nil
	}
}
