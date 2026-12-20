// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/domainicons"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The domain icon lookups (work item #1480; openapi/internal.yaml):
//
//	GET  /internal/v1/domain-icons/tenants            the tenants to run for, without a key
//	POST /internal/v1/domain-icons/{tenant}/key       a tenant's logo.dev key, opened, for the run about to happen
//	POST /internal/v1/domain-icons/{tenant}/status    what a run found
//	POST /internal/v1/domain-icons/operator-key       the platform operator's logo.dev key (#1498)
//	POST /internal/v1/domain-icons/operator-status    what the operator key's run found and spent (#1498)
//
// The key is never logged or put in an error here.

// The lists' limits, as the contract has them.
const (
	MaxDomainIconTenants = 5000
	maxOwnDomains        = 2000
	maxNeverLookUp       = 500 // the tenant's "never look up" list (#1492)
	maxDomainIconKey     = 300
)

// DomainIconControl is the lookups' domainicons.Control over the control plane.
type DomainIconControl struct{ client *Client }

// NewDomainIconControl is the lookups' control plane over c.
func NewDomainIconControl(c *Client) *DomainIconControl { return &DomainIconControl{client: c} }

var _ domainicons.Control = (*DomainIconControl)(nil)

// Tenants lists the tenants to run for.
func (d *DomainIconControl) Tenants(ctx context.Context) ([]domainicons.Tenant, error) {
	status, data, err := d.client.doLimited(ctx, http.MethodGet, "/internal/v1/domain-icons/tenants", 16<<20)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusNotFound:
		return nil, nil // a control plane from before the lookups
	case status != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeDomainIconTenants(data)
}

// DecodeDomainIconTenants reads and checks the list.
func DecodeDomainIconTenants(data []byte) ([]domainicons.Tenant, error) {
	var w struct {
		Tenants []struct {
			Tenant        string   `json:"tenant"`
			TenantStoreID string   `json:"tenant_store_id"`
			Account       *string  `json:"account"`
			Source        string   `json:"source"`
			MonthlyCap    *int     `json:"monthly_cap"`
			Spent         int      `json:"spent_this_month"`
			PausedUntil   *string  `json:"paused_until"`
			PausedReason  *string  `json:"paused_reason"`
			OwnDomains    []string `json:"own_domains"`
			NeverLookUp   []string `json:"never_look_up"`
		} `json:"tenants"`
	}
	if err := decodeStrict(data, &w); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Tenants == nil || len(w.Tenants) > MaxDomainIconTenants {
		return nil, fmt.Errorf("%w: a bad domain icon tenant list", ErrUnavailable)
	}
	bad := fmt.Errorf("%w: a bad tenant in the domain icon list", ErrUnavailable)
	out := make([]domainicons.Tenant, 0, len(w.Tenants))
	seen := map[string]bool{}
	for _, t := range w.Tenants {
		if !validID(t.Tenant, "tnt") || seen[t.Tenant] || !store.ValidStoreID(t.TenantStoreID) ||
			t.Source != domainicons.SourceAPI && t.Source != domainicons.SourceCDN ||
			t.MonthlyCap != nil && *t.MonthlyCap < 1 || t.Spent < 0 || len(t.OwnDomains) > maxOwnDomains ||
			len(t.NeverLookUp) > maxNeverLookUp {
			return nil, bad
		}
		// a control plane from before #1498 names no account: every tenant then ran on its own key
		account := domainicons.AccountTenant
		if t.Account != nil {
			account = *t.Account
		}
		if account != domainicons.AccountTenant && account != domainicons.AccountOperator {
			return nil, bad
		}
		tn := domainicons.Tenant{ID: t.Tenant, Store: t.TenantStoreID, Account: account, Source: t.Source, Cap: t.MonthlyCap, Spent: t.Spent}
		if t.PausedUntil != nil {
			at, err := time.Parse(time.RFC3339, *t.PausedUntil)
			if err != nil {
				return nil, bad
			}
			tn.PausedUntil = at.UTC()
			if t.PausedReason != nil {
				tn.PausedReason = *t.PausedReason
			}
		}
		for _, d := range t.OwnDomains {
			if d == "" || len(d) > domainicons.MaxDomain || !printable(d) {
				return nil, bad
			}
			tn.Own = append(tn.Own, d)
		}
		for _, d := range t.NeverLookUp {
			if d == "" || len(d) > domainicons.MaxDomain || !printable(d) {
				return nil, bad
			}
			tn.Never = append(tn.Never, d)
		}
		seen[t.Tenant] = true
		out = append(out, tn)
	}
	return out, nil
}

// Key asks for a tenant's logo.dev key. One the control plane holds none for now is domainicons.ErrNoKey.
func (d *DomainIconControl) Key(ctx context.Context, tenant string) (domainicons.Key, error) {
	if !validID(tenant, "tnt") {
		return domainicons.Key{}, errors.New("controlplane: a bad tenant id")
	}
	return d.key(ctx, "/internal/v1/domain-icons/"+url.PathEscape(tenant)+"/key")
}

