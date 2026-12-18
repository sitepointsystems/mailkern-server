// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// JMAP for Sieve Scripts (RFC 9661, work item #835): the mail rules a mailbox runs when a message is delivered.
//
//   - SieveScript/get, /changes, /query, /queryChanges, /set and /validate under urn:ietf:params:jmap:sieve. The
//     scripts are package sieve's language, kept in the mailbox's "sieve" setting (sieve.Load), so they are backed up
//     and restored with it; the delivery runs the active one (package delivery, rules.go).
//   - A script's content is a blob: the client uploads it (POST /jmap/upload, any type) and gives the upload's
//     blobId to SieveScript/set or /validate. A stored script's blobId is "R" and a digest of its content, which
//     the download URL serves and /set and /validate take too.
//   - A script that does not compile is refused with invalidSieve and the line and reason as its description;
//     nothing is stored. A redirect is refused the same way unless its address belongs to a mailbox of the same
//     tenant: forwarding outside is not offered (the owner decides sends to outside).
//   - Limits: sieve.MaxScriptSize bytes a script (tooLarge), sieve.MaxScriptName bytes a name, sieve.MaxScripts
//     scripts (overQuota), sieve.MaxRedirects redirects a run; and the rules' own (sieve.MaxNodes, sieve.RunTime).
//   - Names are unique (alreadyExists); a script created without one is named "Script <n>". isActive is the
//     server's: onSuccessActivateScript and onSuccessDeactivateScript change it once every create, update and
//     destroy of the call succeeded. The active script cannot be destroyed (sieveIsActive).
//   - Each change is logged ("jmap sieve script created", updated, destroyed, activated, deactivated) with the
//     account, the tenant and the script's id, never its text: the mail server's audit trail of a mailbox's own
//     changes, as with identities.
//   - The state counts the changes; SieveScript/changes answers from any state the setting still knows, and
//     /queryChanges is cannotCalculateChanges (the list is at most sieve.MaxScripts long). Push: "SieveScript".

// CapSieve is JMAP for Sieve Scripts (RFC 9661).
const CapSieve = "urn:ietf:params:jmap:sieve"

// sieveImplementation names this implementation in the account capability.
const sieveImplementation = "Mailkern Sieve 1"

func (s *Server) sieveCapability() map[string]any {
	return map[string]any{
		"implementation":      sieveImplementation,
		"maxSizeScriptName":   sieve.MaxScriptName,
		"maxSizeScript":       sieve.MaxScriptSize,
		"maxNumberScripts":    sieve.MaxScripts,
		"maxNumberRedirects":  sieve.MaxRedirects,
		"sieveExtensions":     sieve.Extensions,
		"notificationMethods": nil,
		"externalLists":       nil,
	}
}

// RecipientResolver finds the mailbox of an address, for the redirects of a mail rule.
type RecipientResolver interface {
	Resolve(address string) (store.Mailbox, bool)
}

// SetRecipients gives the server the directory a rule's redirect addresses are checked against. Without it a
// script with a redirect is refused. Call it before Handler.
func (s *Server) SetRecipients(r RecipientResolver) { s.recipients = r }

var sieveProperties = []string{"id", "name", "blobId", "isActive"}

func sieveState(sc sieve.Scripts) string { return strconv.FormatUint(sc.Seq, 10) }

func (s *Server) loadSieve(mb store.Mailbox) (sieve.Scripts, error) {
	if s.store == nil {
		return sieve.Scripts{Version: 1}, nil
	}
	return sieve.Load(s.store, mb)
}

// sieveStateOf is the account's SieveScript state now, for push; "" when the setting cannot be read.
func (s *Server) sieveStateOf(acc Account) string {
	sc, err := s.loadSieve(acc.Mailbox)
	if err != nil {
		return ""
	}
	return sieveState(sc)
}

func scriptObject(sc sieve.Stored, active string) map[string]any {
	return map[string]any{"id": sc.ID, "name": sc.Name, "blobId": sieve.BlobID(sc.Content), "isActive": sc.ID == active}
}

func sieveGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailbox(a.AccountID); e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, sieveProperties, "SieveScript")
	if e != nil {
		return nil, e
	}
	sc, err := c.srv.loadSieve(c.account.Mailbox)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	list, notFound := []map[string]any{}, []string{}
	if a.IDs == nil {
		for _, s := range sc.List {
			list = append(list, only(scriptObject(s, sc.Active), props))
		}
	} else {
		if len(*a.IDs) > c.srv.cfg.MaxObjectsInGet {
			return nil, &methodError{Type: "requestTooLarge"}
		}
		seen := map[string]bool{}
		for _, id := range *a.IDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			i := slices.IndexFunc(sc.List, func(s sieve.Stored) bool { return s.ID == id })
			if i < 0 {
				notFound = append(notFound, id)
				continue
			}
			list = append(list, only(scriptObject(sc.List[i], sc.Active), props))
		}
	}
	return map[string]any{"accountId": *a.AccountID, "state": sieveState(sc), "list": list, "notFound": notFound}, nil
}

func sieveChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailbox(a.AccountID); e != nil {
		return nil, e
	}
	switch {
	case a.SinceState == nil:
		return nil, invalidArguments("sinceState is required.")
	case a.MaxChanges != nil && *a.MaxChanges < 1:
		return nil, invalidArguments("maxChanges is a positive number.")
	}
	sc, err := c.srv.loadSieve(c.account.Mailbox)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	since, err := strconv.ParseUint(*a.SinceState, 10, 64)
	if err != nil || since > sc.Seq || since < sc.Floor || strconv.FormatUint(since, 10) != *a.SinceState {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	}
	created, updated, destroyed := []string{}, []string{}, []string{}
	for _, s := range sc.List {
		switch {
		case s.Created > since:
			created = append(created, s.ID)
		case s.Updated > since:
			updated = append(updated, s.ID)
		}
	}
	for _, t := range sc.Destroyed {
		if t.Seq > since && t.Created <= since {
			destroyed = append(destroyed, t.ID)
		}
	}
	if a.MaxChanges != nil && int64(len(created)+len(updated)+len(destroyed)) > *a.MaxChanges {
		return nil, &methodError{Type: "cannotCalculateChanges", Description: "More changes than maxChanges; get the scripts again."}
	}
	return map[string]any{"accountId": *a.AccountID, "oldState": *a.SinceState, "newState": sieveState(sc), "hasMoreChanges": false,
		"created": created, "updated": updated, "destroyed": destroyed}, nil
}

// sieveFilter is a FilterCondition (name: the name contains it, case-insensitively; isActive) or a FilterOperator.
type sieveFilter struct {
	Operator   *string        `json:"operator"`
	Conditions []*sieveFilter `json:"conditions"`
	Name       *string        `json:"name"`
	IsActive   *bool          `json:"isActive"`
}

func (f *sieveFilter) check(depth int) *methodError {
	if depth > 10 {
		return &methodError{Type: "unsupportedFilter", Description: "The filter nests too deep."}
	}
	if f.Operator != nil {
		if f.Name != nil || f.IsActive != nil || !slices.Contains([]string{"AND", "OR", "NOT"}, *f.Operator) {
			return &methodError{Type: "unsupportedFilter", Description: "A FilterOperator is AND, OR or NOT with conditions."}
		}
		for _, sub := range f.Conditions {
			if sub == nil {
				return &methodError{Type: "unsupportedFilter"}
			}
			if e := sub.check(depth + 1); e != nil {
				return e
			}
		}
	} else if f.Conditions != nil {
		return &methodError{Type: "unsupportedFilter", Description: "conditions go with an operator."}
	}
	return nil
}

func (f *sieveFilter) match(s sieve.Stored, active string) bool {
	if f.Operator != nil {
		switch *f.Operator {
		case "AND":
			for _, sub := range f.Conditions {
				if !sub.match(s, active) {
					return false
				}
			}
			return true
		case "OR":
			for _, sub := range f.Conditions {
				if sub.match(s, active) {
					return true
				}
			}
			return false
		default: // NOT: none of them
			for _, sub := range f.Conditions {
				if sub.match(s, active) {
					return false
				}
			}
			return true
		}
	}
	if f.Name != nil && !strings.Contains(strings.ToLower(s.Name), strings.ToLower(*f.Name)) {
		return false
	}
	if f.IsActive != nil && *f.IsActive != (s.ID == active) {
		return false
	}
	return true
}

