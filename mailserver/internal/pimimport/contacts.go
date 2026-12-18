// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pimimport

import (
	"bytes"
	"regexp"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// version21 finds a VERSION:2.1 line, to tell a vCard 2.1 (which vcard does not read) from one that is
// broken.
var version21 = regexp.MustCompile(`(?im)^VERSION[ \t]*:[ \t]*2\.1[ \t]*\r?$`)

// SplitContacts cuts a contacts file into its vCards. A card with a UID is given as the file writes it; one
// without gets a UID made from its content, and is written again with it. A card that is not valid, too large or
// a vCard 2.1 is an Item with its Problem; the rest are imported.
func SplitContacts(data []byte) ([]Item, error) {
	data, err := prepare(data)
	if err != nil {
		return nil, err
	}
	var pieces []piece
	open := false
	var cur piece
	start := 0
	err = lines(data, func(l line) error {
		kind, name := marker(l.head)
		switch {
		case !open && kind == "BEGIN" && name == "VCARD":
			if len(pieces) >= MaxItems {
				return &Error{Line: l.no, Reason: "more than the most cards a file may hold"}
			}
			open, cur, start = true, piece{name: name, line: l.no}, l.start
		case !open:
			return &Error{Line: l.no, Reason: "text outside a vCard"}
		case kind == "BEGIN":
			return &Error{Line: l.no, Reason: "a BEGIN inside a vCard"}
		case kind == "END":
			if name != "VCARD" {
				return &Error{Line: l.no, Reason: "an END that closes no BEGIN"}
			}
			cur.data = data[start:l.end]
			pieces = append(pieces, cur)
			open = false
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if open {
		return nil, &Error{Reason: "the file ends inside a vCard"}
	}
	out := make([]Item, 0, len(pieces))
	for i, p := range pieces {
		it := Item{Position: i + 1, Line: p.line, Comp: "VCARD"}
		if len(p.data) > MaxPieceBytes {
			it.Problem = ProblemTooLarge
			out = append(out, it)
			continue
		}
		if version21.Match(p.data) {
			// some read as cards, but none is one an address book keeps
			it.Problem = ProblemVersion21
			out = append(out, it)
			continue
		}
		card, err := vcard.Parse(p.data)
		if err != nil {
			it.Problem = ProblemInvalid
			out = append(out, it)
			continue
		}
		if u := card.Prop("UID"); u != nil && len(bytes.TrimSpace([]byte(u.Value))) > 0 {
			it.UID, it.Data = u.Value, p.data
			out = append(out, it)
			continue
		}
		// made from the card as written again, so line ends and folds do not change it
		enc, err := card.Encode()
		if err != nil {
			it.Problem = ProblemInvalid
			out = append(out, it)
			continue
		}
		it.UID = derivedUID(enc)
		// The UID goes right after VERSION (or last, in a card without one, which the address book refuses anyway).
		props := make([]vcard.Property, 0, len(card.Props)+1)
		placed := false
		for _, pr := range card.Props {
			if pr.Name != "UID" {
				props = append(props, pr)
			}
			if pr.Name == "VERSION" && !placed {
				props = append(props, vcard.Property{Name: "UID", Value: it.UID})
				placed = true
			}
		}
		if !placed {
			props = append(props, vcard.Property{Name: "UID", Value: it.UID})
		}
		card.Props = props
		if b, err := card.Encode(); err != nil {
			it.Problem = ProblemInvalid
		} else {
			it.Data = b
		}
		out = append(out, it)
	}
	return out, nil
}
