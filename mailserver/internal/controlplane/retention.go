// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/retention"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Retention policies and litigation hold (M8.3): the control plane answers GET /internal/v1/stores/{store
// tenant}/retention with the policy of the tenant whose mail store that is, the days its own settings or its
// parent's give, and the store ids of its mailboxes on hold. internal/retention asks every minute and keeps the last
// answer itself, so nothing is cached here.

// MaxRetentionAnswer bounds a retention answer: 10,000 held mailboxes' store ids and the rest.
const MaxRetentionAnswer = 1 << 20

type wireRetention struct {
	TenantID      string   `json:"tenant_id"`
	TrashDays     *int     `json:"trash_days"`
	JunkDays      *int     `json:"junk_days"`
	MailDays      *int     `json:"mail_days"`
	Hold          *bool    `json:"hold"`
	HeldMailboxes []string `json:"held_mailboxes"`
}

// DecodeRetention reads and checks a retention answer: the tenant's public id, each number of days 0 to
// retention.MaxDays, the hold, and at most retention.MaxHeldMailboxes store ids, none twice.
func DecodeRetention(data []byte) (retention.Policy, error) {
	var w wireRetention
	if err := decodeStrict(data, &w); err != nil {
		return retention.Policy{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if !validID(w.TenantID, "tnt") || w.TrashDays == nil || w.JunkDays == nil || w.MailDays == nil || w.Hold == nil ||
		w.HeldMailboxes == nil || len(w.HeldMailboxes) > retention.MaxHeldMailboxes {
		return retention.Policy{}, fmt.Errorf("%w: a bad retention answer", ErrUnavailable)
	}
	p := retention.Policy{TrashDays: *w.TrashDays, JunkDays: *w.JunkDays, MailDays: *w.MailDays, Hold: *w.Hold,
		Held: make(map[string]bool, len(w.HeldMailboxes))}
	for _, id := range w.HeldMailboxes {
		if !store.ValidStoreID(id) || p.Held[id] {
			return retention.Policy{}, fmt.Errorf("%w: a bad held mailbox", ErrUnavailable)
		}
		p.Held[id] = true
	}
	if !p.Valid() {
		return retention.Policy{}, fmt.Errorf("%w: days out of their range", ErrUnavailable)
	}
	return p, nil
}

// Retention asks for the policy of the tenant whose mail store id is storeTenant (retention.Source). found is false
// when no live tenant has that store.
func (c *Client) Retention(ctx context.Context, storeTenant string) (retention.Policy, bool, error) {
	if !store.ValidStoreID(storeTenant) {
		return retention.Policy{}, false, errors.New("controlplane: not a store id")
	}
	status, body, err := c.doLimited(ctx, http.MethodGet, "/internal/v1/stores/"+url.PathEscape(storeTenant)+"/retention", MaxRetentionAnswer)
	switch {
	case err != nil:
		return retention.Policy{}, false, err
	case status == http.StatusOK:
		p, err := DecodeRetention(body)
		return p, err == nil, err
	case status == http.StatusNotFound:
		if err := problemError(body, map[string]error{"unknown_store": errNoStore}); !errors.Is(err, errNoStore) {
			return retention.Policy{}, false, err
		}
		return retention.Policy{}, false, nil
	}
	return retention.Policy{}, false, fmt.Errorf("%w: status %d", ErrUnavailable, status)
}

// RetentionSource is the client as the retention service's Source.
type RetentionSource struct{ Client *Client }

// Policy implements retention.Source.
func (r RetentionSource) Policy(ctx context.Context, storeTenant string) (retention.Policy, bool, error) {
	return r.Client.Retention(ctx, storeTenant)
}