// OperatorKey asks for the platform operator's logo.dev key (#1498). None set, or none to run with now, is
// domainicons.ErrNoKey.
func (d *DomainIconControl) OperatorKey(ctx context.Context) (domainicons.Key, error) {
	return d.key(ctx, "/internal/v1/domain-icons/operator-key")
}

func (d *DomainIconControl) key(ctx context.Context, path string) (domainicons.Key, error) {
	none := domainicons.Key{}
	status, data, err := d.client.do(ctx, http.MethodPost, path, []byte("{}"))
	switch {
	case err != nil:
		return none, err
	case status == http.StatusNotFound:
		return none, problemError(data, map[string]error{"no_key": domainicons.ErrNoKey, "not_found": domainicons.ErrNoKey})
	case status != http.StatusOK:
		return none, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	var w struct {
		Key string `json:"key"`
	}
	if decodeStrict(data, &w) != nil || w.Key == "" || len(w.Key) > maxDomainIconKey || !printable(w.Key) ||
		strings.ContainsFunc(w.Key, unicode.IsSpace) {
		return none, fmt.Errorf("%w: a bad key answer", ErrUnavailable)
	}
	return domainicons.NewKey(w.Key), nil
}

// Report writes a run back.
func (d *DomainIconControl) Report(ctx context.Context, tenant string, r domainicons.Report) error {
	if !validID(tenant, "tnt") {
		return errors.New("controlplane: a bad tenant id")
	}
	body, err := json.Marshal(encodeDomainIconReport(r))
	if err != nil {
		return err
	}
	status, data, err := d.client.do(ctx, http.MethodPost, "/internal/v1/domain-icons/"+url.PathEscape(tenant)+"/status", body)
	switch {
	case err != nil:
		return err
	case status == http.StatusNotFound:
		return problemError(data, map[string]error{"not_found": ErrUnknownTenant})
	case status != http.StatusNoContent && status != http.StatusOK:
		return fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return nil
}

// OperatorReport writes the operator key's run back (#1498).
func (d *DomainIconControl) OperatorReport(ctx context.Context, r domainicons.Report) error {
	body, err := json.Marshal(encodeDomainIconReport(r))
	if err != nil {
		return err
	}
	status, data, err := d.client.do(ctx, http.MethodPost, "/internal/v1/domain-icons/operator-status", body)
	switch {
	case err != nil:
		return err
	case status == http.StatusNotFound:
		return problemError(data, map[string]error{"not_found": ErrUnknownTenant})
	case status != http.StatusNoContent && status != http.StatusOK:
		return fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return nil
}

// ErrUnknownTenant is a tenant the control plane holds no domain icon setting for (any more).
var ErrUnknownTenant = errors.New("controlplane: no such tenant")

type domainIconAccount struct {
	CreditsRemaining *int    `json:"credits_remaining"`
	MonthlyAllowance *int    `json:"monthly_allowance"`
	RenewsAt         *string `json:"renews_at"`
}

type domainIconReport struct {
	IconsFound   int                `json:"icons_found"`
	WithoutLogo  int                `json:"domains_without_logo"`
	Spent        int                `json:"spent"`
	KeyRefused   bool               `json:"key_refused"`
	PausedUntil  *string            `json:"paused_until"`
	PausedReason *string            `json:"paused_reason"`
	Account      *domainIconAccount `json:"account"`
}

// encodeDomainIconReport is the status body, within the contract's bounds.
func encodeDomainIconReport(r domainicons.Report) domainIconReport {
	clamp := func(n, hi int) int { return min(max(n, 0), hi) }
	out := domainIconReport{IconsFound: clamp(r.IconsFound, 100_000_000), WithoutLogo: clamp(r.WithoutLogo, 100_000_000),
		Spent: clamp(r.Spent, 1_000_000), KeyRefused: r.KeyRefused}
	if !r.PausedUntil.IsZero() {
		at := r.PausedUntil.UTC().Format(time.RFC3339)
		reason := r.PausedReason
		switch reason {
		case domainicons.PauseCredits, domainicons.PauseCap, domainicons.PauseRate, domainicons.PauseBackoff:
		default:
			reason = domainicons.PauseBackoff
		}
		out.PausedUntil, out.PausedReason = &at, &reason
	}
	if a := r.Account; a != nil {
		acct := &domainIconAccount{}
		if a.Remaining != nil {
			v := min(max(*a.Remaining, -1_000_000_000), 1_000_000_000)
			acct.CreditsRemaining = &v
		}
		if a.Allowance != nil {
			v := clamp(*a.Allowance, 1_000_000_000)
			acct.MonthlyAllowance = &v
		}
		if !a.RenewsAt.IsZero() {
			s := a.RenewsAt.UTC().Format(time.RFC3339)
			acct.RenewsAt = &s
		}
		out.Account = acct
	}
	return out
}
