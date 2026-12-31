// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// The folder hierarchy commands (work item #809): FolderSync ([MS-ASCMD] 2.2.1.5) over the mailbox's IMAP folders,
// and FolderCreate, FolderUpdate and FolderDelete (2.2.1.3, 2.2.1.6, 2.2.1.4) on them.
//
// A device is told about every IMAP folder, by the type its special-use role gives it (INBOX the Inbox, Drafts,
// Trash as Deleted Items, Sent; any other folder, Junk and Archive included, a user mail folder), and about five
// folders that are not IMAP folders: the Outbox (mail is sent with SendMail, so it stays empty), Calendar, Contacts,
// Tasks and Notes, with their default folder types. Calendar, Contacts and Tasks are stand-ins only without the
// CalDAV and CardDAV stores: with them, every calendar, address book and task list is its own folder (pim.go). The
// notes are IMAP messages (package applenote, note.go), so a mailbox with the IMAP folder "Notes" has that folder
// announced as Notes, and the folders below it as user notes folders, instead of the stand-in. A folder's server id is a
// short number from the device's folder id map (state.go), so it stays the same through renames and moves, and
// FolderSync's changes are worked out against what the device was told at its sync key.
//
// The standard folders are protected: the five above, the IMAP folder Notes and every IMAP folder with a special-use
// role cannot be renamed, moved or deleted, nor can a folder be made inside one of the five. Folders are made as mail
// folders, as notes folders inside Notes, or as calendars, address books and task lists at the top.

// Folder types ([MS-ASCMD] 2.2.3.186.3).
const (
	typeUserGeneric = 1
	typeInbox       = 2
	typeDrafts      = 3
	typeDeleted     = 4
	typeSent        = 5
	typeOutbox      = 6
	typeTasks       = 7
	typeCalendar    = 8
	typeContacts    = 9
	typeNotes       = 10
	typeUserMail    = 12
	typeUserNotes   = 17
)

// The folders that are not IMAP folders, by their key in the id map.
var virtualFolders = []struct {
	key, name string
	typ       int
}{
	{"v:outbox", "Outbox", typeOutbox},
	{"v:calendar", "Calendar", typeCalendar},
	{"v:contacts", "Contacts", typeContacts},
	{"v:tasks", "Tasks", typeTasks},
	{notesKey, "Notes", typeNotes}, // only while the mailbox has no IMAP folder "Notes", which holds the notes then
}

func virtualKey(key string) bool { return strings.HasPrefix(key, "v:") }

var roleTypes = map[string]int{"inbox": typeInbox, "drafts": typeDrafts, "trash": typeDeleted, "sent": typeSent}

// The FolderHierarchy statuses ([MS-ASCMD] 2.2.3.177.2 to 2.2.3.177.5). Not every command uses every one.
const (
	fhOK          = "1"
	fhExists      = "2" // FolderCreate, FolderUpdate: the name is taken (FolderUpdate also: a special folder)
	fhSpecial     = "3" // FolderCreate: the parent is a special folder; FolderDelete: the folder is one
	fhNoFolder    = "4" // FolderUpdate, FolderDelete: no such folder
	fhNoParent    = "5" // FolderCreate, FolderUpdate: no such parent folder
	fhServerError = "6"
	fhBadSyncKey  = "9"
	fhBadRequest  = "10"
)

const rootID = "0"

// The longest sync key a request may carry, and the longest server id.
const (
	maxSyncKey  = 64
	maxServerID = 64
)

// serverID is the folder's server id for the device, given one when it has none.
func (hs *hierarchy) serverID(key string) string {
	if id, ok := hs.IDs[key]; ok {
		return id
	}
	hs.NextID++
	id := strconv.FormatUint(hs.NextID, 10)
	hs.IDs[key] = id
	return id
}

// keyOf is the folder key of a server id the device sent, or "".
func (hs *hierarchy) keyOf(serverID string) string {
	if serverID == "" || len(serverID) > maxServerID {
		return ""
	}
	for k, id := range hs.IDs {
		if id == serverID {
			return k
		}
	}
	return ""
}

func newHierarchy() *hierarchy {
	return &hierarchy{Sent: map[string]folderEntry{}, IDs: map[string]string{}}
}

