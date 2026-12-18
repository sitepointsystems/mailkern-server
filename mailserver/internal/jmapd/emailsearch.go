// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/searchindex"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// How Email/query finds the messages of a filter (docs/SEARCH-INDEX.md, 4.4).
//
// Every message of the account's folders is looked at, and the filter is evaluated twice. First from memory: the
// folder indexes, and what the word index says of the text conditions and hasAttachment, looked up once for all
// messages. Then, for those whose answer is still open, from the message's file: one the word index does not hold
// yet, a phrase (the index knows a message's words and not their order), and a header condition. Both ways match the
// same, so a search finds the same while the index is being built.

// maxPhraseReads is how many messages that the index holds one query reads to check a phrase, the newest first. Those
// after them are left out. Tests lower it.
var maxPhraseReads = 2_000

// queryRun is one Email/query.
type queryRun struct {
	h     *store.Handle
	ix    *emailIndex
	conds []mailtext.Condition // the text conditions of the filter
	found *store.Found         // what the word index says of each message of ix.all; nil when the query needs nothing of it

	phraseReads int
}

// candidate is one message under a query, its file read only when needed.
type candidate struct {
	q   *queryRun
	i   int // in ix.all
	loc *emailLoc

	row    *searchindex.Row
	file   *openedMessage
	reader *mailtext.Reader // of file, and of an empty message when the file cannot be read
}

// read opens the message. close has to follow.
func (cd *candidate) read() *mailtext.Reader {
	if cd.reader == nil {
		m := &mailtext.Message{}
		if om, err := openMessage(cd.q.h, cd.loc.msg); err == nil {
			cd.file, m = om, om.Message
		}
		cd.reader = mailtext.NewReader(m)
		row := store.SearchRow(cd.reader.Summary())
		cd.row = &row
	}
	return cd.reader
}

// close lets go of the file and the text; the row stays.
func (cd *candidate) close() {
	if cd.file != nil {
		cd.file.close()
	}
	cd.file, cd.reader = nil, nil
}

func (cd *candidate) held() bool { return cd.q.found != nil && cd.q.found.Held(cd.i) }

// summary is the message's row, from the index or else from the file.
func (cd *candidate) summary() *searchindex.Row {
	if cd.row == nil {
		if cd.held() {
			row := cd.q.found.Row(cd.i)
			cd.row = &row
		} else {
			cd.read()
		}
	}
	return cd.row
}

// inThread reports whether all (or some) of the messages of the candidate's thread have a keyword. The keyword
// is in lower case, as the filter keeps it.
func (cd *candidate) inThread(kw string, all bool) bool {
	kw = strings.ToLower(kw)
	for _, loc := range cd.q.ix.threadsOf()[cd.loc.msg.Thread] {
		if hasKeyword(loc.msg, kw) != all {
			return !all
		}
	}
	return all
}

// search gives the messages that match the filter; nil matches every one. left is how many were left out because
// maxPhraseReads came before them.
func (q *queryRun) search(filter *emailFilter) (result []*candidate, left int) {
	all := make([]candidate, len(q.ix.all))
	var open []*candidate
	for i := range all {
		cd := &all[i]
		*cd = candidate{q: q, i: i, loc: &q.ix.all[i]}
		if filter == nil {
			result = append(result, cd)
			continue
		}
		switch filter.eval(cd, false) {
		case passes:
			result = append(result, cd)
		case undecided:
			open = append(open, cd)
		}
	}
	slices.SortStableFunc(open, func(a, b *candidate) int { return b.loc.msg.InternalDate.Compare(a.loc.msg.InternalDate) })
	for _, cd := range open {
		switch filter.eval(cd, true) {
		case passes:
			result = append(result, cd)
		case undecided:
			left++
		}
		cd.close()
	}
	return result, left
}

// verdict is a filter's answer from as far as it was allowed to look.
type verdict int

const (
	undecided verdict = iota // it depends on a condition that has to look further
	passes
	fails
)

