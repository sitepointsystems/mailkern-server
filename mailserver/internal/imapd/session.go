package imapd

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

type state int

const (
	stateNotAuth state = iota
	stateAuth
	stateSelected
	stateLogout
)

const (
	bufferSize   = 4096
	maxSASLLine  = 4096
	authTimeout  = 10 * time.Second
	maxIDPairs   = 30
	maxIDField   = 1024
	maxIDLogged  = 40
	maxEnable    = 20
	maxStatusArg = 10
)

// selection is the selected folder: its id and name, the UIDs the client knows, by sequence number, and the
// modseq of each message's flags as the client last heard them. h is the mailbox the folder is in: the
// session's own (own), or another that shares it (shared.go), whose owner is owner.
type selection struct {
	h        *store.Handle
	owner    store.Mailbox
	own      bool
	id       string
	name     string
	readOnly bool
	uids     []uint32
	modseq   map[uint32]uint64
}

// heard records that the client has been told a message's flags as of its modseq.
func (s *session) heard(m store.Message) {
	if s.sel != nil {
		if _, ok := s.sel.modseq[m.UID]; ok {
			s.sel.modseq[m.UID] = m.ModSeq
		}
	}
}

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

	state     state
	tls       bool
	account   Account
	handle    *store.Handle
	sel       *selection
	authFails int
	errors    int
	// loginTries counts LOGIN and AUTHENTICATE PLAIN attempts, for the end-of-session log line: a session that ends
	// with none means the client never tried to log in (a certificate not yet trusted, a client waiting).
	loginTries int
	// clientName and clientVersion are what the mail program claimed with ID, as cleanID leaves them, for the login log
	// lines; empty without ID. A claim, not a proof: nothing may depend on them.
	clientName, clientVersion string

	accountTaken bool      // the session counts against its mailbox's MaxConnectionsPerAccount
	tokens       float64   // the command bucket (throttle)
	rateLast     time.Time // when it was last filled
	throttled    bool      // the session has been slowed down once, and that was logged

	tr *trace.Trace // the connection's trace for the session's own events (junk.go), made on first use

	revoked    atomic.Bool // its login was revoked (revoke.go): the next read says BYE
	unregister func()      // removes it from the open sessions; nil before login
}

func newSession(ctx context.Context, srv *Server, conn net.Conn, trace string, remote netip.AddrPort, key netip.Prefix, hasIP bool) *session {
	s := &session{srv: srv, ctx: ctx, raw: conn, conn: conn, trace: trace, remote: remote, key: key, hasIP: hasIP, started: srv.now()}
	s.br = bufio.NewReaderSize(conn, bufferSize)
	s.bw = bufio.NewWriterSize(conn, bufferSize)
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
			s.srv.log.Error("imap session panicked", s.logAttrs("panic", fmt.Sprint(r), "stack", string(debug.Stack()))...)
		}
	}()
	if s.srv.cfg.ImplicitTLS {
		if !s.handshake() {
			return
		}
	}
	s.srv.log.Info("imap session started", s.logAttrs("tls", s.tls)...)
	s.untagged("OK [CAPABILITY " + s.capabilities() + "] " + s.srv.cfg.Hostname + " Mailkern IMAP ready (trace " + s.trace + ")")
	if s.flush() != nil {
		return
	}
	r := &commandReader{br: s.br, max: s.srv.cfg.MaxCommandBytes, maxNonSync: s.srv.cfg.MaxNonSyncLiteral, cont: func() error {
		s.bw.WriteString("+ Ready for literal data\r\n")
		return s.flush()
	}}
	for s.state != stateLogout {
		if s.state == stateNotAuth {
			_ = s.conn.SetReadDeadline(s.started.Add(s.srv.cfg.LoginTimeout))
		} else {
			_ = s.conn.SetReadDeadline(s.srv.now().Add(s.srv.cfg.IdleTimeout))
		}
		if s.revoked.Load() { // revoked while a command ran: the deadline just set would not wake the read
			s.byeRevoked()
			_ = s.flush()
			s.state = stateLogout
			continue
		}
		line, err := r.read()
		if err == nil || errors.Is(err, errAppendData) {
			s.throttle()
		}
		if errors.Is(err, errAppendData) {
			s.appendCommand(line, r)
			if s.flush() != nil {
				return
			}
			continue
		}
		if err != nil {
			if !s.readFailed(line, err) {
				return
			}
			continue
		}
		s.dispatch(line, r)
		if s.flush() != nil {
			return
		}
	}
	s.srv.log.Info("imap session ended", s.logAttrs("account", s.account.Address, "logged_in", s.account.Address != "", "login_attempts", s.loginTries, "failed_logins", s.authFails)...)
}

