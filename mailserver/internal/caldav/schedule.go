package caldav

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Scheduling, RFC 6638 (M7.5, work item #460): the scheduling inbox and outbox of every account, and implicit
// scheduling, in which the server, not the client, sends the invitations, updates, cancellations and replies a
// stored change means.
//
//   - An organizer's PUT (ORGANIZER is the account's address) sends METHOD:REQUEST to each attendee that is new
//     or when the event changed in a way that matters (anything but alarms, time stamps, X- properties and the
//     attendees' answers), and METHOD:CANCEL to each attendee taken off. Its DELETE cancels for every attendee.
//   - An attendee's PUT (the account is an ATTENDEE, the ORGANIZER someone else) sends METHOD:REPLY with each
//     instance whose PARTSTAT changed. Its DELETE declines, unless the request says "Schedule-Reply: F".
//   - SCHEDULE-AGENT=CLIENT or NONE on an attendee (on the organizer, for an attendee's copy) leaves that one to
//     the client; SCHEDULE-FORCE-SEND sends even without a change. The server writes SCHEDULE-STATUS on each
//     attendee it sent to (on the ORGANIZER in an attendee's copy) and removes SCHEDULE-FORCE-SEND.
//
// A message to a mailbox of this server, of the same tenant, is delivered inside the server: into the recipient's
// scheduling inbox, and into the recipient's calendar at once (calendar-auto-schedule), so an invitation is in the
// calendar without anyone opening a mail. A new invitation always waits for an answer: the recipient's PARTSTAT is
// NEEDS-ACTION whatever the organizer wrote (no auto-accept). A request or a cancellation changes only a copy the
// same organizer made, and a reply only the replying attendee's line of the organizer's own copy, so no account
// can change another's events by reusing a UID.
//
// Messages to other servers and other tenants go by mail (iMIP, RFC 6047, M7.5b, #516; imip.go) when the server
// has a Mailer, with SCHEDULE-STATUS 1.1; without one such an attendee gets 5.1 (not delivered).
//
// Locks: a change is stored under the sender's lock; the messages are delivered after it is released, each under
// its recipient's lock alone, so no two account locks are ever held together.

// Locality is where a calendar user address lives.
type Locality int

const (
	// Elsewhere is an address of another server.
	Elsewhere Locality = iota
	// Here is a mailbox of this server; Lookup returns its account.
	Here
	// NoSuchUser is an address in a domain of this server without a mailbox.
	NoSuchUser
)

// Directory finds the account behind a calendar user address (an e-mail address, lower case). The daemon adapts
// the mailbox file or the control plane to it; a nil Directory makes every recipient Elsewhere.
type Directory interface {
	Lookup(address string) (Account, Locality, error)
}

// The reserved names of the scheduling collections in a calendar home; no calendar can be made under them.
const (
	inboxName  = "inbox"
	outboxName = "outbox"
	// inboxID is the store id of the inbox's directory: a fixed id no random calendar id will be.
	inboxID = "00000000-0000-4000-8000-000000000000"
)

func inboxCalendar() *Calendar {
	return &Calendar{ID: inboxID, Name: inboxName, DisplayName: "Inbox", Components: []string{"VEVENT", "VTODO", "VJOURNAL", "VFREEBUSY"}, special: inboxName}
}

func inboxHref(acc Account) string  { return homeHref(acc) + inboxName + "/" }
func outboxHref(acc Account) string { return homeHref(acc) + outboxName + "/" }

// The SCHEDULE-STATUS values the server writes (RFC 6638 section 3.2.9, RFC 5545's REQUEST-STATUS codes).
const (
	statusSent        = "1.1" // handed to the Mailer (iMIP), not yet known to be delivered
	statusDelivered   = "1.2" // delivered to the recipient's inbox and calendar
	statusInvalidUser = "3.7" // no such calendar user
	statusNoAuthority = "3.8" // the recipient's server refused it
	statusNotSent     = "5.1" // could not be delivered (another server without a Mailer, or a failure)
)

// The longest calendar user address read (RFC 5321's path).
const maxAddress = 254

// calAddress reads a CAL-ADDRESS value: "mailto:" in any case and an address with one "@", no space and no
// control character. It returns the address in lower case.
func calAddress(v string) (string, bool) {
	if len(v) < 7 || !strings.EqualFold(v[:7], "mailto:") {
		return "", false
	}
	a := v[7:]
	if a == "" || len(a) > maxAddress || !utf8.ValidString(a) || hasControl(a) || strings.ContainsAny(a, " \t<>,;:\"\\") || strings.Count(a, "@") != 1 {
		return "", false
	}
	at := strings.IndexByte(a, '@')
	if at == 0 || at == len(a)-1 {
		return "", false
	}
	return strings.ToLower(a), true
}

func selfAddress(acc Account) string { return strings.ToLower(acc.Address) }

// selfIn is the address the object names the account by as an attendee: its own address when a component names
// it, else the first of its aliases a component names (#1229). An object that names neither gives the account's
// own address.
func selfIn(cal *ical.Component, acc Account) string {
	self := selfAddress(acc)
	comps := schedComps(cal)
	for _, c := range comps {
		if attendeeProp(c, self) != nil {
			return self
		}
	}
	for _, c := range comps {
		for _, p := range c.PropsNamed("ATTENDEE") {
			a, ok := calAddress(p.Value)
			if ok && slices.ContainsFunc(acc.Aliases, func(al string) bool { return strings.EqualFold(al, a) }) {
				return a
			}
		}
	}
	return self
}

// agentIsServer reads SCHEDULE-AGENT: the server schedules unless it is CLIENT or NONE.
func agentIsServer(p *ical.Property) bool {
	v, _ := p.Param("SCHEDULE-AGENT")
	return !strings.EqualFold(v, "CLIENT") && !strings.EqualFold(v, "NONE")
}

func partstat(p *ical.Property) string {
	v, ok := p.Param("PARTSTAT")
	if !ok || v == "" {
		return "NEEDS-ACTION"
	}
	return strings.ToUpper(v)
}

// The PARTSTAT values a reply may set (RFC 5545 section 3.2.12, for events, to-dos and journals).
var replyPartstats = []string{"NEEDS-ACTION", "ACCEPTED", "DECLINED", "TENTATIVE", "DELEGATED", "COMPLETED", "IN-PROCESS"}

func setParam(p *ical.Property, name, value string) {
	for i := range p.Params {
		if p.Params[i].Name == name {
			p.Params[i].Values = []string{value}
			return
		}
	}
	p.Params = append(p.Params, ical.Param{Name: name, Values: []string{value}})
}

// cloneComp is a deep copy of c.
func cloneComp(c *ical.Component) *ical.Component {
	out := &ical.Component{Name: c.Name, Props: make([]ical.Property, len(c.Props))}
	for i, p := range c.Props {
		q := ical.Property{Name: p.Name, Value: p.Value, Params: make([]ical.Param, len(p.Params))}
		for j, prm := range p.Params {
			q.Params[j] = ical.Param{Name: prm.Name, Values: append([]string(nil), prm.Values...)}
		}
		out.Props[i] = q
	}
	for _, ch := range c.Children {
		out.Children = append(out.Children, cloneComp(ch))
	}
	return out
}

// ridKey names an instance: "" for the master, else its RECURRENCE-ID.
func ridKey(c *ical.Component) string {
	p := c.Prop("RECURRENCE-ID")
	if p == nil {
		return ""
	}
	dt, err := p.DateTime()
	if err != nil {
		return "?" + p.Value
	}
	return dt.String() + "|" + dt.TZID
}

// schedComps are the object's events, to-dos or journals: the components scheduling is about.
func schedComps(cal *ical.Component) []*ical.Component {
	var out []*ical.Component
	for _, c := range cal.Children {
		if instanceComp(c.Name) {
			out = append(out, c)
		}
	}
	return out
}

// attendeeProp is the ATTENDEE of c with address addr, or nil.
func attendeeProp(c *ical.Component, addr string) *ical.Property {
	for _, p := range c.PropsNamed("ATTENDEE") {
		if a, ok := calAddress(p.Value); ok && a == addr {
			return p
		}
	}
	return nil
}

// The roles an account has in a scheduling object.
type role int

const (
	roleNone role = iota
	roleOrganizer
	roleAttendee
)

// schedInfo is what an object means for scheduling, seen from one account.
type schedInfo struct {
	role      role
	organizer string // the ORGANIZER's address, lower case
	// self is the account's address as the object names it: for an attendee, the address or alias it was invited by.
	self string
	// agentServer is false when the ORGANIZER says SCHEDULE-AGENT=CLIENT or NONE (for an attendee's copy).
	agentServer bool
}

// errOrganizers is an object whose components name different organizers (RFC 6638 section 3.2.4.2,
// CALDAV:same-organizer-in-all-components).
var errOrganizers = &resourceProblem{"same-organizer-in-all-components", "the components name different organizers"}

// scheduling reads the object's role for acc. An object without ORGANIZER, or whose ORGANIZER is no mailto:
// address, is no scheduling object: it is stored as it is and nothing is sent.
func scheduling(cal *ical.Component, acc Account) (schedInfo, error) {
	comps := schedComps(cal)
	var org *ical.Property
	seen := false
	for i, c := range comps {
		p := c.Prop("ORGANIZER")
		if i == 0 {
			org, seen = p, p != nil
			continue
		}
		if (p != nil) != seen || p != nil && !strings.EqualFold(p.Value, org.Value) {
			return schedInfo{}, errOrganizers
		}
	}
	if org == nil {
		return schedInfo{}, nil
	}
	addr, ok := calAddress(org.Value)
	if !ok {
		return schedInfo{}, nil
	}
	self := selfAddress(acc)
	info := schedInfo{organizer: addr, self: self, agentServer: agentIsServer(org)}
	if addr == self {
		info.role = roleOrganizer
		return info, nil
	}
	info.self = selfIn(cal, acc)
	for _, c := range comps {
		if attendeeProp(c, info.self) != nil {
			info.role = roleAttendee
			return info, nil
		}
	}
	return schedInfo{}, nil
}

// recipients are the attendees the server schedules for, by address: each with the components that name it, and
// whether one of them says SCHEDULE-FORCE-SEND=REQUEST. The organizer itself is left out.
type recipient struct {
	comps []*ical.Component
	force bool
}

func recipientsOf(cal *ical.Component, organizer string) (map[string]*recipient, []string) {
	out := map[string]*recipient{}
	var order []string
	for _, c := range schedComps(cal) {
		for _, p := range c.PropsNamed("ATTENDEE") {
			a, ok := calAddress(p.Value)
			if !ok || a == organizer || !agentIsServer(p) {
				continue
			}
			r := out[a]
			if r == nil {
				r = &recipient{}
				out[a] = r
				order = append(order, a)
			}
			if len(r.comps) == 0 || r.comps[len(r.comps)-1] != c {
				r.comps = append(r.comps, c)
			}
			if v, _ := p.Param("SCHEDULE-FORCE-SEND"); strings.EqualFold(v, "REQUEST") {
				r.force = true
			}
		}
	}
	return out, order
}

// attendeeCount is the number of distinct attendees of the object (CALDAV:max-attendees-per-instance).
func attendeeCount(cal *ical.Component) int {
	seen := map[string]bool{}
	for _, c := range schedComps(cal) {
		for _, p := range c.PropsNamed("ATTENDEE") {
			seen[strings.ToLower(p.Value)] = true
		}
	}
	return len(seen)
}

// canonical is the object's events, to-dos and journals as far as they matter to attendees: without alarms,
// DTSTAMP, LAST-MODIFIED, CREATED, X- properties and the parameters that only record answers and scheduling.
func canonical(cal *ical.Component) string {
	var b strings.Builder
	var write func(c *ical.Component)
	write = func(c *ical.Component) {
		b.WriteString("BEGIN:" + c.Name + "\n")
		for i := range c.Props {
			p := &c.Props[i]
			if p.Name == "DTSTAMP" || p.Name == "LAST-MODIFIED" || p.Name == "CREATED" || strings.HasPrefix(p.Name, "X-") {
				continue
			}
			params := p.Params
			if p.Name == "ATTENDEE" || p.Name == "ORGANIZER" {
				params = withoutParams(p, "PARTSTAT", "RSVP", "SCHEDULE-STATUS", "SCHEDULE-FORCE-SEND")
			}
			b.WriteString(p.Name)
			for _, prm := range params {
				b.WriteString(";" + prm.Name + "=" + strings.Join(prm.Values, ","))
			}
			b.WriteString(":" + p.Value + "\n")
		}
		for _, ch := range c.Children {
			if ch.Name != "VALARM" {
				write(ch)
			}
		}
		b.WriteString("END:" + c.Name + "\n")
	}
	for _, c := range schedComps(cal) {
		write(c)
	}
	return b.String()
}

// outgoing is one scheduling message for one recipient.
type outgoing struct {
	method string // REQUEST, CANCEL or REPLY
	to     string // the recipient's address
	// from is the sender's address when it is not the account's own: the alias an attendee was invited by.
	from string
	msg  *ical.Component
	// byMail is a message that came by mail: a REQUEST for single instances is then a change of those only
	// (RFC 5546 section 3.2.2). This server's own names every instance that is the attendee's.
	byMail bool
	// noPlace is a message by mail that may not put in a meeting when it does not name the recipient (#2510).
	noPlace bool
	// status is the SCHEDULE-STATUS the delivery gave.
	status string
}

// prodID is the PRODID of the objects this server makes, its iTIP messages among them.
const prodID = "-//Mailkern//CalDAV//EN"

// message is an iTIP object (RFC 5546): the VCALENDAR's own properties with METHOD, the object's time zones and
// the components given. PRODID is this server's, not that of the program that made cal: it names the product that
// made the object (RFC 5545 section 3.7.3), and a reply is not made by the organizer's.
func message(cal *ical.Component, method string, comps []*ical.Component) *ical.Component {
	out := &ical.Component{Name: "VCALENDAR", Props: []ical.Property{{Name: "PRODID", Value: prodID}}}
	for _, p := range cal.Props {
		if p.Name != "METHOD" && p.Name != "PRODID" {
			out.Props = append(out.Props, p)
		}
	}
	out.Props = append(out.Props, ical.Property{Name: "METHOD", Value: method})
	for _, c := range cal.ChildrenNamed("VTIMEZONE") {
		out.Children = append(out.Children, c)
	}
	out.Children = append(out.Children, comps...)
	return out
}

// itipComp is c as a message carries it: without alarms (the sender's own), with DTSTAMP now and without the
// parameters that only the stored copies keep (RFC 6638 sections 7.1 to 7.3).
func itipComp(c *ical.Component, now time.Time) *ical.Component {
	out := cloneComp(c)
	kids := out.Children[:0]
	for _, ch := range out.Children {
		if ch.Name != "VALARM" {
			kids = append(kids, ch)
		}
	}
	out.Children = kids
	for i := range out.Props {
		p := &out.Props[i]
		switch p.Name {
		case "ATTENDEE", "ORGANIZER":
			p.Params = withoutParams(p, "SCHEDULE-STATUS", "SCHEDULE-FORCE-SEND", "SCHEDULE-AGENT")
		case "DTSTAMP":
			p.Params, p.Value = nil, ical.FromUnix(now.Unix()).String()
		}
	}
	return out
}

// cancelComp is c as a CANCEL carries it: STATUS:CANCELLED and the SEQUENCE one higher.
func cancelComp(c *ical.Component, now time.Time) *ical.Component {
	out := itipComp(c, now)
	seq := 0
	if p := out.Prop("SEQUENCE"); p != nil {
		seq, _ = strconv.Atoi(p.Value)
	}
	if seq < 1<<31-1 {
		seq++
	}
	setProp(out, "SEQUENCE", strconv.Itoa(seq))
	setProp(out, "STATUS", "CANCELLED")
	return out
}

func setProp(c *ical.Component, name, value string) {
	if p := c.Prop(name); p != nil {
		p.Params, p.Value = nil, value
		return
	}
	c.Props = append(c.Props, ical.Property{Name: name, Value: value})
}

// replyComp is the REPLY for one instance: the instance's identity and times, the ORGANIZER and the replying
// attendee only, with its PARTSTAT.
func replyComp(c *ical.Component, self, ps string, now time.Time) *ical.Component {
	out := &ical.Component{Name: c.Name}
	for _, p := range c.Props {
		switch p.Name {
		case "UID", "RECURRENCE-ID", "SEQUENCE", "DTSTART", "DTEND", "DURATION", "DUE", "SUMMARY":
			out.Props = append(out.Props, p)
		case "ORGANIZER":
			q := p
			q.Params = withoutParams(&p, "SCHEDULE-STATUS", "SCHEDULE-FORCE-SEND", "SCHEDULE-AGENT")
			out.Props = append(out.Props, q)
		}
	}
	out.Props = append(out.Props, ical.Property{Name: "DTSTAMP", Value: ical.FromUnix(now.Unix()).String()})
	if a := attendeeProp(c, self); a != nil {
		q := ical.Property{Name: a.Name, Value: a.Value, Params: withoutParams(a, "SCHEDULE-STATUS", "SCHEDULE-FORCE-SEND", "SCHEDULE-AGENT", "PARTSTAT", "RSVP")}
		q.Params = append(q.Params, ical.Param{Name: "PARTSTAT", Values: []string{ps}})
		out.Props = append(out.Props, q)
	}
	return out
}

// organizerMessages are the messages an organizer's change sends: REQUEST to each attendee that is new, that the
// organizer forces, or all of them when the object changed in a way that matters; CANCEL to each one taken off.
// old is the stored copy before (nil when there was none or it was not this organizer's); cur nil is a DELETE.
func organizerMessages(old, cur *ical.Component, self string, now time.Time) []*outgoing {
	var out []*outgoing
	var before map[string]*recipient
	var beforeOrder []string
	if old != nil {
		before, beforeOrder = recipientsOf(old, self)
	}
	if cur == nil {
		for _, a := range beforeOrder {
			out = append(out, cancelFor(old, a, before[a].comps, now))
		}
		return out
	}
	after, order := recipientsOf(cur, self)
	changed := old == nil || canonical(old) != canonical(cur)
	for _, a := range order {
		r := after[a]
		if !changed && before[a] != nil && !r.force {
			continue
		}
		comps := make([]*ical.Component, len(r.comps))
		for i, c := range r.comps {
			comps[i] = itipComp(c, now)
		}
		out = append(out, &outgoing{method: "REQUEST", to: a, msg: message(cur, "REQUEST", comps)})
	}
	for _, a := range beforeOrder {
		if after[a] == nil {
			out = append(out, cancelFor(old, a, before[a].comps, now))
		}
	}
	return out
}

func cancelFor(cal *ical.Component, to string, comps []*ical.Component, now time.Time) *outgoing {
	cc := make([]*ical.Component, len(comps))
	for i, c := range comps {
		cc[i] = cancelComp(c, now)
	}
	return &outgoing{method: "CANCEL", to: to, msg: message(cal, "CANCEL", cc)}
}

// attendeeMessage is the REPLY an attendee's change sends: each instance whose PARTSTAT differs from the stored
// copy (an instance new in the copy is compared with the master before), or every instance when the ORGANIZER
// says SCHEDULE-FORCE-SEND=REPLY. decline (a DELETE) declines every instance. It is nil when nothing changed.
func attendeeMessage(old, cur *ical.Component, self, organizer string, decline bool, now time.Time) *outgoing {
	src := cur
	if decline {
		src = old
	}
	before := map[string]string{}
	if old != nil {
		for _, c := range schedComps(old) {
			if a := attendeeProp(c, self); a != nil {
				before[ridKey(c)] = partstat(a)
			}
		}
	}
	var comps []*ical.Component
	for _, c := range schedComps(src) {
		a := attendeeProp(c, self)
		if a == nil {
			continue
		}
		ps := partstat(a)
		if decline {
			comps = append(comps, replyComp(c, self, "DECLINED", now))
			continue
		}
		was, ok := before[ridKey(c)]
		if !ok {
			was, ok = before[""]
		}
		if !ok {
			was = "NEEDS-ACTION"
		}
		force := false
		if o := c.Prop("ORGANIZER"); o != nil {
			v, _ := o.Param("SCHEDULE-FORCE-SEND")
			force = strings.EqualFold(v, "REPLY")
		}
		if ps != was || force {
			comps = append(comps, replyComp(c, self, ps, now))
		}
	}
	if len(comps) == 0 {
		return nil
	}
	return &outgoing{method: "REPLY", to: organizer, from: self, msg: message(src, "REPLY", comps)}
}

// sender is the address a message goes from: the one the message names, else the account's own.
func sender(from Account, m *outgoing) string {
	if m.from != "" {
		return m.from
	}
	return selfAddress(from)
}

// markSent writes SCHEDULE-STATUS on the stored copy for each message's recipient (the attendees of an
// organizer's copy, the ORGANIZER of an attendee's) and removes SCHEDULE-FORCE-SEND everywhere.
func markSent(cal *ical.Component, info schedInfo, msgs []*outgoing) {
	status := map[string]string{}
	for _, m := range msgs {
		status[m.to] = m.status
	}
	for _, c := range schedComps(cal) {
		for i := range c.Props {
			p := &c.Props[i]
			if p.Name != "ATTENDEE" && p.Name != "ORGANIZER" {
				continue
			}
			p.Params = withoutParams(p, "SCHEDULE-FORCE-SEND")
			a, ok := calAddress(p.Value)
			if !ok {
				continue
			}
			if st, sent := status[a]; sent && (p.Name == "ATTENDEE" && info.role == roleOrganizer || p.Name == "ORGANIZER" && info.role == roleAttendee) {
				setParam(p, "SCHEDULE-STATUS", st)
			}
		}
	}
}

// hasForceSend reports whether a SCHEDULE-FORCE-SEND is left to remove.
func hasForceSend(cal *ical.Component) bool {
	for _, c := range schedComps(cal) {
		for i := range c.Props {
			if _, ok := c.Props[i].Param("SCHEDULE-FORCE-SEND"); ok {
				return true
			}
		}
	}
	return false
}

// route sets each message's status before it is delivered: by the directory, a mailbox of this server and of the
// sender's tenant is delivered inside the server (1.2, corrected after delivery when it fails), an unknown user of
// our domains is 3.7; any other address, of another server or another tenant, goes by mail when the server has a
// Mailer (1.1, iMIP, M7.5b) and otherwise is not sent (5.1). It returns the accounts to deliver to, by message.
func (s *Server) route(from Account, msgs []*outgoing) []Account {
	rcpts := make([]Account, len(msgs))
	for i, m := range msgs {
		m.status = statusNotSent
		if s.dir == nil {
			if s.mailer != nil {
				m.status = statusSent
			}
			continue
		}
		acc, where, err := s.dir.Lookup(m.to)
		switch {
		case err != nil:
			s.log.Warn("caldav: a calendar user could not be looked up", "tenant", from.Mailbox.Tenant, "mailbox", from.Mailbox.ID, "err", err)
		case where == NoSuchUser:
			m.status = statusInvalidUser
		case where == Here && acc.Mailbox == from.Mailbox:
			// the sender's own mailbox under another address: nothing to send
		case where == Here && acc.Mailbox.Valid() && acc.Mailbox.Tenant == from.Mailbox.Tenant:
			m.status = statusDelivered
			rcpts[i] = acc
		case s.mailer != nil:
			// another server, or another tenant of this one: by mail, with the checks every mail gets
			m.status = statusSent
		}
	}
	return rcpts
}

// deliverAll delivers each routed message, inside the server or through the Mailer; a failure sets its status. It
// reports whether any failed.
func (s *Server) deliverAll(from Account, msgs []*outgoing, rcpts []Account) bool {
	failed := false
	for i, m := range msgs {
		switch m.status {
		case statusSent:
			if err := s.handToMailer(from, m); err != nil {
				m.status = statusNotSent
				failed = true
				s.log.Info("caldav: a scheduling message was not handed to the mailer", "tenant", from.Mailbox.Tenant, "mailbox", from.Mailbox.ID, "method", m.method, "err", err)
			}
		case statusDelivered:
			if err := s.deliver(rcpts[i], sender(from, m), m, false); err != nil {
				m.status = statusNotSent
				if errors.Is(err, errNoAuthority) {
					m.status = statusNoAuthority
				}
				failed = true
				s.log.Info("caldav: a scheduling message was not delivered", "tenant", from.Mailbox.Tenant, "mailbox", from.Mailbox.ID, "method", m.method, "err", err)
			}
		}
	}
	return failed
}

// errNoAuthority is a message the recipient's copy does not take: a request or cancellation for an event another
// organizer made, or a reply from someone who is not its attendee.
var errNoAuthority = errors.New("caldav: the message does not concern a copy its sender may change")

// errFull is an inbox or a calendar beyond its limits.
var errFull = errors.New("caldav: the recipient has no room")

// findUID is the scheduling object of the account with uid in any calendar: its calendar, index and name.
func (s *Server) findUID(mb store.Mailbox, cals *calendarList, uid string) (*Calendar, *objectIndex, string, error) {
	for _, c := range cals.Calendars {
		idx, err := s.st.index(mb, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return nil, nil, "", err
		}
		for name, o := range idx.Objects {
			if o.UID == uid {
				return c, idx, name, nil
			}
		}
	}
	return nil, nil, "", nil
}

// deliver puts one message from sender (an address, lower case) into the recipient's inbox and applies it to the
// recipient's calendar, under the recipient's lock: a REQUEST makes or updates the attendee's copy, a CANCEL
// removes it or the cancelled instances, a REPLY updates the replying attendee's answer in the organizer's copy.
// unverified is a request or cancellation by mail whose organizer is not proven (M7.5b): it may make a new copy,
// marked so, and change or remove only a copy so marked, never one a proven organizer made.
func (s *Server) deliver(rcpt Account, sender string, m *outgoing, unverified bool) error {
	data, err := m.msg.Encode()
	if err != nil {
		return err
	}
	if len(data) > s.cfg.MaxResourceSize {
		return errFull
	}
	comps := schedComps(m.msg)
	if len(comps) == 0 {
		return errNoAuthority
	}
	uid := ""
	if p := comps[0].Prop("UID"); p != nil {
		uid = p.Value
	}
	msg, own := m.msg, ownAddresses(rcpt)

	defer s.st.lock(rcpt.Mailbox)()
	cals, err := s.st.calendars(rcpt.Mailbox)
	if err != nil {
		return err
	}
	used, err := s.usage(rcpt.Mailbox, cals)
	if err != nil {
		return err
	}
	cal, idx, name, err := s.findUID(rcpt.Mailbox, cals, uid)
	if err != nil {
		return err
	}
	var old *ical.Component
	var oldObj *Object
	if cal != nil {
		oldObj = idx.Objects[name]
		raw, err := s.st.readObject(rcpt.Mailbox, cal.ID, oldObj, int64(Ceilings.MaxResourceSize))
		if err != nil {
			return err
		}
		if old, err = ical.Parse(raw); err != nil {
			return err
		}
		organizer := ""
		if m.byMail {
			organizer = organizerOf(old) // also of a copy that does not name the mailbox (#2509)
		} else if info, err := scheduling(old, rcpt); err == nil {
			organizer = info.organizer
		}
		may := organizer == sender
		if m.method == "REPLY" {
			may = slices.Contains(own, organizer) // a reply changes only the recipient's own organized copy
		}
		if !may || unverified && m.method != "REPLY" && touchesProven(old, comps) {
			return errNoAuthority
		}
	}
	if m.byMail && m.method != "REPLY" {
		take, err := mailChange(old, comps, own, m, unverified)
		if err != nil {
			return err
		}
		if len(take) != len(comps) {
			comps, msg = take, withComps(msg, take)
			if data, err = msg.Encode(); err != nil {
				return err
			}
		}
	}

	switch m.method {
	case "REQUEST":
		if !m.byMail && !namesOwn(comps, own) {
			return errNoAuthority // a request that does not name the recipient as an attendee is not an invitation
		}
		next, err := attendeeCopy(msg, old, own)
		if err != nil {
			return err
		}
		if unverified {
			markUnverified(next)
		}
		if m.byMail && old != nil {
			if instancesOnly(next) {
				next = mergeInstances(old, next)
			} else {
				next = keepNewer(old, next, unverified)
			}
		}
		if cal == nil {
			cal = calendarFor(cals, comps[0].Name)
			if cal == nil {
				break // no calendar takes it: the inbox alone has it
			}
			if idx, err = s.st.index(rcpt.Mailbox, cal.ID, s.cfg.MaxObjects); err != nil {
				return err
			}
			name = newBlobID() + ".ics"
		}
		if err := s.replaceCopy(rcpt, cals, cal, idx, name, next, used, newBlobID()); err != nil {
			return err
		}
		used += int64(len(data))
	case "CANCEL":
		if cal == nil {
			break
		}
		next := cancelCopy(old, comps)
		if next == nil {
			if err := s.removeObject(rcpt.Mailbox, cal, idx, name); err != nil {
				return err
			}
			break
		}
		if err := s.replaceCopy(rcpt, cals, cal, idx, name, next, used, newBlobID()); err != nil {
			return err
		}
	case "REPLY":
		if cal == nil {
			return errNoAuthority
		}
		next, ok := applyReply(old, comps, sender)
		if !ok {
			return errNoAuthority
		}
		if err := s.replaceCopy(rcpt, cals, cal, idx, name, next, used, oldObj.ScheduleTag); err != nil {
			return err
		}
	default:
		return errNoAuthority
	}
	return s.toInbox(rcpt, data, used)
}

// usage is the bytes of the account's calendars, its inbox and the comments on its todos.
func (s *Server) usage(mb store.Mailbox, cals *calendarList) (int64, error) {
	n, err := s.st.usage(mb, cals, s.cfg.MaxObjects)
	if err != nil {
		return 0, err
	}
	if c, err := s.st.commentBytes(mb); err == nil {
		n += c
	} else {
		// damage in the comments does not stop the calendars
		s.log.Error("caldav: the comments could not be read for the storage used", "tenant", mb.Tenant, "mailbox", mb.ID, "err", err)
	}
	in, err := s.st.index(mb, inboxID, s.cfg.MaxInboxItems)
	if err != nil {
		return 0, err
	}
	for _, o := range in.Objects {
		n += o.Size
	}
	return n, nil
}

// toInbox stores a delivered message in the recipient's scheduling inbox. A full inbox (MaxInboxItems) or account
// keeps the message out of the inbox only: the calendar has it already, and nothing of the user's is removed.
func (s *Server) toInbox(rcpt Account, data []byte, used int64) error {
	idx, err := s.st.index(rcpt.Mailbox, inboxID, s.cfg.MaxInboxItems)
	if err != nil {
		return err
	}
	if len(idx.Objects) >= s.cfg.MaxInboxItems || used+int64(len(data)) > s.cfg.MaxAccountBytes {
		s.log.Info("caldav: a scheduling inbox is full; the message is in the calendar only", "tenant", rcpt.Mailbox.Tenant, "mailbox", rcpt.Mailbox.ID)
		return nil
	}
	obj, err := ical.Parse(data)
	if err != nil {
		return err
	}
	comps := schedComps(obj)
	uid := ""
	if p := comps[0].Prop("UID"); p != nil {
		uid = p.Value
	}
	_, err = s.storeObject(rcpt.Mailbox, inboxID, idx, newBlobID()+".ics", obj, data, comps[0].Name, uid, "")
	return err
}

// replaceCopy writes next as the object name of cal, within the account's limits, with the schedule tag stag.
func (s *Server) replaceCopy(rcpt Account, cals *calendarList, cal *Calendar, idx *objectIndex, name string, next *ical.Component, used int64, stag string) error {
	if err := ical.Validate(next); err != nil {
		return err
	}
	comp, uid, err := checkResource(next, cal.Components)
	if err != nil {
		return err
	}
	data, err := next.Encode()
	if err != nil {
		return err
	}
	old := idx.Objects[name]
	if old != nil {
		used -= old.Size
	} else if len(idx.Objects) >= s.cfg.MaxObjects {
		return errFull
	}
	if len(data) > s.cfg.MaxResourceSize || used+int64(len(data)) > s.cfg.MaxAccountBytes {
		return errFull
	}
	_, err = s.storeObject(rcpt.Mailbox, cal.ID, idx, name, next, data, comp, uid, stag)
	return err
}

// storeObject writes one object of a calendar (or the inbox): its file first, then the index, then the old file
// is removed. The caller holds the account's lock and has checked the limits.
func (s *Server) storeObject(mb store.Mailbox, calID string, idx *objectIndex, name string, obj *ical.Component, data []byte, comp, uid, stag string) (*Object, error) {
	return s.storeObjectID(mb, calID, idx, name, obj, data, comp, uid, stag, "", false)
}

// storeObjectID is storeObject that gives a new object the JMAP id id (a move keeps its id); "" draws one. An object
// replaced keeps its id. The write is logged for JMAP (changes.go) unless quiet (a move logs itself).
func (s *Server) storeObjectID(mb store.Mailbox, calID string, idx *objectIndex, name string, obj *ical.Component, data []byte, comp, uid, stag, id string, quiet bool) (*Object, error) {
	old := idx.Objects[name]
	switch {
	case old != nil:
		id = EventObjectID(calID, name, old)
	case calID == inboxID:
		id = ""
	case id == "":
		id = newEventID()
	}
	sp, exact := objectSpan(obj, comp)
	o := &Object{Blob: newBlobID(), ETag: etagOf(data), UID: uid, Comp: comp, Size: int64(len(data)), Modified: s.now().Unix(), Span: sp, Exact: exact, ScheduleTag: stag, ID: id}
	p, err := s.st.blobPath(mb, calID, o.Blob)
	if err == nil {
		err = s.st.writeAtomic(p, data)
	}
	if err != nil {
		return nil, err
	}
	idx.Objects[name] = o
	idx.Seq++
	if err := s.st.writeIndex(mb, calID, idx); err != nil {
		_ = os.Remove(p)
		if old != nil {
			idx.Objects[name] = old
		} else {
			delete(idx.Objects, name)
		}
		return nil, err
	}
	if old != nil {
		if op, err := s.st.blobPath(mb, calID, old.Blob); err == nil {
			_ = os.Remove(op)
		}
	}
	if old != nil && old.ID == "" {
		old = &Object{Comp: old.Comp, ID: id}
	}
	if !quiet {
		s.st.logStored(mb, calID, old, o)
		s.st.dropTaskComments(mb, calID, name, old, o)
	}
	return o, nil
}

// removeObject takes an object out of the index, then removes its file.
func (s *Server) removeObject(mb store.Mailbox, cal *Calendar, idx *objectIndex, name string) error {
	return s.unlinkObject(mb, cal, idx, name, false)
}

// unlinkObject is removeObject, logged for JMAP unless quiet (a move logs itself).
func (s *Server) unlinkObject(mb store.Mailbox, cal *Calendar, idx *objectIndex, name string, quiet bool) error {
	o := idx.Objects[name]
	if o == nil {
		return nil
	}
	delete(idx.Objects, name)
	idx.Seq++
	if err := s.st.writeIndex(mb, cal.ID, idx); err != nil {
		idx.Objects[name] = o
		return err
	}
	if !quiet && isEvent(cal.ID, o) {
		s.st.changed(mb, change{eventsDestroyed: []string{EventObjectID(cal.ID, name, o)}})
	} else if !quiet && o.Comp == "VTODO" {
		s.st.touched(mb)
		s.st.dropTaskComments(mb, cal.ID, name, o, nil)
	}
	if p, err := s.st.blobPath(mb, cal.ID, o.Blob); err == nil {
		_ = os.Remove(p)
	}
	return nil
}

// attendeeCopy is the recipient's copy of a REQUEST: the message without METHOD, with the recipient's own alarms
// and TRANSP from the copy before (for an occurrence changed for the first time, the series'), and the recipient's
// PARTSTAT never set by the organizer: NEEDS-ACTION when the message says so or the instance is new to the recipient,
// else the recipient's answer before. own are the recipient's addresses, the account's own first. A message
// that names none of them leaves the recipient's own attendee line as it was, and a copy without one gets none (#2509);
// a new copy gets one that waits for an answer (#2510).
func attendeeCopy(msg, old *ical.Component, own []string) (*ical.Component, error) {
	out := cloneComp(msg)
	props := out.Props[:0]
	for _, p := range out.Props {
		if p.Name != "METHOD" {
			props = append(props, p)
		}
	}
	out.Props = props
	key := func(c *ical.Component, z *ical.Zones) string {
		if rid := c.Prop("RECURRENCE-ID"); rid != nil {
			return instanceKey(rid, z)
		}
		return ""
	}
	before := map[string]*ical.Component{}
	if old != nil {
		z := ical.NewZones(old, nil)
		for _, c := range schedComps(old) {
			before[key(c, z)] = c
		}
	}
	zones := ical.NewZones(out, nil)
	named := namesOwn(schedComps(out), own)
	for _, c := range schedComps(out) {
		stripOwn(c) // the server's own marks are never taken from a message
		prev := before[key(c, zones)]
		if prev == nil {
			prev = before[""]
		}
		for _, me := range own {
			a := attendeeProp(c, me)
			if a == nil {
				continue
			}
			ps := "NEEDS-ACTION"
			if partstat(a) != "NEEDS-ACTION" && prev != nil {
				pa := attendeeProp(prev, me)
				if pa == nil {
					pa = ownAttendee(prev, own) // the answer was given as another address of the mailbox
				}
				if pa != nil {
					ps = partstat(pa)
				}
			}
			setParam(a, "PARTSTAT", ps)
		}
		if old == nil && !named {
			c.Props = append(c.Props, ical.Property{Name: "ATTENDEE", Value: "mailto:" + own[0], Params: []ical.Param{
				{Name: "PARTSTAT", Values: []string{"NEEDS-ACTION"}}, {Name: "RSVP", Values: []string{"TRUE"}}}})
		}
		if prev == nil {
			continue
		}
		if !named {
			if pa := ownAttendee(prev, own); pa != nil {
				c.Props = append(c.Props, cloneProp(pa))
			}
		}
		// once the recipient has a copy, the alarms are the recipient's, not the organizer's
		c.Children = slices.DeleteFunc(c.Children, func(ch *ical.Component) bool { return ch.Name == "VALARM" })
		for _, ch := range prev.Children {
			if ch.Name == "VALARM" {
				c.Children = append(c.Children, cloneComp(ch))
			}
		}
		if t := prev.Prop("TRANSP"); t != nil {
			setProp(c, "TRANSP", t.Value)
		}
	}
	return out, nil
}

// calendarFor is the calendar a new object of the component comp goes into: the default one when it takes comp, else
// the first that does, nil for none.
func calendarFor(cals *calendarList, comp string) *Calendar {
	if c := defaultCalendar(cals); c != nil && containsString(c.Components, comp) {
		return c
	}
	for _, c := range cals.Calendars {
		if containsString(c.Components, comp) {
			return c
		}
	}
	return nil
}

// instancesOnly reports whether the object is about single instances of a series, not the series.
func instancesOnly(cal *ical.Component) bool {
	for _, c := range schedComps(cal) {
		if c.Prop("RECURRENCE-ID") == nil {
			return false
		}
	}
	return true
}

// mergeInstances puts the instances of next into the recipient's copy old (#2490): each replaces the override of the
// same instance or is a new one, and the series, its other instances and their answers stay. Without it a change of
// one occurrence took the whole series away, and each occurrence had to be answered by itself. An instance cancelled
// before and invited again loses its EXDATE.
func mergeInstances(old, next *ical.Component) *ical.Component {
	out := cloneComp(old)
	var zones []*ical.Component
	for _, z := range next.ChildrenNamed("VTIMEZONE") {
		known := false
		for _, have := range out.ChildrenNamed("VTIMEZONE") {
			known = known || propValue(have, "TZID") == propValue(z, "TZID")
		}
		if !known {
			zones = append(zones, z)
		}
	}
	out.Children = append(zones, out.Children...)
	z := ical.NewZones(out, nil)
	for _, c := range schedComps(next) {
		key := instanceKey(c.Prop("RECURRENCE-ID"), z)
		kids := make([]*ical.Component, 0, len(out.Children)+1)
		for _, ch := range out.Children {
			if instanceComp(ch.Name) {
				rid := ch.Prop("RECURRENCE-ID")
				if rid == nil {
					dropExdate(ch, key, z)
				} else if instanceKey(rid, z) == key {
					continue
				}
			}
			kids = append(kids, ch)
		}
		out.Children = append(kids, c)
	}
	return out
}

// touchesProven reports whether a message with comps changes something of the recipient's copy old that a proven
// organizer made: a message about the series changes all of it, one about single instances only those. A series that
// is marked unverified can hold an instance that is not.
func touchesProven(old *ical.Component, comps []*ical.Component) bool {
	if !isUnverified(old) {
		return true
	}
	z := ical.NewZones(old, nil)
	keys := map[string]bool{}
	for _, c := range comps {
		rid := c.Prop("RECURRENCE-ID")
		if rid == nil {
			keys = nil
			break
		}
		keys[instanceKey(rid, z)] = true
	}
	for _, c := range schedComps(old) {
		if c.Prop(unverifiedProp) != nil {
			continue
		}
		rid := c.Prop("RECURRENCE-ID")
		if keys == nil || rid != nil && keys[instanceKey(rid, z)] {
			return true
		}
	}
	return false
}

func propValue(c *ical.Component, name string) string {
	if p := c.Prop(name); p != nil {
		return p.Value
	}
	return ""
}

// instanceKey is the instance a RECURRENCE-ID or an EXDATE of one value names: the same for the same instant, in
// whichever time zone it is written.
func instanceKey(p *ical.Property, z *ical.Zones) string {
	dt, err := p.DateTime()
	if err != nil {
		return "?" + p.Value
	}
	if t, exact := z.Instant(dt); exact && !dt.DateOnly {
		return strconv.FormatInt(t, 10)
	}
	return dt.String() + "|" + dt.TZID
}

// dropExdate takes the instance key out of a master's EXDATEs.
func dropExdate(master *ical.Component, key string, z *ical.Zones) {
	props := master.Props[:0]
	for _, p := range master.Props {
		if p.Name == "EXDATE" {
			var keep []string
			for _, v := range strings.Split(p.Value, ",") {
				if instanceKey(&ical.Property{Name: p.Name, Params: p.Params, Value: v}, z) != key {
					keep = append(keep, v)
				}
			}
			if len(keep) == 0 {
				continue
			}
			p.Value = strings.Join(keep, ",")
		}
		props = append(props, p)
	}
	master.Props = props
}

// cancelCopy applies a CANCEL to the recipient's copy: a cancelled master removes the whole object (nil); a
// cancelled instance removes its override and adds an EXDATE to the master, which gets the cancellation's DTSTAMP when
// that is later, so a message from before it does not bring the instance back (notOlder). nil also when nothing is left.
func cancelCopy(old *ical.Component, comps []*ical.Component) *ical.Component {
	out := cloneComp(old)
	z := ical.NewZones(out, nil)
	for _, c := range comps {
		rid := c.Prop("RECURRENCE-ID")
		if rid == nil {
			return nil
		}
		key := instanceKey(rid, z)
		var master *ical.Component
		kids := out.Children[:0]
		for _, ch := range out.Children {
			if instanceComp(ch.Name) {
				if have := ch.Prop("RECURRENCE-ID"); have == nil {
					master = ch
				} else if instanceKey(have, z) == key {
					continue
				}
			}
			kids = append(kids, ch)
		}
		out.Children = kids
		if master != nil && (master.Prop("RRULE") != nil || master.Prop("RDATE") != nil) {
			master.Props = append(master.Props, ical.Property{Name: "EXDATE", Params: withoutParams(rid, "RANGE"), Value: rid.Value})
			if stamp := c.Prop("DTSTAMP"); stamp != nil && revisionOf(c).stamp > revisionOf(master).stamp {
				setProp(master, "DTSTAMP", stamp.Value)
			}
		}
	}
	if len(schedComps(out)) == 0 {
		return nil
	}
	return out
}

// applyReply sets the replying attendee's PARTSTAT on each instance of the organizer's copy the reply names. It
// reports false when the copy has no such attendee in any of them.
func applyReply(old *ical.Component, comps []*ical.Component, sender string) (*ical.Component, bool) {
	out := cloneComp(old)
	byKey := map[string]*ical.Component{}
	for _, c := range schedComps(out) {
		byKey[ridKey(c)] = c
	}
	changed := false
	for _, rc := range comps {
		ra := attendeeProp(rc, sender)
		c := byKey[ridKey(rc)]
		if ra == nil || c == nil {
			continue
		}
		a := attendeeProp(c, sender)
		ps := partstat(ra)
		if a == nil || !slices.Contains(replyPartstats, ps) {
			continue
		}
		setParam(a, "PARTSTAT", ps)
		a.Params = withoutParams(a, "RSVP")
		changed = true
	}
	return out, changed
}

// scheduleTagMatches reads If-Schedule-Tag-Match (RFC 6638 section 8.3): one quoted tag.
func scheduleTagMatches(header string, o *Object) bool {
	return o != nil && o.ScheduleTag != "" && strings.TrimSpace(header) == `"`+o.ScheduleTag+`"`
}