// sieveSort is a Comparator of SieveScript/query.
type sieveSort struct {
	Property    string  `json:"property"`
	IsAscending *bool   `json:"isAscending"`
	Collation   *string `json:"collation"`
}

func sieveQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID      *string      `json:"accountId"`
		Filter         *sieveFilter `json:"filter"`
		Sort           []sieveSort  `json:"sort"`
		Position       int64        `json:"position"`
		Anchor         *string      `json:"anchor"`
		AnchorOffset   int64        `json:"anchorOffset"`
		Limit          *int64       `json:"limit"`
		CalculateTotal bool         `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailbox(a.AccountID); e != nil {
		return nil, e
	}
	if a.Filter != nil {
		if e := a.Filter.check(0); e != nil {
			return nil, e
		}
	}
	if a.Limit != nil && *a.Limit < 0 {
		return nil, invalidArguments("limit is not negative.")
	}
	sc, err := c.srv.loadSieve(c.account.Mailbox)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	var list []sieve.Stored
	for _, s := range sc.List {
		if a.Filter == nil || a.Filter.match(s, sc.Active) {
			list = append(list, s)
		}
	}
	for _, so := range a.Sort {
		if so.Property != "name" && so.Property != "isActive" {
			return nil, &methodError{Type: "unsupportedSort", Description: "SieveScript sorts by name or isActive."}
		}
		if so.Collation != nil && *so.Collation != "i;unicode-casemap" && *so.Collation != "i;ascii-casemap" {
			return nil, &methodError{Type: "unsupportedSort", Description: "The collation is not supported."}
		}
	}
	slices.SortStableFunc(list, func(x, y sieve.Stored) int {
		for _, so := range a.Sort {
			var d int
			if so.Property == "name" {
				d = strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
			} else {
				d = boolInt(x.ID == sc.Active) - boolInt(y.ID == sc.Active)
			}
			if so.IsAscending != nil && !*so.IsAscending {
				d = -d
			}
			if d != 0 {
				return d
			}
		}
		return strings.Compare(x.ID, y.ID)
	})
	total := int64(len(list))
	pos := a.Position
	if a.Anchor != nil {
		i := slices.IndexFunc(list, func(s sieve.Stored) bool { return s.ID == *a.Anchor })
		if i < 0 {
			return nil, &methodError{Type: "anchorNotFound"}
		}
		pos = max(int64(i)+a.AnchorOffset, 0)
	} else if pos < 0 {
		pos = max(total+pos, 0)
	}
	pos = min(pos, total)
	end := total
	if a.Limit != nil {
		end = min(pos+*a.Limit, total)
	}
	ids := []string{}
	for _, s := range list[pos:end] {
		ids = append(ids, s.ID)
	}
	out := map[string]any{"accountId": *a.AccountID, "queryState": sieveState(sc), "canCalculateChanges": false, "position": pos, "ids": ids}
	if a.CalculateTotal {
		out["total"] = total
	}
	if a.Limit != nil && *a.Limit < total {
		out["limit"] = *a.Limit
	}
	return out, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func sieveQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string `json:"accountId"`
	}
	raw := map[string]json.RawMessage{"accountId": args["accountId"]}
	if e := decodeArgs(raw, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailbox(a.AccountID); e != nil {
		return nil, e
	}
	return nil, &methodError{Type: "cannotCalculateChanges", Description: "Query the scripts again."}
}

// readScriptBlob reads a script's content from an upload or a stored script's blob; nil and no error when the
// blob is not there.
func (c *call) readScriptBlob(sc sieve.Scripts, blobID string) (*string, *setError, error) {
	if strings.HasPrefix(blobID, "R") {
		for _, s := range sc.List {
			if sieve.BlobID(s.Content) == blobID {
				return &s.Content, nil, nil
			}
		}
		return nil, nil, nil
	}
	u := uploadOf(blobID)
	if u == "" || c.srv.store == nil {
		return nil, nil, nil
	}
	rc, size, err := c.srv.store.OpenUpload(c.account.Mailbox, u)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer rc.Close()
	tooLarge := &setError{Type: "tooLarge", Description: "The script is larger than " + strconv.Itoa(sieve.MaxScriptSize) + " bytes.", Properties: []string{"blobId"}}
	if size > sieve.MaxScriptSize {
		return nil, tooLarge, nil
	}
	data, err := io.ReadAll(io.LimitReader(rc, sieve.MaxScriptSize+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > sieve.MaxScriptSize {
		return nil, tooLarge, nil
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")) // a byte order mark from an editor
	s := string(data)
	return &s, nil, nil
}

// checkScript compiles a script and checks its redirects: the invalidSieve SetError when it cannot be used.
func (c *call) checkScript(content string) *setError {
	script, err := sieve.Compile(content)
	if err != nil {
		return &setError{Type: "invalidSieve", Description: err.Error()}
	}
	for _, addr := range script.RedirectAddresses() {
		if c.srv.recipients == nil {
			return &setError{Type: "invalidSieve", Description: "redirect is not available on this server."}
		}
		mb, ok := c.srv.recipients.Resolve(addr)
		if !ok || mb.Tenant != c.account.Mailbox.Tenant {
			return &setError{Type: "invalidSieve", Description: "redirect to " + printable(addr, 254) + ": a rule forwards only to an address of the same organisation."}
		}
	}
	return nil
}

// scriptContent reads and checks the content a blobId names, for /set and /validate.
func (c *call) scriptContent(sc sieve.Scripts, blobID string) (string, *setError, *methodError) {
	content, se, err := c.readScriptBlob(sc, blobID)
	if err != nil {
		return "", nil, c.storeFailed(err)
	}
	if se != nil {
		return "", se, nil
	}
	if content == nil {
		return "", &setError{Type: "blobNotFound", Description: "No such blob.", Properties: []string{"blobId"}}, nil
	}
	if se := c.checkScript(*content); se != nil {
		return "", se, nil
	}
	return *content, nil, nil
}

func checkScriptName(name string) *setError {
	switch {
	case len(name) > sieve.MaxScriptName:
		return &setError{Type: "tooLarge", Description: "name is over " + strconv.Itoa(sieve.MaxScriptName) + " bytes.", Properties: []string{"name"}}
	case strings.TrimSpace(name) == "" || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl):
		return badProps("name is empty or not plain text.", "name")
	}
	return nil
}

func newScriptID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "S" + hex.EncodeToString(b[:])
}

func sieveSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID                 *string                               `json:"accountId"`
		IfInState                 *string                               `json:"ifInState"`
		Create                    map[string]map[string]json.RawMessage `json:"create"`
		Update                    map[string]map[string]json.RawMessage `json:"update"`
		Destroy                   []string                              `json:"destroy"`
		OnSuccessActivateScript   *string                               `json:"onSuccessActivateScript"`
		OnSuccessDeactivateScript *bool                                 `json:"onSuccessDeactivateScript"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailbox(a.AccountID); e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	c.srv.sieveMu.Lock()
	defer c.srv.sieveMu.Unlock()
	sc, err := c.srv.loadSieve(c.account.Mailbox)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	oldState := sieveState(sc)
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	if a.OnSuccessActivateScript != nil && !strings.HasPrefix(*a.OnSuccessActivateScript, "#") &&
		!slices.ContainsFunc(sc.List, func(s sieve.Stored) bool { return s.ID == *a.OnSuccessActivateScript }) &&
		!slices.Contains(a.Destroy, *a.OnSuccessActivateScript) {
		return nil, invalidArguments("onSuccessActivateScript names no script.")
	}
	seq := sc.Seq + 1
	changed := false
	created, updated, destroyed := map[string]any{}, map[string]any{}, []string{}
	notCreated, notUpdated, notDestroyed := map[string]setError{}, map[string]setError{}, map[string]setError{}
	nameTaken := func(name, except string) string {
		for _, s := range sc.List {
			if s.Name == name && s.ID != except {
				return s.ID
			}
		}
		return ""
	}
	log := func(what, id string) {
		c.srv.log.Info("jmap sieve script "+what, "account", c.account.Address, "tenant", c.account.Tenant, "script", id)
	}

	cids := make([]string, 0, len(a.Create))
	for cid := range a.Create {
		cids = append(cids, cid)
	}
	slices.Sort(cids)
	for _, cid := range cids {
		obj := a.Create[cid]
		var name *string
		var blobID string
		var bad []string
		for k, raw := range obj {
			switch k {
			case "name":
				if json.Unmarshal(raw, &name) != nil {
					bad = append(bad, k)
				}
			case "blobId":
				if json.Unmarshal(raw, &blobID) != nil || blobID == "" {
					bad = append(bad, k)
				}
			case "isActive":
				if !sameJSON(raw, false) {
					bad = append(bad, k)
				}
			default:
				bad = append(bad, k)
			}
		}
		if len(bad) > 0 {
			slices.Sort(bad)
			notCreated[cid] = *badProps("A script is created with a name and a blobId; isActive is set by onSuccessActivateScript.", bad...)
			continue
		}
		if blobID == "" {
			notCreated[cid] = *badProps("blobId is required.", "blobId")
			continue
		}
		if len(sc.List) >= sieve.MaxScripts {
			notCreated[cid] = setError{Type: "overQuota", Description: "An account keeps at most " + strconv.Itoa(sieve.MaxScripts) + " scripts."}
			continue
		}
		n := ""
		if name != nil {
			n = *name
			if se := checkScriptName(n); se != nil {
				notCreated[cid] = *se
				continue
			}
			if other := nameTaken(n, ""); other != "" {
				notCreated[cid] = setError{Type: "alreadyExists", Description: "A script has this name.", ExistingID: other}
				continue
			}
		} else {
			for k := len(sc.List) + 1; ; k++ {
				if n = "Script " + strconv.Itoa(k); nameTaken(n, "") == "" {
					break
				}
			}
		}
		content, se, me := c.scriptContent(sc, blobID)
		if me != nil {
			return nil, me
		}
		if se != nil {
			notCreated[cid] = *se
			continue
		}
		s := sieve.Stored{ID: newScriptID(), Name: n, Content: content, Created: seq, Updated: seq}
		sc.List = append(sc.List, s)
		c.created[cid] = s.ID
		created[cid] = scriptObject(s, sc.Active)
		changed = true
		log("created", s.ID)
	}

	ids := make([]string, 0, len(a.Update))
	for id := range a.Update {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		i := slices.IndexFunc(sc.List, func(s sieve.Stored) bool { return s.ID == id })
		if i < 0 {
			notUpdated[id] = setError{Type: "notFound"}
			continue
		}
		next := sc.List[i]
		var se *setError
		var bad []string
		keys := make([]string, 0, len(a.Update[id]))
		for k := range a.Update[id] {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			raw := a.Update[id][k]
			switch k {
			case "name":
				var n *string
				if json.Unmarshal(raw, &n) != nil || n == nil {
					bad = append(bad, k)
					continue
				}
				if se = checkScriptName(*n); se == nil {
					if other := nameTaken(*n, id); other != "" {
						se = &setError{Type: "alreadyExists", Description: "A script has this name.", ExistingID: other}
					}
				}
				next.Name = *n
			case "blobId":
				var b string
				if json.Unmarshal(raw, &b) != nil || b == "" {
					bad = append(bad, k)
					continue
				}
				var me *methodError
				next.Content, se, me = c.scriptContent(sc, b)
				if me != nil {
					return nil, me
				}
			case "id":
				if !sameJSON(raw, id) {
					bad = append(bad, k)
				}
			case "isActive":
				if !sameJSON(raw, id == sc.Active) {
					bad = append(bad, k)
				}
			default:
				bad = append(bad, k)
			}
			if se != nil {
				break
			}
		}
		if len(bad) > 0 {
			notUpdated[id] = *badProps("A script's name and blobId can be changed; isActive is set by onSuccessActivateScript.", bad...)
			continue
		}
		if se != nil {
			notUpdated[id] = *se
			continue
		}
		updated[id] = nil
		if next.Name != sc.List[i].Name || next.Content != sc.List[i].Content {
			if next.Content != sc.List[i].Content {
				updated[id] = map[string]any{"blobId": sieve.BlobID(next.Content)}
			}
			next.Updated = seq
			sc.List[i] = next
			changed = true
			log("updated", id)
		}
	}

	for _, id := range a.Destroy {
		i := slices.IndexFunc(sc.List, func(s sieve.Stored) bool { return s.ID == id })
		switch {
		case i < 0:
			notDestroyed[id] = setError{Type: "notFound"}
		case id == sc.Active:
			notDestroyed[id] = setError{Type: "sieveIsActive", Description: "Deactivate the script before destroying it."}
		default:
			sc.Destroyed = append(sc.Destroyed, sieve.Tombstone{ID: id, Seq: seq, Created: sc.List[i].Created})
			sc.List = slices.Delete(sc.List, i, i+1)
			destroyed = append(destroyed, id)
			changed = true
			log("destroyed", id)
		}
	}

	if len(notCreated)+len(notUpdated)+len(notDestroyed) == 0 {
		next := sc.Active
		if a.OnSuccessDeactivateScript != nil && *a.OnSuccessDeactivateScript {
			next = ""
		}
		if a.OnSuccessActivateScript != nil {
			if id, ok := c.resolveID(*a.OnSuccessActivateScript); ok && slices.ContainsFunc(sc.List, func(s sieve.Stored) bool { return s.ID == id }) {
				next = id
			}
		}
		if next != sc.Active {
			for i, s := range sc.List {
				if s.ID != sc.Active && s.ID != next {
					continue
				}
				sc.List[i].Updated = seq
				if obj, ok := created[cidOf(c, s.ID, a.Create)]; ok && obj != nil {
					obj.(map[string]any)["isActive"] = s.ID == next
					continue
				}
				up, _ := updated[s.ID].(map[string]any)
				if up == nil {
					up = map[string]any{}
				}
				up["isActive"] = s.ID == next
				updated[s.ID] = up
			}
			if sc.Active != "" {
				log("deactivated", sc.Active)
			}
			if next != "" {
				log("activated", next)
			}
			sc.Active = next
			changed = true
		}
	}

	newState := oldState
	if changed {
		sc.Seq = seq
		if err := sieve.Save(c.srv.store, c.account.Mailbox, sc); err != nil {
			return nil, c.storeFailed(err)
		}
		newState = sieveState(sc)
		c.srv.hub.signal(c.account.Mailbox)
	}
	return map[string]any{"accountId": *a.AccountID, "oldState": oldState, "newState": newState,
		"created": orNil(created), "updated": orNil(updated), "destroyed": orEmptyNil(destroyed),
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed)}, nil
}

