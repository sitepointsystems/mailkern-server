// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Identity (RFC 8621, section 6) with a display name and signatures (work item #794).
//
//   - The identities are the mailbox's address ("i1") and its aliases (submission.go): the control plane decides
//     them, so Identity/set never creates or destroys one and never changes its email, replyTo or bcc.
//   - Identity/set updates name, textSignature and htmlSignature (a string, or null for the empty string). Giving
//     another property is invalidProperties, unless it has the value it already has.
//   - They are kept in the mailbox's "identities" setting (store.ReadSetting), keyed by identity id, so they are
//     backed up and restored with the mailbox. A setting for an alias that is gone is dropped on the next write;
//     an alias that comes back gets its id, and so its signature, again.
//   - Limits: name at most maxIdentityName bytes without control characters; textSignature at most
//     maxTextSignature bytes; htmlSignature at most maxHTMLSignature bytes. An htmlSignature with active content
//     (script, frames, objects, forms, meta, link and base elements, event handler attributes, javascript: and
//     vbscript: URLs) is refused. The server does not rewrite HTML: the webmail shows and inserts the signature
//     through the same sanitiser it uses for notes and mail, and this check is a second line.
//   - The Identity state is the alias list's state ("1" without aliases) while nothing is set, and that state with
//     a digest of the setting after the first update, so a change of either is a new state. Identity/changes from
//     an older state is cannotCalculateChanges: the client reads the identities again.
//   - An update is logged ("jmap identity updated", with the account, the identity and the properties changed;
//     never their text): the mail server's audit trail of a mailbox's own changes, as with app passwords.
//   - Push: "Identity" is a type of the event source, with the same state.

const (
	identitiesSetting = "identities"
	maxIdentityName   = 256
	maxTextSignature  = 16 << 10
	maxHTMLSignature  = 64 << 10
)

// identitySettings are the parts of an account's identities that its owner sets, by identity id.
type identitySettings map[string]identitySetting

type identitySetting struct {
	Name          string `json:"name,omitempty"`
	TextSignature string `json:"textSignature,omitempty"`
	HTMLSignature string `json:"htmlSignature,omitempty"`
}

// identitySettingsFile is the setting as stored.
type identitySettingsFile struct {
	Version    int              `json:"version"`
	Identities identitySettings `json:"identities"`
}

// loadIdentities reads an account's identity settings, and a digest of them ("" when none is stored). A setting that
// cannot be read is logged and taken as none, so a damaged file never stops the account from sending; the next
// update writes it again.
func (s *Server) loadIdentities(mb store.Mailbox) (identitySettings, string) {
	if s.store == nil {
		return identitySettings{}, ""
	}
	data, err := s.store.ReadSetting(mb, identitiesSetting)
	if errors.Is(err, fs.ErrNotExist) {
		return identitySettings{}, ""
	}
	var f identitySettingsFile
	if err == nil {
		err = json.Unmarshal(data, &f)
	}
	if err != nil {
		s.log.Warn("jmap identity settings unreadable", "account", accountID(mb), "error", err.Error())
		return identitySettings{}, ""
	}
	if len(f.Identities) == 0 {
		return identitySettings{}, "" // all set back to empty: the same identities as before any setting
	}
	sum := sha256.Sum256(data)
	return f.Identities, hex.EncodeToString(sum[:8])
}