// eval answers the filter, from memory only or, with read, from the message's file too. With read it is undecided
// only for a phrase after maxPhraseReads.
func (f *emailFilter) eval(cd *candidate, read bool) verdict {
	var settling, settled, otherwise verdict // a condition that answers settling makes the filter's answer settled
	switch f.operator {
	case "AND":
		settling, settled, otherwise = fails, fails, passes
	case "OR":
		settling, settled, otherwise = passes, passes, fails
	case "NOT":
		settling, settled, otherwise = passes, fails, passes
	default:
		return f.evalCondition(cd, read)
	}
	for _, c := range f.conditions {
		switch c.eval(cd, read) {
		case settling:
			return settled
		case undecided:
			otherwise = undecided
		}
	}
	return otherwise
}

// evalCondition answers a FilterCondition, whose properties must all match.
func (f *emailFilter) evalCondition(cd *candidate, read bool) verdict {
	if !f.matchMemory(cd) {
		return fails
	}
	answer := passes
	if f.hasAttachment != nil {
		switch {
		case !read && !cd.held():
			answer = undecided
		case cd.summary().HasAttachment != *f.hasAttachment:
			return fails
		}
	}
	for _, c := range f.words {
		switch cd.meets(c, read) {
		case fails:
			return fails
		case undecided:
			answer = undecided
		}
	}
	switch {
	case len(f.header) == 0:
	case !read:
		return undecided
	case !f.matchHeader(cd):
		return fails
	}
	return answer
}

// meets answers text condition c of the filter.
func (cd *candidate) meets(c int, read bool) verdict {
	cond, yes := cd.q.conds[c], false
	switch {
	case !cd.held() && !read:
		return undecided
	case !cd.held():
		yes = cd.read().Meets(cond)
	case !cd.q.found.Meets(cd.i, c):
	case !cond.HasPhrase():
		yes = true
	case !read:
		return undecided
	default:
		if cd.reader == nil {
			if cd.q.phraseReads >= maxPhraseReads {
				return undecided
			}
			cd.q.phraseReads++
		}
		yes = cd.read().HasPhrases(cond)
	}
	if yes {
		return passes
	}
	return fails
}

// matchMemory checks the properties answered from the folder indexes, those that walk the thread last.
func (f *emailFilter) matchMemory(cd *candidate) bool {
	m := &cd.loc.msg
	switch {
	case f.inMailbox != "" && cd.loc.folder != f.inMailbox:
		return false
	case slices.Contains(f.inMailboxOtherThan, cd.loc.folder):
		return false
	case f.before != nil && !m.InternalDate.Before(*f.before):
		return false
	case f.after != nil && m.InternalDate.Before(*f.after):
		return false
	case f.minSize != nil && m.Size < *f.minSize:
		return false
	case f.maxSize != nil && m.Size >= *f.maxSize:
		return false
	case f.hasKeyword != "" && !hasKeyword(*m, f.hasKeyword):
		return false
	case f.notKeyword != "" && hasKeyword(*m, f.notKeyword):
		return false
	case f.messageID != "" && !m.MayHaveID(f.messageID):
		return false
	case f.allInThread != "" && !cd.inThread(f.allInThread, true):
		return false
	case f.someInThread != "" && !cd.inThread(f.someInThread, false):
		return false
	case f.noneInThread != "" && cd.inThread(f.noneInThread, false):
		return false
	}
	return true
}

// matchHeader checks the header condition against the fields, read from the file.
func (f *emailFilter) matchHeader(cd *candidate) bool {
	for _, hf := range cd.read().Fields {
		if strings.EqualFold(hf.Name, f.header[0]) && (len(f.header) == 1 || strings.Contains(strings.ToLower(mailtext.AsText(hf.Value)), f.header[1])) {
			return true
		}
	}
	return false
}

// compareSent puts a message without a Date first.
func compareSent(a, b *searchindex.Row) int {
	if a.HasSent != b.HasSent {
		return cmpBool(a.HasSent, b.HasSent)
	}
	return cmp.Compare(a.Sent, b.Sent)
}
