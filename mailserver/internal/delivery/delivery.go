// Package delivery moves accepted messages from the inbound spool into mailboxes (docs/MAILSERVER.md, section
// 2, "Delivery and atomicity", steps 3 and 4, and "After a crash").
//
// One worker takes the spool's entries, oldest first. For each recipient it finds the mailbox, prepends our
// Return-Path and Received fields (with the trace id) and writes the message into the store, which makes the
// copy durable before it returns. Only when every recipient has its copy is the spool entry removed. After a
// crash the spool is replayed and the worker starts again from its entries: a recipient that already has its
// copy is skipped (its blob id is derived from the spool id and the mailbox), so nothing is delivered twice and
// nothing acknowledged is lost.
//
// Before a copy for the Inbox is filed, the mailbox's mail rules (its active Sieve script, work item #835) choose
// its folders, flags and forwards within the tenant (rules.go); a rule that fails files it into the Inbox. Once it
// is filed, a mailbox whose vacation response is on answers its sender (vacation.go, work item #836). A mailbox that
// also sends its mail to an outside address has that forward queued before all this (outside.go, work item #1755).
//
// An entry that cannot be delivered now (a recipient the mailbox file no longer has, a store error, a message
// whose bytes no longer match the SHA-256 in its envelope) stays in the spool and is tried again later, with a
// growing pause. The spool's age alarm reports it. A copy that waits because its mailbox is full, or whose address
// is no longer known, expires after three days and its sender gets a bounce (bounce.go, #1547); a copy for a
// suspended tenant's mailbox is held for the suspension and expires after thirty days (#1776); a store error, a
// damaged spool file or a recipient that cannot be looked up now (the control plane away, #1773) never bounces.
package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/imip"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/reportin"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// Spool is what the worker needs of the inbound spool.
type Spool interface {
	Pending() []string
	Read(id string) (spool.Envelope, io.ReadSeekCloser, error)
	Remove(id string) error
	Notify() <-chan struct{}
	// the bounce after three days (bounce.go, #1547)
	ReadBounce(id string) (spool.Bounce, bool, error)
	WriteBounce(id string, b spool.Bounce) error
	BounceSince() time.Time
}

// Resolver maps a spool recipient to its mailbox: the mailbox file now, the control plane later.
type Resolver interface {
	Resolve(recipient string) (store.Mailbox, bool)
}

// QuarantineCaps is what a Resolver may also tell (#1549): the tenant's quarantine cap in bytes, 0 for none. Above
// 1.5 times it (the backstop: the control plane evicts above the cap itself), a spam copy that would be held is filed
// into Junk instead, and its stored event says reason quarantine_full. A virus copy is never filed into Junk.
type QuarantineCaps interface {
	QuarantineCap(tenant string) int64
}

// QuarantineFull reports whether the tenant's held total has reached the backstop of its cap (#1549): 1.5 times it.
// No cap, or a total that cannot be counted, is not full.
func QuarantineFull(st *store.Store, tenant string, capBytes int64) bool {
	if capBytes <= 0 {
		return false
	}
	held, err := st.HeldBytes(tenant)
	return err == nil && held >= capBytes+capBytes/2
}

// Pauses between attempts at an entry that could not be delivered: the first, doubled each time, at most the
// last.
const (
	firstRetry = time.Minute
	maxRetry   = 30 * time.Minute
	// rescan is how often the worker looks at the spool without a signal, for entries whose pause has passed.
	rescan    = 30 * time.Second
	maxHost   = 255
	errPrefix = "delivery: "
)

var (
	errUnresolved = errors.New(errPrefix + "a recipient has no mailbox")
	errCorrupt    = errors.New(errPrefix + "the spooled message does not match its envelope")
	// errLookup is a lookup without an answer (#1773): temporary, and never a reason to expire a copy
	errLookup = errors.New(errPrefix + "an address cannot be looked up now")
)

// heldSuspended is the recipients of an entry whose tenant is suspended (#1776): their copies wait, up to
// SuspendedAfter.
type heldSuspended struct{ copies, of int }

func (h heldSuspended) Error() string {
	return fmt.Sprintf(errPrefix+"a recipient's tenant is suspended (%d of %d)", h.copies, h.of)
}

// Agent is the delivery worker.
type Agent struct {
	spool       Spool
	store       *store.Store
	resolver    Resolver
	hostname    string
	log         *slog.Logger
	now         func() time.Time
	tracer      trace.Recorder
	reports     ReportReader
	invitations Invitations
	vacation    VacationSender // the vacation replies (vacation.go)
	bounces     Bouncer        // the bounce after three days (bounce.go)
	outside     ForwardQueue   // the forwards to an outside address (outside.go)
	since       time.Time      // the spool's grace marker: deadlines count from it at the earliest

	mu          sync.Mutex
	bounceHour  time.Time
	bounceCount map[string]int // bounces sent outside this hour, by tenant
	bounced     uint64
	waiting     map[string]retry
	copies      uint64
	quarantined uint64
	entries     uint64
	deferrals   uint64
	lastError   string
	scripts     map[string]*sieve.Script // the mail rules compiled, by the SHA-256 of their text (rules.go)
}

type retry struct {
	attempts int
	next     time.Time
	lookup   bool // the last attempt had a lookup without an answer (#1773)
	held     int  // the copies held for a suspended tenant at the last attempt (#1776)
}

