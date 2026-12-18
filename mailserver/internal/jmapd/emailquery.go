package jmapd

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Email/query (RFC 8620, 5.5; RFC 8621, 4.4): every filter condition of RFC 8621 and its sorts.
//
// Mailbox, keyword, date and size come from the folder indexes. The text conditions (text, body, subject and the
// address fields), hasAttachment and the sorts by address, subject and Date come from the mailbox's word index
// (emailsearch.go). A text condition matches from the start of a word: "kvart report" finds a message with a word
// starting with kvart and one starting with report, wherever they stand, and "annual report" in quotes finds those
// two words together. It is one search box's worth of words, so more than mailtext.MaxQueryWords are refused, and
// one without a letter or digit matches no message.
//
// The header condition looks for its text anywhere in the field and reads the file, except for a whole Message-ID:
// the store keeps a key of each message's, so only the message that has it is read.
//
// The thread keyword conditions and sorts look at every message of the thread, in any folder, and
// collapseThreads keeps the first message of each thread in the sorted result (thread.go). Email/queryChanges
// answers cannotCalculateChanges.

// The Email/query sorts (RFC 8621, 4.4.2), advertised as emailQuerySortOptions.
var emailSorts = []string{"receivedAt", "size", "from", "to", "subject", "sentAt", "hasKeyword", "allInThreadHaveKeyword", "someInThreadHaveKeyword"}

// emailFilter is a FilterOperator or a FilterCondition of Email/query.
type emailFilter struct {
	operator   string
	conditions []*emailFilter

	inMailbox                               string
	inMailboxOtherThan                      []string
	before, after                           *time.Time
	minSize, maxSize                        *int64
	hasKeyword, notKeyword                  string
	allInThread, someInThread, noneInThread string
	hasAttachment                           *bool
	words                                   []int // the text conditions, by their place in filterParse.texts
	header                                  []string
	messageID                               string // the store's key of the Message-ID the header condition asks for
}

// filterParse is what the conditions of one filter have in common.
type filterParse struct {
	boxes  mailboxView
	budget int                  // conditions left
	texts  []mailtext.Condition // of every text condition
	rows   bool                 // a condition needs the summary rows
}

// textFields are the text conditions and where each looks; text looks everywhere.
var textFields = map[string][]mailtext.In{
	"text": nil, "body": {mailtext.InBody}, "subject": {mailtext.InSubject},
	"from": {mailtext.InFrom}, "to": {mailtext.InTo}, "cc": {mailtext.InCc}, "bcc": {mailtext.InBcc},
}

func (c *call) parseEmailFilter(raw json.RawMessage, p *filterParse) (*emailFilter, *methodError) {
	if p.budget--; p.budget < 0 {
		return nil, invalidArguments("The filter has too many conditions.")
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, invalidArguments("A filter is not an object.")
	}
	f := &emailFilter{}
	if op, ok := m["operator"]; ok {
		var conds []json.RawMessage
		if json.Unmarshal(op, &f.operator) != nil || (f.operator != "AND" && f.operator != "OR" && f.operator != "NOT") {
			return nil, &methodError{Type: "unsupportedFilter", Description: "The operator is not AND, OR or NOT."}
		}
		if len(m) != 2 || json.Unmarshal(m["conditions"], &conds) != nil || conds == nil {
			return nil, invalidArguments("A FilterOperator has an operator and its conditions.")
		}
		for _, cond := range conds {
			sub, e := c.parseEmailFilter(cond, p)
			if e != nil {
				return nil, e
			}
			f.conditions = append(f.conditions, sub)
		}
		return f, nil
	}
	bad := func(k string) *methodError { return invalidArguments("The filter's " + k + " is not of its type.") }
	for k, raw := range m {
		switch k {
		case "inMailbox":
			var id string
			if json.Unmarshal(raw, &id) != nil {
				return nil, bad(k)
			}
			real, _ := c.resolveID(id)
			f.inMailbox = "-" // matches nothing
			if s, ok := p.boxes.byID[real]; ok {
				f.inMailbox = s.ID
			}
		case "inMailboxOtherThan":
			var ids []string
			if json.Unmarshal(raw, &ids) != nil {
				return nil, bad(k)
			}
			for _, id := range ids {
				real, _ := c.resolveID(id)
				if s, ok := p.boxes.byID[real]; ok {
					f.inMailboxOtherThan = append(f.inMailboxOtherThan, s.ID)
				}
			}
		case "before", "after":
			var s string
			if json.Unmarshal(raw, &s) != nil {
				return nil, bad(k)
			}
			t, ok := utcDate(s)
			if !ok {
				return nil, bad(k)
			}
			if k == "before" {
				f.before = &t
			} else {
				f.after = &t
			}
		case "minSize", "maxSize":
			var n int64
			if json.Unmarshal(raw, &n) != nil || n < 0 {
				return nil, bad(k)
			}
			if k == "minSize" {
				f.minSize = &n
			} else {
				f.maxSize = &n
			}
		case "hasKeyword", "allInThreadHaveKeyword", "someInThreadHaveKeyword", "notKeyword", "noneInThreadHaveKeyword":
			var kw string
			if json.Unmarshal(raw, &kw) != nil || !validKeyword(kw) {
				return nil, bad(k)
			}
			kw = strings.ToLower(kw)
			switch k {
			case "hasKeyword":
				f.hasKeyword = kw
			case "notKeyword":
				f.notKeyword = kw
			case "allInThreadHaveKeyword":
				f.allInThread = kw
			case "someInThreadHaveKeyword":
				f.someInThread = kw
			default:
				f.noneInThread = kw
			}
		case "hasAttachment":
			var b bool
			if json.Unmarshal(raw, &b) != nil {
				return nil, bad(k)
			}
			f.hasAttachment, p.rows = &b, true
		case "header":
			if json.Unmarshal(raw, &f.header) != nil || len(f.header) < 1 || len(f.header) > 2 || f.header[0] == "" {
				return nil, bad(k)
			}
			if len(f.header) == 2 {
				f.header[1] = strings.ToLower(f.header[1])
				if strings.EqualFold(f.header[0], "Message-ID") {
					f.messageID, _ = store.MessageIDKey(f.header[1])
				}
			}
		default:
			in, ok := textFields[k]
			if !ok {
				return nil, &methodError{Type: "unsupportedFilter", Description: "Email cannot be filtered by " + printable(k, 100) + "."}
			}
			var text string
			if json.Unmarshal(raw, &text) != nil || text == "" {
				return nil, bad(k)
			}
			cond, err := mailtext.ParseCondition(text, in...)
			if err != nil {
				return nil, tooBroad("The filter's " + k + " has more than " + strconv.Itoa(mailtext.MaxQueryWords) + " words.")
			}
			f.words = append(f.words, len(p.texts))
			p.texts = append(p.texts, cond)
		}
	}
	return f, nil
}