// readFailed answers a command that could not be read; it returns false when the session ends.
func (s *session) readFailed(partial []byte, err error) bool {
	var ne net.Error
	switch {
	case s.ctx.Err() != nil:
		s.srv.counts.add(CountShutdown)
		s.untagged("BYE Server shutting down")
	case s.revoked.Load():
		s.byeRevoked()
	case errors.As(err, &ne) && ne.Timeout() || errors.Is(err, os.ErrDeadlineExceeded):
		if s.state == stateNotAuth {
			s.srv.counts.add(CountLoginTimeout)
			s.untagged("BYE Autologout; no login in time")
		} else {
			s.srv.counts.add(CountIdleTimeout)
			s.untagged("BYE Autologout; idle for too long")
		}
	case errors.Is(err, errLineTooLong):
		s.srv.counts.add(CountTooLong)
		s.untagged("BYE [TOOBIG] Command line too long")
	case errors.Is(err, errBareLF):
		s.srv.counts.add(CountBareLF)
		s.untagged("BYE Lines must end in CRLF")
	case errors.Is(err, errNonSyncLarge):
		s.srv.counts.add(CountLiteralTooLarge)
		s.untagged("BYE [TOOBIG] Literal too large")
	case errors.Is(err, errLiteralLarge):
		// The client waits for "+", which does not come: it sends nothing more for this command.
		s.srv.counts.add(CountLiteralTooLarge)
		s.tagged(tagOf(partial), "BAD", "[TOOBIG] Literal too large")
		return s.flush() == nil && s.countError()
	default:
		return false
	}
	_ = s.flush()
	return false
}

// countError counts a BAD reply; it returns false (after BYE) when there were too many.
func (s *session) countError() bool {
	s.srv.counts.add(CountBad)
	s.errors++
	if s.errors >= s.srv.cfg.MaxErrors {
		s.srv.counts.add(CountTooManyErrors)
		s.untagged("BYE Too many errors")
		_ = s.flush()
		s.state = stateLogout
		return false
	}
	return true
}

func (s *session) bad(tag, text string) {
	s.tagged(tag, "BAD", text)
	s.countError()
}

// armWrite gives the reply about to be written WriteTimeout from now. A reply longer than the buffer is partly
// written before flush; with the deadline of the reply before it, a command that took long, or came after a client
// waited, ended the session instead of answering (#1221).
func (s *session) armWrite() {
	_ = s.conn.SetWriteDeadline(s.srv.now().Add(s.srv.cfg.WriteTimeout))
}

func (s *session) untagged(text string) {
	s.armWrite()
	s.bw.WriteString("* ")
	s.bw.WriteString(text)
	s.bw.WriteString("\r\n")
}

func (s *session) tagged(tag, status, text string) {
	s.armWrite()
	s.bw.WriteString(tag)
	s.bw.WriteByte(' ')
	s.bw.WriteString(status)
	s.bw.WriteByte(' ')
	s.bw.WriteString(text)
	s.bw.WriteString("\r\n")
}

func (s *session) flush() error {
	s.armWrite()
	return s.bw.Flush()
}

// authAllowed: a password may be sent on this connection.
func (s *session) authAllowed() bool { return s.tls || s.srv.cfg.InsecureAuth }

func (s *session) capabilities() string {
	c := "IMAP4rev1 LITERAL- SASL-IR ID ENABLE NAMESPACE UNSELECT CHILDREN SPECIAL-USE UIDPLUS MOVE IDLE APPENDLIMIT=" +
		strconv.Itoa(s.srv.cfg.MaxAppendBytes)
	if s.srv.sharing != nil {
		c += " ACL RIGHTS=texk"
	}
	if s.state == stateNotAuth {
		if !s.tls && s.srv.cfg.TLS != nil && !s.srv.cfg.ImplicitTLS {
			c += " STARTTLS"
		}
		if s.authAllowed() {
			c += " AUTH=PLAIN"
		} else {
			c += " LOGINDISABLED"
		}
	}
	return c
}

// handshake runs the TLS handshake on the connection, within HandshakeTimeout.
func (s *session) handshake() bool {
	t := tls.Server(s.raw, s.srv.cfg.TLS)
	_ = s.raw.SetDeadline(s.srv.now().Add(s.srv.cfg.HandshakeTimeout))
	if err := t.HandshakeContext(s.ctx); err != nil {
		s.srv.counts.add(CountTLSHandshakeFailed)
		s.srv.log.Info("imap TLS handshake failed", s.logAttrs("error", err.Error())...)
		return false
	}
	_ = s.raw.SetDeadline(time.Time{})
	s.conn, s.tls = t, true
	s.br.Reset(t)
	s.bw.Reset(t)
	return true
}

