// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/mail"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Notes over JMAP (work item #730; docs/MAILSERVER.md section 7, "Notes").
//
// There is no JMAP notes standard: no IETF draft and no capability or data type in IANA's JMAP registries
// (checked 2026-12-10). So notes are a Mailkern capability, CapNotes, a URL on Mailkern's own domain as RFC 8620,
// section 2 requires of a vendor extension, with a Note type and the standard methods Note/get, Note/changes,
// Note/query, Note/queryChanges and Note/set. The notes are the messages of the Notes folders in Apple's format
// (package applenote), so the same notes are also plain Email objects in the Notes mailbox for a JMAP client that
// knows nothing of this capability, and the iPhone's Notes app reads and writes them over IMAP. There is one store.
//
//   - A Note id is applenote.NoteID of the note's identifier (X-Universally-Unique-Identifier): it stays the same
//     when the note is edited, by the Notes app (which appends the new version and expunges the old) or by
//     Note/set. emailId and blobId name the message holding the current version and change with each edit.
//   - Properties: id, uid, mailboxId (the Notes folder it is in: "Notes" or a folder below it; there is no other
//     folder model), title (the Subject), html (the HTML document as stored), text (a plain-text projection of
//     html), categories (the Keywords field, work item #781: what an extension's notes may call categories),
//     isTruncated (html was cut at the read limit), created (X-Mail-Created-Date), updated (Date), size, emailId,
//     blobId, and attachments (EmailBodyPart objects of the other parts, read-only, downloaded by blobId).
//   - The state is a digest of every note's id, message and folder, so it changes only when a note does. The
//     server keeps the note list of the last states it gave per account in memory (noteSnapshots), and /changes
//     and /queryChanges compare with it; a state it no longer has, or one from before a restart, is
//     cannotCalculateChanges.
//   - Note/set writes notes as single-part HTML messages (applenote.Build). A note with attachments cannot be
//     edited through JMAP (forbidden): the format of Apple's attachments is not verified, and an edit would drop
//     them. Moving it (mailboxId alone) and destroying it are allowed.
//   - Push: "Note" is a type of the event source, with the same state.

// CapNotes is Mailkern's notes capability.
const CapNotes = "https://mailkern.com/jmap/notes"

// notesCapability is the account's notes capability.
func (s *Server) notesCapability() map[string]any {
	return map[string]any{
		"maxSizeNoteHtml":      applenote.MaxHTML,
		"maxSizeNoteTitle":     applenote.MaxTitle,
		"notesFolder":          applenote.Folder,
		"mayCreateAttachments": false,
		"noteQuerySortOptions": noteSorts,
	}
}

var (
	noteProperties   = []string{"id", "uid", "mailboxId", "title", "html", "text", "categories", "isTruncated", "created", "updated", "size", "emailId", "blobId", "attachments"}
	noteBodyProps    = []string{"html", "text", "isTruncated", "attachments"}
	noteSorts        = []string{"updated", "created", "title"}
	noteServerSet    = []string{"id", "isTruncated", "created", "updated", "size", "emailId", "blobId", "attachments"}
	noteAttachProps  = []string{"partId", "blobId", "size", "name", "type", "disposition", "cid"}
	maxNoteSnapshots = 16   // states remembered per account
	maxNoteAccounts  = 4096 // accounts whose states are remembered
)

// --- the head of a note message, cached by message ---

type noteHead struct {
	note             bool
	uid              string
	title            string
	created, updated time.Time
	categories       []string
}

type noteKey struct {
	mb   store.Mailbox
	blob string
}

const maxNoteHeads = 50_000

type noteHeadCache struct {
	mu  sync.Mutex
	max int
	ll  *list.List
	m   map[noteKey]*list.Element
}

type noteHeadEntry struct {
	key noteKey
	h   noteHead
}

func newNoteHeadCache(max int) *noteHeadCache {
	return &noteHeadCache{max: max, ll: list.New(), m: map[noteKey]*list.Element{}}
}

func (c *noteHeadCache) get(k noteKey) (noteHead, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[k]; ok {
		c.ll.MoveToFront(e)
		return e.Value.(*noteHeadEntry).h, true
	}
	return noteHead{}, false
}

func (c *noteHeadCache) put(k noteKey, h noteHead) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[k]; ok {
		return
	}
	c.m[k] = c.ll.PushFront(&noteHeadEntry{key: k, h: h})
	for c.ll.Len() > c.max {
		last := c.ll.Back()
		c.ll.Remove(last)
		delete(c.m, last.Value.(*noteHeadEntry).key)
	}
}

func fieldDate(fields []mailtext.Field, name string) (time.Time, bool) {
	raw, ok := mailtext.LastValue(fields, name)
	if !ok {
		return time.Time{}, false
	}
	t, err := mail.ParseDate(strings.TrimSpace(mailtext.Unfold(raw)))
	return t, err == nil
}

