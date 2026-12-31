// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// Contacts and calendars over ActiveSync (work item #780), on the address books and calendars CardDAV, CalDAV and
// JMAP already use: package carddav's Direct and package caldav's Server, with their stable ids, their checks and
// limits, and their change logs. Nothing is copied: a contact or an event changed on the phone is changed in the
// store, and one changed over CardDAV, CalDAV or JMAP is changed for the phone.
//
//   - Folders. Each address book is a contacts folder and each calendar that takes events a calendar folder: the
//     default one as the default folder (type 9, 8; key "v:contacts", "v:calendar"), the others as user folders
//     (type 14, 13; key "v:book:<id>", "v:cal:<id>"). Without the stores (CalDAV off) the default folders stay
//     empty stand-ins, as before.
//   - Items. An item's ServerId is "<collection id>:<JMAP id>". A device's Sync state of such a collection is the ids
//     it has with a short form of their ETags (collState.Items), so a Sync sends what was added, changed (another
//     ETag) or removed since, whoever did it.
//   - Writes go through Direct and Server, the same way a CardDAV or CalDAV client's PUT goes. On 16.0 and later
//     the device leaves the meeting mail to the server ([MS-ASCMD] 2.2.1.21: meetings are sent by Sync), so a
//     meeting the account organizes sends its invitations, updates and cancellations through the scheduling of
//     package caldav; on 14.x the device sends them itself by SendMail, and the store sends nothing.

// Notes and tasks (work item #781) are kinds of their own on the same frame: notes on the IMAP notes store (note.go),
// tasks on the to-dos of the calendars (task.go). The default task list is the folder Tasks (type 7, key "v:tasks"):
// the first calendar that takes to-dos only, else the default calendar when it takes to-dos. Every other calendar
// that takes to-dos only, and every other calendar that takes events too and holds a to-do, is a user tasks folder
// (type 15, key "v:tl:<id>"). A calendar that also takes events is not renamed or deleted as a task list.

// The kinds of collection besides mail.
const (
	pimContacts = "contacts"
	pimCalendar = "calendar"
	pimNotes    = "notes"
	pimTasks    = "tasks"
)

// Folder types of the user folders ([MS-ASCMD] 2.2.3.186.3).
const (
	typeUserCalendar = 13
	typeUserContacts = 14
	typeUserTasks    = 15
)

// SetContacts gives the endpoint the address books (the same storage JMAP uses), whose changes wake Ping (#782,
// through the Host's change notifications). Call it once, before serving.
func (h *Handler) SetContacts(d ext.Contacts) { h.cards = d }

// SetCalendars gives the endpoint the calendars (the same CalDAV and JMAP use), whose changes, to-dos included, wake
// Ping (#782). Call it once, before serving.
func (h *Handler) SetCalendars(s ext.Calendars) { h.cals = s }

func calAccount(acc Account) ext.Account {
	return ext.Account{Address: acc.Address, Aliases: acc.Aliases, Tenant: acc.Tenant, Mailbox: acc.Mailbox}
}

// pimKind is the kind of collection a folder key names, "" for mail and for a stand-in whose store is not given.
func (h *Handler) pimKind(key string) string {
	switch {
	case (key == "v:contacts" || strings.HasPrefix(key, "v:book:")) && h.cards != nil:
		return pimContacts
	case (key == "v:calendar" || strings.HasPrefix(key, "v:cal:")) && h.cals != nil:
		return pimCalendar
	case (key == "v:tasks" || strings.HasPrefix(key, "v:tl:")) && h.cals != nil:
		return pimTasks
	}
	return ""
}

// collKind is the kind of a collection: notes for a Notes folder (or the stand-in), else as pimKind.
func (h *Handler) collKind(c mailColl) string {
	if c.notes {
		return pimNotes
	}
	return h.pimKind(c.key)
}

// defaultTaskList is the store id of the default task list, "" for none.
func defaultTaskList(snap *ext.CalendarSnapshot) string {
	for _, c := range snap.Calendars {
		if c.Todos && !c.Events {
			return c.ID
		}
	}
	if def := snap.Calendar(defaultEventCalendar(snap)); def != nil && def.Todos {
		return def.ID
	}
	for _, c := range snap.Calendars {
		if c.Todos {
			return c.ID
		}
	}
	return ""
}

