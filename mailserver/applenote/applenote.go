// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package applenote is the format of a note as Apple's Notes app keeps it on an IMAP account (work item #730,
// docs/MAILSERVER.md section 7): one message per note, in the folder "Notes" or a folder below it. It is the one
// notes store of a mailbox: IMAP serves the messages as they are (the iPhone's Notes switch), JMAP reads and
// writes them as Note objects (jmapd/notes.go), and an extension's notes stand on the same messages.
//
// A note message (from documented captures of the Notes app and the open implementations that read them; not
// from a trace of a device of ours):
//
//	Date: <when the note was last changed>
//	From: <the account's address>
//	X-Uniform-Type-Identifier: com.apple.mail-note
//	Content-Type: text/html; charset=utf-8
//	Content-Transfer-Encoding: 7bit | quoted-printable
//	Mime-Version: 1.0
//	X-Universally-Unique-Identifier: <the note's identifier, the same across edits>
//	X-Mail-Created-Date: <when the note was made>
//	Subject: <the title: the note's first line>
//	Keywords: <the note's categories, when it has any (written by Mailkern; see below)>
//	Message-Id: <identifier@domain>
//
//	<html><head></head><body><div>first line</div><div>second line</div></body></html>
//
// Categories (work item #781): an extension's notes may carry categories, and Apple's format has no field for
// them. They are kept in the standard Keywords field of RFC 5322 (section 3.6.5), a comma-separated list, each
// category that is not plain ASCII text an RFC 2047 encoded word. The Notes app does not know the field: a note it
// edits loses its categories, which is the price of not inventing a format of our own.
//
// A note is never changed in place: an edit appends the new version under the same identifier and expunges the
// old one, so between the two a folder may hold two versions; the newer counts. A message in the Notes folders
// without the type header is a plain message, not a note.
//
// What is not verified: notes with attachments (Apple writes a multipart message; the exact structure is not
// documented), so this package writes only single-part HTML notes and readers treat other parts as read-only
// attachments; and whether the Notes app of every version honours folders below "Notes" as note folders.
package applenote

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html"
	"mime"
	"mime/quotedprintable"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The header fields that make a message a note.
const (
	TypeField    = "X-Uniform-Type-Identifier"
	TypeValue    = "com.apple.mail-note"
	UIDField     = "X-Universally-Unique-Identifier"
	CreatedField = "X-Mail-Created-Date"
	// KeywordsField holds the categories.
	KeywordsField = "Keywords"
	// Folder is the top folder of the notes; the folders below it hold notes too.
	Folder = "Notes"
	// Delimiter is the store's folder hierarchy delimiter (store.FolderDelimiter).
	Delimiter = "/"
)

// The limits of a note written through this package.
const (
	MaxHTML  = 1 << 20 // bytes of the HTML body
	MaxTitle = 900     // bytes of the title, so its Subject line stays within 998 bytes when it has no space
	MaxUID   = 128     // bytes of an identifier
	// MaxCategories and MaxCategory bound the categories of a note: how many, and the bytes of one.
	MaxCategories = 50
	MaxCategory   = 255
)

// InNotes reports whether a folder (by full name) holds notes: "Notes" and every folder below it.
func InNotes(folder string) bool {
	return folder == Folder || strings.HasPrefix(folder, Folder+Delimiter)
}

// IsNoteType reports whether a value of the type field says note.
func IsNoteType(v string) bool { return strings.EqualFold(strings.TrimSpace(v), TypeValue) }