// readNoteHead reads whether a message is a note, and its identifier, title and times.
func readNoteHead(om *openedMessage) noteHead {
	typ, ok := mailtext.LastValue(om.Fields, applenote.TypeField)
	if !ok || !applenote.IsNoteType(mailtext.Unfold(typ)) {
		return noteHead{}
	}
	h := noteHead{note: true, created: om.m.InternalDate, updated: om.m.InternalDate}
	if raw, ok := mailtext.LastValue(om.Fields, applenote.UIDField); ok {
		if u := strings.TrimSpace(mailtext.Unfold(raw)); u != "" && len(u) <= 1024 {
			h.uid = u
		}
	}
	if raw, ok := mailtext.LastValue(om.Fields, "Subject"); ok {
		h.title = mailtext.AsText(raw)
	}
	if t, ok := fieldDate(om.Fields, "Date"); ok {
		h.updated = t
		h.created = t
	}
	if t, ok := fieldDate(om.Fields, applenote.CreatedField); ok {
		h.created = t
	}
	if raw, ok := mailtext.LastValue(om.Fields, applenote.KeywordsField); ok && len(raw) <= 64<<10 {
		h.categories = applenote.ParseCategories(raw)
	}
	return h
}

// noteHead gives a message's note head, from the cache or the file; false when the file cannot be read.
func (s *Server) noteHead(h *store.Handle, m store.Message) (noteHead, bool) {
	k := noteKey{mb: h.Mailbox(), blob: m.Blob}
	if nh, ok := s.noteHeads.get(k); ok {
		return nh, true
	}
	om, err := openMessage(h, m)
	if err != nil {
		return noteHead{}, false
	}
	defer om.close()
	nh := noteHead{}
	if om.Parsed != nil {
		nh = readNoteHead(om)
	}
	s.noteHeads.put(k, nh)
	return nh, true
}

// --- the notes of a mailbox at one moment ---

type noteEntry struct {
	id     string
	head   noteHead
	folder string // the store folder of the current version
	msg    store.Message
	copies []emailLoc // every message of the note, the current version among them
}

func (e *noteEntry) version() string { return e.msg.Blob + "/" + e.folder }

type notesView struct {
	byID     map[string]*noteEntry
	ids      []string          // sorted
	folders  map[string]string // the Notes folders: store id to full name
	versions map[string]string // note id to version
	state    string
}

// newer: whether a message is a later version of a note than the entry's.
func newer(h noteHead, m store.Message, e *noteEntry) bool {
	switch {
	case !h.updated.Equal(e.head.updated):
		return h.updated.After(e.head.updated)
	case !m.InternalDate.Equal(e.msg.InternalDate):
		return m.InternalDate.After(e.msg.InternalDate)
	case m.UID != e.msg.UID:
		return m.UID > e.msg.UID
	}
	return m.Blob > e.msg.Blob
}

// notesState is the state of a note list: a digest of each note's id and version.
func notesState(versions map[string]string) string {
	ids := make([]string, 0, len(versions))
	for id := range versions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	sum := sha256.New()
	for _, id := range ids {
		sum.Write([]byte(id + "\x00" + versions[id] + "\n"))
	}
	return "n" + hex.EncodeToString(sum.Sum(nil)[:10])
}

// loadNotes lists the notes of a mailbox and remembers the list under its state.
func (s *Server) loadNotes(h *store.Handle) *notesView {
	v := &notesView{byID: map[string]*noteEntry{}, folders: map[string]string{}, versions: map[string]string{}}
	for _, fi := range h.Folders() {
		if !applenote.InNotes(fi.Name) {
			continue
		}
		v.folders[fi.ID] = fi.Name
		msgs, err := h.Messages(fi.ID)
		if err != nil {
			continue // a damaged folder is stopped and logged by the store
		}
		for _, m := range msgs {
			nh, ok := s.noteHead(h, m)
			if !ok || !nh.note {
				continue
			}
			key := "uid:" + nh.uid
			if nh.uid == "" {
				key = "blob:" + m.Blob
			}
			id := applenote.NoteID(key)
			e := v.byID[id]
			switch {
			case e == nil:
				e = &noteEntry{id: id, head: nh, folder: fi.ID, msg: m}
				v.byID[id] = e
			case newer(nh, m, e):
				e.head, e.folder, e.msg = nh, fi.ID, m
			}
			e.copies = append(e.copies, emailLoc{folder: fi.ID, msg: m})
		}
	}
	for id, e := range v.byID {
		v.ids = append(v.ids, id)
		v.versions[id] = e.version()
	}
	slices.Sort(v.ids)
	v.state = notesState(v.versions)
	s.noteSnaps.put(h.Mailbox(), v.state, v.versions)
	return v
}

// --- the note lists of the states given out ---

type noteSnapshots struct {
	mu sync.Mutex
	by map[store.Mailbox]*snapRing
}

type snapRing struct {
	order []string
	m     map[string]map[string]string
}

