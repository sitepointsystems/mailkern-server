package jmapd

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Email/set, Email/import and Email/copy (RFC 8621, 4.6 to 4.8; M4.4).
//
//   - create makes a message (emailbuild.go) and appends it to the one mailbox named; update changes keywords and
//     mailboxIds, whole or by patch, and nothing else (an Email is immutable but for those); destroy expunges.
//   - A change of mailbox moves the message and keeps its file, so its id stays (store.Handle.Move).
//   - \Deleted, which has no JMAP keyword, is kept as it is through a keyword update.
//   - Email/import appends a blob as it is: a message of this mailbox or one of its parts until uploads (M4.6).
//   - Email/copy copies between two of the session's accounts: its own and the shared ones (shared.go, M8.2c).
//     The copy keeps the original's keywords and receivedAt unless the create gives them; onSuccessDestroyOriginal
//     destroys the originals in an implicit Email/set of the account they came from. Both accounts the same is
//     invalidArguments; an account the session may not know of is fromAccountNotFound.
//   - In a shared account every change needs the folder's rights (shared.go); one they do not allow is forbidden.

// The Email properties a create may give.
func creatable(p string) bool {
	switch p {
	case "mailboxIds", "keywords", "receivedAt", "bodyValues", "bodyStructure", "textBody", "htmlBody", "attachments":
		return true
	}
	if slices.Contains(headerConvenience, p) {
		return true
	}
	_, ok := parseHeaderProperty(p)
	return ok
}

// maxStoreKeyword is the store's limit on a keyword (an IMAP atom).
const maxStoreKeyword = 64

// toStore splits JMAP keywords into the store's flags and keywords; prop names the property for an error.
func toStore(kws map[string]bool, prop string) (store.Flag, []string, *setError) {
	var flags store.Flag
	var out []string
	for k, v := range kws {
		if !v || !validKeyword(k) || len(k) > maxStoreKeyword {
			return 0, nil, badProps("A keyword is 1 to 64 characters without ( ) { ] % * \" \\ and spaces, set to true.", prop)
		}
		lk := strings.ToLower(k)
		system := false
		for _, sk := range systemKeywords {
			if lk == sk.keyword {
				flags |= sk.flag
				system = true
			}
		}
		if !system && !slices.Contains(out, lk) {
			out = append(out, lk)
		}
	}
	if len(out) > store.MaxKeywordsPerMessage {
		return 0, nil, badProps("Too many keywords on one message.", prop)
	}
	slices.Sort(out)
	return flags, out, nil
}

// oneMailbox reads mailboxIds: exactly one mailbox of the account, as a store folder id.
func (c *call) oneMailbox(v mailboxView, ids map[string]bool, prop string) (string, *setError) {
	var folders []string
	for id, on := range ids {
		if !on {
			return "", badProps("mailboxIds values are true.", prop)
		}
		real, ok := c.resolveID(id)
		s, there := v.byID[real]
		if !ok || !there {
			return "", badProps("mailboxIds names a mailbox that is not there.", prop)
		}
		if !slices.Contains(folders, s.ID) {
			folders = append(folders, s.ID)
		}
	}
	switch {
	case len(folders) == 0:
		return "", badProps("An Email is in one mailbox.", prop)
	case len(folders) > 1:
		return "", &setError{Type: "tooManyMailboxes", Description: "An Email is in exactly one mailbox here (maxMailboxesPerEmail is 1)."}
	}
	return folders[0], nil
}

// appendError maps a store error of an append to a SetError; nil means the store's own failure.
func appendError(err error) *setError {
	switch {
	case errors.Is(err, store.ErrOverQuota):
		return &setError{Type: "overQuota", Description: "The mailbox is full."}
	case errors.Is(err, store.ErrFolderFull):
		return &setError{Type: "overQuota", Description: "The mailbox holds the most messages it can."}
	case errors.Is(err, store.ErrNoFolder):
		return badProps("The mailbox is not there.", "mailboxIds")
	case errors.Is(err, store.ErrNoMessage):
		return &setError{Type: "notFound"}
	}
	return nil
}

func (c *call) domain() string {
	if _, d, ok := strings.Cut(c.account.Address, "@"); ok && d != "" {
		return d
	}
	return "mailkern.invalid"
}