// New makes the worker. hostname is our name in the Received field.
func New(sp Spool, st *store.Store, r Resolver, hostname string, log *slog.Logger) (*Agent, error) {
	if sp == nil || st == nil || r == nil || log == nil {
		return nil, errors.New(errPrefix + "spool, store, resolver and logger are required")
	}
	if hostname == "" || len(hostname) > maxHost || strings.ContainsAny(hostname, " \t\r\n()<>;") || !printable(hostname) {
		return nil, errors.New(errPrefix + "the host name is empty or not printable ASCII")
	}
	return &Agent{spool: sp, store: st, resolver: r, hostname: hostname, log: log, now: time.Now, waiting: map[string]retry{}, scripts: map[string]*sieve.Script{},
		since: sp.BounceSince(), bounceCount: map[string]int{}}, nil
}

// SetTrace makes the agent record stored and quarantined in each message's trace (M1.12), numbered from
// trace.DeliverySeq by the recipient's place in the entry, so a delivery repeated after a crash records the same
// numbers again. Call it before Run.
func (a *Agent) SetTrace(r trace.Recorder) { a.tracer = r }

// ReportReader takes what a stored copy's DMARC or TLS report said (M6.5, package reportin): the report, or the
// refusal when it was beyond a limit.
type ReportReader interface {
	Offer(it reportin.Item, err error)
}

// SetReports makes the agent read the reports in the mail it stores into a mailbox (not quarantined), once a
// message, and offer each copy's to r. Call it before Run.
func (a *Agent) SetReports(r ReportReader) { a.reports = r }

// Invitations takes the calendar scheduling messages (iMIP, M7.5b) found in the mail the agent stores into an
// Inbox: the daemon makes it the CalDAV server's ReceiveMail.
type Invitations interface {
	Offer(inv Invitation)
}

// Invitation is one recipient's copy of a mail that carries an iTIP object.
type Invitation struct {
	Mailbox store.Mailbox
	// Recipient is the envelope recipient, lower case: the address the mail came to.
	Recipient string
	TraceID   string
	Message   *imip.Message
	// Trust is what the receiving checks said of the mail's From (imip.Judge).
	Trust imip.Trust
}

// SetInvitations makes the agent read the iTIP object of the mail it stores into an Inbox, once a message, and
// offer each such copy to i. Mail held in quarantine or put in Junk is never offered. Call it before Run.
func (a *Agent) SetInvitations(i Invitations) { a.invitations = i }

// maxReportMessage bounds the copy of a message that is read into memory when the spool's file cannot be read at
// an offset.
const maxReportMessage = 64 << 20

// readerAt gives the spooled message as an io.ReaderAt, reading it into memory when the file cannot be read at an
// offset and is at most max bytes; nil when it cannot be had.
func readerAt(msg io.ReadSeeker, env spool.Envelope, max int64) io.ReaderAt {
	if ra, ok := msg.(io.ReaderAt); ok {
		return ra
	}
	if env.Size > max {
		return nil
	}
	if _, err := msg.Seek(0, io.SeekStart); err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(msg, env.Size))
	if err != nil {
		return nil
	}
	return bytes.NewReader(data)
}

// readInvitation reads the iTIP object of a spooled message and judges its From; nil when it has none to apply.
func (a *Agent) readInvitation(msg io.ReadSeeker, env spool.Envelope) (*imip.Message, imip.Trust) {
	ra := readerAt(msg, env, imip.MaxMessage)
	if ra == nil {
		return nil, imip.TrustNone
	}
	m, err := imip.Read(ra, env.Size)
	var ref *imip.Refusal
	switch {
	case err == nil:
	case errors.As(err, &ref):
		a.log.Info("a calendar invitation was not taken", "trace_id", env.TraceID, "reason", ref.Reason)
		return nil, imip.TrustNone
	case !errors.Is(err, imip.ErrNone):
		a.log.Warn("a calendar invitation could not be read", "trace_id", env.TraceID, "error", err.Error())
		return nil, imip.TrustNone
	default:
		return nil, imip.TrustNone
	}
	var results []imip.DMARC
	if env.DMARC != nil {
		for _, r := range env.DMARC.Results {
			results = append(results, imip.DMARC{Domain: r.FromDomain, Result: r.Result})
		}
	}
	return m, imip.Judge(m.From, env.Auth, env.MailFrom, results)
}

// readReport reads the report in a spooled message, when its header says it is one. A message without one gives
// nil and nil; a report beyond a limit gives its *reportin.Refusal.
func (a *Agent) readReport(msg io.ReadSeeker, env spool.Envelope) (*reportin.Report, error) {
	ra := readerAt(msg, env, maxReportMessage)
	if ra == nil {
		return nil, nil
	}
	if !reportin.Looks(ra, env.Size) {
		return nil, nil
	}
	rep, err := reportin.Read(ra, env.Size)
	var ref *reportin.Refusal
	switch {
	case err == nil:
		return rep, nil
	case errors.As(err, &ref):
		return nil, err
	case !errors.Is(err, reportin.ErrNotAReport):
		a.log.Warn("a report could not be read", "trace_id", env.TraceID, "error", err.Error())
	}
	return nil, nil
}

