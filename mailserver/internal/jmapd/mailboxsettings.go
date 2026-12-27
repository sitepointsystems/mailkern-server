// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// A mailbox's settings document over its own session (work item #2236, the plan "settings sync across the webmail and
// the apps"): the capability urn:mailkern:params:jmap:mailboxsettings and the methods MailboxSettings/get and
// MailboxSettings/set, by which the webmail and the apps read and save the look and layout choices that follow the
// mailbox from device to device.
//
// The control plane keeps the document and its rules; this server checks the login and the accountId and hands each
// call on (MailboxSettings), with the mailbox that signed in. So:
//
//   - The capability is on the session when SetMailboxSettings gave the control plane, the same for every mailbox:
//     maxBytes, the most a document may take. A server without it keeps no settings, and a client keeps its own.
//   - /get answers {accountId, version, settings, updatedAt}; version is 0 while nothing was saved.
//   - /set takes {accountId, version, settings}: the whole document, and the version it was made from. When another
//     device saved since, it is stateMismatch and nothing is changed. It answers {accountId, version, updatedAt}.
//   - The accountId is the session's own: a shared account is accountNotSupportedByMethod.

// CapMailboxSettings is the settings' capability, on the mailbox's own session.
const CapMailboxSettings = "urn:mailkern:params:jmap:mailboxsettings"

// maxSettingsBytes is the most a document may take as stored (the control plane's MailboxSettingsRules::MAX_BYTES).
const maxSettingsBytes = 65_535

const settingsTimeout = 10 * time.Second

// MailboxSettings is the mailboxes' settings documents: the control plane, adapted by the daemon.
type MailboxSettings interface {
	// Call runs one MailboxSettings/ method of acc's own person with the arguments; a *Refused when the mailbox may
	// not keep settings.
	Call(ctx context.Context, acc Account, method string, args json.RawMessage) (LinkedAnswer, error)
}

// SetMailboxSettings turns the settings on (#2236). Call it before Handler.
func (s *Server) SetMailboxSettings(m MailboxSettings) { s.mailboxSettings = m }

func settingsCapability() map[string]any { return map[string]any{"maxBytes": maxSettingsBytes} }

// settingsMethod is MailboxSettings/get or /set: the arguments go on as they are, but the accountId.
func settingsMethod(name string) func(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return func(c *call, args map[string]json.RawMessage) (any, *methodError) {
		s := c.srv
		if s.mailboxSettings == nil {
			return nil, &methodError{Type: "unknownMethod"}
		}
		var acct string
		if raw, ok := args["accountId"]; !ok || json.Unmarshal(raw, &acct) != nil {
			return nil, invalidArguments("accountId is required.")
		}
		if acct != accountID(c.account.Mailbox) {
			if s.sharedAccount(c.account, acct) != nil {
				return nil, &methodError{Type: "accountNotSupportedByMethod", Description: "Settings are the signed-in mailbox's own: use its own account."}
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
		ctx, cancel := context.WithTimeout(ctx, settingsTimeout)
		defer cancel()
		ans, err := s.mailboxSettings.Call(ctx, c.account, name, body)
		var refused *Refused
		switch {
		case errors.As(err, &refused):
			return nil, &methodError{Type: "forbidden", Description: "This mailbox may not keep settings."}
		case err != nil:
			// never the arguments: they hold addresses and search words
			s.log.Warn("jmap settings call failed", "method", name, "account", c.account.Address, "error", err.Error())
			return nil, &methodError{Type: "serverUnavailable", Description: "The settings cannot be reached now. Try again in a minute."}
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