// taskFolders are the task lists of a snapshot, by key.
func taskFolders(snap *ext.CalendarSnapshot) map[string]folderEntry {
	out := map[string]folderEntry{}
	def := defaultTaskList(snap)
	if def == "" {
		return out
	}
	holds := map[string]bool{}
	for _, t := range snap.Tasks {
		holds[t.Calendar] = true
	}
	for _, c := range snap.Calendars {
		if !c.Todos || c.Events && c.ID != def && !holds[c.ID] {
			continue
		}
		name := strings.TrimSpace(c.DisplayName)
		if name == "" {
			name = "Tasks"
		}
		if c.ID == def {
			out["v:tasks"] = folderEntry{Key: "v:tasks", Parent: rootID, Name: name, Type: typeTasks}
		} else {
			out["v:tl:"+c.ID] = folderEntry{Key: "v:tl:" + c.ID, Parent: rootID, Name: name, Type: typeUserTasks}
		}
	}
	return out
}

// pimFolders are the folders of the address books and calendars, by key; served tells which of the two stores
// gave them (a store that cannot be read now gives none, and its stand-in stays).
func (h *Handler) pimFolders(acc Account) (map[string]folderEntry, map[string]bool) {
	out := map[string]folderEntry{}
	served := map[string]bool{}
	if h.cards != nil {
		if snap, err := h.cards.Snapshot(acc.Mailbox); err != nil {
			h.log.Warn("activesync address books could not be read", "account", acc.Address, "error", err.Error())
		} else {
			served[pimContacts] = true
			for _, b := range snap.Books {
				name := strings.TrimSpace(b.DisplayName)
				if name == "" {
					name = "Contacts"
				}
				if b.Default {
					out["v:contacts"] = folderEntry{Key: "v:contacts", Parent: rootID, Name: name, Type: typeContacts}
				} else {
					out["v:book:"+b.ID] = folderEntry{Key: "v:book:" + b.ID, Parent: rootID, Name: name, Type: typeUserContacts}
				}
			}
		}
	}
	if h.cals != nil {
		if snap, err := h.cals.Snapshot(calAccount(acc)); err != nil {
			h.log.Warn("activesync calendars could not be read", "account", acc.Address, "error", err.Error())
		} else {
			served[pimCalendar] = true
			def := defaultEventCalendar(snap)
			for _, c := range snap.Calendars {
				if !c.Events {
					continue
				}
				name := strings.TrimSpace(c.DisplayName)
				if name == "" {
					name = "Calendar"
				}
				if c.ID == def {
					out["v:calendar"] = folderEntry{Key: "v:calendar", Parent: rootID, Name: name, Type: typeCalendar}
				} else {
					out["v:cal:"+c.ID] = folderEntry{Key: "v:cal:" + c.ID, Parent: rootID, Name: name, Type: typeUserCalendar}
				}
			}
			tasks := taskFolders(snap)
			served[pimTasks] = len(tasks) > 0
			for k, e := range tasks {
				out[k] = e
			}
		}
	}
	return out, served
}

// defaultEventCalendar is the store id of the default calendar that takes events, "" for none.
func defaultEventCalendar(snap *ext.CalendarSnapshot) string {
	for _, c := range snap.Calendars {
		if c.Default && c.Events {
			return c.ID
		}
	}
	for _, c := range snap.Calendars {
		if c.Events {
			return c.ID
		}
	}
	return ""
}

// pimItem is one item of a collection now.
type pimItem struct {
	id, etag string
	end      int64 // an event's last instant's end, for the filter
	never    bool
	card     *ext.CardEntry
	event    *ext.EventEntry
	task     *ext.TaskEntry
	note     *noteRec
}

// pimList is a collection's items now, with the store id of its book or calendar.
type pimList struct {
	kind, store string
	items       map[string]*pimItem
	ids         []string // sorted
}

