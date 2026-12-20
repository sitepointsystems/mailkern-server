package imapd

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/training"
)

// APPEND (RFC 3501 6.3.11, UIDPLUS RFC 4315), COPY, MOVE (RFC 6851), EXPUNGE and UID EXPUNGE, and IDLE (RFC 2177).

// idlePoll is how often an IDLE session looks at its folder for changes.
const idlePoll = 2 * time.Second

// appendCommand answers an APPEND whose message literal comes next on the wire (errAppendData): prefix is the
// command up to and including the literal's {n}. The message is streamed into the store, never held whole.
func (s *session) appendCommand(prefix []byte, r *commandReader) {
	n, sync := r.appendN, r.appendSync
	tag := tagOf(prefix)
	// refuse answers before the message is sent. A synchronising literal is then never sent; a
	// non-synchronising one (at most 4 KiB) is on its way and is read and dropped.
	refuse := func(status, text string) {
		if !sync {
			if _, err := io.CopyN(io.Discard, s.br, n); err != nil {
				s.state = stateLogout
				return
			}
			if _, err := r.line(s.srv.cfg.MaxCommandBytes); err != nil {
				s.state = stateLogout
				return
			}
		}
		if status == "BAD" {
			s.bad(tag, text)
			return
		}
		s.tagged(tag, status, text)
	}
	open := bytes.LastIndexByte(prefix, '{')
	cmd, err := parseCommand(bytes.TrimSuffix(prefix[:open], []byte(" ")))
	if err != nil || s.state == stateNotAuth {
		refuse("BAD", "APPEND takes a folder, optional flags and date, and a message")
		return
	}
	p := cmd.args
	folder, err := mailboxArg(p)
	var flags store.Flag
	var kws []string
	date := s.srv.now()
	if err == nil && !p.done() {
		err = p.sp()
		if err == nil && p.peek() == '(' {
			if flags, kws, err = p.flagArgs(); err == nil && !p.done() {
				err = p.sp()
			}
		}
		if err == nil && p.peek() == '"' {
			date, err = p.appendDate()
		}
	}
	if err == nil {
		err = p.end()
	}
	if err != nil {
		refuse("BAD", "APPEND takes a folder, optional flags and date, and a message")
		return
	}
	pl, f, rights, o := s.resolve(folder, acl.Insert)
	switch {
	case o == missing && (pl.own || pl.h == nil):
		refuse("NO", "[TRYCREATE] No such folder")
		return
	case o == missing:
		refuse("NO", "[NONEXISTENT] No such folder")
		return
	case o == denied:
		refuse("NO", "[NOPERM] The folder does not allow this")
		return
	case n > int64(s.srv.cfg.MaxAppendBytes):
		refuse("NO", "[TOOBIG] The message is larger than "+strconv.Itoa(s.srv.cfg.MaxAppendBytes)+" bytes")
		return
	case n == 0:
		refuse("NO", "An empty message cannot be appended")
		return
	case !pl.h.Fits(n):
		refuse("NO", "[OVERQUOTA] The mailbox is full")
		return
	}
	flags, kws = allowedFlags(rights, flags, kws)
	if sync {
		s.bw.WriteString("+ Ready for literal data\r\n")
		if s.flush() != nil {
			s.state = stateLogout
			return
		}
	}
	body := &io.LimitedReader{R: s.br, N: n}
	m, appendErr := pl.h.Append(f.ID, body, date, flags, canonicalKeywords(kws, nil))
	// Whatever the store did, the rest of the literal and the end of the line are the client's: read them.
	if body.N > 0 {
		if _, err := io.CopyN(io.Discard, s.br, body.N); err != nil {
			s.state = stateLogout
			return
		}
	}
	rest, err := r.line(s.srv.cfg.MaxCommandBytes)
	if err != nil {
		s.readFailed(nil, err)
		s.state = stateLogout
		return
	}
	if len(rest) > 0 {
		// MULTIAPPEND (RFC 3502) is not offered: a second message is not read.
		if appendErr == nil {
			_, _ = pl.h.Expunge(f.ID, []uint32{m.UID})
		}
		s.bad(tag, "One message per APPEND")
		return
	}
	if appendErr != nil {
		if errors.Is(appendErr, store.ErrOverQuota) {
			s.tagged(tag, "NO", "[OVERQUOTA] The mailbox is full")
			return
		}
		s.storeFailed(tag, appendErr)
		return
	}
	s.srv.counts.add(CountAppend)
	st, _ := pl.h.Status(f.ID)
	if s.sel != nil && s.sel.id == f.ID {
		s.refresh()
	}
	s.tagged(tag, "OK", "[APPENDUID "+uidString(st.UIDValidity)+" "+uidString(m.UID)+"] APPEND completed")
}

