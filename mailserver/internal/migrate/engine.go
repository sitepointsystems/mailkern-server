// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The states and reasons an import's progress reports, as the control plane's mailbox_imports row holds them.
const (
	StateRunning  = "running"
	StatePaused   = "paused"
	StateFinished = "finished"
	StateFailed   = "failed"

	ReasonQuotaFull      = "quota_full"
	ReasonLedgerDamaged  = "ledger_damaged"
	ReasonTooManyFolders = "too_many_folders"
)

// Progress is an import's state and its counts. The counts are over every run of the import's origin into the
// mailbox, from the ledger, so a restart goes on counting where it stopped; Errors adds this run's errors that a later
// run tries again. LastError describes the last problem without any content of a message, name of a folder or address.
type Progress struct {
	State        string
	Reason       string
	FoldersTotal int
	FoldersDone  int
	Messages     int64
	Bytes        int64
	Errors       int
	LastError    string
	// Contacts are the counts of the contacts of a job with Contacts; nil for any other.
	Contacts *ContactCounts
	// Calendar are the counts of the events of a job with Calendar; nil for any other.
	Calendar *CalendarCounts
	// Notes are the counts of the notes of a job with Notes; nil for any other.
	Notes *NoteCounts
	// PartMessages are the messages, of those in Messages, that came from a part of the source other than the mailbox
	// itself (Folder.Part: the Online Archive, the one such part there is, #1117).
	PartMessages int64
}

// Reporter hears an import's progress: the control plane, which keeps it on the import's row. Its answer says whether
// to go on: false when a person paused or cancelled the import meanwhile, and the engine then stops at once.
type Reporter interface {
	Report(ctx context.Context, importID string, p Progress) (goOn bool, err error)
}

// Job is one run of one import.
type Job struct {
	// ID is the import's id on the control plane (mim_...), for the reports.
	ID      string
	Mailbox store.Mailbox
	// Origin names where the mail comes from, the source and its account ("microsoft365:someone@example.com"): the
	// ledger and the messages' ids are the origin's, so an import repeated for the same account stores nothing twice.
	Origin string
	// Family names the origins that can be one mailbox under several addresses (a shared Microsoft 365 mailbox,
	// #2219), "" for none: a message another origin of the family brought into the mailbox is not stored again
	// (family.go). One run of a family goes on in a mailbox at a time.
	Family string
	Source Source
	// CatchUp reads again the folders a run read to their end, from where their listing ended, for what came since.
	CatchUp bool
	// Dedupe is a linked account's pull (package linked): a message the mailbox holds already from another folder of
	// the source (the same Message.Keys, or the same Message-ID header) is stored once, and the folders are read
	// Inbox first, then Sent, the others, Junk and Trash, so a message in the Inbox and under a Gmail label is in the
	// Inbox. An import stores each folder's copy, as the source has it.
	Dedupe bool
	// Between, when set, is called after each page of a folder's listing, its cursor stored, and after each folder:
	// a linked account's sync runs there while a long pull goes on (#1155). It runs on the run's goroutine, so it may
	// use the source; an error stops the run as the source's own would.
	Between func(ctx context.Context) error
	// Contacts brings the source's contacts too, after the mail (a ContactSource; contacts.go).
	Contacts bool
	// Calendar brings the source's calendars too, after the mail and the contacts (a CalendarSource; calendars.go).
	Calendar bool
	// Notes brings the source's notes too, after everything else (a NoteSource; notes.go), and leaves the source's top
	// mail folder called Notes out of the mail.
	Notes bool
	// Account is the address of the source account, "" when not known: with Calendar it tells the meetings the person
	// organizes from those they attend, with Notes it is the address the note messages are from.
	Account string
	// Place, when set, places a source folder it knows: a linked account's sync (#1155, S3b) keeps where each folder of
	// the other server is here, so one renamed here is found under its new name, and one deleted here is not made
	// again. known false is a folder it does not know, placed by its name as always; here "" with known true is one
	// the run leaves alone: not placed, not read, and not missing from a placement of every folder.
	Place func(f Folder) (here string, known bool)
}

