package caldav

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// resourceProblem is a calendar object a PUT may not store, with the precondition of RFC 4791 section 5.3.2.1
// it fails.
type resourceProblem struct {
	cond   string
	reason string
}

func (p *resourceProblem) Error() string { return "caldav: " + p.cond + ": " + p.reason }

// checkResource applies the rules of RFC 4791 section 4.1 to a parsed and validated object: no METHOD, one type
// of component besides VTIMEZONE (X- components are kept and not counted), that type one the calendar supports,
// one UID throughout, at most one component without RECURRENCE-ID and no RECURRENCE-ID twice. It returns the
// type and the UID.
func checkResource(cal *ical.Component, supported []string) (comp, uid string, err error) {
	if cal.Prop("METHOD") != nil {
		return "", "", &resourceProblem{"valid-calendar-object-resource", "a stored object has no METHOD"}
	}
	masters := 0
	recurrences := map[string]bool{}
	for _, c := range cal.Children {
		if c.Name == "VTIMEZONE" || strings.HasPrefix(c.Name, "X-") {
			continue
		}
		if comp == "" {
			comp = c.Name
		} else if c.Name != comp {
			return "", "", &resourceProblem{"valid-calendar-object-resource", "the object mixes types of component"}
		}
		p := c.Prop("UID")
		if p == nil || p.Value == "" {
			return "", "", &resourceProblem{"valid-calendar-object-resource", "a component has no UID"}
		}
		if uid == "" {
			uid = p.Value
		} else if p.Value != uid {
			return "", "", &resourceProblem{"valid-calendar-object-resource", "the components have different UIDs"}
		}
		if rid := c.Prop("RECURRENCE-ID"); rid != nil {
			dt, err := rid.DateTime()
			if err != nil {
				return "", "", &resourceProblem{"valid-calendar-data", "a RECURRENCE-ID is not a date"}
			}
			key := dt.String() + "|" + dt.TZID
			if recurrences[key] {
				return "", "", &resourceProblem{"valid-calendar-object-resource", "a RECURRENCE-ID is given twice"}
			}
			recurrences[key] = true
		} else {
			masters++
		}
	}
	switch {
	case comp == "":
		return "", "", &resourceProblem{"valid-calendar-object-resource", "the object has no event, to-do or journal"}
	case masters > 1:
		return "", "", &resourceProblem{"valid-calendar-object-resource", "the object has two components without RECURRENCE-ID"}
	case !containsString(supported, comp):
		return "", "", &resourceProblem{"supported-calendar-component", "the calendar does not take this type of component"}
	}
	return comp, uid, nil
}

