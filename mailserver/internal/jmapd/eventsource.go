package jmapd

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The event source for push (M4.6; RFC 8620, 7.3): GET /jmap/eventsource?types=…&closeafter=…&ping=… keeps a
// text/event-stream open and sends a "state" event (a StateChange object) whenever the state of a type the client
// asked for changes, and a "ping" event when nothing was sent for the ping interval.
//
//   - The store tells the server of every change of a mailbox (store.Store.OnChange); submissions tell it of
//     theirs. A change wakes the account's connections, which compare the states with the ones they sent last
//     and send only those that differ. Several changes in a moment become one event.
//   - types is "*" or a comma list of Mailbox, Email, Thread, EmailSubmission and Identity, and AddressBook and
//     ContactCard with the contacts capability (M7.8; the address book storage tells of its changes like the mail
//     store), Note (notes.go, the digest of the notes), and Calendar, CalendarEvent, ParticipantIdentity and
//     CalendarEventNotification with the calendars capability (M7.9, calendars.go), and Todo and TodoComment with
//     the todos capability (todos.go); other names are left out. closeafter=state ends the stream after the first
//     state event (long polling); the default is "no".
//   - ping is in seconds: 0 for none, otherwise at least minPing and at most maxPing.
//   - No event is sent on connect: a client fetches its changes after opening the stream, and every change from
//     then on is sent.
//   - At most maxEventSourcesPerAccount streams per account and maxEventSources in all; a stream ends after
//     maxEventSourceTime (the client opens it again) and when the server shuts down.

const (
	maxEventSourcesPerAccount = 8
	maxEventSources           = 10000
	minPing                   = 10
	maxPing                   = 3600
	maxEventSourceTime        = time.Hour
	eventWriteTime            = 30 * time.Second
)

var pushTypes = []string{"Mailbox", "Email", "Thread", "EmailSubmission", "Identity", "AddressBook", "ContactCard", "Note", "Calendar", "CalendarEvent", "ParticipantIdentity", "CalendarEventNotification", "SieveScript", "VacationResponse", "Todo", "TodoComment", "Label"}

// hub wakes the event sources of an account.
type hub struct {
	mu    sync.Mutex
	conns map[store.Mailbox]map[chan struct{}]bool
	total int
	// watching: the streams that also wake when another mailbox changes, one shared with their account (M8.2c),
	// by that mailbox; watched is the same by stream
	watching map[store.Mailbox]map[chan struct{}]bool
	watched  map[chan struct{}][]store.Mailbox
	// onSignal is told of every change too: the push dispatcher (push.go), set by SetPush before serving.
	onSignal func(store.Mailbox)
}

func newHub() *hub {
	return &hub{conns: map[store.Mailbox]map[chan struct{}]bool{}, watching: map[store.Mailbox]map[chan struct{}]bool{},
		watched: map[chan struct{}][]store.Mailbox{}}
}

