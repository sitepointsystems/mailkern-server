// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
)

// SubjectTags gives the subject tag of a recipient's tenant (#1555), such as [SPAM], or "" for none. The Resolver may
// implement it (the control plane's Directory does); the mailbox file has no tags.
type SubjectTags interface {
	SubjectTag(recipient string) string
}

// maxTaggedHeader is the most of a message's header section read to find its Subject; past it the message is
// delivered as it came, untagged.
const maxTaggedHeader = 1 << 20

// tagSubject returns msg with tag put in front of the value of its first Subject field (#1555), and how many bytes
// that adds. Only the header section is read ahead, at most maxTaggedHeader; the rest streams through. A Subject
// that already starts with the tag is left as it is, so a message tagged before is not tagged twice. A message
// without a Subject gets "Subject: <tag>" at the end of its header section. A header section that is too long or
// does not end is left as it is. The tag is valid (spam.ValidSubjectTag): printable ASCII, nothing to encode.
//
// The change is made at delivery, after DKIM was verified and its result written into Authentication-Results; the
// message is never signed again, so a signature over Subject no longer verifies later, which the tag's purpose
// accepts (docs/MAILSERVER.md section 4, "Headers we write").
func tagSubject(msg io.Reader, tag string) (io.Reader, int64) {
	br := bufio.NewReaderSize(msg, 4096)
	var head bytes.Buffer
	partial := false // the last chunk was part of a line longer than the buffer
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// a very long line: never a field this rewrites, but it counts towards the limit
			head.Write(line)
			if head.Len() > maxTaggedHeader {
				return io.MultiReader(&head, br), 0
			}
			partial = true
			continue
		}
		if partial && err == nil {
			// the end of a long line, not a field of its own
			head.Write(line)
			partial = false
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return io.MultiReader(&head, bytes.NewReader(line), errReader{err}), 0
		}
		if head.Len()+len(line) > maxTaggedHeader || errors.Is(err, io.EOF) {
			// too long, or no end of the header section: as it came
			head.Write(line)
			return io.MultiReader(&head, br), 0
		}
		trimmed := strings.TrimRight(string(line), "\r\n")
		if trimmed == "" {
			// the end of the header section, without a Subject field
			added := "Subject: " + tag + "\r\n"
			head.WriteString(added)
			head.Write(line)
			return io.MultiReader(&head, br), int64(len(added))
		}
		if len(line) >= 8 && strings.EqualFold(string(line[:8]), "subject:") {
			value := strings.TrimLeft(string(line[8:]), " \t")
			if strings.HasPrefix(value, tag) {
				head.Write(line)
				return io.MultiReader(&head, br), 0
			}
			sep := " "
			if strings.TrimRight(value, "\r\n") == "" {
				sep = "" // an empty first line: the tag alone, any folded lines after it
			}
			tagged := string(line[:8]) + " " + tag + sep + value
			head.WriteString(tagged)
			return io.MultiReader(&head, br), int64(len(tagged) - len(line))
		}
		head.Write(line)
	}
}

// tagRoom is the most bytes tagSubject can add for tag: a new "Subject: <tag>" field.
func tagRoom(tag string) int64 {
	if tag == "" {
		return 0
	}
	return int64(len("Subject: \r\n") + len(tag))
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
