// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// The address book of the organisation (work item #780): ResolveRecipients ([MS-ASCMD] 2.2.1.15), and Search and
// Find of the GAL store. The GAL is the tenant's directory, the mailboxes of the account's own tenant with their
// aliases, from the control plane (Directory); never another tenant's. ResolveRecipients also looks in the account's
// own contacts, as Exchange does.
//
// Not served: certificates (every recipient answers "no valid certificate", status 7, when they are asked for), free
// and busy times (Availability is not answered) and pictures.

// DirEntry is one mailbox of the tenant's directory.
type DirEntry struct {
	Address string
	Aliases []string
	Name    string // empty: the directory has no name for it
}

// Directory searches a tenant's directory: the mailboxes whose address, an alias or name holds query (in any case),
// at most max of them, in address order.
type Directory interface {
	Search(ctx context.Context, tenant, query string, max int) ([]DirEntry, error)
}

// SetDirectory gives the endpoint the tenant directory. Without one the GAL finds nothing.
func (h *Handler) SetDirectory(d Directory) { h.dir = d }

const (
	maxRecipients     = 100 // ResolveRecipients' To elements
	maxAmbiguous      = 19  // the default MaxAmbiguousRecipients
	maxGALResults     = 100
	directoryTimeout  = 10 * time.Second
	maxContactsLooked = 2000
	minGALQuery       = 1
	maxGALQuery       = 256
)

// ResolveRecipients statuses ([MS-ASCMD] 2.2.3.177.14).
const (
	rrOK          = "1"
	rrAmbiguous   = "2"
	rrPartial     = "3"
	rrNotResolved = "4"
	rrProtocol    = "5"
	rrServerError = "6"
)

// galHit is one recipient found.
type galHit struct {
	typ         string // 1 the directory, 2 a contact
	name, email string
}

func (h *Handler) directorySearch(ctx context.Context, acc Account, q string, max int) ([]DirEntry, error) {
	if h.dir == nil || acc.Tenant == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, directoryTimeout)
	defer cancel()
	return h.dir.Search(ctx, acc.Tenant, q, max)
}

func dirName(e DirEntry) string {
	if e.Name != "" {
		return e.Name
	}
	return e.Address
}

// recipientLookup is the look-ups of one ResolveRecipients request (#891). However many To elements it has (at most
// maxRecipients), the directory is asked each query once, every call under the one deadline of directoryTimeout, and
// the account's contacts are read and parsed once, at most maxContactsLooked of them. Before, each To asked the
// directory with a deadline of its own and parsed up to maxContactsLooked vCards again.
type recipientLookup struct {
	h        *Handler
	acc      Account
	ctx      context.Context
	asked    map[string][]DirEntry
	contacts []contactCard
	read     bool
	parsed   int // the vCards parsed, which the tests count
}

// contactCard is what a contact is looked up by: its name and its e-mail addresses, lower case without mailto:.
type contactCard struct {
	name   string
	emails []string
}

func (h *Handler) newRecipientLookup(ctx context.Context, acc Account) *recipientLookup {
	return &recipientLookup{h: h, acc: acc, ctx: ctx, asked: map[string][]DirEntry{}}
}

// directory searches the tenant's directory for q, once a request.
func (l *recipientLookup) directory(q string) ([]DirEntry, error) {
	if e, ok := l.asked[q]; ok {
		return e, nil
	}
	e, err := l.h.directorySearch(l.ctx, l.acc, q, maxGALResults)
	if err != nil {
		return nil, err
	}
	l.asked[q] = e
	return e, nil
}

// cards reads the account's contacts at the first call of a request.
func (l *recipientLookup) cards() []contactCard {
	if l.read {
		return l.contacts
	}
	l.read = true
	if l.h.cards == nil {
		return nil
	}
	snap, err := l.h.cards.Snapshot(l.acc.Mailbox)
	if err != nil {
		return nil
	}
	for i := range snap.Cards {
		if i >= maxContactsLooked {
			break
		}
		raw, err := l.h.cards.Read(l.acc.Mailbox, &snap.Cards[i])
		if err != nil {
			continue
		}
		l.parsed++
		c, err := vcard.Parse(raw)
		if err != nil {
			continue
		}
		var card contactCard
		if fn := c.Prop("FN"); fn != nil {
			card.name = strings.TrimSpace(vcard.UnescapeText(fn.Value))
		}
		for _, p := range c.PropsNamed("EMAIL") {
			if addr := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(vcard.UnescapeText(p.Value)), "mailto:")); addr != "" {
				card.emails = append(card.emails, addr)
			}
		}
		if len(card.emails) > 0 {
			l.contacts = append(l.contacts, card)
		}
	}
	return l.contacts
}

