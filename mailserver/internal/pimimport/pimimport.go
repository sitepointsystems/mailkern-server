// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package pimimport cuts a calendar file (iCalendar, .ics) or a contacts file (vCard, .vcf), as calendar and
// contact programs export them, into the objects a calendar or an address book keeps (M8.6, work item #471;
// docs/MAILSERVER.md section 7). It reads and stores nothing itself: internal/caldav and internal/carddav import
// what it gives with the same checks as a PUT.
//
//   - A calendar file is one or more VCALENDAR objects, each holding any number of events, to-dos and journal
//     entries and the time zones they use. SplitCalendar makes one calendar object of each UID (its main
//     component and the instances changed on their own, RFC 4791 section 4.1) with the VTIMEZONE components it
//     names, and without METHOD (an export often says METHOD:PUBLISH, which a stored object may not).
//   - A contacts file is one or more vCards. SplitContacts gives each card as it is written. A card without a UID
//     (many exports have none) gets one made from its content, so a second import of the same file finds the cards
//     the first made instead of making them again.
//
// A file is cut at its BEGIN and END lines first and each piece is read by ical or vcard on its
// own, so one piece that is not valid is reported and the rest are imported. Every limit is checked before
// anything is allocated for it: the file (MaxFileBytes), a piece (MaxPieceBytes), the pieces (MaxItems), the
// nesting and the calendar's own properties. A file that breaks the frame (a BEGIN without its END, text outside
// an object, not UTF-8) is refused as a whole with *Error, which never quotes the file.
package pimimport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Limits. Each is a constant.
const (
	// MaxFileBytes is the largest file: the control plane's upload limit.
	MaxFileBytes = 10 << 20
	// MaxPieceBytes is the largest single event, to-do, time zone or card, folds and line ends included. A larger
	// one is reported as too_large; the CalDAV and CardDAV limits of one stored object are smaller still.
	MaxPieceBytes = 2 << 20
	// MaxItems is the most pieces a file may hold: events, to-dos, journal entries, time zones and other
	// components of a calendar file, or cards of a contacts file.
	MaxItems = 20_000
	// MaxTimezones is the most VTIMEZONE components a calendar file may hold.
	MaxTimezones = 500
	// maxHeaderBytes is the most bytes of a VCALENDAR's own properties (VERSION, PRODID, X-WR-CALNAME, ...).
	maxHeaderBytes = 64 << 10
	// maxDepth is the deepest components may nest, VCALENDAR at depth 1 (ical's limit).
	maxDepth = 8
	// maxNameBytes is the longest calendar name taken from X-WR-CALNAME.
	maxNameBytes = 200
)

// The reasons a piece is not imported, as Item.Problem says them.
const (
	ProblemInvalid     = "invalid"     // not valid iCalendar or vCard
	ProblemTooLarge    = "too_large"   // larger than MaxPieceBytes
	ProblemUnsupported = "unsupported" // a component a calendar does not keep (VFREEBUSY, X- components, ...)
	ProblemVersion21   = "version_2_1" // a vCard 2.1, which is not read
)

// Error is a file refused as a whole. Reason never quotes the file.
type Error struct {
	// Line is the physical line, from 1; 0 when it is about the whole file.
	Line   int
	Reason string
}

func (e *Error) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("pimimport: refused at line %d: %s", e.Line, e.Reason)
	}
	return "pimimport: refused: " + e.Reason
}

// Item is one object of a file: one to store, or one that is not (Problem says why).
type Item struct {
	// Position is the piece's place in the file, from 1 (for a calendar object, its first component's), and Line
	// the physical line it starts on.
	Position int
	Line     int
	// UID is the object's UID ("" when it could not be read); Comp the component type of a calendar object
	// (VEVENT, VTODO, VJOURNAL), "VCARD" for a card.
	UID  string
	Comp string
	// Data is the object to store; nil when Problem is set.
	Data    []byte
	Problem string
}

// piece is one BEGIN ... END unit of a file, as a slice of it.
type piece struct {
	name  string // the component's name, upper case
	data  []byte // from its BEGIN line to its END line's end
	line  int    // the BEGIN line
}

// line is one content line: its physical lines (folds and line ends included) and the start of its text
// unfolded, enough to tell a BEGIN or an END line.
type line struct {
	start, end int // offsets in the file
	no         int // its first physical line
	head       string
}

// headBytes is how much of a content line is unfolded to read it: "BEGIN:" or "END:" and a name of at most 64
// bytes, with room to tell a longer line apart.
const headBytes = 80

// prepare checks the frame every file has: its size, UTF-8, and a byte order mark, which is dropped.
func prepare(data []byte) ([]byte, error) {
	if len(data) > MaxFileBytes {
		return nil, &Error{Reason: fmt.Sprintf("larger than %d bytes", MaxFileBytes)}
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return nil, &Error{Reason: "not UTF-8"}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, &Error{Reason: "empty"}
	}
	return data, nil
}

// lines calls f with each content line of data in order; a folded line continues the one before it. It stops
// at the first error f returns.
func lines(data []byte, f func(line) error) error {
	var cur line
	open := false
	var head []byte
	no := 0
	for off := 0; off < len(data); {
		end := len(data)
		if i := bytes.IndexByte(data[off:], '\n'); i >= 0 {
			end = off + i + 1
		}
		no++
		phys := bytes.TrimSuffix(bytes.TrimSuffix(data[off:end], []byte{'\n'}), []byte{'\r'})
		if len(phys) > 0 && (phys[0] == ' ' || phys[0] == '\t') {
			if !open {
				return &Error{Line: no, Reason: "a folded line continues no content line"}
			}
			if room := headBytes - len(head); room > 0 {
				head = append(head, phys[1:min(len(phys), 1+room)]...)
			}
			cur.end = end
			off = end
			continue
		}
		if open {
			cur.head = string(head)
			if err := f(cur); err != nil {
				return err
			}
			open = false
		}
		if len(bytes.TrimSpace(phys)) > 0 {
			cur = line{start: off, end: end, no: no}
			head = append(head[:0], phys[:min(len(phys), headBytes)]...)
			open = true
		}
		off = end
	}
	if open {
		cur.head = string(head)
		return f(cur)
	}
	return nil
}

// marker reads a BEGIN or END line: its kind and the name, upper case. Anything else is "".
func marker(head string) (kind, name string) {
	k, n, ok := strings.Cut(head, ":")
	if !ok {
		return "", ""
	}
	switch strings.ToUpper(k) {
	case "BEGIN", "END":
		n = strings.TrimRight(n, " \t")
		if n == "" || len(n) > 64 || strings.ContainsAny(n, ";:\"") {
			return "", ""
		}
		return strings.ToUpper(k), strings.ToUpper(n)
	}
	return "", ""
}

// derivedUID is a UID made from an object's content, the same for the same content: a second import of a file
// whose objects have no UID finds what the first made.
func derivedUID(data []byte) string {
	sum := sha256.Sum256(data)
	h := hex.EncodeToString(sum[:16])
	// a version 4 UUID's form, so a vCard 4.0 reader takes urn:uuid: as a URI it knows
	return "urn:uuid:" + h[0:8] + "-" + h[8:12] + "-4" + h[13:16] + "-8" + h[17:20] + "-" + h[20:32]
}

// clean drops control characters and cuts s to max bytes at a UTF-8 boundary.
func clean(s string, max int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, s))
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