func (a *Agent) traceEvent(env spool.Envelope, rcpt int, name string, mb store.Mailbox, data map[string]any) {
	if a.tracer == nil {
		return
	}
	data["mailbox"] = mb.ID
	a.tracer.Record(trace.Event{TraceID: env.TraceID, Seq: trace.DeliverySeq + uint32(rcpt), At: a.now().UTC(), Name: name, Tenant: mb.Tenant, Data: data})
}

// withLearned adds a copy's learning filter rule to its event (M6.2): the tenant's own opinion, kept off the shared
// spam_verdict event so no tenant sees another's.
func withLearned(env spool.Envelope, rcpt int, data map[string]any) map[string]any {
	if h, ok := env.LearnedOf(rcpt); ok {
		data["bayes"] = map[string]any{"rule": h.Rule, "score": h.Score.String()}
	}
	return data
}

// withReason adds why a copy is held to its quarantined event (V3): a virus, with the names, or spam. A copy that would
// be held for both is held for the virus.
func withReason(env spool.Envelope, rcpt int, data map[string]any) map[string]any {
	if env.HeldForVirus(rcpt) {
		data["reason"] = "virus"
		if len(env.Virus.Names) > 0 {
			data["names"] = env.Virus.Names
		}
	} else {
		data["reason"] = "spam"
	}
	return data
}

func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// Run delivers until ctx ends: at once, after every committed message, and every 30 s.
func (a *Agent) Run(ctx context.Context) {
	t := time.NewTicker(rescan)
	defer t.Stop()
	a.countOverdue()
	for {
		a.RunOnce()
		select {
		case <-ctx.Done():
			return
		case <-a.spool.Notify():
		case <-t.C:
		}
	}
}

// RunOnce tries every entry whose pause has passed and returns how many it delivered completely.
func (a *Agent) RunOnce() int {
	done := 0
	pending := a.spool.Pending()
	now := a.now()
	a.mu.Lock()
	live := make(map[string]bool, len(pending))
	for _, id := range pending {
		live[id] = true
	}
	for id := range a.waiting {
		if !live[id] {
			delete(a.waiting, id) // removed by someone else, or dropped by a replay
		}
	}
	a.mu.Unlock()
	for _, id := range pending {
		a.mu.Lock()
		r, waiting := a.waiting[id]
		a.mu.Unlock()
		if waiting && now.Before(r.next) {
			continue
		}
		if err := a.deliver(id); err != nil {
			a.postpone(id, r, err)
			continue
		}
		a.mu.Lock()
		delete(a.waiting, id)
		a.entries++
		a.mu.Unlock()
		done++
	}
	return done
}

func (a *Agent) postpone(id string, r retry, err error) {
	r.attempts++
	pause := firstRetry << min(r.attempts-1, 5)
	r.next = a.now().Add(min(pause, maxRetry))
	r.lookup = errors.Is(err, errLookup)
	var held heldSuspended
	_ = errors.As(err, &held)
	r.held = held.copies
	a.mu.Lock()
	a.waiting[id] = r
	a.deferrals++
	a.lastError = err.Error()
	a.mu.Unlock()
	a.log.Warn("delivery deferred", "spool_id", id, "attempts", r.attempts, "retry_in", min(pause, maxRetry).String(), "error", err.Error())
}

