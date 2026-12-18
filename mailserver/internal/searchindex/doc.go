// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package searchindex

import (
	"encoding/binary"
	"unicode/utf8"
)

// MaxSortKeyBytes is how much of a sort key a Row keeps, and of a sender's name.
const MaxSortKeyBytes = 64

// MaxSenderBytes is the longest sender address a Row keeps (mailtext.MaxSenderBytes).
const MaxSenderBytes = 254

const (
	idBytes = 16
	minDoc  = idBytes + 1 + 1 + 3
	maxDoc  = idBytes + 1 + binary.MaxVarintLen64 + 3*(1+MaxSortKeyBytes) + 2 + MaxSenderBytes + 1 + MaxSortKeyBytes
)

// ID is a message's blob id.
type ID [idBytes]byte

// Row is what a search needs of a message besides its words, so that it opens no file for it. In the file it is a
// byte of flags, Sent as a signed varint, and the three sort keys, each after its length; with Unsubscribe the
// sender's address and name follow the same way.
type Row struct {
	HasAttachment     bool
	HasSent           bool
	Sent              int64  // the Date field, Unix seconds
	From, To, Subject string // the sort keys; one over MaxSortKeyBytes is cut at a character
	// The subscriptions view (#1156): the message has a List-Unsubscribe with a URI, from Sender (lower case, at
	// most MaxSenderBytes, else none) named SenderName (cut as a sort key). Both are kept only with Unsubscribe.
	Unsubscribe  bool   `json:",omitempty"`
	Sender       string `json:",omitempty"`
	SenderName   string `json:",omitempty"`
	FailedChecks bool   `json:",omitempty"` // the topmost Authentication-Results says the sender failed
}

// The flags of a row.
const (
	rowAttachment = 1 << iota
	rowSent
	rowUnsubscribe
	rowFailedChecks
	rowUnknown
)

// normal is the row as a segment gives it back.
func (r Row) normal() Row {
	if r.Unsubscribe && (r.Sender == "" || len(r.Sender) > MaxSenderBytes) {
		r.Unsubscribe = false
	}
	if !r.Unsubscribe {
		r.Sender, r.SenderName = "", ""
	}
	r.From, r.To, r.Subject, r.SenderName = CutSortKey(r.From), CutSortKey(r.To), CutSortKey(r.Subject), CutSortKey(r.SenderName)
	return r
}

func appendDoc(b []byte, id ID, r Row) []byte {
	r = r.normal()
	var flags byte
	if r.HasAttachment {
		flags |= rowAttachment
	}
	if r.HasSent {
		flags |= rowSent
	}
	if r.Unsubscribe {
		flags |= rowUnsubscribe
	}
	if r.FailedChecks {
		flags |= rowFailedChecks
	}
	b = append(b, id[:]...)
	b = append(b, flags)
	b = binary.AppendVarint(b, r.Sent)
	keys := []string{r.From, r.To, r.Subject}
	if r.Unsubscribe {
		keys = append(keys, r.Sender, r.SenderName)
	}
	for _, key := range keys {
		b = binary.AppendUvarint(b, uint64(len(key))) // one byte up to 127
		b = append(b, key...)
	}
	return b
}

// decodeRow reads the row at the start of b, and how many bytes it takes.
func decodeRow(b []byte) (r Row, size int, ok bool) {
	if len(b) == 0 || b[0] >= rowUnknown {
		return r, 0, false
	}
	r.HasAttachment, r.HasSent = b[0]&rowAttachment != 0, b[0]&rowSent != 0
	r.Unsubscribe, r.FailedChecks = b[0]&rowUnsubscribe != 0, b[0]&rowFailedChecks != 0
	sent, n := binary.Varint(b[1:])
	if n <= 0 {
		return r, 0, false
	}
	r.Sent = sent
	p := parser{b: b[1+n:]}
	for _, key := range []*string{&r.From, &r.To, &r.Subject} {
		*key = string(p.bytes(p.uvarint(MaxSortKeyBytes)))
	}
	if r.Unsubscribe {
		r.Sender = string(p.bytes(p.uvarint(MaxSenderBytes)))
		r.SenderName = string(p.bytes(p.uvarint(MaxSortKeyBytes)))
		if r.Sender == "" {
			return r, 0, false
		}
	}
	return r, len(b) - len(p.b), !p.bad
}

// CutSortKey shortens a sort key to at most MaxSortKeyBytes, at the start of a character.
func CutSortKey(s string) string {
	if len(s) <= MaxSortKeyBytes {
		return s
	}
	n := MaxSortKeyBytes
	for n > MaxSortKeyBytes-utf8.UTFMax && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
