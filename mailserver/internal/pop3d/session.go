package pop3d

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

type state int

const (
	stateAuthorization state = iota
	stateTransaction
	stateDone
)

const (
	bufferSize  = 4096
	authTimeout = 10 * time.Second
)

type session struct {
	srv     *Server
	ctx     context.Context
	raw     net.Conn // the TCP connection, for deadlines at shutdown
	conn    net.Conn // raw, or TLS over it
	br      *bufio.Reader
	bw      *bufio.Writer
	trace   string
	remote  netip.AddrPort
	key     netip.Prefix
	hasIP   bool
	started time.Time
	release func()

	tokens    float64   // the command bucket (throttle)
	rateLast  time.Time // when it was last filled
	throttled bool      // the session has been slowed down once, and that was logged

	state     state
	tls       bool
	user      string // from USER, waiting for PASS
	userGiven bool
	account   Account
	locked    bool // the session holds its mailbox in Locks
	handle    *store.Handle
	inbox     string
	msgs      []store.Message // the maildrop as it was at login, numbered from 1
	deleted   []bool
	authFails int
	errors    int
	tries     int // PASS attempts, for the end-of-session log line
	retrieved int

	revoked    atomic.Bool // its login was revoked (revoke.go): the next read ends it
	unregister func()      // removes it from the open sessions; nil before login
}

// deadlineWriter sets the write deadline before every write, so a long RETR may take as long as it needs while
// each buffer must go out within WriteTimeout.
type deadlineWriter struct{ s *session }

func (d deadlineWriter) Write(p []byte) (int, error) {
	_ = d.s.conn.SetWriteDeadline(d.s.srv.now().Add(d.s.srv.cfg.WriteTimeout))
	return d.s.conn.Write(p)
}

func newSession(ctx context.Context, srv *Server, conn net.Conn, trace string, remote netip.AddrPort, key netip.Prefix, hasIP bool) *session {
	s := &session{srv: srv, ctx: ctx, raw: conn, conn: conn, trace: trace, remote: remote, key: key, hasIP: hasIP, started: srv.now()}
	_, s.tls = conn.(*tls.Conn)
	s.br = bufio.NewReaderSize(conn, bufferSize)
	s.bw = bufio.NewWriterSize(deadlineWriter{s}, bufferSize)
	return s
}

func (s *session) logAttrs(more ...any) []any {
	return append([]any{"trace_id", s.trace, "remote_ip", addrString(s.remote)}, more...)
}

func (s *session) serve() {
	defer s.release()
	defer func() {
		if r := recover(); r != nil {
			s.srv.counts.add(CountPanics)
			s.srv.log.Error("pop3 session panicked", s.logAttrs("panic", fmt.Sprint(r), "stack", string(debug.Stack()))...)
		}
	}()
	if s.srv.cfg.ImplicitTLS && !s.tls {
		if !s.handshake() {
			return
		}
	}
	s.srv.log.Info("pop3 session started", s.logAttrs("tls", s.tls)...)
	s.ok(s.srv.cfg.Hostname + " Mailkern POP3 ready (trace " + s.trace + ")")
	if s.bw.Flush() != nil {
		return
	}
	for s.state != stateDone {
		deadline := s.srv.now().Add(s.srv.cfg.IdleTimeout)
		if login := s.started.Add(s.srv.cfg.LoginTimeout); s.state == stateAuthorization && login.Before(deadline) {
			deadline = login
		}
		_ = s.conn.SetReadDeadline(deadline)
		if s.revoked.Load() { // revoked while a command ran: the deadline just set would not wake the read
			s.unlock()
			s.byeRevoked()
			break
		}
		line, err := readLine(s.br)
		if err != nil {
			s.unlock()
			s.readFailed(err)
			break
		}
		s.throttle()
		s.dispatch(line)
		if s.state == stateDone {
			s.unlock()
		}
		if s.bw.Flush() != nil {
			break
		}
	}
	s.srv.log.Info("pop3 session ended", s.logAttrs("account", s.account.Address, "logged_in", s.account.Address != "",
		"login_attempts", s.tries, "failed_logins", s.authFails, "retrieved", s.retrieved)...)
}

// unlock gives the mailbox back to Locks, once. It runs before the session's last reply is written and before the
// connection is closed: a client that sees either may log in again at once, and must not be refused with [IN-USE]
// by the session it has just ended.
func (s *session) unlock() {
	if s.locked {
		s.locked = false
		s.srv.locks.release(s.account.Mailbox)
	}
}