// deliver copies one entry to each recipient's mailbox and then removes it from the spool.
func (a *Agent) deliver(id string) error {
	env, msg, err := a.spool.Read(id)
	if err != nil {
		return err
	}
	defer msg.Close()
	bounce, hasBounce, err := a.spool.ReadBounce(id)
	if err != nil {
		return err
	}
	type target struct {
		rcpt  string
		index int // in env.Recipients: the trace's seq, the same on every attempt
		mb    store.Mailbox
		ref   string // the copy's spool reference: the entry's id, or a catch-all copy's own (catchall.go)
		via   string // viaCatchAll for a catch-all copy, or ""
	}
	var targets []target
	var (
		reportRead bool
		report     *reportin.Report
		reportErr  error
		invRead    bool
		invitation *imip.Message
		trust      imip.Trust
	)
	seen := map[store.Mailbox]bool{} // every mailbox the message is addressed to, for the rules' redirects
	copied := map[string]bool{}      // the copies planned, by mailbox and spool reference
	unresolved := 0
	var unknown []int // unresolved recipients, by index
	unanswered := 0   // recipients whose lookup got no answer (#1773): they wait, and never expire for it
	var held []int    // recipients whose tenant is suspended (#1776), by index
	for i, r := range env.Recipients {
		if hasBounce && bounce.Has(i) {
			continue // past its deadline: never delivered again (#1547)
		}
		mb, catchAll, ok, err := a.resolve(r)
		if err != nil {
			unanswered++
			continue
		}
		if suspended(mb, ok) {
			held = append(held, i)
			continue
		}
		if !ok {
			unresolved++
			unknown = append(unknown, i)
			continue
		}
		seen[mb] = true
		t := target{rcpt: r, index: i, mb: mb, ref: id}
		if catchAll { // one copy per original recipient (#1705)
			t.ref, t.via = catchAllRef(id, env.Recipients, i), viaCatchAll
		}
		if key := mb.Tenant + "\x00" + mb.ID + "\x00" + t.ref; !copied[key] { // two addresses of one mailbox: one copy
			copied[key] = true
			targets = append(targets, t)
		}
	}
	// one recipient's copies, its rules' forwards and its vacation reply; the first error ends that recipient only
	deliverOne := func(t target) error {
		blob := store.DeliveryBlobID(t.ref, t.mb)
		verdict := env.VerdictOf(t.index)
		if verdict == spool.VerdictQuarantine && !env.HeldForVirus(t.index) {
			// #1549: the tenant's quarantine past the backstop: a spam copy goes into Junk, as for tag
			if caps, ok := a.resolver.(QuarantineCaps); ok && QuarantineFull(a.store, t.mb.Tenant, caps.QuarantineCap(t.mb.Tenant)) {
				if held, err := a.store.Quarantined(t.mb, blob); err == nil && !held { // a repeat of one held before stays held
					verdict = spool.VerdictTag
					a.log.Warn("quarantine full: a held copy filed into Junk", "trace_id", env.TraceID, "spool_id", id, "tenant", t.mb.Tenant, "mailbox", t.mb.ID)
				}
			}
		}
		if verdict == spool.VerdictQuarantine {
			// held for the tenant, outside the mailbox and its quota (M1.11); a repeat finds it there
			prefix := Prefix(env, t.rcpt, a.hostname, a.addressed(t.rcpt, t.rcpt))
			body := &checked{r: msg, h: sha256.New(), size: env.Size, want: env.SHA256}
			made, err := a.store.Quarantine(t.mb, blob, prefix, body)
			if err != nil {
				return err
			}
			if made {
				a.traceEvent(env, t.index, trace.Quarantined, t.mb, withLearned(env, t.index, withReason(env, t.index, map[string]any{"blob": blob, "blob_size": int64(len(prefix)) + env.Size, "verdict": verdict})))
			}
			a.mu.Lock()
			a.quarantined++
			a.mu.Unlock()
			a.log.Info("message quarantined", "trace_id", env.TraceID, "spool_id", id, "tenant", t.mb.Tenant, "mailbox", t.mb.ID, "blob", blob)
			return nil
		}
		h, err := a.store.Open(t.mb)
		if err != nil {
			return err
		}
		if verdict == spool.VerdictAccept && t.via != viaCatchAll {
			// the forward first, then the copy: a crash in between leaves one of each (outside.go)
			if err := a.forwardOutside(env, msg, id, t.rcpt, t.index, t.mb); err != nil {
				return err
			}
		}
		inbox := folderFor(h, verdict)
		prefix := Prefix(env, t.rcpt, a.hostname, a.addressed(t.rcpt, t.rcpt))
		// the mailbox's rules decide where its copy goes (rules.go); without any it is the Inbox, or Junk
		p := a.rules(env, msg, t.rcpt, t.mb, h, inbox, verdict, prefix, seen, true)
		if len(p.actions) > 0 {
			a.log.Info("mail rules applied", "trace_id", env.TraceID, "spool_id", id, "tenant", t.mb.Tenant, "mailbox", t.mb.ID, "actions", strings.Join(p.actions, ","), "copies", len(p.places), "forwards", len(p.forwards))
		}
		if len(p.places) == 0 && len(p.forwards) == 0 {
			a.log.Info("message discarded by a mail rule", "trace_id", env.TraceID, "spool_id", id, "tenant", t.mb.Tenant, "mailbox", t.mb.ID)
		}
		// a report is offered before the copy's record, so a crash in between offers it again with the copy (M6.5);
		// an invitation in Inbox mail goes into the calendar (M7.5b) the same way, and applying one twice changes
		// nothing more
		offer := func(blob string) {
			if a.reports != nil {
				if !reportRead {
					reportRead = true
					report, reportErr = a.readReport(msg, env)
				}
				if report != nil || reportErr != nil {
					a.reports.Offer(reportin.Item{Tenant: t.mb.Tenant, Mailbox: t.mb.ID, Blob: blob, TraceID: env.TraceID, ReceivedAt: env.ReceivedAt.UTC().Round(time.Millisecond), Report: report}, reportErr)
				}
			}
			if a.invitations != nil && verdict != spool.VerdictTag {
				if !invRead {
					invRead = true
					invitation, trust = a.readInvitation(msg, env)
				}
				if invitation != nil {
					a.invitations.Offer(Invitation{Mailbox: t.mb, Recipient: strings.ToLower(t.rcpt), TraceID: env.TraceID, Message: invitation, Trust: trust})
				}
			}
		}
		tag := ""
		if st, ok := a.resolver.(SubjectTags); ok && verdict == spool.VerdictTag {
			tag = st.SubjectTag(t.rcpt) // #1555: the tenant's tag for its tagged mail, or none
		}
		if err := a.place(env, msg, id, t.ref, t.mb, h, p.places, prefix, verdict, tag, t.via, t.index, offer); err != nil {
			if errors.Is(err, store.ErrOverQuota) {
				return ownFull{err} // its own mailbox is full: it may expire (#1547)
			}
			return err
		}
		for _, f := range p.forwards {
			if err := a.forwardCopy(env, msg, id, t.ref, t.rcpt, t.mb, f, seen); err != nil {
				return err
			}
		}
		// the vacation response (vacation.go, #836): only for accepted mail its rules kept, once the copy is filed;
		// never for a catch-all copy, which was not addressed to the mailbox itself (#1705)
		if verdict == spool.VerdictAccept && len(p.places) > 0 && t.via != viaCatchAll {
			a.vacationReply(env, msg, t.rcpt, t.mb, prefix)
		}
		return nil
	}
	// each recipient on its own (#1547): a full mailbox, or a store error for one, does not hold back the copies of
	// the recipients after it. The errors are collected, and the entry stays while any is left; a recipient that has
	// its copies is skipped on the next attempt.
	var errs joined
	var full []int // recipients whose own mailbox is full, by index
	for _, t := range targets {
		if _, err := msg.Seek(0, io.SeekStart); err != nil {
			return append(errs, fmt.Errorf(errPrefix+"%w", err))
		}
		if err := deliverOne(t); err != nil {
			if errors.Is(err, store.ErrGone) && a.store.IsErased(t.mb) {
				// erased after the message was accepted for it (#1570, decision E2): the copy is dropped for good,
				// without a bounce, and the entry goes once the other recipients have theirs
				a.traceEvent(env, t.index, trace.Discarded, t.mb, map[string]any{"reason": "mailbox_erased"})
				a.log.Info("message discarded: the mailbox is erased", "trace_id", env.TraceID, "spool_id", id, "tenant", t.mb.Tenant, "mailbox", t.mb.ID)
				continue
			}
			var of ownFull
			if errors.As(err, &of) {
				full = append(full, t.index)
			}
			errs = append(errs, err)
			if errors.Is(err, errCorrupt) {
				break // the spooled message itself is damaged: every other recipient would fail the same way
			}
		}
	}
	if unresolved > 0 {
		// the copies made stay; the entry waits for the rest, which are skipped next time if already done
		errs = append(errs, fmt.Errorf("%w (%d of %d)", errUnresolved, unresolved, len(env.Recipients)))
	}
	if unanswered > 0 {
		errs = append(errs, fmt.Errorf("%w (%d of %d recipients)", errLookup, unanswered, len(env.Recipients)))
	}
	if len(held) > 0 {
		errs = append(errs, heldSuspended{len(held), len(env.Recipients)})
	}
	// past the deadline, the full and the unknown recipients expire (#1547), and past their own, later one those of a
	// suspended tenant (#1776): recorded before anything is sent
	heldOver := !a.now().Before(a.deadline(env, SuspendedAfter))
	if !heldOver {
		held = nil
	}
	if len(full)+len(unknown)+len(held) > 0 && !errors.Is(errs, errCorrupt) && !a.now().Before(a.deadline(env, BounceAfter)) {
		if bounce, hasBounce, err = a.expire(id, bounce, hasBounce, full, unknown, held); err != nil {
			return append(errs, err)
		}
		// every recipient past its deadline is in the record now: they no longer hold the entry
		kept := joined{}
		for _, e := range errs {
			var of ownFull
			var hs heldSuspended
			if !errors.As(e, &of) && !errors.Is(e, errUnresolved) && !(heldOver && errors.As(e, &hs)) {
				kept = append(kept, e)
			}
		}
		errs = kept
	}
	if len(errs) > 0 {
		return errs
	}
	if hasBounce {
		if err := a.sendBounce(id, env, msg, bounce); err != nil {
			return err
		}
	}
	return a.spool.Remove(id)
}

