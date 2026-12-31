// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// Sync for the Email class ([MS-ASCMD] 2.2.1.21, [MS-ASEMAIL], work item #779) over the mailbox's IMAP folders.
//
//   - Server to device: deletes, changes of the read state and the flag, and adds (the newest first, in the filter's
//     window, at most Config.MailWindow, mailwindow.go); a known message that falls out of the window is a SoftDelete. WindowSize bounds the items of a
//     collection and of the whole request (100 by default, 512 at most); what is left is MoreAvailable.
//   - Device to server: Change (Read, Flag), Delete (to the Trash unless DeletesAsMoves is 0 or the message is in
//     the Trash, where it is removed), Fetch, and Add of a draft in the Drafts folder (16.0 and later, drafts.go).
//   - An empty Sync repeats the last full one with the current keys; a Partial one adds its collections to it.
//   - Wait and HeartbeatInterval hold the request while nothing has changed, looked at when the stores tell of a
//     change (#782) and every pollEvery besides, up to maxHold (below the listener's write timeout), then answer as
//     if the wait had run out. Ping (ping.go) is the real push.
//   - Contacts, calendars, task lists and notes sync on the same frame (pim.go); the Outbox, and a stand-in whose
//     store is not given, sync as empty.
//
// The state is the device's per-collection Sync state (mailstate.go).

// Sync statuses ([MS-ASCMD] 2.2.3.177.16).
const (
	syncOK          = "1"
	syncBadKey      = "3"
	syncProtocol    = "4"
	syncServerError = "5"
	syncConvert     = "6"
	syncNotFound    = "8"
	syncHierarchy   = "12"
	syncIncomplete  = "13"
	syncBadWait     = "14"
	syncTooMany     = "15"
)

// Limits of a Sync.
const (
	defaultWindow      = 100
	maxWindow          = 512
	maxSyncCollections = 100
	maxClientCommands  = 500
	maxHold            = 45 * time.Second // under the JMAP listener's write timeout of a minute
)

// An answer ends with MoreAvailable once it holds maxSyncBytes or took maxSyncWork, whatever the window allows, and
// always after at least one item (#2483): a window of long HTML mails was tens of megabytes, which a phone on a slow
// line did not get before the write timeout, so it asked for the same again and never came further.
const (
	maxSyncBytes = 2 << 20
	maxSyncWork  = 5 * time.Second
)

// syncBudget is what is left of one Sync answer.
type syncBudget struct {
	items int
	bytes int
	until time.Time
	now   func() time.Time
}

// take counts an item of an answer and tells whether another may follow.
func (b *syncBudget) take(n *Node) bool {
	b.bytes -= n.size()
	return b.more()
}

func (b *syncBudget) more() bool { return b.bytes > 0 && b.now().Before(b.until) }

// window is how many items a collection with this window may still have.
func (b *syncBudget) window(n int) int {
	if !b.more() {
		return 0
	}
	return min(n, b.items)
}

// mailColl is a collection a request names, found in the device's folder id map.
type mailColl struct {
	id     string // the collection id: the folder's server id
	key    string // the folder key
	folder ext.FolderInfo
	mail   bool // an IMAP folder of mail: its items are messages
	notes  bool // a Notes folder, or the stand-in for the folder Notes: its items are notes (note.go)
}

// resolveColl finds a collection id among the device's folders now.
func resolveColl(mh ext.Mail, hs *hierarchy, id string) (mailColl, bool) {
	if hs == nil {
		return mailColl{}, false
	}
	key := hs.keyOf(id)
	if key == "" {
		return mailColl{}, false
	}
	if virtualKey(key) {
		return mailColl{id: id, key: key, notes: key == notesKey}, true
	}
	for _, f := range mh.Folders() {
		if f.ID == key {
			notes := applenote.InNotes(f.Name)
			return mailColl{id: id, key: key, folder: f, mail: !notes, notes: notes}, true
		}
	}
	return mailColl{}, false
}

// collReq is one Collection of a Sync request.
type collReq struct {
	syncKey        string
	id             string
	getChanges     bool
	window         int
	deletesAsMoves bool
	opts           *syncOptions // what replaces the collection's stored options; nil: they stay
	asked          string       // the FilterType as the request had it, for the log (requestlog.go)
	fetch          *syncOptions // the options of a request that only fetches, for its answer alone (#2622)
	commands       *Node
	supported      *Node
}

