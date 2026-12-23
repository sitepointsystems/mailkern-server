// Package trace is the mail trace's Go side (docs/MAILSERVER.md, section 3): the events mk-mail records about
// each connection and message, and the journal they are written to first, spool/trace/, before a shipper posts
// them to the control plane (M1.13).
//
// An event belongs to one trace id (package traceid): the connection's for what happens before MAIL FROM and
// the message's after it. Its seq orders it within the trace and, with the trace id, makes it unique, so a
// shipped batch can be posted again without doubling anything. The session numbers its events from 1; the
// delivery numbers its own from DeliverySeq, from the recipient's place in the spool entry, so an entry
// delivered again after a crash records the same seq again.
//
// No event ever carries the message body. The one address of mail_from, rcpt and auth is kept apart from the
// data, in Address, so the control plane can store it only as a keyed hash and encrypted (section 3, the
// schema); nothing else in the data is an address.
package trace

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// The events of section 3 that mk-mail records today.
const (
	Connected      = "connected"       // remote_ip, remote_port, listener, tls
	TLS            = "tls"             // version, cipher, sni
	Helo           = "helo"            // name, esmtp, is_ip_literal, fqdn, our_name, matches_rdns
	Auth           = "auth"            // mechanism, result; Address and Tenant when it succeeded
	MailFrom       = "mail_from"       // Address (empty for the null sender), null, body, declared_size
	SPF            = "spf"             // result, identity, domain, mechanism, lookups, void_lookups
	Rcpt           = "rcpt"            // Address, code, status, reason
	DataReceived   = "data_received"   // size
	DKIM           = "dkim"            // signatures: domain, selector, algorithm, result, reason
	DMARC          = "dmarc"           // results: from_domain, policy, alignment, result, disposition, published
	SpamVerdict    = "spam_verdict"    // score, rules, thresholds, outcome; message_id, header_fields, defects
	VirusVerdict   = "virus_verdict"   // scanner, engine, signatures, result, names or reason, bytes, took_ms, outcome, direction
	Accepted       = "accepted"        // code, status, reason
	Rejected       = "rejected"        // code, status, reason
	Stored         = "stored"          // Tenant, mailbox, folder, uid, blob_size, verdict (M1.11 part 2), via (catch_all, #1705)
	Quarantined    = "quarantined"     // Tenant, mailbox, blob, blob_size, verdict, reason (spam or virus), names (of the virus)
	Submitted      = "submitted"       // account's Tenant, size, local and outbound recipient counts
	OutboundHanded = "outbound_handed" // recipients
	// Discarded is a copy that was not delivered and never will be (#1570): Tenant, mailbox, reason (mailbox_erased:
	// the mailbox was erased after the message was accepted for it).
	Discarded = "discarded"
	// Bounced is a copy that waited past its deadline in the spool and will not be delivered (#1547): Tenant and
	// mailbox when it has one, status (5.2.2, 5.1.1 or 5.2.1), reason (mailbox_full, unknown_recipient,
	// tenant_suspended, #1776), sent (local, outbound or none) and why when none.
	Bounced = "bounced"
	// FlaggedSpam and FlaggedHam are a user's Junk and Not-junk actions (M6.2, the learning filter's training
	// signal): Tenant, mailbox, from, to, via, protocol, and message_trace_id when the action's trace is not the
	// message's own.
	FlaggedSpam = "flagged_spam"
	FlaggedHam  = "flagged_ham"
	// RDNS is the client's reverse DNS on port 25 (#1554), written when the lookups end: result (pass, mismatch,
	// none, temperror), name, names_checked, ms.
	RDNS = "rdns"
	// DNSBL is the blocklists' answers about a port 25 client (#1554): zones (zone, listed, codes, ms, error), action
	// (none, log, score, reject).
	DNSBL = "dnsbl"
	// OutboundSpooled is a submitted message whose outside part waits in the outbound spool, because the sending path
	// did not answer (#1553): recipients. Once handed over later the trace gets outbound_handed with spooled: true;
	// refused then, outbound_refused_later (status, code); past its age, outbound_expired (recipients).
	OutboundSpooled      = "outbound_spooled"
	OutboundRefusedLater = "outbound_refused_later"
	OutboundExpired      = "outbound_expired"
	// ForwardQueued is a copy that waits to be sent to its mailbox's outside address (#1755): Tenant, Address (the
	// outside address), domain, size. ForwardSent: domain, host (the mail server), tls, code, status, attempts, waited_s.
	// ForwardWaiting, after each try that did not send it: domain, host, code, status, reason, attempts, next_at.
	// ForwardFailed, never sent: domain, host, code, status, reason, attempts. ForwardSkipped: domain, reason
	// (own_address, already_delivered, too_many_hops, not_allowed).
	ForwardQueued  = "forward_queued"
	ForwardSent    = "forward_sent"
	ForwardWaiting = "forward_waiting"
	ForwardFailed  = "forward_failed"
	ForwardSkipped = "forward_skipped"
)