// Engine runs imports into the store.
type Engine struct {
	store    *store.Store
	reporter Reporter
	log      *slog.Logger
	// ReportEvery is how many messages go between two reports while a folder is read (100 unless set).
	ReportEvery int

	mu      sync.Mutex
	running map[string]bool // ledger keys
	// ledgers are the dedupe jobs' ledgers in use, placed where their last run put each folder (adopt.go)
	ledgers map[string]*ledger
	placed  map[string]placement
	// books are the address books a job's contacts go into (SetAddressBooks)
	books AddressBooks
	// cals are the calendars a job's events go into (SetCalendars)
	cals Calendars
}

// Errors of a run.
var (
	// ErrBusy is a run of an origin into a mailbox that has one running already.
	ErrBusy = errors.New("migrate: this import is running already")
	// ErrIncomplete is a run that read every folder it could but left messages or folders behind for an error: they
	// are tried again at the next run, which is safe at once.
	ErrIncomplete = errors.New("migrate: the run left messages behind; run it again")
	// errStop is the Reporter's answer to stop.
	errStop = errors.New("migrate: stopped by a person")
)

// New makes an engine.
func New(st *store.Store, r Reporter, log *slog.Logger) (*Engine, error) {
	if st == nil || r == nil || log == nil {
		return nil, errors.New("migrate: a store, a reporter and a logger are required")
	}
	return &Engine{store: st, reporter: r, log: log, ReportEvery: 100, running: map[string]bool{},
		ledgers: map[string]*ledger{}, placed: map[string]placement{}}, nil
}

// run is the state of one Run.
type run struct {
	e     *Engine
	job   Job
	led   *ledger
	fam   *family         // the family's log of a job with Family (family.go)
	cled  *contactLedger  // the contacts' ledger of a job with Contacts (contacts.go)
	eled  *calendarLedger // the calendars' ledger of a job with Calendar (calendars.go)
	nled  *calendarLedger // the notes' ledger of a job with Notes (notes.go)
	h     *store.Handle
	p     Progress
	fails int // this run's errors that a later run tries again
	since int // messages since the last report
	// placed is the mailbox's folder of each of the source's this run has read; left the folders Job.Place left alone
	placed map[string]string
	left   int
	// notesLeft is how many mail folders called Notes this run left out for the notes (skipNotesFolder)
	notesLeft int

	// for the messages the source refuses (refused.go)
	mapped    []Mapped
	witnesses []witness       // messages the source gave, the latest first
	refused   map[string]bool // the blobs whose refusal counted in this run
	down      bool            // the source gave no message when it was last asked for one it gave before
	searched  bool            // findWitnesses has run

	// the parts of the source this run left (PartEnded), with their words; partWhy is all of them
	ended   map[string]string
	partWhy string
}