// contactHits are the account's contacts whose name or an e-mail address holds q (or is it, exact), at most max.
func (l *recipientLookup) contactHits(q string, exact bool, max int) []galHit {
	low := strings.ToLower(q)
	var out []galHit
	for _, c := range l.cards() {
		if len(out) >= max {
			break
		}
		for _, addr := range c.emails {
			match := addr == low
			if !exact {
				match = strings.Contains(addr, low) || strings.Contains(strings.ToLower(c.name), low)
			}
			if match {
				out = append(out, galHit{typ: "2", name: c.name, email: addr})
				break
			}
		}
	}
	return out
}

// resolveRecipients answers ResolveRecipients.
func (h *Handler) resolveRecipients(acc Account, req request, in *Node) (*Node, int) {
	root := func(status string, rest ...*Node) (*Node, int) {
		return E("ResolveRecipients:ResolveRecipients", append([]*Node{T("ResolveRecipients:Status", status)}, rest...)...), http.StatusOK
	}
	if ok, status := h.provisioned(acc, req); !ok {
		return root(status)
	}
	if in == nil || in.Name != "ResolveRecipients:ResolveRecipients" {
		return root(rrProtocol)
	}
	opts := in.Child("ResolveRecipients:Options")
	limit := maxAmbiguous
	if n, err := strconv.Atoi(opts.ChildText("ResolveRecipients:MaxAmbiguousRecipients")); err == nil && n >= 0 && n <= 9999 {
		limit = n
	}
	certs := opts.ChildText("ResolveRecipients:CertificateRetrieval")
	wantCerts := certs == "2" || certs == "3"
	var tos []string
	for _, c := range in.Children {
		if c.Name == "ResolveRecipients:To" {
			tos = append(tos, strings.TrimSpace(c.Text))
		}
	}
	if len(tos) == 0 || len(tos) > maxRecipients {
		return root(rrProtocol)
	}
	ctx, cancel := context.WithTimeout(req.context(), directoryTimeout)
	defer cancel()
	look := h.newRecipientLookup(ctx, acc)
	var out []*Node
	for _, to := range tos {
		hits, status, err := look.resolveOne(to, limit)
		if err != nil {
			h.log.Warn("activesync directory could not be searched", "account", acc.Address, "error", err.Error())
			return root(rrServerError)
		}
		resp := E("ResolveRecipients:Response", T("ResolveRecipients:To", to), T("ResolveRecipients:Status", status),
			T("ResolveRecipients:RecipientCount", strconv.Itoa(len(hits))))
		for _, hit := range hits {
			r := E("ResolveRecipients:Recipient", T("ResolveRecipients:Type", hit.typ), T("ResolveRecipients:DisplayName", hit.name),
				T("ResolveRecipients:EmailAddress", hit.email))
			if wantCerts {
				r.Children = append(r.Children, E("ResolveRecipients:Certificates", T("ResolveRecipients:Status", "7"), T("ResolveRecipients:CertificateCount", "0")))
			}
			resp.Children = append(resp.Children, r)
		}
		out = append(out, resp)
	}
	return root(rrOK, out...)
}

