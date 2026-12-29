// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// Changes and cancellations by mail of a meeting that is in the calendar (work item #2509, slice 1 of the plan on
// #2493): what of a message may touch the recipient's copy. The organizer's proof is judged before (imip.go).
//
//   - A message that names no address of the mailbox, such as one forwarded from an old address or sent to a list,
//     changes or cancels a copy of the same organizer, and only when the mail proves that organizer: the From, the UID
//     and the ORGANIZER can all be faked (SIGN-5). It never adds to a copy an occurrence that is not there.
//   - An invitation that names no address of the mailbox and is not in the calendar is placed, waiting for an answer,
//     when it is proven and not list mail (#2510): one mail to a list would else reach the calendar of every member. A
//     list that does not say it is one gets through, so that only decides whether an event may wait for an answer.
//   - A message older than the copy changes nothing: mail keeps its proof when someone sends it on unchanged, so an
//     old invitation could otherwise set a meeting back or cancel it.

// errOlder is a message by mail that is older than all it is about in the recipient's copy.
var errOlder = errors.New("caldav: the message is older than the copy")

// ownAddresses are the account's address and its aliases, lower case, its own address first.
func ownAddresses(acc Account) []string {
	out := []string{selfAddress(acc)}
	for _, a := range acc.Aliases {
		if a = strings.ToLower(a); a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// ownAttendee is the ATTENDEE of c that is one of own, the first of own that is there, or nil.
func ownAttendee(c *ical.Component, own []string) *ical.Property {
	for _, a := range own {
		if p := attendeeProp(c, a); p != nil {
			return p
		}
	}
	return nil
}

func namesOwn(comps []*ical.Component, own []string) bool {
	return slices.ContainsFunc(comps, func(c *ical.Component) bool { return ownAttendee(c, own) != nil })
}

// organizerOf is the one organizer of an object, whether or not it names the account; "" for none or more than one.
func organizerOf(cal *ical.Component) string {
	organizer := ""
	for i, c := range schedComps(cal) {
		p := c.Prop("ORGANIZER")
		if p == nil {
			return ""
		}
		a, ok := calAddress(p.Value)
		if !ok || i > 0 && a != organizer {
			return ""
		}
		organizer = a
	}
	return organizer
}

// revision is how new a component is: its SEQUENCE, then its DTSTAMP (RFC 5546 section 2.1.5).
type revision struct {
	seq   int
	stamp int64
}

func revisionOf(c *ical.Component) revision {
	var r revision
	if p := c.Prop("SEQUENCE"); p != nil {
		r.seq, _ = strconv.Atoi(p.Value)
	}
	if p := c.Prop("DTSTAMP"); p != nil {
		if dt, err := p.DateTime(); err == nil {
			r.stamp, _ = ical.NewZones(nil, nil).Instant(dt)
		}
	}
	return r
}

func (r revision) olderThan(o revision) bool {
	return r.seq < o.seq || r.seq == o.seq && r.stamp < o.stamp
}

// copyParts is a stored copy by its parts: the series (or the single event) and the instances with their own version.
type copyParts struct {
	master    *ical.Component
	instances map[string]*ical.Component
	excluded  map[string]bool // the instances the master's EXDATEs take out
	zones     *ical.Zones
}

func partsOf(cal *ical.Component) copyParts {
	p := copyParts{instances: map[string]*ical.Component{}, excluded: map[string]bool{}, zones: ical.NewZones(cal, nil)}
	for _, c := range schedComps(cal) {
		if rid := c.Prop("RECURRENCE-ID"); rid != nil {
			p.instances[instanceKey(rid, p.zones)] = c
			continue
		}
		p.master = c
		for _, ex := range c.PropsNamed("EXDATE") {
			for _, v := range strings.Split(ex.Value, ",") {
				p.excluded[instanceKey(&ical.Property{Name: ex.Name, Params: ex.Params, Value: v}, p.zones)] = true
			}
		}
	}
	return p
}

// mailChange is what of a REQUEST or CANCEL by mail, comps, is applied to the recipient's copy old (nil for none):
// errNoAuthority when it may not touch the calendar, errOlder when all of it is older than the copy. unverified is a
// message that does not prove its organizer.
func mailChange(old *ical.Component, comps []*ical.Component, own []string, m *outgoing, unverified bool) ([]*ical.Component, error) {
	if !namesOwn(comps, own) {
		if unverified || old == nil && (m.method != "REQUEST" || m.noPlace) {
			return nil, errNoAuthority
		}
		if old == nil {
			return comps, nil
		}
		if m.method == "CANCEL" {
			// without STATUS:CANCELLED it takes the attendees it names off the meeting (RFC 5546 section 3.2.5), and the
			// recipient is not one of them
			if slices.ContainsFunc(comps, func(c *ical.Component) bool { return !strings.EqualFold(propValue(c, "STATUS"), "CANCELLED") }) {
				return nil, errNoAuthority
			}
		} else if comps = inCopy(old, comps); len(comps) == 0 {
			return nil, errNoAuthority
		}
	}
	if old == nil {
		return comps, nil
	}
	if comps = notOlder(old, comps, unverified); len(comps) == 0 {
		return nil, errOlder
	}
	return comps, nil
}

// inCopy leaves out of a REQUEST that does not name the mailbox what the copy does not have: an occurrence taken out of
// the series, and, for someone who has single occurrences only, the series and the other occurrences.
func inCopy(old *ical.Component, comps []*ical.Component) []*ical.Component {
	have := partsOf(old)
	if have.master != nil && slices.ContainsFunc(comps, func(c *ical.Component) bool { return c.Prop("RECURRENCE-ID") == nil }) {
		return comps
	}
	var out []*ical.Component
	for _, c := range comps {
		rid := c.Prop("RECURRENCE-ID")
		if rid == nil {
			continue
		}
		key := instanceKey(rid, have.zones)
		if have.instances[key] != nil || have.master != nil && !have.excluded[key] {
			out = append(out, c)
		}
	}
	return out
}

// notOlder leaves out what is older than the same part of the copy. A message about the series is judged by the series;
// an instance by the copy's version of it, else by the series. What unproven mail placed does not hold back a proven
// message, or a made-up SEQUENCE would keep the organizer's own mail out.
func notOlder(old *ical.Component, comps []*ical.Component, unverified bool) []*ical.Component {
	have := partsOf(old)
	counts := func(part *ical.Component) bool {
		return part != nil && (unverified || part.Prop(unverifiedProp) == nil)
	}
	older := func(c, part *ical.Component) bool {
		return counts(part) && revisionOf(c).olderThan(revisionOf(part))
	}
	for _, c := range comps {
		if c.Prop("RECURRENCE-ID") != nil {
			continue
		}
		if older(c, have.master) {
			return nil
		}
		if have.master == nil {
			for _, part := range have.instances {
				if older(c, part) {
					return nil
				}
			}
		}
		return comps
	}
	var out []*ical.Component
	for _, c := range comps {
		key := instanceKey(c.Prop("RECURRENCE-ID"), have.zones)
		part := have.instances[key]
		if part == nil {
			part = have.master
			// cancelled before: cancelCopy gave the series the cancellation's DTSTAMP, and only a message that is not
			// from before it brings the occurrence back, whatever its SEQUENCE
			if have.excluded[key] && counts(part) && revisionOf(c).stamp < revisionOf(part).stamp {
				continue
			}
		}
		if !older(c, part) {
			out = append(out, c)
		}
	}
	return out
}

// withComps is the message msg with comps as its events, to-dos or journals; msg is not changed (the delivery offers
// one reading of a mail to each of its recipients).
func withComps(msg *ical.Component, comps []*ical.Component) *ical.Component {
	out := &ical.Component{Name: msg.Name, Props: msg.Props}
	for _, ch := range msg.Children {
		if !instanceComp(ch.Name) {
			out.Children = append(out.Children, ch)
		}
	}
	out.Children = append(out.Children, comps...)
	return out
}

// keepNewer is next, an update of the series, with the occurrences of the copy old that were changed after it was
// written: an update of the series that arrives late does not undo them.
func keepNewer(old, next *ical.Component, unverified bool) *ical.Component {
	have, upd := partsOf(old), partsOf(next)
	keep := &ical.Component{Name: "VCALENDAR", Children: slices.Clone(old.ChildrenNamed("VTIMEZONE"))}
	kept := false
	for _, c := range schedComps(old) {
		rid := c.Prop("RECURRENCE-ID")
		if rid == nil || !unverified && c.Prop(unverifiedProp) != nil {
			continue
		}
		part := upd.instances[instanceKey(rid, have.zones)]
		if part == nil {
			part = upd.master
		}
		mine, its := revisionOf(c), revisionOf(part)
		if mine.seq >= its.seq && mine.stamp > its.stamp {
			keep.Children = append(keep.Children, c)
			kept = true
		}
	}
	if !kept {
		return next
	}
	return mergeInstances(next, keep)
}
