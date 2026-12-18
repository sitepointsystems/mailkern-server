// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The principals of sharing (M8.2b, work item #941): who exists in a tenant for shared mailboxes and delegation, as
// internal/acl asks. The control plane answers GET /internal/v1/stores/{store tenant}/principals with every live
// mailbox of the tenant whose mail store that is: the shared ones with their members, and the others, which can log
// in. The tenant is named by its store id because that is what the store, and so acl, knows.

// Limits of a principals answer.
const (
	MaxPrincipals         = 10_000
	MaxPrincipalMembers   = 1000
	MaxPrincipalsAnswer   = 8 << 20 // 10,000 mailboxes and their members do not fit the 64 KiB of the other calls
	principalsFresh       = recipientFresh
	maxPrincipalTenants   = 1000            // tenants whose principals are kept at once; the oldest goes first
	principalsUnavailable = 5 * time.Second // a control plane that cannot answer is not asked on every IMAP command
)

// PrincipalSet is one tenant's principals, by address, with indexes. It is never changed once made.
type PrincipalSet struct {
	TenantID  string // the public id, for logs
	List      []acl.Principal
	byAddress map[string]int
	byMailbox map[store.Mailbox]int
}

type wirePrincipals struct {
	TenantID   string `json:"tenant_id"`
	Principals []struct {
		Address string   `json:"address"`
		Mailbox string   `json:"mailbox"`
		Shared  *bool    `json:"shared"`
		Members []string `json:"members"`
	} `json:"principals"`
}

func validAddress(a string) bool {
	local, domain, ok := strings.Cut(a, "@")
	return ok && local != "" && domain != "" && !strings.Contains(domain, "@") && len(a) <= maxAddress && a == strings.ToLower(a) && printable(a)
}

// DecodePrincipals reads and checks a principals answer about the tenant whose store id is storeTenant: the tenant's
// public id, at most MaxPrincipals principals, each a lower-case address and a store id, neither twice; members only
// on a shared one, at most MaxPrincipalMembers, distinct addresses.
func DecodePrincipals(data []byte, storeTenant string) (*PrincipalSet, error) {
	var w wirePrincipals
	if err := decodeStrict(data, &w); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if !validID(w.TenantID, "tnt") || w.Principals == nil || len(w.Principals) > MaxPrincipals {
		return nil, fmt.Errorf("%w: a bad principals answer", ErrUnavailable)
	}
	set := &PrincipalSet{TenantID: w.TenantID, List: make([]acl.Principal, 0, len(w.Principals)),
		byAddress: make(map[string]int, len(w.Principals)), byMailbox: make(map[store.Mailbox]int, len(w.Principals))}
	for _, p := range w.Principals {
		mb := store.Mailbox{Tenant: storeTenant, ID: p.Mailbox}
		if !validAddress(p.Address) || !mb.Valid() || p.Shared == nil || p.Members == nil {
			return nil, fmt.Errorf("%w: a bad principal", ErrUnavailable)
		}
		if _, dup := set.byAddress[p.Address]; dup {
			return nil, fmt.Errorf("%w: an address twice", ErrUnavailable)
		}
		if _, dup := set.byMailbox[mb]; dup {
			return nil, fmt.Errorf("%w: a mailbox twice", ErrUnavailable)
		}
		if len(p.Members) > MaxPrincipalMembers || !*p.Shared && len(p.Members) > 0 {
			return nil, fmt.Errorf("%w: bad members", ErrUnavailable)
		}
		seen := make(map[string]bool, len(p.Members))
		for _, m := range p.Members {
			if !validAddress(m) || seen[m] || m == p.Address {
				return nil, fmt.Errorf("%w: a bad member", ErrUnavailable)
			}
			seen[m] = true
		}
		set.byAddress[p.Address] = len(set.List)
		set.byMailbox[mb] = len(set.List)
		set.List = append(set.List, acl.Principal{Address: p.Address, Mailbox: mb, Shared: *p.Shared, Members: p.Members})
	}
	slices.SortFunc(set.List, func(a, b acl.Principal) int { return strings.Compare(a.Address, b.Address) })
	for i, p := range set.List {
		set.byAddress[p.Address] = i
		set.byMailbox[p.Mailbox] = i
	}
	return set, nil
}

// errNoStore is the answer about a store no live tenant has: no principals.
var errNoStore = errors.New("controlplane: no tenant has this mail store")