// current is the folder hierarchy as the device is to see it now, by server id. pim are the folders of the address
// books and calendars (pim.go), by key; a store in served replaces its stand-in with them.
func (hs *hierarchy) current(folders []ext.FolderInfo, pim map[string]folderEntry, served map[string]bool) map[string]folderEntry {
	byName := make(map[string]ext.FolderInfo, len(folders))
	for _, f := range folders {
		byName[f.Name] = f
	}
	out := make(map[string]folderEntry, len(folders)+len(virtualFolders))
	hasNotes := false
	for _, f := range folders {
		e := folderEntry{Key: f.ID, Parent: rootID, Name: f.Name, Type: typeUserMail}
		if i := strings.LastIndex(f.Name, ext.FolderDelimiter); i >= 0 {
			e.Name = f.Name[i+1:]
			if p, ok := byName[f.Name[:i]]; ok {
				e.Parent = hs.serverID(p.ID)
			}
		}
		if t, ok := roleTypes[f.Role]; ok {
			e.Type = t
		}
		switch {
		case f.Name == applenote.Folder:
			e.Type, hasNotes = typeNotes, true
		case applenote.InNotes(f.Name):
			e.Type = typeUserNotes
		}
		out[hs.serverID(f.ID)] = e
	}
	for _, v := range virtualFolders {
		if v.key == notesKey && hasNotes || v.key == "v:contacts" && served[pimContacts] || v.key == "v:calendar" && served[pimCalendar] ||
			v.key == "v:tasks" && served[pimTasks] {
			continue
		}
		out[hs.serverID(v.key)] = folderEntry{Key: v.key, Parent: rootID, Name: v.name, Type: v.typ}
	}
	keys := make([]string, 0, len(pim))
	for k := range pim {
		keys = append(keys, k)
	}
	slices.Sort(keys) // the default folders, then the others: the ids they get do not depend on map order
	for _, k := range keys {
		out[hs.serverID(k)] = pim[k]
	}
	return out
}

// hierarchyNow is the hierarchy the device is to see now, the address books and calendars included.
func (h *Handler) hierarchyNow(acc Account, mh ext.Mail, hs *hierarchy) map[string]folderEntry {
	pim, served := h.pimFolders(acc)
	return hs.current(mh.Folders(), pim, served)
}

const notesKey = "v:notes"

// standard reports whether an IMAP folder is a standard one: a special-use role, or the Notes folder.
func standard(f ext.FolderInfo) bool { return f.Role != "" || f.Name == applenote.Folder }

// changes are the differences from base to cur: adds with every parent before its folders, updates, deletes, each in
// server id order.
func changes(base, cur map[string]folderEntry) (adds, updates, deletes []string) {
	for id, e := range cur {
		if b, ok := base[id]; !ok {
			adds = append(adds, id)
		} else if b != e {
			updates = append(updates, id)
		}
	}
	for id := range base {
		if _, ok := cur[id]; !ok {
			deletes = append(deletes, id)
		}
	}
	byNumber := func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	}
	slices.SortFunc(adds, byNumber)
	slices.SortFunc(updates, byNumber)
	slices.SortFunc(deletes, byNumber)
	// parents first: a folder is added once its parent is known to the device or added before it
	known := map[string]bool{rootID: true}
	for id := range base {
		known[id] = true
	}
	ordered := make([]string, 0, len(adds))
	for len(adds) > 0 {
		var rest []string
		for _, id := range adds {
			if p := cur[id].Parent; known[p] || cur[p] == (folderEntry{}) {
				ordered = append(ordered, id)
				known[id] = true
			} else {
				rest = append(rest, id)
			}
		}
		if len(rest) == len(adds) { // a loop cannot happen with names; never spin
			ordered = append(ordered, rest...)
			break
		}
		adds = rest
	}
	return ordered, updates, deletes
}

func entryNode(name, id string, e folderEntry) *Node {
	return E(name, T("FolderHierarchy:ServerId", id), T("FolderHierarchy:ParentId", e.Parent),
		T("FolderHierarchy:DisplayName", e.Name), T("FolderHierarchy:Type", strconv.Itoa(e.Type)))
}

// parseSyncKey reads a FolderSync sync key: "0", or a key this server gave.
func parseSyncKey(s string) (uint64, bool) {
	if s == "" || len(s) > maxSyncKey || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	k, err := strconv.ParseUint(s, 10, 64)
	return k, err == nil
}

// base is what the device knows at the sync key it sent, or false for a key that is not the current or the one before.
func (hs *hierarchy) base(key uint64) (map[string]folderEntry, bool) {
	switch {
	case key == 0:
		return map[string]folderEntry{}, true
	case hs == nil:
		return nil, false
	case key == hs.Key:
		return hs.Sent, true
	case key == hs.PrevKey && hs.PrevSent != nil:
		return hs.PrevSent, true
	}
	return nil, false
}