// resolveOne resolves one To: an address exactly, in the directory and the contacts; anything else as a part of a
// name or address, ambiguous when more than one is found.
func (l *recipientLookup) resolveOne(to string, limit int) ([]galHit, string, error) {
	addr := strings.ToLower(bareAddress(to))
	if addr == "" || len(addr) > maxGALQuery {
		return nil, rrNotResolved, nil
	}
	var hits []galHit
	seen := map[string]bool{}
	add := func(g galHit) {
		if !seen[g.email] {
			seen[g.email] = true
			hits = append(hits, g)
		}
	}
	if strings.Contains(addr, "@") {
		entries, err := l.directory(addr)
		if err != nil {
			return nil, "", err
		}
		for _, e := range entries {
			if strings.EqualFold(e.Address, addr) || slices.ContainsFunc(e.Aliases, func(a string) bool { return strings.EqualFold(a, addr) }) {
				add(galHit{typ: "1", name: dirName(e), email: addr})
			}
		}
		for _, c := range l.contactHits(addr, true, 1) {
			add(c)
		}
		if len(hits) == 0 {
			return nil, rrNotResolved, nil
		}
		return hits[:1], rrOK, nil
	}
	entries, err := l.directory(addr)
	if err != nil {
		return nil, "", err
	}
	for _, e := range entries {
		add(galHit{typ: "1", name: dirName(e), email: strings.ToLower(e.Address)})
	}
	for _, c := range l.contactHits(addr, false, maxGALResults) {
		add(c)
	}
	switch {
	case len(hits) == 0:
		return nil, rrNotResolved, nil
	case len(hits) == 1:
		return hits, rrOK, nil
	case len(hits) > limit:
		return hits[:limit], rrPartial, nil
	}
	return hits, rrAmbiguous, nil
}

// galProperties are the properties of a directory entry in a Search or Find result.
func galProperties(name string, e DirEntry) *Node {
	p := E(name, T("GAL:DisplayName", dirName(e)), T("GAL:EmailAddress", e.Address))
	if local, _, ok := strings.Cut(e.Address, "@"); ok && local != "" {
		p.Children = append(p.Children, T("GAL:Alias", local))
	}
	return p
}

// searchGAL answers a Search of the GAL store: the query is part of a name or address.
func (h *Handler) searchGAL(acc Account, req request, st *Node) []*Node {
	q := strings.TrimSpace(st.ChildText("Search:Query"))
	if len(q) < minGALQuery || len(q) > maxGALQuery {
		return []*Node{T("Search:Status", searchProtocol)}
	}
	entries, err := h.directorySearch(req.context(), acc, q, maxGALResults)
	if err != nil {
		h.log.Warn("activesync directory could not be searched", "account", acc.Address, "error", err.Error())
		return []*Node{T("Search:Status", searchServerError)}
	}
	lo, hi := 0, maxGALResults-1
	if r := st.Child("Search:Options").ChildText("Search:Range"); r != "" {
		var ok bool
		if lo, hi, ok = parseRange(r); !ok {
			return []*Node{T("Search:Status", searchProtocol)}
		}
	}
	out := []*Node{T("Search:Status", searchOK)}
	n := 0
	for i := lo; i <= hi && i < len(entries); i++ {
		out = append(out, E("Search:Result", galProperties("Search:Properties", entries[i])))
		n++
	}
	if n == 0 {
		out = append(out, E("Search:Result"))
	} else {
		out = append(out, T("Search:Range", strconv.Itoa(lo)+"-"+strconv.Itoa(lo+n-1)))
	}
	return append(out, T("Search:Total", strconv.Itoa(len(entries))))
}

// findGAL answers a Find of the GAL (16.1).
func (h *Handler) findGAL(acc Account, req request, crit *Node) []*Node {
	q := strings.TrimSpace(crit.Child("Find:Query").ChildText("Find:FreeText"))
	if len(q) < minGALQuery || len(q) > maxGALQuery {
		return nil
	}
	entries, err := h.directorySearch(req.context(), acc, q, maxGALResults)
	if err != nil {
		h.log.Warn("activesync directory could not be searched", "account", acc.Address, "error", err.Error())
		return nil
	}
	lo, hi := 0, maxGALResults-1
	if r := crit.Child("Find:Options").ChildText("Find:Range"); r != "" {
		var ok bool
		if lo, hi, ok = parseRange(r); !ok {
			return nil
		}
	}
	var out []*Node
	n := 0
	for i := lo; i <= hi && i < len(entries); i++ {
		out = append(out, E("Find:Result", galProperties("Find:Properties", entries[i])))
		n++
	}
	if n > 0 {
		out = append(out, T("Find:Range", strconv.Itoa(lo)+"-"+strconv.Itoa(lo+n-1)))
	}
	return append(out, T("Find:Total", strconv.Itoa(len(entries))))
}