// Run imports what the job's source holds into its mailbox, as far as it can, and reports as it goes. It ends with
// the import finished (every folder read to its end, every message in the mailbox or counted as an error), paused
// (quota_full: the mailbox is full; or stopped by a person, as the Reporter answered), or failed (ledger_damaged,
// too_many_folders), each reported. A source that cannot be reached, a store that cannot write, and a cancelled ctx
// end the run with an error and the import still running: the caller runs it again later, and nothing is stored
// twice. ErrIncomplete is a run that left messages behind for an error.
func (e *Engine) Run(ctx context.Context, job Job) (Progress, error) {
	if job.ID == "" || job.Origin == "" || job.Source == nil || !job.Mailbox.Valid() {
		return Progress{}, errors.New("migrate: a job needs an id, an origin, a source and a mailbox")
	}
	busy := []string{ledgerKey(job.Mailbox, job.Origin)}
	if job.Family != "" {
		busy = append(busy, familyKey(job.Mailbox, job.Family))
	}
	e.mu.Lock()
	if slices.ContainsFunc(busy, func(key string) bool { return e.running[key] }) {
		e.mu.Unlock()
		return Progress{}, ErrBusy
	}
	for _, key := range busy {
		e.running[key] = true
	}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		for _, key := range busy {
			delete(e.running, key)
		}
		e.mu.Unlock()
	}()

	r := &run{e: e, job: job, p: Progress{State: StateRunning}}
	if job.Contacts {
		r.p.Contacts = &ContactCounts{}
		if led, err := openContactLedger(e.store, job.Mailbox, job.Origin); err == nil {
			r.cled = led // its counts are in every report, from the first
		}
	}
	if job.Calendar {
		r.p.Calendar = &CalendarCounts{}
		if led, err := openCalendarLedger(e.store, job.Mailbox, job.Origin); err == nil {
			r.eled = led
		}
	}
	if job.Notes {
		r.p.Notes = &NoteCounts{}
		if led, err := openNoteLedger(e.store, job.Mailbox, job.Origin); err == nil {
			r.nled = led
		}
	}
	var led *ledger
	var err error
	if job.Dedupe {
		led, err = e.shared(job.Mailbox, job.Origin)
	} else {
		led, err = openLedger(e.store, job.Mailbox, job.Origin)
	}
	if errors.Is(err, ErrLedgerDamaged) {
		return r.end(ctx, StateFailed, ReasonLedgerDamaged, "the import's ledger in the mailbox is damaged")
	}
	if err != nil {
		return r.p, fmt.Errorf("migrate: ledger: %w", err)
	}
	r.led = led
	if r.h, err = e.store.Open(job.Mailbox); err != nil {
		return r.p, fmt.Errorf("migrate: mailbox: %w", err)
	}
	if job.Family != "" {
		r.fam, err = openFamily(e.store, job.Mailbox, job.Family, job.Origin)
		if errors.Is(err, ErrLedgerDamaged) {
			return r.end(ctx, StateFailed, ReasonLedgerDamaged, "the import's ledger in the mailbox is damaged")
		}
		if src, ok := job.Source.(FamilySource); ok && err == nil {
			err = r.fam.catchUp(ctx, r.h, r.led, src)
		}
		if err != nil {
			return r.halt(ctx, "what earlier imports brought could not be read", fmt.Errorf("migrate: family: %w", err))
		}
	}
	folders, err := job.Source.Folders(ctx)
	if part, why := endedPart(err); part != "" && folders != nil {
		r.endPart(part, why, err)
	} else if err != nil {
		return r.halt(ctx, "the source's folders could not be read", err)
	}
	mapped, err := MapFolders(folders)
	if errors.Is(err, ErrTooManyFolders) {
		return r.end(ctx, StateFailed, ReasonTooManyFolders, "the source has more folders than a mailbox can hold")
	}
	if err != nil {
		return r.p, err
	}
	if _, ok := job.Source.(NoteSource); ok && job.Notes {
		mapped, r.notesLeft = skipNotesFolder(mapped)
	}
	if job.Dedupe {
		slices.SortStableFunc(mapped, func(a, b Mapped) int { return kindRank(a.Folder.Kind) - kindRank(b.Folder.Kind) })
	}
	r.p.FoldersTotal, r.mapped = len(mapped), mapped
	r.placed = map[string]string{}
	if job.Dedupe {
		// every folder only when this run placed every one: else what is in the others would look gone
		defer func() { r.publish(len(r.placed)+r.left == len(mapped), true) }()
	}
	for _, m := range mapped {
		if r.led.done[m.Folder.ID] {
			r.p.FoldersDone++
		}
	}
	if !r.report(ctx) {
		return r.p, nil
	}
	for _, m := range mapped {
		if r.led.done[m.Folder.ID] && !job.CatchUp || r.ended[m.Folder.Part] != "" {
			continue
		}
		err := r.folder(ctx, m)
		part, why := endedPart(err)
		switch {
		case err == nil:
		case part != "" && part == m.Folder.Part:
			r.endPart(part, why, err) // only the part's folders are left; what it gave is kept
		case errors.Is(err, errStop):
			return r.p, nil
		case errors.Is(err, store.ErrOverQuota):
			return r.end(ctx, StatePaused, ReasonQuotaFull, "the mailbox is full: make room or raise its quota, then resume")
		default:
			return r.halt(ctx, "the import stopped and is tried again", err)
		}
	}
	for _, kind := range []struct {
		asked bool
		bring func(context.Context) error
	}{{job.Contacts, r.contacts}, {job.Calendar, r.calendars}, {job.Notes, r.notes}} {
		if !kind.asked {
			continue
		}
		err := kind.bring(ctx)
		switch {
		case err == nil:
		case errors.Is(err, errStop):
			return r.p, nil
		case errors.Is(err, store.ErrOverQuota): // the notes are messages of the mailbox
			return r.end(ctx, StatePaused, ReasonQuotaFull, "the mailbox is full: make room or raise its quota, then resume")
		case errors.Is(err, ErrLedgerDamaged):
			return r.end(ctx, StateFailed, ReasonLedgerDamaged, "the import's ledger in the mailbox is damaged")
		default:
			return r.halt(ctx, "the import stopped and is tried again", err)
		}
	}
	if r.fails > 0 {
		r.report(ctx)
		return r.p, ErrIncomplete
	}
	last := r.p.LastError
	if why := refusedWhy(r.led.gaveUp()); why != "" {
		last = why
	}
	if r.partWhy != "" { // a part left out stays in the words the import ends with
		last = joinWhy(r.partWhy, last)
	}
	return r.end(ctx, StateFinished, "", last)
}