// saveIdentities writes an account's identity settings, keeping only the identities it has.
func (s *Server) saveIdentities(acc Account, set identitySettings) error {
	kept := identitySettings{}
	for _, i := range s.sendIdentities(acc) {
		if v, ok := set[i.id]; ok && v != (identitySetting{}) {
			kept[i.id] = v
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(identitySettingsFile{Version: 1, Identities: kept}); err != nil {
		return err
	}
	return s.store.WriteSetting(acc.Mailbox, identitiesSetting, buf.Bytes())
}

// identityStateFor is the account's Identity state with its settings' digest.
func (s *Server) identityStateFor(acc Account, digest string) string {
	if digest == "" {
		return s.identityStateNow(acc)
	}
	return s.identityStateNow(acc) + "-s" + digest
}

// identityState is the account's Identity state now.
func (s *Server) identityState(acc Account) string {
	_, digest := s.loadIdentities(acc.Mailbox)
	return s.identityStateFor(acc, digest)
}

// object is the Identity as Identity/get answers it. accounts are the session's shared accounts by address
// (delegatedAccounts), for mailkern:accountId; nil when it was not asked for.
func (i accountIdentity) object(set identitySetting, accounts map[string]string) map[string]any {
	if set.Name == "" {
		set.Name = i.name
	}
	return map[string]any{"id": i.id, "name": set.Name, "email": i.email, "replyTo": nil, "bcc": nil,
		"textSignature": set.TextSignature, "htmlSignature": set.HTMLSignature, "mayDelete": false,
		propSendsFor: i.sendsFor(), propSendsForAccount: i.sendsForAccount(accounts)}
}

var identityProperties = []string{"id", "name", "email", "replyTo", "bcc", "textSignature", "htmlSignature", "mayDelete",
	propSendsFor, propSendsForAccount}

func identityGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.submissionAccount(a.AccountID); e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, identityProperties, "Identity")
	if e != nil {
		return nil, e
	}
	settings, digest := c.srv.loadIdentities(c.account.Mailbox)
	list, notFound := []map[string]any{}, []string{}
	var ids []string
	var accounts map[string]string
	for _, i := range c.srv.sendIdentities(c.account) {
		ids = append(ids, i.id)
		if i.delegated && accounts == nil && slices.Contains(props, propSendsForAccount) {
			accounts = c.srv.delegatedAccounts(c.account) // opens the shared mailboxes: only when it is asked for
		}
	}
	if a.IDs != nil {
		ids = *a.IDs
		if len(ids) > c.srv.cfg.MaxObjectsInGet {
			return nil, &methodError{Type: "requestTooLarge"}
		}
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		i, ok := c.srv.sendIdentity(c.account, id)
		if !ok {
			notFound = append(notFound, id)
			continue
		}
		list = append(list, only(i.object(settings[i.id], accounts), props))
	}
	return map[string]any{"accountId": *a.AccountID, "state": c.srv.identityStateFor(c.account, digest), "list": list, "notFound": notFound}, nil
}

func identityChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.submissionAccount(a.AccountID); e != nil {
		return nil, e
	}
	state := c.srv.identityState(c.account)
	switch {
	case a.SinceState == nil:
		return nil, invalidArguments("sinceState is required.")
	case a.MaxChanges != nil && *a.MaxChanges < 1:
		return nil, invalidArguments("maxChanges is a positive number.")
	case *a.SinceState != state:
		return nil, &methodError{Type: "cannotCalculateChanges"}
	}
	return map[string]any{"accountId": *a.AccountID, "oldState": state, "newState": state, "hasMoreChanges": false,
		"created": []string{}, "updated": []string{}, "destroyed": []string{}}, nil
}

