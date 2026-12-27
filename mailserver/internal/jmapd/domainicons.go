// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/domainicons"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The domain icons (work item #1481, slice S3 of the plan "Mailkern: domain icons from logo.dev"): the capability
// urn:mailkern:params:jmap:domainicons, the method DomainIcon/get and the icons' download. mk-mail's lookups
// (package domainicons, #1480) store the icons per tenant; this serves them to the webmail (mailkern-client), which
// never calls logo.dev itself.
//
//   - The capability is on the session while the tenant is served at least one icon (the owner's answer to question
//     1821, the plan's decision 5): turning the setting off or removing the key keeps the stored icons shown. A
//     tenant without one has no capability, and the webmail asks nothing and shows initials. The session's own
//     account is its primary account. Whether a tenant holds icons is read again at most every domainIconsFresh.
//   - DomainIcon/get {accountId, domains} answers {accountId, list: [{domain, blobId | null}]}: every domain asked
//     for, once, as it was asked, so the client finds its own entry. A domain is looked up as the lookups store it:
//     lower case and cut to its registrable part (mail.example.com is example.com; domainicons.Lookup). One that is
//     not a plain domain name, or has no icon, is null. At most maxObjectsInGet domains a call (requestTooLarge).
//   - The account is the session's own only. A shared account is accountNotSupportedByMethod, any other
//     accountNotFound.
//   - The privacy rule of #1498: the icons may be in a store shared with other tenants (the operator key's), so
//     only the domains of the tenant's own references (its own mail and contacts, as the lookups gathered them, with
//     an icon found: domainicons.Served) are answered and downloaded. Any other domain is null, and its blob id 404,
//     without the store being read, so nothing shows which domains other tenants get mail from.
//   - The blob id is "I" and the icon's store key (store.IconKey). It is downloaded through the session's
//     downloadUrl with the own account, always as image/png, with nosniff and the download's sandbox policy, and
//     the browser may keep it for a day (private). A file that is not a PNG is never served.

// CapDomainIcons is the domain icons' capability.
const CapDomainIcons = "urn:mailkern:params:jmap:domainicons"

// domainIconsFresh is how long whether a tenant holds icons is kept; domainIconsCached the most tenants kept;
// domainIconMaxAge the time the browser may keep an icon (a day, the plan).
const (
	domainIconsFresh  = time.Minute
	domainIconsCached = 2_000
	domainIconMaxAge  = "86400"
)

// The icon blob ids: "I" and a store.IconKey.
const iconBlobPrefix = "I"

var pngSignature = []byte("\x89PNG\r\n\x1a\n")

// iconTenants remembers, per tenant store id, what it is served (iconTenant).
type iconTenants struct {
	mu sync.Mutex
	m  map[string]*iconTenant
}

// iconTenant is what a tenant is served (#1498): the store its icons are in, and of its own references the domains
// that have an icon there (domainicons.Served), by domain and by IconKey.
type iconTenant struct {
	icons store.IconStore
	found map[string]bool
	keys  map[string]bool
	at    time.Time
}

// servedIcons is what the session's tenant is served, read again at most every domainIconsFresh; nil when there is
// no store or it cannot be read.
func (s *Server) servedIcons(acc Account) *iconTenant {
	if s.store == nil {
		return nil
	}
	tenant, now := acc.Mailbox.Tenant, s.now()
	c := &s.iconTenants
	c.mu.Lock()
	if e, ok := c.m[tenant]; ok && now.Sub(e.at) < domainIconsFresh && !now.Before(e.at) {
		c.mu.Unlock()
		return e
	}
	c.mu.Unlock()
	icons, found, err := domainicons.Served(s.store, tenant)
	if err != nil {
		s.log.Warn("jmap domain icons cannot be read", "tenant", acc.Tenant, "error", err.Error())
		return nil
	}
	e := &iconTenant{icons: icons, found: found, keys: make(map[string]bool, len(found)), at: now}
	for d := range found {
		e.keys[store.IconKey(d)] = true
	}
	c.mu.Lock()
	if c.m == nil || len(c.m) >= domainIconsCached {
		c.m = map[string]*iconTenant{}
	}
	c.m[tenant] = e
	c.mu.Unlock()
	return e
}

