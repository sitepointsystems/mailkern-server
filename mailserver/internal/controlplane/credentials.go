// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Credentials are what a mailbox's logins are now (GET /internal/v1/stores/{tenant}/mailboxes/{mailbox}/credentials,
// #1548 S5): when its password last changed, and the selectors of its app passwords.
type Credentials struct {
	PasswordChangedAt time.Time
	AppPasswords      []string
}

// MaxAppPasswords is the most selectors a credentials answer may hold.
const MaxAppPasswords = 1000

// ErrUnknownMailbox: no live mailbox has the store id (deleted, or its tenant is).
var ErrUnknownMailbox = errors.New("controlplane: no live mailbox has this store id")

// MailboxCredentials asks what the mailbox's logins are now. It is never cached: it is asked only after a change.
func (c *Client) MailboxCredentials(ctx context.Context, m store.Mailbox) (Credentials, error) {
	if !m.Valid() {
		return Credentials{}, fmt.Errorf("%w: a store id is not in its form", ErrUnavailable)
	}
	status, body, err := c.do(ctx, http.MethodGet, "/internal/v1/stores/"+m.Tenant+"/mailboxes/"+m.ID+"/credentials", nil)
	switch {
	case err != nil:
		return Credentials{}, err
	case status == http.StatusNotFound:
		if code, perr := problemCode(body); perr == nil && code == "unknown_mailbox" {
			return Credentials{}, ErrUnknownMailbox
		}
		return Credentials{}, fmt.Errorf("%w: status 404", ErrUnavailable)
	case status != http.StatusOK:
		return Credentials{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeCredentials(body)
}

// DecodeCredentials reads and checks a credentials answer: a time, and at most MaxAppPasswords selectors of four
// printable characters.
func DecodeCredentials(data []byte) (Credentials, error) {
	var w struct {
		Changed   *string  `json:"password_changed_at"`
		Selectors []string `json:"app_passwords"`
	}
	if err := decodeStrict(data, &w); err != nil {
		return Credentials{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Changed == nil || w.Selectors == nil || len(w.Selectors) > MaxAppPasswords {
		return Credentials{}, fmt.Errorf("%w: a bad credentials answer", ErrUnavailable)
	}
	at, err := time.Parse(time.RFC3339Nano, *w.Changed)
	if err != nil {
		return Credentials{}, fmt.Errorf("%w: a bad time in the credentials answer", ErrUnavailable)
	}
	for _, s := range w.Selectors {
		if len(s) != 4 || !printable(s) {
			return Credentials{}, fmt.Errorf("%w: a bad selector in the credentials answer", ErrUnavailable)
		}
	}
	return Credentials{PasswordChangedAt: at, AppPasswords: w.Selectors}, nil
}