func identitySet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string                               `json:"accountId"`
		IfInState *string                               `json:"ifInState"`
		Create    map[string]map[string]json.RawMessage `json:"create"`
		Update    map[string]map[string]json.RawMessage `json:"update"`
		Destroy   []string                              `json:"destroy"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.submissionAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	if m.shared {
		return nil, &methodError{Type: "forbidden", Description: "A shared account's identities are your own; change them in your own account."}
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	// One writer at a time, so two updates never read the same setting and lose one another's change.
	c.srv.identityMu.Lock()
	defer c.srv.identityMu.Unlock()
	settings, digest := c.srv.loadIdentities(c.account.Mailbox)
	state := c.srv.identityStateFor(c.account, digest)
	if a.IfInState != nil && *a.IfInState != state {
		return nil, &methodError{Type: "stateMismatch"}
	}
	forbidden := setError{Type: "forbidden", Description: "The identities are the mailbox's own address and its aliases; they are made and removed with the mailbox, not here."}
	notCreated, notUpdated, notDestroyed := map[string]setError{}, map[string]setError{}, map[string]setError{}
	updated := map[string]any{}
	for cid := range a.Create {
		notCreated[cid] = forbidden
	}
	ids := make([]string, 0, len(a.Update))
	for id := range a.Update {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var changed []string
	var accounts map[string]string
	accountsOf := func() map[string]string { // read once, and only for a patch that gives mailkern:accountId
		if accounts == nil {
			accounts = c.srv.delegatedAccounts(c.account)
		}
		return accounts
	}
	for _, id := range ids {
		ident, ok := c.srv.sendIdentity(c.account, id)
		if !ok {
			notUpdated[id] = setError{Type: "notFound"}
			continue
		}
		next, fields, se := patchIdentity(ident, settings[id], a.Update[id], accountsOf)
		if se != nil {
			notUpdated[id] = *se
			continue
		}
		settings[id] = next
		updated[id] = nil
		if len(fields) > 0 {
			changed = append(changed, id)
			c.srv.log.Info("jmap identity updated", "account", c.account.Address, "tenant", c.account.Tenant,
				"identity", id, "properties", strings.Join(fields, ","))
		}
	}
	for _, id := range a.Destroy {
		if _, ok := c.srv.sendIdentity(c.account, id); ok {
			notDestroyed[id] = forbidden
		} else {
			notDestroyed[id] = setError{Type: "notFound"}
		}
	}
	newState := state
	if len(changed) > 0 {
		if err := c.srv.saveIdentities(c.account, settings); err != nil {
			return nil, c.storeFailed(err)
		}
		newState = c.srv.identityState(c.account)
		c.srv.hub.signal(c.account.Mailbox)
	}
	return map[string]any{"accountId": *a.AccountID, "oldState": state, "newState": newState,
		"created": nil, "updated": orNil(updated), "destroyed": nil,
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed)}, nil
}

// patchIdentity applies an Identity/set update to one identity's setting: the setting after it, and the properties
// whose value changed. accounts gives the session's shared accounts by address (delegatedAccounts), for a patch
// that names mailkern:accountId.
func patchIdentity(ident accountIdentity, cur identitySetting, patch map[string]json.RawMessage, accounts func() map[string]string) (identitySetting, []string, *setError) {
	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	next := cur
	var fields, bad []string
	for _, k := range keys {
		raw := patch[k]
		switch k {
		case "name", "textSignature", "htmlSignature":
			var v *string
			if json.Unmarshal(raw, &v) != nil {
				return cur, nil, badProps(k+" is a string.", k)
			}
			val := ""
			if v != nil {
				val = *v
			}
			if se := checkIdentityValue(k, val); se != nil {
				return cur, nil, se
			}
			field := map[string]*string{"name": &next.Name, "textSignature": &next.TextSignature, "htmlSignature": &next.HTMLSignature}[k]
			if *field != val {
				*field = val
				fields = append(fields, k)
			}
		case "id":
			if !sameJSON(raw, ident.id) {
				bad = append(bad, k)
			}
		case "email":
			if !sameJSON(raw, ident.email) {
				bad = append(bad, k)
			}
		case "replyTo", "bcc":
			if string(bytes.TrimSpace(raw)) != "null" {
				bad = append(bad, k)
			}
		case "mayDelete":
			if !sameJSON(raw, false) {
				bad = append(bad, k)
			}
		case propSendsFor:
			if !sameJSON(raw, ident.sendsFor()) {
				bad = append(bad, k)
			}
		case propSendsForAccount:
			if !sameJSON(raw, ident.sendsForAccount(accounts())) {
				bad = append(bad, k)
			}
		default:
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		return cur, nil, badProps("Only name, textSignature and htmlSignature of an identity can be changed; its address and the rest follow the mailbox.", bad...)
	}
	return next, fields, nil
}

// checkIdentityValue checks one of the properties an owner sets against its limits.
func checkIdentityValue(prop, v string) *setError {
	limit := map[string]int{"name": maxIdentityName, "textSignature": maxTextSignature, "htmlSignature": maxHTMLSignature}[prop]
	if len(v) > limit {
		return &setError{Type: "tooLarge", Description: prop + " is over " + strconv.Itoa(limit) + " bytes.", Properties: []string{prop}}
	}
	if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
		return badProps(prop+" is not valid text.", prop)
	}
	switch prop {
	case "name":
		if strings.ContainsFunc(v, unicode.IsControl) {
			return badProps("name has control characters.", prop)
		}
	case "htmlSignature":
		if why := activeHTML(v); why != "" {
			return badProps("htmlSignature has active content ("+why+"); a signature is formatted text, links and images.", prop)
		}
	}
	return nil
}

var (
	activeElement = regexp.MustCompile(`<\s*/?\s*(script|iframe|frame|frameset|object|embed|applet|form|meta|link|base)\b`)
	eventHandler  = regexp.MustCompile(`<[^>]*[\s"'/]on[a-z]+\s*=`)
)

// activeHTML names the active content in an HTML fragment, or is "". It reads the text the way a browser would for
// the purpose: case folded, entities decoded and the white space and control characters a browser ignores inside a
// URL scheme removed, so neither "JaVaScRiPt:" nor "java&#x09;script:" passes.
func activeHTML(h string) string {
	lower := strings.ToLower(h)
	if m := activeElement.FindStringSubmatch(lower); m != nil {
		return "a " + m[1] + " element"
	}
	if eventHandler.MatchString(lower) {
		return "an event handler attribute"
	}
	decoded := strings.ToLower(html.UnescapeString(html.UnescapeString(lower)))
	if activeElement.MatchString(decoded) || eventHandler.MatchString(decoded) {
		return "encoded markup"
	}
	squeezed := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, decoded)
	for _, scheme := range []string{"javascript:", "vbscript:", "livescript:", "data:text/html"} {
		if strings.Contains(squeezed, scheme) {
			return "a " + strings.TrimSuffix(scheme, ":") + " URL"
		}
	}
	return ""
}
