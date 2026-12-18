// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package mailtext is what a search reads of a message (docs/SEARCH-INDEX.md, 4.2 and 4.4): its text as plain
// text, the header fields it looks in, and the words both are made of; and the words of a search. JMAP, IMAP and
// the extensions take their text from it, and so does the word index, so a word the index finds is in the same text the
// final check reads.
package mailtext

import (
	"errors"
	"io"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Message is a parsed message. Parsed and Tree are nil, and everything read from it is empty, when the message is
// beyond the parser's limits.
type Message struct {
	Parsed *mimeparse.Message
	Fields []Field // the top-level header
	Tree   *Part

	r io.ReaderAt
	// the lists of RFC 8621, 4.1.4, built on first use
	listed                  bool
	text, html, attachments []*Part
}

// Read parses the message in the first size bytes of r, which the methods read again. A message the parser
// refuses is not an error; one that cannot be read is.
func Read(r io.ReaderAt, size int64) (*Message, error) {
	msg, err := mimeparse.ParseStructure(r, size, mimeparse.DefaultLimits())
	var refused *mimeparse.Refusal
	switch {
	case errors.As(err, &refused):
		return &Message{r: r}, nil
	case err != nil:
		return nil, err
	}
	return &Message{Parsed: msg, Fields: ReadFields(r, msg.Fields), Tree: buildTree(msg, 0), r: r}, nil
}

// Summary is what the filters and sorts need from a message's header and structure.
type Summary struct {
	From, To, Cc, Bcc string // the field's names and addresses, lower case, for the filters
	FromKey, ToKey    string // the first mailbox's name, or else its address, lower case, for the sorts
	Subject           string // decoded, lower case
	SubjectKey        string // the base subject (RFC 5256, 2.1), lower case
	Sent              time.Time
	HasSent           bool
	HasAttachment     bool
	// the subscriptions view (subscription.go): a List-Unsubscribe with a URI, and the first From mailbox then,
	// its address in lower case and its name as written; whether the topmost Authentication-Results failed
	Unsubscribe        bool
	Sender, SenderName string
	FailedChecks       bool
}

// Summary reads the message's summary.
func (m *Message) Summary() Summary {
	var s Summary
	if m.Parsed == nil {
		return s
	}
	s.From, s.FromKey = addressText(m.Fields, "From")
	s.To, s.ToKey = addressText(m.Fields, "To")
	s.Cc, _ = addressText(m.Fields, "Cc")
	s.Bcc, _ = addressText(m.Fields, "Bcc")
	if raw, ok := LastValue(m.Fields, "Subject"); ok {
		subj := AsText(raw)
		s.Subject = strings.ToLower(subj)
		s.SubjectKey = BaseSubject(subj)
	}
	s.Sent, s.HasSent = sentAt(m.Fields)
	s.HasAttachment = m.HasAttachment()
	subscriptionOf(m.Fields, &s)
	return s
}

// Words are the message's words for the index: those of its subject and addresses first, so a body with more
// distinct words than MaxWords never pushes them out.
func (m *Message) Words() *WordSet {
	ws := headerWords(m.Summary())
	ws.Add(InBody, m.Text())
	return ws
}

func headerWords(s Summary) *WordSet {
	ws := NewWordSet()
	ws.Add(InSubject, s.Subject)
	ws.Add(InFrom, s.From)
	ws.Add(InTo, s.To)
	ws.Add(InCc, s.Cc)
	ws.Add(InBcc, s.Bcc)
	return ws
}
