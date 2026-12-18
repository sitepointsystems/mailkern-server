// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Faster flag changes (#1155, slice S2): with CONDSTORE a change of flags in a folder other than the Inbox is here
// within a minute (CheckEvery), asked for with CHANGEDSINCE; without it the Inbox is listed again every minute, and
// the other folders every ScanEvery as before (the sync tests, against our own server, which has no CONDSTORE).
//
// The times are a test's: CheckEvery is a second and ScanEvery and IdleFor an hour, so a change that arrives within
// the 20 s of eventually came by the check of every "minute", never by the scan. Nothing here waits on a clock to
// decide what a test shows.

// condstore stands between the worker and our own IMAP server and gives it CONDSTORE (RFC 7162), as Gmail may: it
// adds CONDSTORE to the capabilities, answers ENABLE CONDSTORE, reports a HIGHESTMODSEQ on EXAMINE and SELECT once
// it is enabled, and answers UID FETCH ... (CHANGEDSINCE n) from the server's store. A folder's modseq goes up by one
// each time its flags are found changed, and the flags at each modseq are kept, so CHANGEDSINCE tells what changed.
//
// Set before start, its kinds of server (#1324): frozen, a HIGHESTMODSEQ that never moves after its first value (a
// server that does not count some change); noEnable, CONDSTORE without ENABLE, asked for with EXAMINE and SELECT ...
// (CONDSTORE); silentEnable, an ENABLE CONDSTORE answered OK without an ENABLED line, so nothing is enabled; nomodseq,
// folders that answer NOMODSEQ; plain, no CONDSTORE at all, only the counting.
type condstore struct {
	t  *testing.T
	st *store.Store // the other server's

	frozen, noEnable, silentEnable, plain bool
	nomodseq                              map[string]bool // by folder name, lower case

	mu      sync.Mutex
	folders map[string]*modseqs // by folder name, lower case
	seen    []string            // the commands, as the worker sent them
	changed map[string]int      // messages told of by CHANGEDSINCE, by folder name, lower case
	listed  map[string]int      // whole listings of a folder's flags (the sync's List), by folder name, lower case
	opened  map[string]int      // EXAMINE and SELECT of a folder, by folder name, lower case
}

// lists is how many times a folder's flags were listed whole.
func (cs *condstore) lists(folder string) int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.listed[strings.ToLower(folder)]
}

// opens is how many times a folder was opened (EXAMINE or SELECT), by the pull or the sync.
func (cs *condstore) opens(folder string) int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.opened[strings.ToLower(folder)]
}

// capabilities is the server's line with the capabilities this fake offers.
func (cs *condstore) capabilities(line string) string {
	if cs.plain {
		return line
	}
	line = withCondstore(line)
	if cs.noEnable && strings.Contains(line, "CAPABILITY") {
		line = strings.Replace(line, " ENABLE", "", 1)
	}
	return line
}

type modseqs struct {
	seq  uint64
	last map[uint32]store.Flag
	at   map[uint64]map[uint32]store.Flag
}

func newCondstore(t *testing.T, st *store.Store) *condstore {
	return &condstore{t: t, st: st, folders: map[string]*modseqs{}, changed: map[string]int{}, listed: map[string]int{},
		opened: map[string]int{}, nomodseq: map[string]bool{}}
}

// count is how many commands held part.
func (cs *condstore) count(part string) int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	n := 0
	for _, l := range cs.seen {
		if strings.Contains(l, part) {
			n++
		}
	}
	return n
}

// told is how many messages of a folder CHANGEDSINCE told of.
func (cs *condstore) told(folder string) int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.changed[strings.ToLower(folder)]
}

// flags is a folder's messages and their flags, now; ok is false for a folder that is not there.
func (cs *condstore) flags(folder string) (map[uint32]store.Flag, bool) {
	h, err := cs.st.Open(mb)
	if err != nil {
		return nil, false
	}
	for _, f := range h.Folders() {
		if !strings.EqualFold(f.Name, folder) {
			continue
		}
		msgs, err := h.Messages(f.ID)
		if err != nil {
			return nil, false
		}
		out := make(map[uint32]store.Flag, len(msgs))
		for _, m := range msgs {
			out[m.UID] = m.Flags & imap.Writable
		}
		return out, true
	}
	return nil, false
}

// modseq is a folder's modseq now, and its flags; it goes up when they changed since it was last asked.
func (cs *condstore) modseq(folder string) (uint64, map[uint32]store.Flag, *modseqs) {
	now, ok := cs.flags(folder)
	if !ok {
		return 0, nil, nil
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	key := strings.ToLower(folder)
	m := cs.folders[key]
	if m == nil {
		m = &modseqs{at: map[uint64]map[uint32]store.Flag{}}
		cs.folders[key] = m
	}
	if m.seq > 0 && cs.frozen {
		return m.seq, now, m // a counter that does not move
	}
	if m.last == nil || !maps.Equal(m.last, now) {
		m.seq++
		m.last, m.at[m.seq] = now, now
	}
	return m.seq, now, m
}

// start listens for the worker; behind is our own server's options.
func (cs *condstore) start(t *testing.T, behind imap.Options) imap.Options {
	t.Helper()
	cert, pool := certFor(t, host)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go cs.session(c, behind)
		}
	}()
	return to(ln.Addr().String(), pool)
}