// tooBroad is the error for a search the server does not carry out: the client should suggest a simpler one (RFC
// 8621, 4.4.1).
func tooBroad(why string) *methodError {
	return &methodError{Type: "unsupportedFilter", Description: why}
}

type emailComparator struct {
	Property    string  `json:"property"`
	IsAscending *bool   `json:"isAscending"`
	Collation   *string `json:"collation"`
	Keyword     *string `json:"keyword"`
}

func compareEmails(a, b *candidate, sorts []emailComparator) int {
	for _, s := range sorts {
		r := 0
		ma, mb := &a.loc.msg, &b.loc.msg
		switch s.Property {
		case "receivedAt":
			r = ma.InternalDate.Compare(mb.InternalDate)
		case "size":
			r = cmpInt(ma.Size, mb.Size)
		case "from":
			r = strings.Compare(a.summary().From, b.summary().From)
		case "to":
			r = strings.Compare(a.summary().To, b.summary().To)
		case "subject":
			r = strings.Compare(a.summary().Subject, b.summary().Subject)
		case "sentAt":
			r = compareSent(a.summary(), b.summary())
		case "allInThreadHaveKeyword", "someInThreadHaveKeyword": // without the keyword first
			all := s.Property == "allInThreadHaveKeyword"
			r = cmpBool(a.inThread(*s.Keyword, all), b.inThread(*s.Keyword, all))
		default: // hasKeyword: without the keyword first
			r = cmpBool(hasKeyword(*ma, *s.Keyword), hasKeyword(*mb, *s.Keyword))
		}
		if s.IsAscending != nil && !*s.IsAscending {
			r = -r
		}
		if r != 0 {
			return r
		}
	}
	return strings.Compare(a.loc.msg.Blob, b.loc.msg.Blob)
}

func cmpInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	}
	return 1
}

func emailQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID       *string            `json:"accountId"`
		Filter          *json.RawMessage   `json:"filter"`
		Sort            *[]emailComparator `json:"sort"`
		Position        int64              `json:"position"`
		Anchor          *string            `json:"anchor"`
		AnchorOffset    int64              `json:"anchorOffset"`
		Limit           *int64             `json:"limit"`
		CalculateTotal  bool               `json:"calculateTotal"`
		CollapseThreads bool               `json:"collapseThreads"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	var filter *emailFilter
	p := &filterParse{budget: maxFilterConditions}
	if a.Filter != nil && string(*a.Filter) != "null" {
		p.boxes = m.names()
		if filter, e = c.parseEmailFilter(*a.Filter, p); e != nil {
			return nil, e
		}
	}
	sorts := []emailComparator{{Property: "receivedAt", IsAscending: new(bool)}} // newest first
	if a.Sort != nil {
		sorts = *a.Sort
		for _, s := range sorts {
			switch {
			case !slices.Contains(emailSorts, s.Property) || s.Collation != nil:
				return nil, &methodError{Type: "unsupportedSort", Description: "Email sorts by " + strings.Join(emailSorts, ", ") + ", without a collation."}
			case strings.HasSuffix(s.Property, "Keyword") && (s.Keyword == nil || !validKeyword(*s.Keyword)):
				return nil, invalidArguments("A keyword sort needs a keyword.")
			case !strings.HasSuffix(s.Property, "Keyword") && s.Keyword != nil:
				return nil, invalidArguments("Only the keyword sorts take a keyword.")
			}
		}
	}
	if a.Limit != nil && *a.Limit < 0 {
		return nil, invalidArguments("limit must not be negative.")
	}
	ix, err := m.index()
	if err != nil {
		return nil, c.storeFailed(err)
	}
	q := &queryRun{h: m.h, ix: &ix, conds: p.texts}
	sortRows := slices.ContainsFunc(sorts, func(s emailComparator) bool {
		return slices.Contains([]string{"from", "to", "subject", "sentAt"}, s.Property)
	})
	if len(p.texts) > 0 || p.rows || sortRows {
		blobs := make([]string, len(ix.all))
		for i := range ix.all {
			blobs[i] = ix.all[i].msg.Blob
		}
		q.found, err = m.h.Find(p.texts, blobs)
		if errors.Is(err, store.ErrSearchTooBroad) {
			return nil, tooBroad("The words of the filter are the start of too many words: use longer ones, or fewer.")
		}
		if err != nil { // the messages it could not answer for are read
			c.srv.log.Error("jmap search: part of the word index could not be read", "account", c.account.Address, "error", err.Error())
		}
	}
	result, left := q.search(filter)
	if left > 0 {
		c.srv.log.Warn("jmap search: a phrase was looked for in the newest messages only", "account", c.account.Address, "read", q.phraseReads, "left_out", left)
	}
	if sortRows {
		for _, cd := range result {
			cd.summary()
			cd.close()
		}
	}
	slices.SortStableFunc(result, func(x, y *candidate) int { return compareEmails(x, y, sorts) })
	if a.CollapseThreads {
		seen := map[string]bool{}
		result = slices.DeleteFunc(result, func(cd *candidate) bool {
			t := cd.loc.msg.Thread
			if seen[t] {
				return true
			}
			seen[t] = true
			return false
		})
	}

	total := int64(len(result))
	start := a.Position
	if a.Anchor != nil {
		real, _ := c.resolveID(*a.Anchor)
		i := slices.IndexFunc(result, func(cd *candidate) bool { return emailID(cd.loc.msg.Blob) == real })
		if i < 0 {
			return nil, &methodError{Type: "anchorNotFound"}
		}
		start = int64(i) + a.AnchorOffset
	} else if start < 0 {
		start += total
	}
	start = min(max(start, 0), total)
	limit, clamped := int64(maxQueryLimit), true
	if a.Limit != nil && *a.Limit <= maxQueryLimit {
		limit, clamped = *a.Limit, false
	}
	end := min(total, start+limit)
	ids := []string{}
	for _, cd := range result[start:end] {
		ids = append(ids, emailID(cd.loc.msg.Blob))
	}
	out := map[string]any{
		"accountId": *a.AccountID, "queryState": ix.state, "canCalculateChanges": false, "collapseThreads": a.CollapseThreads,
		"position": start, "ids": ids,
	}
	if clamped {
		out["limit"] = limit
	}
	if a.CalculateTotal {
		out["total"] = total
	}
	return out, nil
}

const maxFilterConditions = 256

func emailQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID       *string          `json:"accountId"`
		Filter          *json.RawMessage `json:"filter"`
		Sort            *json.RawMessage `json:"sort"`
		SinceQueryState *string          `json:"sinceQueryState"`
		MaxChanges      *int64           `json:"maxChanges"`
		UpToID          *string          `json:"upToId"`
		CalculateTotal  bool             `json:"calculateTotal"`
		CollapseThreads bool             `json:"collapseThreads"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailAccount(a.AccountID); e != nil {
		return nil, e
	}
	return nil, &methodError{Type: "cannotCalculateChanges", Description: "Query the emails again."}
}

// utcDate reads a UTCDate (RFC 8620, 1.4): RFC 3339 with the time zone "Z" and an upper-case T.
func utcDate(s string) (time.Time, bool) {
	if !strings.HasSuffix(s, "Z") || strings.Count(s, "T") != 1 {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}
