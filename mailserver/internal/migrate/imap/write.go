// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imap

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Writing back to a linked account's server (work item #1033, package linked). An import never uses any of this: it
// only reads. A folder is opened with SELECT only for a change, and every change names its messages by UID and checks
// the folder's UIDVALIDITY first, so it never touches another message than the one it means.
//
//   - Flags are set and taken with UID STORE, only \Seen, \Flagged and \Answered.
//   - A message is moved with UID MOVE (RFC 6851), or on a server without it copied, then removed where it was.
//     The new UID comes from COPYUID (UIDPLUS, RFC 4315) where the server gives it.
//   - A message is removed with \Deleted and UID EXPUNGE, which names it alone. A server without UIDPLUS keeps it
//     marked \Deleted: a plain EXPUNGE would remove whatever else is marked there.

// Writable are the flags written back.
const Writable = store.FlagSeen | store.FlagFlagged | store.FlagAnswered

// writeBatch is how many messages one command names.
const writeBatch = 500

// ErrChanged is a folder that is not there any more, or whose UIDVALIDITY is another: list it again.
var ErrChanged = errors.New("imap: the folder changed at the server")

// Refused reports whether the server said no to a command, and whether that may pass by itself (the folder in use, a
// server out of room or out of order).
func Refused(err error) (refused, later bool) {
	var no *errNo
	if !errors.As(err, &no) {
		return false, false
	}
	switch no.code {
	case "UNAVAILABLE", "INUSE", "LIMIT", "SERVERBUG", "OVERQUOTA", "CONTACTADMIN":
		return true, true
	}
	return true, false
}

// Listed is one message of a folder, without one marked \Deleted.
type Listed struct {
	UID   uint32
	Flags store.Flag // of Writable
	// Deleted is a message marked \Deleted, in a ListChanged only: as good as gone. List leaves such a message out.
	Deleted bool
}

// FolderState is what tells whether a folder changed since it was listed. ModSeq is 0 on a server without CONDSTORE
// (RFC 7162): a change of flags does not show then.
type FolderState struct {
	Validity, UIDNext, Exists uint32
	ModSeq                    uint64
}

// State opens a folder read only and tells its state. A folder that is not there is ErrChanged.
func (s *Source) State(ctx context.Context, folder string) (FolderState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if err != nil {
		return FolderState{}, err
	}
	return s.open(ctx, c, folder, false)
}

// open is EXAMINE, or SELECT for a change, with the folder's state.
func (s *Source) open(ctx context.Context, c *conn, folder string, write bool) (FolderState, error) {
	s.sel, s.validity, s.selWrite = "", 0, false
	var st FolderState
	on := func(name string, num uint32, sc *scanner) error {
		switch name {
		case "EXISTS":
			st.Exists = num
		case "OK":
			code, cname := responseCode(sc.rest())
			_, arg, _ := strings.Cut(code, " ")
			n, err := strconv.ParseUint(strings.TrimSpace(arg), 10, 64)
			if err != nil {
				return nil
			}
			switch cname {
			case "UIDVALIDITY":
				st.Validity = uint32(n)
			case "UIDNEXT":
				st.UIDNext = uint32(n)
			case "HIGHESTMODSEQ":
				st.ModSeq = n
			}
		}
		return nil
	}
	cmd, after := "EXAMINE", ""
	if write {
		cmd = "SELECT"
	}
	if c.condstore && !c.enabled {
		after = " (CONDSTORE)" // a server with CONDSTORE and without ENABLE (RFC 7162 §3.1.8)
	}
	err := c.withName(ctx, cmd+" ", folder, after, on)
	if isNo(err) {
		return FolderState{}, ErrChanged
	}
	if err != nil {
		return FolderState{}, err
	}
	if st.Validity == 0 {
		return FolderState{}, fmt.Errorf("%w: a folder without its UIDVALIDITY", errProtocol)
	}
	s.sel, s.validity, s.selWrite = folder, st.Validity, write
	return st, nil
}