// joined is the errors of one attempt at an entry, one per recipient that is left: errors.Is and errors.As see
// each of them, and the text keeps them on one line for the log and the status.
type joined []error

func (j joined) Error() string {
	parts := make([]string, len(j))
	for i, err := range j {
		parts[i] = err.Error()
	}
	return strings.Join(parts, "; ")
}

func (j joined) Unwrap() []error { return j }

// place writes a mailbox's copy into each of its folders: the file, then the index record with the spool
// reference ref. A folder whose index already names ref has its copy from an earlier attempt. offer is called with
// the first copy's blob before its record; via is viaCatchAll for a catch-all copy, or ""; seq is the trace's for the
// copy, or -1 for none.
func (a *Agent) place(env spool.Envelope, msg io.ReadSeeker, spoolID, ref string, mb store.Mailbox, h *store.Handle, places []placement, prefix []byte, verdict, tag, via string, seq int, offer func(blob string)) error {
	for i, pl := range places {
		// the index names the spool entry once the copy is complete: such a folder is done
		if done, err := h.HasSpoolRef(pl.folder, ref); err != nil || done {
			if err != nil {
				return err
			}
			continue
		}
		if !h.Fits(int64(len(prefix)) + env.Size + tagRoom(tag)) {
			// the message waits in the spool, and its sender gets a bounce after three days (bounce.go)
			return fmt.Errorf("%w: mailbox %s", store.ErrOverQuota, mb.ID)
		}
		if _, err := msg.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf(errPrefix+"%w", err)
		}
		blob := placementBlob(ref, mb, i, pl.folder)
		var body io.Reader = &checked{r: msg, h: sha256.New(), size: env.Size, want: env.SHA256}
		var added int64
		if tag != "" && verdict == spool.VerdictTag {
			// the tenant's subject tag (#1555), on the copy only: the spool's message and its checksum stay as they came
			body, added = tagSubject(body, tag)
		}
		// the file may already be there from an attempt that stopped before its record: then only the record
		if _, err := a.store.Deliver(mb, blob, prefix, body); err != nil {
			return err
		}
		if i == 0 && offer != nil {
			offer(blob)
		}
		m, err := h.AddBlob(pl.folder, blob, env.ReceivedAt, pl.flags, pl.keywords, ref)
		if err != nil && len(pl.keywords) > 0 && !errors.Is(err, store.ErrOverQuota) {
			// a rule's keywords past the folder's limits: the copy is filed without them rather than not at all
			a.log.Warn("a mail rule's keywords were not set", "trace_id", env.TraceID, "tenant", mb.Tenant, "mailbox", mb.ID, "error", err.Error())
			m, err = h.AddBlob(pl.folder, blob, env.ReceivedAt, pl.flags, nil, ref)
		}
		if err != nil {
			return err
		}
		if seq >= 0 && i == 0 {
			data := map[string]any{"folder": pl.folder, "uid": m.UID, "blob_size": int64(len(prefix)) + env.Size + added, "verdict": verdict}
			if verdict == spool.VerdictTag && env.VerdictOf(seq) == spool.VerdictQuarantine {
				data["reason"] = "quarantine_full" // #1549: held, but the tenant's quarantine was past its backstop
			}
			if via != "" {
				data["via"] = via // #1705: why an address that is no mailbox and no alias was accepted
			}
			a.traceEvent(env, seq, trace.Stored, mb, withLearned(env, seq, data))
		}
		a.mu.Lock()
		a.copies++
		a.mu.Unlock()
		a.log.Info("message delivered", "trace_id", env.TraceID, "spool_id", spoolID, "tenant", mb.Tenant, "mailbox", mb.ID, "folder", pl.folder, "uid", m.UID, "blob", blob)
	}
	return nil
}

