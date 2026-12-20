// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/labels"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Label a sender's mail (work item #1157, slice S5 of the labels plan): "label all mail from this address (or
// domain)" for the mail the account has already. New mail gets the label from a rule the webmail writes (addflag,
// docs/JMAP-RULES.md); these two methods are the existing mail.
//
//   - Label/applyToSender counts the mail from an address or a domain, and how much of it does not have the label yet
//     (onlyCount), or starts a run in the background that puts the label on it. Label/applyToSenderStatus says how
//     the account's run is getting on, or how the last one ended.
//   - Which mail (the owner's answer to question 1566, 2026-12-16): every folder of the account but Junk and Trash
//     (by their roles); in a shared account only the folders where the session may read and set keywords ("w"). Not
//     a linked account's mail: it is not an account with a label list (accountNotFound), and its new mail does not go
//     through the rules either.
//   - From the sender: one of the addresses of the message's From field is the address, compared without case, or
//     its domain is the domain, exactly (example.com, not mail.example.com): the rule's address :is and
//     address :domain :is. The word index narrows the messages down; each one it leaves is read for its From field,
//     and so is each one it does not hold yet.
//   - A run adds the keyword to a batch of a folder's messages at a time (senderBatch), with one write and one fsync
//     of the folder's log for the batch and the folder's lock for that batch only (#1429), so the mailbox goes on
//     being used while it runs; a change made meanwhile to a message's other flags is kept
//     (store.Handle.AddKeywordMany). A message that has the label is left alone, so a second run changes nothing. One run
//     at a time per account; it is not resumed after a restart, and running it again finishes it.
//   - The run is logged at its start and end with the account, the owner, the tenant and the counts; never the
//     address, the domain or the label's name.

// senderRun is an account's run, while it goes and after it ended.
type senderRun struct {
	labelID, from, domain string
	running               bool
	found                 int // the messages from the sender; known when the search ended
	searched              bool
	labelled, had, failed int // labelled by the run, had the label already, could not be labelled
	started, ended        time.Time
}

// senderRuns are the runs by account, the last one of each.
type senderRuns struct {
	mu   sync.Mutex
	runs map[store.Mailbox]*senderRun
}

func (r *senderRuns) of(mb store.Mailbox) (senderRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	x, ok := r.runs[mb]
	if !ok {
		return senderRun{}, false
	}
	return *x, true
}

// start records a new run of the account; false when one runs already.
func (r *senderRuns) start(mb store.Mailbox, run *senderRun) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if x, ok := r.runs[mb]; ok && x.running {
		return false
	}
	if r.runs == nil {
		r.runs = map[store.Mailbox]*senderRun{}
	}
	r.runs[mb] = run
	return true
}

