// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/imip"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Meetings (work item #780): the invitations in the Inbox, and MeetingResponse ([MS-ASCMD] 2.2.1.11).
//
// An invitation that reaches a mailbox is already in its calendar, waiting for an answer: the scheduling of package
// caldav puts it there (from a mailbox of the tenant at once, from elsewhere by iMIP when the mail is delivered). The
// mail itself is shown as a meeting request (MessageClass IPM.Schedule.Meeting.Request with Email:MeetingRequest)
// so the device offers Accept, Tentative and Decline; a cancellation and an answer get their own message classes.
//
// MeetingResponse answers for the account: its PARTSTAT in the calendar's copy becomes ACCEPTED, TENTATIVE or
// DECLINED (a declined meeting leaves the calendar, as Exchange does), through the same write a CalDAV client
// makes. The answer to the organizer goes the way the protocol version says: on 14.x the device sends it itself by
// SendMail, so the store sends nothing; on 16.x the server sends it when the request has SendResponse
// ([MS-ASCMD] 2.2.3.161), through caldav's scheduling (inside the tenant, or by iMIP), and not without.
//
// A device may also answer without MeetingResponse: by the mail to the organizer alone (answeredByMail), or by adding
// or changing the event in its calendar (addOwnAnswer). Each ends in the calendar here too (#2486).

// MeetingResponse statuses ([MS-ASCMD] 2.2.3.177.10).
const (
	mrOK          = "1"
	mrInvalid     = "2"
	mrMailbox     = "3"
	mrServerError = "4"
)

const maxMeetingRequests = 50

// meetingResponse answers MeetingResponse.
func (h *Handler) meetingResponse(acc Account, req request, in *Node) (*Node, int) {
	root := func(rest ...*Node) (*Node, int) { return E("MeetingResponse:MeetingResponse", rest...), http.StatusOK }
	if ok, status := h.provisioned(acc, req); !ok {
		return root(E("MeetingResponse:Result", T("MeetingResponse:Status", status)))
	}
	if in == nil || in.Name != "MeetingResponse:MeetingResponse" || len(in.Children) == 0 || len(in.Children) > maxMeetingRequests {
		return root(E("MeetingResponse:Result", T("MeetingResponse:Status", mrInvalid)))
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		return root(E("MeetingResponse:Result", T("MeetingResponse:Status", mrServerError)))
	}
	s, err := h.readStateLocked(acc)
	if err != nil {
		return root(E("MeetingResponse:Result", T("MeetingResponse:Status", mrServerError)))
	}
	var hs *hierarchy
	if d := s.Devices[strings.ToLower(req.DeviceID)]; d != nil {
		hs = d.Hierarchy
	}
	var out []*Node
	for _, r := range in.Children {
		if r.Name != "MeetingResponse:Request" {
			continue
		}
		reqID := r.ChildText("MeetingResponse:RequestId")
		status, calID := h.answerMeeting(acc, req, mh, hs, r)
		res := E("MeetingResponse:Result")
		if reqID != "" { // none with a LongId
			res.Children = append(res.Children, T("MeetingResponse:RequestId", reqID))
		}
		res.Children = append(res.Children, T("MeetingResponse:Status", status))
		if calID != "" {
			res.Children = append(res.Children, T("MeetingResponse:CalendarId", calID))
		}
		out = append(out, res)
	}
	return root(out...)
}

var userPartstat = map[string]string{"1": "ACCEPTED", "2": "TENTATIVE", "3": "DECLINED"}

// The answers of the log line "activesync meeting answer": what became of it (result), in fixed words.
const (
	ansCreated   = "created"            // put in the calendar
	ansUpdated   = "updated"            // the event there has the answer
	ansRemoved   = "removed"            // declined
	ansNothing   = "nothing to do"      // declined and not there, or answered so already
	ansNotAsked  = "not an answer"      // no such UserResponse or InstanceId
	ansNoFolder  = "folder not known"   // a CollectionId the device does not have
	ansNoMail    = "mail not found"     // moved or deleted before the answer
	ansNoInvite  = "no invitation"      // the mail carries none that can be read
	ansNoEvent   = "event not found"    // not in the calendar
	ansNotNamed  = "not an attendee"    // an event in the calendar that asks somebody else
	ansOwn       = "own meeting"        // the account organizes it
	ansOther     = "another organizer"  // the event with that UID is someone else's
	ansNoRoom    = "no calendar"        // none that takes events
	ansStore     = "store: "            // with the store's error, a fixed text
	ansUnusable  = "event not readable" // stored, but it does not parse
	viaMail      = "mail"
	viaCalendar  = "calendar"
	viaMailReply = "sent reply"
)