// placement reads mailboxIds, keywords and receivedAt, as create and import give them.
func (c *call) placement(v mailboxView, obj map[string]json.RawMessage) (folder string, flags store.Flag, kws []string, at time.Time, se *setError) {
	var ids map[string]bool
	if raw, ok := obj["mailboxIds"]; !ok || json.Unmarshal(raw, &ids) != nil || ids == nil {
		return "", 0, nil, at, badProps("mailboxIds is required: the one mailbox the Email goes in.", "mailboxIds")
	}
	if folder, se = c.oneMailbox(v, ids, "mailboxIds"); se != nil {
		return
	}
	if raw, ok := obj["keywords"]; ok && string(raw) != "null" {
		var m map[string]bool
		if json.Unmarshal(raw, &m) != nil {
			return "", 0, nil, at, badProps("keywords is a map of keyword to true.", "keywords")
		}
		if flags, kws, se = toStore(m, "keywords"); se != nil {
			return
		}
	}
	at = time.Now()
	if raw, ok := obj["receivedAt"]; ok && string(raw) != "null" {
		var s string
		t, ok := time.Time{}, false
		if json.Unmarshal(raw, &s) == nil {
			t, ok = utcDate(s)
		}
		if !ok {
			return "", 0, nil, at, badProps("receivedAt is a UTCDate.", "receivedAt")
		}
		at = t
	}
	return folder, flags, kws, at, nil
}

func createdObject(m store.Message) map[string]any {
	return map[string]any{"id": emailID(m.Blob), "blobId": "B" + m.Blob, "threadId": threadID(m), "size": m.Size}
}

func (c *call) createEmail(m *mailAcct, ix emailIndex, v mailboxView, obj map[string]json.RawMessage) (map[string]any, *setError, error) {
	h := m.h
	var bad []string
	for k := range obj {
		if !creatable(k) {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return nil, badProps("Not a property a create may give.", bad...), nil
	}
	folder, flags, kws, at, se := c.placement(v, obj)
	if se != nil {
		return nil, se, nil
	}
	if !m.on(folder).Has(acl.Insert) {
		return nil, forbidden("The mailbox does not allow adding Emails."), nil
	}
	flags, kws = allowedFlags(m.on(folder), flags, kws)
	b := &emailBuilder{obj: obj, blobs: c.srv.accountBlobs(h, ix), domain: c.domain(), now: time.Now()}
	msg, se := b.build()
	if se != nil {
		return nil, se, nil
	}
	added, err := h.Append(folder, bytes.NewReader(msg), at, flags, kws)
	if err != nil {
		if se := appendError(err); se != nil {
			return nil, se, nil
		}
		return nil, nil, err
	}
	return createdObject(added), nil, nil
}

// unescapePointer reads one JSON Pointer token (RFC 6901).
func unescapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
}