// readFailed says why the session ends when a line could not be read. Nothing marked is deleted: only QUIT does
// that (RFC 1939, 6).
func (s *session) readFailed(err error) {
	var ne net.Error
	switch {
	case s.ctx.Err() != nil:
		s.srv.counts.add(CountShutdown)
		s.err("[SYS/TEMP] Server shutting down; nothing was deleted")
	case s.revoked.Load():
		s.byeRevoked()
		return
	case errors.As(err, &ne) && ne.Timeout() || errors.Is(err, os.ErrDeadlineExceeded):
		if s.state == stateAuthorization {
			s.srv.counts.add(CountLoginTimeout)
			s.err("No login in time")
		} else {
			s.srv.counts.add(CountIdleTimeout)
			s.err("Idle for too long; nothing was deleted")
		}
	case errors.Is(err, errLineTooLong):
		s.srv.counts.add(CountTooLong)
		s.err("Command line too long")
	case errors.Is(err, errBareLF):
		s.srv.counts.add(CountBareLF)
		s.err("Lines must end in CRLF")
	default:
		return
	}
	_ = s.bw.Flush()
}

func (s *session) ok(text string) {
	s.bw.WriteString("+OK")
	if text != "" {
		s.bw.WriteByte(' ')
		s.bw.WriteString(text)
	}
	s.bw.WriteString("\r\n")
}

func (s *session) err(text string) {
	s.bw.WriteString("-ERR ")
	s.bw.WriteString(text)
	s.bw.WriteString("\r\n")
}

// bad answers a command that was not understood or not valid here, and ends the session after MaxErrors.
func (s *session) bad(text string) {
	s.err(text)
	s.srv.counts.add(CountBad)
	s.errors++
	if s.errors >= s.srv.cfg.MaxErrors {
		s.srv.counts.add(CountTooManyErrors)
		s.err("Too many errors")
		s.state = stateDone
	}
}

// authAllowed: a password may be sent on this connection.
func (s *session) authAllowed() bool { return s.tls || s.srv.cfg.InsecureAuth }

func (s *session) dispatch(line []byte) {
	cmd, err := parseCommand(line)
	if err != nil {
		s.bad("Command not understood")
		return
	}
	switch cmd.name {
	case "QUIT":
		if cmd.spaced {
			s.bad("QUIT takes no arguments")
			return
		}
		s.quit()
		return
	case "CAPA":
		if cmd.spaced {
			s.bad("CAPA takes no arguments")
			return
		}
		s.capa()
		return
	case "NOOP":
		if cmd.spaced || s.state != stateTransaction {
			s.bad("NOOP is not valid here")
			return
		}
		s.ok("")
		return
	}
	if s.state == stateAuthorization {
		switch cmd.name {
		case "USER":
			s.userCommand(cmd)
		case "PASS":
			s.passCommand(cmd)
		case "STLS":
			s.userGiven = false
			s.stls(cmd)
		case "STAT", "LIST", "UIDL", "RETR", "DELE", "RSET", "TOP":
			s.userGiven = false
			s.bad("Log in first")
		default:
			s.userGiven = false
			s.bad("Unknown command")
		}
		return
	}
	switch cmd.name {
	case "STAT":
		if cmd.spaced {
			s.bad("STAT takes no arguments")
			return
		}
		n, size := s.count()
		s.ok(strconv.Itoa(n) + " " + strconv.FormatInt(size, 10))
	case "LIST", "UIDL":
		s.listing(cmd)
	case "RETR":
		s.retr(cmd)
	case "TOP":
		s.top(cmd)
	case "DELE":
		i, ok := s.message(cmd)
		if !ok {
			return
		}
		s.deleted[i] = true
		s.ok("Message " + cmd.arg + " deleted")
	case "RSET":
		if cmd.spaced {
			s.bad("RSET takes no arguments")
			return
		}
		clear(s.deleted)
		n, size := s.count()
		s.ok("Maildrop has " + strconv.Itoa(n) + " messages (" + strconv.FormatInt(size, 10) + " octets)")
	case "USER", "PASS", "STLS":
		s.bad("Already logged in")
	default:
		s.bad("Unknown command")
	}
}