// withName sends a command with one folder name in it, quoted, or as a literal when it cannot be.
func (c *conn) withName(ctx context.Context, before, name, after string, on untagged) error {
	var err error
	if q, ok := quote(name); ok {
		_, err = c.runWith(ctx, before+q+after, on, 0, commandTimeout)
	} else {
		_, err = c.exec(ctx, []string{before + "{" + strconv.Itoa(len(name)) + "}", after}, []string{name}, false, on, 0, commandTimeout)
	}
	return err
}

// forWrite opens the folder for a change, its UIDVALIDITY still validity.
func (s *Source) forWrite(ctx context.Context, folder string, validity uint32) (*conn, error) {
	c, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	if s.sel != folder || !s.selWrite {
		if _, err := s.open(ctx, c, folder, true); err != nil {
			return nil, err
		}
	}
	if s.validity != validity {
		return nil, ErrChanged
	}
	return c, nil
}

// List lists the folder State or a change opened last: every message's UID and flags.
func (s *Source) List(ctx context.Context, folder string) ([]Listed, error) {
	return s.list(ctx, folder, 0)
}

// ListChanged lists the messages of the folder State opened last whose flags changed since the folder's
// HIGHESTMODSEQ was since (CHANGEDSINCE, RFC 7162 §3.1.4), and those added since; a message marked \Deleted is in it
// as Deleted. A message expunged since is not: a change of the folder's EXISTS or UIDNEXT tells of that, and the
// folder is then listed whole. ErrNoCondstore where CONDSTORE is not in use.
func (s *Source) ListChanged(ctx context.Context, folder string, since uint64) ([]Listed, error) {
	if since == 0 {
		return nil, ErrNoCondstore
	}
	return s.list(ctx, folder, since)
}

// ErrNoCondstore is a server without CONDSTORE, or one on which it could not be turned on.
var ErrNoCondstore = errors.New("imap: CONDSTORE is not in use")

// Condstore reports whether CONDSTORE is in use on the connection, as far as known: false before the first one.
func (s *Source) Condstore() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.c != nil && !s.c.broken && s.c.condstore
}

// Capabilities is what the server said it offers after the login, sorted; nil before the first connection. It holds
// no secret: it is the server's own list.
func (s *Source) Capabilities() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c == nil {
		return nil
	}
	caps := slices.Collect(maps.Keys(s.c.caps))
	slices.Sort(caps)
	return caps
}

// list is List, or ListChanged when since is not 0.
func (s *Source) list(ctx context.Context, folder string, since uint64) ([]Listed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	if since > 0 && !c.condstore {
		return nil, ErrNoCondstore
	}
	if s.sel != folder {
		if _, err := s.open(ctx, c, folder, false); err != nil {
			return nil, err
		}
	}
	cmd := "UID FETCH 1:* (UID FLAGS)"
	if since > 0 {
		cmd += " (CHANGEDSINCE " + strconv.FormatUint(since, 10) + ")"
	}
	var out []Listed
	_, err = c.runWith(ctx, cmd, func(name string, _ uint32, sc *scanner) error {
		if name != "FETCH" {
			return nil
		}
		it, err := fetchItems(sc)
		if err != nil {
			return err
		}
		uid, ok := it.uid()
		if !ok {
			return nil
		}
		l := Listed{UID: uid}
		for _, f := range it["FLAGS"].list {
			switch strings.ToLower(f.text()) {
			case `\seen`:
				l.Flags |= store.FlagSeen
			case `\flagged`:
				l.Flags |= store.FlagFlagged
			case `\answered`:
				l.Flags |= store.FlagAnswered
			case `\deleted`:
				if since == 0 {
					return nil // on its way out there
				}
				l.Deleted = true
			}
		}
		out = append(out, l)
		return nil
	}, 0, bodyTimeout)
	if isNo(err) {
		return nil, nil // some servers refuse 1:* in an empty folder
	}
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Listed) int { return int(int64(a.UID) - int64(b.UID)) })
	return slices.CompactFunc(out, func(a, b Listed) bool { return a.UID == b.UID }), nil
}

// MessageKey is the id the source gives a message: its folder, the folder's UIDVALIDITY and its UID.
func MessageKey(folder string, validity, uid uint32) string { return messageID(folder, validity, uid) }