// forwardCopy delivers the copy a rule of mailbox from forwards to another mailbox of its tenant: through the
// receiver's own rules, whose redirects are not followed (rules.go). original is the address the message was sent to,
// for the copy's X-Original-To (#1695); fromRef is the spool reference of the copy the rule ran on, so each catch-all
// copy's forward is its own (#1705).
func (a *Agent) forwardCopy(env spool.Envelope, msg io.ReadSeeker, spoolID, fromRef, original string, from store.Mailbox, f forward, targets map[store.Mailbox]bool) error {
	h, err := a.store.Open(f.mb)
	if err != nil {
		return err
	}
	ref := forwardRef(fromRef, from)
	inbox := h.Inbox()
	prefix := Prefix(env, f.address, a.hostname, a.addressed(original, f.address))
	p := a.rules(env, msg, f.address, f.mb, h, inbox, spool.VerdictAccept, prefix, targets, false)
	if err := a.place(env, msg, spoolID, ref, f.mb, h, p.places, prefix, spool.VerdictAccept, "", "", -1, nil); err != nil {
		return err
	}
	a.log.Info("message forwarded by a mail rule", "trace_id", env.TraceID, "spool_id", spoolID, "tenant", from.Tenant, "from_mailbox", from.ID, "mailbox", f.mb.ID, "copies", len(p.places))
	return nil
}

// folderFor is the folder a verdict delivers into: the Junk folder (by its special-use role, whatever the user
// named it) for tag, the Inbox otherwise, and the Inbox too when the user has deleted Junk.
func folderFor(h *store.Handle, verdict string) string {
	if verdict == spool.VerdictTag {
		for _, f := range h.Folders() {
			if f.Role == "junk" {
				return f.ID
			}
		}
	}
	return h.Inbox()
}

// Prefix is what we add before a delivered message: Return-Path (RFC 5321, 4.4), X-Original-To and Delivered-To
// (#1695, originalto.go), for a submission our Authentication-Results, and our Received field with the trace id
// (docs/MAILSERVER.md, section 4, "Headers we write"). rcpt is the recipient the copy is judged for and named in
// Received; an empty field of to is rcpt. Every value in it was checked when the envelope was read: printable ASCII
// without spaces, angle brackets or quotes, so nothing can break the field.
func Prefix(env spool.Envelope, rcpt, hostname string, to Addressed) []byte {
	var b strings.Builder
	b.WriteString("Return-Path: <" + env.MailFrom + ">\r\n")
	writeAddressed(&b, rcpt, to)
	if env.Auth != "" {
		// Local delivery of an authenticated submission (M2.4, docs/MAILSERVER.md section 5, "Relay"): no SPF
		// check is made, and the result is recorded as passed by the login (RFC 8601, sections 2.7.2 and 2.7.4).
		// The submission listener removed any field the client sent under our name.
		b.WriteString("Authentication-Results: " + hostname + ";\r\n\tauth=pass smtp.auth=" + pvalue(env.Auth))
		if env.MailFrom != "" {
			b.WriteString(";\r\n\tspf=pass (authenticated submission) smtp.mailfrom=" + pvalue(env.MailFrom))
		}
		b.WriteString("\r\n")
	}
	writeResults(&b, env, hostname)
	if env.SPF != nil {
		writeSPF(&b, env, hostname)
	}
	if s := env.Spam; s != nil {
		// section 4, "Outcomes per tenant policy": the score, and the rules when it is not plain accept
		// the recipient's own score: the shared one and its tenant's learning filter rule (M6.2)
		score := spam.Score(s.Score)
		learned, hasLearned := env.LearnedFor(rcpt)
		if hasLearned {
			score += learned.Score
		}
		b.WriteString("X-Mailkern-Spam: ")
		if env.SpamVerdictFor(rcpt) == spool.VerdictAccept {
			b.WriteString("no, score=" + score.String())
		} else {
			names := make([]string, 0, len(s.Rules)+1)
			for _, h := range s.Rules {
				names = append(names, h.Rule)
			}
			if hasLearned {
				names = append(names, learned.Rule)
			}
			b.WriteString("yes, score=" + score.String() + ",\r\n\trules=" + strings.Join(names, ","))
		}
		b.WriteString("\r\n")
	}
	if v, ok := env.VirusHeaderFor(rcpt); ok {
		b.WriteString("X-Mailkern-Virus: " + v + "\r\n") // docs/VIRUS-SCANNING.md, section 8, "Headers"
	}
	writeReceived(&b, env, rcpt, hostname)
	return []byte(b.String())
}

