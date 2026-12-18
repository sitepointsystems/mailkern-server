package caldav

import (
	"errors"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Free and busy time (M7.5): the free-busy request a client POSTs to its scheduling outbox (RFC 6638 section 5),
// answered for each recipient on this server of the sender's tenant, and the CALDAV:free-busy-query REPORT on one
// calendar (RFC 4791 section 7.10). Either answer has only periods of time, BUSY or BUSY-TENTATIVE, never what an
// event is: no summary, place, attendees or anything else of it.
//
// An event counts unless its calendar is transparent (CALDAV:schedule-calendar-transp, for the outbox request
// only), it is TRANSP:TRANSPARENT or STATUS:CANCELLED, or the calendar user declined it. It is BUSY-TENTATIVE when
// it is STATUS:TENTATIVE or the user has not answered it or answered tentatively. Recurrences are expanded (M7.4);
// one beyond the work limit is busy for the whole range asked.

const (
	// maxFreeBusyRange is the longest time range a free-busy request or query may ask about.
	maxFreeBusyRange = 400 * day
	// maxFreeBusyInstances is the most instances one answer looks at, for one calendar user.
	maxFreeBusyInstances = 50_000
	// maxFreeBusyPeriods is the most periods one answer gives, for one calendar user, after merging.
	maxFreeBusyPeriods = 10_000
)

var errFreeBusyLimit = errors.New("caldav: the free-busy answer needs more work than allowed")

type busyPeriod struct {
	from, to  int64
	tentative bool
}

// busyKind is whether an instance's component makes its calendar user (me) busy, and whether tentatively.
func busyKind(c *ical.Component, me string) (busy, tentative bool) {
	if t := c.Prop("TRANSP"); t != nil && strings.EqualFold(t.Value, "TRANSPARENT") {
		return false, false
	}
	status := ""
	if p := c.Prop("STATUS"); p != nil {
		status = strings.ToUpper(p.Value)
	}
	if status == "CANCELLED" {
		return false, false
	}
	tentative = status == "TENTATIVE"
	if a := attendeeProp(c, me); a != nil {
		switch partstat(a) {
		case "DECLINED":
			return false, false
		case "NEEDS-ACTION", "TENTATIVE":
			tentative = true
		}
	}
	return true, tentative
}

// busyTime is the busy time of the given calendars in [from, to), merged. The caller holds the account's lock.
func (s *Server) busyTime(mb store.Mailbox, me string, cals []*Calendar, from, to int64) ([]busyPeriod, error) {
	budget := maxFreeBusyInstances
	var out []busyPeriod
	for _, cal := range cals {
		idx, err := s.st.index(mb, cal.ID, s.cfg.MaxObjects)
		if err != nil {
			return nil, err
		}
		floating := timezoneLocation(cal.Timezone)
		for _, name := range idx.sortedNames() {
			o := idx.Objects[name]
			if o.Comp != "VEVENT" || !o.Span.overlaps(from, to) {
				continue
			}
			raw, err := s.st.readObject(mb, cal.ID, o, int64(Ceilings.MaxResourceSize))
			if err != nil {
				return nil, err
			}
			obj, err := ical.Parse(raw)
			if err != nil {
				continue // stored objects were parsed when they were put
			}
			z := ical.NewZones(obj, floating)
			err = ical.Expand(obj, "VEVENT", ical.ExpandOptions{Zones: z, From: from, To: to}, func(in ical.Instance) bool {
				budget--
				if budget < 0 {
					return false
				}
				busy, tentative := busyKind(in.Comp, me)
				if !busy || !in.HasStart || in.To <= in.From || in.To <= from || in.From >= to {
					return true
				}
				out = append(out, busyPeriod{from: max(in.From, from), to: min(in.To, to), tentative: tentative})
				return true
			})
			if budget < 0 {
				return nil, errFreeBusyLimit
			}
			if errors.Is(err, ical.ErrRecurrenceLimit) {
				out = append(out, busyPeriod{from: from, to: to})
			}
		}
	}
	out = mergeBusy(out)
	if len(out) > maxFreeBusyPeriods {
		return nil, errFreeBusyLimit
	}
	return out, nil
}

// mergeBusy joins the periods of each kind that overlap or touch, in order of their start.
func mergeBusy(in []busyPeriod) []busyPeriod {
	slices.SortFunc(in, func(a, b busyPeriod) int {
		switch {
		case a.tentative != b.tentative:
			if a.tentative {
				return 1
			}
			return -1
		case a.from != b.from:
			if a.from < b.from {
				return -1
			}
			return 1
		}
		return 0
	})
	var out []busyPeriod
	for _, p := range in {
		if n := len(out); n > 0 && out[n-1].tentative == p.tentative && p.from <= out[n-1].to {
			out[n-1].to = max(out[n-1].to, p.to)
			continue
		}
		out = append(out, p)
	}
	return out
}

// freeBusyComp is a VFREEBUSY of the periods: DTSTART, DTEND and one FREEBUSY a period, with the extra properties.
func freeBusyComp(from, to int64, periods []busyPeriod, now time.Time, extra ...ical.Property) *ical.Component {
	c := &ical.Component{Name: "VFREEBUSY"}
	c.Props = append(c.Props, extra...)
	c.Props = append(c.Props,
		ical.Property{Name: "DTSTAMP", Value: ical.FromUnix(now.Unix()).String()},
		ical.Property{Name: "DTSTART", Value: ical.FromUnix(from).String()},
		ical.Property{Name: "DTEND", Value: ical.FromUnix(to).String()},
	)
	for _, p := range periods {
		fb := "BUSY"
		if p.tentative {
			fb = "BUSY-TENTATIVE"
		}
		c.Props = append(c.Props, ical.Property{Name: "FREEBUSY", Params: []ical.Param{{Name: "FBTYPE", Values: []string{fb}}}, Value: ical.FromUnix(p.from).String() + "/" + ical.FromUnix(p.to).String()})
	}
	return c
}

func vcalendar(method string, comps ...*ical.Component) *ical.Component {
	c := &ical.Component{Name: "VCALENDAR", Props: []ical.Property{{Name: "VERSION", Value: "2.0"}, {Name: "PRODID", Value: "-//Mailkern//CalDAV//EN"}}}
	if method != "" {
		c.Props = append(c.Props, ical.Property{Name: "METHOD", Value: method})
	}
	c.Children = comps
	return c
}

// freeBusyReport answers CALDAV:free-busy-query on one calendar: a VFREEBUSY of its busy time in the time range,
// which must have a start and an end.
func (s *Server) freeBusyReport(w http.ResponseWriter, acc Account, t target, body *node) {
	trn := body.child(nsCalDAV, "time-range")
	if trn == nil {
		http.Error(w, "A free-busy-query needs a time-range.", http.StatusBadRequest)
		return
	}
	_, hasStart := trn.attr("start")
	_, hasEnd := trn.attr("end")
	tr, err := parseTimeRange(trn)
	if err != nil || !hasStart || !hasEnd {
		http.Error(w, "A free-busy-query needs a time-range with a start and an end, UTC date-times.", http.StatusBadRequest)
		return
	}
	if tr.end-tr.start > maxFreeBusyRange {
		http.Error(w, "The time range is longer than the server answers.", http.StatusForbidden)
		return
	}
	defer s.st.lock(acc.Mailbox)()
	cal, _, ok := s.openCalendar(w, acc, t.cal)
	if !ok {
		return
	}
	periods, err := s.busyTime(acc.Mailbox, selfAddress(acc), []*Calendar{cal}, tr.start, tr.end)
	if errors.Is(err, errFreeBusyLimit) {
		http.Error(w, "The calendar has more busy time in the range than the server answers.", http.StatusInsufficientStorage)
		return
	}
	if err != nil {
		s.internalError(w, acc, "reading a calendar's busy time", err)
		return
	}
	fb := freeBusyComp(tr.start, tr.end, periods, s.now(), ical.Property{Name: "UID", Value: newBlobID()})
	data, err := vcalendar("", fb).Encode()
	if err != nil {
		s.internalError(w, acc, "writing a free-busy answer", err)
		return
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// outboxPost answers a free-busy request POSTed to the scheduling outbox (RFC 6638 section 5): an iCalendar
// object with METHOD:REQUEST and one VFREEBUSY whose ORGANIZER is the account, a UTC DTSTART and DTEND at most
// maxFreeBusyRange apart, and 1 to MaxAttendees ATTENDEEs. The answer is a CALDAV:schedule-response with each
// recipient's request status and, for one of this server and the sender's tenant, its busy time as a VFREEBUSY
// with METHOD:REPLY.
func (s *Server) outboxPost(w http.ResponseWriter, r *http.Request, acc Account) {
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "text/calendar" || params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		davError(w, http.StatusForbidden, caldav("supported-calendar-data"), "")
		return
	}
	data, ok := readBody(w, r, int64(s.cfg.MaxResourceSize))
	if !ok {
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
	var fb *ical.Component
	valid := true
	for _, c := range obj.Children {
		switch {
		case c.Name == "VTIMEZONE":
		case c.Name == "VFREEBUSY" && fb == nil:
			fb = c
		default:
			valid = false
		}
	}
	method := obj.Prop("METHOD")
	if !valid || fb == nil || method == nil || !strings.EqualFold(method.Value, "REQUEST") {
		davError(w, http.StatusForbidden, caldav("valid-scheduling-message"), "")
		return
	}
	org := fb.Prop("ORGANIZER")
	if org == nil {
		davError(w, http.StatusForbidden, caldav("valid-scheduling-message"), "")
		return
	}
	if a, ok := calAddress(org.Value); !ok || a != selfAddress(acc) {
		davError(w, http.StatusForbidden, caldav("valid-organizer"), "")
		return
	}
	from, okFrom := utcProp1(fb, "DTSTART")
	to, okTo := utcProp1(fb, "DTEND")
	attendees := fb.PropsNamed("ATTENDEE")
	if !okFrom || !okTo || to <= from || to-from > maxFreeBusyRange || len(attendees) == 0 || len(attendees) > s.cfg.MaxAttendees {
		davError(w, http.StatusForbidden, caldav("valid-scheduling-message"), "")
		return
	}
	uid := ""
	if p := fb.Prop("UID"); p != nil {
		uid = p.Value
	}
	orgProp := ical.Property{Name: "ORGANIZER", Params: withoutParams(org, "SCHEDULE-STATUS", "SCHEDULE-AGENT", "SCHEDULE-FORCE-SEND"), Value: org.Value}

	x := newXMLWriter()
	x.open(caldav("schedule-response"), true)
	done := map[string]bool{}
	for _, att := range attendees {
		addr, ok := calAddress(att.Value)
		if ok && done[addr] {
			continue
		}
		done[addr] = true
		x.open(caldav("response"), false)
		x.open(caldav("recipient"), false)
		x.text(dav("href"), att.Value)
		x.close(caldav("recipient"))
		status, cal := s.freeBusyFor(acc, addr, ok, from, to, func(periods []busyPeriod) *ical.Component {
			ap := ical.Property{Name: "ATTENDEE", Params: withoutParams(att, "SCHEDULE-STATUS", "SCHEDULE-AGENT", "SCHEDULE-FORCE-SEND"), Value: att.Value}
			return vcalendar("REPLY", freeBusyComp(from, to, periods, s.now(), ical.Property{Name: "UID", Value: uid}, orgProp, ap))
		})
		x.text(caldav("request-status"), status)
		if cal != nil {
			if out, err := cal.Encode(); err == nil {
				x.text(caldav("calendar-data"), string(out))
			}
		}
		x.close(caldav("response"))
	}
	x.close(caldav("schedule-response"))
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(x.b.Bytes())
}

// freeBusyFor is one recipient's request status and, when it is answered, its reply object.
func (s *Server) freeBusyFor(from Account, addr string, valid bool, start, end int64, reply func([]busyPeriod) *ical.Component) (string, *ical.Component) {
	if !valid {
		return "3.7;Invalid calendar user", nil
	}
	rcpt := from
	if addr != selfAddress(from) {
		if s.dir == nil {
			return "5.3;No scheduling support for user", nil
		}
		acc, where, err := s.dir.Lookup(addr)
		switch {
		case err != nil:
			s.log.Warn("caldav: a calendar user could not be looked up", "tenant", from.Mailbox.Tenant, "mailbox", from.Mailbox.ID, "err", err)
			return "5.1;Service unavailable", nil
		case where == NoSuchUser:
			return "3.7;Invalid calendar user", nil
		case where != Here || !acc.Mailbox.Valid() || acc.Mailbox.Tenant != from.Mailbox.Tenant:
			// Another server or another tenant: nothing of its time is told.
			return "5.3;No scheduling support for user", nil
		}
		rcpt = acc
	}
	unlock := s.st.lock(rcpt.Mailbox)
	var periods []busyPeriod
	cals, err := s.st.calendars(rcpt.Mailbox)
	if err == nil {
		var opaque []*Calendar
		for _, c := range cals.Calendars {
			if c.Transp != "transparent" {
				opaque = append(opaque, c)
			}
		}
		periods, err = s.busyTime(rcpt.Mailbox, addr, opaque, start, end)
	}
	unlock()
	if err != nil {
		if !errors.Is(err, errFreeBusyLimit) {
			s.log.Error("caldav: reading a calendar user's busy time", "tenant", rcpt.Mailbox.Tenant, "mailbox", rcpt.Mailbox.ID, "err", err)
		}
		return "5.1;Service unavailable", nil
	}
	return "2.0;Success", reply(periods)
}

// utcProp1 is the Unix second of the component's property name, a UTC date-time.
func utcProp1(c *ical.Component, name string) (int64, bool) {
	p := c.Prop(name)
	if p == nil {
		return 0, false
	}
	dt, err := p.DateTime()
	if err != nil || !dt.UTC || dt.DateOnly {
		return 0, false
	}
	return utcUnix(dt), true
}
