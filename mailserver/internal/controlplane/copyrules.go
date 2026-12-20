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

// The copy rules between two calendars over a mailbox's own JMAP session (work item #1144, slice S2;
// openapi/internal.yaml, /internal/v1/calendar-copy-rules/jmap). The control plane keeps the rules and the audit;
// mk-mail's JMAP server hands it each call of the mailbox that signed in, and passes the answer on.

// MaxCopyRulesArguments is the most a call's arguments may take, within the control plane's 16 KiB body.
const MaxCopyRulesArguments = 14 << 10

// ErrCopyRulesNotOffered: this installation's control plane keeps no copy rules.
var ErrCopyRulesNotOffered = errors.New("controlplane: calendar copy rules are not offered")

// CopyRulesCall hands one CalendarCopyRule/get or /set of the mailbox that signed in to the control plane: address and
// mb are the login's. A mailbox that may not keep rules is *Refused; anything not in the contract's form is
// ErrUnavailable. A /set runs the rules it makes or changes before it answers, so it goes over the outbound client
// and its longer timeout.
func (c *Client) CopyRulesCall(ctx context.Context, address string, mb store.Mailbox, method string, args json.RawMessage) (LinkedAnswer, error) {
	if method != "CalendarCopyRule/get" && method != "CalendarCopyRule/set" {
		return LinkedAnswer{}, errors.New("controlplane: not a copy rules method")
	}
	if address == "" || len(address) > maxAddress || !mb.Valid() || len(args) > MaxCopyRulesArguments || !json.Valid(args) {
		return LinkedAnswer{}, errors.New("controlplane: a bad copy rules call")
	}
	body, err := json.Marshal(map[string]any{"mailbox": wireCallMailbox(address, mb), "method": method, "arguments": args})
	if err != nil {
		return LinkedAnswer{}, errors.New("controlplane: a bad copy rules call")
	}
	u := *c.base
	u.Path = "/internal/v1/calendar-copy-rules/jmap"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return LinkedAnswer{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	status, answer, err := c.send(c.outboundHTTP, req)
	switch {
	case err != nil:
		return LinkedAnswer{}, err
	case status == http.StatusForbidden:
		return LinkedAnswer{}, refusal(answer)
	case status == http.StatusNotFound:
		return LinkedAnswer{}, ErrCopyRulesNotOffered
	case status != http.StatusOK:
		return LinkedAnswer{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeLinkedAnswer(answer)
}