// logAnswer says what became of a meeting answer: no subject, address or anything else of the meeting.
func (h *Handler) logAnswer(acc Account, via, ps, status, result string) {
	h.log.Info("activesync meeting answer", "tenant", acc.Tenant, "mailbox", acc.Mailbox.ID, "via", via, "answer", ps, "status", status, "result", result)
}

// answerMeeting answers one request: its status, and the calendar item's ServerId for an accepted or tentative one.
func (h *Handler) answerMeeting(acc Account, req request, mh ext.Mail, hs *hierarchy, r *Node) (status, calID string) {
	via, result := viaMail, ansNotAsked
	ps := userPartstat[r.ChildText("MeetingResponse:UserResponse")]
	defer func() { h.logAnswer(acc, via, ps, status, result) }()
	if ps == "" || h.cals == nil {
		return mrInvalid, ""
	}
	collID := r.ChildText("MeetingResponse:CollectionId")
	reqID := r.ChildText("MeetingResponse:RequestId")
	if long := r.ChildText("Search:LongId"); long != "" && reqID == "" {
		reqID, collID = long, "" // a search result's long id takes the place of both ([MS-ASCMD] 2.2.3.100.4)
	}
	if collID == "" {
		if c, _, ok := parseItemID(reqID); ok {
			collID = c
		}
	}
	a := meetingAnswer{ps: ps, opt: ext.PutOptions{Schedule: isV16(req.Version) && r.Child("MeetingResponse:SendResponse") != nil}}
	if v := r.ChildText("MeetingResponse:InstanceId"); v != "" {
		var ok bool
		if a.instance, ok = parseEASTime(v); !ok {
			return mrInvalid, ""
		}
	}
	coll, ok := resolveColl(mh, hs, collID)
	if !ok {
		result = ansNoFolder
		return mrInvalid, ""
	}
	// the invitation: from the mail, or the calendar item itself
	switch {
	case coll.mail:
		_, u, ok := parseItemID(reqID)
		if !ok {
			result = ansNoMail
			return mrInvalid, ""
		}
		_, m, found := findItem(mh, hs, collID, u)
		if !found {
			result = ansNoMail
			return mrInvalid, ""
		}
		mm, err := openMail(mh, m)
		if err != nil {
			result = ansNoMail
			return mrMailbox, ""
		}
		msg, err := imip.Read(mm.ra, m.Size)
		mm.close()
		if err != nil || msg.Method != imip.MethodRequest {
			result = ansNoInvite
			return mrInvalid, ""
		}
		a.object = msg.Calendar
		if mc := master(a.object); mc != nil && mc.Prop("UID") != nil {
			a.uid = mc.Prop("UID").Value
		}
	case h.pimKind(coll.key) == pimCalendar:
		via = viaCalendar
		id, ok := pimID(reqID, coll.id)
		if !ok {
			result = ansNoEvent
			return mrInvalid, ""
		}
		snap, err := h.cals.Snapshot(calAccount(acc))
		if err != nil {
			result = ansStore + err.Error()
			return mrServerError, ""
		}
		if e := snap.Event(id); e != nil {
			a.uid = e.UID
		}
	}
	if a.uid == "" {
		result = ansNoEvent
		return mrInvalid, ""
	}
	var e ext.EventEntry
	var snap *ext.CalendarSnapshot
	e, snap, status, result = h.keepAnswer(acc, a)
	if status != mrOK || ps == "DECLINED" || e.ID == "" {
		return status, ""
	}
	return mrOK, calendarItemID(hs, snap, e.Calendar, e.ID)
}

// meetingAnswer is the account's answer to a meeting.
type meetingAnswer struct {
	uid      string
	object   *ical.Component // the invitation, or the reply the device sent by mail; nil for an answer on the calendar item
	ps       string          // the PARTSTAT
	instance time.Time       // of a series, zero for all of it
	reply    bool            // object is a reply that was sent already
	opt      ext.PutOptions
}