// endPart leaves a part of the source for this run: its folders are not read, what they gave is kept. err goes to
// the log, why to the report.
func (r *run) endPart(part, why string, err error) {
	if r.ended == nil {
		r.ended = map[string]string{}
	}
	if r.ended[part] != "" {
		return
	}
	r.ended[part] = why
	r.partWhy = joinWhy(r.partWhy, why)
	r.p.LastError = why
	r.e.log.Warn("import: a part of the source was left out", "import", r.job.ID, "part", part, "error", err)
}

// joinWhy is two reasons in one, each once.
func joinWhy(a, b string) string {
	switch {
	case a == "" || a == b:
		return b
	case b == "" || strings.Contains(a, b):
		return a
	}
	return a + "; " + b
}

// folder reads one folder's listing from its cursor and imports what the ledger does not hold. A page with a message
// that a later run tries again leaves the cursor where it is, so that run lists the page again.
func (r *run) folder(ctx context.Context, m Mapped) error {
	var id string
	if r.job.Place != nil {
		if here, known := r.job.Place(m.Folder); known {
			if here == "" {
				r.left++
				return nil
			}
			id = here
		}
	}
	if id == "" {
		var err error
		if id, err = resolve(r.h, m.Target); err != nil {
			r.fail("a folder could not be made in the mailbox", err)
			return nil
		}
	}
	r.placed[m.Folder.ID] = id
	if r.job.Dedupe {
		r.publish(false, false)
	}
	cursor, wasDone := r.led.cursor[m.Folder.ID], r.led.done[m.Folder.ID]
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := r.job.Source.Messages(ctx, m.Folder, cursor)
		if err != nil {
			return fmt.Errorf("migrate: a folder's listing: %w", err)
		}
		if len(page.Next) > MaxCursor {
			r.fail("the source's listing went wrong", errors.New("a cursor longer than allowed"))
			return nil
		}
		clean := true
		for _, msg := range page.Messages {
			took, err := r.message(ctx, m.Folder, id, msg)
			if errors.Is(err, store.ErrFolderFull) {
				return nil // the rest of this folder cannot go in; counted, and the next run tries again
			}
			if err != nil {
				return err
			}
			clean = clean && took
		}
		if !clean {
			return nil
		}
		if page.Next != "" {
			if err := r.led.readTo(m.Folder.ID, page.Next); err != nil {
				return err
			}
		}
		if page.Done && !wasDone {
			if err := r.led.folderDone(m.Folder.ID); err != nil {
				return err
			}
			r.p.FoldersDone++
			wasDone = true
		}
		if r.job.Between != nil { // the page is in the ledger: what Between does is on top of it
			if err := r.job.Between(ctx); err != nil {
				return err
			}
		}
		if page.Done {
			if !r.report(ctx) {
				return errStop
			}
			return nil
		}
		if page.Next == "" || page.Next == cursor {
			r.fail("the source's listing went wrong", errors.New("a listing that does not move on"))
			return nil
		}
		cursor = page.Next
	}
}

