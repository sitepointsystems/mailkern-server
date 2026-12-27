// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A mailbox's settings document over its own JMAP session (work item #2236; openapi/internal.yaml,
// /internal/v1/mailbox-settings/jmap). The control plane keeps the document and checks its version, its keys and its
// size; mk-mail's JMAP server hands it each call of the mailbox that signed in, and passes the answer on. The document
// holds addresses and search words: it is sent, never logged, and never part of an error here.

// Limits of the settings calls. A document is at most 64 KiB as stored, and up to six times that where JSON escapes
// it. MaxSettingsCall is the most a call may take as sent, within the control plane's 512 KiB body.
const (
	MaxSettingsCall   = 480 << 10
	maxSettingsAnswer = 512 << 10
)

// SettingsCall hands one MailboxSettings/get or /set of the mailbox that signed in to the control plane: address and mb
// are the login's. A document too large to send is the method error tooLarge, and one the control plane cannot read
// invalidArguments: trying again does not help. A mailbox that may not keep settings is *Refused; anything not in the
// contract's form is ErrUnavailable.
func (c *Client) SettingsCall(ctx context.Context, address string, mb store.Mailbox, method string, args json.RawMessage) (LinkedAnswer, error) {
	if method != "MailboxSettings/get" && method != "MailboxSettings/set" {
		return LinkedAnswer{}, errors.New("controlplane: not a settings method")
	}
	if address == "" || len(address) > maxAddress || !mb.Valid() || !json.Valid(args) {
		return LinkedAnswer{}, errors.New("controlplane: a bad settings call")
	}
	body, err := json.Marshal(map[string]any{"mailbox": wireCallMailbox(address, mb), "method": method, "arguments": args})
	if err != nil {
		return LinkedAnswer{}, errors.New("controlplane: a bad settings call")
	}
	if len(body) > MaxSettingsCall { // as sent: Marshal escapes <, > and &
		return LinkedAnswer{Error: &LinkedError{Type: "tooLarge", Description: "The settings are too large."}}, nil
	}
	u := *c.base
	u.Path = "/internal/v1/mailbox-settings/jmap"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return LinkedAnswer{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	status, answer, err := c.sendLimited(c.http, req, maxSettingsAnswer)
	switch {
	case err != nil:
		return LinkedAnswer{}, err
	case status == http.StatusBadRequest: // JSON that Go takes and PHP does not, as half a surrogate pair
		return LinkedAnswer{Error: &LinkedError{Type: "invalidArguments", Description: "The settings are not valid JSON."}}, nil
	case status == http.StatusForbidden:
		return LinkedAnswer{}, refusal(answer)
	case status != http.StatusOK:
		return LinkedAnswer{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeLinkedAnswer(answer)
}