// pimList reads the collection key of kind.
func (h *Handler) pimList(acc Account, kind, key string) (*pimList, error) {
	l := &pimList{kind: kind, items: map[string]*pimItem{}}
	switch kind {
	case pimContacts:
		snap, err := h.cards.Snapshot(acc.Mailbox)
		if err != nil {
			return nil, err
		}
		for _, b := range snap.Books {
			if key == "v:contacts" && b.Default || key == "v:book:"+b.ID {
				l.store = b.ID
			}
		}
		if l.store == "" {
			return nil, errNoCollection
		}
		for i := range snap.Cards {
			c := &snap.Cards[i]
			if c.Book == l.store {
				l.items[c.ID] = &pimItem{id: c.ID, etag: c.ETag, card: c}
			}
		}
	case pimCalendar:
		snap, err := h.cals.Snapshot(calAccount(acc))
		if err != nil {
			return nil, err
		}
		if key == "v:calendar" {
			l.store = defaultEventCalendar(snap)
		} else if c := snap.Calendar(strings.TrimPrefix(key, "v:cal:")); c != nil && c.Events {
			l.store = c.ID
		}
		if l.store == "" {
			return nil, errNoCollection
		}
		for i := range snap.Events {
			e := &snap.Events[i]
			if e.Calendar == l.store {
				l.items[e.ID] = &pimItem{id: e.ID, etag: e.ETag, end: e.End, never: e.Never, event: e}
			}
		}
	case pimTasks:
		snap, err := h.cals.Snapshot(calAccount(acc))
		if err != nil {
			return nil, err
		}
		if _, ok := taskFolders(snap)[key]; ok {
			if key == "v:tasks" {
				l.store = defaultTaskList(snap)
			} else {
				l.store = strings.TrimPrefix(key, "v:tl:")
			}
		}
		if l.store == "" {
			return nil, errNoCollection
		}
		for i := range snap.Tasks {
			t := &snap.Tasks[i]
			if t.Calendar == l.store {
				l.items[t.ID] = &pimItem{id: t.ID, etag: t.ETag, task: t}
			}
		}
	case pimNotes:
		mh, err := h.mailHandle(acc)
		if err != nil {
			return nil, err
		}
		folder := notesFolderOf(mh, key)
		if key != notesKey {
			if _, ok := folderInfo(mh, key); !ok {
				return nil, errNoCollection
			}
		}
		l.store = folder
		if folder != "" {
			for id, r := range h.allNotes(mh) {
				if r.folder == folder {
					l.items[id] = &pimItem{id: id, etag: r.msg.Blob, note: r}
				}
			}
		}
	}
	for id := range l.items {
		l.ids = append(l.ids, id)
	}
	slices.Sort(l.ids)
	return l, nil
}

var errNoCollection = errors.New("eas: the address book, calendar, task list or notes folder is gone")

// folderInfo finds an IMAP folder by its id.
func folderInfo(mh ext.Mail, id string) (ext.FolderInfo, bool) {
	for _, f := range mh.Folders() {
		if f.ID == id {
			return f, true
		}
	}
	return ext.FolderInfo{}, false
}

// etagKey is the short form of an ETag kept in a device's state.
func etagKey(etag string) string {
	etag = strings.Trim(etag, `"`)
	if len(etag) > 16 {
		return etag[:16]
	}
	return etag
}

// pimID is the store id in an item's ServerId of the collection colID.
func pimID(sid, colID string) (string, bool) {
	col, id, ok := strings.Cut(sid, ":")
	return id, ok && col == colID && id != "" && len(id) <= maxServerID
}

// inFilter tells whether an item is inside the device's filter for the collection.
func (h *Handler) inFilter(it *pimItem, filter int) bool {
	if it.event == nil {
		return true
	}
	cut := filterCutoff(filter, h.now())
	if cut.IsZero() {
		return true
	}
	return !it.never && it.end >= cut.Unix()
}

// supportedSet is the elements a collection's device said it supports, or nil for all of them.
func supportedSet(cs *collState) map[string]bool {
	if len(cs.Supported) == 0 {
		return nil
	}
	m := map[string]bool{}
	for _, s := range cs.Supported {
		m[s] = true
		if s == "AirSyncBase:Body" {
			m["Body"] = true
		}
	}
	return m
}

// parseSupported reads a collection's Supported element: the names of the elements in it.
func parseSupported(n *Node) []string {
	if n == nil {
		return nil
	}
	var out []string
	for _, c := range n.Children {
		if len(out) < 100 && !slices.Contains(out, c.Name) {
			out = append(out, c.Name)
		}
	}
	return out
}