// appendDate reads APPEND's date-time: "dd-Mon-yyyy hh:mm:ss +zzzz".
func (p *parser) appendDate() (time.Time, error) {
	s, err := p.str()
	if err != nil {
		return time.Time{}, err
	}
	t, err := time.Parse("_2-Jan-2006 15:04:05 -0700", s)
	if err != nil {
		return time.Time{}, errSyntax
	}
	return t, nil
}

// copyMove answers COPY, MOVE and their UID forms. A COPY that fails half-way takes back the copies it made, so
// it is all or nothing (RFC 3501 6.4.7).
func (s *session) copyMove(tag string, p *parser, byUID, move bool) {
	cmd := map[bool]string{false: "COPY", true: "MOVE"}[move]
	if byUID {
		cmd = "UID " + cmd
	}
	if s.state != stateSelected {
		s.bad(tag, cmd+" needs a selected folder")
		return
	}
	set, err := p.seqSet()
	if err == nil {
		err = p.sp()
	}
	var folder string
	if err == nil {
		folder, err = mailboxArg(p)
	}
	if err == nil {
		err = p.end()
	}
	if err != nil {
		s.bad(tag, cmd+" takes a sequence set and a folder")
		return
	}
	if move && s.sel.readOnly {
		s.tagged(tag, "NO", "The folder is open read-only")
		return
	}
	if move && !s.selRights().Has(acl.DeleteMsg|acl.Expunge) {
		s.tagged(tag, "NO", "[NOPERM] The folder does not allow moving messages out")
		return
	}
	pl, dest, destRights, o := s.resolve(folder, acl.Insert)
	switch {
	case o == missing && (pl.own || pl.h == nil):
		s.tagged(tag, "NO", "[TRYCREATE] No such folder")
		return
	case !s.answerResolve(tag, o):
		return
	}
	targets, err := s.targets(set, byUID)
	if errors.Is(err, errBadSequence) {
		s.bad(tag, "Invalid message sequence number")
		return
	}
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	if len(targets) == 0 {
		s.tagged(tag, "OK", cmd+" completed; no messages")
		return
	}
	var src, dst []uint32
	var made []store.Message
	for _, t := range targets {
		rc, err := s.sel.h.OpenMessage(t.msg)
		var m store.Message
		if err == nil {
			flags, kws := allowedFlags(destRights, t.msg.Flags, t.msg.Keywords)
			m, err = pl.h.Append(dest.ID, rc, t.msg.InternalDate, flags, kws)
			rc.Close()
		}
		if err != nil {
			if len(dst) > 0 {
				if _, uerr := pl.h.Expunge(dest.ID, dst); uerr != nil {
					s.srv.log.Error("imap copy could not take back its copies", s.logAttrs("account", s.account.Address, "error", uerr.Error())...)
				}
			}
			if errors.Is(err, store.ErrOverQuota) {
				s.tagged(tag, "NO", "[OVERQUOTA] The mailbox is full; nothing was copied")
				return
			}
			s.srv.log.Error("imap copy failed", s.logAttrs("account", s.account.Address, "uid", t.msg.UID, "error", err.Error())...)
			s.tagged(tag, "NO", "[SERVERBUG] The messages could not be copied; nothing was copied")
			return
		}
		src, dst = append(src, t.msg.UID), append(dst, m.UID)
		made = append(made, m)
	}
	fromRole := s.folderRole(s.sel.id)
	st, _ := pl.h.Status(dest.ID)
	code := "[COPYUID " + uidString(st.UIDValidity) + " " + uidSetString(src) + " " + uidSetString(dst) + "]"
	if !move {
		s.flagFolders(pl.h.Mailbox(), fromRole, dest.Role, training.ViaCopy, made)
		s.srv.counts.add(CountCopy)
		if s.sel.id == dest.ID {
			s.refresh()
		}
		s.tagged(tag, "OK", code+" COPY completed")
		return
	}
	s.untagged("OK " + code + " Moved")
	removed, err := s.sel.h.Expunge(s.sel.id, src)
	s.reportExpunged(removed)
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	s.flagFolders(pl.h.Mailbox(), fromRole, dest.Role, training.ViaMove, made)
	s.srv.counts.add(CountMove)
	s.refresh()
	s.tagged(tag, "OK", cmd+" completed")
}