func (s *session) dispatch(line []byte, r *commandReader) {
	cmd, err := parseCommand(line)
	if err != nil {
		tag := cmd.tag
		if tag == "" {
			tag = "*"
		}
		s.bad(tag, "Command not understood")
		return
	}
	args := cmd.args
	if args == nil {
		args = &parser{}
	}
	switch cmd.name {
	case "CAPABILITY":
		if args.end() != nil {
			s.bad(cmd.tag, "CAPABILITY takes no arguments")
			return
		}
		s.untagged("CAPABILITY " + s.capabilities())
		s.tagged(cmd.tag, "OK", "CAPABILITY completed")
		return
	case "NOOP", "CHECK":
		if args.end() != nil || cmd.name == "CHECK" && s.state != stateSelected {
			s.bad(cmd.tag, cmd.name+" is not valid here")
			return
		}
		s.refresh()
		s.tagged(cmd.tag, "OK", cmd.name+" completed")
		return
	case "LOGOUT":
		if args.end() != nil {
			s.bad(cmd.tag, "LOGOUT takes no arguments")
			return
		}
		s.untagged("BYE Logging out")
		s.tagged(cmd.tag, "OK", "LOGOUT completed")
		s.state = stateLogout
		return
	case "ID":
		s.id(cmd.tag, args)
		return
	}
	if s.state == stateNotAuth {
		switch cmd.name {
		case "STARTTLS":
			s.startTLS(cmd.tag, args)
		case "LOGIN":
			s.loginCommand(cmd.tag, args)
		case "AUTHENTICATE":
			s.authenticate(cmd.tag, args, r)
		default:
			s.bad(cmd.tag, "Log in first")
		}
		return
	}
	switch cmd.name {
	case "STARTTLS", "LOGIN", "AUTHENTICATE":
		s.bad(cmd.tag, "Already logged in")
	case "ENABLE":
		s.enable(cmd.tag, args)
	case "NAMESPACE":
		if args.end() != nil {
			s.bad(cmd.tag, "NAMESPACE takes no arguments")
			return
		}
		s.untagged(s.namespaceLine())
		s.tagged(cmd.tag, "OK", "NAMESPACE completed")
	case "GETACL", "SETACL", "DELETEACL", "LISTRIGHTS", "MYRIGHTS":
		if s.srv.sharing == nil {
			s.bad(cmd.tag, "Unknown command")
			return
		}
		s.aclCommand(cmd.tag, cmd.name, args)
	case "LIST", "LSUB":
		s.list(cmd.tag, cmd.name, args)
	case "STATUS":
		s.status(cmd.tag, args)
	case "SELECT", "EXAMINE":
		s.selectFolder(cmd.tag, cmd.name, args)
	case "CREATE", "DELETE", "SUBSCRIBE", "UNSUBSCRIBE":
		s.folderCommand(cmd.tag, cmd.name, args)
	case "RENAME":
		s.rename(cmd.tag, args)
	case "CLOSE", "UNSELECT":
		if args.end() != nil || s.state != stateSelected {
			s.bad(cmd.tag, cmd.name+" needs a selected folder and no arguments")
			return
		}
		if cmd.name == "CLOSE" && !s.sel.readOnly && s.selRights().Has(acl.Expunge) {
			s.expungeDeleted()
		}
		s.sel, s.state = nil, stateAuth
		s.tagged(cmd.tag, "OK", cmd.name+" completed")
	case "FETCH":
		s.fetch(cmd.tag, args, false)
	case "STORE":
		s.store(cmd.tag, args, false)
	case "SEARCH":
		s.search(cmd.tag, args, false)
	case "COPY":
		s.copyMove(cmd.tag, args, false, false)
	case "MOVE":
		s.copyMove(cmd.tag, args, false, true)
	case "EXPUNGE":
		s.expunge(cmd.tag, args, false)
	case "IDLE":
		s.idle(cmd.tag, args, r)
	case "APPEND":
		// An APPEND with its message reaches appendCommand; here it came without one.
		s.bad(cmd.tag, "APPEND takes a folder, optional flags and date, and a message")
	case "UID":
		sub, err := args.atom()
		if err == nil {
			err = args.sp()
		}
		if err != nil {
			s.bad(cmd.tag, "UID takes a command")
			return
		}
		switch sub = strings.ToUpper(sub); sub {
		case "FETCH":
			s.fetch(cmd.tag, args, true)
		case "STORE":
			s.store(cmd.tag, args, true)
		case "SEARCH":
			s.search(cmd.tag, args, true)
		case "COPY":
			s.copyMove(cmd.tag, args, true, false)
		case "MOVE":
			s.copyMove(cmd.tag, args, true, true)
		case "EXPUNGE":
			s.expunge(cmd.tag, args, true)
		default:
			s.bad(cmd.tag, "Unknown UID command")
		}
	default:
		s.bad(cmd.tag, "Unknown command")
	}
}