// capa lists the capabilities (RFC 2449). USER is listed only where a password may be sent, STLS only where TLS
// can still start.
func (s *session) capa() {
	s.ok("Capability list follows")
	if s.state == stateAuthorization {
		if s.stlsAvailable() {
			s.bw.WriteString("STLS\r\n")
		}
		if s.authAllowed() {
			s.bw.WriteString("USER\r\n")
		}
	}
	s.bw.WriteString("TOP\r\nUIDL\r\nRESP-CODES\r\nAUTH-RESP-CODE\r\nIMPLEMENTATION Mailkern\r\n.\r\n")
}

func (s *session) stlsAvailable() bool {
	return !s.tls && s.srv.cfg.TLS != nil && !s.srv.cfg.ImplicitTLS
}

// stls starts TLS on the connection (RFC 2595, 4). The session stays in the AUTHORIZATION state.
func (s *session) stls(cmd command) {
	if cmd.spaced {
		s.bad("STLS takes no arguments")
		return
	}
	if !s.stlsAvailable() {
		s.bad("STLS is not available")
		return
	}
	s.ok("Begin TLS negotiation")
	if s.bw.Flush() != nil {
		s.state = stateDone
		return
	}
	if s.br.Buffered() > 0 {
		// Anything sent after STLS before the handshake could be injected in clear text: the session ends.
		s.srv.counts.add(CountPipelinedSTLS)
		s.srv.log.Info("pop3 session dropped: commands pipelined after STLS", s.logAttrs()...)
		s.state = stateDone
		return
	}
	if !s.handshake() {
		s.state = stateDone
	}
}

// handshake runs the TLS handshake on the connection, within HandshakeTimeout.
func (s *session) handshake() bool {
	t := tls.Server(s.raw, s.srv.cfg.TLS)
	_ = s.raw.SetDeadline(s.srv.now().Add(s.srv.cfg.HandshakeTimeout))
	if err := t.HandshakeContext(s.ctx); err != nil {
		s.srv.counts.add(CountTLSHandshakeFailed)
		s.srv.log.Info("pop3 TLS handshake failed", s.logAttrs("error", err.Error())...)
		return false
	}
	_ = s.raw.SetDeadline(time.Time{})
	s.conn, s.tls = t, true
	s.br.Reset(t)
	return true
}

// needsTLS is the answer to a login before TLS.
func (s *session) needsTLS() string {
	if s.stlsAvailable() {
		return "[AUTH] Send STLS first; a password is taken over TLS only"
	}
	return "[AUTH] Log in over TLS only"
}

func (s *session) userCommand(cmd command) {
	s.userGiven = false
	if !s.authAllowed() {
		// Refused at USER, so a client never sends the password in clear text after it.
		s.srv.counts.add(CountLoginNeedsTLS)
		s.err(s.needsTLS())
		return
	}
	if !cmd.spaced || len(cmd.arg) > maxUsername || strings.ContainsRune(cmd.arg, ' ') {
		s.bad("USER takes one address")
		return
	}
	s.user, s.userGiven = cmd.arg, true
	s.ok("Send the password")
}