func (n *noteSnapshots) put(mb store.Mailbox, state string, versions map[string]string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.by == nil {
		n.by = map[store.Mailbox]*snapRing{}
	}
	r := n.by[mb]
	if r == nil {
		if len(n.by) >= maxNoteAccounts {
			for k := range n.by { // forget one account's states
				delete(n.by, k)
				break
			}
		}
		r = &snapRing{m: map[string]map[string]string{}}
		n.by[mb] = r
	}
	if _, ok := r.m[state]; ok {
		return
	}
	r.m[state] = versions
	r.order = append(r.order, state)
	if len(r.order) > maxNoteSnapshots {
		delete(r.m, r.order[0])
		r.order = slices.Clone(r.order[1:])
	}
}

func (n *noteSnapshots) get(mb store.Mailbox, state string) (map[string]string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if r := n.by[mb]; r != nil {
		v, ok := r.m[state]
		return v, ok
	}
	return nil, false
}

// noteDiff is what changed between two note lists, each list sorted by id.
func noteDiff(old, now map[string]string) (created, updated, destroyed []string) {
	for id, ver := range now {
		switch was, ok := old[id]; {
		case !ok:
			created = append(created, id)
		case was != ver:
			updated = append(updated, id)
		}
	}
	for id := range old {
		if _, ok := now[id]; !ok {
			destroyed = append(destroyed, id)
		}
	}
	slices.Sort(created)
	slices.Sort(updated)
	slices.Sort(destroyed)
	return
}

// --- reading a note ---

// noteReader reads note bodies within a budget for one call.
type noteReader struct {
	c      *call
	h      *store.Handle
	budget int
}

type noteBody struct {
	html        string
	truncated   bool
	attachments []map[string]any
	multipart   bool
}

// body reads a note's HTML (the first HTML part, or a text part made HTML) and its attachments.
func (r *noteReader) body(e *noteEntry, limit int) (noteBody, error) {
	om, err := openMessage(r.h, e.msg)
	if err != nil {
		return noteBody{}, err
	}
	defer om.close()
	nb := noteBody{attachments: []map[string]any{}}
	if om.Parsed == nil {
		return nb, nil
	}
	nb.multipart = om.Tree.Multipart
	_, html, attachments := om.BodyLists()
	limit = max(0, min(limit, r.budget))
	var part *mailtext.Part
	for _, p := range html {
		if p.Type == "text/html" || p.Type == "text/plain" {
			part = p
			break
		}
	}
	if part != nil {
		v := om.value(part.Index, limit)
		r.budget -= len(v.Value)
		nb.html, nb.truncated = strings.TrimRight(v.Value, "\r\n"), v.IsTruncated
		if part.Type == "text/plain" {
			nb.html = applenote.FromText(nb.html)
		}
	}
	for _, p := range attachments {
		nb.attachments = append(nb.attachments, om.partObject(p, noteAttachProps, false))
	}
	return nb, nil
}

func noteTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// object is a Note with the properties asked for.
func (r *noteReader) object(e *noteEntry, props []string) (map[string]any, error) {
	var nb noteBody
	for _, p := range props {
		if slices.Contains(noteBodyProps, p) {
			var err error
			if nb, err = r.body(e, maxBodyValue); err != nil {
				return nil, err
			}
			break
		}
	}
	out := map[string]any{}
	for _, p := range props {
		switch p {
		case "id":
			out[p] = e.id
		case "uid":
			out[p] = nilIf(e.head.uid == "", e.head.uid)
		case "mailboxId":
			out[p] = mailboxID(e.folder)
		case "title":
			out[p] = e.head.title
		case "html":
			out[p] = nb.html
		case "text":
			out[p] = applenote.Text(nb.html)
		case "categories":
			out[p] = orEmpty(e.head.categories)
		case "isTruncated":
			out[p] = nb.truncated
		case "created":
			out[p] = noteTime(e.head.created)
		case "updated":
			out[p] = noteTime(e.head.updated)
		case "size":
			out[p] = e.msg.Size
		case "emailId":
			out[p] = emailID(e.msg.Blob)
		case "blobId":
			out[p] = "B" + e.msg.Blob
		case "attachments":
			out[p] = nb.attachments
		}
	}
	return out, nil
}

// noteByID finds a note by its id or a creation reference.
func (c *call) noteByID(v *notesView, id string) *noteEntry {
	real, ok := c.resolveID(id)
	if !ok {
		return nil
	}
	return v.byID[real]
}

// --- Note/get ---

func noteGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	h, e := c.mailbox(a.AccountID)
	if e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, noteProperties, "Note")
	if e != nil {
		return nil, e
	}
	v := c.srv.loadNotes(h)
	ids := v.ids
	if a.IDs != nil {
		ids = *a.IDs
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet notes."}
	}
	r := &noteReader{c: c, h: h, budget: maxBodyValueTotal}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		ne := c.noteByID(v, id)
		if ne == nil {
			notFound = append(notFound, id)
			continue
		}
		obj, err := r.object(ne, props)
		if err != nil {
			notFound = append(notFound, id) // expunged between the list and the read
			continue
		}
		list = append(list, obj)
	}
	return map[string]any{"accountId": *a.AccountID, "state": v.state, "list": list, "notFound": orEmpty(notFound)}, nil
}

// --- Note/changes ---

func noteChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	h, e := c.mailbox(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.SinceState == nil {
		return nil, invalidArguments("sinceState is required.")
	}
	limit := c.srv.cfg.MaxObjectsInGet
	if a.MaxChanges != nil {
		if *a.MaxChanges < 1 {
			return nil, invalidArguments("maxChanges must be above 0.")
		}
		limit = int(min(*a.MaxChanges, int64(limit)))
	}
	v := c.srv.loadNotes(h)
	old, ok := c.srv.noteSnaps.get(h.Mailbox(), *a.SinceState)
	if !ok {
		return nil, &methodError{Type: "cannotCalculateChanges", Description: "The notes of that state are not known; get them again."}
	}
	created, updated, destroyed := noteDiff(old, v.versions)
	newState, more := v.state, false
	if len(created)+len(updated)+len(destroyed) > limit {
		// The first changes by id, and a state of their own for the list they lead to.
		all := append(append(slices.Clone(created), updated...), destroyed...)
		slices.Sort(all)
		take := map[string]bool{}
		for _, id := range all[:limit] {
			take[id] = true
		}
		keep := func(l []string) []string { return slices.DeleteFunc(l, func(id string) bool { return !take[id] }) }
		created, updated, destroyed = keep(created), keep(updated), keep(destroyed)
		mid := map[string]string{}
		for id, ver := range old {
			mid[id] = ver
		}
		for _, id := range append(slices.Clone(created), updated...) {
			mid[id] = v.versions[id]
		}
		for _, id := range destroyed {
			delete(mid, id)
		}
		newState, more = notesState(mid), true
		c.srv.noteSnaps.put(h.Mailbox(), newState, mid)
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": *a.SinceState, "newState": newState, "hasMoreChanges": more,
		"created": orEmpty(created), "updated": orEmpty(updated), "destroyed": orEmpty(destroyed),
	}, nil
}

// --- Note/query and Note/queryChanges ---

type noteFilter struct {
	op            string // "" for a condition, else AND, OR or NOT
	conds         []*noteFilter
	inMailbox     *string
	text, title   *string
	after, before *time.Time
}

func parseNoteFilter(c *call, raw json.RawMessage, budget *int) (*noteFilter, *methodError) {
	if *budget--; *budget < 0 {
		return nil, &methodError{Type: "unsupportedFilter", Description: "The filter has too many conditions."}
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, invalidArguments("A filter is an object.")
	}
	f := &noteFilter{}
	if opRaw, ok := obj["operator"]; ok {
		if json.Unmarshal(opRaw, &f.op) != nil || (f.op != "AND" && f.op != "OR" && f.op != "NOT") || len(obj) != 2 {
			return nil, &methodError{Type: "unsupportedFilter", Description: "A FilterOperator is an operator AND, OR or NOT with conditions."}
		}
		var conds []json.RawMessage
		if json.Unmarshal(obj["conditions"], &conds) != nil {
			return nil, &methodError{Type: "unsupportedFilter", Description: "conditions is a list of filters."}
		}
		for _, cr := range conds {
			sub, e := parseNoteFilter(c, cr, budget)
			if e != nil {
				return nil, e
			}
			f.conds = append(f.conds, sub)
		}
		return f, nil
	}
	for k, v := range obj {
		switch k {
		case "inMailbox", "text", "title":
			var s string
			if json.Unmarshal(v, &s) != nil {
				return nil, &methodError{Type: "unsupportedFilter", Description: k + " is a string."}
			}
			switch k {
			case "inMailbox":
				real, _ := c.resolveID(s)
				f.inMailbox = &real
			case "text":
				s = strings.ToLower(s)
				f.text = &s
			case "title":
				s = strings.ToLower(s)
				f.title = &s
			}
		case "after", "before":
			var s string
			t, ok := time.Time{}, false
			if json.Unmarshal(v, &s) == nil {
				t, ok = utcDate(s)
			}
			if !ok {
				return nil, &methodError{Type: "unsupportedFilter", Description: k + " is a UTCDate."}
			}
			if k == "after" {
				f.after = &t
			} else {
				f.before = &t
			}
		default:
			return nil, &methodError{Type: "unsupportedFilter", Description: "Note filters by inMailbox, text, title, after and before."}
		}
	}
	return f, nil
}

// noteCandidate is a note being matched, its text read on first need.
type noteCandidate struct {
	e      *noteEntry
	r      *noteReader
	text   *string
	failed bool
}