// cleanID makes an ID value fit for the log: printable ASCII, at most maxIDLogged characters. Quotes and
// backslashes go too: the ban tool's filter also matches escaped quotes, so a value must not be able to look like a
// log field.
func cleanID(value string) string {
	out := make([]byte, 0, maxIDLogged)
	for i := 0; i < len(value) && len(out) < maxIDLogged; i++ {
		if c := value[i]; c >= ' ' && c <= '~' && c != '"' && c != '\\' {
			out = append(out, c)
		}
	}
	return string(out)
}

// id answers ID (RFC 2971) with our name. Of what the client says about itself only name and version are kept, for
// the login log lines; the rest is read and dropped.
func (s *session) id(tag string, p *parser) {
	start := p.i
	var name, version string
	if _, isNil, err := p.nstring(); err == nil && isNil {
		// ID NIL
	} else {
		p.i = start
		if p.peek() != '(' {
			s.bad(tag, "ID takes NIL or a list")
			return
		}
		p.i++
		for n := 0; p.peek() != ')'; n++ {
			if n > 0 && p.sp() != nil {
				s.bad(tag, "ID list not understood")
				return
			}
			var value string
			field, _, err := p.nstring()
			if err == nil {
				err = p.sp()
			}
			if err == nil {
				value, _, err = p.nstring()
				if len(value) > maxIDField {
					err = errSyntax
				}
			}
			if err != nil || len(field) > 30 || n >= maxIDPairs {
				s.bad(tag, "ID list not understood")
				return
			}
			switch strings.ToLower(field) {
			case "name":
				name = cleanID(value)
			case "version":
				version = cleanID(value)
			}
		}
		p.i++
	}
	if p.end() != nil {
		s.bad(tag, "ID list not understood")
		return
	}
	s.clientName, s.clientVersion = name, version
	s.untagged(`ID ("name" "Mailkern")`)
	s.tagged(tag, "OK", "ID completed")
}

func (s *session) enable(tag string, p *parser) {
	for n := 0; ; n++ {
		if _, err := p.atom(); err != nil || n >= maxEnable {
			s.bad(tag, "ENABLE takes capability names")
			return
		}
		if p.done() {
			break
		}
		if p.sp() != nil {
			s.bad(tag, "ENABLE takes capability names")
			return
		}
	}
	// No extension that ENABLE turns on is offered yet.
	s.untagged("ENABLED")
	s.tagged(tag, "OK", "ENABLE completed")
}

func (s *session) startTLS(tag string, p *parser) {
	if p.end() != nil {
		s.bad(tag, "STARTTLS takes no arguments")
		return
	}
	if s.tls || s.srv.cfg.TLS == nil || s.srv.cfg.ImplicitTLS {
		s.bad(tag, "STARTTLS is not available")
		return
	}
	s.tagged(tag, "OK", "Begin TLS negotiation now")
	if s.flush() != nil {
		s.state = stateLogout
		return
	}
	if s.br.Buffered() > 0 {
		// Anything sent after STARTTLS before the handshake could be injected in clear text: the session ends.
		s.srv.counts.add(CountPipelinedStartTLS)
		s.state = stateLogout
		return
	}
	if !s.handshake() {
		s.state = stateLogout
	}
}

func (s *session) loginCommand(tag string, p *parser) {
	user, err := p.astring()
	if err == nil {
		err = p.sp()
	}
	var pass string
	if err == nil {
		pass, err = p.astring()
	}
	if err == nil {
		err = p.end()
	}
	if err != nil {
		s.bad(tag, "LOGIN takes a user name and a password")
		return
	}
	s.login(tag, user, pass)
}

