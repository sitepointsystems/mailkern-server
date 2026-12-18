// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package acl is who may reach which folder of another mailbox (M8.2, docs/MAILSERVER.md section 7): shared
// mailboxes and delegation. IMAP serves it as ACL (RFC 4314), JMAP as shareWith and myRights (RFC 8621 and the
// JMAP sharing specification, RFC 9670).
//
// The model:
//
//   - A mailbox's owner has every right on each of its folders, always. Nothing stored can take that away.
//   - A shared mailbox is a mailbox of the mailbox file marked "shared": it cannot log in, and each of its members
//     (mailboxes of the same tenant) has every right but "a" on each of its folders, the way a shared mailbox's
//     full access works in other mail systems.
//   - On top of that, whoever holds "a" on a folder grants rights on it to other mailboxes of the same tenant,
//     one folder at a time. The grants are the owner's mailbox setting "acl2" (package store), kept with its mail,
//     backed up and removed with it; a grant follows its folder through a rename, since it names the folder's id,
//     and belongs to the grantee's mailbox, not to its address, since it names the mailbox's store id (#1325).
//   - Rights never cross tenants, never go to "anyone" or "authenticated", and are never negative: a mailbox has
//     the rights it was given, nothing more and nothing less.
//   - \Seen and the other flags are the folder's, shared by everyone who reads it, as in a shared mailbox elsewhere.
package acl

import (
	"errors"
	"strings"
)

// Rights is a set of the rights of RFC 4314, section 2.1.
type Rights uint16

// The rights, in the order RFC 4314 lists them.
const (
	Lookup    Rights = 1 << iota // l: the folder is listed and its status may be read with r
	Read                         // r: SELECT, EXAMINE, FETCH, SEARCH, COPY from, STATUS
	Seen                         // s: keep \Seen
	Write                        // w: flags and keywords other than \Seen and \Deleted
	Insert                       // i: APPEND and COPY into the folder
	Post                         // p: send mail to the folder's submission address (kept, never used for mail)
	CreateSub                    // k: make folders below it
	DeleteBox                    // x: delete or rename the folder
	DeleteMsg                    // t: set and clear \Deleted
	Expunge                      // e: EXPUNGE
	Admin                        // a: read and change the folder's rights
)

// letters are the rights' letters, in the order of the bits.
const letters = "lrswipkxtea"

// All is every right: what an owner has.
const All Rights = 1<<len(letters) - 1

// Member is what a shared mailbox's member has on each of its folders: everything but changing the rights.
const Member = All &^ Admin

// ErrBadRights is a rights string with a letter that is not a right.
var ErrBadRights = errors.New("acl: an unknown right")

// String is the rights' letters, in RFC 4314's order.
func (r Rights) String() string {
	var b strings.Builder
	for i := 0; i < len(letters); i++ {
		if r&(1<<i) != 0 {
			b.WriteByte(letters[i])
		}
	}
	return b.String()
}

// Has reports whether r holds every right of want.
func (r Rights) Has(want Rights) bool { return r&want == want }

// Parse reads rights letters. The obsolete letters of RFC 2086 are read as RFC 4314, section 2.1.1, says: "c"
// as "k" and "d" as "xte". Any other letter, and a string longer than every letter twice, is ErrBadRights.
func Parse(s string) (Rights, error) {
	if len(s) > 2*(len(letters)+2) {
		return 0, ErrBadRights
	}
	var r Rights
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case 'c':
			r |= CreateSub
		case 'd':
			r |= DeleteBox | DeleteMsg | Expunge
		default:
			j := strings.IndexByte(letters, c)
			if j < 0 {
				return 0, ErrBadRights
			}
			r |= 1 << j
		}
	}
	return r, nil
}

// Letters are the rights a non-owner may be given, one by one, for IMAP's LISTRIGHTS.
func Letters() []string {
	out := make([]string, len(letters))
	for i := range letters {
		out[i] = letters[i : i+1]
	}
	return out
}