func (c *call) updateEmail(m *mailAcct, ix emailIndex, v mailboxView, id string, patch map[string]json.RawMessage) (*setError, error) {
	h := m.h
	loc, ok := ix.byBlob[blobOf(id)]
	if !ok {
		return &setError{Type: "notFound"}, nil
	}
	kws := keywordsOf(loc.msg)
	boxes := map[string]bool{mailboxID(loc.folder): true}
	whole := map[string]bool{}
	var bad []string
	for k, raw := range patch {
		root, rest, isPath := strings.Cut(k, "/")
		switch {
		case root != "keywords" && root != "mailboxIds":
			bad = append(bad, k)
			continue
		case !isPath:
			whole[root] = true
			var m map[string]bool
			if json.Unmarshal(raw, &m) != nil || m == nil {
				bad = append(bad, k)
				continue
			}
			if root == "keywords" {
				kws = map[string]bool{}
				for kw, on := range m {
					if !on {
						bad = append(bad, k)
					}
					kws[strings.ToLower(kw)] = true
					if !validKeyword(kw) {
						bad = append(bad, k)
					}
				}
			} else {
				boxes = m
			}
		default:
			if strings.Contains(rest, "/") || rest == "" {
				return &setError{Type: "invalidPatch", Description: "A patch path goes one level into keywords or mailboxIds."}, nil
			}
			key := unescapePointer(rest)
			var on *bool
			if json.Unmarshal(raw, &on) != nil || on != nil && !*on {
				return &setError{Type: "invalidPatch", Description: "A patched keyword or mailbox is true or null."}, nil
			}
			target := boxes
			if root == "keywords" {
				if !validKeyword(key) {
					bad = append(bad, k)
					continue
				}
				key = strings.ToLower(key)
				target = kws
			}
			if on == nil {
				delete(target, key)
			} else {
				target[key] = true
			}
		}
	}
	for k := range patch {
		root, _, isPath := strings.Cut(k, "/")
		if isPath && whole[root] {
			return &setError{Type: "invalidPatch", Description: "A property is patched whole and by path at once."}, nil
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return badProps("Only keywords and mailboxIds of an Email change.", bad...), nil
	}
	flags, list, se := toStore(kws, "keywords")
	if se != nil {
		return se, nil
	}
	flags |= loc.msg.Flags & store.FlagDeleted
	folder, se := c.oneMailbox(v, boxes, "mailboxIds")
	if se != nil {
		return se, nil
	}
	switch {
	case !mayChangeKeywords(m.on(loc.folder), loc.msg, flags, list):
		return forbidden("The mailbox does not allow changing these keywords."), nil
	case folder != loc.folder && !m.on(loc.folder).Has(takeRights):
		return forbidden("The mailbox does not allow taking Emails out."), nil
	case folder != loc.folder && !m.on(folder).Has(acl.Insert):
		return forbidden("The mailbox does not allow adding Emails."), nil
	}
	msg, err := h.SetFlags(loc.folder, loc.msg.UID, flags, list)
	if err == nil && folder != loc.folder {
		msg, err = h.Move(loc.folder, msg.UID, folder)
	}
	if err != nil {
		if se := appendError(err); se != nil {
			return se, nil
		}
		return nil, err
	}
	c.flagJunk(h, v, loc.msg, loc.folder, msg, folder)
	return nil, nil
}

func (c *call) destroyEmail(m *mailAcct, ix emailIndex, id string) (*setError, error) {
	h := m.h
	loc, ok := ix.byBlob[blobOf(id)]
	if !ok {
		return &setError{Type: "notFound"}, nil
	}
	if !m.on(loc.folder).Has(takeRights) {
		return forbidden("The mailbox does not allow removing Emails."), nil
	}
	done, err := h.Expunge(loc.folder, []uint32{loc.msg.UID})
	switch {
	case err != nil && appendError(err) != nil:
		return appendError(err), nil
	case err != nil:
		return nil, err
	case len(done) == 0:
		return &setError{Type: "notFound"}, nil
	}
	return nil, nil
}

type emailSetArgs struct {
	AccountID *string                               `json:"accountId"`
	IfInState *string                               `json:"ifInState"`
	Create    map[string]map[string]json.RawMessage `json:"create"`
	Update    map[string]map[string]json.RawMessage `json:"update"`
	Destroy   []string                              `json:"destroy"`
	// kept are Emails whose implicit destroy is not carried out, with why (linkedsend.go)
	kept map[string]string
}

func emailSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a emailSetArgs
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	return c.runEmailSet(m, a)
}

