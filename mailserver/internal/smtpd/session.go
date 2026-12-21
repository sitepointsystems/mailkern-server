package smtpd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsbl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/rdns"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

const (
	readBufferSize    = 4096
	writeBufferSize   = 4096
	maxDiscardedLine  = 64 << 10 // a "line" longer than this ends the session
	handshakeTimeout  = 30 * time.Second
	lookupTimeout     = 10 * time.Second
	writeTimeout      = time.Minute
	finalWriteTimeout = 2 * time.Second
)

var (
	errLineTooLong    = errors.New("line too long")
	errLineFlood      = errors.New("line far too long")
	errBareLineEnding = errors.New("bare CR or LF")
	crlf              = []byte("\r\n")
	replyLineTooLong  = Reply{500, "5.5.2", "Line too long"}
	replyBadSequence  = Reply{503, "5.5.1", "Send MAIL first"}
	replyNotSupported = " is not supported"
	notSupportedVerbs = map[string]bool{"EXPN": true, "ETRN": true, "TURN": true, "ATRN": true, "BDAT": true, "AUTH": true, "SEND": true, "SOML": true, "SAML": true}
	httpVerbs         = map[string]bool{"GET": true, "POST": true, "HEAD": true, "PUT": true, "CONNECT": true, "OPTIONS": true}
)

type session struct {
	ctx     context.Context
	srv     *Server
	cfg     *Config
	raw     net.Conn // the TCP connection; deadlines set on it reach a TLS connection above it too
	conn    net.Conn // raw, or the TLS connection after STARTTLS
	r       *bufio.Reader
	w       *bufio.Writer
	trace   string
	remote  netip.AddrPort
	log     *slog.Logger
	start   time.Time
	end     time.Time
	release func()

	tls      bool
	helo     string
	esmtp    bool
	env      *Envelope
	commands int
	errors   int
	messages int
	rcpts    int
	closing  bool
	reason   string

	// Submission: the source key for the failed-login count, and who logged in.
	key       netip.Prefix
	hasIP     bool
	account   Account
	authFails int

	// The mail trace (M1.12): the connection's events, and the RCPT being answered, whose reply is recorded.
	ct          *trace.Trace
	rcptTrace   *trace.Trace
	rcptAddress string
	rcptWhy     string // why the RCPT was refused when the reply alone does not say it (#1550: tenant_storage_full)

	// The connect-time checks (#1554, conncheck.go): the reverse DNS and blocklist answers coming, and when they
	// were started.
	rdnsCheck  *rdns.Pending
	dnsblCheck *dnsbl.Pending
	checksAt   time.Time
}

func newSession(ctx context.Context, srv *Server, conn net.Conn, id string, remote netip.AddrPort) *session {
	now := time.Now()
	var ct *trace.Trace
	if srv.tracer != nil {
		ct = trace.Start(srv.tracer, id)
	}
	return &session{
		ct:     ct,
		ctx:    ctx,
		srv:    srv,
		cfg:    &srv.cfg,
		raw:    conn,
		conn:   conn,
		r:      bufio.NewReaderSize(conn, readBufferSize),
		w:      bufio.NewWriterSize(conn, writeBufferSize),
		trace:  id,
		remote: remote,
		log:    srv.log.With("trace_id", id),
		start:  now,
		end:    now.Add(srv.cfg.SessionTimeout),
	}
}

// serve runs the session to its end. A panic ends only this session.
func (s *session) serve() {
	defer s.release()
	defer func() {
		if p := recover(); p != nil {
			s.srv.counts.add(CountPanics)
			// The panic value can hold message data, so only its type is logged.
			s.log.Error("smtp session panicked", "panic_type", fmt.Sprintf("%T", p))
		}
	}()
	s.log.Info("smtp connected", "remote_ip", addrString(s.remote), "remote_port", s.remote.Port(), "local_addr", s.raw.LocalAddr().String())
	s.traceConnected()
	s.startChecks()
	if s.cfg.ImplicitTLS && !s.handshake() {
		s.log.Info("smtp closed", "reason", s.reason)
		return
	}
	// A submission line may be an AUTH with its response, up to maxAuthLine; handle holds other commands to
	// MaxCommandLine.
	limit := MaxCommandLine
	if s.cfg.Submission {
		limit = maxAuthLine
	}
	if s.greet() {
		for !s.closing {
			if s.ctx.Err() != nil {
				s.srv.counts.add(CountShutdown)
				s.closeWith(Reply{421, "4.3.2", s.cfg.Hostname + " Server shutting down; try again later"}, "shutdown")
				break
			}
			line, err := s.readLine(limit, s.cfg.IdleTimeout)
			switch {
			case errors.Is(err, errLineTooLong):
				s.commands++
				s.reply(replyLineTooLong, CountLineTooLong)
				continue
			case err != nil:
				s.ioFailed(err)
				continue
			}
			s.handle(line)
		}
	}
	_ = s.flush()
	s.log.Info("smtp closed", "reason", s.reason, "commands", s.commands, "errors", s.errors, "messages", s.messages,
		"tls", s.tls, "duration_ms", time.Since(s.start).Milliseconds())
}