// keepAnswer puts an answer in the calendar: in the event that is there, else as a new one made from the invitation.
// It returns the event, the MeetingResponse status and what was done, for the log.
//
// The account does not have to be named as an attendee by an invitation that reached its mail (#2486): one sent to an
// address that forwards here, or to a list, names that address. Accepted, the account joins as an attendee of its own,
// as on Exchange; refusing it left the meeting on the phone only.
func (h *Handler) keepAnswer(acc Account, a meetingAnswer) (ext.EventEntry, *ext.CalendarSnapshot, string, string) {
	none := ext.EventEntry{}
	cacc := calAccount(acc)
	snap, err := h.cals.Snapshot(cacc)
	if err != nil {
		return none, nil, mrServerError, ansStore + err.Error()
	}
	var entry *ext.EventEntry
	for i := range snap.Events {
		if snap.Events[i].UID == a.uid {
			entry = &snap.Events[i]
			break
		}
	}
	answer := func(cal *ical.Component) string {
		instance := a.instance
		if !isSeries(cal) {
			instance = time.Time{} // iOS may name the one instance a single meeting has
		}
		switch m := master(cal); {
		case setPartstat(cal, acc, a.ps, instance):
			return ""
		case a.object == nil || m == nil:
			return ansNotNamed
		case acc.owns(organizerOf(m)):
			return ansOwn
		}
		joinMeeting(cal, acc)
		if !setPartstat(cal, acc, a.ps, instance) {
			return ansNotNamed
		}
		return ""
	}
	if entry == nil {
		// not in the calendar (no calendar took it, it names another address, or it came before the account had a
		// calendar): it is made from the invitation, unless it is declined
		switch {
		case a.object == nil:
			return none, snap, mrInvalid, ansNoEvent
		case a.ps == "DECLINED":
			return none, snap, mrOK, ansNothing
		}
		cp := copyOfInvite(a.object)
		if no := answer(cp); no != "" {
			return none, snap, mrInvalid, no
		}
		data, err := cp.Encode()
		if err != nil {
			return none, snap, mrInvalid, ansNoInvite
		}
		calID := defaultEventCalendar(snap)
		if calID == "" {
			return none, snap, mrMailbox, ansNoRoom
		}
		e, err := h.cals.CreateEvent(cacc, calID, data, a.opt)
		if err != nil {
			return none, snap, mrMailbox, ansStore + err.Error()
		}
		return e, snap, mrOK, ansCreated
	}
	raw, err := h.cals.ReadEvent(cacc, entry)
	if err != nil {
		return none, snap, mrServerError, ansStore + err.Error()
	}
	cal, err := ical.Parse(raw)
	if err != nil {
		return none, snap, mrServerError, ansUnusable
	}
	if a.object != nil && a.instance.IsZero() && isSeries(cal) {
		// an invitation or a reply about one instance of a series answers that one, not the series
		if rid := master(a.object).Prop("RECURRENCE-ID"); rid != nil {
			if dt, err := rid.DateTime(); err == nil {
				a.instance = instantOf(dt, ical.NewZones(a.object, nil))
			}
		}
	}
	if a.reply {
		m := master(cal)
		if m == nil || organizerOf(m) != organizerOf(master(a.object)) {
			return none, snap, mrInvalid, ansOther
		}
		if a.instance.IsZero() && partstatOf(cal, acc) == a.ps {
			return *entry, snap, mrOK, ansNothing // by MeetingResponse, before the mail
		}
	}
	if a.ps == "DECLINED" && (a.instance.IsZero() || !isSeries(cal)) {
		if err := h.cals.DestroyEvent(cacc, entry.ID, a.opt); err != nil && !errors.Is(err, ext.ErrNotFound) {
			return none, snap, mrServerError, ansStore + err.Error()
		}
		return none, snap, mrOK, ansRemoved
	}
	if no := answer(cal); no != "" {
		return none, snap, mrInvalid, no
	}
	data, err := cal.Encode()
	if err != nil {
		return none, snap, mrServerError, ansUnusable
	}
	a.opt.IfMatch = entry.ETag
	e, err := h.cals.UpdateEvent(cacc, entry.ID, data, "", a.opt)
	if err != nil {
		return none, snap, mrMailbox, ansStore + err.Error()
	}
	return e, snap, mrOK, ansUpdated
}

