// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Copy rules between two calendars of one account (work item #1144, slice S1): the engine that copies the events of
// one calendar into another, so the busy time of one shows in the other. There is no provider here: the rules are
// given by the caller (the control plane keeps them since slice S2, and hands each active one to mk-mail's internal
// call calendars/copy-rules/run after a change and every 5 minutes), and SyncCopyRule brings the copies of one rule in
// line with their originals. A direction a rule no longer has loses its copies at its next run, and RemoveCopyRule
// takes every copy of a rule that is removed.
//
//   - A rule is between two calendars A and B of one account: one way (A to B or B to A) or both ways, and a detail
//     level. Busy only (the default) copies an event as "Busy" with its times and nothing else; whole event adds
//     the title, place, description and the video link. An event marked private or confidential (CLASS) is copied
//     busy only, whatever the rule says. Never attendees, organizer or alarms.
//   - Which events: those that take the owner's time. Not cancelled, not marked free (TRANSP:TRANSPARENT), not
//     declined by the account's own address. An all-day event only when it is marked busy (TRANSP:OPAQUE, written
//     out) and the rule does not leave all-day events out (SkipAllDay). A tentative event counts as busy, as RFC
//     5545 has it: only TRANSPARENT is free.
//   - A copy is an event of its own with its own UID, mkcopy-<lane>-<original>: two hashes, of the rule and the
//     direction, and of the original's UID, so the copy names nothing of the original. One UID is one event in the
//     whole account, so a copy cannot keep the original's. An event with a UID of that form is a copy and is never
//     copied again, by any rule: a rule both ways cannot loop, and no copy of a copy is made.
//   - The link from a copy to its original is kept in copies.json in the account's directory: for each direction of
//     each rule, the copy's UID, the original's UID and JMAP id, and the ETags both had when the copy was written,
//     so a second run reads nothing that did not change.
//   - A recurring event is copied as its series: the rule and its exceptions, each overridden instance as an
//     override. An instance that does not count (cancelled, free, declined) becomes an EXDATE of the copy.
//   - The copy follows its original: changed with it, removed when it is removed or no longer counts. A copy changed
//     or removed by hand is put back by the next run; a copy moved to another calendar is taken back.
//   - Only events in the window (CopyRule.From and To; by default from 7 days back to 12 months ahead) are copied or
//     updated. A copy whose original has left the window is kept as it is until the original goes.
//   - Nothing is sent: a copy has no ORGANIZER and no ATTENDEE, and it is written to the storage as the import does
//     (import.go), not by a PUT, so no scheduling message is made.

// The directions of a rule.
const (
	CopyAToB = "a-to-b"
	CopyBToA = "b-to-a"
	CopyBoth = "both"
)

// The detail levels of a copy.
const (
	CopyBusy  = "busy"
	CopyWhole = "whole"
)

// The default window: from 7 days back to 12 months ahead of now.
const (
	copyBack   = 7 * 24 * time.Hour
	copyMonths = 12
)

// ErrBadRule is a rule that is not one: no valid id, the same calendar twice, or an unknown direction or detail.
var ErrBadRule = errors.New("caldav: the copy rule is not valid")

// CopyRule is one rule between two calendars of an account.
type CopyRule struct {
	// ID is the rule's id, in the store id form (a UUID). It names the rule's copies: a rule with another id makes
	// other copies.
	ID string
	// A and B are the store ids of the two calendars.
	A, B string
	// Direction is CopyAToB, CopyBToA or CopyBoth.
	Direction string
	// Detail is CopyBusy ("" is CopyBusy) or CopyWhole.
	Detail string
	// SkipAllDay leaves all-day events out, even those marked busy.
	SkipAllDay bool
	// From and To bound the window in Unix seconds; 0 is the default (7 days back, 12 months ahead).
	From, To int64
}

// CopyReport counts what one run did.
type CopyReport struct {
	Created   int // copies written for the first time
	Updated   int // copies written again: the original or the copy changed
	Removed   int // copies whose original is gone or no longer counts
	Unchanged int // copies already as they should be
	Skipped   int // originals that could not be copied: not readable, too large for the calendar, or no room
}