// message imports one message. took is false for an error a later run tries again (counted here); a message the
// source or the store can never give or take is counted, kept in the ledger, and took. A full mailbox is
// store.ErrOverQuota, a full folder store.ErrFolderFull.
func (r *run) message(ctx context.Context, f Folder, folderID string, msg Message) (took bool, err error) {
	if msg.ID == "" || len(msg.ID) > MaxSourceID {
		r.fail("the source listed a message without a usable id", nil)
		return true, nil // nothing to ask for again by
	}
	blob := blobID(r.job.Mailbox, r.job.Origin, msg.ID)
	if r.led.holds(blob) {
		if len(r.witnesses) < maxWitnesses && r.led.gave(blob) {
			r.saw(f, msg)
		}
		return true, nil
	}
	var keys []string
	if r.job.Dedupe {
		for _, k := range msg.Keys[:min(len(msg.Keys), MaxKeys-1)] {
			keys = append(keys, keyHash(k))
		}
		if held, err := r.led.noteDuplicate(blob, keys); held {
			return true, err // in the mailbox from another folder: not downloaded again
		}
	}
	place, shared := "", "" // the folder's name in the family's keys, and the message's key
	if r.fam != nil {
		place = placeOf(r.h.Folders(), folderID)
		shared = messageKey(cleanMessageID(msg.MessageID), msg.Received, place)
		if r.fam.elsewhere(shared) {
			return true, r.elsewhere(blob) // by another address of the source: not downloaded again
		}
	}
	if msg.Size > store.MaxImportedMessage {
		return true, r.skip(blob, "a message is larger than a mailbox takes")
	}
	if msg.Size > 0 && !r.h.Fits(msg.Size) {
		return false, store.ErrOverQuota
	}
	body, err := r.job.Source.Open(ctx, f, msg)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if fatalReason(err) != "" {
			return false, err // the import cannot go on: the run stops, and the Runner ends it
		}
		if part, _ := endedPart(err); part != "" && part == f.Part {
			return false, err // the part cannot go on: the run leaves its folders
		}
		if p, ok := err.(Permanent); ok && p.Permanent() {
			return true, r.skip(blob, "the source could not give a message")
		}
		if isRefused(err) {
			if leftOut, err := r.refuse(ctx, msg, blob); leftOut || err != nil {
				return leftOut, err
			}
		}
		r.fail("the source could not give a message", err)
		return false, nil
	}
	var in io.Reader = body
	if r.job.Dedupe {
		br := bufio.NewReaderSize(body, maxHeaderPeek)
		if id := headerMessageID(br); id != "" {
			keys = append(keys, keyHash("message-id:"+id))
		}
		in = br
	}
	defer body.Close()
	if r.fam != nil && shared == "" { // the listing did not say its Message-ID: the message does
		br := bufio.NewReaderSize(in, maxHeaderPeek)
		shared, in = messageKey(headerMessageID(br), msg.Received, place), br
		if r.fam.elsewhere(shared) {
			return true, r.elsewhere(blob)
		}
	}
	// From the look at the keys to the entry under the ledger's lock: a message put in from here meanwhile
	// (Engine.Adopt) is not stored again.
	held, noted, err := func() (held, noted bool, err error) {
		r.led.mu.Lock()
		defer r.led.mu.Unlock()
		flags := 0
		if r.job.Dedupe {
			if r.led.holder(keys) != "" {
				return true, false, r.led.duplicate(blob, keys)
			}
			flags = int(Flags(msg)) + 1
		}
		stored, _, err := r.e.store.ImportMessage(r.job.Mailbox, folderID, blob, msg.Received, Flags(msg), msg.Size, in)
		if err != nil {
			return false, false, err
		}
		if r.fam != nil { // before the ledger's entry: a crash between them has the next run note both
			if err := r.fam.brought(shared); err != nil {
				return false, false, err
			}
		}
		return false, true, r.led.imported(blob, stored.Size, keys, flags, f.Part)
	}()
	switch {
	case held || noted:
		if err != nil {
			return held, err
		}
	case errors.Is(err, store.ErrOverQuota):
		return false, err
	case errors.Is(err, store.ErrImportTooLarge):
		return true, r.skip(blob, "a message is larger than a mailbox takes")
	case errors.Is(err, store.ErrFolderFull):
		r.fail("a folder holds the most messages it can", err)
		return false, err
	case err != nil:
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		r.fail("a message could not be written", err)
		return false, nil
	}
	if held {
		return true, nil
	}
	r.saw(f, msg)
	r.down = false
	if r.since++; r.since >= max(r.e.ReportEvery, 1) {
		if !r.report(ctx) {
			return true, errStop
		}
	}
	return true, nil
}