// answeredByMail puts the answer of a reply the device sent by mail in the account's calendar: a device that answers
// with a mail only, without MeetingResponse, would else have the meeting for itself. The organizer has the mail, so
// nothing more is sent.
func (h *Handler) answeredByMail(acc Account, msg []byte) {
	if h.cals == nil {
		return
	}
	m, err := imip.Read(bytes.NewReader(msg), int64(len(msg)))
	if err != nil || m.Method != imip.MethodReply || !acc.owns(m.From) {
		return
	}
	mc := master(m.Calendar)
	if mc == nil || mc.Prop("UID") == nil || mc.Prop("DTSTART") == nil {
		return
	}
	at := mc.Prop("ATTENDEE")
	org := organizerOf(mc)
	if at == nil || org == "" || acc.owns(org) {
		return
	}
	ps, _ := at.Param("PARTSTAT")
	if ps = strings.ToUpper(ps); ps != "ACCEPTED" && ps != "TENTATIVE" && ps != "DECLINED" {
		return
	}
	_, _, status, result := h.keepAnswer(acc, meetingAnswer{uid: mc.Prop("UID").Value, object: m.Calendar, ps: ps, reply: true})
	h.logAnswer(acc, viaMailReply, ps, status, result)
}

// organizerOf is the address of an event's ORGANIZER, "" for none.
func organizerOf(m *ical.Component) string {
	if m != nil {
		if o := m.Prop("ORGANIZER"); o != nil {
			return calAddr(o.Value)
		}
	}
	return ""
}

// isSeries tells whether the event has more than one instance.
func isSeries(cal *ical.Component) bool {
	m := master(cal)
	return m != nil && (m.Prop("RRULE") != nil || m.Prop("RDATE") != nil)
}

// partstatOf is the account's PARTSTAT in the event's master, "" when it is not an attendee.
func partstatOf(cal *ical.Component, acc Account) string {
	if m := master(cal); m != nil {
		for _, p := range m.PropsNamed("ATTENDEE") {
			if acc.owns(calAddr(p.Value)) {
				if ps, _ := p.Param("PARTSTAT"); ps != "" {
					return strings.ToUpper(ps)
				}
				return "NEEDS-ACTION"
			}
		}
	}
	return ""
}

// joinMeeting adds the account to the attendees of every VEVENT, waiting for its answer.
func joinMeeting(cal *ical.Component, acc Account) {
	for _, c := range cal.ChildrenNamed("VEVENT") {
		c.Props = append(c.Props, ical.Property{Name: "ATTENDEE", Value: "mailto:" + strings.ToLower(acc.Address), Params: []ical.Param{
			{Name: "ROLE", Values: []string{"REQ-PARTICIPANT"}}, {Name: "PARTSTAT", Values: []string{"NEEDS-ACTION"}}}})
	}
}

// --- a meeting the device adds or changes in the calendar itself ---

var statusPartstat = map[int]string{2: "TENTATIVE", 3: "ACCEPTED", 4: "DECLINED"} // AttendeeStatus and ResponseType

// ownAnswer is the account's answer in an event a device sent, "" for none: its AttendeeStatus, else ResponseType.
func ownAnswer(dev calItem, acc Account) string {
	for _, at := range dev.Attendees {
		if ps := statusPartstat[at.Status]; ps != "" && acc.owns(at.Email) {
			return ps
		}
	}
	return statusPartstat[dev.ResponseType]
}

// received tells whether an event a device sent is somebody else's meeting.
func received(dev calItem, acc Account) bool {
	if dev.OrgEmail != "" {
		return !acc.owns(dev.OrgEmail)
	}
	return dev.MeetingStatus&2 != 0 // [MS-ASCAL] 2.2.2.30: 3, 7, 11 and 15 are received
}

// addOwnAnswer gives an event of another organizer that still waits for the account's answer the one the device sent.
// One that has an answer keeps it: that is changed by MeetingResponse, and a device's older copy must not undo it.
// It reports whether the event changed.
func addOwnAnswer(cal *ical.Component, dev calItem, acc Account) bool {
	ps := ownAnswer(dev, acc)
	org := organizerOf(master(cal))
	if ps == "" || org == "" || acc.owns(org) {
		return false
	}
	switch partstatOf(cal, acc) {
	case "":
		joinMeeting(cal, acc)
	case "NEEDS-ACTION":
	default:
		return false
	}
	return setPartstat(cal, acc, ps, time.Time{})
}