// domainIconsOffered reports whether the session's tenant is served any icon, so the capability is offered.
func (s *Server) domainIconsOffered(acc Account) bool {
	e := s.servedIcons(acc)
	return e != nil && len(e.found) > 0
}

// domainIconGet is DomainIcon/get.
func domainIconGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string   `json:"accountId"`
		Domains   *[]string `json:"domains"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.AccountID == nil {
		return nil, invalidArguments("accountId is required.")
	}
	own := accountID(c.account.Mailbox)
	if *a.AccountID != own {
		if c.srv.sharedAccount(c.account, *a.AccountID) != nil {
			return nil, &methodError{Type: "accountNotSupportedByMethod", Description: "The domain icons are the signed-in mailbox's own: use its own account."}
		}
		return nil, &methodError{Type: "accountNotFound"}
	}
	if a.Domains == nil {
		return nil, invalidArguments("domains is required.")
	}
	if len(*a.Domains) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet domains."}
	}
	type entry struct {
		Domain string  `json:"domain"`
		BlobID *string `json:"blobId"`
	}
	list := make([]entry, 0, len(*a.Domains))
	asked := map[string]bool{}
	served := c.srv.servedIcons(c.account)
	for _, d := range *a.Domains {
		if asked[d] {
			continue
		}
		asked[d] = true
		e := entry{Domain: d}
		// Only a domain of the tenant's own references is looked at (#1498): any other is null without the store
		// being read, so neither the answer nor its time says what another tenant on a shared store has.
		if key, ok := domainicons.Lookup(strings.TrimSpace(d)); ok && served != nil && served.found[key] {
			has, err := served.icons.Has(key)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				c.srv.log.Warn("jmap domain icon cannot be read", "account", c.account.Address, "error", err.Error())
			}
			if has {
				id := iconBlobPrefix + store.IconKey(key)
				e.BlobID = &id
			}
		}
		list = append(list, e)
	}
	return map[string]any{"accountId": own, "list": list}, nil
}

// iconOf reads "I<key>" as a store key; "" for any other blob id.
func iconOf(blobID string) string {
	k, ok := strings.CutPrefix(blobID, iconBlobPrefix)
	if !ok || !store.ValidBlobID(k) {
		return ""
	}
	return k
}

// downloadIcon serves an icon of the session's own tenant, through the own account only.
func (s *Server) downloadIcon(w http.ResponseWriter, r *http.Request, acc Account, key string) {
	notFound := func() {
		s.writeJSON(w, http.StatusNotFound, map[string]any{"type": "about:blank", "status": 404, "detail": "No such blob."})
	}
	if s.store == nil || r.PathValue("accountId") != accountID(acc.Mailbox) {
		notFound()
		return
	}
	// The blob id is a hash of the domain: only one of the tenant's own references is served (#1498), so a shared
	// store cannot be probed with the hash of a domain another tenant gets mail from.
	served := s.servedIcons(acc)
	if served == nil || !served.keys[key] {
		notFound()
		return
	}
	data, err := served.icons.ReadByKey(key)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("jmap domain icon cannot be read", "account", acc.Address, "error", err.Error())
		}
		notFound()
		return
	}
	if !bytes.HasPrefix(data, pngSignature) {
		notFound()
		return
	}
	name := r.PathValue("name")
	if name == "" || len(name) > 255 {
		name = "icon.png"
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "image/png")
	hdr.Set("Content-Disposition", disposition(name))
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	// The browser may store this answer, so it must not hold the session's token: a device session's cookie, which
	// authed has just renewed, is left out (#2106). The next request that is not stored renews it.
	hdr.Del("Set-Cookie")
	hdr.Set("Cache-Control", "private, max-age="+domainIconMaxAge)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}