// withCondstore adds CONDSTORE to a capability list in a line of the server's, if it holds one.
func withCondstore(line string) string {
	if i := strings.Index(line, "[CAPABILITY "); i >= 0 {
		if j := strings.IndexByte(line[i:], ']'); j > 0 {
			return line[:i+j] + " CONDSTORE" + line[i+j:]
		}
	}
	if strings.HasPrefix(line, "* CAPABILITY ") {
		return strings.TrimRight(line, "\r\n") + " CONDSTORE\r\n"
	}
	return line
}

func unquoted(name string) string {
	if s, err := strconv.Unquote(name); err == nil {
		return s
	}
	return name
}

func flagList(f store.Flag) string {
	var out []string
	for _, x := range []struct {
		f    store.Flag
		name string
	}{{store.FlagSeen, `\Seen`}, {store.FlagFlagged, `\Flagged`}, {store.FlagAnswered, `\Answered`}} {
		if f&x.f != 0 {
			out = append(out, x.name)
		}
	}
	return strings.Join(out, " ")
}

func (cs *condstore) session(c net.Conn, behind imap.Options) {
	defer c.Close()
	raw, err := behind.Dial(context.Background(), "tcp", "")
	if err != nil {
		return
	}
	up := tls.Client(raw, &tls.Config{RootCAs: behind.RootCAs, ServerName: host})
	defer up.Close()
	var wmu sync.Mutex
	write := func(s string) {
		wmu.Lock()
		defer wmu.Unlock()
		_, _ = c.Write([]byte(s))
	}
	go func() { // the server's answers, line by line, with CONDSTORE in every capability list
		r := bufio.NewReader(up)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				write(cs.capabilities(line))
			}
			if err != nil {
				_ = c.Close()
				return
			}
		}
	}()
	r := bufio.NewReader(c)
	enabled, selected := false, ""
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cs.mu.Lock()
		cs.seen = append(cs.seen, line)
		cs.mu.Unlock()
		tag, rest, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		upper := strings.ToUpper(rest)
		switch {
		case cs.plain:
			if strings.HasPrefix(upper, "EXAMINE ") || strings.HasPrefix(upper, "SELECT ") {
				_, name, _ := strings.Cut(rest, " ")
				selected = unquoted(name)
				cs.mu.Lock()
				cs.opened[strings.ToLower(selected)]++
				cs.mu.Unlock()
			} else if upper == "UID FETCH 1:* (UID FLAGS)" {
				cs.mu.Lock()
				cs.listed[strings.ToLower(selected)]++
				cs.mu.Unlock()
			}
		case upper == "ENABLE CONDSTORE" && cs.silentEnable:
			write(tag + " OK nothing enabled\r\n") // RFC 5161: OK without ENABLED is nothing enabled
			continue
		case upper == "ENABLE CONDSTORE":
			enabled = true
			write("* ENABLED CONDSTORE\r\n" + tag + " OK enabled\r\n")
			continue
		case strings.HasPrefix(upper, "EXAMINE ") || strings.HasPrefix(upper, "SELECT "):
			verb, name, _ := strings.Cut(rest, " ")
			asked := strings.HasSuffix(name, " (CONDSTORE)")
			name = strings.TrimSuffix(name, " (CONDSTORE)")
			selected = unquoted(name)
			cs.mu.Lock()
			cs.opened[strings.ToLower(selected)]++
			cs.mu.Unlock()
			switch {
			case !enabled && !asked:
			case cs.nomodseq[strings.ToLower(selected)]:
				write("* OK [NOMODSEQ] no modseq here\r\n")
			default:
				if n, _, _ := cs.modseq(selected); n > 0 {
					write(fmt.Sprintf("* OK [HIGHESTMODSEQ %d] modseq\r\n", n))
				}
			}
			line = tag + " " + verb + " " + name + "\r\n" // our own server does not know the parameter
		case strings.Contains(upper, "(CHANGEDSINCE "):
			write(cs.changedSince(selected, upper, tag))
			continue
		case upper == "UID FETCH 1:* (UID FLAGS)":
			cs.mu.Lock()
			cs.listed[strings.ToLower(selected)]++
			cs.mu.Unlock()
		}
		if _, err := up.Write([]byte(line)); err != nil {
			return
		}
	}
}

