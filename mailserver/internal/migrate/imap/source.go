// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package imap is the import engine's source for any other mail server, read over IMAP (M8.5 slice I5,
// docs/MAILSERVER.md section 7): the Go standard library only.
//
// It speaks to a server over TLS from the first byte (port 993, RFC 8314) and nothing else: no STARTTLS, no clear
// text. The certificate must be valid for the host name. It logs in with the user name and the password supplied for
// the import (an app password, where the provider has them), with AUTHENTICATE PLAIN or LOGIN; the password is kept
// in memory for the run only, never logged or put in an error. It refuses an address that is not on the internet
// (loopback, private, link-local, reserved), checked on the address it connects to.
//
// An import only reads: every folder is opened with EXAMINE, and messages are fetched with BODY.PEEK[], so not even the
// \Seen flag changes at the source. A message's id is its folder, the folder's UIDVALIDITY and its UID; a folder's
// cursor is the UIDVALIDITY and the highest UID read, so a catch-up lists only what came since.
//
// For a linked account (slice L2, package linked) the same source reads on: Options.Since is the window (only the
// messages received since that day are listed, and a window made wider later lists the folder again from its start),
// a Gmail server's own message id (X-GM-MSGID, the same in every label) is the message's dedupe key, and Idle waits
// in the INBOX for new mail (IDLE, RFC 2177) where the server offers it. Its changes go back through write.go.
package imap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

// PageSize is how many messages one listing page holds.
const PageSize = 100

// MaxMessage is the largest message fetched: store.MaxImportedMessage (a test checks that they agree).
const MaxMessage = 64 << 20

// maxConnects is how many times a source connects again after it lost its connection, in one run.
const maxConnects = 4

// Source is one mailbox on an IMAP server, as the engine's migrate.Source. Close it when the run is done.
type Source struct {
	acct Account
	opt  Options

	mu       sync.Mutex
	c        *conn
	connects int
	loggedIn bool // a login went well once
	// the selected folder and its UIDVALIDITY
	sel      string
	validity uint32
	selWrite bool // opened with SELECT (write.go)
	// what the last listing of the folders told: the personal prefix, the hierarchy delimiter, the folder of \All
	prefix, delim, all string
	// noselect are the folders that hold no messages (\Noselect, or made up as the parent of a listed folder)
	noselect map[string]bool
	// pending is what a folder's last search found beyond its cursor, so the next page does not search again
	pending struct {
		folder         string
		validity, last uint32
		since          time.Time
		uids           []uint32
	}
}

var (
	_ migrate.Source = (*Source)(nil)
	_ io.Closer      = (*Source)(nil)
)

// New is the source of the account. Nothing is connected until the engine asks.
func New(a Account, o Options) (*Source, error) {
	if a.Port == 0 {
		a.Port = DefaultPort
	}
	if err := a.Check(); err != nil {
		return nil, err
	}
	return &Source{acct: a, opt: o, noselect: map[string]bool{}}, nil
}

// Check logs in to the account and opens its INBOX, read only, then logs out: what the control plane asks before it
// takes an import (a wrong password is told at once, not at the first run).
func Check(ctx context.Context, a Account, o Options) error {
	s, err := New(a, o)
	if err != nil {
		return err
	}
	defer s.Close()
	c, err := s.connect(ctx)
	if err != nil {
		return err
	}
	_, err = c.run(ctx, "EXAMINE INBOX")
	var no *errNo
	if errors.As(err, &no) {
		return &fatal{ReasonSignInRefused, "the account has no INBOX that can be read"}
	}
	return err
}

// Close logs out.
func (s *Source) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c != nil {
		s.c.close()
		s.c = nil
	}
	return nil
}

// connect gives the connection, connecting again when it was lost (a few times a run at most).
func (s *Source) connect(ctx context.Context) (*conn, error) {
	if s.c != nil && !s.c.broken {
		return s.c, nil
	}
	if s.c != nil {
		s.c.close()
		s.c = nil
	}
	if s.connects >= maxConnects {
		return nil, fmt.Errorf("%w: the connection was lost too often", ErrUnavailable)
	}
	s.connects++
	s.sel, s.validity, s.selWrite = "", 0, false
	if s.loggedIn && s.opt.Token != nil {
		// the token of the last login may have run out since, which may be why the connection was lost
		token, err := s.opt.Token(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w: no access token to log in again with: %w", ErrUnavailable, err)
		}
		s.acct.AccessToken = token
		if err := s.acct.Check(); err != nil {
			return nil, fmt.Errorf("%w: no access token to log in again with: %w", ErrUnavailable, err)
		}
	}
	c, err := dial(ctx, s.acct, s.opt)
	if err != nil {
		return nil, err
	}
	s.loggedIn = true
	s.c = c
	return c, nil
}

