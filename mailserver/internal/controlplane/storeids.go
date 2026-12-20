// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Whether the control plane still knows a store id (#1570; openapi/internal.yaml), asked before an erasure begins
// and by the sweep of leftover files (#1573):
//
//	GET /internal/v1/store-ids/{tenant}             the tenant
//	GET /internal/v1/store-ids/{tenant}/{mailbox}   the mailbox
//	200 {"state": "known" | "unknown"}
//
// Any other answer is no answer: ErrUnavailable, and nothing may be erased on it.

// StoreIDKnown reports whether the control plane still knows the tenant's, or with mailbox the mailbox's, store id,
// live or soft-deleted.
func (c *Client) StoreIDKnown(ctx context.Context, tenant, mailbox string) (bool, error) {
	if !store.ValidStoreID(tenant) || mailbox != "" && !store.ValidStoreID(mailbox) {
		return false, fmt.Errorf("%w: a store id is not in its form", ErrUnavailable)
	}
	path := "/internal/v1/store-ids/" + tenant
	if mailbox != "" {
		path += "/" + mailbox
	}
	status, data, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeStoreIDState(data)
}

// DecodeStoreIDState reads the answer: known or unknown, nothing else.
func DecodeStoreIDState(data []byte) (bool, error) {
	var w struct {
		State string `json:"state"`
	}
	if err := decodeStrict(data, &w); err != nil {
		return false, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	switch w.State {
	case "known":
		return true, nil
	case "unknown":
		return false, nil
	}
	return false, fmt.Errorf("%w: a store id's state is not known or unknown", ErrUnavailable)
}