// OutboundSeq is the seq of the outbound spool's last word on a message (#1553): one event, the same on a repeat
// after a crash. It sits above the delivery's recipients and below a release's 2^21.
const OutboundSeq = DeliverySeq + 1<<19

// The seqs of a forward's events (#1755), from ForwardSeqBase and below OutboundSeq: forwardSlots for each recipient's
// place in the envelope, the first for how it began, the last for how it ended, and those between for its tries.
const (
	ForwardSeqBase = DeliverySeq + 1<<18
	forwardSlots   = 256
	maxForwardRcpt = 1<<18/forwardSlots - 1
	// ForwardEnd is the slot of the last word on a forward.
	ForwardEnd = forwardSlots - 1
)

// ForwardSeq is the seq of a forward's event: slot 0 when it is queued (or is not), n after its n-th try, ForwardEnd
// when it is over. An event told again after a crash has the same seq. It is 0, no seq, for a place past the most
// recipients a message can have.
func ForwardSeq(rcpt, slot int) uint32 {
	if rcpt < 0 || rcpt > maxForwardRcpt {
		return 0
	}
	return uint32(ForwardSeqBase + rcpt*forwardSlots + min(max(slot, 0), ForwardEnd))
}

var known = map[string]bool{
	Connected: true, TLS: true, Helo: true, Auth: true, MailFrom: true, SPF: true, Rcpt: true, DataReceived: true,
	DKIM: true, DMARC: true, SpamVerdict: true, Accepted: true, Rejected: true, Stored: true, Quarantined: true,
	Submitted: true, OutboundHanded: true, FlaggedSpam: true, FlaggedHam: true, VirusVerdict: true, Discarded: true,
	Bounced: true, RDNS: true, DNSBL: true, OutboundSpooled: true, OutboundRefusedLater: true, OutboundExpired: true,
	ForwardQueued: true, ForwardSent: true, ForwardWaiting: true, ForwardFailed: true, ForwardSkipped: true,
}

// FlagSeqBase is the first seq of the users' Junk and Not-junk actions in a message's trace (M6.2), above the
// delivery's (DeliverySeq, 2^20) and a release's (2^21, the control plane's).
const FlagSeqBase = 1 << 22

// flagEpoch is where FlagSeq counts seconds from: 2026-01-01 UTC.
const flagEpoch = 1767225600

// FlagSeq is the seq of a Junk (spam) or Not-junk action at a time in a message's trace: FlagSeqBase plus two
// numbers a second since 2026-01-01, the second one for ham. Actions in different seconds never share a seq, so
// a batch posted again doubles nothing; two actions of one kind on one message in one second are one event. It
// runs to the year 2094; past that, and before 2026, it gives 0, no seq.
func FlagSeq(at time.Time, spam bool) uint32 {
	s := at.Unix() - flagEpoch
	if s < 0 || s > (1<<32-1-FlagSeqBase)/2 {
		return 0
	}
	seq := uint32(FlagSeqBase + 2*s)
	if !spam {
		seq++
	}
	return seq
}

// Known reports whether name is an event this package records.
func Known(name string) bool { return known[name] }

// DeliverySeq is the first seq of the delivery's events in a message's trace; the session's stay below it.
const DeliverySeq = 1 << 20

// Limits of one event.
const (
	MaxEventBytes = 16 << 10 // one event as written, with its line end; bigger data is replaced by a note
	maxAddress    = 320
	maxTenant     = 64
)

// Event is one event as recorded.
type Event struct {
	TraceID string
	Seq     uint32
	At      time.Time
	Name    string
	// Tenant is the tenant's id when the event is about one (stored, quarantined, a login).
	Tenant string
	// Address is the event's one address, in clear only in the journal on this host.
	Address string
	// Data are the event's fields; they must encode as a JSON object.
	Data map[string]any
}