// Folders lists the account's folders: the well-known ones by their special use (RFC 6154) or, on a server that
// does not name them, by their usual names; children under their parents. Virtual folders that show messages of
// other folders again (\All, \Flagged, \Important) are left out, and so are folders that do not exist.
func (s *Source) Folders(ctx context.Context) ([]migrate.Folder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connects = 0 // a run starts with the folders: it may connect again a few times
	c, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	prefix := ""
	if c.caps["NAMESPACE"] {
		if _, err := c.runWith(ctx, "NAMESPACE", func(name string, _ uint32, sc *scanner) error {
			if name == "NAMESPACE" {
				prefix = personalPrefix(sc)
			}
			return nil
		}, 0, commandTimeout); err != nil && !isNo(err) {
			return nil, err
		}
	}
	var listed []listEntry
	_, err = c.runWith(ctx, `LIST "" "*"`, func(name string, _ uint32, sc *scanner) error {
		if name != "LIST" {
			return nil
		}
		if len(listed) > migrate.MaxSourceFolders*2 {
			return nil // more than a mailbox can hold: the engine refuses them as too many
		}
		if e, ok := parseList(sc); ok {
			listed = append(listed, e)
		}
		return nil
	}, 0, commandTimeout)
	if err != nil {
		return nil, err
	}
	s.prefix, s.delim, s.all = prefix, "", ""
	for _, e := range listed {
		if s.delim == "" {
			s.delim = e.delim
		}
		if e.attrs[`\all`] && !e.attrs[`\noselect`] && !e.attrs[`\nonexistent`] {
			s.all = e.raw
		}
	}
	out, noselect := buildFolders(listed, prefix)
	s.noselect = noselect
	return out, nil
}

func isNo(err error) bool {
	var no *errNo
	return errors.As(err, &no)
}

// listEntry is one line of LIST.
type listEntry struct {
	raw   string // the name as the server has it (modified UTF-7)
	delim string // "" when the server has no hierarchy
	attrs map[string]bool
}

// parseList reads "(attributes) delimiter name".
func parseList(sc *scanner) (listEntry, bool) {
	vals, err := sc.values()
	if err != nil || len(vals) != 3 || vals[0].k != kList || vals[1].k == kList || vals[2].k == kList {
		return listEntry{}, false
	}
	e := listEntry{raw: vals[2].text(), delim: vals[1].text(), attrs: map[string]bool{}}
	for _, a := range vals[0].list {
		e.attrs[strings.ToLower(a.text())] = true
	}
	if e.raw == "" || len(e.raw) > migrate.MaxSourceID || len(e.delim) > 1 {
		return listEntry{}, false
	}
	return e, true
}

// personalPrefix is the prefix of the first personal namespace: "INBOX." on servers that keep every folder under the
// INBOX, "" on most.
func personalPrefix(sc *scanner) string {
	vals, err := sc.values()
	if err != nil || len(vals) == 0 || vals[0].k != kList || len(vals[0].list) == 0 {
		return ""
	}
	first := vals[0].list[0]
	if first.k != kList || len(first.list) < 1 {
		return ""
	}
	p := first.list[0].text()
	if strings.EqualFold(p, "INBOX") || len(p) > 64 {
		return ""
	}
	return p
}

// The folder kinds by special use, and by name on a server that names none.
var (
	byUse = map[string]migrate.Kind{`\sent`: migrate.KindSent, `\drafts`: migrate.KindDrafts, `\trash`: migrate.KindTrash,
		`\junk`: migrate.KindJunk, `\archive`: migrate.KindArchive}
	byName = map[string]migrate.Kind{
		"sent": migrate.KindSent, "sent items": migrate.KindSent, "sent messages": migrate.KindSent, "sent mail": migrate.KindSent,
		"drafts": migrate.KindDrafts, "draft": migrate.KindDrafts,
		"trash": migrate.KindTrash, "deleted items": migrate.KindTrash, "deleted messages": migrate.KindTrash, "bin": migrate.KindTrash,
		"junk": migrate.KindJunk, "spam": migrate.KindJunk, "junk e-mail": migrate.KindJunk, "junk email": migrate.KindJunk, "bulk mail": migrate.KindJunk,
		"archive": migrate.KindArchive, "archives": migrate.KindArchive,
	}
	virtual = []string{`\all`, `\flagged`, `\important`, `\nonexistent`}
)