// fetchOnly reports whether a collection's commands are fetches and nothing else.
func fetchOnly(commands *Node) bool {
	for _, c := range commands.childrenOrNil() {
		if c.Name != "AirSync:Fetch" {
			return false
		}
	}
	return len(commands.childrenOrNil()) > 0
}

// fetchOptions are the options an item the device fetches is rendered with.
func (cr *collReq) fetchOptions(cs *collState) syncOptions {
	if cr.fetch != nil {
		return *cr.fetch
	}
	return cs.Opts
}

func parseWindow(s string, def int) int {
	n, err := strconv.Atoi(s)
	switch {
	case s == "" || err != nil || n <= 0:
		return def
	case n > maxWindow:
		return maxWindow
	}
	return n
}

// parseOptions reads a collection's Options for its class (Email, Contacts, Calendar, Tasks or Notes; not SMS, which
// is not served); nil when there is none for it.
func parseOptions(c *Node) *syncOptions {
	var found *Node
	for _, o := range c.Children {
		if o.Name != "AirSync:Options" {
			continue
		}
		if cl := o.ChildText("AirSync:Class"); cl == "" || cl == "Email" || cl == "Contacts" || cl == "Calendar" || cl == "Tasks" || cl == "Notes" {
			found = o
			break
		}
	}
	if found == nil {
		return nil
	}
	opts := &syncOptions{}
	if f, err := strconv.Atoi(found.ChildText("AirSync:FilterType")); err == nil && f >= 0 && f <= 8 {
		opts.Filter = f
	}
	if m, err := strconv.Atoi(found.ChildText("AirSync:MIMESupport")); err == nil && m >= 0 && m <= 2 {
		opts.MIMESupport = m
	}
	opts.Conversation = found.ChildText("AirSync:ConversationMode") == "1"
	for _, bp := range found.Children {
		if bp.Name != "AirSyncBase:BodyPreference" || len(opts.Body) >= maxBodyPrefs {
			continue
		}
		t, err := strconv.Atoi(bp.ChildText("AirSyncBase:Type"))
		if err != nil || t < bodyPlain || t > bodyMIME {
			continue
		}
		p := bodyPref{Type: t, AllOrNone: bp.ChildText("AirSyncBase:AllOrNone") == "1"}
		if n, err := strconv.ParseInt(bp.ChildText("AirSyncBase:TruncationSize"), 10, 64); err == nil && n > 0 && n < 1<<32 {
			p.Truncation = n
		}
		if n, err := strconv.Atoi(bp.ChildText("AirSyncBase:Preview")); err == nil && n > 0 {
			p.Preview = min(n, maxPreview)
		}
		opts.Body = append(opts.Body, p)
	}
	return opts
}

// filterCutoff is the oldest internal date the filter type lets in ([MS-ASCMD] 2.2.3.69.2); zero for none.
func filterCutoff(filter int, now time.Time) time.Time {
	days := filterDays[filter]
	if days == 0 {
		return time.Time{}
	}
	return now.AddDate(0, 0, -days)
}

// syncDiff is what the device is missing, in the order it is sent.
type syncDiff struct {
	deletes, soft []uint32
	changes       []ext.Message // by modseq
	adds          []ext.Message // the newest first
	maxModSeq     uint64
}

func (d syncDiff) total() int { return len(d.deletes) + len(d.soft) + len(d.changes) + len(d.adds) }