// runEmailSet is Email/set after its arguments are read; EmailSubmission/set runs it for its onSuccess changes.
func (c *call) runEmailSet(m *mailAcct, a emailSetArgs) (map[string]any, *methodError) {
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	for cid, obj := range a.Create {
		if !validID(cid) || obj == nil {
			return nil, invalidArguments("A creation id is not an Id, or its object is null.")
		}
	}
	for _, patch := range a.Update {
		if patch == nil {
			return nil, invalidArguments("A patch is null.")
		}
	}
	old := m.state()
	if a.IfInState != nil && *a.IfInState != old {
		return nil, &methodError{Type: "stateMismatch"}
	}
	r := mailboxSetResult{created: map[string]any{}, updated: map[string]any{}, notCreated: map[string]setError{}, notUpdated: map[string]setError{}, notDestroyed: map[string]setError{}}
	ix, err := m.index()
	if err != nil {
		return nil, c.storeFailed(err)
	}
	v := m.names()
	cids := make([]string, 0, len(a.Create))
	for cid := range a.Create {
		cids = append(cids, cid)
	}
	slices.Sort(cids)
	for _, cid := range cids {
		obj, se, err := c.createEmail(m, ix, v, a.Create[cid])
		switch {
		case err != nil:
			return nil, c.storeFailed(err)
		case se != nil:
			r.notCreated[cid] = *se
		default:
			r.created[cid] = obj
			c.created[cid] = obj["id"].(string)
		}
	}
	if len(r.created) > 0 {
		if ix, err = m.index(); err != nil {
			return nil, c.storeFailed(err)
		}
	}
	ids := make([]string, 0, len(a.Update))
	for id := range a.Update {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, given := range ids {
		id, ok := c.resolveID(given)
		if !ok {
			r.notUpdated[given] = setError{Type: "notFound"}
			continue
		}
		se, err := c.updateEmail(m, ix, v, id, a.Update[given])
		switch {
		case err != nil:
			return nil, c.storeFailed(err)
		case se != nil:
			r.notUpdated[given] = *se
		default:
			r.updated[id] = nil
		}
	}
	if len(r.updated) > 0 {
		if ix, err = m.index(); err != nil {
			return nil, c.storeFailed(err)
		}
	}
	for _, given := range a.Destroy {
		id, ok := c.resolveID(given)
		if !ok {
			r.notDestroyed[given] = setError{Type: "notFound"}
			continue
		}
		if why := a.kept[id]; why != "" {
			r.notDestroyed[given] = setError{Type: "serverFail", Description: why}
			continue
		}
		se, err := c.destroyEmail(m, ix, id)
		switch {
		case err != nil:
			return nil, c.storeFailed(err)
		case se != nil:
			r.notDestroyed[given] = *se
		default:
			r.destroyed = append(r.destroyed, id)
		}
	}
	var destroyed any
	if len(r.destroyed) > 0 {
		destroyed = r.destroyed
	}
	return map[string]any{
		"accountId": m.id, "oldState": old, "newState": m.state(),
		"created": orNil(r.created), "updated": orNil(r.updated), "destroyed": destroyed,
		"notCreated": orNil(r.notCreated), "notUpdated": orNil(r.notUpdated), "notDestroyed": orNil(r.notDestroyed),
	}, nil
}

func emailImport(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string                               `json:"accountId"`
		IfInState *string                               `json:"ifInState"`
		Emails    map[string]map[string]json.RawMessage `json:"emails"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.Emails == nil {
		return nil, invalidArguments("emails is required.")
	}
	if len(a.Emails) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet emails."}
	}
	h := m.h
	old := m.state()
	if a.IfInState != nil && *a.IfInState != old {
		return nil, &methodError{Type: "stateMismatch"}
	}
	ix, err := m.index()
	if err != nil {
		return nil, c.storeFailed(err)
	}
	v := m.names()
	blobs := c.srv.accountBlobs(h, ix)
	created, notCreated := map[string]any{}, map[string]setError{}
	cids := make([]string, 0, len(a.Emails))
	for cid, obj := range a.Emails {
		if !validID(cid) || obj == nil {
			return nil, invalidArguments("A creation id is not an Id, or its object is null.")
		}
		cids = append(cids, cid)
	}
	slices.Sort(cids)
	for _, cid := range cids {
		obj := a.Emails[cid]
		var bad []string
		for k := range obj {
			if k != "blobId" && k != "mailboxIds" && k != "keywords" && k != "receivedAt" {
				bad = append(bad, k)
			}
		}
		if len(bad) > 0 {
			slices.Sort(bad)
			notCreated[cid] = *badProps("An EmailImport has blobId, mailboxIds, keywords and receivedAt.", bad...)
			continue
		}
		folder, flags, kws, at, se := c.placement(v, obj)
		if se != nil {
			notCreated[cid] = *se
			continue
		}
		if !m.on(folder).Has(acl.Insert) {
			notCreated[cid] = *forbidden("The mailbox does not allow adding Emails.")
			continue
		}
		flags, kws = allowedFlags(m.on(folder), flags, kws)
		var blobID string
		if json.Unmarshal(obj["blobId"], &blobID) != nil {
			notCreated[cid] = *badProps("blobId is required.", "blobId")
			continue
		}
		data, found, err := blobs(blobID, maxCreatedEmail)
		var bf *buildFail
		switch {
		case errors.As(err, &bf):
			notCreated[cid] = bf.se
			continue
		case err != nil:
			return nil, c.storeFailed(err)
		case !found:
			notCreated[cid] = setError{Type: "blobNotFound", Description: "The blob is not here, or the upload has expired."}
			continue
		}
		msg, perr := mimeparse.Parse(bytes.NewReader(data), int64(len(data)), mimeparse.DefaultLimits())
		var refused *mimeparse.Refusal
		if perr != nil && !errors.As(perr, &refused) || perr == nil && len(msg.Fields) == 0 {
			notCreated[cid] = setError{Type: "invalidEmail", Description: "The blob is not a message with a header."}
			continue
		}
		added, err := h.Append(folder, bytes.NewReader(data), at, flags, kws)
		if err != nil {
			if se := appendError(err); se != nil {
				notCreated[cid] = *se
				continue
			}
			return nil, c.storeFailed(err)
		}
		created[cid] = createdObject(added)
		c.created[cid] = emailID(added.Blob)
	}
	return map[string]any{"accountId": *a.AccountID, "oldState": old, "newState": m.state(),
		"created": orNil(created), "notCreated": orNil(notCreated)}, nil
}

func emailCopy(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		FromAccountID            *string                               `json:"fromAccountId"`
		IfFromInState            *string                               `json:"ifFromInState"`
		AccountID                *string                               `json:"accountId"`
		IfInState                *string                               `json:"ifInState"`
		Create                   map[string]map[string]json.RawMessage `json:"create"`
		OnSuccessDestroyOriginal bool                                  `json:"onSuccessDestroyOriginal"`
		DestroyFromIfInState     *string                               `json:"destroyFromIfInState"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	to, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	switch {
	case a.FromAccountID == nil:
		return nil, invalidArguments("fromAccountId is required.")
	case *a.FromAccountID == *a.AccountID:
		return nil, invalidArguments("Email/copy copies between two accounts; within one, use Email/set.")
	case a.Create == nil:
		return nil, invalidArguments("create is required.")
	case len(a.Create) > c.srv.cfg.MaxObjectsInSet:
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	from, e := c.mailAccount(a.FromAccountID)
	if e != nil {
		return nil, &methodError{Type: "fromAccountNotFound"}
	}
	fromState, old := from.state(), to.state()
	if a.IfFromInState != nil && *a.IfFromInState != fromState || a.IfInState != nil && *a.IfInState != old {
		return nil, &methodError{Type: "stateMismatch"}
	}
	fix, err := from.index()
	if err != nil {
		return nil, c.storeFailed(err)
	}
	v := to.names()
	cids := make([]string, 0, len(a.Create))
	for cid, obj := range a.Create {
		if !validID(cid) || obj == nil {
			return nil, invalidArguments("A creation id is not an Id, or its object is null.")
		}
		cids = append(cids, cid)
	}
	slices.Sort(cids)
	created, notCreated := map[string]any{}, map[string]setError{}
	var originals []string
	for _, cid := range cids {
		obj := a.Create[cid]
		var bad []string
		for k := range obj {
			if k != "id" && k != "mailboxIds" && k != "keywords" && k != "receivedAt" {
				bad = append(bad, k)
			}
		}
		if len(bad) > 0 {
			slices.Sort(bad)
			notCreated[cid] = *badProps("An Email to copy has id, mailboxIds, keywords and receivedAt.", bad...)
			continue
		}
		var given string
		if json.Unmarshal(obj["id"], &given) != nil {
			notCreated[cid] = *badProps("id is the Email to copy.", "id")
			continue
		}
		srcID, ok := c.resolveID(given)
		loc, there := fix.byBlob[blobOf(srcID)]
		if !ok || !there {
			notCreated[cid] = setError{Type: "notFound"}
			continue
		}
		folder, flags, kws, at, se := c.placement(v, obj)
		if se != nil {
			notCreated[cid] = *se
			continue
		}
		if _, ok := obj["keywords"]; !ok {
			flags, kws = loc.msg.Flags&^store.FlagDeleted, loc.msg.Keywords
		}
		if _, ok := obj["receivedAt"]; !ok {
			at = loc.msg.InternalDate
		}
		if !to.on(folder).Has(acl.Insert) {
			notCreated[cid] = *forbidden("The mailbox does not allow adding Emails.")
			continue
		}
		flags, kws = allowedFlags(to.on(folder), flags, kws)
		rc, err := from.h.OpenMessage(loc.msg)
		if err != nil {
			notCreated[cid] = setError{Type: "notFound"} // expunged since the index
			continue
		}
		added, err := to.h.Append(folder, rc, at, flags, kws)
		rc.Close()
		if err != nil {
			if se := appendError(err); se != nil {
				notCreated[cid] = *se
				continue
			}
			return nil, c.storeFailed(err)
		}
		created[cid] = createdObject(added)
		c.created[cid] = emailID(added.Blob)
		if a.OnSuccessDestroyOriginal {
			originals = append(originals, emailID(loc.msg.Blob))
		}
	}
	res := map[string]any{"fromAccountId": from.id, "accountId": to.id, "oldState": old, "newState": to.state(),
		"created": orNil(created), "notCreated": orNil(notCreated)}
	if len(originals) == 0 {
		return res, nil
	}
	// The originals go in an implicit Email/set of the account they came from (RFC 8621, 4.7).
	setRes, merr := c.runEmailSet(from, emailSetArgs{AccountID: &from.id, IfInState: a.DestroyFromIfInState, Destroy: originals})
	if merr != nil {
		return withFollowUps{main: res, then: []followUp{{name: "error", args: merr}}}, nil
	}
	return withFollowUps{main: res, then: []followUp{{name: "Email/set", args: setRes}}}, nil
}