// buildFolders makes the engine's folders out of LIST: ids are the raw names, parents found by the delimiter (a
// parent that is not listed is made up, holding no messages), names decoded; a folder that holds no messages and has
// no child that does is left out.
func buildFolders(listed []listEntry, prefix string) ([]migrate.Folder, map[string]bool) {
	byRaw := map[string]listEntry{}
	var order []string
	for _, e := range listed {
		if slices.ContainsFunc(virtual, func(a string) bool { return e.attrs[a] }) {
			continue
		}
		if strings.EqualFold(e.raw, "INBOX") {
			e.raw = "INBOX"
		}
		if _, seen := byRaw[e.raw]; seen {
			continue
		}
		byRaw[e.raw] = e
		order = append(order, e.raw)
	}
	parentOf := func(e listEntry) string {
		if e.delim == "" || e.raw == "INBOX" {
			return ""
		}
		rel := e.raw
		if prefix != "" && strings.HasPrefix(rel, prefix) && len(rel) > len(prefix) {
			rel = rel[len(prefix):]
		}
		i := strings.LastIndex(rel, e.delim)
		if i <= 0 {
			return ""
		}
		return e.raw[:len(e.raw)-len(rel)+i]
	}
	// Make up the parents that are not listed, up to the top.
	for i := 0; i < len(order); i++ {
		e := byRaw[order[i]]
		if p := parentOf(e); p != "" {
			if _, ok := byRaw[p]; !ok {
				byRaw[p] = listEntry{raw: p, delim: e.delim, attrs: map[string]bool{`\noselect`: true}}
				order = append(order, p)
			}
		}
	}
	// Keep a folder that holds messages, and every folder above one.
	keep := map[string]bool{}
	for _, raw := range order {
		e := byRaw[raw]
		if e.attrs[`\noselect`] {
			continue
		}
		for r := raw; r != "" && !keep[r]; r = parentOf(byRaw[r]) {
			keep[r] = true
		}
	}
	kinds := map[migrate.Kind]bool{migrate.KindInbox: true}
	out := []migrate.Folder{}
	noselect := map[string]bool{}
	pending := []int{} // folders that may take a kind by name, once every special use is known
	for _, raw := range order {
		if !keep[raw] {
			continue
		}
		e := byRaw[raw]
		f := migrate.Folder{ID: raw, ParentID: parentOf(e), Name: leaf(e)}
		if raw == "INBOX" {
			f.Kind, f.Name = migrate.KindInbox, "Inbox"
		}
		for a, k := range byUse {
			if e.attrs[a] && !kinds[k] {
				f.Kind, kinds[k] = k, true
				break
			}
		}
		if e.attrs[`\noselect`] {
			noselect[raw] = true
		}
		if f.Kind == migrate.KindOther && (f.ParentID == "" || f.ParentID == "INBOX") && !noselect[raw] {
			pending = append(pending, len(out))
		}
		out = append(out, f)
	}
	for _, i := range pending {
		if k, ok := byName[strings.ToLower(out[i].Name)]; ok && !kinds[k] {
			out[i].Kind, kinds[k] = k, true
		}
	}
	return out, noselect
}

// leaf is a folder's own name, decoded; a name that does not decode is shown as the server has it.
func leaf(e listEntry) string {
	name := e.raw
	if e.delim != "" {
		if i := strings.LastIndex(name, e.delim); i >= 0 && i < len(name)-1 {
			name = name[i+1:]
		}
	}
	if d, err := decodeName(name); err == nil {
		return d
	}
	return name
}

// selectFolder opens a folder read only (EXAMINE) and learns its UIDVALIDITY. gone is a folder the server does not
// have (any more).
func (s *Source) selectFolder(ctx context.Context, c *conn, id string) (gone bool, err error) {
	if s.sel == id && s.c == c {
		return false, nil
	}
	s.sel, s.validity, s.selWrite = "", 0, false
	var validity uint32
	on := func(name string, _ uint32, sc *scanner) error {
		if name == "OK" {
			if code, cname := responseCode(sc.rest()); cname == "UIDVALIDITY" {
				if n, err := strconv.ParseUint(strings.TrimSpace(code[len("UIDVALIDITY"):]), 10, 32); err == nil {
					validity = uint32(n)
				}
			}
		}
		return nil
	}
	var st error
	if q, ok := quote(id); ok {
		_, st = c.runWith(ctx, "EXAMINE "+q, on, 0, commandTimeout)
	} else {
		_, st = c.exec(ctx, []string{"EXAMINE {" + strconv.Itoa(len(id)) + "}", ""}, []string{id}, false, on, 0, commandTimeout)
	}
	if isNo(st) {
		return true, nil
	}
	if st != nil {
		return false, st
	}
	if validity == 0 {
		return false, fmt.Errorf("%w: a folder without its UIDVALIDITY", errProtocol)
	}
	s.sel, s.validity = id, validity
	return false, nil
}