// diff compares the folder's messages with what the device knows. A message marked \Deleted counts as gone.
func diff(msgs []ext.Message, known uidSet, modseq uint64, echo map[string]uint64, cutoff time.Time) syncDiff {
	var d syncDiff
	d.maxModSeq = modseq
	live := make(map[uint32]bool, len(msgs))
	for _, m := range msgs {
		if m.ModSeq > d.maxModSeq {
			d.maxModSeq = m.ModSeq
		}
		if m.Flags&ext.FlagDeleted != 0 {
			continue
		}
		inWindow := cutoff.IsZero() || !m.InternalDate.Before(cutoff)
		live[m.UID] = true
		switch has := known.has(m.UID); {
		case has && !inWindow:
			d.soft = append(d.soft, m.UID)
		case has && m.ModSeq > modseq && echo[strconv.FormatUint(uint64(m.UID), 10)] != m.ModSeq:
			d.changes = append(d.changes, m)
		case !has && inWindow:
			d.adds = append(d.adds, m)
		}
	}
	for _, u := range known {
		if !live[u] {
			d.deletes = append(d.deletes, u)
		}
	}
	slices.SortFunc(d.changes, func(a, b ext.Message) int { return compareU64(a.ModSeq, b.ModSeq) })
	slices.SortFunc(d.adds, func(a, b ext.Message) int {
		if c := b.InternalDate.Compare(a.InternalDate); c != 0 {
			return c
		}
		return compareU64(uint64(b.UID), uint64(a.UID))
	})
	return d
}