// Entry is one event as read back from the journal.
type Entry struct {
	TraceID string          `json:"trace_id"`
	Seq     uint32          `json:"seq"`
	At      time.Time       `json:"at"`
	Name    string          `json:"event"`
	Tenant  string          `json:"tenant,omitempty"`
	Address string          `json:"address,omitempty"`
	Data    json.RawMessage `json:"data"`
}

// Recorder takes events. Record never blocks and never fails: an event that cannot be kept is counted and
// dropped, because mail never waits for its trace.
type Recorder interface {
	Record(e Event)
}

// Discard records nothing.
type Discard struct{}

func (Discard) Record(Event) {}

// Memory keeps the events it is given, for tests; it is safe for concurrent use.
type Memory struct {
	mu     sync.Mutex
	events []Event
}

func (m *Memory) Record(e Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, e)
}

// Events returns the events of trace id (all when id is ""), in the order recorded.
func (m *Memory) Events(id string) []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Event
	for _, e := range m.events {
		if id == "" || e.TraceID == id {
			out = append(out, e)
		}
	}
	return out
}

// Names returns the names of trace id's events, in order, for tests to compare.
func (m *Memory) Names(id string) []string {
	var out []string
	for _, e := range m.Events(id) {
		out = append(out, e.Name)
	}
	return out
}

// Trace numbers the events of one trace id from 1. Its methods are safe for concurrent use; a nil *Trace or
// one without a Recorder records nothing.
type Trace struct {
	id  string
	r   Recorder
	seq atomic.Uint32
	now func() time.Time
}

// Start returns the trace of id, recording into r.
func Start(r Recorder, id string) *Trace {
	return &Trace{id: id, r: r, now: time.Now}
}

// ID is the trace's id ("" for a nil Trace).
func (t *Trace) ID() string {
	if t == nil {
		return ""
	}
	return t.id
}

// Add records the next event of the trace.
func (t *Trace) Add(name, tenant, address string, data map[string]any) {
	if t == nil || t.r == nil {
		return
	}
	seq := t.seq.Add(1)
	if seq >= DeliverySeq {
		return // a session never gets near this; past it, the delivery's numbers would be taken
	}
	t.r.Record(Event{TraceID: t.id, Seq: seq, At: t.now().UTC(), Name: name, Tenant: tenant, Address: address, Data: data})
}

var (
	errEvent = errors.New("trace: not a valid event")
	errData  = errors.New("trace: the data is not a JSON object")
)

// encode writes e as one line of JSON with its line end. Data too big for MaxEventBytes is replaced by
// {"truncated":true,"bytes":n}, so the event's place in the trace stays.
func encode(e Event) ([]byte, error) {
	if err := checkFields(e.TraceID, e.Seq, e.At, e.Name, e.Tenant, e.Address); err != nil {
		return nil, err
	}
	data := e.Data
	if data == nil {
		data = map[string]any{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	line, err := json.Marshal(Entry{TraceID: e.TraceID, Seq: e.Seq, At: e.At.UTC(), Name: e.Name, Tenant: e.Tenant, Address: e.Address, Data: raw})
	if err != nil {
		return nil, err
	}
	if len(line)+1 > MaxEventBytes {
		raw, _ = json.Marshal(map[string]any{"truncated": true, "bytes": len(raw)})
		if line, err = json.Marshal(Entry{TraceID: e.TraceID, Seq: e.Seq, At: e.At.UTC(), Name: e.Name, Tenant: e.Tenant, Address: e.Address, Data: raw}); err != nil {
			return nil, err
		}
		if len(line)+1 > MaxEventBytes {
			return nil, errEvent
		}
	}
	return append(line, '\n'), nil
}

// checkFields holds every event, written or read, to the same rules.
func checkFields(id string, seq uint32, at time.Time, name, tenant, address string) error {
	switch {
	case !traceid.Valid(id), seq == 0, !known[name], at.IsZero(), at.Year() < 2000 || at.Year() > 9999,
		len(tenant) > maxTenant, !token(tenant), len(address) > maxAddress, !token(address):
		return errEvent
	}
	return nil
}

// token: printable ASCII without spaces, quotes, angle brackets or backslashes (empty is fine).
func token(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c > '~' || strings.IndexByte(`"<>\`, c) >= 0 {
			return false
		}
	}
	return true
}