// greet waits GreetingDelay, drops a client that talks in that time, then sends 220.
func (s *session) greet() bool {
	if d := s.cfg.GreetingDelay; d > 0 {
		_ = s.raw.SetReadDeadline(time.Now().Add(d))
		_, err := s.r.Peek(1)
		switch {
		case err == nil:
			s.srv.counts.add(CountEarlyTalker)
			s.closeWith(Reply{554, "5.7.0", s.cfg.Hostname + " Talked before the greeting; closing"}, "early talker")
			return false
		case s.ctx.Err() != nil:
			s.srv.counts.add(CountShutdown)
			s.closeWith(Reply{421, "4.3.2", s.cfg.Hostname + " Server shutting down; try again later"}, "shutdown")
			return false
		case !isTimeout(err):
			s.reason = "closed by the client"
			return false
		}
	}
	s.write(Reply{220, "", s.cfg.Hostname + " ESMTP"})
	if err := s.flush(); err != nil {
		s.reason = "write failed"
		return false
	}
	return true
}

// readLine reads one line and returns it without its CRLF; the slice is valid until the next read. A line
// longer than limit (with its CRLF) is read to its end and refused with errLineTooLong; one longer than
// maxDiscardedLine ends with errLineFlood. A line that does not end in CRLF, or has a CR elsewhere, is
// errBareLineEnding: SMTP smuggling relies on servers that take a bare LF as a line end.
func (s *session) readLine(limit int, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	if s.end.Before(deadline) {
		deadline = s.end
	}
	if err := s.raw.SetReadDeadline(deadline); err != nil {
		return nil, err
	}
	n, tooLong := 0, false
	for {
		chunk, err := s.r.ReadSlice('\n')
		n += len(chunk)
		if errors.Is(err, bufio.ErrBufferFull) {
			tooLong = true
			if n > maxDiscardedLine {
				return nil, errLineFlood
			}
			if bytes.IndexByte(chunk, '\r') >= 0 && chunk[len(chunk)-1] != '\r' {
				return nil, errBareLineEnding
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(chunk) < 2 || chunk[len(chunk)-2] != '\r' {
			return nil, errBareLineEnding
		}
		line := chunk[:len(chunk)-2]
		if bytes.IndexByte(line, '\r') >= 0 {
			return nil, errBareLineEnding
		}
		if tooLong || n > limit {
			return nil, errLineTooLong
		}
		return line, nil
	}
}

// ioFailed ends the session after a read that did not give a line.
func (s *session) ioFailed(err error) {
	switch {
	case errors.Is(err, errBareLineEnding):
		s.srv.counts.add(CountBareLineEnding)
		s.closeWith(Reply{521, "5.5.2", s.cfg.Hostname + " Bare CR or LF received; closing"}, "bare CR or LF")
	case errors.Is(err, errLineFlood):
		s.srv.counts.add(CountLineTooLong)
		s.closeWith(Reply{421, "4.7.0", s.cfg.Hostname + " Line far too long; closing"}, "line flood")
	case isTimeout(err) && s.ctx.Err() != nil:
		s.srv.counts.add(CountShutdown)
		s.closeWith(Reply{421, "4.3.2", s.cfg.Hostname + " Server shutting down; try again later"}, "shutdown")
	case isTimeout(err) && !time.Now().Before(s.end):
		s.srv.counts.add(CountSessionTimeout)
		s.closeWith(Reply{421, "4.4.2", s.cfg.Hostname + " Session time limit reached; closing"}, "session timeout")
	case isTimeout(err):
		s.srv.counts.add(CountIdleTimeout)
		s.closeWith(Reply{421, "4.4.2", s.cfg.Hostname + " Idle timeout; closing"}, "idle timeout")
	default:
		s.closing, s.reason = true, "closed by the client"
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// handle runs one command line.
func (s *session) handle(line []byte) {
	s.commands++
	if s.commands > s.cfg.MaxCommands {
		s.srv.counts.add(CountTooManyCommands)
		s.closeWith(Reply{421, "4.7.0", s.cfg.Hostname + " Too many commands; closing"}, "too many commands")
		return
	}
	if s.cfg.Submission && len(line) >= 4 && strings.EqualFold(string(line[:4]), "AUTH") && (len(line) == 4 || line[4] == ' ') {
		for _, c := range line {
			if c < 0x20 || c > 0x7e {
				s.reply(Reply{500, "5.5.2", "Syntax error: only printable ASCII is accepted in commands"}, CountSyntax)
				return
			}
		}
		s.auth(line)
		return
	}
	cmd, err := ParseCommand(string(line))
	switch {
	case errors.Is(err, ErrLineTooLong):
		s.reply(replyLineTooLong, CountLineTooLong)
		return
	case errors.Is(err, ErrBadCharacter):
		s.reply(Reply{500, "5.5.2", "Syntax error: only printable ASCII is accepted in commands"}, CountSyntax)
		return
	case err != nil:
		s.reply(Reply{500, "5.5.2", "Syntax error, command not recognised"}, CountSyntax)
		return
	}
	switch cmd.Verb {
	case "EHLO", "HELO":
		s.hello(cmd)
	case "MAIL":
		s.mail(cmd.Arg)
	case "RCPT":
		s.rcpt(cmd.Arg)
	case "DATA":
		s.data(cmd.Arg)
	case "RSET":
		if cmd.Arg != "" {
			s.reply(Reply{501, "5.5.4", "Syntax: RSET"}, CountSyntax)
			return
		}
		s.env = nil
		s.reply(Reply{250, "2.0.0", "Ok"}, "")
	case "NOOP":
		s.reply(Reply{250, "2.0.0", "Ok"}, "")
	case "QUIT":
		s.closeWith(Reply{221, "2.0.0", s.cfg.Hostname + " Bye"}, "quit")
	case "VRFY":
		if cmd.Arg == "" {
			s.reply(Reply{501, "5.5.4", "Syntax: VRFY address"}, CountSyntax)
			return
		}
		s.reply(Reply{252, "2.0.0", "Cannot verify the address; send the message and delivery will be tried"}, "")
	case "HELP":
		s.reply(Reply{214, "2.0.0", "Commands: " + strings.Join(s.verbs(), " ")}, "")
	case "STARTTLS":
		s.startTLS(cmd.Arg)
	default:
		switch {
		case notSupportedVerbs[cmd.Verb]:
			s.reply(Reply{502, "5.5.1", cmd.Verb + replyNotSupported}, CountNotSupported)
		case httpVerbs[cmd.Verb]:
			s.srv.counts.add(CountHTTPCommand)
			s.closeWith(Reply{421, "4.7.0", s.cfg.Hostname + " This is an SMTP server; closing"}, "http command")
		default:
			s.reply(Reply{500, "5.5.2", "Command not recognised"}, CountSyntax)
		}
	}
}

func (s *session) verbs() []string {
	v := []string{"EHLO", "HELO", "MAIL", "RCPT", "DATA", "RSET", "NOOP", "QUIT", "VRFY", "HELP"}
	if s.tlsOffered() {
		v = append(v, "STARTTLS")
	}
	return v
}

func (s *session) tlsOffered() bool { return s.tlsAvailable() && !s.tls }

// tlsAvailable: a TLS config, and its certificate there when the config says how to tell.
func (s *session) tlsAvailable() bool {
	return s.srv.cfg.TLS != nil && (s.srv.cfg.TLSReady == nil || s.srv.cfg.TLSReady())
}

func (s *session) hello(cmd Command) {
	if cmd.Arg == "" || len(cmd.Arg) > maxDomain || strings.Contains(cmd.Arg, " ") {
		s.reply(Reply{501, "5.5.4", "Syntax: " + cmd.Verb + " hostname"}, CountSyntax)
		return
	}
	s.helo, s.esmtp, s.env = cmd.Arg, cmd.Verb == "EHLO", nil
	s.log.Info("smtp helo", "esmtp", s.esmtp, "name", cmd.Arg)
	s.ct.Add(trace.Helo, "", "", s.heloData(cmd.Arg))
	if !s.esmtp {
		s.reply(Reply{250, "", s.cfg.Hostname}, "")
		return
	}
	lines := []string{
		s.cfg.Hostname,
		"PIPELINING",
		"SIZE " + strconv.FormatInt(s.cfg.MaxMessageSize, 10),
		"8BITMIME",
		"ENHANCEDSTATUSCODES",
	}
	if s.tlsOffered() {
		lines = append(lines, "STARTTLS")
	}
	if s.cfg.Submission && s.authAllowed() && !s.account.loggedIn() {
		lines = append(lines, "AUTH PLAIN LOGIN")
	}
	for i, l := range lines {
		sep := "-"
		if i == len(lines)-1 {
			sep = " "
		}
		_, _ = s.w.WriteString("250" + sep + l + "\r\n")
	}
	s.flushIfIdle()
}

func (s *session) mail(arg string) {
	switch {
	case s.helo == "":
		s.reply(Reply{503, "5.5.1", "Send EHLO or HELO first"}, CountBadSequence)
		return
	case s.env != nil:
		s.reply(Reply{503, "5.5.1", "Sender already given"}, CountBadSequence)
		return
	case s.messages >= s.cfg.MaxMessages:
		s.srv.counts.add(CountTooManyMessages)
		s.closeWith(Reply{421, "4.7.0", s.cfg.Hostname + " Too many messages in this session; closing"}, "too many messages")
		return
	case s.cfg.Submission && !s.account.loggedIn():
		s.reply(Reply{530, "5.7.0", "Authentication required"}, CountAuthRequired)
		return
	}
	inner, rest, err := ParsePathArg(arg, "FROM:")
	if err == nil {
		var p Path
		p, err = ParsePath(inner, true)
		if err == nil {
			s.mailParams(p, rest)
			return
		}
	}
	switch {
	case errors.Is(err, ErrQuotedLocalPart):
		s.reply(Reply{553, "5.1.7", "Quoted local parts are not accepted"}, CountSyntax)
	case errors.Is(err, ErrNonASCIIAddress):
		s.reply(Reply{553, "5.6.7", "Addresses that are not ASCII are not accepted"}, CountSyntax)
	case errors.Is(err, ErrAddressTooLong):
		s.reply(Reply{501, "5.1.7", "Sender address too long"}, CountSyntax)
	case errors.Is(err, ErrSyntax) && inner != "":
		s.reply(Reply{501, "5.1.7", "Bad sender address syntax"}, CountSyntax)
	default:
		s.reply(Reply{501, "5.5.4", "Syntax: MAIL FROM:<address>"}, CountSyntax)
	}
}

// mailParams checks MAIL's parameters and starts the transaction. A source route in the reverse-path is
// ignored, as RFC 5321, section 4.1.1.3, allows; Path.SourceRoute keeps the fact.
func (s *session) mailParams(from Path, rest string) {
	params, err := ParseParams(rest)
	if err != nil || !s.esmtp && len(params) > 0 {
		s.reply(Reply{555, "5.5.4", "MAIL parameters not recognised"}, CountSyntax)
		return
	}
	body, size := "7BIT", int64(0)
	for _, key := range []string{"SIZE", "BODY"} {
		v, ok := params[key]
		if !ok {
			continue
		}
		delete(params, key)
		switch key {
		case "SIZE":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 || len(v) > 20 {
				s.reply(Reply{501, "5.5.4", "Syntax: SIZE=number"}, CountSyntax)
				return
			}
			if n > s.cfg.MaxMessageSize {
				s.reply(Reply{552, "5.3.4", "Message too large; at most " + strconv.FormatInt(s.cfg.MaxMessageSize, 10) + " bytes"}, CountMessageTooLarge)
				return
			}
			size = n
		case "BODY":
			switch strings.ToUpper(v) {
			case "7BIT", "8BITMIME":
				body = strings.ToUpper(v)
			default:
				s.reply(Reply{555, "5.5.4", "BODY must be 7BIT or 8BITMIME"}, CountSyntax)
				return
			}
		}
	}
	for key := range params {
		s.reply(Reply{555, "5.5.4", "MAIL parameter " + key + replyNotSupported}, CountNotSupported)
		return
	}
	sentAs := ""
	if s.cfg.Submission && !s.account.mayUse(from) {
		// The envelope sender must be the mailbox's own address or one of its aliases, or for an API key an address on
		// a domain it may use (docs/MAILSERVER.md section 5), or a mailbox's it may send as (M8.2d, sendas.go).
		if sentAs = s.srv.sentAs(s.account, from); sentAs == "" {
			s.reply(replySenderNotOwned, CountSenderNotOwned)
			return
		}
	}
	auth := s.account.Address
	if s.cfg.Submission && s.account.APIKey != "" {
		auth = strings.ToLower(from.Address()) // a key has no address: the spool records the sender it used
	}
	s.messages++
	s.env = &Envelope{
		TraceID:        traceid.Message(s.trace, s.messages),
		SessionTraceID: s.trace,
		Remote:         s.remote,
		Helo:           s.helo,
		ESMTP:          s.esmtp,
		TLS:            s.tls,
		From:           from,
		Body:           body,
		DeclaredSize:   size,
		Auth:           auth,
		SentAs:         sentAs,
	}
	if s.srv.tracer != nil {
		s.env.events = trace.Start(s.srv.tracer, s.env.TraceID)
	}
	sender := ""
	if !from.Null {
		sender = from.Address()
	}
	s.env.events.Add(trace.MailFrom, "", sender, map[string]any{"null": from.Null, "body": body, "declared_size": size})
	s.checkSPF(from)
	s.log.Info("smtp mail", "message_trace_id", s.env.TraceID, "null_sender", from.Null, "body", body, "declared_size", size)
	s.reply(Reply{250, "2.1.0", "Ok"}, "")
}

func (s *session) rcpt(arg string) {
	if s.env == nil {
		s.reply(replyBadSequence, CountBadSequence)
		return
	}
	s.rcpts++
	s.rcptTrace, s.rcptAddress = s.env.events, "" // the reply to this command is recorded (reply)
	if s.rcpts > s.cfg.MaxRecipientsPerSession {
		s.reply(Reply{452, "4.5.3", "Too many recipients in this session"}, CountTooManyRecipients)
		return
	}
	inner, rest, err := ParsePathArg(arg, "TO:")
	var p Path
	if err == nil {
		p, err = ParsePath(inner, false)
	}
	switch {
	case errors.Is(err, ErrQuotedLocalPart):
		s.refuseRelay("quoted local parts are not accepted")
		return
	case errors.Is(err, ErrNonASCIIAddress):
		s.reply(Reply{553, "5.6.7", "Addresses that are not ASCII are not accepted"}, CountSyntax)
		return
	case errors.Is(err, ErrAddressTooLong):
		s.reply(Reply{501, "5.1.3", "Recipient address too long"}, CountSyntax)
		return
	case err != nil && inner != "" || errors.Is(err, ErrNullPathRefused):
		s.reply(Reply{501, "5.1.3", "Bad recipient address syntax"}, CountSyntax)
		return
	case err != nil:
		s.reply(Reply{501, "5.5.4", "Syntax: RCPT TO:<address>"}, CountSyntax)
		return
	}
	if s.rcptTrace != nil {
		s.rcptAddress = p.Address()
	}
	if params, perr := ParseParams(rest); perr != nil || len(params) > 0 {
		s.reply(Reply{555, "5.5.4", "RCPT parameters are not supported"}, CountNotSupported)
		return
	}
	switch {
	case p.SourceRoute:
		s.refuseRelay("source routes are not accepted")
		return
	case p.Percent:
		s.refuseRelay("% routes are not accepted")
		return
	case p.Bang:
		s.refuseRelay("! paths are not accepted")
		return
	case p.Literal:
		s.refuseRelay("address literals are not accepted")
		return
	}
	if len(s.env.Recipients)+len(s.env.Outbound) >= s.cfg.MaxRecipientsPerMessage {
		s.reply(Reply{452, "4.5.3", "Too many recipients for this message"}, CountTooManyRecipients)
		return
	}
	if s.refuseNoRDNS(p) {
		s.reply(replyNoRDNS, CountRDNSRefused)
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, lookupTimeout)
	verdict := s.srv.recipients.Lookup(ctx, p)
	cancel()
	s.log.Info("smtp rcpt", "message_trace_id", s.env.TraceID, "verdict", int(verdict))
	switch verdict {
	case RecipientAccept:
		if r, refused := s.refuseListed(p); refused {
			s.reply(r, CountDNSBLRefused)
			return
		}
		for _, have := range s.env.Recipients {
			if have.Address() == p.Address() {
				s.reply(Reply{250, "2.1.5", "Ok"}, "")
				return
			}
		}
		s.env.Recipients = append(s.env.Recipients, p)
		s.reply(Reply{250, "2.1.5", "Ok"}, "")
	case RecipientUnknown:
		s.reply(Reply{550, "5.1.1", "No such recipient here"}, CountUnknownRecipient)
	case RecipientNotLocal:
		if s.cfg.Submission {
			s.outboundRcpt(p)
			return
		}
		s.refuseRelay("not a local domain")
	case RecipientUnreachable:
		if s.cfg.Submission && spoolsFor(s.srv.outbound, s.account) {
			// #1553: the control plane is down and the domain was not ours lately: outside mail, for the spool
			s.log.Info("smtp rcpt counted as outside while the directory does not answer", "message_trace_id", s.env.TraceID)
			s.outboundRcpt(p)
			return
		}
		s.reply(Reply{451, "4.3.0", "Recipient cannot be checked now; try again later"}, CountRecipientTempFail)
	case RecipientOverQuota:
		s.reply(Reply{452, "4.2.2", "Mailbox full; try again later"}, CountRecipientOverQuota)
	case RecipientStorageFull:
		s.rcptWhy = "tenant_storage_full"
		s.reply(Reply{452, "4.2.2", "The organisation's mail storage is full; try again later"}, CountTenantStorageFull)
	default:
		s.reply(Reply{451, "4.3.0", "Recipient cannot be checked now; try again later"}, CountRecipientTempFail)
	}
}

// outboundRcpt takes a submitted recipient on another domain: kept for the outbound path when the server has one
// (M2.3), refused otherwise.
func (s *session) outboundRcpt(p Path) {
	if s.srv.outbound == nil {
		s.reply(Reply{550, "5.7.1", "Sending to other domains is not available here; only addresses on this server"}, CountOutboundRefused)
		return
	}
	for _, have := range s.env.Outbound {
		if have.Address() == p.Address() {
			s.reply(Reply{250, "2.1.5", "Ok"}, "")
			return
		}
	}
	if len(s.env.Outbound) >= MaxOutboundRecipients {
		s.reply(Reply{452, "4.5.3", "Too many recipients on other domains for this message"}, CountTooManyRecipients)
		return
	}
	s.env.Outbound = append(s.env.Outbound, p)
	s.reply(Reply{250, "2.1.5", "Ok"}, "")
}

func (s *session) refuseRelay(why string) {
	s.reply(Reply{550, "5.7.1", "Relaying denied: " + why}, CountRelayDenied)
}

// The ways reading a message can end.
type dataOutcome int

const (
	dataComplete dataOutcome = iota
	dataTooLarge
	dataLineTooLong
	dataWriteFailed
)

func (s *session) data(arg string) {
	switch {
	case arg != "":
		s.reply(Reply{501, "5.5.4", "Syntax: DATA"}, CountSyntax)
		return
	case s.env == nil:
		s.reply(replyBadSequence, CountBadSequence)
		return
	case len(s.env.Recipients) == 0 && len(s.env.Outbound) == 0:
		s.reply(Reply{554, "5.5.1", "No valid recipients"}, CountBadSequence)
		return
	}
	env := s.env
	s.env = nil // the transaction ends with DATA, whatever the outcome
	env.ReceivedAt = time.Now().UTC()
	if len(env.Outbound) > 0 && env.DeclaredSize > MaxOutboundBytes {
		traceResult(env.events, outboundTooLarge)
		s.reply(withTrace(outboundTooLarge, env.TraceID), CountOutboundLarge)
		return
	}
	var d Delivery
	if len(env.Recipients) > 0 {
		var err error
		if d, err = s.srv.deliverer.Open(s.ctx, env); err != nil {
			traceResult(env.events, deliveryReply(err))
			s.reply(withTrace(deliveryReply(err), env.TraceID), CountDeliveryRefused)
			return
		}
	}
	if len(env.Outbound) > 0 {
		d = &outboundDelivery{local: d, relay: s.srv.outbound, log: s.log, events: env.events, queued: &env.queued,
			msg: OutboundMessage{TraceID: env.TraceID, Account: s.account.Address, APIKey: s.account.APIKey, From: strings.ToLower(env.From.Address()), SentAs: env.SentAs, To: addresses(env.Outbound),
				Tenant: s.account.Tenant, SendLimitHour: s.account.SendLimitHour, StoreTenant: s.account.StoreTenant, StoreMailbox: s.account.StoreMailbox}}
	}
	if s.cfg.Submission {
		// the virus scan of sent mail (V4): directly around the hand-over, so nothing goes out or is stored unscanned
		d = s.srv.newScanGate(s.ctx, d, s.account, env.TraceID, env.events, s.log)
	}
	var check *senderCheck
	if s.cfg.Submission && s.account.APIKey == "" {
		// a mailbox's From and Sender (M8.2d), checked once the message is whole; outside the outbound path, so a
		// refused message is never handed over
		check = newSenderCheck(d, s.account, env.SentAs, s.srv.delegation, s.cfg.MaxMessageSize)
		d = check
	}
	if !s.cfg.Submission && s.srv.spam != nil && d != nil {
		d = &verdictGate{d: d, s: s, env: env} // innermost: it reads what the spool holds
	}
	if s.cfg.Submission {
		d = newHeaderFixer(d, env.ReceivedAt, env.TraceID, s.cfg.Hostname)
	} else if d != nil && (env.SPF != nil || s.srv.dkim != nil || s.srv.spam != nil) {
		// our verdict is written at delivery: a field under our name from the sender goes (RFC 8601, section 5)
		d = newResultsFilter(d, s.cfg.Hostname)
	}
	if !s.cfg.Submission && s.srv.dkim != nil && d != nil {
		d = s.newDKIMTee(d, env) // outermost: the signatures are checked on the message as it was sent
	}
	s.write(Reply{354, "", "End data with <CR><LF>.<CR><LF>"})
	if err := s.flush(); err != nil {
		d.Abort()
		s.closing, s.reason = true, "write failed"
		return
	}
	size, outcome, err := s.readData(d)
	if err != nil {
		d.Abort()
		env.events.Add(trace.Rejected, "", "", map[string]any{"code": 0, "status": "", "reason": "the session ended during DATA"})
		s.ioFailed(err)
		return
	}
	senderRefused := check != nil && outcome == dataComplete && !check.decide()
	if s.cfg.Submission {
		data := map[string]any{"size": size, "recipients": len(env.Recipients), "outbound_recipients": len(env.Outbound)}
		if s.account.APIKey != "" {
			data["api_key"] = s.account.APIKey
		}
		if check != nil && check.decision.Delegated() {
			data["send_mode"] = string(check.decision.Mode) // the address is mail_from's
		}
		env.events.Add(trace.Submitted, s.account.Tenant, s.account.Address, data)
	} else {
		env.events.Add(trace.DataReceived, "", "", map[string]any{"size": size})
	}
	var r Reply
	count := ""
	switch {
	case senderRefused:
		d.Abort()
		r, count = replySenderNotOwned, CountSenderNotOwned
		s.log.Info("smtp sender refused", "message_trace_id", env.TraceID, "account", s.account.Address, "reason", "from or sender not allowed")
	case outcome == dataComplete:
		var refused scanRefusal
		if err := d.Commit(s.ctx); errors.Is(err, outboundTooLarge) {
			r, count = outboundTooLarge, CountOutboundLarge
		} else if errors.As(err, &refused) {
			r, count = refused.r, CountScanRefused
		} else if err != nil {
			r, count = deliveryReply(err), CountDeliveryRefused
		} else if env.queued {
			r, count = Reply{250, "2.0.0", QueuedText + env.TraceID}, CountDelivered
		} else {
			r, count = Reply{250, "2.0.0", "Ok: queued as " + env.TraceID}, CountDelivered
		}
	case outcome == dataTooLarge:
		d.Abort()
		r, count = Reply{552, "5.3.4", "Message too large; at most " + strconv.FormatInt(s.cfg.MaxMessageSize, 10) + " bytes"}, CountMessageTooLarge
	case outcome == dataLineTooLong:
		d.Abort()
		r, count = Reply{554, "5.6.0", "A line is longer than " + strconv.Itoa(MaxTextLine) + " bytes"}, CountTextLineTooLong
	default:
		d.Abort()
		r, count = Reply{451, "4.3.0", "Local error; try again later"}, CountDeliveryRefused
	}
	traceResultWhy(env.events, r, env.refusedWhy)
	if r.Code != 250 {
		r = withTrace(r, env.TraceID)
	}
	if r.Code == 250 && check != nil {
		s.srv.logSentAs(env.TraceID, s.account, check.decision)
	}
	if len(env.Outbound) > 0 && outcome == dataComplete && !senderRefused {
		if r.Code == 250 {
			count = CountRelayed
		} else if count == CountDeliveryRefused {
			count = CountRelayRefused
		}
	}
	s.log.Info("smtp data", "message_trace_id", env.TraceID, "size", size, "recipients", len(env.Recipients), "outbound_recipients", len(env.Outbound), "code", r.Code)
	s.reply(r, count)
}

// readData reads the message up to the line ".", removes dot-stuffing and writes each line with CRLF to d,
// never more than MaxMessageSize bytes. After a limit is crossed it keeps reading to the end, so the session
// stays in step, but writes nothing more. The error is set when the session cannot go on.
func (s *session) readData(d Delivery) (size int64, outcome dataOutcome, err error) {
	for {
		line, err := s.readLine(MaxTextLine+1, s.cfg.DataTimeout) // +1: a stuffed dot is not part of the line
		switch {
		case errors.Is(err, errLineTooLong):
			if outcome == dataComplete {
				outcome = dataLineTooLong
			}
			continue
		case err != nil:
			return size, outcome, err
		}
		if len(line) == 1 && line[0] == '.' {
			return size, outcome, nil
		}
		if len(line) > 0 && line[0] == '.' {
			line = line[1:]
		}
		n := int64(len(line)) + 2
		size += n
		if outcome != dataComplete {
			continue
		}
		switch {
		case n > MaxTextLine:
			outcome = dataLineTooLong
		case size > s.cfg.MaxMessageSize:
			outcome = dataTooLarge
		default:
			if _, werr := d.Write(line); werr != nil {
				outcome = dataWriteFailed
			} else if _, werr := d.Write(crlf); werr != nil {
				outcome = dataWriteFailed
			}
		}
	}
}

// deliveryReply turns a Deliverer's error into the reply: a Reply as it is, anything else 451 4.3.0.
func deliveryReply(err error) Reply {
	var r Reply
	if errors.As(err, &r) && r.Code >= 200 && r.Code <= 599 {
		return r
	}
	return Reply{451, "4.3.0", "Local error; try again later"}
}

func withTrace(r Reply, trace string) Reply {
	r.Text += " (trace " + trace + ")"
	return r
}

func (s *session) startTLS(arg string) {
	switch {
	case arg != "":
		s.reply(Reply{501, "5.5.4", "Syntax: STARTTLS"}, CountSyntax)
		return
	case !s.tlsAvailable():
		s.reply(Reply{502, "5.5.1", "STARTTLS" + replyNotSupported}, CountNotSupported)
		return
	case s.tls || s.cfg.ImplicitTLS:
		s.reply(Reply{503, "5.5.1", "TLS is already active"}, CountBadSequence)
		return
	case s.r.Buffered() > 0:
		// Commands sent behind STARTTLS in clear text must never run inside TLS (the STARTTLS command
		// injection class, CVE-2011-0411).
		s.srv.counts.add(CountPipelinedStartTLS)
		s.closeWith(Reply{554, "5.5.1", "Commands sent after STARTTLS before the TLS handshake; closing"}, "pipelined STARTTLS")
		return
	}
	s.write(Reply{220, "2.0.0", "Ready to start TLS"})
	if err := s.flush(); err != nil {
		s.closing, s.reason = true, "write failed"
		return
	}
	if s.handshake() {
		s.helo, s.esmtp, s.env, s.account = "", false, nil, Account{}
	}
}

// handshake runs the TLS handshake on the connection (after STARTTLS, or first thing on 465). It reports
// false, with the session closing, when it fails.
func (s *session) handshake() bool {
	tc := tls.Server(s.raw, s.srv.cfg.TLS)
	deadline := time.Now().Add(handshakeTimeout)
	if s.end.Before(deadline) {
		deadline = s.end
	}
	_ = s.raw.SetDeadline(deadline)
	if err := tc.HandshakeContext(s.ctx); err != nil {
		s.srv.counts.add(CountTLSHandshakeFailed)
		s.log.Info("smtp tls handshake failed", "error", err.Error())
		s.closing, s.reason = true, "tls handshake failed"
		return false
	}
	_ = s.raw.SetDeadline(time.Time{})
	s.conn = tc
	s.r.Reset(tc)
	s.w.Reset(tc)
	s.tls = true
	st := tc.ConnectionState()
	s.log.Info("smtp tls", "version", tls.VersionName(st.Version), "cipher", tls.CipherSuiteName(st.CipherSuite), "sni", st.ServerName)
	s.traceTLS(st)
	return true
}

// reply sends r, counting it under count when that is not empty. A reply of 400 or more is an error: after
// ErrorsBeforeTarpit of them each further one waits TarpitDelay, and the MaxErrors-th is replaced by 421 and
// the session ends.
func (s *session) reply(r Reply, count string) {
	s.traceRcpt(r)
	if count != "" {
		s.srv.counts.add(count)
	}
	if r.Code >= 400 {
		s.errors++
		if s.errors >= s.cfg.MaxErrors {
			s.srv.counts.add(CountTooManyErrors)
			s.closeWith(Reply{421, "4.7.0", s.cfg.Hostname + " Too many errors; closing"}, "too many errors")
			return
		}
		if s.errors > s.cfg.ErrorsBeforeTarpit && s.cfg.TarpitDelay > 0 {
			s.srv.counts.add(CountTarpitted)
			_ = s.flush()
			t := time.NewTimer(s.cfg.TarpitDelay)
			select {
			case <-t.C:
			case <-s.ctx.Done():
				t.Stop()
			}
		}
	}
	s.write(r)
	s.flushIfIdle()
}

// closeWith sends r and ends the session.
func (s *session) closeWith(r Reply, reason string) {
	s.write(r)
	_ = s.flush()
	s.closing, s.reason = true, reason
}

// write buffers one reply line. Its text never carries a CR, an LF or another control character, whatever a
// Deliverer put in it.
func (s *session) write(r Reply) {
	if r.Code < 200 || r.Code > 599 {
		r = Reply{451, "4.3.0", "Local error; try again later"}
	}
	b := []byte(r.String())
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	_, _ = s.w.Write(b)
	_, _ = s.w.Write(crlf)
}

// flushIfIdle sends the buffered replies unless more pipelined commands are already waiting (RFC 2920).
func (s *session) flushIfIdle() {
	if s.r.Buffered() > 0 {
		return
	}
	if err := s.flush(); err != nil {
		s.closing, s.reason = true, "write failed"
	}
}

func (s *session) flush() error {
	if s.w.Buffered() == 0 {
		return nil
	}
	// The session's end bounds writes too, but the last reply (421) still gets a moment to go out.
	now := time.Now()
	deadline := now.Add(writeTimeout)
	if s.end.Before(deadline) {
		deadline = s.end
	}
	if floor := now.Add(finalWriteTimeout); deadline.Before(floor) {
		deadline = floor
	}
	_ = s.raw.SetWriteDeadline(deadline)
	return s.w.Flush()
}