func compareU64(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// sync answers Sync.
func (h *Handler) sync(acc Account, req request, in *Node) (*Node, int) {
	top := func(status string, rest ...*Node) (*Node, int) {
		return E("AirSync:Sync", append([]*Node{T("AirSync:Status", status)}, rest...)...), http.StatusOK
	}
	if ok, status := h.provisioned(acc, req); !ok {
		return top(status)
	}
	if in != nil && in.Name != "AirSync:Sync" {
		return top(syncProtocol)
	}
	// the hold
	var hold time.Duration
	// out of range, the answer's Limit is the nearest value allowed
	limit := func(n, lo, hi int) string {
		if n < lo {
			return strconv.Itoa(lo)
		}
		return strconv.Itoa(hi)
	}
	if w := in.ChildText("AirSync:Wait"); w != "" {
		n, err := strconv.Atoi(w)
		if err != nil || n < 1 || n > 59 {
			return top(syncBadWait, T("AirSync:Limit", limit(n, 1, 59)))
		}
		hold = time.Duration(n) * time.Minute
	}
	if hb := in.ChildText("AirSync:HeartbeatInterval"); hb != "" {
		n, err := strconv.Atoi(hb)
		if err != nil || n < 60 || n > 3540 || hold > 0 {
			return top(syncBadWait, T("AirSync:Limit", limit(n, 60, 3540)))
		}
		hold = time.Duration(n) * time.Second
	}
	hold = min(hold, h.maxHold)
	topWindow := parseWindow(in.ChildText("AirSync:WindowSize"), maxWindow)
	partial := in.Child("AirSync:Partial") != nil
	var reqs []collReq
	for _, c := range in.Child("AirSync:Collections").childrenOrNil() {
		if c.Name != "AirSync:Collection" {
			continue
		}
		cr := collReq{syncKey: c.ChildText("AirSync:SyncKey"), id: c.ChildText("AirSync:CollectionId"),
			window: parseWindow(c.ChildText("AirSync:WindowSize"), defaultWindow), opts: parseOptions(c),
			deletesAsMoves: c.ChildText("AirSync:DeletesAsMoves") != "0", commands: c.Child("AirSync:Commands"),
			supported: c.Child("AirSync:Supported")}
		cr.asked = askedFilter(c, cr.opts)
		// A phone fetches one opened mail with Options of its own: the whole message as MIME, and no FilterType. They
		// say how to answer the fetch, not how the folder is synced from now on. Stored, they took the folder's window
		// and its body form away from the Syncs and Pings after it (#2622).
		if fetchOnly(cr.commands) {
			cr.opts, cr.fetch = nil, cr.opts
		}
		cr.getChanges = cr.syncKey != "0"
		if g := c.Child("AirSync:GetChanges"); g != nil {
			cr.getChanges = g.Text == "" || g.Text == "1"
		}
		if cr.id == "" || len(cr.id) > maxServerID {
			return top(syncProtocol)
		}
		reqs = append(reqs, cr)
	}
	if len(reqs) > maxSyncCollections {
		return top(syncTooMany, T("AirSync:Limit", strconv.Itoa(maxSyncCollections)))
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		h.log.Error("activesync mailbox could not be opened", "account", acc.Address, "error", err.Error())
		return top(syncServerError)
	}
	deadline := h.now().Add(hold)
	var wake <-chan struct{} // the stores' change notifications (#782); without a place in the hub, polling alone
	if hold > 0 {
		key := strings.ToLower(req.DeviceID) + "/sync"
		if w, ok := h.pings.join(acc.Mailbox, key); ok {
			defer h.pings.leave(acc.Mailbox, key, w)
			wake = w.wake
		}
	}
	var fingerprint string
	var state *easState
	defer func() { req.stateSize(state.bytes()) }()
	for first := true; ; first = false {
		var out *Node
		var quiet bool
		var colls []mailColl
		err = h.withState(acc, func(s *easState) (bool, error) {
			state = s
			d, changed := s.device(req, h.now())
			if first && d.touchSync(h.now()) {
				changed = true // the device list's "last sync" (#782)
			}
			if d.Hierarchy == nil {
				out, _ = top(syncHierarchy)
				return changed, nil
			}
			// an empty request repeats the last one; a partial one adds to it
			if in == nil || partial {
				if d.LastSync == nil {
					out, _ = top(syncIncomplete)
					return changed, nil
				}
				reqs = mergeLast(reqs, d, d.Hierarchy)
				if in.Child("AirSync:WindowSize") == nil {
					topWindow = d.LastSync.Window
				}
			} else if len(reqs) == 0 {
				out, _ = top(syncIncomplete)
				return changed, nil
			}
			if topWindow <= 0 {
				topWindow = maxWindow
			}
			if !first {
				for i := range reqs {
					reqs[i].commands = nil // a held request applies the device's commands once
				}
			}
			// the summary a held request compares against is taken before the changes are worked out, so a change
			// that comes in between is either in this answer or ends the hold
			for _, cr := range reqs {
				if coll, ok := resolveColl(mh, d.Hierarchy, cr.id); ok {
					colls = append(colls, coll)
				}
			}
			fingerprint = h.collsPrint(acc, mh, colls)
			budget := syncBudget{items: topWindow, bytes: maxSyncBytes, until: h.now().Add(maxSyncWork), now: h.now}
			list := E("AirSync:Collections")
			quiet = true
			last := &lastSync{Window: topWindow}
			for i := range reqs {
				cr := &reqs[i]
				node, coll, chg, busy := h.syncCollection(acc, req, d, mh, cr, &budget)
				list.Children = append(list.Children, node)
				h.logRefused(acc, coll, node)
				h.noteSync(req.sync, mh, d, cr, node)
				changed = changed || chg
				quiet = quiet && !busy
				if coll.key != "" {
					last.Collections = append(last.Collections, lastColl{Key: coll.key, Window: cr.window})
					cr.syncKey = node.ChildText("AirSync:SyncKey") // a held request goes on from the key it was given
					cr.getChanges = true
				}
			}
			if in != nil && first {
				d.LastSync, changed = last, true
			}
			pruneMail(d, mh)
			out = E("AirSync:Sync", list)
			return changed, nil
		})
		if err != nil {
			h.log.Error("activesync device state could not be used", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
			return top(syncServerError)
		}
		if !quiet || hold <= 0 || out.Child("AirSync:Collections") == nil {
			return out, http.StatusOK
		}
		if !h.waitForChange(req.context(), acc, mh, colls, fingerprint, deadline, wake) {
			if h.stopping() { // nothing of the device's is lost: a Sync that changed something is never held
				return h.comeBack(req)
			}
			return out, http.StatusOK
		}
	}
}

// mergeLast adds the collections of the device's last full Sync that the request does not name (all of them for an
// empty request), at their current sync keys.
func mergeLast(reqs []collReq, d *deviceState, hs *hierarchy) []collReq {
	named := map[string]bool{}
	for _, r := range reqs {
		named[r.id] = true
	}
	for _, lc := range d.LastSync.Collections {
		id, ok := hs.IDs[lc.Key]
		cs := d.Mail[lc.Key]
		if !ok || cs == nil || named[id] {
			continue
		}
		reqs = append(reqs, collReq{syncKey: strconv.FormatUint(cs.Key, 10), id: id, getChanges: true, asked: "repeat",
			window: parseWindow(strconv.Itoa(lc.Window), defaultWindow), deletesAsMoves: true})
	}
	return reqs
}

// pruneMail drops the Sync state of collections whose folder is gone.
func pruneMail(d *deviceState, mh ext.Mail) {
	if len(d.Mail) == 0 {
		return
	}
	live := map[string]bool{}
	for _, f := range mh.Folders() {
		live[f.ID] = true
	}
	for k := range d.Mail {
		if !virtualKey(k) && !live[k] {
			delete(d.Mail, k)
		}
	}
}

// foldersPrint is a short summary of the collections' folders that changes with any change in them.
func foldersPrint(mh ext.Mail, colls []mailColl) string {
	var b []byte
	for _, c := range colls {
		if !c.mail && !c.notes {
			continue
		}
		key := c.key
		if c.notes {
			if key = notesFolderOf(mh, c.key); key == "" {
				b = append(b, "none;"...)
				continue
			}
		}
		st, err := mh.Status(key)
		if err != nil {
			b = append(b, "gone;"...)
			continue
		}
		b = strconv.AppendUint(b, st.HighestModSeq, 10)
		b = append(b, '.')
		b = strconv.AppendUint(b, uint64(st.UIDNext), 10)
		b = append(b, '.')
		b = strconv.AppendInt(b, int64(st.Messages), 10)
		b = append(b, ';')
	}
	return string(b)
}

// collsPrint is foldersPrint with, when a collection of contacts or events is among them, the states of the
// address books and calendars, and when a task list is, a digest of the to-dos.
func (h *Handler) collsPrint(acc Account, mh ext.Mail, colls []mailColl) string {
	p := foldersPrint(mh, colls)
	pim, tasks := false, false
	for _, c := range colls {
		switch h.collKind(c) {
		case pimContacts, pimCalendar:
			pim = true
		case pimTasks:
			tasks = true
		}
	}
	if pim {
		p += h.pimPrint(acc.Mailbox)
	}
	if tasks {
		p += h.tasksPrint(acc)
	}
	return p
}

// waitForChange sleeps until a collection's folder changes (true) or the deadline passes (false). It looks when the
// stores tell of a change (wake, #782) and every pollEvery besides.
func (h *Handler) waitForChange(ctx context.Context, acc Account, mh ext.Mail, colls []mailColl, print string, deadline time.Time, wake <-chan struct{}) bool {
	for {
		left := deadline.Sub(h.now())
		if left <= 0 || ctx.Err() != nil || h.stopping() {
			return false
		}
		t := time.NewTimer(min(left, h.pollEvery))
		select {
		case <-ctx.Done():
		case <-h.stopped():
		case <-t.C:
		case <-wake:
		}
		t.Stop()
		if h.collsPrint(acc, mh, colls) != print {
			return true
		}
	}
}

// syncCollection answers one collection. changed says the state needs writing; busy that the answer carries
// something (an item, a response, a status other than success).
func (h *Handler) syncCollection(acc Account, req request, d *deviceState, mh ext.Mail, cr *collReq, budget *syncBudget) (*Node, mailColl, bool, bool) {
	answer := func(key, status string, rest ...*Node) *Node {
		return E("AirSync:Collection", append([]*Node{T("AirSync:SyncKey", key), T("AirSync:CollectionId", cr.id), T("AirSync:Status", status)}, rest...)...)
	}
	key, ok := parseSyncKey(cr.syncKey)
	if !ok {
		return answer("0", syncBadKey), mailColl{}, false, true
	}
	coll, found := resolveColl(mh, d.Hierarchy, cr.id)
	if !found {
		return answer(cr.syncKey, syncHierarchy), mailColl{}, false, true
	}
	if d.Mail == nil {
		d.Mail = map[string]*collState{}
	}
	cs := d.Mail[coll.key]
	if key == 0 {
		if cs == nil {
			if len(d.Mail) >= maxCollections {
				return answer("0", syncServerError), mailColl{}, false, true
			}
			cs = &collState{}
			d.Mail[coll.key] = cs
		}
		if cr.opts != nil {
			cs.Opts = *cr.opts
		}
		if cr.supported != nil {
			cs.Supported = parseSupported(cr.supported)
		}
		cs.AddsAt = nil
		newKey := cs.advance(collSnap{}, collSnap{})
		return answer(strconv.FormatUint(newKey, 10), syncOK), coll, true, true
	}
	if cs == nil {
		return answer("0", syncBadKey), mailColl{}, false, true
	}
	base, ok := cs.base(key)
	if !ok {
		return answer("0", syncBadKey), mailColl{}, false, true
	}
	changed := false
	if cr.opts != nil && !optsEqual(cs.Opts, *cr.opts) {
		cs.Opts, changed = *cr.opts, true
	}
	if kind := h.collKind(coll); kind != "" {
		return h.syncPIM(acc, req, kind, coll, cr, cs, key, base, changed, budget, answer)
	}
	if !coll.mail {
		// the Outbox, or a calendar, contacts or tasks stand-in without its store: empty; device commands are refused
		// one by one
		var resp []*Node
		if cr.commands != nil {
			for _, c := range cr.commands.Children {
				resp = append(resp, commandResponse(c, syncConvert))
			}
		}
		if len(resp) > 0 {
			return answer(cr.syncKey, syncOK, E("AirSync:Responses", resp...)), coll, changed, true
		}
		return answer(cr.syncKey, syncOK), coll, changed, false
	}
	known, err := parseUIDSet(base.Known)
	if err != nil {
		return answer("0", syncBadKey), mailColl{}, changed, true
	}
	next := collSnap{ModSeq: base.ModSeq, Echo: map[string]uint64{}}
	for k, v := range base.Echo {
		next.Echo[k] = v
	}
	msgs, err := mh.Messages(coll.key)
	if err != nil {
		h.log.Error("activesync folder could not be read", "account", acc.Address, "error", err.Error())
		return answer(cr.syncKey, syncServerError), coll, changed, true
	}
	var responses []*Node
	applied := false
	adds := map[string]string{}
	if cr.commands != nil {
		if len(cr.commands.Children) > maxClientCommands {
			return answer(cr.syncKey, syncProtocol), coll, changed, true
		}
		repeat := cs.Prev != nil && key == cs.Prev.Key
		var gone map[uint32]bool
		var added []uint32
		responses, gone, added, applied = h.applyCommands(acc, req, mh, coll, cr, cs, msgs, next.Echo, repeat, adds)
		known = known.without(gone).with(added)
		if applied {
			if msgs, err = mh.Messages(coll.key); err != nil {
				return answer(cr.syncKey, syncServerError), coll, changed, true
			}
		}
	}
	var commands []*Node
	more := false
	if cr.getChanges {
		window := budget.window(cr.window)
		df := diff(msgs, known, base.ModSeq, next.Echo, h.mailCutoff(coll, cs.Opts.Filter))
		sent := 0
		gone := map[uint32]bool{}
		for _, u := range df.deletes {
			if sent >= window {
				break
			}
			commands = append(commands, E("AirSync:Delete", T("AirSync:ServerId", itemID(coll.id, u))))
			gone[u] = true
			sent++
		}
		lastChange, allChanges := base.ModSeq, true
		for i, m := range df.changes {
			if sent >= window {
				allChanges = i == len(df.changes)
				break
			}
			commands = append(commands, E("AirSync:Change", T("AirSync:ServerId", itemID(coll.id, m.UID)), changeData(m)))
			lastChange = m.ModSeq
			sent++
		}
		var added []uint32
		for _, m := range df.adds {
			if sent >= window {
				break
			}
			added = append(added, m.UID)
			sent++
			mm, err := openMail(mh, m)
			if err != nil {
				h.log.Warn("activesync message could not be read", "account", acc.Address, "error", err.Error())
				continue
			}
			data, ok := h.renderEmail(acc, m.UID, mm, coll.id, cs.Opts, req.Version, coll.folder.Role == "drafts")
			mm.close()
			if !ok {
				continue // logged; counted as sent and known, so the next Sync does not try it again
			}
			commands = append(commands, E("AirSync:Add", T("AirSync:ServerId", itemID(coll.id, m.UID)), data))
			if !budget.take(data) {
				break
			}
		}
		// What left the window goes last: when a window is made smaller there are thousands of these, and new mail and
		// read marks do not wait for them (#2623).
		for _, u := range df.soft {
			if sent >= window {
				break
			}
			commands = append(commands, E("AirSync:SoftDelete", T("AirSync:ServerId", itemID(coll.id, u))))
			gone[u] = true
			sent++
		}
		more = sent < df.total()
		budget.items -= sent
		known = known.without(gone).with(added)
		if allChanges {
			next.ModSeq = df.maxModSeq
		} else {
			next.ModSeq = lastChange
		}
	} else {
		next.ModSeq = base.ModSeq
	}
	next.Known = known.String()
	pruneEcho(next.Echo, msgs)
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
	if !applied && len(commands) == 0 && next.ModSeq == base.ModSeq && next.Known == base.Known {
		return answer(cr.syncKey, syncOK, rest...), coll, changed, busy
	}
	cs.AddsAt = nil
	if len(adds) > 0 {
		cs.AddsAt = adds
	}
	newKey := cs.advance(base, next)
	return answer(strconv.FormatUint(newKey, 10), syncOK, rest...), coll, true, busy || applied
}

func optsEqual(a, b syncOptions) bool {
	return a.Filter == b.Filter && a.MIMESupport == b.MIMESupport && a.Conversation == b.Conversation && slices.Equal(a.Body, b.Body)
}

// pruneEcho keeps the device's own changes that are still the messages' latest, at most maxEcho.
func pruneEcho(echo map[string]uint64, msgs []ext.Message) {
	if len(echo) == 0 {
		return
	}
	cur := make(map[string]uint64, len(echo))
	for _, m := range msgs {
		k := strconv.FormatUint(uint64(m.UID), 10)
		if _, ok := echo[k]; ok {
			cur[k] = m.ModSeq
		}
	}
	for k, v := range echo {
		if cur[k] != v || len(echo) > maxEcho {
			delete(echo, k)
		}
	}
}

func commandResponse(c *Node, status string) *Node {
	switch c.Name {
	case "AirSync:Add":
		return E("AirSync:Add", T("AirSync:ClientId", c.ChildText("AirSync:ClientId")), T("AirSync:Status", status))
	default:
		name := c.Name
		if name != "AirSync:Change" && name != "AirSync:Delete" && name != "AirSync:Fetch" {
			name = "AirSync:Change"
		}
		return E(name, T("AirSync:ServerId", c.ChildText("AirSync:ServerId")), T("AirSync:Status", status))
	}
}

// applyCommands applies the device's commands to the folder. It returns the responses, the UIDs the device no longer
// has, the UIDs it now has, and whether anything in the folder changed.
func (h *Handler) applyCommands(acc Account, req request, mh ext.Mail, coll mailColl, cr *collReq, cs *collState,
	msgs []ext.Message, echo map[string]uint64, repeat bool, adds map[string]string,
) (responses []*Node, gone map[uint32]bool, added []uint32, applied bool) {
	gone = map[uint32]bool{}
	byUID := make(map[uint32]ext.Message, len(msgs))
	for _, m := range msgs {
		byUID[m.UID] = m
	}
	find := func(sid string) (ext.Message, bool) {
		col, uid, ok := parseItemID(sid)
		if !ok || col != coll.id {
			return ext.Message{}, false
		}
		m, ok := byUID[uid]
		return m, ok && m.Flags&ext.FlagDeleted == 0
	}
	for _, c := range cr.commands.Children {
		sid := c.ChildText("AirSync:ServerId")
		switch c.Name {
		case "AirSync:Change":
			m, ok := find(sid)
			if !ok {
				responses = append(responses, commandResponse(c, syncNotFound))
				continue
			}
			if coll.folder.Role == "drafts" && c.Child("AirSync:ApplicationData").Child("AirSyncBase:Body") != nil {
				// a draft edited on the device is made again (drafts.go)
				newUID, status := h.replaceDraft(acc, req, mh, coll, m, c.Child("AirSync:ApplicationData"))
				if status != syncOK {
					responses = append(responses, commandResponse(c, status))
				}
				applied = applied || newUID != 0
				continue
			}
			flags := m.Flags
			data := c.Child("AirSync:ApplicationData")
			switch data.ChildText("Email:Read") {
			case "1":
				flags |= ext.FlagSeen
			case "0":
				flags &^= ext.FlagSeen
			}
			if f := data.Child("Email:Flag"); f != nil {
				if f.ChildText("Email:FlagStatus") == "2" {
					flags |= ext.FlagFlagged
				} else {
					flags &^= ext.FlagFlagged
				}
			}
			if flags == m.Flags {
				continue
			}
			nm, err := mh.SetFlags(coll.key, m.UID, flags, m.Keywords)
			if err != nil {
				h.log.Warn("activesync flag change failed", "account", acc.Address, "error", err.Error())
				responses = append(responses, commandResponse(c, syncServerError))
				continue
			}
			echo[strconv.FormatUint(uint64(m.UID), 10)] = nm.ModSeq
			applied = true
		case "AirSync:Delete":
			m, ok := find(sid)
			if !ok {
				if col, uid, ok := parseItemID(sid); ok && col == coll.id {
					gone[uid] = true // already gone: the device's delete stands
				}
				continue
			}
			if err := h.deleteMessage(mh, coll.folder, m, cr.deletesAsMoves); err != nil {
				h.log.Warn("activesync delete failed", "account", acc.Address, "error", err.Error())
				responses = append(responses, commandResponse(c, syncServerError))
				continue
			}
			gone[m.UID], applied = true, true
		case "AirSync:Fetch":
			m, ok := find(sid)
			if !ok {
				responses = append(responses, commandResponse(c, syncNotFound))
				continue
			}
			mm, err := openMail(mh, m)
			if err != nil {
				responses = append(responses, commandResponse(c, syncServerError))
				continue
			}
			data, ok := h.renderEmail(acc, m.UID, mm, coll.id, cr.fetchOptions(cs), req.Version, coll.folder.Role == "drafts")
			mm.close()
			if !ok {
				responses = append(responses, commandResponse(c, syncServerError))
				continue
			}
			responses = append(responses, E("AirSync:Fetch", T("AirSync:ServerId", sid), T("AirSync:Status", syncOK), data))
		case "AirSync:Add":
			clientID := c.ChildText("AirSync:ClientId")
			if clientID == "" || len(clientID) > maxClientID {
				responses = append(responses, commandResponse(c, syncProtocol))
				continue
			}
			if repeat {
				if sid, ok := cs.AddsAt[clientID]; ok {
					adds[clientID] = sid
					responses = append(responses, E("AirSync:Add", T("AirSync:ClientId", clientID), T("AirSync:ServerId", sid), T("AirSync:Status", syncOK)))
					continue
				}
			}
			if coll.folder.Role != "drafts" || !isV16(req.Version) || len(adds) >= maxAddsAt {
				responses = append(responses, commandResponse(c, syncConvert))
				continue
			}
			uid, attRefs, status := h.addDraft(acc, req, mh, coll, c.Child("AirSync:ApplicationData"))
			if status != syncOK {
				responses = append(responses, commandResponse(c, status))
				continue
			}
			sid := itemID(coll.id, uid)
			adds[clientID] = sid
			added, applied = append(added, uid), true
			r := E("AirSync:Add", T("AirSync:ClientId", clientID), T("AirSync:ServerId", sid), T("AirSync:Status", syncOK))
			if len(attRefs) > 0 {
				atts := E("AirSyncBase:Attachments")
				for _, a := range attRefs {
					atts.Children = append(atts.Children, E("AirSyncBase:Attachment", T("AirSyncBase:ClientId", a[0]), T("AirSyncBase:FileReference", a[1])))
				}
				r.Children = append(r.Children, atts)
			}
			responses = append(responses, r)
		default:
			responses = append(responses, commandResponse(c, syncProtocol))
		}
	}
	return responses, gone, added, applied
}

func isV16(v string) bool { return v == "16.0" || v == "16.1" }

// trashOf is the mailbox's Trash folder.
func trashOf(mh ext.Mail) (ext.FolderInfo, bool) {
	for _, f := range mh.Folders() {
		if f.Role == "trash" {
			return f, true
		}
	}
	return ext.FolderInfo{}, false
}

// deleteMessage moves a message to the Trash, or removes it where it is in the Trash, there is no Trash or the device
// asked for no moves.
func (h *Handler) deleteMessage(mh ext.Mail, from ext.FolderInfo, m ext.Message, asMove bool) error {
	if trash, ok := trashOf(mh); ok && asMove && trash.ID != from.ID {
		_, err := mh.Move(from.ID, m.UID, trash.ID)
		if errors.Is(err, ext.ErrNoMessage) {
			return nil
		}
		return err
	}
	_, err := mh.Expunge(from.ID, []uint32{m.UID})
	return err
}