func (cd *noteCandidate) bodyText() string {
	if cd.text == nil {
		s := ""
		if nb, err := cd.r.body(cd.e, mailtext.MaxText); err == nil {
			s = strings.ToLower(applenote.Text(nb.html))
		}
		cd.text = &s
	}
	return *cd.text
}

func (f *noteFilter) match(cd *noteCandidate) bool {
	switch f.op {
	case "AND":
		for _, s := range f.conds {
			if !s.match(cd) {
				return false
			}
		}
		return true
	case "OR":
		for _, s := range f.conds {
			if s.match(cd) {
				return true
			}
		}
		return false
	case "NOT":
		for _, s := range f.conds {
			if s.match(cd) {
				return false
			}
		}
		return true
	}
	e := cd.e
	title := strings.ToLower(e.head.title)
	switch {
	case f.inMailbox != nil && mailboxID(e.folder) != *f.inMailbox,
		f.title != nil && !strings.Contains(title, *f.title),
		f.after != nil && e.head.updated.Before(*f.after),
		f.before != nil && !e.head.updated.Before(*f.before),
		f.text != nil && !strings.Contains(title, *f.text) && !strings.Contains(cd.bodyText(), *f.text):
		return false
	}
	return true
}

type noteComparator struct {
	Property    string  `json:"property"`
	IsAscending *bool   `json:"isAscending"`
	Collation   *string `json:"collation"`
}

func compareNotes(a, b *noteEntry, sorts []noteComparator) int {
	for _, s := range sorts {
		var r int
		switch s.Property {
		case "updated":
			r = a.head.updated.Compare(b.head.updated)
		case "created":
			r = a.head.created.Compare(b.head.created)
		case "title":
			r = strings.Compare(strings.ToLower(a.head.title), strings.ToLower(b.head.title))
		}
		if s.IsAscending != nil && !*s.IsAscending {
			r = -r
		}
		if r != 0 {
			return r
		}
	}
	return strings.Compare(a.id, b.id)
}

// noteQueryResult runs a filter and sort over the notes.
func noteQueryResult(c *call, h *store.Handle, v *notesView, filterRaw *json.RawMessage, sortRaw *[]noteComparator) ([]*noteEntry, *methodError) {
	var filter *noteFilter
	if filterRaw != nil && string(*filterRaw) != "null" {
		budget := maxFilterConditions
		var e *methodError
		if filter, e = parseNoteFilter(c, *filterRaw, &budget); e != nil {
			return nil, e
		}
	}
	asc := true
	sorts := []noteComparator{{Property: "updated", IsAscending: new(bool)}} // the latest first
	if sortRaw != nil {
		sorts = *sortRaw
		for i, s := range sorts {
			if !slices.Contains(noteSorts, s.Property) || s.Collation != nil {
				return nil, &methodError{Type: "unsupportedSort", Description: "Note sorts by " + strings.Join(noteSorts, ", ") + ", without a collation."}
			}
			if s.IsAscending == nil {
				sorts[i].IsAscending = &asc
			}
		}
	}
	r := &noteReader{c: c, h: h, budget: 1 << 62}
	var out []*noteEntry
	for _, id := range v.ids {
		e := v.byID[id]
		if filter == nil || filter.match(&noteCandidate{e: e, r: r}) {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return compareNotes(out[i], out[j], sorts) < 0 })
	return out, nil
}

func noteQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID      *string           `json:"accountId"`
		Filter         *json.RawMessage  `json:"filter"`
		Sort           *[]noteComparator `json:"sort"`
		Position       int64             `json:"position"`
		Anchor         *string           `json:"anchor"`
		AnchorOffset   int64             `json:"anchorOffset"`
		Limit          *int64            `json:"limit"`
		CalculateTotal bool              `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	h, e := c.mailbox(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.Limit != nil && *a.Limit < 0 {
		return nil, invalidArguments("limit must not be negative.")
	}
	v := c.srv.loadNotes(h)
	result, e := noteQueryResult(c, h, v, a.Filter, a.Sort)
	if e != nil {
		return nil, e
	}
	total := int64(len(result))
	start := a.Position
	if a.Anchor != nil {
		real, _ := c.resolveID(*a.Anchor)
		i := slices.IndexFunc(result, func(e *noteEntry) bool { return e.id == real })
		if i < 0 {
			return nil, &methodError{Type: "anchorNotFound"}
		}
		start = int64(i) + a.AnchorOffset
	} else if start < 0 {
		start += total
	}
	start = min(max(start, 0), total)
	limit, clamped := int64(maxQueryLimit), true
	if a.Limit != nil && *a.Limit <= maxQueryLimit {
		limit, clamped = *a.Limit, false
	}
	end := min(total, start+limit)
	ids := []string{}
	for _, e := range result[start:end] {
		ids = append(ids, e.id)
	}
	out := map[string]any{"accountId": *a.AccountID, "queryState": v.state, "canCalculateChanges": true, "position": start, "ids": ids}
	if clamped {
		out["limit"] = limit
	}
	if a.CalculateTotal {
		out["total"] = total
	}
	return out, nil
}

// noteQueryChanges: every note destroyed or changed since the state is removed, and every one created or changed
// that the query holds now is added at its place (RFC 8620, 5.6 allows the extra removals). upToId is not used.
func noteQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID       *string           `json:"accountId"`
		Filter          *json.RawMessage  `json:"filter"`
		Sort            *[]noteComparator `json:"sort"`
		SinceQueryState *string           `json:"sinceQueryState"`
		MaxChanges      *int64            `json:"maxChanges"`
		UpToID          *string           `json:"upToId"`
		CalculateTotal  bool              `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	h, e := c.mailbox(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.SinceQueryState == nil {
		return nil, invalidArguments("sinceQueryState is required.")
	}
	if a.MaxChanges != nil && *a.MaxChanges < 1 {
		return nil, invalidArguments("maxChanges must be above 0.")
	}
	v := c.srv.loadNotes(h)
	result, e := noteQueryResult(c, h, v, a.Filter, a.Sort)
	if e != nil {
		return nil, e
	}
	old, ok := c.srv.noteSnaps.get(h.Mailbox(), *a.SinceQueryState)
	if !ok {
		return nil, &methodError{Type: "cannotCalculateChanges", Description: "The notes of that state are not known; query again."}
	}
	created, updated, destroyed := noteDiff(old, v.versions)
	removed := append(slices.Clone(destroyed), updated...)
	slices.Sort(removed)
	changed := map[string]bool{}
	for _, id := range append(slices.Clone(created), updated...) {
		changed[id] = true
	}
	added := []map[string]any{}
	for i, e := range result {
		if changed[e.id] {
			added = append(added, map[string]any{"id": e.id, "index": i})
		}
	}
	if a.MaxChanges != nil && int64(len(removed)+len(added)) > *a.MaxChanges {
		return nil, &methodError{Type: "tooManyChanges"}
	}
	out := map[string]any{"accountId": *a.AccountID, "oldQueryState": *a.SinceQueryState, "newQueryState": v.state, "removed": orEmpty(removed), "added": added}
	if a.CalculateTotal {
		out["total"] = len(result)
	}
	return out, nil
}

// --- Note/set ---

// notesFolder is the folder a note goes in: the one mailboxId names, which must be a Notes folder, or "Notes",
// made when there is none.
func (c *call) notesFolder(h *store.Handle, raw json.RawMessage, given bool) (string, *setError, error) {
	if given {
		var id string
		if json.Unmarshal(raw, &id) != nil {
			return "", badProps("mailboxId is a Mailbox id.", "mailboxId"), nil
		}
		real, _ := c.resolveID(id)
		for _, fi := range h.Folders() {
			if mailboxID(fi.ID) == real && applenote.InNotes(fi.Name) {
				return fi.ID, nil, nil
			}
		}
		return "", badProps("mailboxId is the Notes mailbox or one below it.", "mailboxId"), nil
	}
	if fi, ok := h.FolderByName(applenote.Folder); ok {
		return fi.ID, nil, nil
	}
	fi, err := h.CreateFolder(applenote.Folder)
	if err != nil {
		if se := folderError(err); se != nil {
			return "", se, nil
		}
		return "", nil, err
	}
	return fi.ID, nil, nil
}

// noteContent reads title, html, text and categories from a create or an update.
type noteContent struct {
	title, html *string
	categories  *[]string
}

func readNoteContent(obj map[string]json.RawMessage) (noteContent, *setError) {
	var nc noteContent
	_, hasHTML := obj["html"]
	_, hasText := obj["text"]
	if hasHTML && hasText {
		return nc, badProps("Give html or text, not both.", "html", "text")
	}
	str := func(k string) (*string, *setError) {
		var s string
		if json.Unmarshal(obj[k], &s) != nil {
			return nil, badProps(k+" is a string.", k)
		}
		return &s, nil
	}
	var se *setError
	if _, ok := obj["title"]; ok {
		if nc.title, se = str("title"); se != nil {
			return nc, se
		}
	}
	if raw, ok := obj["categories"]; ok {
		var cats []string
		if json.Unmarshal(raw, &cats) != nil {
			return nc, badProps("categories is a list of strings.", "categories")
		}
		clean, ok := applenote.CleanCategories(cats)
		if !ok {
			return nc, buildError(applenote.ErrCategories)
		}
		nc.categories = &clean
	}
	switch {
	case hasHTML:
		nc.html, se = str("html")
	case hasText:
		var t *string
		if t, se = str("text"); se == nil {
			h := applenote.FromText(*t)
			nc.html = &h
		}
	}
	return nc, se
}