// changedSince answers UID FETCH 1:* (UID FLAGS) (CHANGEDSINCE n) for the selected folder.
func (cs *condstore) changedSince(folder, cmd, tag string) string {
	_, after, _ := strings.Cut(cmd, "(CHANGEDSINCE ")
	since, err := strconv.ParseUint(strings.TrimSuffix(after, ")"), 10, 64)
	if err != nil {
		return tag + " BAD the modseq\r\n"
	}
	seq, now, m := cs.modseq(folder)
	if m == nil {
		return tag + " NO no such folder\r\n"
	}
	cs.mu.Lock()
	base, known := m.at[since]
	cs.mu.Unlock()
	uids := slices.Sorted(maps.Keys(now))
	var b strings.Builder
	n := 0
	for i, uid := range uids {
		if was, ok := base[uid]; known && ok && was == now[uid] {
			continue
		}
		fmt.Fprintf(&b, "* %d FETCH (UID %d FLAGS (%s) MODSEQ (%d))\r\n", i+1, uid, flagList(now[uid]), seq)
		n++
	}
	cs.mu.Lock()
	cs.changed[strings.ToLower(folder)] += n
	cs.mu.Unlock()
	return b.String() + tag + " OK done\r\n"
}

// waiting is a worker that has pulled the other server's mail (INBOX and Work) and waits for news, as in production
// but with the times of a test: it checks every second, and IDLE and the scan of flags take an hour.
func waiting(t *testing.T, behind func(o *otherServer) imap.Options, configure ...func(p *Puller)) (here, there side, logs *syncBuffer) {
	t.Helper()
	other := newOtherServer(t)
	for folder, subjects := range map[string][]string{"INBOX": {"inbox 1", "inbox 2"}, "Work": {"work 1", "work 2"}} {
		for _, s := range subjects {
			other.add(t, folder, s, strings.ReplaceAll(s, " ", "-")+"@example.org", time.Now().UTC().Add(-time.Hour))
		}
	}
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctl := &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}
	ctx, cancel := context.WithCancel(context.Background())
	p := newPuller(t, ctl, target, behind(other))
	logs = &syncBuffer{}
	p.log = slog.New(slog.NewTextHandler(logs, nil))
	p.CheckEvery, p.ScanEvery, p.IdleFor, p.PollEvery, p.SyncAgain = time.Second, time.Hour, time.Hour, time.Hour, time.Second
	for _, c := range configure {
		c(p)
	}
	t.Cleanup(func() { cancel(); p.Wait() })
	p.Tick(ctx)
	here, there = side{t, target, linkedMB}, side{t, other.st, mb}
	eventually(t, "the first pull", func() bool {
		return here.in("Inbox", "inbox 1") && here.in("Inbox", "inbox 2") && here.in("Work", "work 1") && here.in("Work", "work 2")
	})
	return here, there, logs
}

func TestWithCondstoreAChangeInAnotherFolderIsHereWithinAMinute(t *testing.T) {
	t.Parallel()
	var cs *condstore
	here, there, logs := waiting(t, func(o *otherServer) imap.Options {
		cs = newCondstore(t, o.st)
		return cs.start(t, o.opts)
	})
	// the sync has listed Work whole once: from then on, with CONDSTORE, a change there is asked for with CHANGEDSINCE.
	// (Before it, the change would come with that first listing, which shows nothing of S2.)
	eventually(t, "the sync's listing of Work", func() bool { return cs.lists("Work") > 0 })
	whole := cs.lists("Work")
	there.flag("work 1", store.FlagSeen, 0) // read at the other server, in a folder that is not the Inbox
	eventually(t, "the flag here", func() bool { return here.flags("work 1")&store.FlagSeen != 0 })
	if cs.told("Work") == 0 {
		t.Error("the change was not asked for with CHANGEDSINCE")
	}
	if n := cs.lists("Work"); n != whole {
		t.Errorf("Work was listed whole %d times more for a change of one flag", n-whole)
	}
	if cs.count("ENABLE CONDSTORE") == 0 {
		t.Error("CONDSTORE was not enabled")
	}
	if here.flags("work 2") != 0 || here.flags("inbox 1") != 0 {
		t.Error("a flag nobody set is here")
	}

	// a change here goes there and does not come back
	here.flag("work 2", store.FlagFlagged, 0)
	eventually(t, "the flag there", func() bool { return there.flags("work 2")&store.FlagFlagged != 0 })
	there.flag("inbox 2", store.FlagSeen, 0)
	eventually(t, "a change in the Inbox", func() bool { return here.flags("inbox 2")&store.FlagSeen != 0 })
	if here.flags("work 2") != store.FlagFlagged || here.flags("work 1") != store.FlagSeen {
		t.Errorf("flags here: work 1 %v, work 2 %v", here.flags("work 1"), here.flags("work 2"))
	}
	if !strings.Contains(logs.String(), "condstore=true") || !strings.Contains(logs.String(), "CONDSTORE") {
		t.Errorf("the capabilities were not logged with CONDSTORE in use: %q", logs.String())
	}
}

func TestWithoutCondstoreTheInboxIsListedEveryMinute(t *testing.T) {
	t.Parallel()
	// our own server: no CONDSTORE, so a change of flags does not show in a folder's state
	here, there, logs := waiting(t, func(o *otherServer) imap.Options { return o.opts })
	there.flag("inbox 1", store.FlagSeen, 0)
	eventually(t, "the flag set in the Inbox there, here", func() bool { return here.flags("inbox 1")&store.FlagSeen != 0 })
	if !strings.Contains(logs.String(), "condstore=false") {
		t.Errorf("the capabilities were not logged with CONDSTORE not in use: %q", logs.String())
	}
}