// advance gives a new sync key at which the device knows sent, after the key it came from.
func (hs *hierarchy) advance(from uint64, fromSent, sent map[string]folderEntry) uint64 {
	hs.Counter++
	hs.PrevKey, hs.PrevSent = from, fromSent
	if from == 0 {
		hs.PrevSent = nil // a device that asks with 0 again simply starts over
	}
	hs.Key, hs.Sent = hs.Counter, sent
	return hs.Key
}

func (h *Handler) mailHandle(acc Account) (ext.Mail, error) {
	return h.host.Mail(acc.Mailbox)
}

// folderSync answers FolderSync.
func (h *Handler) folderSync(acc Account, req request, in *Node) (*Node, int) {
	reply := func(status string, rest ...*Node) (*Node, int) {
		return E("FolderHierarchy:FolderSync", append([]*Node{T("FolderHierarchy:Status", status)}, rest...)...), http.StatusOK
	}
	if ok, status := h.provisioned(acc, req); !ok {
		return reply(status)
	}
	if in == nil || in.Name != "FolderHierarchy:FolderSync" {
		return reply(fhBadRequest)
	}
	key, ok := parseSyncKey(in.ChildText("FolderHierarchy:SyncKey"))
	if !ok {
		return reply(fhBadSyncKey)
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		h.log.Error("activesync mailbox could not be opened", "account", acc.Address, "error", err.Error())
		return reply(fhServerError)
	}
	var out *Node
	err = h.withState(acc, func(s *easState) (bool, error) {
		d, changed := s.device(req, h.now())
		if d.Hierarchy == nil {
			if key != 0 {
				out, _ = reply(fhBadSyncKey)
				return changed, nil
			}
			d.Hierarchy, changed = newHierarchy(), true
		}
		hs := d.Hierarchy
		base, ok := hs.base(key)
		if !ok {
			out, _ = reply(fhBadSyncKey)
			return changed, nil
		}
		nextID := hs.NextID
		cur := h.hierarchyNow(acc, mh, hs)
		if hs.NextID != nextID {
			changed = true
		}
		adds, updates, deletes := changes(base, cur)
		newKey := hs.Key
		if key == 0 || key != hs.Key || len(adds)+len(updates)+len(deletes) > 0 {
			newKey, changed = hs.advance(key, base, cur), true
		}
		keep := map[string]bool{}
		for _, e := range cur {
			keep[e.Key] = true
		}
		hs.pruneIDs(keep)
		ch := E("FolderHierarchy:Changes", T("FolderHierarchy:Count", strconv.Itoa(len(adds)+len(updates)+len(deletes))))
		for _, id := range updates {
			ch.Children = append(ch.Children, entryNode("FolderHierarchy:Update", id, cur[id]))
		}
		for _, id := range deletes {
			ch.Children = append(ch.Children, E("FolderHierarchy:Delete", T("FolderHierarchy:ServerId", id)))
		}
		for _, id := range adds {
			ch.Children = append(ch.Children, entryNode("FolderHierarchy:Add", id, cur[id]))
		}
		out, _ = reply(fhOK, T("FolderHierarchy:SyncKey", strconv.FormatUint(newKey, 10)), ch)
		return changed, nil
	})
	if err != nil {
		h.log.Error("activesync device state could not be used", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		return reply(fhServerError)
	}
	return out, http.StatusOK
}

// folderOp is the frame the three folder commands share: the provisioning check, the request's sync key, which must
// be the device's current one, and on success a new sync key at which the device knows the change the command made
// (and only that: changes made elsewhere meanwhile still come with the next FolderSync).
func (h *Handler) folderOp(acc Account, req request, in *Node, cmd string,
	op func(mh ext.Mail, hs *hierarchy, cur map[string]folderEntry) (status string, extra []*Node, apply func(sent map[string]folderEntry)),
) (*Node, int) {
	root := "FolderHierarchy:" + cmd
	reply := func(status string, rest ...*Node) (*Node, int) {
		return E(root, append([]*Node{T("FolderHierarchy:Status", status)}, rest...)...), http.StatusOK
	}
	if ok, status := h.provisioned(acc, req); !ok {
		return reply(status)
	}
	if in == nil || in.Name != root {
		return reply(fhBadRequest)
	}
	key, ok := parseSyncKey(in.ChildText("FolderHierarchy:SyncKey"))
	if !ok || key == 0 {
		return reply(fhBadSyncKey)
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		h.log.Error("activesync mailbox could not be opened", "account", acc.Address, "error", err.Error())
		return reply(fhServerError)
	}
	var out *Node
	err = h.withState(acc, func(s *easState) (bool, error) {
		d, changed := s.device(req, h.now())
		hs := d.Hierarchy
		if hs == nil || key != hs.Key {
			out, _ = reply(fhBadSyncKey)
			return changed, nil
		}
		nextID := hs.NextID
		status, extra, apply := op(mh, hs, h.hierarchyNow(acc, mh, hs))
		if hs.NextID != nextID {
			changed = true
		}
		if status != fhOK {
			out, _ = reply(status)
			return changed, nil
		}
		sent := make(map[string]folderEntry, len(hs.Sent)+1)
		for id, e := range hs.Sent {
			sent[id] = e
		}
		apply(sent)
		newKey := hs.advance(key, hs.Sent, sent)
		out, _ = reply(fhOK, append([]*Node{T("FolderHierarchy:SyncKey", strconv.FormatUint(newKey, 10))}, extra...)...)
		return true, nil
	})
	if err != nil {
		h.log.Error("activesync device state could not be used", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		return reply(fhServerError)
	}
	return out, http.StatusOK
}

// displayName checks a folder name part a device sent: one level, as the store allows it.
func displayName(mh ext.Mail, s string) (string, bool) {
	if s == "" || strings.Contains(s, ext.FolderDelimiter) {
		return "", false
	}
	n, err := mh.CheckFolderName(s)
	if err != nil || n != s { // "inbox" in any case would become INBOX
		return "", false
	}
	return s, true
}

// mailFolder finds the IMAP folder a server id names, or false for an unknown id or a folder that is not an IMAP one.
func mailFolder(mh ext.Mail, hs *hierarchy, serverID string) (ext.FolderInfo, string, bool) {
	key := hs.keyOf(serverID)
	if key == "" || virtualKey(key) {
		return ext.FolderInfo{}, key, false
	}
	i := slices.IndexFunc(mh.Folders(), func(f ext.FolderInfo) bool { return f.ID == key })
	if i < 0 {
		return ext.FolderInfo{}, key, false
	}
	return mh.Folders()[i], key, true
}

// parentName is the full name of the folder a ParentId names, "" for the root; status is not fhOK when it names no
// IMAP folder.
func parentName(mh ext.Mail, hs *hierarchy, parentID, specialStatus string) (string, string) {
	if parentID == rootID {
		return "", fhOK
	}
	p, key, ok := mailFolder(mh, hs, parentID)
	switch {
	case ok:
		return p.Name, fhOK
	case virtualKey(key):
		return "", specialStatus
	}
	return "", fhNoParent
}

func join(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + ext.FolderDelimiter + name
}

// folderCreate answers FolderCreate: a mail folder at the root or inside an IMAP folder.
func (h *Handler) folderCreate(acc Account, req request, in *Node) (*Node, int) {
	return h.folderOp(acc, req, in, "FolderCreate", func(mh ext.Mail, hs *hierarchy, _ map[string]folderEntry) (string, []*Node, func(map[string]folderEntry)) {
		name, ok := displayName(mh, in.ChildText("FolderHierarchy:DisplayName"))
		parentID := in.ChildText("FolderHierarchy:ParentId")
		typ, err := strconv.Atoi(in.ChildText("FolderHierarchy:Type"))
		if !ok || parentID == "" || err != nil || typ < 1 || typ > 19 {
			return fhBadRequest, nil, nil
		}
		if typ == typeUserCalendar || typ == typeUserContacts || typ == typeUserTasks {
			return h.createPIMFolder(acc, hs, typ, name, parentID)
		}
		if typ != typeUserGeneric && typ != typeUserMail && typ != typeUserNotes {
			return fhServerError, nil, nil
		}
		parent, status := parentName(mh, hs, parentID, fhSpecial)
		switch {
		case status != fhOK:
			return status, nil, nil
		case typ == typeUserNotes && !applenote.InNotes(parent):
			return fhServerError, nil, nil // a notes folder goes inside the IMAP folder Notes
		case typ != typeUserNotes && applenote.InNotes(parent):
			return fhSpecial, nil, nil // inside Notes, every folder holds notes
		}
		if typ == typeUserGeneric {
			typ = typeUserMail // as FolderSync will announce it
		}
		fi, err := mh.CreateFolder(join(parent, name))
		switch {
		case errors.Is(err, ext.ErrFolderExists):
			return fhExists, nil, nil
		case errors.Is(err, ext.ErrFolderName):
			return fhBadRequest, nil, nil
		case err != nil:
			h.log.Error("activesync folder could not be made", "account", acc.Address, "error", err.Error())
			return fhServerError, nil, nil
		}
		id := hs.serverID(fi.ID)
		h.log.Info("activesync folder made", "account", acc.Address, "tenant", acc.Tenant)
		return fhOK, []*Node{T("FolderHierarchy:ServerId", id)}, func(sent map[string]folderEntry) {
			sent[id] = folderEntry{Key: fi.ID, Parent: parentID, Name: name, Type: typ}
		}
	})
}

// folderUpdate answers FolderUpdate: a rename, a move, or both, of a folder that is not a standard one.
func (h *Handler) folderUpdate(acc Account, req request, in *Node) (*Node, int) {
	return h.folderOp(acc, req, in, "FolderUpdate", func(mh ext.Mail, hs *hierarchy, cur map[string]folderEntry) (string, []*Node, func(map[string]folderEntry)) {
		serverID := in.ChildText("FolderHierarchy:ServerId")
		parentID := in.ChildText("FolderHierarchy:ParentId")
		name, ok := displayName(mh, in.ChildText("FolderHierarchy:DisplayName"))
		if serverID == "" || parentID == "" || !ok {
			return fhBadRequest, nil, nil
		}
		f, key, found := mailFolder(mh, hs, serverID)
		if userPIMKey(key) {
			if parentID != rootID {
				return fhNoParent, nil, nil // calendars and address books are not nested
			}
			return h.renamePIMFolder(acc, key, name, cur[serverID], serverID)
		}
		switch {
		case virtualKey(key) || found && standard(f):
			return fhExists, nil, nil // 2 is also "a special folder" for FolderUpdate
		case !found:
			return fhNoFolder, nil, nil
		}
		parent, status := parentName(mh, hs, parentID, fhNoParent)
		if status != fhOK {
			return status, nil, nil
		}
		newName := join(parent, name)
		if newName == f.Name {
			return fhOK, nil, func(sent map[string]folderEntry) { sent[serverID] = cur[serverID] }
		}
		err := mh.RenameFolder(f.ID, newName)
		switch {
		case errors.Is(err, ext.ErrFolderExists):
			return fhExists, nil, nil
		case errors.Is(err, ext.ErrNotAllowed):
			return fhNoParent, nil, nil // into itself
		case errors.Is(err, ext.ErrFolderName):
			return fhBadRequest, nil, nil
		case errors.Is(err, ext.ErrNoFolder):
			return fhNoFolder, nil, nil
		case err != nil:
			h.log.Error("activesync folder could not be renamed", "account", acc.Address, "error", err.Error())
			return fhServerError, nil, nil
		}
		return fhOK, nil, func(sent map[string]folderEntry) {
			sent[serverID] = folderEntry{Key: f.ID, Parent: parentID, Name: name, Type: cur[serverID].Type}
		}
	})
}

// folderDelete answers FolderDelete: the folder, every folder below it and their messages, as Exchange does. A
// standard folder, or a folder with one below it, is not deleted.
func (h *Handler) folderDelete(acc Account, req request, in *Node) (*Node, int) {
	return h.folderOp(acc, req, in, "FolderDelete", func(mh ext.Mail, hs *hierarchy, _ map[string]folderEntry) (string, []*Node, func(map[string]folderEntry)) {
		serverID := in.ChildText("FolderHierarchy:ServerId")
		if serverID == "" {
			return fhBadRequest, nil, nil
		}
		f, key, found := mailFolder(mh, hs, serverID)
		if userPIMKey(key) {
			return h.deletePIMFolder(acc, key, serverID)
		}
		switch {
		case virtualKey(key) || found && standard(f):
			return fhSpecial, nil, nil
		case !found:
			return fhNoFolder, nil, nil
		}
		var tree []ext.FolderInfo
		for _, g := range mh.Folders() {
			if g.ID == f.ID || strings.HasPrefix(g.Name, f.Name+ext.FolderDelimiter) {
				if standard(g) {
					return fhSpecial, nil, nil
				}
				tree = append(tree, g)
			}
		}
		// the deepest first: the store deletes only a folder with none below it
		slices.SortFunc(tree, func(a, b ext.FolderInfo) int {
			return strings.Count(b.Name, ext.FolderDelimiter) - strings.Count(a.Name, ext.FolderDelimiter)
		})
		var gone []string
		for _, g := range tree {
			if err := mh.DeleteFolder(g.ID); err != nil && !errors.Is(err, ext.ErrNoFolder) {
				h.log.Error("activesync folder could not be deleted", "account", acc.Address, "error", err.Error())
				return fhServerError, nil, nil
			}
			gone = append(gone, g.ID)
		}
		h.log.Info("activesync folder deleted", "account", acc.Address, "tenant", acc.Tenant, "folders", len(gone))
		return fhOK, nil, func(sent map[string]folderEntry) {
			for id, e := range sent {
				if slices.Contains(gone, e.Key) {
					delete(sent, id)
				}
			}
		}
	})
}