// elsewhere notes a message that another origin of the family brought: not asked for again, and not counted.
func (r *run) elsewhere(blob string) error {
	r.led.mu.Lock()
	defer r.led.mu.Unlock()
	return r.led.duplicate(blob, nil)
}

// skip keeps a message out for good: in the ledger, counted as an error.
func (r *run) skip(blob, why string) error {
	r.p.LastError = why
	return r.led.skip(blob)
}

// fail counts an error a later run tries again. err goes to the log, never to the report: it may name a folder.
func (r *run) fail(why string, err error) {
	r.fails++
	r.p.LastError = why
	r.e.log.Warn("import: "+why, "import", r.job.ID, "error", err)
}

// report sends the progress and answers whether to go on. A report that does not reach the control plane is logged
// and the import goes on: the next one carries the counts.
func (r *run) report(ctx context.Context) bool {
	r.counts()
	goOn, err := r.e.reporter.Report(ctx, r.job.ID, r.p)
	if err != nil {
		r.e.log.Warn("import progress not reported", "import", r.job.ID, "error", err)
		return true
	}
	return goOn
}

// counts takes the counts of the ledger and this run into the progress.
func (r *run) counts() {
	r.since = 0
	r.p.Errors = r.fails
	if r.led != nil {
		msgs, bytes, skipped := r.led.counts()
		r.p.Messages, r.p.Bytes = msgs, bytes
		r.p.Errors += skipped
		r.p.PartMessages = r.led.partCount()
	}
	if r.p.Contacts != nil && r.cled != nil {
		*r.p.Contacts = r.cled.counts()
	}
	if r.p.Calendar != nil && r.eled != nil {
		r.p.Calendar = r.eled.counts()
	}
	if r.p.Notes != nil && r.nled != nil {
		r.p.Notes = noteCounts(r.nled)
	}
}

// end reports an end or a pause; the error is the report's, so the caller sends it again.
func (r *run) end(ctx context.Context, state, reason, lastError string) (Progress, error) {
	r.p.State, r.p.Reason, r.p.LastError = state, reason, lastError
	r.counts()
	if _, err := r.e.reporter.Report(ctx, r.job.ID, r.p); err != nil {
		return r.p, fmt.Errorf("migrate: the end of the import was not reported: %w", err)
	}
	return r.p, nil
}

// halt ends a run that stopped for an error, the import still running: the report says so, and the caller runs it
// again later.
func (r *run) halt(ctx context.Context, why string, err error) (Progress, error) {
	r.p.LastError = why
	if ctx.Err() == nil {
		r.report(ctx)
	}
	return r.p, err
}