// checkNoteKeys refuses the keys a create or an update may not give.
func checkNoteKeys(obj map[string]json.RawMessage, allowed ...string) *setError {
	var bad []string
	for k := range obj {
		if !slices.Contains(allowed, k) {
			bad = append(bad, printable(k, 100))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	slices.Sort(bad)
	for _, k := range bad {
		if slices.Contains(noteServerSet, k) {
			return badProps(k+" is set by the server.", bad...)
		}
	}
	return badProps("Note has no such property, or it cannot be changed.", bad...)
}

func buildError(err error) *setError {
	switch {
	case errors.Is(err, applenote.ErrTitle):
		return badProps("title is at most "+strconv.Itoa(applenote.MaxTitle)+" bytes on one line.", "title")
	case errors.Is(err, applenote.ErrHTML):
		return &setError{Type: "tooLarge", Description: "The note's HTML is larger than " + strconv.Itoa(applenote.MaxHTML) + " bytes or is not UTF-8.", Properties: []string{"html"}}
	case errors.Is(err, applenote.ErrUID):
		return badProps("uid is 1 to 128 letters, digits, '-', '_' or '.'.", "uid")
	case errors.Is(err, applenote.ErrCategories):
		return badProps("categories are at most "+strconv.Itoa(applenote.MaxCategories)+", each at most "+strconv.Itoa(applenote.MaxCategory)+
			" bytes without control characters.", "categories")
	}
	return &setError{Type: "serverFail"}
}

// writeNote builds a note and appends it.
func (c *call) writeNote(h *store.Handle, folder string, n applenote.Note, flags store.Flag, kws []string) (store.Message, *setError, error) {
	n.From, n.Domain = c.account.Address, c.domain()
	msg, err := applenote.Build(n)
	if err != nil {
		return store.Message{}, buildError(err), nil
	}
	m, err := h.Append(folder, bytes.NewReader(msg), n.Updated, flags, kws)
	if err != nil {
		if se := appendError(err); se != nil {
			return store.Message{}, se, nil
		}
		return store.Message{}, nil, err
	}
	return m, nil, nil
}

// expungeCopies removes messages of a note, folder by folder, all but keep.
func expungeCopies(h *store.Handle, copies []emailLoc, keep string) error {
	byFolder := map[string][]uint32{}
	for _, l := range copies {
		if l.msg.Blob != keep {
			byFolder[l.folder] = append(byFolder[l.folder], l.msg.UID)
		}
	}
	for _, f := range sortedKeys(byFolder) {
		if _, err := h.Expunge(f, byFolder[f]); err != nil && !errors.Is(err, store.ErrNoFolder) {
			return err
		}
	}
	return nil
}

func (c *call) createNote(h *store.Handle, v *notesView, obj map[string]json.RawMessage) (map[string]any, *setError, error) {
	if se := checkNoteKeys(obj, "title", "html", "text", "categories", "mailboxId", "uid"); se != nil {
		return nil, se, nil
	}
	nc, se := readNoteContent(obj)
	if se != nil {
		return nil, se, nil
	}
	out := map[string]any{}
	uid := strings.ToUpper(newUUID())
	if raw, ok := obj["uid"]; ok {
		if json.Unmarshal(raw, &uid) != nil || !applenote.ValidUID(uid) {
			return nil, buildError(applenote.ErrUID), nil
		}
		if e := v.byID[applenote.NoteID("uid:"+uid)]; e != nil {
			return nil, &setError{Type: "alreadyExists", Description: "A note has this uid.", Properties: []string{"uid"}, ExistingID: e.id}, nil
		}
	} else {
		out["uid"] = uid
	}
	html := ""
	if nc.html != nil {
		html = *nc.html
	}
	if nc.title == nil {
		t := applenote.TitleOf(applenote.Text(html))
		nc.title = &t
		out["title"] = t
	}
	raw, given := obj["mailboxId"]
	folder, se, err := c.notesFolder(h, raw, given)
	if se != nil || err != nil {
		return nil, se, err
	}
	if !given {
		out["mailboxId"] = mailboxID(folder)
	}
	var cats []string
	if nc.categories != nil {
		cats = *nc.categories
	} else {
		out["categories"] = []string{}
	}
	now := c.srv.now().Truncate(time.Second)
	m, se, err := c.writeNote(h, folder, applenote.Note{UID: uid, Title: *nc.title, HTML: html, Categories: cats, Created: now, Updated: now}, store.FlagSeen, nil)
	if se != nil || err != nil {
		return nil, se, err
	}
	out["id"] = applenote.NoteID("uid:" + uid)
	out["created"], out["updated"] = noteTime(now), noteTime(now)
	out["size"], out["emailId"], out["blobId"] = m.Size, emailID(m.Blob), "B"+m.Blob
	out["isTruncated"], out["attachments"] = false, []any{}
	return out, nil, nil
}

func (c *call) updateNote(h *store.Handle, v *notesView, id string, patch map[string]json.RawMessage) (map[string]any, *setError, error) {
	e := c.noteByID(v, id)
	if e == nil {
		return nil, &setError{Type: "notFound"}, nil
	}
	if se := checkNoteKeys(patch, "title", "html", "text", "categories", "mailboxId"); se != nil {
		return nil, se, nil
	}
	nc, se := readNoteContent(patch)
	if se != nil {
		return nil, se, nil
	}
	folder := e.folder
	if raw, ok := patch["mailboxId"]; ok {
		if folder, se, _ = c.notesFolder(h, raw, true); se != nil {
			return nil, se, nil
		}
	}
	if nc.categories != nil && slices.Equal(*nc.categories, e.head.categories) {
		nc.categories = nil // the same: no new version for it
	}
	if nc.title == nil && nc.html == nil && nc.categories == nil {
		// A move: the message goes as it is, and older versions go.
		if folder != e.folder {
			if _, err := h.Move(e.folder, e.msg.UID, folder); err != nil {
				if se := appendError(err); se != nil {
					return nil, se, nil
				}
				return nil, nil, err
			}
		}
		return nil, nil, expungeCopies(h, e.copies, e.msg.Blob)
	}
	if e.head.uid == "" || !applenote.ValidUID(e.head.uid) {
		return nil, &setError{Type: "forbidden", Description: "This note has no identifier JMAP can keep; edit it in a notes app."}, nil
	}
	r := &noteReader{c: c, h: h, budget: applenote.MaxHTML + 1}
	nb, err := r.body(e, applenote.MaxHTML+1)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case nb.multipart || len(nb.attachments) > 0:
		return nil, &setError{Type: "forbidden", Description: "This note has attachments; edit it in the Notes app, which keeps them."}, nil
	case nb.truncated:
		return nil, &setError{Type: "forbidden", Description: "This note is too large to edit here."}, nil
	}
	out := map[string]any{}
	html := nb.html
	if nc.html != nil {
		html = *nc.html
	}
	title := e.head.title
	switch {
	case nc.title != nil:
		title = *nc.title
	case title == applenote.TitleOf(applenote.Text(nb.html)):
		// the title followed the first line, as the Notes app keeps it: it still does
		title = applenote.TitleOf(applenote.Text(html))
		if title != e.head.title {
			out["title"] = title
		}
	}
	now := c.srv.now().Truncate(time.Second)
	if !now.After(e.head.updated) {
		now = e.head.updated.Add(time.Second) // the new version must be the newer one
	}
	cats := e.head.categories
	if nc.categories != nil {
		cats = *nc.categories
	}
	m, se, err := c.writeNote(h, folder, applenote.Note{UID: e.head.uid, Title: title, HTML: html, Categories: cats, Created: e.head.created, Updated: now}, e.msg.Flags&^store.FlagDeleted, e.msg.Keywords)
	if se != nil || err != nil {
		return nil, se, err
	}
	if err := expungeCopies(h, e.copies, m.Blob); err != nil {
		return nil, nil, err
	}
	out["updated"], out["size"], out["emailId"], out["blobId"] = noteTime(now), m.Size, emailID(m.Blob), "B"+m.Blob
	return out, nil, nil
}

func noteSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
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
	h, e := c.mailbox(a.AccountID)
	if e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	v := c.srv.loadNotes(h)
	oldState := v.state
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	created, notCreated := map[string]any{}, map[string]*setError{}
	updated, notUpdated := map[string]any{}, map[string]*setError{}
	destroyed, notDestroyed := []string{}, map[string]*setError{}
	for _, cid := range sortedKeys(a.Create) {
		if !validID(cid) {
			notCreated[cid] = badProps("The creation id is not an Id.")
			continue
		}
		obj, se, err := c.createNote(h, v, a.Create[cid])
		switch {
		case err != nil:
			return nil, c.storeFailed(err)
		case se != nil:
			notCreated[cid] = se
			continue
		}
		c.created[cid] = obj["id"].(string)
		created[cid] = obj
		v = c.srv.loadNotes(h)
	}
	for _, id := range sortedKeys(a.Update) {
		obj, se, err := c.updateNote(h, v, id, a.Update[id])
		switch {
		case err != nil:
			return nil, c.storeFailed(err)
		case se != nil:
			notUpdated[id] = se
			continue
		}
		if len(obj) == 0 {
			updated[id] = nil
		} else {
			updated[id] = obj
		}
		v = c.srv.loadNotes(h)
	}
	for _, id := range a.Destroy {
		ne := c.noteByID(v, id)
		if ne == nil {
			notDestroyed[id] = &setError{Type: "notFound"}
			continue
		}
		if err := expungeCopies(h, ne.copies, ""); err != nil {
			return nil, c.storeFailed(err)
		}
		destroyed = append(destroyed, id)
		v = c.srv.loadNotes(h)
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": oldState, "newState": v.state,
		"created": orNil(created), "updated": orNil(updated), "destroyed": orEmpty(destroyed),
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed),
	}, nil
}