// renderPIM is an item's ApplicationData; false when it cannot be read or rendered (logged).
func (h *Handler) renderPIM(acc Account, l *pimList, it *pimItem, opts syncOptions, version string) (data *Node, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			h.log.Error("activesync item could not be rendered; skipped", "account", acc.Address, "kind", l.kind)
			data, ok = nil, false
		}
	}()
	switch l.kind {
	case pimContacts:
		raw, err := h.cards.Read(acc.Mailbox, it.card)
		if err != nil {
			return nil, false
		}
		c, err := vcard.Parse(raw)
		if err != nil {
			return nil, false
		}
		return contactNodes(cardFields(c), opts), true
	case pimCalendar:
		raw, err := h.cals.ReadEvent(calAccount(acc), it.event)
		if err != nil {
			return nil, false
		}
		cal, err := ical.Parse(raw)
		if err != nil {
			return nil, false
		}
		return eventNodes(eventItem(cal, strings.ToLower(acc.Address), acc.Aliases...), opts, version), true
	case pimTasks:
		raw, err := h.cals.ReadTask(calAccount(acc), it.task)
		if err != nil {
			return nil, false
		}
		cal, err := ical.Parse(raw)
		if err != nil {
			return nil, false
		}
		return taskNodes(taskOf(cal), opts), true
	case pimNotes:
		mh, err := h.mailHandle(acc)
		if err != nil {
			return nil, false
		}
		mm, err := openMail(mh, it.note.msg)
		if err != nil {
			return nil, false
		}
		defer mm.close()
		html, _, _ := noteBody(mm)
		return noteNodes(it.note, html, opts), true
	}
	return nil, false
}

// pimDiff is what a device is missing in a PIM collection.
type pimDiff struct {
	deletes, soft, changes, adds []string
}

func (d pimDiff) total() int { return len(d.deletes) + len(d.soft) + len(d.changes) + len(d.adds) }

func (h *Handler) diffPIM(l *pimList, known map[string]string, filter int) pimDiff {
	var d pimDiff
	for _, id := range l.ids {
		it := l.items[id]
		k, has := known[id]
		in := h.inFilter(it, filter)
		switch {
		case has && !in:
			d.soft = append(d.soft, id)
		case has && k != etagKey(it.etag):
			d.changes = append(d.changes, id)
		case !has && in:
			d.adds = append(d.adds, id)
		}
	}
	for id := range known {
		if l.items[id] == nil {
			d.deletes = append(d.deletes, id)
		}
	}
	slices.Sort(d.deletes)
	return d
}

// syncPIM answers one collection of contacts or a calendar, from the device's snapshot base at its sync key.
func (h *Handler) syncPIM(acc Account, req request, kind string, coll mailColl, cr *collReq, cs *collState, key uint64, base collSnap,
	changed bool, budget *syncBudget, answer func(string, string, ...*Node) *Node) (*Node, mailColl, bool, bool) {
	l, err := h.pimList(acc, kind, coll.key)
	if errors.Is(err, errNoCollection) {
		return answer(cr.syncKey, syncHierarchy), coll, changed, true
	}
	if err != nil {
		h.log.Error("activesync collection could not be read", "account", acc.Address, "kind", kind, "error", err.Error())
		return answer(cr.syncKey, syncServerError), coll, changed, true
	}
	next := collSnap{Items: map[string]string{}}
	for k, v := range base.Items {
		next.Items[k] = v
	}
	var responses []*Node
	applied := false
	adds := map[string]string{}
	if cr.commands != nil {
		if len(cr.commands.Children) > maxClientCommands {
			return answer(cr.syncKey, syncProtocol), coll, changed, true
		}
		repeat := cs.Prev != nil && key == cs.Prev.Key
		responses, applied = h.applyPIM(acc, req, l, coll, cr, cs, next.Items, repeat, adds)
		if applied {
			if l, err = h.pimList(acc, kind, coll.key); err != nil {
				return answer(cr.syncKey, syncServerError), coll, changed, true
			}
		}
	}
	var commands []*Node
	more := false
	if cr.getChanges {
		window := budget.window(cr.window)
		df := h.diffPIM(l, next.Items, cs.Opts.Filter)
		sent := 0
		for _, id := range df.deletes {
			if sent >= window {
				break
			}
			commands = append(commands, E("AirSync:Delete", T("AirSync:ServerId", coll.id+":"+id)))
			delete(next.Items, id)
			sent++
		}
		for _, id := range df.soft {
			if sent >= window {
				break
			}
			commands = append(commands, E("AirSync:SoftDelete", T("AirSync:ServerId", coll.id+":"+id)))
			delete(next.Items, id)
			sent++
		}
		for _, part := range []struct {
			name string
			ids  []string
		}{{"AirSync:Change", df.changes}, {"AirSync:Add", df.adds}} {
			for _, id := range part.ids {
				if sent >= window || sent > 0 && !budget.more() {
					break
				}
				sent++
				it := l.items[id]
				next.Items[id] = etagKey(it.etag) // known even when it cannot be rendered, so it is not tried again and again
				data, ok := h.renderPIM(acc, l, it, cs.Opts, req.Version)
				if !ok {
					continue
				}
				commands = append(commands, E(part.name, T("AirSync:ServerId", coll.id+":"+id), data))
				budget.take(data)
			}
		}
		more = sent < df.total()
		budget.items -= sent
	}
	rest := []*Node{}
	if len(responses) > 0 {
		rest = append(rest, E("AirSync:Responses", responses...))
	}
	if more {
		rest = append(rest, E("AirSync:MoreAvailable"))
	}
	if len(commands) > 0 {
		rest = append(rest, E("AirSync:Commands", commands...))
	}
	busy := len(responses) > 0 || more || len(commands) > 0
	if !applied && len(commands) == 0 && sameItems(next.Items, base.Items) {
		return answer(cr.syncKey, syncOK, rest...), coll, changed, busy
	}
	cs.AddsAt = nil
	if len(adds) > 0 {
		cs.AddsAt = adds
	}
	newKey := cs.advance(base, next)
	return answer(itoa64(newKey), syncOK, rest...), coll, true, busy || applied
}

