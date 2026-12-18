// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Sharing (M8.2): the owner's side of JMAP sharing (RFC 9670) over the rights of package acl, which IMAP's ACL
// commands change too.
//
//   - Principal/get and Principal/query list the mailboxes of the account's tenant: a mailbox that can log in is
//     an "individual", a shared mailbox a "group". A Principal's id is its mailbox's accountId; the account's own
//     is currentUserPrincipalId. Principals are read-only here: the mailbox file says who exists.
//   - A Mailbox has shareWith: each principal it is shared with and its rights, as MailboxRights. Mailbox/set
//     changes it whole, one principal at a time ("shareWith/<id>") or one right at a time
//     ("shareWith/<id>/<right>"). Only another mailbox of the tenant that can log in may be given rights.
//   - The rights map onto IMAP's (RFC 8621, 2): mayReadItems is "lr", mayAddItems "i", mayRemoveItems "te",
//     maySetSeen "s", maySetKeywords "w", mayCreateChild "k", mayRename and mayDelete "x", maySubmit "p" and
//     mayShare "a". A change of either of mayRename and mayDelete changes both; one true and the other false in
//     the same change is refused.
//   - The other side, reading another account's mail, is the shared accounts of shared.go (M8.2c); over IMAP a
//     folder shared with the account is under "Other Users" or "Shared Folders".

// CapPrincipals is JMAP sharing's principals capability (RFC 9670).
const CapPrincipals = "urn:ietf:params:jmap:principals"

// SetSharing turns sharing on (package acl). Call it before the server serves.
func (s *Server) SetSharing(svc *acl.Service) { s.sharing = svc }

// rightNames are MailboxRights' names, with the IMAP rights each stands for.
var rightNames = []struct {
	name   string
	rights acl.Rights
}{
	{"mayReadItems", acl.Lookup | acl.Read},
	{"mayAddItems", acl.Insert},
	{"mayRemoveItems", acl.DeleteMsg | acl.Expunge},
	{"maySetSeen", acl.Seen},
	{"maySetKeywords", acl.Write},
	{"mayCreateChild", acl.CreateSub},
	{"mayRename", acl.DeleteBox},
	{"mayDelete", acl.DeleteBox},
	{"maySubmit", acl.Post},
	{"mayShare", acl.Admin},
}

// mailboxRights writes IMAP rights as MailboxRights.
func mailboxRights(r acl.Rights) map[string]bool {
	out := make(map[string]bool, len(rightNames))
	for _, n := range rightNames {
		out[n.name] = r.Has(n.rights)
	}
	return out
}

// Answers about rights that cannot be read.
const (
	badRights        = "A principal's rights are MailboxRights."
	badRight         = "A right is one of MailboxRights' names, true or false."
	contraryRenaming = "mayRename and mayDelete are one right here: give both the same value."
)

// parseMailboxRights reads MailboxRights, an object of booleans, every name known, into the rights it gives and those
// it denies. A name left out is in neither. Names that stand for the same right with different values leave it in
// both: the caller refuses that, since there is no telling which of them is meant.
func parseMailboxRights(raw json.RawMessage) (on, off acl.Rights, ok bool) {
	var m map[string]bool
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return 0, 0, false
	}
	for _, n := range rightNames {
		v, given := m[n.name]
		switch {
		case !given:
			continue
		case v:
			on |= n.rights
		default:
			off |= n.rights
		}
		delete(m, n.name)
	}
	return on, off, len(m) == 0
}

// principals are the account's tenant's mailboxes, by address; none without sharing.
func (c *call) principals() []acl.Principal {
	if c.srv.sharing == nil {
		return nil
	}
	return c.srv.sharing.Principals(c.account.Mailbox.Tenant)
}

// principalByID finds a mailbox of the account's tenant by its Principal id.
func (c *call) principalByID(id string) (acl.Principal, bool) {
	for _, p := range c.principals() {
		if accountID(p.Mailbox) == id {
			return p, true
		}
	}
	return acl.Principal{}, false
}

// shareWith is a folder's shareWith: null without sharing, else each grantee's Principal id and rights.
func (c *call) shareWith(h *store.Handle, folder string) any {
	if c.srv.sharing == nil {
		return nil
	}
	grants := c.srv.sharing.Grants(h.Mailbox(), folder)
	out := map[string]any{}
	for addr, r := range grants {
		if p, ok := c.srv.sharing.Principal(addr); ok {
			out[accountID(p.Mailbox)] = mailboxRights(r)
		}
	}
	return out
}