// ValidUID: 1 to MaxUID bytes of letters, digits, '-', '_' and '.', as the identifiers Apple writes (upper-case
// UUIDs) and any a client may choose.
func ValidUID(s string) bool {
	if s == "" || len(s) > MaxUID {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// NoteID is the id of a note under its identifier: stable across edits, restarts and protocols. A note message
// without an identifier is named by its blob (key "blob:" and the blob id), so it keeps its id while it lasts.
func NoteID(key string) string {
	sum := sha256.Sum256([]byte("mailkern note\x00" + key))
	return "n" + hex.EncodeToString(sum[:12])
}

// Note is what a note message is built from.
type Note struct {
	UID     string    // required, ValidUID
	Title   string    // the Subject; one line
	HTML    string    // the body: an HTML document or a fragment, wrapped in html and body when it is one
	Created time.Time // X-Mail-Created-Date
	Updated time.Time // Date
	// Categories are written in the Keywords field; empty ones and repeats are dropped.
	Categories []string
	From       string // the account's address
	Domain     string // for the Message-Id
}

// Errors of Build.
var (
	ErrUID   = errors.New("applenote: the identifier is not one")
	ErrTitle = errors.New("applenote: the title is too long or holds a control character")
	ErrHTML  = errors.New("applenote: the HTML body is too long or not UTF-8")
	// ErrCategories is a list of categories CleanCategories refuses.
	ErrCategories = errors.New("applenote: too many categories, or one too long or with a control character")
)

// dateFormat is RFC 5322's date-time, as the Notes app writes it.
const dateFormat = "Mon, 2 Jan 2006 15:04:05 -0700"

// Build writes a note message, with CRLF line ends.
func Build(n Note) ([]byte, error) {
	if !ValidUID(n.UID) {
		return nil, ErrUID
	}
	if len(n.Title) > MaxTitle || !utf8.ValidString(n.Title) || strings.ContainsFunc(n.Title, unicode.IsControl) {
		return nil, ErrTitle
	}
	body := Document(n.HTML)
	if len(n.HTML) > MaxHTML || !utf8.ValidString(n.HTML) {
		return nil, ErrHTML
	}
	cats, ok := CleanCategories(n.Categories)
	if !ok {
		return nil, ErrCategories
	}
	var out bytes.Buffer
	out.WriteString("Date: " + n.Updated.Format(dateFormat) + "\r\n")
	if n.From != "" && !strings.ContainsAny(n.From, "\r\n") {
		out.WriteString("From: " + n.From + "\r\n")
	}
	out.WriteString(TypeField + ": " + TypeValue + "\r\n")
	out.WriteString("Content-Type: text/html;\r\n\tcharset=utf-8\r\n")
	enc := "7bit"
	if !plain7bit(body) {
		enc = "quoted-printable"
	}
	out.WriteString("Content-Transfer-Encoding: " + enc + "\r\n")
	out.WriteString("Mime-Version: 1.0\r\n")
	out.WriteString(UIDField + ": " + n.UID + "\r\n")
	out.WriteString(CreatedField + ": " + n.Created.Format(dateFormat) + "\r\n")
	writeSubject(&out, n.Title)
	writeKeywords(&out, cats)
	domain := n.Domain
	if domain == "" || strings.ContainsAny(domain, "\r\n<>@ ") {
		domain = "mailkern.invalid"
	}
	out.WriteString("Message-Id: <" + n.UID + "@" + domain + ">\r\n")
	out.WriteString("\r\n")
	if enc == "7bit" {
		out.WriteString(crlf(body))
		out.WriteString("\r\n")
	} else {
		w := quotedprintable.NewWriter(&out)
		_, _ = w.Write([]byte(crlf(body)))
		_ = w.Close()
		out.WriteString("\r\n")
	}
	return out.Bytes(), nil
}

// Document is the HTML as a whole document: as it is when it has an html element, else wrapped as Apple wraps a
// note's body.
func Document(h string) string {
	if strings.Contains(strings.ToLower(h), "<html") {
		return h
	}
	return "<html><head></head><body>" + h + "</body></html>"
}

// FromText is plain text as note HTML: a div per line, an empty line as a div with a line break, as the Notes app
// writes them.
func FromText(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if line == "" {
			b.WriteString("<div><br></div>")
			continue
		}
		b.WriteString("<div>" + html.EscapeString(line) + "</div>")
	}
	return b.String()
}

// TitleOf is a title from a note's text: its first line that is not empty, at most 100 characters.
func TitleOf(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, line))
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > 100 {
			line = string(r[:100])
		}
		return line
	}
	return ""
}

// lowerASCII is s with its ASCII letters in lower case and every byte in its place, so an index into it is one into s:
// strings.ToLower changes the length of some letters, such as the Kelvin sign.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// blockTags end a line in the text of a note.
var blockTags = map[string]bool{
	"div": true, "p": true, "li": true, "ul": true, "ol": true, "tr": true, "table": true, "blockquote": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "pre": true, "hr": true,
}

// Text is a note's HTML as plain text: a line per block and per line break, tags dropped, the content of head,
// script and style left out, entities decoded, no trailing line breaks. It is a projection for search and for
// clients without HTML, not a renderer.
func Text(doc string) string {
	var b strings.Builder
	low := lowerASCII(doc)
	newline := func() {
		if s := b.String(); s != "" && !strings.HasSuffix(s, "\n") {
			b.WriteByte('\n')
		}
	}
	for i := 0; i < len(doc); {
		lt := strings.IndexByte(doc[i:], '<')
		if lt < 0 {
			b.WriteString(doc[i:])
			break
		}
		b.WriteString(doc[i : i+lt])
		i += lt
		gt := strings.IndexByte(doc[i:], '>')
		if gt < 0 {
			b.WriteString(doc[i:]) // not a tag: text
			break
		}
		tag := low[i+1 : i+gt]
		i += gt + 1
		closing := strings.HasPrefix(tag, "/")
		name := strings.TrimPrefix(tag, "/")
		if j := strings.IndexAny(name, " \t\r\n/"); j >= 0 {
			name = name[:j]
		}
		switch {
		case !closing && (name == "head" || name == "script" || name == "style"):
			if end := strings.Index(low[i:], "</"+name); end >= 0 {
				i += end
			} else {
				i = len(doc)
			}
		case name == "br" && !closing:
			b.WriteByte('\n')
		case blockTags[name]:
			newline()
		}
	}
	s := strings.ReplaceAll(html.UnescapeString(b.String()), " ", " ")
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	return strings.TrimRight(s, "\n")
}