func (r CopyReport) add(o CopyReport) CopyReport {
	return CopyReport{r.Created + o.Created, r.Updated + o.Updated, r.Removed + o.Removed, r.Unchanged + o.Unchanged, r.Skipped + o.Skipped}
}

// copyFormat is the version of the copies' form; a change makes every copy be written again.
const copyFormat = "1"

// copyUIDPrefix starts the UID of every copy.
const copyUIDPrefix = "mkcopy-"

// IsCopyUID tells whether uid is the UID of a copy a rule made.
func IsCopyUID(uid string) bool {
	rest, ok := strings.CutPrefix(uid, copyUIDPrefix)
	if !ok || len(rest) != 16+1+32 || rest[16] != '-' {
		return false
	}
	return isHex(rest[:16]) && isHex(rest[17:])
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func hashHex(parts ...string) string {
	sum := sha256.Sum256([]byte("mailkern copy\x00" + strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// laneKey names one direction of one rule.
func laneKey(rule, from, to string) string { return rule + ":" + from + ">" + to }

// lanePrefix starts the UID of every copy of one lane.
func lanePrefix(lane string) string { return copyUIDPrefix + hashHex("lane", lane)[:16] + "-" }

func copyUID(lane, srcUID string) string { return lanePrefix(lane) + hashHex("uid", lane, srcUID)[:32] }

// The links between copies and their originals, copies.json in the account's directory.
const copiesVersion = 1

// maxCopiesFile bounds copies.json: many links for each of MaxObjects objects of many calendars.
const maxCopiesFile = 64 << 20

type copyMap struct {
	Version int                  `json:"version"`
	Lanes   map[string]*copyLane `json:"lanes"`
}

// copyLane is one direction of a rule: its copies by their UID.
type copyLane struct {
	Rule   string               `json:"rule"`
	From   string               `json:"from"`
	To     string               `json:"to"`
	Copies map[string]*copyLink `json:"copies"`
}

// copyLink is one copy's original, and the state both were in when the copy was written.
type copyLink struct {
	SourceUID  string `json:"srcUid"`
	SourceID   string `json:"srcId"`
	SourceETag string `json:"srcEtag"`
	ETag       string `json:"etag"`
	// Settings is what of the rule shaped the copy (copySettings); another value writes it again.
	Settings string `json:"set"`
}

func (s *Storage) copiesPath(mb store.Mailbox) (string, error) {
	acc, err := s.accountDir(mb)
	if err != nil {
		return "", err
	}
	return filepath.Join(acc, "copies.json"), nil
}

// copies reads the account's links; an account without the file has none.
func (s *Storage) copies(mb store.Mailbox) (*copyMap, error) {
	p, err := s.copiesPath(mb)
	if err != nil {
		return nil, err
	}
	data, err := s.readFile(p, maxCopiesFile)
	if errors.Is(err, fs.ErrNotExist) {
		return &copyMap{Version: copiesVersion, Lanes: map[string]*copyLane{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var m copyMap
	if err := json.Unmarshal(data, &m); err != nil || m.Version != copiesVersion {
		return nil, errBadStorage
	}
	if m.Lanes == nil {
		m.Lanes = map[string]*copyLane{}
	}
	for _, l := range m.Lanes {
		if l == nil {
			return nil, errBadStorage
		}
		if l.Copies == nil {
			l.Copies = map[string]*copyLink{}
		}
		for uid, c := range l.Copies {
			if c == nil || !IsCopyUID(uid) {
				return nil, errBadStorage
			}
		}
	}
	return &m, nil
}

func (s *Storage) writeCopies(mb store.Mailbox, m *copyMap) error {
	p, err := s.copiesPath(mb)
	if err != nil {
		return err
	}
	return s.writeJSON(p, m)
}

// CopyOrigin is the original of a copy.
type CopyOrigin struct {
	Rule     string // the rule's id
	Calendar string // the original's calendar (store id)
	Event    string // the original's JMAP id
}

// CopyOf tells, for an event of the account, the original it is a copy of; ok is false when the event is no copy a
// rule made and keeps.
func (s *Server) CopyOf(acc Account, uid string) (CopyOrigin, bool, error) {
	if !IsCopyUID(uid) {
		return CopyOrigin{}, false, nil
	}
	defer s.st.lock(acc.Mailbox)()
	m, err := s.st.copies(acc.Mailbox)
	if err != nil {
		return CopyOrigin{}, false, err
	}
	for _, l := range m.Lanes {
		if c := l.Copies[uid]; c != nil {
			return CopyOrigin{Rule: l.Rule, Calendar: l.From, Event: c.SourceID}, true, nil
		}
	}
	return CopyOrigin{}, false, nil
}

// SyncCopyRule brings the copies of the rule in line with their originals, in each direction it has, and reports
// what it did. A run right after another changes nothing. The calendars must be the account's and take events
// (ErrNotFound, ErrNoEvents); a rule that is not valid is ErrBadRule.
func (s *Server) SyncCopyRule(acc Account, r CopyRule) (CopyReport, error) {
	if !acc.Mailbox.Valid() {
		return CopyReport{}, errors.New("caldav: the account's ids are not valid")
	}
	if r.Detail == "" {
		r.Detail = CopyBusy
	}
	if !store.ValidStoreID(r.ID) || !store.ValidStoreID(r.A) || !store.ValidStoreID(r.B) || r.A == r.B ||
		r.Direction != CopyAToB && r.Direction != CopyBToA && r.Direction != CopyBoth ||
		r.Detail != CopyBusy && r.Detail != CopyWhole || r.From < 0 || r.To < 0 || r.From != 0 && r.To != 0 && r.From >= r.To {
		return CopyReport{}, ErrBadRule
	}
	if !s.take(acc.Mailbox) {
		return CopyReport{}, ErrBusy
	}
	defer s.release(acc.Mailbox)

	now := s.now()
	win := span{Start: r.From, End: r.To}
	if win.Start == 0 {
		win.Start = now.Add(-copyBack).Unix()
	}
	if win.End == 0 {
		win.End = now.AddDate(0, copyMonths, 0).Unix()
	}

	mb := acc.Mailbox
	defer s.st.lock(mb)()
	cals, err := s.st.calendars(mb)
	if err != nil {
		return CopyReport{}, err
	}
	var a, b *Calendar
	for _, c := range cals.Calendars {
		switch c.ID {
		case r.A:
			a = c
		case r.B:
			b = c
		}
	}
	if a == nil || b == nil {
		return CopyReport{}, ErrNotFound
	}
	if !slices.Contains(a.Components, "VEVENT") || !slices.Contains(b.Components, "VEVENT") {
		return CopyReport{}, ErrNoEvents
	}
	links, err := s.st.copies(mb)
	if err != nil {
		return CopyReport{}, err
	}
	var rep CopyReport
	type lane struct{ from, to *Calendar }
	var lanes []lane
	if r.Direction != CopyBToA {
		lanes = append(lanes, lane{a, b})
	}
	if r.Direction != CopyAToB {
		lanes = append(lanes, lane{b, a})
	}
	keep := map[string]bool{}
	for _, l := range lanes {
		keep[laneKey(r.ID, l.from.ID, l.to.ID)] = true
		lr, err := s.copyLane(acc, cals, r, l.from, l.to, links, win)
		rep = rep.add(lr)
		if err != nil {
			return rep, err
		}
	}
	// a direction the rule no longer has (it was both ways, or the other way): its copies go (slice S2)
	n, err := s.dropLanes(mb, cals, links, func(key string, l *copyLane) bool { return l.Rule == r.ID && !keep[key] })
	rep.Removed += n
	return rep, err
}

// RemoveCopyRule removes every copy the rule made, in each direction, and its links (work item #1144, slice S2: a
// rule removed takes its copies with it). The originals are not touched. A rule that made none removes nothing.
func (s *Server) RemoveCopyRule(acc Account, ruleID string) (int, error) {
	if !acc.Mailbox.Valid() {
		return 0, errors.New("caldav: the account's ids are not valid")
	}
	if !store.ValidStoreID(ruleID) {
		return 0, ErrBadRule
	}
	if !s.take(acc.Mailbox) {
		return 0, ErrBusy
	}
	defer s.release(acc.Mailbox)
	mb := acc.Mailbox
	defer s.st.lock(mb)()
	cals, err := s.st.calendars(mb)
	if err != nil {
		return 0, err
	}
	links, err := s.st.copies(mb)
	if err != nil {
		return 0, err
	}
	return s.dropLanes(mb, cals, links, func(_ string, l *copyLane) bool { return l.Rule == ruleID })
}

// dropLanes removes the copies of the lanes that match, from whatever calendar of the account holds them, and their
// links. The caller holds the account's lock.
func (s *Server) dropLanes(mb store.Mailbox, cals *calendarList, links *copyMap, match func(string, *copyLane) bool) (int, error) {
	var keys []string
	for key, l := range links.Lanes {
		if match(key, l) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return 0, nil
	}
	slices.Sort(keys)
	removed := 0
	for _, c := range cals.Calendars {
		idx, err := s.st.index(mb, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return removed, err
		}
		var names []string
		for name, o := range idx.Objects {
			for _, key := range keys {
				if strings.HasPrefix(o.UID, lanePrefix(key)) {
					names = append(names, name)
					break
				}
			}
		}
		if len(names) == 0 {
			continue
		}
		slices.Sort(names)
		if err := s.commitCopies(mb, c, idx, nil, names); err != nil {
			return removed, err
		}
		removed += len(names)
	}
	for _, key := range keys {
		delete(links.Lanes, key)
	}
	return removed, s.st.writeCopies(mb, links)
}

// copySettings is what of a rule shapes a copy, seen from acc.
func copySettings(acc Account, r CopyRule) string {
	skip := "0"
	if r.SkipAllDay {
		skip = "1"
	}
	return copyFormat + "|" + r.Detail + "|" + skip + "|" + selfAddress(acc)
}

// pendingCopy is a copy to write in a lane's target calendar.
type pendingCopy struct {
	name     string
	old, obj *Object
	path     string
	data     []byte
}

// copyLane runs one direction of a rule. The caller holds the account's lock.
func (s *Server) copyLane(acc Account, cals *calendarList, r CopyRule, from, to *Calendar, links *copyMap, win span) (CopyReport, error) {
	var rep CopyReport
	mb := acc.Mailbox
	key := laneKey(r.ID, from.ID, to.ID)
	prefix := lanePrefix(key)
	settings := copySettings(acc, r)
	old := links.Lanes[key]
	if old == nil {
		old = &copyLane{Copies: map[string]*copyLink{}}
	}
	next := &copyLane{Rule: r.ID, From: from.ID, To: to.ID, Copies: map[string]*copyLink{}}

	src, err := s.st.index(mb, from.ID, s.cfg.MaxObjects)
	if err != nil {
		return rep, err
	}
	dst, err := s.st.index(mb, to.ID, s.cfg.MaxObjects)
	if err != nil {
		return rep, err
	}
	inDst := map[string]string{} // a copy's UID: its name in the target calendar
	for name, o := range dst.Objects {
		if strings.HasPrefix(o.UID, prefix) {
			inDst[o.UID] = name
		}
	}
	// A copy of this lane in a calendar other than the target was moved there by hand: it is taken back.
	stray := map[string][]string{} // calendar id: names
	for _, c := range cals.Calendars {
		if c.ID == to.ID {
			continue
		}
		idx := src
		if c.ID != from.ID {
			if idx, err = s.st.index(mb, c.ID, s.cfg.MaxObjects); err != nil {
				return rep, err
			}
		}
		for name, o := range idx.Objects {
			if strings.HasPrefix(o.UID, prefix) {
				stray[c.ID] = append(stray[c.ID], name)
			}
		}
	}
	used, err := s.usage(mb, cals)
	if err != nil {
		return rep, err
	}

	me := selfAddress(acc)
	keep := map[string]bool{} // the copies that stay in the target
	var writes []pendingCopy
	count := len(dst.Objects)
	for _, name := range src.sortedNames() {
		o := src.Objects[name]
		if !isEvent(from.ID, o) || IsCopyUID(o.UID) {
			continue
		}
		cu := copyUID(key, o.UID)
		dstName, have := inDst[cu]
		link := old.Copies[cu]
		if !o.Span.overlaps(win.Start, win.End) {
			// out of the window: the copy, if there is one, is left as it is until its original goes
			if have {
				keep[cu] = true
				if link != nil {
					next.Copies[cu] = link
				}
			}
			continue
		}
		srcID := EventObjectID(from.ID, name, o)
		// skip leaves the copy, if there is one, as it is: nothing new is known of what it should be
		skip := func() {
			rep.Skipped++
			if have {
				keep[cu] = true
				if link != nil {
					next.Copies[cu] = link
				}
			}
		}
		if have && link != nil && link.SourceETag == o.ETag && link.Settings == settings && dst.Objects[dstName].ETag == link.ETag {
			keep[cu] = true
			next.Copies[cu] = &copyLink{SourceUID: o.UID, SourceID: srcID, SourceETag: o.ETag, ETag: link.ETag, Settings: settings}
			rep.Unchanged++
			continue
		}
		raw, err := s.st.readObject(mb, from.ID, o, int64(Ceilings.MaxResourceSize))
		var obj *ical.Component
		if err == nil {
			obj, err = ical.Parse(raw)
		}
		if err != nil {
			s.log.Warn("caldav: an event could not be read for its copy", "tenant", mb.Tenant, "mailbox", mb.ID, "calendar", from.ID, "err", err)
			skip()
			continue
		}
		cp := copyOf(obj, cu, me, r)
		if cp == nil {
			continue // nothing of it takes time: its copy, if any, goes
		}
		data, err := cp.Encode()
		if err == nil {
			err = ical.Validate(cp)
		}
		if err == nil {
			_, _, err = checkResource(cp, to.Components)
		}
		if err != nil || len(data) > s.cfg.MaxResourceSize {
			skip()
			continue
		}
		etag := etagOf(data)
		if have && dst.Objects[dstName].ETag == etag {
			keep[cu] = true
			next.Copies[cu] = &copyLink{SourceUID: o.UID, SourceID: srcID, SourceETag: o.ETag, ETag: etag, Settings: settings}
			rep.Unchanged++
			continue
		}
		var prev *Object
		if have {
			prev = dst.Objects[dstName]
		} else {
			if count >= s.cfg.MaxObjects {
				skip()
				continue
			}
			for dstName == "" || dst.Objects[dstName] != nil || slices.ContainsFunc(writes, func(w pendingCopy) bool { return w.name == dstName }) {
				dstName = newBlobID() + ".ics"
			}
		}
		grow := int64(len(data))
		if prev != nil {
			grow -= prev.Size
		}
		if used+grow > s.cfg.MaxAccountBytes {
			skip()
			continue
		}
		id := ""
		if prev != nil {
			id = EventObjectID(to.ID, dstName, prev)
		} else {
			id = newEventID()
			count++
		}
		sp, exact := objectSpan(cp, "VEVENT")
		obj2 := &Object{Blob: newBlobID(), ETag: etag, UID: cu, Comp: "VEVENT", Size: int64(len(data)), Modified: s.now().Unix(), Span: sp, Exact: exact, ID: id}
		path, err := s.st.blobPath(mb, to.ID, obj2.Blob)
		if err != nil {
			return rep, err
		}
		writes = append(writes, pendingCopy{name: dstName, old: prev, obj: obj2, path: path, data: data})
		used += grow
		keep[cu] = true
		next.Copies[cu] = &copyLink{SourceUID: o.UID, SourceID: srcID, SourceETag: o.ETag, ETag: etag, Settings: settings}
		if prev != nil {
			rep.Updated++
		} else {
			rep.Created++
		}
	}
	var removes []string
	for uid, name := range inDst {
		if !keep[uid] {
			removes = append(removes, name)
		}
	}
	slices.Sort(removes)
	rep.Removed += len(removes)

	if err := s.commitCopies(mb, to, dst, writes, removes); err != nil {
		return rep, err
	}
	for calID, names := range stray {
		c := cals.Calendars[slices.IndexFunc(cals.Calendars, func(c *Calendar) bool { return c.ID == calID })]
		idx, err := s.st.index(mb, calID, s.cfg.MaxObjects)
		if err != nil {
			return rep, err
		}
		for _, name := range names {
			if err := s.removeObject(mb, c, idx, name); err != nil {
				return rep, err
			}
		}
	}
	if len(next.Copies) == 0 && links.Lanes[key] == nil {
		return rep, nil
	}
	links.Lanes[key] = next
	return rep, s.st.writeCopies(mb, links)
}

// commitCopies writes a lane's copies and removes those that go, with one write of the calendar's index, as the
// import does: the files first, then the index, then the files replaced or removed. A failure leaves the index as
// it was and removes the files written.
func (s *Server) commitCopies(mb store.Mailbox, cal *Calendar, idx *objectIndex, writes []pendingCopy, removes []string) error {
	if len(writes) == 0 && len(removes) == 0 {
		return nil
	}
	if len(writes) > 0 {
		err := writeAll(len(writes), func(i int) error { return s.st.writeFile(writes[i].path, writes[i].data, false) })
		var dir string
		if err == nil {
			dir, err = s.st.calendarDir(mb, cal.ID)
		}
		if err == nil {
			err = syncDir(dir)
		}
		if err != nil {
			for _, w := range writes {
				_ = os.Remove(w.path)
			}
			return err
		}
	}
	gone := map[string]*Object{}
	for _, name := range removes {
		gone[name] = idx.Objects[name]
		delete(idx.Objects, name)
	}
	for _, w := range writes {
		idx.Objects[w.name] = w.obj
	}
	idx.Seq++
	if err := s.st.writeIndex(mb, cal.ID, idx); err != nil {
		for _, w := range writes {
			_ = os.Remove(w.path)
		}
		return err
	}
	var ch change
	for _, w := range writes {
		if w.old != nil {
			if p, err := s.st.blobPath(mb, cal.ID, w.old.Blob); err == nil {
				_ = os.Remove(p)
			}
			ch.eventsUpdated = append(ch.eventsUpdated, w.obj.ID)
		} else {
			ch.eventsCreated = append(ch.eventsCreated, w.obj.ID)
		}
	}
	for _, name := range removes {
		o := gone[name]
		ch.eventsDestroyed = append(ch.eventsDestroyed, EventObjectID(cal.ID, name, o))
		if p, err := s.st.blobPath(mb, cal.ID, o.Blob); err == nil {
			_ = os.Remove(p)
		}
	}
	s.st.changed(mb, ch)
	return nil
}

// takesTime tells whether one component of an event takes the owner's (me) time for a rule.
func takesTime(c *ical.Component, me string, r CopyRule) bool {
	if p := c.Prop("STATUS"); p != nil && strings.EqualFold(p.Value, "CANCELLED") {
		return false
	}
	transp := ""
	if p := c.Prop("TRANSP"); p != nil {
		transp = strings.ToUpper(p.Value)
	}
	if transp == "TRANSPARENT" {
		return false
	}
	if a := attendeeProp(c, me); a != nil && partstat(a) == "DECLINED" {
		return false
	}
	if allDay(c) {
		return !r.SkipAllDay && transp == "OPAQUE"
	}
	return true
}

func allDay(c *ical.Component) bool {
	p := c.Prop("DTSTART")
	if p == nil {
		return false
	}
	dt, err := p.DateTime()
	return err == nil && dt.DateOnly
}

// private tells whether an event's owner marked any of its components private or confidential.
func private(obj *ical.Component) bool {
	for _, c := range obj.ChildrenNamed("VEVENT") {
		if p := c.Prop("CLASS"); p != nil && (strings.EqualFold(p.Value, "PRIVATE") || strings.EqualFold(p.Value, "CONFIDENTIAL")) {
			return true
		}
	}
	return false
}

// The properties a copy keeps of each component: the times always, and for a whole-event copy what is shown of it
// (the video link of a meeting is in CONFERENCE, URL or a provider's own property).
var (
	copyTimeProps  = []string{"DTSTART", "DTEND", "DURATION", "RRULE", "RDATE", "EXDATE", "RECURRENCE-ID"}
	copyWholeProps = []string{"SUMMARY", "LOCATION", "DESCRIPTION", "URL", "CONFERENCE", "X-GOOGLE-CONFERENCE", "X-MICROSOFT-SKYPETEAMSMEETINGURL"}
)

// copyOf is the copy of an event for a rule, with the UID uid, or nil when nothing of it takes time.
func copyOf(obj *ical.Component, uid, me string, r CopyRule) *ical.Component {
	whole := r.Detail == CopyWhole && !private(obj)
	var master *ical.Component
	var overrides []*ical.Component
	for _, c := range obj.ChildrenNamed("VEVENT") {
		if c.Prop("RECURRENCE-ID") == nil {
			master = c
		} else {
			overrides = append(overrides, c)
		}
	}
	out := &ical.Component{Name: "VCALENDAR", Props: []ical.Property{
		{Name: "VERSION", Value: "2.0"},
		{Name: "PRODID", Value: "-//Mailkern//Calendar copy//EN"},
	}}
	var events []*ical.Component
	var masterCopy *ical.Component
	if master != nil && takesTime(master, me, r) {
		masterCopy = copyComp(master, uid, whole)
		events = append(events, masterCopy)
	}
	for _, c := range overrides {
		rid := c.Prop("RECURRENCE-ID")
		_, ranged := rid.Param("RANGE")
		switch {
		case takesTime(c, me, r):
			events = append(events, copyComp(c, uid, whole))
		case masterCopy == nil:
			// the series takes no time and neither does this instance
		case ranged:
			// this instance and those after it take no time: an override marked free says so
			fc := copyComp(c, uid, whole)
			setProp(fc, "TRANSP", "TRANSPARENT")
			events = append(events, fc)
		default:
			masterCopy.Props = append(masterCopy.Props, ical.Property{Name: "EXDATE", Params: withoutParams(rid, "RANGE"), Value: rid.Value})
		}
	}
	if len(events) == 0 {
		return nil
	}
	for _, tz := range obj.ChildrenNamed("VTIMEZONE") {
		out.Children = append(out.Children, cloneComp(tz))
	}
	out.Children = append(out.Children, events...)
	return out
}

// copyComp is the copy of one component: its UID is uid, its DTSTAMP the original's, its times, and "Busy" or what a
// whole-event copy shows. It is marked busy (TRANSP:OPAQUE), so a calendar it is copied on to counts it.
func copyComp(c *ical.Component, uid string, whole bool) *ical.Component {
	out := &ical.Component{Name: "VEVENT", Props: []ical.Property{{Name: "UID", Value: uid}}}
	if p := c.Prop("DTSTAMP"); p != nil {
		out.Props = append(out.Props, cloneProp(p))
	}
	for _, name := range copyTimeProps {
		for _, p := range c.PropsNamed(name) {
			out.Props = append(out.Props, cloneProp(p))
		}
	}
	if whole {
		for _, name := range copyWholeProps {
			for _, p := range c.PropsNamed(name) {
				out.Props = append(out.Props, cloneProp(p))
			}
		}
	} else {
		out.Props = append(out.Props, ical.Property{Name: "SUMMARY", Value: "Busy"})
	}
	out.Props = append(out.Props, ical.Property{Name: "TRANSP", Value: "OPAQUE"})
	return out
}

func cloneProp(p *ical.Property) ical.Property {
	q := ical.Property{Name: p.Name, Value: p.Value, Params: make([]ical.Param, len(p.Params))}
	for i, prm := range p.Params {
		q.Params[i] = ical.Param{Name: prm.Name, Values: append([]string(nil), prm.Values...)}
	}
	return q
}