// authenticate runs AUTHENTICATE PLAIN (RFC 4616), with the initial response on the command line (SASL-IR,
// RFC 4959) or after a "+".
func (s *session) authenticate(tag string, p *parser, r *commandReader) {
	mech, err := p.atom()
	if err != nil {
		s.bad(tag, "AUTHENTICATE takes a mechanism")
		return
	}
	if !strings.EqualFold(mech, "PLAIN") {
		s.tagged(tag, "NO", "[CANNOT] Only PLAIN is offered")
		return
	}
	var initial string
	have := false
	if !p.done() {
		if p.sp() != nil {
			s.bad(tag, "AUTHENTICATE not understood")
			return
		}
		if initial, err = p.atom(); err != nil || p.end() != nil {
			s.bad(tag, "AUTHENTICATE not understood")
			return
		}
		have = true
	}
	if !s.authAllowed() {
		s.tagged(tag, "NO", "[PRIVACYREQUIRED] Log in after STARTTLS")
		return
	}
	if !have {
		s.bw.WriteString("+ \r\n")
		if s.flush() != nil {
			s.state = stateLogout
			return
		}
		line, err := r.line(maxSASLLine)
		if err != nil {
			s.readFailed(nil, err)
			s.state = stateLogout
			return
		}
		if string(line) == "*" {
			s.tagged(tag, "BAD", "Authentication cancelled")
			return
		}
		initial = string(line)
	}
	if initial == "=" {
		initial = ""
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(initial)
	if err != nil {
		s.bad(tag, "The response is not base64")
		return
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 3 || parts[0] != "" && parts[0] != parts[1] {
		s.login(tag, "", "")
		return
	}
	s.login(tag, parts[1], parts[2])
}

// login checks the credentials and opens the mailbox. The password is never logged; nor is a user name that
// failed, which may be a password typed in the wrong field.
func (s *session) login(tag, user, pass string) {
	s.loginTries++
	if !s.authAllowed() {
		s.tagged(tag, "NO", "[PRIVACYREQUIRED] Log in after STARTTLS")
		return
	}
	cfg := s.srv.cfg
	if s.hasIP && s.srv.failures.blocked(s.key, s.srv.now()) {
		s.srv.counts.add(CountLoginsBlocked)
		s.srv.sleep(s.ctx, cfg.AuthFailureDelay)
		s.tagged(tag, "NO", "[UNAVAILABLE] Too many failed logins from your address; try again later")
		return
	}
	if user != "" && len(user) <= maxUsername && s.srv.accountFails.slow(user, s.srv.now()) {
		s.srv.counts.add(CountLoginsSlowed)
		s.srv.sleep(s.ctx, cfg.AccountFailureDelay)
	}
	var acc Account
	err := ErrBadLogin
	if user != "" && pass != "" && len(user) <= maxUsername && len(pass) <= maxPassword {
		ctx, cancel := context.WithTimeout(s.ctx, authTimeout)
		acc, err = s.srv.auth.Authenticate(ctx, user, pass, s.remote.Addr())
		cancel()
	}
	var refused *Refused
	switch {
	case err == nil:
	case errors.Is(err, ErrBadLogin):
		s.srv.counts.add(CountLoginFailed)
		s.srv.log.Info("imap login failed", s.logAttrs("attempt", s.authFails+1, "client_name", s.clientName, "client_version", s.clientVersion)...)
		if s.hasIP {
			s.srv.failures.fail(s.key, s.srv.now())
		}
		if user != "" && len(user) <= maxUsername {
			s.srv.accountFails.fail(user, s.srv.now())
		}
		s.srv.sleep(s.ctx, cfg.AuthFailureDelay)
		s.tagged(tag, "NO", "[AUTHENTICATIONFAILED] Authentication failed")
		s.authFails++
		if s.authFails >= cfg.MaxAuthFailures {
			s.srv.counts.add(CountTooManyAuthFails)
			s.untagged("BYE Too many failed logins")
			s.state = stateLogout
		}
		return
	case errors.As(err, &refused):
		s.srv.counts.add(CountLoginRefused)
		s.srv.log.Info("imap login refused", s.logAttrs("reason", refused.Reason)...)
		s.tagged(tag, "NO", "[AUTHORIZATIONFAILED] This mailbox may not log in now")
		return
	default:
		s.srv.counts.add(CountLoginUnavailable)
		s.srv.log.Warn("imap login could not be checked", s.logAttrs("error", err.Error())...)
		s.tagged(tag, "NO", "[UNAVAILABLE] Logins cannot be checked now; try again later")
		return
	}
	if s.srv.store == nil {
		s.srv.counts.add(CountLoginUnavailable)
		s.tagged(tag, "NO", "[UNAVAILABLE] The mail store is not available; try again later")
		return
	}
	if !s.srv.accounts.take(acc.Mailbox) {
		s.srv.counts.add(CountAccountFull)
		s.srv.log.Info("imap login refused", s.logAttrs("account", acc.Address, "reason", "too_many_sessions")...)
		s.tagged(tag, "NO", "[LIMIT] Too many sessions are open for this mailbox; close one and try again")
		return
	}
	h, err := s.srv.store.Open(acc.Mailbox)
	if err != nil {
		s.srv.accounts.release(acc.Mailbox)
		s.srv.counts.add(CountLoginUnavailable)
		s.srv.log.Error("imap mailbox cannot be opened", s.logAttrs("account", acc.Address, "error", err.Error())...)
		s.tagged(tag, "NO", "[UNAVAILABLE] The mailbox cannot be opened now; try again later")
		return
	}
	s.srv.counts.add(CountLoggedIn)
	s.account, s.handle, s.state, s.accountTaken = acc, h, stateAuth, true
	s.register(pass)
	s.srv.log.Info("imap login", s.logAttrs("account", acc.Address, "tenant", acc.Tenant, "client_name", s.clientName, "client_version", s.clientVersion)...)
	s.tagged(tag, "OK", "[CAPABILITY "+s.capabilities()+"] Logged in")
}

// mailboxArg reads a folder name in modified UTF-7 and returns it in UTF-8.
func mailboxArg(p *parser) (string, error) {
	raw, err := p.astring()
	if err != nil {
		return "", err
	}
	if strings.EqualFold(raw, "INBOX") {
		return "INBOX", nil
	}
	return decodeName(raw)
}

// decodeName reads a folder name or pattern from the wire: modified UTF-7, as RFC 3501 says. Some clients send
// a name with non-ASCII letters as plain UTF-8 instead (as IMAP4rev2 does); such a name, valid UTF-8 with no '&'
// and no control characters, is taken as it is, since it cannot be read as modified UTF-7 at all. Names are
// always sent back in modified UTF-7.
func decodeName(raw string) (string, error) {
	name, err := decodeMUTF7(raw)
	if err == nil {
		return name, nil
	}
	if !utf8.ValidString(raw) || strings.IndexByte(raw, '&') >= 0 || hasControl(raw) {
		return "", err
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] >= 0x80 {
			return raw, nil
		}
	}
	return "", err
}

// hasControl reports a C0 or C1 control character or DEL.
func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return true
		}
	}
	return false
}