// passCommand checks the credentials and opens the maildrop. The password is the rest of the line, spaces and
// all. It is never logged; nor is a user name that failed, which may be a password typed in the wrong field.
func (s *session) passCommand(cmd command) {
	if !s.userGiven {
		s.bad("Send USER first")
		return
	}
	s.userGiven = false
	s.tries++
	if !s.authAllowed() {
		s.srv.counts.add(CountLoginNeedsTLS)
		s.err(s.needsTLS())
		return
	}
	cfg := s.srv.cfg
	user := s.user
	s.user = ""
	if s.hasIP && s.srv.failures.blocked(s.key, s.srv.now()) {
		s.srv.counts.add(CountLoginsBlocked)
		s.srv.sleep(s.ctx, cfg.AuthFailureDelay)
		s.err("[SYS/TEMP] Too many failed logins from your address; try again later")
		return
	}
	if s.srv.accountFails.slow(user, s.srv.now()) {
		s.srv.counts.add(CountLoginsSlowed)
		s.srv.sleep(s.ctx, cfg.AccountFailureDelay)
	}
	var acc Account
	err := ErrBadLogin
	if cmd.spaced && len(cmd.arg) <= maxPassword {
		ctx, cancel := context.WithTimeout(s.ctx, authTimeout)
		acc, err = s.srv.auth.Authenticate(ctx, user, cmd.arg, s.remote.Addr())
		cancel()
	}
	var refused *Refused
	switch {
	case err == nil:
	case errors.Is(err, ErrBadLogin):
		s.srv.counts.add(CountLoginFailed)
		s.srv.log.Info("pop3 login failed", s.logAttrs("attempt", s.authFails+1)...)
		if s.hasIP {
			s.srv.failures.fail(s.key, s.srv.now())
		}
		s.srv.accountFails.fail(user, s.srv.now())
		s.srv.sleep(s.ctx, cfg.AuthFailureDelay)
		s.err("[AUTH] Authentication failed")
		s.authFails++
		if s.authFails >= cfg.MaxAuthFailures {
			s.srv.counts.add(CountTooManyAuthFails)
			s.err("Too many failed logins")
			s.state = stateDone
		}
		return
	case errors.As(err, &refused):
		s.srv.counts.add(CountLoginRefused)
		s.srv.log.Info("pop3 login refused", s.logAttrs("reason", refused.Reason)...)
		s.err("[AUTH] This mailbox may not log in now")
		return
	default:
		s.srv.counts.add(CountLoginUnavailable)
		s.srv.log.Warn("pop3 login could not be checked", s.logAttrs("error", err.Error())...)
		s.err("[SYS/TEMP] Logins cannot be checked now; try again later")
		return
	}
	if s.srv.store == nil {
		s.srv.counts.add(CountLoginUnavailable)
		s.err("[SYS/TEMP] The mail store is not available; try again later")
		return
	}
	if !s.srv.locks.take(acc.Mailbox) {
		s.srv.counts.add(CountLoginInUse)
		s.srv.log.Info("pop3 login refused", s.logAttrs("account", acc.Address, "reason", "in_use")...)
		s.err("[IN-USE] Another POP3 session has this mailbox; try again later")
		return
	}
	h, err := s.srv.store.Open(acc.Mailbox)
	var msgs []store.Message
	if err == nil {
		msgs, err = h.Messages(h.Inbox())
	}
	if err != nil {
		s.srv.locks.release(acc.Mailbox)
		s.srv.counts.add(CountMailboxUnreadable)
		s.srv.log.Error("pop3 mailbox cannot be read", s.logAttrs("account", acc.Address, "error", err.Error())...)
		s.err("[SYS/TEMP] The mailbox cannot be read now; try again later")
		return
	}
	s.srv.counts.add(CountLoggedIn)
	s.account, s.locked, s.handle, s.inbox, s.state = acc, true, h, h.Inbox(), stateTransaction
	s.msgs, s.deleted = msgs, make([]bool, len(msgs))
	s.register(cmd.arg)
	s.srv.log.Info("pop3 login", s.logAttrs("account", acc.Address, "tenant", acc.Tenant, "messages", len(msgs))...)
	n, size := s.count()
	s.ok("Logged in; " + strconv.Itoa(n) + " messages (" + strconv.FormatInt(size, 10) + " octets)")
}

// count is the maildrop without the messages marked as deleted.
func (s *session) count() (int, int64) {
	n, size := 0, int64(0)
	for i, m := range s.msgs {
		if !s.deleted[i] {
			n++
			size += m.Size
		}
	}
	return n, size
}

// message finds the message a command names; it answers -ERR itself when there is none.
func (s *session) message(cmd command) (int, bool) {
	if !cmd.spaced {
		s.bad(cmd.name + " takes a message number")
		return 0, false
	}
	n, ok := msgNumber(cmd.arg)
	if !ok {
		s.bad("Not a message number")
		return 0, false
	}
	if n > len(s.msgs) {
		s.err("No message " + cmd.arg)
		return 0, false
	}
	if s.deleted[n-1] {
		s.err("Message " + cmd.arg + " is deleted")
		return 0, false
	}
	return n - 1, true
}

// listing is LIST (sizes) and UIDL (the blob ids), for one message or all.
func (s *session) listing(cmd command) {
	value := func(m store.Message) string {
		if cmd.name == "UIDL" {
			return m.Blob
		}
		return strconv.FormatInt(m.Size, 10)
	}
	if cmd.spaced {
		i, ok := s.message(cmd)
		if ok {
			s.ok(strconv.Itoa(i+1) + " " + value(s.msgs[i]))
		}
		return
	}
	if cmd.name == "UIDL" {
		s.ok("Unique ids follow")
	} else {
		n, size := s.count()
		s.ok(strconv.Itoa(n) + " messages (" + strconv.FormatInt(size, 10) + " octets)")
	}
	for i, m := range s.msgs {
		if s.deleted[i] {
			continue
		}
		s.bw.WriteString(strconv.Itoa(i + 1))
		s.bw.WriteByte(' ')
		s.bw.WriteString(value(m))
		s.bw.WriteString("\r\n")
	}
	s.bw.WriteString(".\r\n")
}