func (r *senderRuns) update(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

func (run senderRun) object() map[string]any {
	out := map[string]any{"labelId": run.labelID, "running": run.running, "found": nil, "labelled": run.labelled,
		"alreadyLabelled": run.had, "failed": run.failed, "started": run.started.UTC().Format(time.RFC3339), "ended": nil}
	if run.from != "" {
		out["from"] = run.from
	} else {
		out["domain"] = run.domain
	}
	if run.searched {
		out["found"] = run.found
	}
	if !run.running {
		out["ended"] = run.ended.UTC().Format(time.RFC3339)
	}
	return out
}

// sender is who a run looks for: an address or a domain, in lower case.
type sender struct{ from, domain string }

const maxSenderLength = 254

// parseSender checks the from or domain argument; exactly one is given.
func parseSender(from, domain *string) (sender, *methodError) {
	if (from == nil) == (domain == nil) {
		return sender{}, invalidArguments("Give from (an address) or domain, one of them.")
	}
	plain := func(s string) bool {
		if s == "" || len(s) > maxSenderLength || !utf8.ValidString(s) {
			return false
		}
		for _, r := range s {
			if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`<>()[],;:"\`, r) {
				return false
			}
		}
		return true
	}
	if from != nil {
		a := strings.ToLower(*from)
		local, dom, ok := strings.Cut(a, "@")
		if !plain(a) || !ok || local == "" || dom == "" || strings.Contains(dom, "@") {
			return sender{}, invalidArguments("from is one e-mail address, such as name@example.com.")
		}
		return sender{from: a}, nil
	}
	d := strings.ToLower(*domain)
	if !plain(d) || strings.Contains(d, "@") || strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") {
		return sender{}, invalidArguments("domain is a domain name, such as example.com.")
	}
	return sender{domain: d}, nil
}

// matches reports whether one of the addresses of a From field is the sender's.
func (sd sender) matches(fields []mailtext.Field) bool {
	raw, ok := mailtext.LastValue(fields, "From")
	if !ok {
		return false
	}
	for _, a := range mailtext.AsAddresses(raw) {
		addr := strings.ToLower(a.Email)
		if sd.from != "" && addr == sd.from {
			return true
		}
		if at := strings.LastIndexByte(addr, '@'); sd.domain != "" && at >= 0 && addr[at+1:] == sd.domain {
			return true
		}
	}
	return false
}

// condition is the word index's condition that every message from the sender meets: the words of the address or
// domain in From. ok is false when the index cannot narrow the search (a word too long to be held).
func (sd sender) condition() (mailtext.Condition, bool) {
	ws := mailtext.NewWordSet()
	ws.Add(mailtext.InFrom, sd.from+sd.domain)
	keys := ws.Keys()
	if ws.Long > 0 || ws.Dropped > 0 || len(keys) == 0 {
		return mailtext.Condition{}, false
	}
	cond := mailtext.Condition{In: []mailtext.In{mailtext.InFrom}}
	for _, k := range keys {
		cond.Terms = append(cond.Terms, mailtext.Term{Words: []string{k[2:]}}) // a key is the field, a space, the word
	}
	return cond, true
}

// senderMessage is a message from the sender: where it is, its blob, and whether it has the label.
type senderMessage struct {
	folder string
	uid    uint32
	blob   string
	has    bool
}

// senderFolders are the folders a run looks in: not Junk or Trash, and in a shared account only those where the
// session may read and set keywords.
func senderFolders(m *mailAcct) map[string]bool {
	out := map[string]bool{}
	for _, f := range m.h.Folders() {
		if f.Role == "junk" || f.Role == "trash" || !m.on(f.ID).Has(readRights|acl.Write) {
			continue
		}
		out[f.ID] = true
	}
	return out
}

// findSender is the account's mail from the sender in the folders, each copy once.
func findSender(m *mailAcct, sd sender, keyword string) ([]senderMessage, error) {
	return findSenderIn(m, senderFolders(m), sd, keyword)
}

// findSenderIn is the account's mail from the sender in the folders given, each copy once.
func findSenderIn(m *mailAcct, folders map[string]bool, sd sender, keyword string) ([]senderMessage, error) {
	var msgs []store.Message
	var where []string
	for f := range folders {
		list, err := m.h.Messages(f)
		if err != nil {
			continue // a damaged folder is stopped and logged by the store
		}
		for _, msg := range list {
			msgs = append(msgs, msg)
			where = append(where, f)
		}
	}
	var found *store.Found
	var lookErr error
	if cond, ok := sd.condition(); ok && len(msgs) > 0 {
		blobs := make([]string, len(msgs))
		for i := range msgs {
			blobs[i] = msgs[i].Blob
		}
		found, lookErr = m.h.Find([]mailtext.Condition{cond}, blobs)
		if errors.Is(lookErr, store.ErrSearchTooBroad) {
			found, lookErr = nil, nil // every message is read
		}
	}
	var out []senderMessage
	for i, msg := range msgs {
		if found != nil && found.Held(i) && !found.Meets(i, 0) {
			continue
		}
		r, done := m.h.SearchReader(msg)
		ok := sd.matches(r.Message.Fields)
		done()
		if ok {
			out = append(out, senderMessage{folder: where[i], uid: msg.UID, blob: msg.Blob, has: keyword != "" && hasKeyword(msg, keyword)})
		}
	}
	return out, lookErr
}

// senderAccount resolves the account of a Label/applyToSender…: one with a label list, and its mail.
func (c *call) senderAccount(acct *string) (*labelAcct, *mailAcct, *methodError) {
	la, e := c.labelAccount(acct)
	if e != nil {
		return nil, nil, e
	}
	m, e := c.mailAccount(acct)
	if e != nil {
		return nil, nil, e
	}
	return la, m, nil
}

func labelApplyToSender(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string `json:"accountId"`
		LabelID   *string `json:"labelId"`
		From      *string `json:"from"`
		Domain    *string `json:"domain"`
		OnlyCount bool    `json:"onlyCount"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	la, m, e := c.senderAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	sd, e := parseSender(a.From, a.Domain)
	if e != nil {
		return nil, e
	}
	if a.LabelID == nil {
		return nil, invalidArguments("labelId is required.")
	}
	l, err := c.srv.loadLabels(la.mb)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	id, _ := c.resolveID(*a.LabelID)
	label, ok := l.ByID(id)
	if !ok {
		return nil, invalidArguments("labelId is not a label of the account.")
	}
	if a.OnlyCount {
		msgs, err := findSender(m, sd, label.Keyword())
		if err != nil {
			c.srv.log.Error("jmap labels: part of the word index could not be read; those messages were read", "account", c.account.Address, "error", err.Error())
		}
		toLabel := 0
		for _, x := range msgs {
			if !x.has {
				toLabel++
			}
		}
		return map[string]any{"accountId": *a.AccountID, "labelId": label.ID, "found": len(msgs), "toLabel": toLabel}, nil
	}
	if !la.mayWrite {
		return nil, &methodError{Type: "forbidden", Description: "Labelling mail of this account needs the right to set keywords (\"w\") on its folders."}
	}
	run := &senderRun{labelID: label.ID, from: sd.from, domain: sd.domain, running: true, started: c.srv.now()}
	if !c.srv.senderRuns.start(la.mb, run) {
		return nil, &methodError{Type: "runInProgress", Description: "The account's mail is being labelled already: wait for that run to end (Label/applyToSenderStatus)."}
	}
	logArgs := []any{"account", c.account.Address, "owner", la.owner, "tenant", c.account.Tenant}
	c.srv.log.Info("jmap labels: labelling a sender's mail", logArgs...)
	go c.srv.runSender(m, sd, label, run, logArgs)
	status, _ := c.srv.senderRuns.of(la.mb)
	return map[string]any{"accountId": *a.AccountID, "run": status.object()}, nil
}

// runSender is a run, in the background: it finds the sender's mail and puts the label on what has not got it.
func (s *Server) runSender(m *mailAcct, sd sender, label labels.Label, run *senderRun, logArgs []any) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("jmap labels: labelling a sender's mail panicked", append(logArgs, "panic", r)...)
		}
		var found, labelled, had, failed int
		s.senderRuns.update(func() {
			run.running, run.ended = false, s.now()
			found, labelled, had, failed = run.found, run.labelled, run.had, run.failed
		})
		s.log.Info("jmap labels: a sender's mail labelled", append(logArgs, "found", found, "labelled", labelled, "already_labelled", had, "failed", failed)...)
	}()
	msgs, err := findSender(m, sd, label.Keyword())
	if err != nil {
		s.log.Error("jmap labels: part of the word index could not be read; those messages were read", append(logArgs, "error", err.Error())...)
	}
	s.senderRuns.update(func() { run.found, run.searched = len(msgs), true })
	// the messages to label by folder, in the order found, a batch of senderBatch at a time: one fsync a batch
	var order []string
	byFolder := map[string][]uint32{}
	for _, x := range msgs {
		if x.has {
			s.senderRuns.update(func() { run.had++ })
			continue
		}
		if byFolder[x.folder] == nil {
			order = append(order, x.folder)
		}
		byFolder[x.folder] = append(byFolder[x.folder], x.uid)
	}
	for _, f := range order {
		for uids := range slices.Chunk(byFolder[f], senderBatch) {
			res, err := m.h.AddKeywordMany(f, uids, label.Keyword())
			s.senderRuns.update(func() {
				if err != nil { // the folder is gone or its keywords are full, or the write failed
					run.failed += len(uids)
					return
				}
				// a message moved or removed since it was found (Missing) is not counted
				run.labelled += len(res.Added)
				run.had += len(res.Had)
				run.failed += len(res.Refused) // over the keywords a message may have
			})
		}
	}
}

// senderBatch is how many messages a run labels with one write to a folder's log: one fsync for them, and the
// folder's lock held for that long.
const senderBatch = 200

func labelApplyToSenderStatus(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string `json:"accountId"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	la, e := c.labelAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	run, ok := c.srv.senderRuns.of(la.mb)
	if !ok {
		return map[string]any{"accountId": *a.AccountID, "run": nil}, nil
	}
	return map[string]any{"accountId": *a.AccountID, "run": run.object()}, nil
}