// answerInEvent is addOwnAnswer for the stored event id; it returns the event's ETag, "" when nothing was changed.
func (h *Handler) answerInEvent(acc Account, id string, dev calItem) string {
	cacc := calAccount(acc)
	snap, err := h.cals.Snapshot(cacc)
	if err != nil {
		return ""
	}
	entry := snap.Event(id)
	if entry == nil {
		return ""
	}
	raw, err := h.cals.ReadEvent(cacc, entry)
	if err != nil {
		return ""
	}
	cal, err := ical.Parse(raw)
	if err != nil || !addOwnAnswer(cal, dev, acc) {
		return ""
	}
	data, err := cal.Encode()
	if err != nil {
		return ""
	}
	e, err := h.cals.UpdateEvent(cacc, id, data, "", ext.PutOptions{IfMatch: entry.ETag})
	if err != nil {
		h.logAnswer(acc, viaCalendar, ownAnswer(dev, acc), mrMailbox, ansStore+err.Error())
		return ""
	}
	h.logAnswer(acc, viaCalendar, ownAnswer(dev, acc), mrOK, ansUpdated)
	return e.ETag
}

// moveHere moves the stored event id to the calendar store, for a device that adds it there, and returns its new ETag
// (#2486). A phone moves an event with an Add in the one calendar and a Delete in the other, in either order. A UID is
// in an account once, so the Add was refused, the Delete was done, and the event was gone. Moved, it keeps its id and
// everything the device cannot say; the Delete that follows finds nothing in the old calendar. An event of the
// account's own takes what the device changed with the move; of somebody else's meeting only the answer counts.
func (h *Handler) moveHere(acc Account, store, id string, dev calItem, sched bool, supported map[string]bool) (string, error) {
	me := strings.ToLower(acc.Address)
	return h.moveEvent(acc, store, id, "add", func(cal *ical.Component) bool {
		if organizerOf(master(cal)) != "" && !acc.owns(organizerOf(master(cal))) {
			addOwnAnswer(cal, dev, acc)
			return false
		}
		return mergeEvent(cal, dev, me, supported) && sched
	})
}

// moveEvent moves the stored event id to the calendar store, changed by edit when that is not nil; edit tells whether
// the attendees are to hear of its change. via is how the device asked, for the log.
func (h *Handler) moveEvent(acc Account, store, id, via string, edit func(*ical.Component) bool) (string, error) {
	cacc := calAccount(acc)
	snap, err := h.cals.Snapshot(cacc)
	if err != nil {
		return "", err
	}
	entry := snap.Event(id)
	if entry == nil {
		return "", ext.ErrNotFound
	}
	data, err := h.cals.ReadEvent(cacc, entry)
	if err != nil {
		return "", err
	}
	opt := ext.PutOptions{IfMatch: entry.ETag}
	if edit != nil {
		cal, err := ical.Parse(data)
		if err != nil {
			return "", err
		}
		if master(cal) == nil {
			return "", ext.ErrInvalidObject
		}
		opt.Schedule = edit(cal)
		if data, err = cal.Encode(); err != nil {
			return "", err
		}
	}
	e, err := h.cals.UpdateEvent(cacc, id, data, store, opt)
	if err != nil {
		return "", err
	}
	h.log.Info("activesync event moved to another calendar", "tenant", acc.Tenant, "mailbox", acc.Mailbox.ID, "via", via)
	return e.ETag, nil
}

// calendarItemID is an event's ServerId in the device's calendar folder, "" when the device does not know the folder.
func calendarItemID(hs *hierarchy, snap *ext.CalendarSnapshot, calID, eventID string) string {
	if hs == nil {
		return ""
	}
	key := "v:cal:" + calID
	if calID == defaultEventCalendar(snap) {
		key = "v:calendar"
	}
	if id, ok := hs.IDs[key]; ok {
		return id + ":" + eventID
	}
	return ""
}

// copyOfInvite is the calendar copy of an iTIP REQUEST: the object without METHOD.
func copyOfInvite(invite *ical.Component) *ical.Component {
	cp := cloneComp(invite)
	removeProps(cp, "METHOD")
	return cp
}