// cursor is "<uidvalidity>:<highest uid read>".
func cursor(validity, last uint32) string {
	return strconv.FormatUint(uint64(validity), 10) + ":" + strconv.FormatUint(uint64(last), 10)
}

// listCursor is a listing's cursor: cursor, and ":<yyyymmdd>" after it when the listing was made with a window that
// starts that day (Options.Since). A cursor without it was listed in full.
func listCursor(validity, last uint32, since time.Time) string {
	if since.IsZero() {
		return cursor(validity, last)
	}
	return cursor(validity, last) + ":" + since.UTC().Format("20060102")
}

// parseListCursor reads a listCursor; since is zero for a listing in full.
func parseListCursor(c string) (validity, last uint32, since time.Time, ok bool) {
	if strings.Count(c, ":") == 2 {
		i := strings.LastIndexByte(c, ':')
		d, err := time.Parse("20060102", c[i+1:])
		if err != nil {
			return 0, 0, time.Time{}, false
		}
		since, c = d, c[:i]
	}
	validity, last, ok = parseCursor(c)
	return validity, last, since, ok
}

// day is the start of t's day in UTC: a window is whole days, as IMAP's SINCE is.
func day(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// wider: the window now reaches further back than the one a listing was made with.
func wider(now, listed time.Time) bool {
	return !listed.IsZero() && (now.IsZero() || now.Before(listed))
}

func parseCursor(c string) (validity, last uint32, ok bool) {
	v, l, found := strings.Cut(c, ":")
	vn, err1 := strconv.ParseUint(v, 10, 32)
	ln, err2 := strconv.ParseUint(l, 10, 32)
	if !found || err1 != nil || err2 != nil || vn == 0 {
		return 0, 0, false
	}
	return uint32(vn), uint32(ln), true
}

// messageID is a message's id: its folder, the folder's UIDVALIDITY and its UID.
func messageID(folder string, validity, uid uint32) string {
	sum := sha256.Sum256([]byte(folder))
	return "i1:" + hex.EncodeToString(sum[:12]) + ":" + cursor(validity, uid)
}

func parseMessageID(folder, id string) (validity, uid uint32, ok bool) {
	sum := sha256.Sum256([]byte(folder))
	rest, found := strings.CutPrefix(id, "i1:"+hex.EncodeToString(sum[:12])+":")
	if !found {
		return 0, 0, false
	}
	validity, uid, ok = parseCursor(rest)
	return validity, uid, ok && uid > 0
}

// Messages lists a folder's messages beyond the cursor, oldest (lowest UID) first, PageSize at a time. A folder whose
// UIDVALIDITY changed is listed from the start again; a folder that went away is done. Messages marked \Deleted at
// the source are left out: they are on their way out there. With a window (Options.Since) only the messages received
// since its first day are listed; a listing keeps the window it was started with, and a window that reaches further
// back than that lists the folder from its start again (what is held already is not stored twice).
func (s *Source) Messages(ctx context.Context, f migrate.Folder, cur string) (migrate.Page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noselect[f.ID] {
		return migrate.Page{Done: true, Next: cur}, nil
	}
	c, err := s.connect(ctx)
	if err != nil {
		return migrate.Page{}, err
	}
	gone, err := s.selectFolder(ctx, c, f.ID)
	if err != nil {
		return migrate.Page{}, err
	}
	if gone {
		return migrate.Page{Done: true, Next: cur}, nil
	}
	validity, last, since, ok := parseListCursor(cur)
	if window := day(s.opt.Since); !ok || validity != s.validity || wider(window, since) {
		last, since = 0, window
	}
	if last == ^uint32(0) {
		return migrate.Page{Done: true, Next: listCursor(s.validity, last, since)}, nil
	}
	p := &s.pending
	if p.folder != f.ID || p.validity != s.validity || p.last != last || !p.since.Equal(since) {
		uids, err := s.search(ctx, c, last, since)
		if err != nil {
			return migrate.Page{}, err
		}
		p.folder, p.validity, p.last, p.since, p.uids = f.ID, s.validity, last, since, uids
	}
	if len(p.uids) == 0 {
		return migrate.Page{Done: true, Next: listCursor(s.validity, last, since)}, nil
	}
	chunk := p.uids[:min(PageSize, len(p.uids))]
	msgs, err := s.fetchMeta(ctx, c, f.ID, chunk)
	if err != nil {
		p.folder = ""
		return migrate.Page{}, err
	}
	top := chunk[len(chunk)-1]
	p.uids, p.last = p.uids[len(chunk):], top
	return migrate.Page{Messages: msgs, Next: listCursor(s.validity, top, since), Done: len(p.uids) == 0}, nil
}

// search finds the UIDs above last, in order; with since, of the messages received since that day only.
func (s *Source) search(ctx context.Context, c *conn, last uint32, since time.Time) ([]uint32, error) {
	var uids []uint32
	cmd := "UID SEARCH UID " + strconv.FormatUint(uint64(last)+1, 10) + ":*"
	if !since.IsZero() {
		cmd += " SINCE " + since.Format("2-Jan-2006")
	}
	_, err := c.runWith(ctx, cmd, func(name string, _ uint32, sc *scanner) error {
		if name != "SEARCH" {
			return nil
		}
		for _, w := range strings.Fields(sc.rest()) {
			n, err := strconv.ParseUint(w, 10, 32)
			if err != nil {
				return fmt.Errorf("%w: a bad search result", errProtocol)
			}
			if uint32(n) > last {
				uids = append(uids, uint32(n))
			}
		}
		return nil
	}, 0, commandTimeout)
	if err != nil {
		return nil, err
	}
	slices.Sort(uids)
	return slices.Compact(uids), nil
}

// uidSet writes UIDs in order as a set: 1:3,7,9:12.
func uidSet(uids []uint32) string {
	var b strings.Builder
	for i := 0; i < len(uids); {
		j := i
		for j+1 < len(uids) && uids[j+1] == uids[j]+1 {
			j++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatUint(uint64(uids[i]), 10))
		if j > i {
			b.WriteString(":" + strconv.FormatUint(uint64(uids[j]), 10))
		}
		i = j + 1
	}
	return b.String()
}

// fetchMeta reads the flags, the internal date and the size of the messages, in the order of uids; a message that is
// gone meanwhile is left out.
func (s *Source) fetchMeta(ctx context.Context, c *conn, folder string, uids []uint32) ([]migrate.Message, error) {
	got := map[uint32]migrate.Message{}
	what := "UID FLAGS INTERNALDATE RFC822.SIZE"
	gmail := c.caps["X-GM-EXT-1"]
	if gmail {
		what += " X-GM-MSGID" // Gmail's own id of the message, the same in every label
	}
	_, err := c.runWith(ctx, "UID FETCH "+uidSet(uids)+" ("+what+")", func(name string, _ uint32, sc *scanner) error {
		if name != "FETCH" {
			return nil
		}
		items, err := fetchItems(sc)
		if err != nil {
			return err
		}
		uid, ok := items.uid()
		if !ok {
			return nil // a FETCH the server sent of its own accord
		}
		m := migrate.Message{ID: messageID(folder, s.validity, uid)}
		deleted := false
		if fl, ok := items["FLAGS"]; ok && fl.k == kList {
			for _, f := range fl.list {
				switch strings.ToLower(f.text()) {
				case `\seen`:
					m.Read = true
				case `\flagged`:
					m.Flagged = true
				case `\answered`:
					m.Answered = true
				case `\draft`:
					m.Draft = true
				case `\deleted`:
					deleted = true
				}
			}
		}
		if d, ok := items["INTERNALDATE"]; ok {
			if t, err := time.Parse("_2-Jan-2006 15:04:05 -0700", d.text()); err == nil {
				m.Received = t.UTC()
			}
		}
		if z, ok := items["RFC822.SIZE"]; ok {
			if n, err := strconv.ParseInt(z.text(), 10, 64); err == nil && n > 0 {
				m.Size = n
			}
		}
		if g, ok := items["X-GM-MSGID"]; ok && gmail {
			if n, err := strconv.ParseUint(g.text(), 10, 64); err == nil && n > 0 {
				m.Keys = []string{"gmail:" + strconv.FormatUint(n, 10)}
			}
		}
		if !deleted {
			got[uid] = m
		}
		return nil
	}, 0, commandTimeout)
	if err != nil {
		return nil, err
	}
	out := make([]migrate.Message, 0, len(got))
	for _, u := range uids {
		if m, ok := got[u]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// items are the items of one FETCH response, by name (upper case).
type items map[string]value

func (it items) uid() (uint32, bool) {
	v, ok := it["UID"]
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(v.text(), 10, 32)
	return uint32(n), err == nil && n > 0
}

// fetchItems reads "(NAME value NAME value ...)".
func fetchItems(sc *scanner) (items, error) {
	vals, err := sc.values()
	if err != nil {
		return nil, err
	}
	if len(vals) != 1 || vals[0].k != kList || len(vals[0].list)%2 != 0 {
		return nil, fmt.Errorf("%w: a bad FETCH", errProtocol)
	}
	out := items{}
	for i := 0; i < len(vals[0].list); i += 2 {
		k := vals[0].list[i]
		if k.k != kAtom {
			return nil, fmt.Errorf("%w: a bad FETCH", errProtocol)
		}
		out[strings.ToUpper(k.s)] = vals[0].list[i+1]
	}
	return out, nil
}

// gone is a message the source cannot give: it is not there any more, or it is larger than a mailbox takes. A retry
// cannot mend it (migrate.Permanent).
type gone struct{ why string }

func (g *gone) Error() string   { return "imap: " + g.why }
func (g *gone) Permanent() bool { return true }

// Open fetches one message (BODY.PEEK[]: its \Seen flag stays as it is at the source).
func (s *Source) Open(ctx context.Context, f migrate.Folder, m migrate.Message) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	validity, uid, ok := parseMessageID(f.ID, m.ID)
	if !ok {
		return nil, &gone{"a message id that is not this source's"}
	}
	c, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	folderGone, err := s.selectFolder(ctx, c, f.ID)
	switch {
	case err != nil:
		return nil, err
	case folderGone || s.validity != validity:
		return nil, &gone{"the message's folder is not there any more"}
	}
	var body []byte
	_, err = c.runWith(ctx, "UID FETCH "+strconv.FormatUint(uint64(uid), 10)+" (UID BODY.PEEK[])", func(name string, _ uint32, sc *scanner) error {
		if name != "FETCH" {
			return nil
		}
		it, err := fetchItems(sc)
		if err != nil {
			return err
		}
		if u, ok := it.uid(); !ok || u != uid {
			return nil
		}
		if b, ok := it["BODY[]"]; ok && b.k == kString {
			body = b.bytes()
		}
		return nil
	}, MaxMessage, bodyTimeout)
	switch {
	case errors.Is(err, errTooLarge):
		return nil, &gone{"a message larger than a mailbox takes"}
	case isNo(err):
		return nil, &gone{"the server did not give the message"}
	case err != nil:
		return nil, err
	case body == nil:
		return nil, &gone{"the message is not there any more"}
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

// ErrNoIdle is a server that does not offer IDLE: the caller polls instead.
var ErrNoIdle = errors.New("imap: the server does not offer IDLE")

// CanIdle reports whether the server offers IDLE (RFC 2177), as far as known: false before the first connection.
func (s *Source) CanIdle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.c != nil && !s.c.broken && s.c.caps["IDLE"]
}

// Idle waits in the INBOX for new mail (IDLE, RFC 2177), at most max: woke is true when the server told of a new
// message before then. A server without IDLE is ErrNoIdle; a connection lost meanwhile is ErrUnavailable, and the next
// call connects again.
func (s *Source) Idle(ctx context.Context, max time.Duration) (woke bool, err error) {
	return s.IdleOr(ctx, max, nil)
}

// IdleOr is Idle that ends too when wake gets something (a change here to write back); woke is then false.
func (s *Source) IdleOr(ctx context.Context, max time.Duration, wake <-chan struct{}) (woke bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connects = 0
	c, err := s.connect(ctx)
	if err != nil {
		return false, err
	}
	if !c.caps["IDLE"] {
		return false, ErrNoIdle
	}
	gone, err := s.selectFolder(ctx, c, "INBOX")
	switch {
	case err != nil:
		return false, err
	case gone:
		return false, fmt.Errorf("%w: the account has no INBOX", ErrUnavailable)
	}
	return c.idle(ctx, max, wake)
}
