// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imapd

import (
	"errors"
	"io"
	"mime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// How SEARCH finds the messages of its keys (docs/SEARCH-INDEX.md, 4.10 and "5.6 as built", decision D14).
//
// BODY, TEXT, SUBJECT, FROM, TO, CC and BCC are answered as Email/query answers them: the words of the string, each
// from the start of a word, from the mailbox's word index. Every message of the folder is looked at twice. First from
// memory: the folder's index, and what the word index says. Then, for those whose answer is still open, from the
// message's file: one the word index does not hold yet, the order of a phrase's words, and the keys no index answers
// (HEADER, and the SENT dates). Both ways match the same, so a search finds the same while the index is being built.

// maxPhraseReads is how many messages that the index holds one search reads to check a phrase, the newest first, as in
// Email/query. Those after them are left out. Tests lower it.
var maxPhraseReads = 2_000

var wordFields = map[string][]mailtext.In{
	"BODY": {mailtext.InBody}, "TEXT": nil, "SUBJECT": {mailtext.InSubject}, "FROM": {mailtext.InFrom},
	"TO": {mailtext.InTo}, "CC": {mailtext.InCc}, "BCC": {mailtext.InBcc},
}

// conditions gathers the text conditions of the keys and numbers them. An empty string has no words to look for: it
// asks whether there is such a field (RFC 3501, 6.4.4), and every message has a text.
func (k *searchKey) conditions(conds []mailtext.Condition) ([]mailtext.Condition, error) {
	if in, ok := wordFields[k.op]; ok {
		switch {
		case k.str != "":
			c, err := mailtext.ParseCondition(k.str, in...)
			if err != nil {
				return nil, err
			}
			k.cond = len(conds)
			return append(conds, c), nil
		case k.op == "BODY" || k.op == "TEXT":
			k.op = "ALL"
		default:
			k.op, k.field = "HEADER", k.op
		}
	}
	for _, kid := range k.kids {
		var err error
		if conds, err = kid.conditions(conds); err != nil {
			return nil, err
		}
	}
	return conds, nil
}

func (s *session) search(tag string, p *parser, byUID bool) {
	cmd := "SEARCH"
	if byUID {
		cmd = "UID SEARCH"
	}
	if s.state != stateSelected {
		s.bad(tag, cmd+" needs a selected folder")
		return
	}
	prog, err := p.searchProgram()
	if errors.Is(err, errBadCharset) {
		s.tagged(tag, "NO", "[BADCHARSET (US-ASCII UTF-8)] Unknown charset")
		return
	}
	if err != nil {
		s.bad(tag, cmd+" criteria not understood")
		return
	}
	conds, err := prog.conditions(nil)
	if err != nil {
		s.tagged(tag, "NO", "[LIMIT] At most "+strconv.Itoa(mailtext.MaxQueryWords)+" words in one search key")
		return
	}
	var hits []string
	if n := len(s.sel.uids); n > 0 {
		targets, err := s.targets(seqSet{{1, 0}}, false)
		if err != nil {
			s.storeFailed(tag, err)
			return
		}
		run := &searchRun{s: s, conds: conds, maxSeq: uint32(n), maxUID: s.sel.uids[n-1]}
		found, err := run.find(prog, targets)
		if errors.Is(err, store.ErrSearchTooBroad) {
			s.tagged(tag, "NO", "[LIMIT] The words are the start of too many words: use longer ones, or fewer")
			return
		}
		for i, t := range targets {
			switch {
			case !found[i]:
			case byUID:
				hits = append(hits, uidString(t.msg.UID))
			default:
				hits = append(hits, strconv.Itoa(t.seq))
			}
		}
	}
	line := "SEARCH"
	if len(hits) > 0 {
		line += " " + strings.Join(hits, " ")
	}
	s.untagged(line)
	s.srv.counts.add(CountSearch)
	s.tagged(tag, "OK", cmd+" completed")
}

// searchRun is one SEARCH.
type searchRun struct {
	s              *session
	conds          []mailtext.Condition
	index          *store.Found // what the word index says of each target; nil without a text condition
	maxSeq, maxUID uint32
	phraseReads    int
}

// find reports which of the targets match. ErrSearchTooBroad is its only error.
func (r *searchRun) find(prog *searchKey, targets []target) ([]bool, error) {
	found := make([]bool, len(targets))
	if len(r.conds) > 0 {
		blobs := make([]string, len(targets))
		for i, t := range targets {
			blobs[i] = t.msg.Blob
		}
		var err error
		r.index, err = r.s.sel.h.Find(r.conds, blobs)
		if errors.Is(err, store.ErrSearchTooBroad) {
			return nil, err
		}
		if err != nil { // the messages it could not answer for are read
			r.s.srv.log.Error("imap search: part of the word index could not be read", r.s.logAttrs("account", r.s.account.Address, "error", err.Error())...)
		}
	}
	var open []int
	for i, t := range targets {
		switch r.eval(prog, &searchMsg{i: i, t: t}) {
		case matches:
			found[i] = true
		case undecided:
			open = append(open, i)
		}
	}
	slices.SortStableFunc(open, func(a, b int) int { return targets[b].msg.InternalDate.Compare(targets[a].msg.InternalDate) })
	left := 0
	for _, i := range open {
		if r.s.ctx.Err() != nil {
			break
		}
		m := &searchMsg{i: i, t: targets[i], read: true, d: &msgData{h: r.s.sel.h, m: targets[i].msg}}
		switch r.eval(prog, m) {
		case matches:
			found[i] = true
		case undecided:
			left++
		}
		m.close()
	}
	if left > 0 {
		r.s.srv.log.Warn("imap search: a phrase was looked for in the newest messages only", r.s.logAttrs("account", r.s.account.Address, "read", r.phraseReads, "left_out", left)...)
	}
	return found, nil
}

// searchMsg is one message under a search. Its file is opened only with read, and then only for a key that needs it.
type searchMsg struct {
	i     int // in the targets
	t     target
	read  bool
	d     *msgData         // for the header as written
	words *mailtext.Reader // for the text conditions
	letGo func()
}

func (m *searchMsg) reader(h *store.Handle) *mailtext.Reader {
	if m.words == nil {
		m.words, m.letGo = h.SearchReader(m.t.msg)
	}
	return m.words
}

func (m *searchMsg) close() {
	m.d.close()
	if m.letGo != nil {
		m.letGo()
	}
}

// verdict is a key's answer from as far as it was allowed to look.
type verdict int

const (
	undecided verdict = iota // it depends on a key that has to look further
	matches
	fails
)

func verdictOf(yes bool) verdict {
	if yes {
		return matches
	}
	return fails
}

// eval answers a key, from memory only or, with m.read, from the message's file too. With it, only a phrase after
// maxPhraseReads is undecided.
func (r *searchRun) eval(k *searchKey, m *searchMsg) verdict {
	msg := m.t.msg
	switch k.op {
	case "AND", "OR":
		settled, otherwise := fails, matches
		if k.op == "OR" {
			settled, otherwise = matches, fails
		}
		for _, kid := range k.kids {
			switch r.eval(kid, m) {
			case settled:
				return settled
			case undecided:
				otherwise = undecided
			}
		}
		return otherwise
	case "NOT":
		switch r.eval(k.kids[0], m) {
		case matches:
			return fails
		case fails:
			return matches
		}
		return undecided
	case "ALL", "OLD":
		return matches
	case "NEW", "RECENT":
		return fails // no session sees \Recent here (RFC 9051 dropped it)
	case "ANSWERED", "DELETED", "DRAFT", "FLAGGED", "SEEN":
		f, _ := systemFlag(k.op)
		return verdictOf(msg.Flags&f != 0)
	case "UNANSWERED", "UNDELETED", "UNDRAFT", "UNFLAGGED", "UNSEEN":
		f, _ := systemFlag(k.op[2:])
		return verdictOf(msg.Flags&f == 0)
	case "KEYWORD", "UNKEYWORD":
		has := slices.ContainsFunc(msg.Keywords, func(kw string) bool { return strings.EqualFold(kw, k.str) })
		return verdictOf(has == (k.op == "KEYWORD"))
	case "LARGER":
		return verdictOf(msg.Size > k.n)
	case "SMALLER":
		return verdictOf(msg.Size < k.n)
	case "SEQ":
		if k.resolved == nil {
			k.resolved = k.set.resolve(r.maxSeq)
		}
		return verdictOf(k.resolved.contains(uint32(m.t.seq)))
	case "UID":
		if k.resolved == nil {
			k.resolved = k.set.resolve(r.maxUID)
		}
		return verdictOf(k.resolved.contains(msg.UID))
	case "BEFORE", "ON", "SINCE":
		return verdictOf(compareDate(k.op, msg.InternalDate, k.date))
	case "BODY", "TEXT", "SUBJECT", "FROM", "TO", "CC", "BCC":
		return r.meets(k.cond, m)
	}
	if !m.read {
		return undecided
	}
	switch k.op {
	case "SENTBEFORE", "SENTON", "SENTSINCE":
		sent := msg.InternalDate
		if pm, err := m.d.parse(); err == nil && pm.Date != nil && pm.Date.Valid && pm.Date.Time != nil {
			sent = *pm.Date.Time
		}
		return verdictOf(compareDate(k.op[4:], sent, k.date))
	case "HEADER":
		return verdictOf(m.header(k.field, k.str))
	}
	return fails
}

// meets answers text condition c.
func (r *searchRun) meets(c int, m *searchMsg) verdict {
	cond, held := r.conds[c], r.index.Held(m.i)
	switch {
	case held && !r.index.Meets(m.i, c):
		return fails
	case held && !cond.HasPhrase():
		return matches
	case !m.read:
		return undecided
	case !held:
		return verdictOf(m.reader(r.s.sel.h).Meets(cond))
	}
	if m.words == nil {
		if r.phraseReads >= maxPhraseReads {
			return undecided
		}
		r.phraseReads++
	}
	return verdictOf(m.reader(r.s.sel.h).HasPhrases(cond))
}

// compareDate compares calendar dates, disregarding time and time zone (RFC 3501, 6.4.4).
func compareDate(op string, t, day time.Time) bool {
	y, mo, d := t.Date()
	got := time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
	switch op {
	case "BEFORE":
		return got.Before(day)
	case "ON":
		return got.Equal(day)
	}
	return !got.Before(day) // SINCE
}

var wordDecoder = &mime.WordDecoder{}

// header reports whether a field of that name of the top-level header contains needle anywhere, as written or with its
// RFC 2047 words decoded. An empty needle matches a field that is there.
func (m *searchMsg) header(name, needle string) bool {
	pm, err := m.d.parse()
	if err != nil {
		return false
	}
	for _, f := range pm.Fields {
		if !strings.EqualFold(f.Name, name) {
			continue
		}
		n := f.Range.End - f.Range.Start
		if n > maxFieldsSection {
			n = maxFieldsSection
		}
		buf := make([]byte, n)
		if _, err := m.d.ra.ReadAt(buf, f.Range.Start); err != nil && !errors.Is(err, io.EOF) {
			return false
		}
		value := string(buf)
		if i := strings.IndexByte(value, ':'); i >= 0 {
			value = value[i+1:]
		}
		value = strings.TrimSpace(strings.NewReplacer("\r\n", "", "\n", "").Replace(value))
		if needle == "" || containsFold(value, needle) {
			return true
		}
		if dec, err := wordDecoder.DecodeHeader(value); err == nil && containsFold(dec, needle) {
			return true
		}
	}
	return false
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}