// setPartstat sets the account's PARTSTAT: in every VEVENT, or for one instance when instance is not zero (in its
// override, made from the master when there is none). The account is the attendee with its address or one of its
// aliases (#891): an invitation sent to an alias is answered too. It reports false when the account is not an attendee.
func setPartstat(cal *ical.Component, acc Account, ps string, instance time.Time) bool {
	set := func(c *ical.Component) bool {
		found := false
		for i := range c.Props {
			p := &c.Props[i]
			if p.Name == "ATTENDEE" && acc.owns(calAddr(p.Value)) {
				p.Params = append(withoutICalParam(p.Params, "PARTSTAT"), ical.Param{Name: "PARTSTAT", Values: []string{ps}})
				found = true
			}
		}
		return found
	}
	m := master(cal)
	if m == nil {
		return false
	}
	if instance.IsZero() {
		found := false
		for _, c := range cal.ChildrenNamed("VEVENT") {
			found = set(c) || found
		}
		return found
	}
	z := ical.NewZones(cal, nil)
	for _, o := range overrides(cal, m) {
		if rid, err := o.Prop("RECURRENCE-ID").DateTime(); err == nil && instantOf(rid, z).Equal(instance) {
			return set(o)
		}
	}
	e := &eventEditor{cal: cal, m: m, z: z}
	o := &ical.Component{Name: "VEVENT"}
	for _, p := range m.Props {
		switch p.Name {
		case "RRULE", "RDATE", "EXDATE", "RECURRENCE-ID", "DTSTART", "DTEND", "DURATION":
		default:
			o.Props = append(o.Props, p)
		}
	}
	sp := compSpan(m, z)
	o.Props = append(o.Props, e.ridProp("RECURRENCE-ID", instance), e.ridProp("DTSTART", instance), e.ridProp("DTEND", instance.Add(sp.end.Sub(sp.start))))
	if !set(o) {
		return false
	}
	cal.Children = append(cal.Children, o)
	return true
}

// --- the meeting mail in the Inbox ---

// meetingOf is the iTIP object of a message with a text/calendar part, or nil.
func (mm *mailMsg) meetingOf() *imip.Message {
	if mm.msg == nil {
		return nil
	}
	has := false
	for _, pt := range mm.msg.Parts {
		if pt.Kind == mimeparse.KindLeaf && pt.ContentType.Type == "text" && pt.ContentType.Subtype == "calendar" {
			has = true
			break
		}
	}
	if !has {
		return nil
	}
	m, err := imip.Read(mm.ra, mm.m.Size)
	if err != nil {
		return nil
	}
	return m
}

// meetingClass is the message class of an iTIP message ([MS-ASEMAIL] 2.2.2.50), "" for another.
func meetingClass(m *imip.Message) string {
	switch m.Method {
	case imip.MethodRequest:
		return "IPM.Schedule.Meeting.Request"
	case imip.MethodCancel:
		return "IPM.Schedule.Meeting.Canceled"
	case imip.MethodReply:
		if mc := master(m.Calendar); mc != nil {
			if a := mc.Prop("ATTENDEE"); a != nil {
				ps, _ := a.Param("PARTSTAT")
				switch strings.ToUpper(ps) {
				case "ACCEPTED":
					return "IPM.Schedule.Meeting.Resp.Pos"
				case "TENTATIVE":
					return "IPM.Schedule.Meeting.Resp.Tent"
				case "DECLINED":
					return "IPM.Schedule.Meeting.Resp.Neg"
				}
			}
		}
	}
	return ""
}