func sameItems(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// errUnchanged ends an UpdateCard whose merge changed nothing.
var errUnchanged = errors.New("eas: nothing to change")

// pimStatus is the Sync status of a store's refusal.
func pimStatus(err error) string {
	var conflict *ext.UIDConflict
	switch {
	case errors.Is(err, ext.ErrNotFound):
		return syncNotFound
	case errors.Is(err, ext.ErrInvalidObject) || errors.Is(err, ext.ErrTooLarge) || errors.Is(err, ext.ErrTooManyAttendees) ||
		errors.Is(err, ext.ErrNoTasks) || errors.As(err, &conflict):
		return syncConvert
	case errors.Is(err, ext.ErrChanged):
		return "7" // conflict: the item changed meanwhile
	}
	return syncServerError
}

// organizes tells whether the account organizes the event (or it is no meeting).
func organizes(raw []byte, me string) bool {
	cal, err := ical.Parse(raw)
	if err != nil {
		return false
	}
	m := master(cal)
	if m == nil {
		return false
	}
	o := m.Prop("ORGANIZER")
	return o == nil || calAddr(o.Value) == me
}

// applyPIM applies a device's commands to a collection of contacts or events. items is the device's known set, which
// follows each command, so the device's own change does not come back to it.
func (h *Handler) applyPIM(acc Account, req request, l *pimList, coll mailColl, cr *collReq, cs *collState, items map[string]string,
	repeat bool, adds map[string]string) (responses []*Node, applied bool) {
	me := strings.ToLower(acc.Address)
	cacc := calAccount(acc)
	sched := isV16(req.Version)
	supported := supportedSet(cs)
	status := pimStatus
	var mh ext.Mail
	if l.kind == pimNotes {
		status = noteStatus
		var err error
		if mh, err = h.mailHandle(acc); err != nil {
			for _, c := range cr.commands.Children {
				responses = append(responses, commandResponse(c, syncServerError))
			}
			return responses, false
		}
	}
	for _, c := range cr.commands.Children {
		sid := c.ChildText("AirSync:ServerId")
		app := c.Child("AirSync:ApplicationData")
		switch c.Name {
		case "AirSync:Add":
			clientID := c.ChildText("AirSync:ClientId")
			if clientID == "" || len(clientID) > maxClientID {
				responses = append(responses, commandResponse(c, syncProtocol))
				continue
			}
			if repeat {
				if prev, ok := cs.AddsAt[clientID]; ok {
					adds[clientID] = prev
					responses = append(responses, E("AirSync:Add", T("AirSync:ClientId", clientID), T("AirSync:ServerId", prev), T("AirSync:Status", syncOK)))
					continue
				}
			}
			if app == nil || len(adds) >= maxAddsAt {
				responses = append(responses, commandResponse(c, syncProtocol))
				continue
			}
			var id, etag string
			var err error
			switch l.kind {
			case pimContacts:
				var data []byte
				if data, err = newCard(deviceContact(app)).Encode(); err == nil {
					var e ext.CardEntry
					e, err = h.cards.CreateCard(acc.Mailbox, l.store, data)
					id, etag = e.ID, e.ETag
				}
			case pimCalendar:
				var data []byte
				dev := deviceEvent(app)
				dev.received = received(dev, acc)
				made := newEvent(dev, me)
				if dev.received {
					addOwnAnswer(made, dev, acc)
				}
				if data, err = made.Encode(); err == nil {
					var e ext.EventEntry
					// for somebody else's meeting nothing is sent: no invitations in the account's name
					e, err = h.cals.CreateEvent(cacc, l.store, data, ext.PutOptions{Schedule: sched && !dev.received})
					id, etag = e.ID, e.ETag
					var conflict *ext.UIDConflict
					if errors.As(err, &conflict) && conflict.Other != "" {
						if it := l.items[conflict.Other]; it != nil {
							// the event is there already (an answer the device lost): it is that one
							id, etag, err = it.id, it.etag, nil
							if answered := h.answerInEvent(acc, conflict.Other, dev); answered != "" {
								etag = answered
							}
						} else if moved, merr := h.moveHere(acc, l.store, conflict.Other, dev, sched, supported); !errors.Is(merr, ext.ErrNotFound) {
							// it is in another calendar: the device moves it to this one
							id, etag, err = conflict.Other, moved, merr
						}
					}
				}
			case pimTasks:
				var data []byte
				if data, err = newTask(deviceTask(app), h.now()).Encode(); err == nil {
					var e ext.TaskEntry
					e, err = h.cals.CreateTask(cacc, l.store, data)
					id, etag = e.ID, e.ETag
				}
			case pimNotes:
				var m ext.Message
				id, m, err = h.addNote(acc, mh, coll.key, readDeviceNote(app))
				etag = m.Blob
			}
			if err != nil {
				h.log.Info("activesync item not added", "tenant", acc.Tenant, "mailbox", acc.Mailbox.ID, "kind", l.kind, "error", err.Error())
				responses = append(responses, commandResponse(c, status(err)))
				continue
			}
			newSID := coll.id + ":" + id
			adds[clientID] = newSID
			items[id] = etagKey(etag)
			applied = true
			responses = append(responses, E("AirSync:Add", T("AirSync:ClientId", clientID), T("AirSync:ServerId", newSID), T("AirSync:Status", syncOK)))
		case "AirSync:Change":
			id, ok := pimID(sid, coll.id)
			it := l.items[id]
			if !ok || it == nil {
				responses = append(responses, commandResponse(c, syncNotFound))
				continue
			}
			if app == nil {
				continue
			}
			var etag string
			var err error
			resend := false // the device is to get the item back: the server changed it further
			switch l.kind {
			case pimContacts:
				dev := deviceContact(app)
				var e ext.CardEntry
				e, err = h.cards.UpdateCard(acc.Mailbox, id, func(old []byte, entry *ext.CardEntry) ([]byte, string, error) {
					card, err := vcard.Parse(old)
					if err != nil {
						return nil, "", err
					}
					if !mergeContact(card, dev, supported) {
						return nil, "", errUnchanged
					}
					data, err := card.Encode()
					return data, entry.Book, err
				})
				etag = e.ETag
			case pimCalendar:
				var raw []byte
				if raw, err = h.cals.ReadEvent(cacc, it.event); err == nil {
					var cal *ical.Component
					if cal, err = ical.Parse(raw); err == nil {
						dev := deviceEvent(app)
						merged := mergeEvent(cal, dev, me, supported)
						if answered := addOwnAnswer(cal, dev, acc); !merged && !answered {
							err = errUnchanged
						} else {
							var data []byte
							if data, err = cal.Encode(); err == nil {
								var e ext.EventEntry
								e, err = h.cals.UpdateEvent(cacc, id, data, "", ext.PutOptions{Schedule: sched && organizes(raw, me), IfMatch: it.etag})
								etag = e.ETag
							}
						}
					}
				}
			case pimTasks:
				etag, resend, err = h.changeTask(cacc, l.store, it, deviceTask(app), supported)
			case pimNotes:
				var m ext.Message
				if m, err = h.changeNote(acc, mh, it.note, readDeviceNote(app), cs.Opts, supported); err == nil && m.Blob == "" {
					err = errUnchanged
				}
				etag = m.Blob
			}
			switch {
			case errors.Is(err, errUnchanged):
			case err != nil:
				h.log.Info("activesync item not changed", "tenant", acc.Tenant, "mailbox", acc.Mailbox.ID, "kind", l.kind, "error", err.Error())
				responses = append(responses, commandResponse(c, status(err)))
			case resend:
				applied = true // the old ETag stays known, so the next Sync sends the item as the server has it
			default:
				items[id] = etagKey(etag)
				applied = true
			}
		case "AirSync:Delete":
			id, ok := pimID(sid, coll.id)
			if !ok {
				continue
			}
			it := l.items[id]
			delete(items, id)
			if it == nil {
				continue // already gone: the device's delete stands
			}
			var err error
			switch l.kind {
			case pimContacts:
				err = h.cards.DestroyCard(acc.Mailbox, id)
			case pimCalendar:
				organizer := false
				if raw, rerr := h.cals.ReadEvent(cacc, it.event); rerr == nil {
					organizer = organizes(raw, me)
				}
				err = h.cals.DestroyEvent(cacc, id, ext.PutOptions{Schedule: sched && organizer})
			case pimTasks:
				err = h.cals.DestroyTask(cacc, id)
			case pimNotes:
				err = expungeNote(mh, it.note.copies, "")
			}
			if err != nil && !errors.Is(err, ext.ErrNotFound) {
				h.log.Info("activesync item not deleted", "tenant", acc.Tenant, "mailbox", acc.Mailbox.ID, "kind", l.kind, "error", err.Error())
				items[id] = etagKey(it.etag)
				responses = append(responses, commandResponse(c, status(err)))
				continue
			}
			applied = true
		case "AirSync:Fetch":
			id, ok := pimID(sid, coll.id)
			it := l.items[id]
			if !ok || it == nil {
				responses = append(responses, commandResponse(c, syncNotFound))
				continue
			}
			data, ok := h.renderPIM(acc, l, it, cr.fetchOptions(cs), req.Version)
			if !ok {
				responses = append(responses, commandResponse(c, syncServerError))
				continue
			}
			responses = append(responses, E("AirSync:Fetch", T("AirSync:ServerId", sid), T("AirSync:Status", syncOK), data))
		default:
			responses = append(responses, commandResponse(c, syncProtocol))
		}
	}
	return responses, applied
}

// pimPrint is a summary of the PIM stores of an account that changes with any change in them.
func (h *Handler) pimPrint(mb ext.Mailbox) string {
	var b strings.Builder
	if h.cards != nil {
		books, cards := h.cards.States(mb)
		b.WriteString(books + "." + cards + ";")
	}
	if h.cals != nil {
		cals, events := h.cals.States(mb)
		b.WriteString(cals + "." + events + ";")
	}
	return b.String()
}

// tasksPrint is a digest of the account's to-dos and task lists that changes with any change in them (the change
// log of package caldav tells events and calendars, not to-dos).
func (h *Handler) tasksPrint(acc Account) string {
	if h.cals == nil {
		return ""
	}
	snap, err := h.cals.Snapshot(calAccount(acc))
	if err != nil {
		return "tasks?;"
	}
	sum := sha256.New()
	for _, c := range snap.Calendars {
		sum.Write([]byte(c.ID + "\x00" + c.DisplayName + "\n"))
	}
	for _, t := range snap.Tasks {
		sum.Write([]byte(t.ID + "\x00" + t.Calendar + "\x00" + t.ETag + "\n"))
	}
	return hex.EncodeToString(sum.Sum(nil)[:8]) + ";"
}

// pimEstimate counts what the next Sync of a PIM collection would send.
func (h *Handler) pimEstimate(acc Account, kind string, coll mailColl, base collSnap, opts syncOptions) (int, bool) {
	l, err := h.pimList(acc, kind, coll.key)
	if err != nil {
		return 0, false
	}
	return h.diffPIM(l, base.Items, opts.Filter).total(), true
}

func itoa64(n uint64) string { return itoa(int(n)) }

// userPIMKey tells whether a folder key is an address book, calendar or task list other than the default one: those
// can be renamed and deleted over ActiveSync (a task list only when it takes to-dos only).
func userPIMKey(key string) bool {
	return strings.HasPrefix(key, "v:book:") || strings.HasPrefix(key, "v:cal:") || strings.HasPrefix(key, "v:tl:")
}

// taskListOnly tells whether the calendar of a task list key takes to-dos only; found is false when it is gone.
func (h *Handler) taskListOnly(acc Account, key string) (only, found bool) {
	if h.cals == nil {
		return false, false
	}
	snap, err := h.cals.Snapshot(calAccount(acc))
	if err != nil {
		return false, true
	}
	c := snap.Calendar(strings.TrimPrefix(key, "v:tl:"))
	if c == nil {
		return false, false
	}
	return c.Todos && !c.Events, true
}

// createPIMFolder answers FolderCreate of a calendar (type 13), an address book (type 14) or a task list (type 15),
// at the top.
func (h *Handler) createPIMFolder(acc Account, hs *hierarchy, typ int, name, parentID string) (string, []*Node, func(map[string]folderEntry)) {
	if parentID != rootID {
		return fhSpecial, nil, nil
	}
	var key string
	switch {
	case typ == typeUserCalendar && h.cals != nil:
		c, err := h.cals.CreateCalendar(calAccount(acc), ext.CalendarProps{DisplayName: &name})
		if err != nil {
			h.log.Info("activesync calendar not made", "account", acc.Address, "error", err.Error())
			return fhServerError, nil, nil
		}
		key = "v:cal:" + c.ID
	case typ == typeUserContacts && h.cards != nil:
		b, err := h.cards.CreateBook(acc.Mailbox, ext.BookProps{DisplayName: &name})
		if err != nil {
			h.log.Info("activesync address book not made", "account", acc.Address, "error", err.Error())
			return fhServerError, nil, nil
		}
		key = "v:book:" + b.ID
	case typ == typeUserTasks && h.cals != nil:
		c, err := h.cals.CreateTaskList(calAccount(acc), ext.CalendarProps{DisplayName: &name})
		if err != nil {
			h.log.Info("activesync task list not made", "account", acc.Address, "error", err.Error())
			return fhServerError, nil, nil
		}
		key = "v:tl:" + c.ID
	default:
		return fhServerError, nil, nil
	}
	id := hs.serverID(key)
	h.log.Info("activesync folder made", "account", acc.Address, "tenant", acc.Tenant)
	return fhOK, []*Node{T("FolderHierarchy:ServerId", id)}, func(sent map[string]folderEntry) {
		sent[id] = folderEntry{Key: key, Parent: rootID, Name: name, Type: typ}
	}
}

// renamePIMFolder answers FolderUpdate of a calendar or address book other than the default one: a new name.
func (h *Handler) renamePIMFolder(acc Account, key, name string, cur folderEntry, serverID string) (string, []*Node, func(map[string]folderEntry)) {
	if cur.Key == "" {
		return fhNoFolder, nil, nil
	}
	var err error
	switch {
	case strings.HasPrefix(key, "v:tl:"):
		only, found := h.taskListOnly(acc, key)
		switch {
		case !found:
			return fhNoFolder, nil, nil
		case !only:
			return fhExists, nil, nil // a calendar that also holds events: 2 is "a special folder" for FolderUpdate
		}
		err = h.cals.UpdateCalendar(calAccount(acc), strings.TrimPrefix(key, "v:tl:"), ext.CalendarProps{DisplayName: &name})
	case strings.HasPrefix(key, "v:cal:") && h.cals != nil:
		err = h.cals.UpdateCalendar(calAccount(acc), strings.TrimPrefix(key, "v:cal:"), ext.CalendarProps{DisplayName: &name})
	case strings.HasPrefix(key, "v:book:") && h.cards != nil:
		err = h.cards.UpdateBook(acc.Mailbox, strings.TrimPrefix(key, "v:book:"), ext.BookProps{DisplayName: &name})
	default:
		return fhNoFolder, nil, nil
	}
	switch {
	case errors.Is(err, ext.ErrNotFound):
		return fhNoFolder, nil, nil
	case err != nil:
		return fhServerError, nil, nil
	}
	cur.Name = name
	return fhOK, nil, func(sent map[string]folderEntry) { sent[serverID] = cur }
}

// deletePIMFolder answers FolderDelete of a calendar or address book other than the default one, with what it holds.
func (h *Handler) deletePIMFolder(acc Account, key, serverID string) (string, []*Node, func(map[string]folderEntry)) {
	var err error
	switch {
	case strings.HasPrefix(key, "v:tl:"):
		only, found := h.taskListOnly(acc, key)
		switch {
		case !found:
			return fhNoFolder, nil, nil
		case !only:
			return fhSpecial, nil, nil // a calendar that also holds events is not deleted as a task list
		}
		err = h.cals.DestroyCalendar(calAccount(acc), strings.TrimPrefix(key, "v:tl:"), true)
	case strings.HasPrefix(key, "v:cal:") && h.cals != nil:
		err = h.cals.DestroyCalendar(calAccount(acc), strings.TrimPrefix(key, "v:cal:"), true)
	case strings.HasPrefix(key, "v:book:") && h.cards != nil:
		err = h.cards.DestroyBook(acc.Mailbox, strings.TrimPrefix(key, "v:book:"), true)
	default:
		return fhNoFolder, nil, nil
	}
	switch {
	case errors.Is(err, ext.ErrNotFound):
		return fhNoFolder, nil, nil
	case err != nil:
		return fhServerError, nil, nil
	}
	h.log.Info("activesync folder deleted", "account", acc.Address, "tenant", acc.Tenant, "folders", 1)
	return fhOK, nil, func(sent map[string]folderEntry) { delete(sent, serverID) }
}
