// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
)

// The dedupe of a linked account's pull (Job.Dedupe, work item #1032): a message has keys that are the same in every
// folder it is in at the source, the source's own (Message.Keys: Gmail's message id) and its Message-ID header. The
// ledger keeps them hashed (keyHash), never as the source gave them, so it holds no message id of a message; a message
// with a key the ledger holds is not stored again.

// maxHeaderPeek is how much of a message is read for its Message-ID: a header longer than that has none here.
const maxHeaderPeek = 64 << 10

// maxMessageID is the longest Message-ID taken (RFC 5322's line limit).
const maxMessageID = 998

// keyHash is how the ledger keeps a dedupe key.
func keyHash(key string) string {
	sum := sha256.Sum256([]byte("mailkern pull key v1\x00" + key))
	return hex.EncodeToString(sum[:16])
}

// kindRank is the order a dedupe job reads the folders in: Inbox, Sent, the others, Junk, Trash.
func kindRank(k Kind) int {
	switch k {
	case KindInbox:
		return 0
	case KindSent:
		return 1
	case KindJunk:
		return 3
	case KindTrash:
		return 4
	}
	return 2
}

// headerMessageID is the message's Message-ID, as "<left@right>" in lower case without its angle brackets, read from
// the start of br without taking it out; "" when the header has none, or none that reads within maxHeaderPeek.
func headerMessageID(br *bufio.Reader) string {
	data, err := br.Peek(maxHeaderPeek)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return ""
	}
	return messageIDIn(data)
}

// messageIDIn finds the Message-ID field in the header at the start of data: the first one, unfolded.
func messageIDIn(data []byte) string {
	var field []byte
	inField := false
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte("\n"))
		data = rest
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 0 {
			break // the end of the header
		}
		if line[0] == ' ' || line[0] == '\t' {
			if inField {
				field = append(field, line...)
			}
			continue
		}
		if inField {
			break
		}
		name, value, ok := bytes.Cut(line, []byte(":"))
		if ok && strings.EqualFold(string(bytes.TrimSpace(name)), "Message-ID") {
			field, inField = append([]byte(nil), value...), true
		}
	}
	if !inField {
		return ""
	}
	return cleanMessageID(string(field))
}

// cleanMessageID is a Message-ID field's value as the keys take it: in lower case, without its angle brackets; "" when
// it is not one.
func cleanMessageID(field string) string {
	v := strings.TrimSpace(field)
	start, end := strings.IndexByte(v, '<'), strings.LastIndexByte(v, '>')
	if start < 0 || end <= start+1 {
		return ""
	}
	id := strings.ToLower(strings.TrimSpace(v[start+1 : end]))
	if id == "" || len(id) > maxMessageID || !strings.Contains(id, "@") || strings.ContainsAny(id, " \t<>") {
		return ""
	}
	return id
}