// get answers GET and HEAD with the object as it was stored.
func (s *Server) get(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	unlock := s.st.lock(acc.Mailbox)
	cal, idx, ok := s.openCalendar(w, acc, t.cal)
	if !ok {
		unlock()
		return
	}
	o := idx.Objects[t.obj]
	if o == nil {
		unlock()
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	// The file is opened under the lock; a PUT that replaces it later removes the name, not the open file.
	var f *os.File
	var size int64
	p, err := s.st.blobPath(acc.Mailbox, cal.ID, o.Blob)
	if err == nil {
		f, size, err = s.st.openFile(p)
	}
	unlock()
	if err != nil {
		s.internalError(w, acc, "opening an object", err)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("ETag", `"`+o.ETag+`"`)
	h.Set("Last-Modified", time.Unix(o.Modified, 0).UTC().Format(http.TimeFormat))
	if o.ScheduleTag != "" {
		h.Set("Schedule-Tag", `"`+o.ScheduleTag+`"`)
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, o.ETag, true) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if im := r.Header.Get("If-Match"); im != "" && !etagMatches(im, o.ETag, true) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	h.Set("Content-Type", contentType(o.Comp))
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, io.LimitReader(f, size))
}

// etagMatches reads an If-Match or If-None-Match list: "*" matches any existing resource, and an entity tag
// matches by the strong comparison (a weak tag never matches, as ours are strong).
func etagMatches(header, etag string, exists bool) bool {
	if strings.TrimSpace(header) == "*" {
		return exists
	}
	if !exists {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		if strings.TrimSpace(part) == `"`+etag+`"` {
			return true
		}
	}
	return false
}

// put stores a calendar object resource after the checks of RFC 4791 section 5.3.2.1.
func (s *Server) put(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "text/calendar" || params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		davError(w, http.StatusForbidden, caldav("supported-calendar-data"), "")
		return
	}
	max := int64(s.cfg.MaxResourceSize)
	if r.ContentLength > max {
		davError(w, http.StatusForbidden, caldav("max-resource-size"), "")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			davError(w, http.StatusForbidden, caldav("max-resource-size"), "")
		} else {
			http.Error(w, "The request body could not be read.", http.StatusBadRequest)
		}
		return
	}
	obj, err := ical.Parse(data)
	if err == nil {
		err = ical.Validate(obj)
	}
	if err != nil {
		davError(w, http.StatusForbidden, caldav("valid-calendar-data"), "")
		return
	}

	info, err := scheduling(obj, acc)
	if err != nil {
		var rp *resourceProblem
		_ = errors.As(err, &rp)
		davError(w, http.StatusForbidden, caldav(rp.cond), "")
		return
	}
	if info.role != roleNone && attendeeCount(obj) > s.cfg.MaxAttendees {
		davError(w, http.StatusForbidden, caldav("max-attendees-per-instance"), "")
		return
	}

	res, msgs, rcpts, ok := s.putLocked(w, r, acc, t, data, obj, info)
	if !ok {
		return
	}
	if len(msgs) > 0 && s.deliverAll(acc, msgs, rcpts) {
		s.fixStatuses(acc, t, res, info, msgs)
	}
	h := w.Header()
	if res.asSent {
		// The object is stored as the client sent it; one the server changed has no ETag in the answer, so the
		// client reads it back (RFC 4791 section 5.3.4).
		h.Set("ETag", `"`+res.obj.ETag+`"`)
	}
	if res.obj.ScheduleTag != "" {
		h.Set("Schedule-Tag", `"`+res.obj.ScheduleTag+`"`)
	}
	if res.created {
		h.Set("Location", objectHref(acc, res.cal.Name, t.obj))
		w.WriteHeader(http.StatusCreated)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// putResult is what putLocked stored.
type putResult struct {
	cal     *Calendar
	obj     *Object
	created bool
	asSent  bool // the bytes stored are the client's
}

// putLocked checks and stores a PUT under the account's lock and plans its scheduling messages, routed but not
// yet delivered. ok is false when it has answered the request itself.
func (s *Server) putLocked(w http.ResponseWriter, r *http.Request, acc Account, t target, data []byte, obj *ical.Component, info schedInfo) (putResult, []*outgoing, []Account, bool) {
	fail := func() (putResult, []*outgoing, []Account, bool) { return putResult{}, nil, nil, false }
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		s.internalError(w, acc, "reading the calendars", err)
		return fail()
	}
	cal := cals.byName(t.cal)
	if cal == nil {
		http.Error(w, "The calendar does not exist.", http.StatusConflict)
		return fail()
	}
	comp, uid, err := checkResource(obj, cal.Components)
	if err != nil {
		var rp *resourceProblem
		_ = errors.As(err, &rp)
		davError(w, http.StatusForbidden, caldav(rp.cond), "")
		return fail()
	}
	idx, err := s.st.index(acc.Mailbox, cal.ID, s.cfg.MaxObjects)
	if err != nil {
		s.internalError(w, acc, "reading a calendar's index", err)
		return fail()
	}
	old := idx.Objects[t.obj]
	if im := r.Header.Get("If-Match"); im != "" && (old == nil || !etagMatches(im, old.ETag, true)) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return fail()
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && old != nil && etagMatches(inm, old.ETag, true) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return fail()
	}
	if stm := r.Header.Get("If-Schedule-Tag-Match"); stm != "" && !scheduleTagMatches(stm, old) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return fail()
	}
	for name, o := range idx.Objects {
		if o.UID == uid && name != t.obj {
			davError(w, http.StatusForbidden, caldav("no-uid-conflict"), objectHref(acc, cal.Name, name))
			return fail()
		}
	}
	if info.role != roleNone {
		// A scheduling object's UID is unique in the whole account (RFC 6638 section 3.2.4.1).
		for _, c := range cals.Calendars {
			if c == cal {
				continue
			}
			other, err := s.st.index(acc.Mailbox, c.ID, s.cfg.MaxObjects)
			if err != nil {
				s.internalError(w, acc, "reading a calendar's index", err)
				return fail()
			}
			for name, o := range other.Objects {
				if o.UID == uid {
					davError(w, http.StatusForbidden, caldav("unique-scheduling-object-resource"), objectHref(acc, c.Name, name))
					return fail()
				}
			}
		}
	}
	if old == nil && len(idx.Objects) >= s.cfg.MaxObjects {
		http.Error(w, "The calendar has as many objects as it may.", http.StatusInsufficientStorage)
		return fail()
	}
	used, err := s.usage(acc.Mailbox, cals)
	if err != nil {
		s.internalError(w, acc, "reading the calendars' sizes", err)
		return fail()
	}
	if old != nil {
		used -= old.Size
	}

	// The scheduling messages of the change, against the copy stored before.
	var msgs []*outgoing
	var rcpts []Account
	stored := obj
	if info.role != roleNone && info.agentServer && scheduleOn(r) {
		var before *ical.Component
		if old != nil {
			if raw, err := s.st.readObject(acc.Mailbox, cal.ID, old, int64(Ceilings.MaxResourceSize)); err == nil {
				if b, err := ical.Parse(raw); err == nil {
					if bi, _ := scheduling(b, acc); bi.role == info.role && bi.organizer == info.organizer {
						before = b
					}
				}
			}
		}
		now := s.now()
		switch info.role {
		case roleOrganizer:
			msgs = organizerMessages(before, obj, info.organizer, now)
		case roleAttendee:
			if m := attendeeMessage(before, obj, info.self, info.organizer, false, now); m != nil {
				msgs = []*outgoing{m}
			}
		}
		rcpts = s.route(acc, msgs)
		if len(msgs) > 0 || hasForceSend(obj) {
			stored = cloneComp(obj)
			markSent(stored, info, msgs)
		}
	}
	if stored != obj {
		if data, err = stored.Encode(); err != nil {
			s.internalError(w, acc, "writing a scheduling object", err)
			return fail()
		}
	}
	if len(data) > s.cfg.MaxResourceSize {
		davError(w, http.StatusForbidden, caldav("max-resource-size"), "")
		return fail()
	}
	if used+int64(len(data)) > s.cfg.MaxAccountBytes {
		davError(w, http.StatusInsufficientStorage, dav("quota-not-exceeded"), "")
		return fail()
	}
	stag := ""
	if info.role != roleNone {
		stag = newBlobID()
	}
	o, err := s.storeObject(acc.Mailbox, cal.ID, idx, t.obj, stored, data, comp, uid, stag)
	if err != nil {
		s.internalError(w, acc, "writing an object", err)
		return fail()
	}
	if opts := optsOf(r); opts != nil {
		opts.stored = o
	}
	return putResult{cal: cal, obj: o, created: old == nil, asSent: stored == obj}, msgs, rcpts, true
}