// writeReceived writes our Received field, with the trace id.
func writeReceived(b *strings.Builder, env spool.Envelope, rcpt, hostname string) {
	helo := env.Helo
	if helo == "" {
		helo = "unknown"
	}
	b.WriteString("Received: from " + helo)
	if ip, err := netip.ParseAddr(env.RemoteIP); err == nil {
		if ip.Is4() || ip.Is4In6() {
			b.WriteString(" ([" + ip.Unmap().String() + "])")
		} else {
			b.WriteString(" ([IPv6:" + ip.String() + "])")
		}
	}
	// RFC 3848: ESMTPS with TLS, and an A for a submission that authenticated.
	with := "ESMTP"
	if env.TLS {
		with = "ESMTPS"
	}
	if env.Auth != "" {
		with += "A"
	}
	b.WriteString("\r\n\tby " + hostname + " (Mailkern) with " + with + " id " + env.TraceID + "\r\n")
	b.WriteString("\tfor <" + rcpt + ">; " + env.ReceivedAt.UTC().Format(time.RFC1123Z) + "\r\n")
}

// writeResults writes our Authentication-Results (RFC 8601) for mail received on 25: spf= with the identity
// checked (M1.8), a dkim= for each signature, or dkim=none (M1.9), and a dmarc= for each author domain with
// the policy and what was done as a comment (M1.10), one result to a line. Values from
// outside are written as tokens or quoted strings, and a reason as an escaped comment; a long result is folded
// before each property, so no line grows past the limits the envelope reader holds the values to.
func writeResults(b *strings.Builder, env spool.Envelope, hostname string) {
	var results []string
	if s := env.SPF; s != nil {
		property := "smtp.mailfrom=" + pvalue(env.MailFrom)
		if s.Identity == "helo" {
			property = "smtp.helo=" + kvalue(s.Domain) // a HELO name may hold a quote: kvalue escapes it
		}
		results = append(results, "spf="+s.Result+" "+property)
	}
	if d := env.DKIM; d != nil {
		if len(d.Signatures) == 0 {
			results = append(results, "dkim=none")
		}
		for _, s := range d.Signatures {
			parts := []string{"dkim=" + s.Result}
			if s.Reason != "" {
				parts[0] += " (" + comment(s.Reason) + ")"
			}
			if s.Domain != "" {
				parts = append(parts, "header.d="+token(s.Domain))
			}
			if s.Selector != "" {
				parts = append(parts, "header.s="+token(s.Selector))
			}
			if s.Algorithm != "" {
				parts = append(parts, "header.a="+token(s.Algorithm))
			}
			results = append(results, fold(parts))
		}
	}
	if d := env.DMARC; d != nil {
		for _, r := range d.Results {
			first := "dmarc=" + r.Result
			if r.PolicyDomain != "" {
				first += " (p=" + r.Policy + " dis=" + r.Disposition + ")"
			} else if r.Reason != "" {
				first += " (" + comment(r.Reason) + ")"
			}
			parts := []string{first}
			if r.FromDomain != "" {
				parts = append(parts, "header.from="+token(r.FromDomain))
			}
			results = append(results, fold(parts))
		}
	}
	if len(results) > 0 {
		b.WriteString("Authentication-Results: " + hostname + ";\r\n\t" + strings.Join(results, ";\r\n\t") + "\r\n")
	}
}

// fold joins a result's parts with spaces, and starts a part on a new line when the line would pass 78
// characters.
func fold(parts []string) string {
	var b strings.Builder
	line := 1 // the tab
	for i, p := range parts {
		if i > 0 {
			if line+1+len(p) > 78 {
				b.WriteString("\r\n\t ")
				line = 2
			} else {
				b.WriteString(" ")
				line++
			}
		}
		b.WriteString(p)
		line += len(p)
	}
	return b.String()
}