// batches calls f with the UIDs in order, writeBatch at a time.
func batches(uids []uint32, f func(set string) error) error {
	uids = slices.Clone(uids)
	slices.Sort(uids)
	uids = slices.Compact(uids)
	for len(uids) > 0 {
		n := min(len(uids), writeBatch)
		if err := f(uidSet(uids[:n])); err != nil {
			return err
		}
		uids = uids[n:]
	}
	return nil
}

// SetFlags sets (on) or takes the flags, of Writable, on messages of a folder.
func (s *Source) SetFlags(ctx context.Context, folder string, validity uint32, uids []uint32, flags store.Flag, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for _, f := range []struct {
		bit  store.Flag
		name string
	}{{store.FlagSeen, `\Seen`}, {store.FlagFlagged, `\Flagged`}, {store.FlagAnswered, `\Answered`}} {
		if flags&f.bit != 0 {
			names = append(names, f.name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	c, err := s.forWrite(ctx, folder, validity)
	if err != nil {
		return err
	}
	sign := "-"
	if on {
		sign = "+"
	}
	return batches(uids, func(set string) error {
		_, err := c.run(ctx, "UID STORE "+set+" "+sign+"FLAGS.SILENT ("+strings.Join(names, " ")+")")
		return err
	})
}

// Moved is where a message went: the target's UIDVALIDITY and the message's UID there.
type Moved struct{ Validity, UID uint32 }

// Move moves messages of a folder into another. The answer is the new place of each the server told of (COPYUID); one
// it did not tell of is moved all the same, when err is nil.
func (s *Source) Move(ctx context.Context, folder string, validity uint32, uids []uint32, to string) (map[uint32]Moved, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[uint32]Moved{}
	c, err := s.forWrite(ctx, folder, validity)
	if err != nil {
		return out, err
	}
	move := c.caps["MOVE"]
	err = batches(uids, func(set string) error {
		on := func(name string, _ uint32, sc *scanner) error {
			if name == "OK" {
				copyUID(sc.rest(), out)
			}
			return nil
		}
		cmd := "UID COPY "
		if move {
			cmd = "UID MOVE "
		}
		var st status
		var err error
		if q, ok := quote(to); ok {
			st, err = c.runWith(ctx, cmd+set+" "+q, on, 0, commandTimeout)
		} else {
			st, err = c.exec(ctx, []string{cmd + set + " {" + strconv.Itoa(len(to)) + "}", ""}, []string{to}, false, on, 0, commandTimeout)
		}
		if err != nil {
			return err
		}
		copyUID(st.text, out)
		if !move {
			return c.remove(ctx, set)
		}
		return nil
	})
	return out, err
}

// remove marks the messages \Deleted and expunges them, them alone (UIDPLUS).
func (c *conn) remove(ctx context.Context, set string) error {
	if _, err := c.run(ctx, "UID STORE "+set+` +FLAGS.SILENT (\Deleted)`); err != nil {
		return err
	}
	if !c.caps["UIDPLUS"] {
		return nil
	}
	_, err := c.run(ctx, "UID EXPUNGE "+set)
	return err
}

// Remove removes messages of a folder for good.
func (s *Source) Remove(ctx context.Context, folder string, validity uint32, uids []uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.forWrite(ctx, folder, validity)
	if err != nil {
		return err
	}
	return batches(uids, func(set string) error { return c.remove(ctx, set) })
}

// copyUID reads "[COPYUID <validity> <source set> <target set>]" into moved, when text has one that reads.
func copyUID(text string, moved map[uint32]Moved) {
	code, name := responseCode(text)
	f := strings.Fields(code)
	if name != "COPYUID" || len(f) != 4 {
		return
	}
	v, err := strconv.ParseUint(f[1], 10, 32)
	from, ok1 := expandSet(f[2])
	to, ok2 := expandSet(f[3])
	if err != nil || v == 0 || !ok1 || !ok2 || len(from) != len(to) {
		return
	}
	for i, u := range from {
		moved[u] = Moved{Validity: uint32(v), UID: to[i]}
	}
}

// expandSet reads a UID set without "*": at most writeBatch messages.
func expandSet(set string) ([]uint32, bool) {
	var out []uint32
	for _, part := range strings.Split(set, ",") {
		a, b, isRange := strings.Cut(part, ":")
		lo, err := strconv.ParseUint(a, 10, 32)
		if err != nil || lo == 0 {
			return nil, false
		}
		hi := lo
		if isRange {
			if hi, err = strconv.ParseUint(b, 10, 32); err != nil || hi == 0 {
				return nil, false
			}
		}
		if hi < lo {
			lo, hi = hi, lo
		}
		if hi-lo >= writeBatch || len(out)+int(hi-lo)+1 > writeBatch {
			return nil, false
		}
		for u := lo; u <= hi; u++ {
			out = append(out, uint32(u))
		}
	}
	return out, true
}

// Find finds the messages of a folder with that Message-ID (without its angle brackets), none marked \Deleted.
func (s *Source) Find(ctx context.Context, folder, messageID string) (validity uint32, uids []uint32, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if err != nil {
		return 0, nil, err
	}
	if s.sel != folder {
		if _, err := s.open(ctx, c, folder, false); err != nil {
			return 0, nil, err
		}
	}
	q, ok := quote("<" + messageID + ">")
	if !ok {
		return s.validity, nil, nil
	}
	_, err = c.runWith(ctx, "UID SEARCH UNDELETED HEADER Message-ID "+q, func(name string, _ uint32, sc *scanner) error {
		if name != "SEARCH" {
			return nil
		}
		for _, w := range strings.Fields(sc.rest()) {
			n, err := strconv.ParseUint(w, 10, 32)
			if err != nil {
				return fmt.Errorf("%w: a bad search result", errProtocol)
			}
			uids = append(uids, uint32(n))
		}
		return nil
	}, 0, commandTimeout)
	return s.validity, uids, err
}

// Count is the number of messages of a folder received since that day, none marked \Deleted; zero since counts all
// of them (EXISTS). It costs one EXAMINE and, with a day, one SEARCH whose answer is the UIDs.
func (s *Source) Count(ctx context.Context, folder string, since time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if err != nil {
		return 0, err
	}
	st, err := s.open(ctx, c, folder, false)
	if err != nil {
		return 0, err
	}
	if since.IsZero() {
		return int64(st.Exists), nil
	}
	var n int64
	_, err = c.runWith(ctx, "UID SEARCH UNDELETED SINCE "+since.UTC().Format("2-Jan-2006"), func(name string, _ uint32, sc *scanner) error {
		if name == "SEARCH" {
			n += int64(len(strings.Fields(sc.rest())))
		}
		return nil
	}, 0, commandTimeout)
	return n, err
}

// Append puts a message into a folder, dated date, read when seen.
func (s *Source) Append(ctx context.Context, folder string, msg []byte, date time.Time, seen bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if err != nil {
		return err
	}
	flags := "()"
	if seen {
		flags = `(\Seen)`
	}
	rest := " " + flags + ` "` + date.Format("02-Jan-2006 15:04:05 -0700") + `" {` + strconv.Itoa(len(msg)) + "}"
	if q, ok := quote(folder); ok {
		_, err = c.exec(ctx, []string{"APPEND " + q + rest, ""}, []string{string(msg)}, false, nil, 0, bodyTimeout)
	} else {
		_, err = c.exec(ctx, []string{"APPEND {" + strconv.Itoa(len(folder)) + "}", rest, ""}, []string{folder, string(msg)}, false, nil, 0, bodyTimeout)
	}
	return err
}

// CreateFolder makes a folder with that path of names, below the folder parent ("" for the top), and answers its id.
// One that exists already is not an error.
func (s *Source) CreateFolder(ctx context.Context, parent string, path []string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if err != nil {
		return "", err
	}
	name, ok := s.nameFor(parent, path)
	if !ok {
		return "", &errNo{status: "NO", code: "CANNOT"} // a server without a hierarchy
	}
	err = c.withName(ctx, "CREATE ", name, "", nil)
	var no *errNo
	if errors.As(err, &no) && no.code != "ALREADYEXISTS" {
		if _, serr := s.open(ctx, c, name, false); serr != nil {
			return "", err
		}
		return name, nil // it was there: the refusal was for that
	}
	if err != nil && !isNo(err) {
		return "", err
	}
	return name, nil
}

// nameFor is the server's name of a folder with that path of names below parent ("" for the top); ok is false on a
// server without a hierarchy for a path that needs one. s.mu is held.
func (s *Source) nameFor(parent string, path []string) (name string, ok bool) {
	if len(path) == 0 || s.delim == "" && (parent != "" || len(path) > 1) {
		return "", false
	}
	name = s.prefix
	if parent != "" {
		name = parent + s.delim
	}
	for i, p := range path {
		if s.delim != "" {
			p = strings.ReplaceAll(p, s.delim, "-")
		}
		if i > 0 {
			name += s.delim
		}
		name += encodeName(p)
	}
	return name, true
}

// RenameFolder renames the folder from to the path of names below parent ("" for the top), and answers its new id.
// The server renames the folders below it with it (RFC 9051, 6.3.6). A refusal is an *errNo (Refused).
func (s *Source) RenameFolder(ctx context.Context, from, parent string, path []string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if err != nil {
		return "", err
	}
	name, ok := s.nameFor(parent, path)
	if !ok {
		return "", &errNo{status: "NO", code: "CANNOT"}
	}
	if name == from {
		return name, nil
	}
	if err := s.leave(ctx, c, from); err != nil {
		return "", err
	}
	q1, ok1 := quote(from)
	q2, ok2 := quote(name)
	if !ok1 || !ok2 {
		return "", &errNo{status: "NO", code: "CANNOT"} // a name only a literal can carry: not renamed from here
	}
	if _, err := c.run(ctx, "RENAME "+q1+" "+q2); err != nil {
		return "", err
	}
	return name, nil
}

// DeleteFolder deletes one folder, and nothing below it. On Gmail that is the label only: its messages stay in All
// Mail. A folder that is not there is not an error. A refusal is an *errNo (Refused).
func (s *Source) DeleteFolder(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if err != nil {
		return err
	}
	if err := s.leave(ctx, c, name); err != nil {
		return err
	}
	err = c.withName(ctx, "DELETE ", name, "", nil)
	var no *errNo
	if errors.As(err, &no) && no.code == "NONEXISTENT" {
		return nil
	}
	return err
}

// leave closes the folder when it is the one selected: a server may refuse to rename or delete it otherwise (INUSE).
// UNSELECT closes it without expunging; without it, INBOX is opened read-only in its stead.
func (s *Source) leave(ctx context.Context, c *conn, name string) error {
	if s.sel != name {
		return nil
	}
	if c.caps["UNSELECT"] || c.caps["IMAP4REV2"] {
		s.sel, s.validity, s.selWrite = "", 0, false
		_, err := c.run(ctx, "UNSELECT")
		return err
	}
	_, err := s.open(ctx, c, "INBOX", false)
	return err
}

// AllMail is the folder with every message of the account (\All: Gmail's All Mail), which the listing of the folders
// leaves out; "" when the server shows none.
func (s *Source) AllMail() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.all
}

// Gmail reports whether the server is Gmail: a message without a label is not removed there, but in All Mail.
func (s *Source) Gmail() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.c != nil && s.c.caps["X-GM-EXT-1"]
}

// Under reports whether the folder named child is below the one named parent, by the server's delimiter.
func (s *Source) Under(child, parent string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.delim != "" && strings.HasPrefix(child, parent+s.delim) && len(child) > len(parent)+len(s.delim)
}

// HoldsMessages is false for a folder that only has folders below it.
func (s *Source) HoldsMessages(f migrate.Folder) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.noselect[f.ID]
}

// encodeName writes a folder name in modified UTF-7 (RFC 3501, 5.1.3).
func encodeName(s string) string {
	var b strings.Builder
	var run []rune
	flush := func() {
		if len(run) == 0 {
			return
		}
		units := utf16.Encode(run)
		raw := make([]byte, 0, 2*len(units))
		for _, u := range units {
			raw = binary.BigEndian.AppendUint16(raw, u)
		}
		b.WriteString("&" + mutf7.EncodeToString(raw) + "-")
		run = nil
	}
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			run = append(run, r)
			continue
		}
		flush()
		if r == '&' {
			b.WriteString("&-")
		} else {
			b.WriteRune(r)
		}
	}
	flush()
	return b.String()
}