// writeSubject writes the title, RFC 2047 encoded when it is not ASCII, folded between encoded words.
func writeSubject(out *bytes.Buffer, title string) {
	v := mime.QEncoding.Encode("utf-8", title)
	out.WriteString("Subject:")
	line := len("Subject:")
	for i, word := range strings.Split(v, " ") {
		if i > 0 && line+1+len(word) > 76 {
			out.WriteString("\r\n")
			line = 0
		}
		out.WriteByte(' ')
		out.WriteString(word)
		line += 1 + len(word)
	}
	out.WriteString("\r\n")
}

// CleanCategories trims the categories and drops the empty ones and repeats; false when there are more than
// MaxCategories, or one is longer than MaxCategory bytes, is not UTF-8 or holds a control character.
func CleanCategories(in []string) ([]string, bool) {
	var out []string
	for _, c := range in {
		c = strings.TrimSpace(c)
		if len(c) > MaxCategory || !utf8.ValidString(c) || strings.ContainsFunc(c, unicode.IsControl) {
			return nil, false
		}
		if c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out, len(out) <= MaxCategories
}

// keywordWord is one category as the Keywords field holds it: as it is when it is printable ASCII without a
// character the list or an encoded word would read otherwise, else RFC 2047 "B" encoded words, each at most 75
// characters, cut between characters.
func keywordWord(c string) string {
	plain := !strings.Contains(c, "=?")
	for i := 0; i < len(c) && plain; i++ {
		b := c[i]
		plain = b >= 0x20 && b < 0x7f && !strings.ContainsRune(",\\\"()<>;:@[]", rune(b))
	}
	if plain {
		return c
	}
	var words []string
	for c != "" {
		n := min(len(c), 45) // 45 bytes are 60 base64 characters, 72 with the frame
		for n < len(c) && n > 1 && !utf8.RuneStart(c[n]) {
			n--
		}
		words = append(words, "=?utf-8?b?"+base64.StdEncoding.EncodeToString([]byte(c[:n]))+"?=")
		c = c[n:]
	}
	return strings.Join(words, " ")
}

// writeKeywords writes the Keywords field, folded between words; nothing for no categories.
func writeKeywords(out *bytes.Buffer, cats []string) {
	if len(cats) == 0 {
		return
	}
	out.WriteString(KeywordsField + ":")
	line := len(KeywordsField) + 1
	for i, c := range cats {
		for _, part := range strings.Split(keywordWord(c), " ") {
			if line+2+len(part) > 76 && line > len(KeywordsField)+1 {
				out.WriteString("\r\n")
				line = 0
			}
			out.WriteByte(' ')
			out.WriteString(part)
			line += 1 + len(part)
		}
		if i < len(cats)-1 {
			out.WriteByte(',')
			line++
		}
	}
	out.WriteString("\r\n")
}

// ParseCategories reads the categories of a Keywords field's value: split at the commas outside quoted strings,
// quotes removed, encoded words decoded, then cleaned (an entry CleanCategories would refuse is dropped, and so is
// everything after the first MaxCategories).
func ParseCategories(v string) []string {
	var parts []string
	var b strings.Builder
	quoted, escaped := false, false
	for _, r := range v {
		switch {
		case escaped:
			b.WriteRune(r)
			escaped = false
		case quoted && r == '\\':
			escaped = true
		case r == '"':
			quoted = !quoted
		case r == ',' && !quoted:
			parts = append(parts, b.String())
			b.Reset()
		case r == '\r' || r == '\n':
			// unfolding: the line break goes, the white space after it stays
		default:
			b.WriteRune(r)
		}
	}
	parts = append(parts, b.String())
	dec := new(mime.WordDecoder)
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if d, err := dec.DecodeHeader(p); err == nil {
			p = strings.TrimSpace(d)
		}
		if p == "" || len(p) > MaxCategory || !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) || slices.Contains(out, p) {
			continue
		}
		if out = append(out, p); len(out) == MaxCategories {
			break
		}
	}
	return out
}

// plain7bit: ASCII without NUL or bare CR, every line at most 998 bytes, so the body goes as it is.
func plain7bit(s string) bool {
	line := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 0x80 || c == 0:
			return false
		case c == '\n':
			line = 0
		case c == '\r' && (i+1 >= len(s) || s[i+1] != '\n'):
			return false
		default:
			line++
			if line > 998 {
				return false
			}
		}
	}
	return true
}

// crlf makes every line end CRLF.
func crlf(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	return strings.ReplaceAll(s, "\n", "\r\n")
}