// retr sends a message. A message expunged over IMAP since the login is answered -ERR. A file that cannot be
// read halfway cannot be answered any more: the session ends, and nothing is deleted.
// RETR marks the message \Seen, as an IMAP client that read it would; TOP does not.
func (s *session) retr(cmd command) {
	i, ok := s.message(cmd)
	if !ok || !s.send(cmd.arg, s.msgs[i], -1) {
		return
	}
	s.retrieved++
	s.srv.counts.add(CountRetrieved)
	if s.msgs[i].Flags&store.FlagSeen != 0 {
		return
	}
	m, err := s.handle.AddFlags(s.inbox, s.msgs[i].UID, store.FlagSeen)
	switch {
	case err == nil:
		s.msgs[i].Flags = m.Flags
	case errors.Is(err, store.ErrNoMessage):
		// Expunged over IMAP after it was read: nothing to mark.
	default:
		s.srv.counts.add(CountSeenFailed)
		s.srv.log.Warn("pop3 message not marked as seen", s.logAttrs("account", s.account.Address, "error", err.Error())...)
	}
}

// top sends a message's header section, the blank line after it and the first n lines of its body (RFC 1939, 7).
func (s *session) top(cmd command) {
	if !cmd.spaced {
		s.bad("TOP takes a message number and a number of lines")
		return
	}
	num, lines, two := strings.Cut(cmd.arg, " ")
	n, ok := lineCount(lines)
	if !two || !ok {
		s.bad("TOP takes a message number and a number of lines")
		return
	}
	i, found := s.message(command{name: "TOP", arg: num, spaced: true})
	if found && s.send(num, s.msgs[i], n) {
		s.srv.counts.add(CountTop)
	}
}

// send writes a message as a multi-line response: all of it when bodyLines < 0, else the header section and that
// many body lines. It reports whether the message went out whole.
func (s *session) send(number string, m store.Message, bodyLines int) bool {
	rc, err := s.handle.OpenMessage(m)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.err("Message " + number + " is no longer there")
			return false
		}
		s.srv.counts.add(CountRetrieveFailed)
		s.srv.log.Error("pop3 message cannot be read", s.logAttrs("account", s.account.Address, "error", err.Error())...)
		s.err("[SYS/TEMP] The message cannot be read now")
		return false
	}
	defer rc.Close()
	if bodyLines < 0 {
		s.ok(strconv.FormatInt(m.Size, 10) + " octets")
	} else {
		s.ok("Top of message " + number + " follows")
	}
	dw := newDotWriter(s.bw)
	src := io.LimitReader(rc, m.Size)
	if bodyLines < 0 {
		_, err = io.Copy(dw, src)
	} else {
		err = copyTop(dw, src, bodyLines)
	}
	if err != nil {
		s.srv.counts.add(CountRetrieveFailed)
		s.srv.log.Error("pop3 message not sent whole", s.logAttrs("account", s.account.Address, "error", err.Error())...)
		s.state = stateDone
		return false
	}
	_ = dw.Close()
	return true
}

// quit ends the session; after a login it first removes the messages marked as deleted (the UPDATE state).
func (s *session) quit() {
	s.state = stateDone
	if s.handle == nil {
		s.ok(s.srv.cfg.Hostname + " Mailkern POP3 signing off")
		return
	}
	var uids []uint32
	for i, m := range s.msgs {
		if s.deleted[i] {
			uids = append(uids, m.UID)
		}
	}
	if len(uids) > 0 {
		done, err := s.handle.Expunge(s.inbox, uids)
		for range done {
			s.srv.counts.add(CountDeleted)
		}
		if err != nil {
			s.srv.counts.add(CountUpdateFailed)
			s.srv.log.Error("pop3 deleted messages not removed", s.logAttrs("account", s.account.Address, "error", err.Error())...)
			s.err("[SYS/TEMP] Some deleted messages were not removed")
			return
		}
		s.srv.log.Info("pop3 messages deleted", s.logAttrs("account", s.account.Address, "deleted", len(done))...)
	}
	n, _ := s.count()
	s.ok(s.srv.cfg.Hostname + " Mailkern POP3 signing off (" + strconv.Itoa(n) + " messages left)")
}