// expunge answers EXPUNGE and UID EXPUNGE (UIDPLUS): the messages flagged \Deleted, all of them or those in the
// set, are removed, and each is reported by its number.
func (s *session) expunge(tag string, p *parser, byUID bool) {
	cmd := "EXPUNGE"
	if byUID {
		cmd = "UID EXPUNGE"
	}
	if s.state != stateSelected {
		s.bad(tag, cmd+" needs a selected folder")
		return
	}
	var r resolved
	if byUID {
		set, err := p.seqSet()
		if err == nil {
			err = p.end()
		}
		if err != nil {
			s.bad(tag, "UID EXPUNGE takes a UID set")
			return
		}
		var max uint32
		if n := len(s.sel.uids); n > 0 {
			max = s.sel.uids[n-1]
		}
		r = set.resolve(max)
	} else if p.end() != nil {
		s.bad(tag, "EXPUNGE takes no arguments")
		return
	}
	if s.sel.readOnly {
		s.tagged(tag, "NO", "The folder is open read-only")
		return
	}
	if !s.selRights().Has(acl.Expunge) {
		s.tagged(tag, "NO", "[NOPERM] The folder does not allow expunging")
		return
	}
	msgs, err := s.sel.h.Messages(s.sel.id)
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	known := make(map[uint32]bool, len(s.sel.uids))
	for _, u := range s.sel.uids {
		known[u] = true
	}
	var uids []uint32
	for _, m := range msgs {
		if m.Flags&store.FlagDeleted != 0 && known[m.UID] && (!byUID || r.contains(m.UID)) {
			uids = append(uids, m.UID)
		}
	}
	removed, err := s.sel.h.Expunge(s.sel.id, uids)
	s.reportExpunged(removed)
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	s.srv.counts.add(CountExpunge)
	s.refresh()
	s.tagged(tag, "OK", cmd+" completed")
}

// reportExpunged sends EXPUNGE for each removed UID the client knows, highest number first, so each number is
// right when it arrives, and forgets them.
func (s *session) reportExpunged(removed []uint32) {
	if len(removed) == 0 {
		return
	}
	gone := make(map[uint32]bool, len(removed))
	for _, u := range removed {
		gone[u] = true
	}
	for i := len(s.sel.uids) - 1; i >= 0; i-- {
		if u := s.sel.uids[i]; gone[u] {
			s.untagged(strconv.Itoa(i+1) + " EXPUNGE")
			s.sel.uids = slices.Delete(s.sel.uids, i, i+1)
			delete(s.sel.modseq, u)
		}
	}
}

// uidSetString writes UIDs in their order as a uid-set, runs of consecutive UIDs as ranges.
func uidSetString(uids []uint32) string {
	var b strings.Builder
	for i := 0; i < len(uids); {
		j := i
		for j+1 < len(uids) && uids[j+1] == uids[j]+1 {
			j++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(uidString(uids[i]))
		if j > i {
			b.WriteByte(':')
			b.WriteString(uidString(uids[j]))
		}
		i = j + 1
	}
	return b.String()
}

// idle answers IDLE: changes to the selected folder are reported as they happen until the client sends DONE.
// A goroutine waits for DONE while this one only writes.
func (s *session) idle(tag string, p *parser, r *commandReader) {
	if p.end() != nil {
		s.bad(tag, "IDLE takes no arguments")
		return
	}
	s.bw.WriteString("+ idling\r\n")
	if s.flush() != nil {
		s.state = stateLogout
		return
	}
	type lineResult struct {
		line []byte
		err  error
	}
	done := make(chan lineResult, 1)
	_ = s.conn.SetReadDeadline(time.Time{})
	if s.revoked.Load() { // revoked while the deadline was cleared: it would not wake the read
		s.byeRevoked()
		s.state = stateLogout
		return
	}
	go func() {
		line, err := r.line(64)
		done <- lineResult{line, err}
	}()
	stop := func() lineResult {
		_ = s.raw.SetReadDeadline(time.Now())
		return <-done
	}
	tick := time.NewTicker(s.srv.idlePoll)
	defer tick.Stop()
	limit := time.NewTimer(s.srv.cfg.IdleTimeout)
	defer limit.Stop()
	keepalive := time.NewTicker(s.srv.cfg.IdleKeepalive)
	defer keepalive.Stop()
	for {
		select {
		case <-keepalive.C:
			// A line now and then keeps NAT and firewall state alive for a client that idles behind them.
			s.untagged("OK Still here")
			if s.flush() != nil {
				stop()
				s.state = stateLogout
				return
			}
		case res := <-done:
			switch {
			case res.err != nil:
				if s.ctx.Err() != nil {
					s.srv.counts.add(CountShutdown)
					s.untagged("BYE Server shutting down")
				} else if s.revoked.Load() {
					s.byeRevoked()
				}
				s.state = stateLogout
			case strings.EqualFold(string(res.line), "DONE"):
				s.refresh()
				s.tagged(tag, "OK", "IDLE terminated")
			default:
				s.bad(tag, "IDLE ends with DONE")
			}
			return
		case <-tick.C:
			s.refresh()
			if s.flush() != nil {
				stop()
				s.state = stateLogout
				return
			}
		case <-limit.C:
			stop()
			s.srv.counts.add(CountIdleTimeout)
			s.untagged("BYE Autologout; idle for too long")
			s.state = stateLogout
			return
		case <-s.ctx.Done():
			stop()
			s.srv.counts.add(CountShutdown)
			s.untagged("BYE Server shutting down")
			s.state = stateLogout
			return
		}
	}
}
