// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import (
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A tenant's state, in its icons/state.json (store.KindIconState): every domain seen, what logo.dev answered for
// it and when, how far each folder was read, and the tenant's backoff.

const (
	stateVersion  = 1
	maxStateBytes = 32 << 20
	// MaxDomains is the most domains a tenant's state keeps; past it, those seen longest ago without an icon go.
	MaxDomains = 50_000
)

// The states of a domain.
const (
	stateFound    = "found"    // an icon is stored
	stateNoLogo   = "nologo"   // logo.dev has no logo, or no brand
	statePending  = "pending"  // still indexing (202): asked again
	stateUnusable = "unusable" // an answer or a download not taken: asked again later
)

type domainRec struct {
	// Seen is the newest delivery of mail from the domain (Unix seconds), 0 for one only in the contacts.
	Seen    int64  `json:"seen,omitempty"`
	Contact bool   `json:"contact,omitempty"`
	State   string `json:"state,omitempty"`
	// Checked is when logo.dev was last asked (Unix seconds), Source by which source.
	Checked int64  `json:"checked,omitempty"`
	Source  string `json:"source,omitempty"`
	ETag    string `json:"etag,omitempty"`
}

// cursor is how far a folder was read: its UIDVALIDITY and the highest UID read.
type cursor struct {
	V   uint32 `json:"v"`
	UID uint32 `json:"u"`
}

type tenantState struct {
	Version int                   `json:"version"`
	Domains map[string]*domainRec `json:"domains"`
	Cursors map[string]cursor     `json:"cursors"`
	// ContactsAt is when the contacts were last read (Unix seconds).
	ContactsAt int64 `json:"contacts_at,omitempty"`
	// BackoffUntil is the end of a backoff after logo.dev or the network failed, BackoffStep how many in a row.
	BackoffUntil int64 `json:"backoff_until,omitempty"`
	BackoffStep  int   `json:"backoff_step,omitempty"`
	// Account is whose key a tenant's icons are on (#1498): "" for its own key and its own store, AccountOperator for
	// the operator key and the shared store. On the shared store's own state it is "". A tenant on the operator key
	// keeps here its references (Seen, Contact, its cursors) and a copy of the shared store's answers for them, so
	// the webmail is served from its own references only (Served).
	Account string `json:"account,omitempty"`
}

func newState() *tenantState {
	return &tenantState{Version: stateVersion, Domains: map[string]*domainRec{}, Cursors: map[string]cursor{}}
}

// forgetAnswers drops what logo.dev answered, keeping the references: each domain is asked again.
func (s *tenantState) forgetAnswers() {
	for _, r := range s.Domains {
		r.State, r.Checked, r.Source, r.ETag = "", 0, "", ""
	}
}

// loadState reads a tenant's state; a missing one is new, and one that does not read starts again (the icons stay,
// and each is checked once more).
func loadState(st *store.Store, tenant string) (*tenantState, error) {
	return loadStateOf(st.TenantIcons(tenant))
}

// loadStateOf reads the state of an icon store, as loadState.
func loadStateOf(icons store.IconStore) (*tenantState, error) {
	data, err := icons.ReadState(maxStateBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return newState(), nil
	}
	if err != nil {
		return nil, err
	}
	s := newState()
	if json.Unmarshal(data, s) != nil || s.Version != stateVersion {
		return newState(), nil
	}
	if s.Domains == nil {
		s.Domains = map[string]*domainRec{}
	}
	if s.Cursors == nil {
		s.Cursors = map[string]cursor{}
	}
	for d, r := range s.Domains {
		if _, ok := Plain(d); !ok || r == nil {
			delete(s.Domains, d)
		}
	}
	return s, nil
}

func (s *tenantState) save(st *store.Store, tenant string) error {
	return s.saveTo(st.TenantIcons(tenant))
}

func (s *tenantState) saveTo(icons store.IconStore) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return icons.WriteState(data)
}

// Served is what the webmail may be shown of a tenant's icons (#1498, the privacy rule): the store they are in (the
// tenant's own, or the shared one when it runs on the operator key) and the domains of the tenant's own references
// that have an icon there, as looked up (lower case, registrable). Only the tenant's own state is read: never the
// shared store's, so what other tenants get mail from cannot show through it. A tenant without a state has none.
func Served(st *store.Store, tenant string) (store.IconStore, map[string]bool, error) {
	s, err := loadState(st, tenant)
	if err != nil {
		return store.IconStore{}, nil, err
	}
	icons := st.TenantIcons(tenant)
	if s.Account == AccountOperator {
		icons = st.SharedIcons()
	}
	found := map[string]bool{}
	for d, r := range s.Domains {
		if r.State == stateFound {
			found[d] = true
		}
	}
	return icons, found, nil
}

// prune drops the domains no longer of use: neither in the contacts nor seen within window, and never looked up or
// only pending; then, past MaxDomains, those without an icon seen longest ago.
func (s *tenantState) prune(now time.Time, window time.Duration) {
	cut := now.Add(-window).Unix()
	for d, r := range s.Domains {
		if !r.Contact && r.Seen < cut && (r.State == "" || r.State == statePending) {
			delete(s.Domains, d)
		}
	}
	if len(s.Domains) <= MaxDomains {
		return
	}
	var drop []string
	for d, r := range s.Domains {
		if r.State != stateFound && !r.Contact {
			drop = append(drop, d)
		}
	}
	slices.SortFunc(drop, func(a, b string) int {
		if c := s.Domains[a].Seen - s.Domains[b].Seen; c != 0 {
			return int(min(max(c, -1), 1))
		}
		return strings.Compare(a, b)
	})
	for _, d := range drop {
		if len(s.Domains) <= MaxDomains {
			break
		}
		delete(s.Domains, d)
	}
}

// counts are the status's: the icons held and the domains logo.dev has no logo for.
func (s *tenantState) counts() (found, without int) {
	for _, r := range s.Domains {
		switch r.State {
		case stateFound:
			found++
		case stateNoLogo:
			without++
		}
	}
	return found, without
}