// fixStatuses writes the statuses of the deliveries that failed into the stored copy, when it is still the one
// the PUT stored (its ETag unchanged); the Schedule-Tag stays.
func (s *Server) fixStatuses(acc Account, t target, res putResult, info schedInfo, msgs []*outgoing) {
	defer s.st.lock(acc.Mailbox)()
	idx, err := s.st.index(acc.Mailbox, res.cal.ID, s.cfg.MaxObjects)
	if err != nil {
		return
	}
	o := idx.Objects[t.obj]
	if o == nil || o.ETag != res.obj.ETag {
		return
	}
	raw, err := s.st.readObject(acc.Mailbox, res.cal.ID, o, int64(Ceilings.MaxResourceSize))
	if err != nil {
		return
	}
	cal, err := ical.Parse(raw)
	if err != nil {
		return
	}
	markSent(cal, info, msgs)
	data, err := cal.Encode()
	if err != nil || len(data) > s.cfg.MaxResourceSize {
		return
	}
	if _, err := s.storeObject(acc.Mailbox, res.cal.ID, idx, t.obj, cal, data, o.Comp, o.UID, o.ScheduleTag); err != nil {
		s.log.Warn("caldav: the scheduling statuses could not be written", "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
	}
}

// deleteObject removes an object: from the index first, then its file. Deleting a scheduling object sends its
// messages: an organizer's cancels for every attendee, an attendee's declines, unless "Schedule-Reply: F"
// (RFC 6638 section 8.1). A message in the scheduling inbox is only removed.
func (s *Server) deleteObject(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	msgs, ok := s.deleteLocked(w, r, acc, t)
	if !ok {
		return
	}
	if len(msgs) > 0 {
		s.deliverAll(acc, msgs, s.route(acc, msgs))
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteLocked(w http.ResponseWriter, r *http.Request, acc Account, t target) ([]*outgoing, bool) {
	defer s.st.lock(acc.Mailbox)()
	cal, idx, ok := s.openCalendar(w, acc, t.cal)
	if !ok {
		return nil, false
	}
	o := idx.Objects[t.obj]
	if o == nil {
		http.Error(w, "Not found.", http.StatusNotFound)
		return nil, false
	}
	if im := r.Header.Get("If-Match"); im != "" && !etagMatches(im, o.ETag, true) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return nil, false
	}
	if stm := r.Header.Get("If-Schedule-Tag-Match"); stm != "" && !scheduleTagMatches(stm, o) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return nil, false
	}
	var msgs []*outgoing
	if cal.special == "" && o.ScheduleTag != "" {
		if raw, err := s.st.readObject(acc.Mailbox, cal.ID, o, int64(Ceilings.MaxResourceSize)); err == nil {
			if obj, err := ical.Parse(raw); err == nil {
				info, _ := scheduling(obj, acc)
				now := s.now()
				switch {
				case !info.agentServer || !scheduleOn(r):
				case info.role == roleOrganizer:
					msgs = organizerMessages(obj, nil, info.organizer, now)
				case info.role == roleAttendee && !strings.EqualFold(strings.TrimSpace(r.Header.Get("Schedule-Reply")), "F"):
					if m := attendeeMessage(obj, nil, info.self, info.organizer, true, now); m != nil {
						msgs = []*outgoing{m}
					}
				}
			}
		}
	}
	if err := s.removeObject(acc.Mailbox, cal, idx, t.obj); err != nil {
		s.internalError(w, acc, "writing a calendar's index", err)
		return nil, false
	}
	return msgs, true
}