// cidOf is the creation id this call made a script under, or "".
func cidOf(c *call, id string, create map[string]map[string]json.RawMessage) string {
	for cid := range create {
		if c.created[cid] == id {
			return cid
		}
	}
	return ""
}

func orEmptyNil(s []string) any {
	if len(s) == 0 {
		return nil
	}
	return s
}

func sieveValidate(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string `json:"accountId"`
		BlobID    *string `json:"blobId"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailbox(a.AccountID); e != nil {
		return nil, e
	}
	if a.BlobID == nil {
		return nil, invalidArguments("blobId is required.")
	}
	sc, err := c.srv.loadSieve(c.account.Mailbox)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	_, se, me := c.scriptContent(sc, *a.BlobID)
	if me != nil {
		return nil, me
	}
	var e any
	if se != nil {
		e = se
	}
	return map[string]any{"accountId": *a.AccountID, "error": e}, nil
}

// openScriptBlob opens a stored script's content by its blob id ("R…"), for the download URL.
func (s *Server) openScriptBlob(mb store.Mailbox, id string) (io.ReadCloser, int64, error) {
	sc, err := s.loadSieve(mb)
	if err != nil {
		return nil, 0, err
	}
	for _, sv := range sc.List {
		if sieve.BlobID(sv.Content) == id {
			return readSeekCloser{bytes.NewReader([]byte(sv.Content))}, int64(len(sv.Content)), nil
		}
	}
	return nil, 0, fs.ErrNotExist
}