// signal wakes the account's streams and those watching it, and tells the push dispatcher. It never blocks: a
// stream already woken stays woken.
func (h *hub) signal(mb store.Mailbox) {
	if h.onSignal != nil {
		h.onSignal(mb)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, set := range []map[chan struct{}]bool{h.conns[mb], h.watching[mb]} {
		for ch := range set {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

// watch makes a stream wake when one of mbs changes too, in place of the mailboxes it watched before.
func (h *hub) watch(ch chan struct{}, mbs []store.Mailbox) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unwatch(ch)
	if len(mbs) == 0 {
		return
	}
	for _, mb := range mbs {
		if h.watching[mb] == nil {
			h.watching[mb] = map[chan struct{}]bool{}
		}
		h.watching[mb][ch] = true
	}
	h.watched[ch] = mbs
}

// unwatch drops what a stream watches; h.mu is held.
func (h *hub) unwatch(ch chan struct{}) {
	for _, mb := range h.watched[ch] {
		delete(h.watching[mb], ch)
		if len(h.watching[mb]) == 0 {
			delete(h.watching, mb)
		}
	}
	delete(h.watched, ch)
}

// join adds a stream, or answers which limit stops it.
func (h *hub) join(mb store.Mailbox) (chan struct{}, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.total >= maxEventSources:
		return nil, "the server's"
	case len(h.conns[mb]) >= maxEventSourcesPerAccount:
		return nil, "this account's"
	}
	ch := make(chan struct{}, 1)
	if h.conns[mb] == nil {
		h.conns[mb] = map[chan struct{}]bool{}
	}
	h.conns[mb][ch] = true
	h.total++
	return ch, ""
}

func (h *hub) leave(mb store.Mailbox, ch chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unwatch(ch)
	if h.conns[mb][ch] {
		delete(h.conns[mb], ch)
		h.total--
	}
	if len(h.conns[mb]) == 0 {
		delete(h.conns, mb)
	}
}

// accountStates are the states of the types a stream or a push subscription watches, by account: the session's
// own, and each shared account's (shared.go) with its Mailbox, Email and Thread state, and with the submission
// capability its EmailSubmission and Identity states.
type accountStates map[string]map[string]string

func (s *Server) pushStates(acc Account, types []string) accountStates {
	out := accountStates{accountID(acc.Mailbox): s.ownPushStates(acc, types)}
	for _, l := range s.linkedMailAccounts(acc) { // a linked account's mail: Mailbox, Email and Thread
		m := s.linkedAccount(acc, accountID(l.Store))
		if m == nil {
			continue
		}
		st := map[string]string{}
		for _, t := range types {
			if t == "Mailbox" || t == "Email" || t == "Thread" {
				st[t] = m.state()
			}
		}
		out[m.id] = st
	}
	for _, m := range s.sharedAccounts(acc) {
		st := map[string]string{}
		var mail string
		for _, t := range types {
			switch t {
			case "Mailbox", "Email", "Thread":
				if mail == "" {
					mail = m.state()
				}
				st[t] = mail
			case "EmailSubmission":
				if m.mayAny(acl.Post) {
					st[t] = s.submissions.state(sharedSubKey(acc.Mailbox, m.owner.Mailbox))
				}
			case "Identity":
				if m.mayAny(acl.Post) {
					st[t] = s.identityState(acc)
				}
			case "Label": // the shared mailbox's own label list (labels.go)
				if ls := s.labelStateOf(m.owner.Mailbox); ls != "" {
					st[t] = ls
				}
			}
		}
		if len(st) > 0 {
			out[m.id] = st
		}
	}
	return out
}

// changedStates are the states of now that differ from last, by account; empty when none does.
func changedStates(last, now accountStates) map[string]any {
	out := map[string]any{}
	for id, st := range now {
		changed := map[string]string{}
		for t, v := range st {
			if last[id][t] != v || last[id] == nil {
				changed[t] = v
			}
		}
		if len(changed) > 0 {
			out[id] = changed
		}
	}
	return out
}

// sharedOwners are the mailboxes whose changes a stream of acc wakes for, besides its own: those shared with it.
func (s *Server) sharedOwners(acc Account) []store.Mailbox {
	var out []store.Mailbox
	for _, l := range s.linkedMailAccounts(acc) { // the linked accounts' mail (linkedmail.go)
		out = append(out, l.Store)
	}
	if s.sharing == nil {
		return out
	}
	for _, p := range s.sharing.Owners(acc.Mailbox) {
		out = append(out, p.Mailbox)
	}
	return out
}

// ownPushStates are the states of the types watched in the session's own account.
func (s *Server) ownPushStates(acc Account, types []string) map[string]string {
	out := map[string]string{}
	var mailState string
	if s.store != nil {
		if h, err := s.store.Open(acc.Mailbox); err == nil {
			mailState = h.State()
		}
	}
	var bookState, cardState string
	if s.contacts != nil && (slices.Contains(types, "AddressBook") || slices.Contains(types, "ContactCard")) {
		bookState, cardState = s.contacts.Storage().States(acc.Mailbox)
	}
	var calState, eventState string
	if s.calendars != nil && (slices.Contains(types, "Calendar") || slices.Contains(types, "CalendarEvent")) {
		calState, eventState = s.calendars.Storage().States(acc.Mailbox)
	}
	if s.store != nil && slices.Contains(types, "Note") {
		if h, err := s.store.Open(acc.Mailbox); err == nil {
			out["Note"] = s.loadNotes(h).state
		}
	}
	for _, t := range types {
		switch t {
		case "AddressBook", "ContactCard":
			if s.contacts != nil {
				out[t] = map[string]string{"AddressBook": bookState, "ContactCard": cardState}[t]
			}
		case "Calendar", "CalendarEvent", "ParticipantIdentity", "CalendarEventNotification":
			if s.calendars != nil {
				out[t] = map[string]string{"Calendar": calState, "CalendarEvent": eventState, "ParticipantIdentity": participantIdentityState(acc), "CalendarEventNotification": notificationState}[t]
			}
		case "Todo":
			if s.calendars == nil {
				continue
			}
			st, err := s.calendars.TodoState(caldav.Account{Address: acc.Address, Mailbox: acc.Mailbox})
			if err != nil {
				s.log.Warn("jmap push: the todos could not be read", "account", accountID(acc.Mailbox), "error", err.Error())
				continue
			}
			out[t] = st
		case "TodoComment":
			if s.calendars != nil {
				out[t] = s.calendars.Storage().CommentState(acc.Mailbox)
			}
		case "Mailbox", "Email", "Thread":
			if mailState != "" {
				out[t] = mailState
			}
		case "EmailSubmission":
			out[t] = s.submissions.state(acc.Mailbox)
		case "Identity":
			out[t] = s.identityState(acc)
		case "SieveScript":
			if st := s.sieveStateOf(acc); st != "" {
				out[t] = st
			}
		case "VacationResponse":
			if st := s.vacationStateOf(acc); st != "" {
				out[t] = st
			}
		case "Label":
			if st := s.labelStateOf(acc.Mailbox); st != "" {
				out[t] = st
			}
		}
	}
	return out
}

func (s *Server) eventSource(w http.ResponseWriter, r *http.Request, acc Account) {
	q := r.URL.Query()
	types := pushTypes
	if v := q.Get("types"); v != "*" {
		types = nil
		for _, t := range strings.Split(v, ",") {
			if slices.Contains(pushTypes, t) && !slices.Contains(types, t) {
				types = append(types, t)
			}
		}
	}
	closeAfter := q.Get("closeafter")
	if closeAfter == "" {
		closeAfter = "no"
	}
	ping, err := strconv.Atoi(q.Get("ping"))
	if q.Get("ping") == "" {
		ping, err = 0, nil
	}
	if err != nil || ping < 0 || closeAfter != "state" && closeAfter != "no" {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"type": "about:blank", "status": 400, "detail": "closeafter is state or no, and ping a number of seconds."})
		return
	}
	if ping > 0 {
		ping = min(max(ping, s.minPing), maxPing)
	}
	wake, full := s.hub.join(acc.Mailbox)
	if wake == nil {
		w.Header().Set("Retry-After", "60")
		s.writeJSON(w, http.StatusTooManyRequests, map[string]any{"type": "about:blank", "status": 429, "detail": "Too many event streams are open (" + full + " limit)."})
		return
	}
	defer s.hub.leave(acc.Mailbox, wake)
	s.hub.watch(wake, s.sharedOwners(acc))
	// the stream is an open session: a change in the control plane's feed that revokes its login ends it (#1548 S5)
	revoked := make(chan struct{})
	if s.open != nil {
		selector := ""
		if _, pass, ok := r.BasicAuth(); ok {
			selector = sessions.Selector(pass)
		}
		remove := s.open.Add(sessions.Info{Mailbox: acc.Mailbox, Address: strings.ToLower(acc.Address), Protocol: "jmap", Selector: selector, LoginAt: time.Now()}, func() { close(revoked) })
		defer remove()
	}

	rc := http.NewResponseController(w)
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Accel-Buffering", "no") // a proxy must pass each event on at once
	w.WriteHeader(http.StatusOK)
	send := func(event string, data any) bool {
		body, _ := json.Marshal(data)
		_ = rc.SetWriteDeadline(time.Now().Add(eventWriteTime))
		_, err := w.Write([]byte("event: " + event + "\ndata: " + string(body) + "\n\n"))
		if err == nil {
			err = rc.Flush()
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return err == nil
	}
	last := s.pushStates(acc, types) // taken before the headers go out, so no change after them is missed
	if rc.Flush() != nil {
		return
	}
	var pinger <-chan time.Time
	var ticker *time.Ticker
	if ping > 0 {
		ticker = time.NewTicker(time.Duration(ping) * time.Second)
		defer ticker.Stop()
		pinger = ticker.C
	}
	end := time.NewTimer(maxEventSourceTime)
	defer end.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-revoked:
			return
		case <-end.C:
			return
		case <-pinger:
			s.hub.watch(wake, s.sharedOwners(acc)) // a mailbox shared with the account since, or no longer
			if !send("ping", map[string]any{"interval": ping}) {
				return
			}
		case <-wake:
			s.hub.watch(wake, s.sharedOwners(acc))
			now := s.pushStates(acc, types)
			changed := changedStates(last, now)
			if len(changed) == 0 {
				continue
			}
			last = now
			if !send("state", map[string]any{"@type": "StateChange", "changed": changed}) {
				return
			}
			if closeAfter == "state" {
				return
			}
			if ticker != nil {
				ticker.Reset(time.Duration(ping) * time.Second) // a ping is due only after a quiet interval
			}
		}
	}
}