func (s *session) list(tag, name string, p *parser) {
	if p.peek() == '(' {
		s.bad(tag, "LIST selection options are not offered")
		return
	}
	refRaw, err := p.astring()
	if err == nil {
		err = p.sp()
	}
	var patRaw string
	if err == nil {
		patRaw, err = p.listMailbox()
	}
	if err == nil {
		err = p.end()
	}
	if err != nil {
		s.bad(tag, name+" takes a reference and a pattern")
		return
	}
	ref, err1 := decodeName(refRaw)
	pat, err2 := decodeName(patRaw)
	if err1 != nil || err2 != nil {
		s.bad(tag, "The name is not valid modified UTF-7")
		return
	}
	if pat == "" {
		if name == "LIST" {
			s.untagged(`LIST (\Noselect) "/" ""`)
		}
		s.tagged(tag, "OK", name+" completed")
		return
	}
	folders := s.handle.Folders()
	for _, f := range folders {
		if name == "LSUB" && !f.Subscribed {
			continue
		}
		if !matchList(ref+pat, f.Name) || s.srv.sharing != nil && isNamespaceName(f.Name) {
			continue
		}
		var attrs []string
		if name == "LIST" {
			if hasChildren(folders, f.Name) {
				attrs = append(attrs, `\HasChildren`)
			} else {
				attrs = append(attrs, `\HasNoChildren`)
			}
			if r := specialUse[f.Role]; r != "" {
				attrs = append(attrs, r)
			}
		}
		s.untagged(name + " (" + strings.Join(attrs, " ") + `) "/" ` + quote(encodeMUTF7(f.Name)))
	}
	s.listShared(name, ref+pat)
	s.tagged(tag, "OK", name+" completed")
}

var specialUse = map[string]string{"sent": `\Sent`, "drafts": `\Drafts`, "trash": `\Trash`, "junk": `\Junk`, "archive": `\Archive`}

func hasChildren(folders []store.FolderInfo, name string) bool {
	for _, f := range folders {
		if strings.HasPrefix(f.Name, name+store.FolderDelimiter) {
			return true
		}
	}
	return false
}