// shareWithPatch reads the shareWith parts of a Mailbox/set update into the grants they lead to: each grantee's
// address and new rights, zero to remove. ok is false when the patch has no shareWith part.
func (c *call) shareWithPatch(h *store.Handle, folder string, patch map[string]json.RawMessage) (map[string]acl.Rights, bool, *setError) {
	bad := func(d string) *setError { return badProps(d, "shareWith") }
	var keys []string
	for k := range patch {
		if k == "shareWith" || strings.HasPrefix(k, "shareWith/") {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, false, nil
	}
	if c.srv.sharing == nil {
		return nil, true, &setError{Type: "forbidden", Description: "Sharing is not on.", Properties: []string{"shareWith"}}
	}
	if len(keys) > acl.MaxGrantsPerFolder {
		return nil, true, bad("Too many changes of shareWith at once.")
	}
	slices.Sort(keys) // "shareWith" first, then each principal before its rights
	current := c.srv.sharing.Grants(h.Mailbox(), folder)
	next := map[string]acl.Rights{}
	for a, r := range current {
		next[a] = r
	}
	grantee := func(id string) (string, *setError) {
		p, ok := c.principalByID(id)
		switch {
		case !ok:
			return "", bad("No principal with that id.")
		case p.Mailbox == h.Mailbox() || p.Shared:
			return "", bad("Rights go only to another mailbox that can log in.")
		}
		return p.Address, nil
	}
	whole := func(raw json.RawMessage) (acl.Rights, *setError) {
		on, off, ok := parseMailboxRights(raw)
		switch {
		case !ok:
			return 0, bad(badRights)
		case on&off != 0:
			return 0, bad(contraryRenaming)
		}
		return on, nil
	}
	type change struct{ on, off acl.Rights }
	single := map[string]change{} // the rights changed one at a time, by address
	for _, k := range keys {
		raw := patch[k]
		parts := strings.Split(k, "/")
		switch len(parts) {
		case 1:
			var m map[string]json.RawMessage
			if string(bytes.TrimSpace(raw)) != "null" && (json.Unmarshal(raw, &m) != nil || m == nil) {
				return nil, true, bad("shareWith is an object of principals, or null.")
			}
			if len(m) > acl.MaxGrantsPerFolder {
				return nil, true, bad("shareWith names too many principals.")
			}
			for a := range next {
				next[a] = 0
			}
			for id, rr := range m {
				addr, se := grantee(id)
				if se != nil {
					return nil, true, se
				}
				r, se := whole(rr)
				if se != nil {
					return nil, true, se
				}
				next[addr] = r
			}
		case 2:
			addr, se := grantee(parts[1])
			if se != nil {
				return nil, true, se
			}
			if string(bytes.TrimSpace(raw)) == "null" {
				next[addr] = 0
				continue
			}
			r, se := whole(raw)
			if se != nil {
				return nil, true, se
			}
			next[addr] = r
		case 3:
			addr, se := grantee(parts[1])
			if se != nil {
				return nil, true, se
			}
			on, off, ok := parseMailboxRights(json.RawMessage(`{` + quoteJSON(parts[2]) + `:` + string(raw) + `}`))
			if !ok {
				return nil, true, bad(badRight)
			}
			ch := single[addr]
			ch.on |= on
			ch.off |= off
			if ch.on&ch.off != 0 {
				return nil, true, bad(contraryRenaming)
			}
			single[addr] = ch
			next[addr] = next[addr]&^off | on
		default:
			return nil, true, &setError{Type: "invalidPatch", Description: "shareWith is patched to a principal's right at most."}
		}
	}
	changes := map[string]acl.Rights{}
	for a, r := range next {
		if r != current[a] {
			changes[a] = r
		}
	}
	return changes, true, nil
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// applyShare writes the grants shareWithPatch read: all of them, or none when one is refused.
func (c *call) applyShare(h *store.Handle, folder string, changes map[string]acl.Rights) (*setError, error) {
	err := c.srv.sharing.GrantAll(h.Mailbox(), folder, changes)
	switch {
	case err == nil:
		return nil, nil
	case errors.Is(err, acl.ErrTooMany):
		return badProps("The mailbox is shared with the most principals it can be.", "shareWith"), nil
	case errors.Is(err, acl.ErrNoPrincipal), errors.Is(err, acl.ErrNotGrantee):
		return badProps("Rights go only to another mailbox that can log in.", "shareWith"), nil
	case errors.Is(err, store.ErrNoFolder):
		return &setError{Type: "notFound"}, nil
	}
	return nil, err
}

// --- Principal/get, /changes, /query, /queryChanges (RFC 9670, 2) ---

var principalProperties = []string{"id", "type", "name", "description", "email", "timeZone", "capabilities", "accounts"}

// principalState names the tenant's list of principals, which changes when the mailbox file or the control plane's
// answer does.
func (c *call) principalState() string {
	h := sha256.New()
	for _, p := range c.principals() {
		h.Write([]byte(p.Address + "\x00" + p.Mailbox.ID + "\x00"))
		if p.Shared {
			h.Write([]byte("shared\x00"))
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func principalObject(p acl.Principal) map[string]any {
	typ := "individual"
	if p.Shared {
		typ = "group"
	}
	return map[string]any{"id": accountID(p.Mailbox), "type": typ, "name": p.Address, "description": nil, "email": p.Address,
		"timeZone": nil, "capabilities": map[string]any{}, "accounts": nil}
}

// checkPrincipalAccount checks the accountId of a Principal method.
func (c *call) checkPrincipalAccount(acct *string) *methodError {
	switch {
	case acct == nil:
		return invalidArguments("accountId is required.")
	case *acct != accountID(c.account.Mailbox):
		return &methodError{Type: "accountNotFound"}
	case c.srv.sharing == nil:
		return &methodError{Type: "serverFail", Description: "Sharing is not on."}
	}
	return nil
}

func principalGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if e := c.checkPrincipalAccount(a.AccountID); e != nil {
		return nil, e
	}
	props := principalProperties
	if a.Properties != nil {
		props = []string{"id"}
		for _, p := range *a.Properties {
			if !slices.Contains(principalProperties, p) {
				return nil, invalidArguments("Principal has no property " + printable(p, 100) + ".")
			}
			if !slices.Contains(props, p) {
				props = append(props, p)
			}
		}
	}
	all := c.principals()
	var ids []string
	if a.IDs != nil {
		ids = *a.IDs
	} else {
		for _, p := range all {
			ids = append(ids, accountID(p.Mailbox))
		}
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet principals."}
	}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		p, ok := c.principalByID(id)
		if !ok {
			notFound = append(notFound, id)
			continue
		}
		obj, out := principalObject(p), map[string]any{}
		for _, k := range props {
			out[k] = obj[k]
		}
		list = append(list, out)
	}
	return map[string]any{"accountId": *a.AccountID, "state": c.principalState(), "list": list, "notFound": notFound}, nil
}

func principalChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if e := c.checkPrincipalAccount(a.AccountID); e != nil {
		return nil, e
	}
	if a.SinceState == nil || a.MaxChanges != nil && *a.MaxChanges < 1 {
		return nil, invalidArguments("sinceState is required and maxChanges is positive.")
	}
	state := c.principalState()
	if *a.SinceState != state {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	}
	return map[string]any{"accountId": *a.AccountID, "oldState": state, "newState": state, "hasMoreChanges": false,
		"created": []string{}, "updated": []string{}, "destroyed": []string{}}, nil
}

// maxPrincipalFilter is the longest text a Principal/query filter compares.
const maxPrincipalFilter = 256

func principalQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID      *string                    `json:"accountId"`
		Filter         map[string]json.RawMessage `json:"filter"`
		Sort           []json.RawMessage          `json:"sort"`
		Position       int64                      `json:"position"`
		Limit          *int64                     `json:"limit"`
		CalculateTotal bool                       `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if e := c.checkPrincipalAccount(a.AccountID); e != nil {
		return nil, e
	}
	if len(a.Sort) > 0 {
		return nil, &methodError{Type: "unsupportedSort", Description: "Principals come by address only."}
	}
	var f struct{ email, name, text, typ string }
	for k, raw := range a.Filter {
		var v string
		if json.Unmarshal(raw, &v) != nil || len(v) > maxPrincipalFilter {
			return nil, &methodError{Type: "unsupportedFilter", Description: "A filter value is a short string."}
		}
		v = strings.ToLower(v)
		switch k {
		case "email":
			f.email = v
		case "name":
			f.name = v
		case "text":
			f.text = v
		case "type":
			f.typ = v
		default:
			return nil, &methodError{Type: "unsupportedFilter", Description: "Principals are filtered by email, name, text and type."}
		}
	}
	if a.Position < 0 || a.Limit != nil && *a.Limit < 0 {
		return nil, invalidArguments("position and limit are not negative.")
	}
	var ids []string
	for _, p := range c.principals() {
		obj := principalObject(p)
		switch {
		case f.email != "" && !strings.Contains(p.Address, f.email),
			f.name != "" && !strings.Contains(p.Address, f.name),
			f.text != "" && !strings.Contains(p.Address, f.text),
			f.typ != "" && obj["type"] != f.typ:
			continue
		}
		ids = append(ids, accountID(p.Mailbox))
	}
	total := len(ids)
	limit := int64(c.srv.cfg.MaxObjectsInGet)
	if a.Limit != nil && *a.Limit < limit {
		limit = *a.Limit
	}
	start := min(a.Position, int64(total))
	end := min(start+limit, int64(total))
	out := map[string]any{"accountId": *a.AccountID, "queryState": c.principalState(), "canCalculateChanges": false,
		"position": start, "ids": append([]string{}, ids[start:end]...)}
	if a.Limit == nil || *a.Limit > limit {
		out["limit"] = limit
	}
	if a.CalculateTotal {
		out["total"] = total
	}
	return out, nil
}

func principalQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string `json:"accountId"`
	}
	raw := map[string]json.RawMessage{"accountId": args["accountId"]}
	if e := decodeArgs(raw, &a); e != nil {
		return nil, e
	}
	if e := c.checkPrincipalAccount(a.AccountID); e != nil {
		return nil, e
	}
	return nil, &methodError{Type: "cannotCalculateChanges"}
}
