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
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// AI assist over a mailbox's own JMAP session (work item #1467, plan #1433 S3; openapi/internal.yaml, the
// /internal/v1/ai calls). The control plane holds the tenant's OpenRouter key, the cap, the limits, the user's own
// switch and the audit, and is the only one that calls OpenRouter; mk-mail's JMAP server hands it each call of the
// mailbox that signed in, with the text already built, and passes the answer on. The text is sent, never logged,
// and never part of an error here.

// Limits of the AI calls. MaxAIArguments is the most a call's arguments may take, within the control plane's 512 KiB
// body: 60,000 characters of four bytes each, escaped, with room to spare. An answer may hold up to 4,000 tokens of
// text, so it may be larger than the other calls' 64 KiB. The model may take up to 60 seconds, and the control plane
// its own time around that, so the calls have their own client and AITimeout.
const (
	MaxAIArguments = 480 << 10
	maxAIAnswer    = 512 << 10
	AITimeout      = 90 * time.Second
	maxAICap       = 16 << 10
)

// The AI methods the control plane takes.
var aiMethods = map[string]bool{
	"Ai/translate": true, "Ai/rewrite": true, "Ai/summarize": true, "Ai/draftReply": true, "Ai/suggestSubject": true,
	"AiSettings/get": true, "AiSettings/set": true,
}

// AICapability is the capability of the mailbox's session (urn:mailkern:params:jmap:ai), as its accountCapabilities
// hold it: checked for its form, then passed on as it is. nil, nil when the mailbox's tenant has no key, so the
// session has no such capability. A mailbox that may not use it is *Refused.
func (c *Client) AICapability(ctx context.Context, address string, mb store.Mailbox) (json.RawMessage, error) {
	if address == "" || len(address) > maxAddress || !mb.Valid() {
		return nil, errors.New("controlplane: a bad AI capability call")
	}
	body, err := json.Marshal(map[string]any{"mailbox": wireCallMailbox(address, mb)})
	if err != nil {
		return nil, errors.New("controlplane: a bad AI capability call")
	}
	status, answer, err := c.do(ctx, http.MethodPost, "/internal/v1/ai/capability", body)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusForbidden:
		return nil, refusal(answer)
	case status != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	var w struct {
		Capability json.RawMessage `json:"capability"`
	}
	if err := decodeStrict(answer, &w); err != nil || w.Capability == nil {
		return nil, fmt.Errorf("%w: a bad AI capability", ErrUnavailable)
	}
	trimmed := bytes.TrimSpace(w.Capability)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	// TranslateSegments and MaxSegments (#1671): Ai/translate takes segments, at most MaxSegments of them. A control
	// plane from before them leaves both out.
	var offer struct {
		Model             string          `json:"model"`
		Provider          string          `json:"provider"`
		Statement         string          `json:"statement"`
		MaxChars          map[string]int  `json:"maxChars"`
		MaxInstr          int             `json:"maxInstructionChars"`
		TranslateSegments *bool           `json:"translateSegments"`
		MaxSegments       *int            `json:"maxSegments"`
		Styles            []string        `json:"styles"`
		Languages         []string        `json:"languages"`
		Settings          json.RawMessage `json:"settings"`
	}
	if len(trimmed) > maxAICap || decodeStrict(trimmed, &offer) != nil || offer.Model == "" || offer.Statement == "" || len(offer.MaxChars) != 5 || offer.MaxInstr < 1 || offer.Settings == nil ||
		(offer.TranslateSegments != nil && *offer.TranslateSegments && (offer.MaxSegments == nil || *offer.MaxSegments < 1 || *offer.MaxSegments > 100_000)) {
		return nil, fmt.Errorf("%w: a bad AI capability", ErrUnavailable)
	}
	for _, n := range offer.MaxChars {
		if n < 1 || n > 1_000_000 {
			return nil, fmt.Errorf("%w: a bad AI capability", ErrUnavailable)
		}
	}
	return json.RawMessage(trimmed), nil
}

// AICall hands one AI method of the mailbox that signed in to the control plane: address and mb are the login's.
// The answer is the method's response or its method error, as for the linked accounts. A mailbox that may not use AI
// assist is *Refused; anything not in the contract's form is ErrUnavailable.
func (c *Client) AICall(ctx context.Context, address string, mb store.Mailbox, method string, args json.RawMessage) (LinkedAnswer, error) {
	if !aiMethods[method] {
		return LinkedAnswer{}, errors.New("controlplane: not an AI method")
	}
	if address == "" || len(address) > maxAddress || !mb.Valid() || len(args) > MaxAIArguments || !json.Valid(args) {
		return LinkedAnswer{}, errors.New("controlplane: a bad AI call")
	}
	body, err := json.Marshal(map[string]any{"mailbox": wireCallMailbox(address, mb), "method": method, "arguments": args})
	if err != nil {
		return LinkedAnswer{}, errors.New("controlplane: a bad AI call")
	}
	u := *c.base
	u.Path = "/internal/v1/ai/jmap"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return LinkedAnswer{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	status, answer, err := c.sendLimited(c.aiHTTP, req, maxAIAnswer)
	switch {
	case err != nil:
		return LinkedAnswer{}, err
	case status == http.StatusForbidden:
		return LinkedAnswer{}, refusal(answer)
	case status != http.StatusOK:
		return LinkedAnswer{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeLinkedAnswer(answer)
}

// wireCallMailbox names the mailbox that signed in as the internal calls of a JMAP session do.
func wireCallMailbox(address string, mb store.Mailbox) map[string]any {
	return map[string]any{"address": address, "store": map[string]string{"tenant": mb.Tenant, "mailbox": mb.ID}}
}