// token writes an Authentication-Results value (RFC 8601 section 2.2, RFC 2045 token): as it is when it has
// only letters, digits and "!#$%&'*+-.^_`{|}~", otherwise as a quoted string.
func token(v string) string {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`{|}~", c) >= 0) {
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
		}
	}
	if v == "" {
		return `""`
	}
	return v
}

// writeSPF writes the SPF outcome of mail received on 25 (M1.8) as Received-SPF (RFC 7208, section 9.1) above
// our Received field; its Authentication-Results part is in writeResults. The envelope reader checked every
// value; the mechanism and the domain come from outside, so they are written as quoted strings and the comment
// escapes its parentheses.
func writeSPF(b *strings.Builder, env spool.Envelope, hostname string) {
	s := env.SPF
	ip := ""
	if a, err := netip.ParseAddr(env.RemoteIP); err == nil {
		ip = a.Unmap().String()
	}
	sender := env.MailFrom
	if s.Identity == "helo" {
		sender = "postmaster@" + s.Domain
	}
	var why string
	switch s.Result {
	case "pass":
		why = "domain of " + sender + " designates " + ip + " as permitted sender"
	case "fail":
		why = "domain of " + sender + " does not designate " + ip + " as permitted sender"
	case "softfail":
		why = "domain of " + sender + " does not designate " + ip + " as permitted sender, softly"
	case "neutral":
		why = ip + " is neither permitted nor denied by domain of " + sender
	case "none":
		why = "no SPF record for " + sender
	case "temperror":
		why = "a DNS error while checking " + sender + "; try again later"
	default:
		why = "the SPF record for " + sender + " cannot be used"
	}
	b.WriteString("Received-SPF: " + s.Result + " (" + hostname + ": " + comment(why) + ")\r\n\tclient-ip=" + kvalue(ip) + ";")
	if env.MailFrom != "" {
		b.WriteString(" envelope-from=" + kvalue(env.MailFrom) + ";")
	}
	if env.Helo != "" {
		b.WriteString(" helo=" + kvalue(env.Helo) + ";")
	}
	b.WriteString("\r\n\treceiver=" + kvalue(hostname) + "; identity=" + s.Identity + "; mechanism=" + kvalue(s.Mechanism) + "\r\n")
}

// comment escapes what would end or nest an RFC 5322 comment.
func comment(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`)
	return r.Replace(s)
}

// kvalue writes a Received-SPF key-value pair's value (RFC 7208 9.1): a dot-atom as it is, anything else as a
// quoted string.
func kvalue(v string) string {
	atom := v != "" && v[0] != '.' && v[len(v)-1] != '.' && !strings.Contains(v, "..")
	for i := 0; atom && i < len(v); i++ {
		c := v[i]
		atom = 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("!#$%&'*+-/=?^_`{|}~.", c) >= 0
	}
	if atom {
		return v
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
}

// pvalue writes an address as an Authentication-Results property value (RFC 8601, section 2.2): as it is when
// it has only letters, digits and "!#$%&'*+-/=?^_`{|}~.@", otherwise as a quoted string. The envelope checked it
// is printable ASCII without quotes or angle brackets.
func pvalue(addr string) string {
	for i := 0; i < len(addr); i++ {
		c := addr[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("!#$%&'*+-/=?^_`{|}~.@", c) >= 0) {
			return `"` + strings.ReplaceAll(addr, `\`, `\\`) + `"`
		}
	}
	return addr
}

// checked reads the spooled message and fails at its end unless the size and SHA-256 match the envelope, so a
// damaged spool file never becomes a message in a mailbox.
type checked struct {
	r    io.Reader
	h    hash.Hash
	n    int64
	size int64
	want string
}

func (c *checked) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.h.Write(p[:n])
	c.n += int64(n)
	if c.n > c.size {
		return n, errCorrupt
	}
	if errors.Is(err, io.EOF) && (c.n != c.size || hex.EncodeToString(c.h.Sum(nil)) != c.want) {
		return n, errCorrupt
	}
	return n, err
}

// Status is the delivery's part of /healthz.
type Status struct {
	// Copies is the number of messages written into mailboxes, Entries the spool entries delivered completely.
	Copies  uint64 `json:"copies"`
	Entries uint64 `json:"entries"`
	// Quarantined is the number of copies held in a tenant's quarantine instead (M1.11).
	Quarantined uint64 `json:"quarantined"`
	// Waiting entries could not be delivered and wait for their next attempt.
	Waiting int `json:"waiting"`
	// WaitingLookup is how many of them wait because an address could not be looked up (the control plane is away or
	// answers with an error, #1773). They never expire for that.
	WaitingLookup int `json:"waiting_lookup,omitempty"`
	// WaitingSuspended is the number of copies (one per recipient, not per entry) held because their tenant is
	// suspended (#1776), as of each entry's last attempt.
	WaitingSuspended int    `json:"waiting_suspended,omitempty"`
	Deferrals        uint64 `json:"deferrals"`
	LastError        string `json:"last_error,omitempty"`
	// Bounced is the number of copies that expired in the spool past their deadline (#1547, #1776).
	Bounced uint64 `json:"bounced,omitempty"`
}

// Status reports the counters.
func (a *Agent) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	lookup, held := 0, 0
	for _, r := range a.waiting {
		if r.lookup {
			lookup++
		}
		held += r.held
	}
	return Status{Copies: a.copies, Entries: a.entries, Quarantined: a.quarantined, Waiting: len(a.waiting), WaitingLookup: lookup, WaitingSuspended: held, Deferrals: a.deferrals, LastError: a.lastError, Bounced: a.bounced}
}