// meetingRequestNode is Email:MeetingRequest for a request or a cancellation ([MS-ASEMAIL] 2.2.2.48).
func meetingRequestNode(m *imip.Message, version string) *Node {
	if m.Method != imip.MethodRequest && m.Method != imip.MethodCancel {
		return nil
	}
	it := eventItem(m.Calendar, "")
	if it.Start.IsZero() {
		return nil
	}
	n := E("Email:MeetingRequest")
	add := func(name, v string) { n.Children = append(n.Children, T(name, v)) }
	add("Email:AllDayEvent", map[bool]string{true: "1", false: "0"}[it.AllDay])
	add("Email:StartTime", easTime(it.Start))
	add("Email:DTStamp", easTime(orNow(it.DtStamp)))
	add("Email:EndTime", easTime(it.End))
	inst := "0"
	if it.Recur != nil {
		inst = "1"
	}
	mc := master(m.Calendar)
	if mc != nil && mc.Prop("RECURRENCE-ID") != nil {
		inst = "3"
	}
	add("Email:InstanceType", inst)
	if it.Location != "" {
		if isV16(version) {
			n.Children = append(n.Children, E("AirSyncBase:Location", T("AirSyncBase:DisplayName", it.Location)))
		} else {
			add("Email:Location", it.Location)
		}
	}
	org := it.OrgEmail
	if it.OrgName != "" {
		org = `"` + strings.ReplaceAll(it.OrgName, `"`, "") + `" <` + it.OrgEmail + ">"
	}
	add("Email:Organizer", org)
	if inst == "3" {
		if rid, err := mc.Prop("RECURRENCE-ID").DateTime(); err == nil {
			add("Email:RecurrenceId", easTime(instantOf(rid, ical.NewZones(m.Calendar, nil))))
		}
	}
	if it.Reminder >= 0 {
		add("Email:Reminder", strconv.Itoa(it.Reminder*60))
	}
	add("Email:ResponseRequested", "1")
	if r := it.Recur; r != nil {
		rn := E("Email:Recurrence", T("Email:Recurrence_Type", strconv.Itoa(r.Type)), T("Email:Recurrence_Interval", strconv.Itoa(max(r.Interval, 1))))
		addR := func(name string, v int) {
			if v > 0 {
				rn.Children = append(rn.Children, T(name, strconv.Itoa(v)))
			}
		}
		if !r.Until.IsZero() {
			rn.Children = append(rn.Children, T("Email:Recurrence_Until", calTime(r.Until)))
		}
		addR("Email:Recurrence_Occurrences", r.Occurrences)
		addR("Email:Recurrence_DayOfWeek", r.DayOfWeek)
		addR("Email:Recurrence_DayOfMonth", r.DayOfMonth)
		addR("Email:Recurrence_WeekOfMonth", r.WeekOfMonth)
		addR("Email:Recurrence_MonthOfYear", r.MonthOfYear)
		n.Children = append(n.Children, E("Email:Recurrences", rn))
	}
	add("Email:Sensitivity", strconv.Itoa(it.Sensitivity))
	add("Email:BusyStatus", strconv.Itoa(it.Busy))
	tz := it.TZ
	if it.AllDay {
		tz = utcBlob
	}
	add("Email:TimeZone", tz.encode())
	// the id a phone finds the event in its calendar by ([MS-ASEMAIL] 3.1.4.7): the event's own UID from 16.0, which has
	// no GlobalObjId, and the UID inside a GlobalObjId before (#2563)
	switch {
	case !isV16(version):
		add("Email:GlobalObjId", globalObjID(it.UID))
	case it.UID != "" && len(it.UID) <= maxEventUID:
		add("Calendar:UID", it.UID)
	}
	if version != "14.0" {
		mt := "1" // a first request
		if m.Method == imip.MethodCancel {
			mt = "0"
		}
		n.Children = append(n.Children, T("Email2:MeetingMessageType", mt))
	}
	return n
}

// globalObjID is the Outlook global object id of an event's UID ([MS-OXOCAL] 2.2.1.27), base64 encoded: a UID that is
// such an id already (hex, as Outlook writes it) as it is, any other wrapped in the "vCal-Uid" form.
func globalObjID(uid string) string {
	const class = "040000008200E00074C5B7101A82E008"
	if strings.HasPrefix(strings.ToUpper(uid), class) {
		if b, err := hex.DecodeString(uid); err == nil {
			return base64.StdEncoding.EncodeToString(b)
		}
	}
	head, _ := hex.DecodeString(class)
	data := append([]byte("vCal-Uid\x01\x00\x00\x00"), uid...)
	data = append(data, 0)
	b := make([]byte, 0, len(head)+24+len(data))
	b = append(b, head...)
	b = append(b, make([]byte, 20)...) // instance date, creation time, reserved
	b = binary.LittleEndian.AppendUint32(b, uint32(len(data)))
	b = append(b, data...)
	return base64.StdEncoding.EncodeToString(b)
}