// Principals asks for the principals of the tenant whose mail store id is storeTenant. An answer is kept for 60
// seconds, an unknown store for 30; while the control plane does not answer, a set seen in the last hour is used,
// and a tenant never seen has none (nothing is shared rather than too much). A nil set without an error: no such
// tenant.
func (c *Client) Principals(ctx context.Context, storeTenant string) (*PrincipalSet, error) {
	if !store.ValidStoreID(storeTenant) {
		return nil, nil
	}
	now := c.now()
	if e, ok := c.principals.get(storeTenant); ok && now.Sub(e.at) < e.fresh {
		if errors.Is(e.err, errNoStore) {
			return nil, nil
		}
		return e.val, e.err
	}
	status, body, err := c.doLimited(ctx, http.MethodGet, "/internal/v1/stores/"+url.PathEscape(storeTenant)+"/principals", MaxPrincipalsAnswer)
	var set *PrincipalSet
	switch {
	case err == nil && status == http.StatusOK:
		set, err = DecodePrincipals(body, storeTenant)
	case err == nil && status == http.StatusNotFound:
		if err = problemError(body, map[string]error{"unknown_store": errNoStore}); errors.Is(err, errNoStore) {
			c.principals.put(storeTenant, entry[*PrincipalSet]{err: err, at: now, fresh: negativeFresh})
			return nil, nil
		}
	case err == nil:
		err = fmt.Errorf("%w: status %d", ErrUnavailable, status) // 409 too_many_principals too: nothing is shared
	}
	if err == nil {
		c.principals.put(storeTenant, entry[*PrincipalSet]{val: set, at: now, fresh: principalsFresh})
		return set, nil
	}
	if e, ok := c.principals.get(storeTenant); ok && e.err == nil && e.val != nil && now.Sub(e.at) < staleMax {
		return e.val, nil // the control plane is down: the set seen in the last hour still holds
	}
	// Remember the failure briefly, so a control plane that is down is not asked on every command.
	c.principals.put(storeTenant, entry[*PrincipalSet]{err: err, at: now, fresh: principalsUnavailable})
	return nil, err
}

// PrincipalDirectory is the control plane as sharing's directory (acl.Directory): the principals of each tenant from
// Principals, and an address's tenant from Recipient. It is safe for concurrent use.
type PrincipalDirectory struct {
	client *Client
}

// NewPrincipalDirectory wraps the client.
func NewPrincipalDirectory(c *Client) *PrincipalDirectory { return &PrincipalDirectory{client: c} }

func (d *PrincipalDirectory) set(tenant string) *PrincipalSet {
	ctx, cancel := context.WithTimeout(context.Background(), d.client.http.Timeout)
	defer cancel()
	set, err := d.client.Principals(ctx, tenant)
	if err != nil {
		return nil
	}
	return set
}

func clonePrincipal(p acl.Principal) acl.Principal {
	p.Members = slices.Clone(p.Members)
	return p
}

// Principal finds a mailbox by its address, or an alias of it, in any case: the recipient lookup names its store, and
// the principal is the mailbox's own address.
func (d *PrincipalDirectory) Principal(address string) (acl.Principal, bool) {
	mb, ok := d.recipient(address)
	if !ok {
		return acl.Principal{}, false
	}
	return d.PrincipalOf(mb)
}

// PrincipalIn is Principal among one tenant's mailboxes. The principals of another tenant are never asked for, so the
// calls made do not tell an address of another tenant from one that does not exist.
func (d *PrincipalDirectory) PrincipalIn(tenant, address string) (acl.Principal, bool) {
	mb, ok := d.recipient(address)
	if !ok || mb.Tenant != tenant {
		return acl.Principal{}, false
	}
	return d.PrincipalOf(mb)
}

// recipient is the mailbox an address or alias, in any case, is delivered to.
func (d *PrincipalDirectory) recipient(address string) (store.Mailbox, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), d.client.http.Timeout)
	defer cancel()
	m, err := d.client.Recipient(ctx, strings.ToLower(address))
	if err != nil {
		return store.Mailbox{}, false
	}
	return m.Store, true
}

// PrincipalOf finds a mailbox by where it is stored.
func (d *PrincipalDirectory) PrincipalOf(mb store.Mailbox) (acl.Principal, bool) {
	set := d.set(mb.Tenant)
	if set == nil {
		return acl.Principal{}, false
	}
	i, ok := set.byMailbox[mb]
	if !ok {
		return acl.Principal{}, false
	}
	return clonePrincipal(set.List[i]), true
}

// Principals are a tenant's mailboxes, by address; none while the control plane cannot say.
func (d *PrincipalDirectory) Principals(tenant string) []acl.Principal {
	set := d.set(tenant)
	if set == nil {
		return nil
	}
	out := make([]acl.Principal, len(set.List))
	for i, p := range set.List {
		out[i] = clonePrincipal(p)
	}
	return out
}