// matchList matches a LIST pattern (RFC 9051, 6.3.9): * matches anything, % anything but the delimiter. INBOX
// at the start matches in any case. It runs in time proportional to the product of the lengths.
func matchList(pattern, name string) bool {
	if len(pattern) >= 5 && strings.EqualFold(pattern[:5], "INBOX") && (len(pattern) == 5 || pattern[5] == '/') {
		pattern = "INBOX" + pattern[5:]
	}
	// prev[j]: pattern[:i] matches name[:j].
	prev := make([]bool, len(name)+1)
	cur := make([]bool, len(name)+1)
	prev[0] = true
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		cur[0] = prev[0] && (c == '*' || c == '%')
		for j := 1; j <= len(name); j++ {
			switch c {
			case '*':
				cur[j] = prev[j] || cur[j-1]
			case '%':
				cur[j] = prev[j] || cur[j-1] && name[j-1] != '/'
			default:
				cur[j] = prev[j-1] && name[j-1] == c
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(name)]
}

func (s *session) status(tag string, p *parser) {
	name, err := mailboxArg(p)
	if err == nil {
		err = p.sp()
	}
	var items []string
	if err == nil {
		items, err = p.atomList(maxStatusArg)
	}
	if err == nil {
		err = p.end()
	}
	if err != nil || len(items) == 0 {
		s.bad(tag, "STATUS takes a folder and a list of items")
		return
	}
	pl, f, _, o := s.resolve(name, acl.Read)
	if !s.answerResolve(tag, o) {
		return
	}
	st, err := pl.h.Status(f.ID)
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	out := make([]string, 0, 2*len(items))
	for _, it := range items {
		var v string
		switch strings.ToUpper(it) {
		case "MESSAGES":
			v = strconv.Itoa(st.Messages)
		case "RECENT":
			v = "0"
		case "UIDNEXT":
			v = strconv.FormatUint(uint64(st.UIDNext), 10)
		case "UIDVALIDITY":
			v = strconv.FormatUint(uint64(st.UIDValidity), 10)
		case "UNSEEN":
			v = strconv.Itoa(st.Unseen)
		case "SIZE":
			v = strconv.FormatInt(st.Size, 10)
		case "DELETED":
			v = strconv.Itoa(st.Deleted)
		default:
			s.bad(tag, "Unknown STATUS item")
			return
		}
		out = append(out, strings.ToUpper(it), v)
	}
	s.untagged("STATUS " + quote(encodeMUTF7(pl.prefix+f.Name)) + " (" + strings.Join(out, " ") + ")")
	s.tagged(tag, "OK", "STATUS completed")
}

func (s *session) selectFolder(tag, name string, p *parser) {
	folder, err := mailboxArg(p)
	if err == nil {
		err = p.end()
	}
	if err != nil {
		s.bad(tag, name+" takes a folder name")
		return
	}
	// A SELECT, even a failed one, leaves the folder selected before.
	s.sel, s.state = nil, stateAuth
	pl, f, r, o := s.resolve(folder, acl.Read)
	if !s.answerResolve(tag, o) {
		return
	}
	msgs, err := pl.h.Messages(f.ID)
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	st, err := pl.h.Status(f.ID)
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	sel := &selection{h: pl.h, owner: pl.owner, own: pl.own, id: f.ID, name: pl.prefix + f.Name, readOnly: name == "EXAMINE" || !readWrite(r),
		uids: make([]uint32, len(msgs)), modseq: make(map[uint32]uint64, len(msgs))}
	firstUnseen := 0
	for i, m := range msgs {
		sel.uids[i] = m.UID
		sel.modseq[m.UID] = m.ModSeq
		if firstUnseen == 0 && m.Flags&store.FlagSeen == 0 {
			firstUnseen = i + 1
		}
	}
	s.sel = sel // flagsUpdate reads the selection's rights
	s.flagsUpdate(st.Keywords)
	s.sel = nil
	s.untagged(strconv.Itoa(len(msgs)) + " EXISTS")
	s.untagged("0 RECENT")
	if firstUnseen > 0 {
		s.untagged("OK [UNSEEN " + strconv.Itoa(firstUnseen) + "] First unseen")
	}
	s.untagged("OK [UIDVALIDITY " + strconv.FormatUint(uint64(st.UIDValidity), 10) + "] UIDs valid")
	s.untagged("OK [UIDNEXT " + strconv.FormatUint(uint64(st.UIDNext), 10) + "] Predicted next UID")
	s.sel, s.state = sel, stateSelected
	if sel.readOnly {
		s.tagged(tag, "OK", "[READ-ONLY] "+name+" completed")
	} else {
		s.tagged(tag, "OK", "[READ-WRITE] SELECT completed")
	}
}

// refresh tells the client what changed in the selected folder since it last heard: expunged messages, highest
// sequence number first so each number is right when it arrives, then the new count.
func (s *session) refresh() {
	if s.state != stateSelected || !s.selRights().Has(acl.Read) {
		return // a folder of another mailbox whose read right was taken away tells nothing more
	}
	msgs, err := s.sel.h.Messages(s.sel.id)
	if err != nil {
		return // the folder became unreadable; the next command that needs it says so
	}
	live := make(map[uint32]bool, len(msgs))
	for _, m := range msgs {
		live[m.UID] = true
	}
	for i := len(s.sel.uids) - 1; i >= 0; i-- {
		if u := s.sel.uids[i]; !live[u] {
			s.untagged(strconv.Itoa(i+1) + " EXPUNGE")
			s.sel.uids = append(s.sel.uids[:i], s.sel.uids[i+1:]...)
			delete(s.sel.modseq, u)
		}
	}
	// Flags another session changed: each message the client knows whose modseq moved.
	seq := make(map[uint32]int, len(s.sel.uids))
	for i, u := range s.sel.uids {
		seq[u] = i + 1
	}
	for _, m := range msgs {
		if known, ok := s.sel.modseq[m.UID]; ok && m.ModSeq > known {
			s.untagged(strconv.Itoa(seq[m.UID]) + " FETCH (FLAGS " + flagList(m.Flags, m.Keywords) + ")")
			s.sel.modseq[m.UID] = m.ModSeq
		}
	}
	var last uint32
	if n := len(s.sel.uids); n > 0 {
		last = s.sel.uids[n-1]
	}
	added := false
	for _, m := range msgs {
		if m.UID > last {
			s.sel.uids = append(s.sel.uids, m.UID)
			s.sel.modseq[m.UID] = m.ModSeq
			added = true
		}
	}
	if added {
		s.untagged(strconv.Itoa(len(s.sel.uids)) + " EXISTS")
	}
}

// expungeDeleted removes the messages flagged \Deleted, without telling the client (CLOSE).
func (s *session) expungeDeleted() {
	msgs, err := s.sel.h.Messages(s.sel.id)
	if err != nil {
		return
	}
	var uids []uint32
	for _, m := range msgs {
		if m.Flags&store.FlagDeleted != 0 {
			uids = append(uids, m.UID)
		}
	}
	if len(uids) > 0 {
		if _, err := s.sel.h.Expunge(s.sel.id, uids); err != nil {
			s.srv.log.Error("imap close could not expunge", s.logAttrs("error", err.Error())...)
		}
	}
}

func (s *session) folderCommand(tag, name string, p *parser) {
	folder, err := mailboxArg(p)
	if err == nil {
		err = p.end()
	}
	if err != nil {
		s.bad(tag, name+" takes a folder name")
		return
	}
	if name == "CREATE" {
		folder = strings.TrimSuffix(folder, store.FolderDelimiter)
		pl, ok := s.locate(folder)
		if !ok {
			s.tagged(tag, "NO", "[CANNOT] That name is not a folder you may make")
			return
		}
		if !pl.own {
			s.createShared(tag, pl)
			return
		}
		if _, err := s.handle.CreateFolder(folder); err != nil {
			s.storeFailed(tag, err)
			return
		}
		s.tagged(tag, "OK", "CREATE completed")
		return
	}
	need := acl.Lookup
	if name == "DELETE" {
		need = acl.DeleteBox
	}
	pl, f, _, o := s.resolve(folder, need)
	if !s.answerResolve(tag, o) {
		return
	}
	switch {
	case name == "DELETE":
		if s.sel != nil && s.sel.id == f.ID {
			s.tagged(tag, "NO", "[INUSE] Close the folder before deleting it")
			return
		}
		err = pl.h.DeleteFolder(f.ID)
	case !pl.own:
		// The subscriptions are the owner's; another mailbox's folders are always listed by LSUB.
	case name == "SUBSCRIBE":
		err = s.handle.Subscribe(f.ID, true)
	case name == "UNSUBSCRIBE":
		err = s.handle.Subscribe(f.ID, false)
	}
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	s.tagged(tag, "OK", name+" completed")
}

func (s *session) rename(tag string, p *parser) {
	from, err := mailboxArg(p)
	if err == nil {
		err = p.sp()
	}
	var to string
	if err == nil {
		to, err = mailboxArg(p)
	}
	if err == nil {
		err = p.end()
	}
	if err != nil {
		s.bad(tag, "RENAME takes two folder names")
		return
	}
	pl, f, _, o := s.resolve(from, acl.DeleteBox)
	if !s.answerResolve(tag, o) {
		return
	}
	to = strings.TrimSuffix(to, store.FolderDelimiter)
	dest, ok := s.locate(to)
	mayMake := func() bool { _, ok := s.mayMakeBelow(dest, dest.rest); return ok }
	switch {
	case !ok || dest.root || dest.owner != pl.owner:
		s.tagged(tag, "NO", "[CANNOT] A folder is renamed within its own mailbox only")
		return
	case !pl.own && !mayMake():
		s.tagged(tag, "NO", "[NOPERM] The folder does not allow this")
		return
	}
	if err := pl.h.RenameFolder(f.ID, dest.rest); err != nil {
		s.storeFailed(tag, err)
		return
	}
	if s.sel != nil && s.sel.id == f.ID {
		if nf, ok := pl.h.FolderByName(dest.rest); ok {
			s.sel.name = pl.prefix + nf.Name
		}
	}
	s.tagged(tag, "OK", "RENAME completed")
}

// storeFailed answers a store error with the response code that fits it.
func (s *session) storeFailed(tag string, err error) {
	switch {
	case errors.Is(err, store.ErrNoFolder):
		s.tagged(tag, "NO", "[NONEXISTENT] No such folder")
	case errors.Is(err, store.ErrFolderExists):
		s.tagged(tag, "NO", "[ALREADYEXISTS] The folder exists")
	case errors.Is(err, store.ErrFolderName):
		s.tagged(tag, "NO", "[CANNOT] Not a valid folder name")
	case errors.Is(err, store.ErrNotAllowed):
		s.tagged(tag, "NO", "[CANNOT] INBOX cannot be renamed or deleted, nor a folder with folders below it")
	case errors.Is(err, errNoPerm):
		s.tagged(tag, "NO", "[NOPERM] The folder does not allow this")
	default:
		s.srv.log.Error("imap store error", s.logAttrs("account", s.account.Address, "error", err.Error())...)
		s.tagged(tag, "NO", "[SERVERBUG] The folder cannot be read now")
	}
}
