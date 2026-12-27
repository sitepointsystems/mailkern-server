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
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Linked accounts over a mailbox's own JMAP session (work item #1060; openapi/internal.yaml, the
// /internal/v1/linked-accounts calls). The control plane holds the linked accounts and their sealed passwords and
// runs L1's rules; mk-mail's JMAP server hands it each call of the mailbox that signed in, and passes the answer on.
// A call's arguments may hold a password: they are sent, never logged, and never part of an error here.

// Limits of the linked accounts calls. MaxLinkedArguments is the most a call's arguments may take, within the
// control plane's 16 KiB body. A call that tests an account takes a while (the control plane asks mk-mail, which
// logs in to two servers within 25 seconds), so the calls go over the outbound client and its OutboundTimeout.
// MaxLinkedAnswer is the most an answer that lists accounts may take (#2240): a mailbox may have any number of them, and
// the pull's list holds those of every mailbox, up to MaxLinkedPull at under 1,600 bytes each.
const (
	MaxLinkedArguments = 14 << 10
	MaxLinkedAnswer    = 16 << 20
	maxLinkedTypeID    = 64
	maxLinkedText      = 1000
	maxRetryAfter      = 24 * 3600
)

// ErrLinkedNotOffered: this installation offers no linked accounts (the control plane has no mail server to test
// them with). The session then offers no capability.
var ErrLinkedNotOffered = errors.New("controlplane: linked accounts are not offered")

// LinkedError is a method error of a linked accounts call (RFC 8620, 3.6.2), as the control plane gave it.
type LinkedError struct {
	Type        string
	Description string
	Properties  []string
	RetryAfter  int // seconds, for rateLimit; 0 otherwise
}

// LinkedAnswer is the answer to one call: the method's response arguments, or its method error.
type LinkedAnswer struct {
	Response json.RawMessage
	Error    *LinkedError
}

// LinkedCapability is the capability a mailbox's session carries for its linked accounts, as the primary account's
// accountCapabilities hold it: checked for its form, then passed on as it is.
func (c *Client) LinkedCapability(ctx context.Context) (json.RawMessage, error) {
	status, answer, err := c.do(ctx, http.MethodGet, "/internal/v1/linked-accounts/capability", nil)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusNotFound:
		return nil, ErrLinkedNotOffered
	case status != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	var w struct {
		// Max is the platform's limit a mailbox; left out when there is none (#2240).
		Max     *int              `json:"maxLinkedAccounts"`
		Methods []string          `json:"authMethods"`
		Presets []json.RawMessage `json:"presets"`
		// OAuth is Google sign-in's part (#1036): the redirect address, the scope and the guide, passed on as it is.
		OAuth json.RawMessage `json:"oauth"`
	}
	if err := decodeStrict(answer, &w); err != nil || w.Max != nil && (*w.Max < 1 || *w.Max > MaxLinkedPull) || len(w.Methods) == 0 || len(w.Methods) > 8 || w.Presets == nil || len(w.Presets) > 20 {
		return nil, fmt.Errorf("%w: a bad linked accounts capability", ErrUnavailable)
	}
	if w.OAuth != nil {
		if t := bytes.TrimSpace(w.OAuth); len(t) == 0 || t[0] != '{' {
			return nil, fmt.Errorf("%w: a bad linked accounts capability", ErrUnavailable)
		}
	}
	return json.RawMessage(answer), nil
}

// LinkedCall hands one call (LinkedAccount/get, /set, /check, #1840's /lookup, and #1036's /signIn and
// /signInStatus) of the mailbox that signed in to the control plane: address and mb are the login's. A mailbox that may not link accounts is
// *Refused; anything not in the contract's form is ErrUnavailable.
func (c *Client) LinkedCall(ctx context.Context, address string, mb store.Mailbox, method string, args json.RawMessage) (LinkedAnswer, error) {
	switch method {
	case "LinkedAccount/get", "LinkedAccount/set", "LinkedAccount/check", "LinkedAccount/lookup", "LinkedAccount/signIn", "LinkedAccount/signInStatus":
	default:
		return LinkedAnswer{}, errors.New("controlplane: not a linked accounts method")
	}
	if address == "" || len(address) > maxAddress || !mb.Valid() || len(args) > MaxLinkedArguments || !json.Valid(args) {
		return LinkedAnswer{}, errors.New("controlplane: a bad linked accounts call")
	}
	body, err := json.Marshal(map[string]any{
		"mailbox":   map[string]any{"address": address, "store": map[string]string{"tenant": mb.Tenant, "mailbox": mb.ID}},
		"method":    method,
		"arguments": args,
	})
	if err != nil {
		return LinkedAnswer{}, errors.New("controlplane: a bad linked accounts call")
	}
	u := *c.base
	u.Path = "/internal/v1/linked-accounts/jmap"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return LinkedAnswer{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	status, answer, err := c.sendLimited(c.outboundHTTP, req, MaxLinkedAnswer)
	switch {
	case err != nil:
		return LinkedAnswer{}, err
	case status == http.StatusForbidden:
		return LinkedAnswer{}, refusal(answer)
	case status == http.StatusNotFound:
		return LinkedAnswer{}, ErrLinkedNotOffered
	case status != http.StatusOK:
		return LinkedAnswer{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeLinkedAnswer(answer)
}

// DecodeLinkedAnswer reads and checks a call's answer: exactly one of response (an object) and error.
func DecodeLinkedAnswer(data []byte) (LinkedAnswer, error) {
	var w struct {
		Response json.RawMessage `json:"response"`
		Error    *struct {
			Type        string   `json:"type"`
			Description string   `json:"description"`
			Properties  []string `json:"properties"`
			RetryAfter  int      `json:"retryAfter"`
		} `json:"error"`
	}
	if err := decodeStrict(data, &w); err != nil || (w.Response == nil) == (w.Error == nil) {
		return LinkedAnswer{}, fmt.Errorf("%w: a bad linked accounts answer", ErrUnavailable)
	}
	if w.Error == nil {
		trimmed := bytes.TrimSpace(w.Response)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return LinkedAnswer{}, fmt.Errorf("%w: a bad linked accounts answer", ErrUnavailable)
		}
		return LinkedAnswer{Response: w.Response}, nil
	}
	e := w.Error
	if !linkedName(e.Type) || len(e.Description) > maxLinkedText || !utf8.ValidString(e.Description) || len(e.Properties) > 20 || e.RetryAfter < 0 || e.RetryAfter > maxRetryAfter {
		return LinkedAnswer{}, fmt.Errorf("%w: a bad linked accounts error", ErrUnavailable)
	}
	for _, p := range e.Properties {
		if len(p) == 0 || len(p) > maxLinkedTypeID || !printable(p) {
			return LinkedAnswer{}, fmt.Errorf("%w: a bad linked accounts error", ErrUnavailable)
		}
	}
	return LinkedAnswer{Error: &LinkedError{Type: e.Type, Description: e.Description, Properties: e.Properties, RetryAfter: e.RetryAfter}}, nil
}

// linkedName: a JMAP error type, letters only, as the contract names them (invalidArguments, rateLimit, …).
func linkedName(s string) bool {
	if s == "" || len(s) > maxLinkedTypeID {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}
