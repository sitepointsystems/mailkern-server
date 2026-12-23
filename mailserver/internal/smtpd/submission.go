package smtpd

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
)

// Submission (RFC 6409, M2.1, docs/MAILSERVER.md section 5, "Submission"): the same server in another mode, on
// 587 with STARTTLS and on 465 with implicit TLS (RFC 8314). A client must authenticate (AUTH PLAIN or LOGIN,
// RFC 4954, only inside TLS) before MAIL; the envelope sender must be the account's own address or one of its
// aliases (M5.2b); recipients on
// this server are accepted and delivered through the inbound spool like received mail, and recipients
// elsewhere are refused until the outbound path (M2.3) exists. A message without Date or Message-ID gets them.

// Account is who logged in to submit: a mailbox, or an API key with smtp:send (M2.8, the logins Haraka took).
type Account struct {
	// Address is the mailbox's address, lower case: the account the spool and the outbound call name. Empty for a
	// key.
	Address string
	// Aliases are the mailbox's other addresses, lower case (M5.2b): with Address, the envelope senders it may use.
	Aliases []string
	Tenant  string
	// APIKey is the key's public id when an API key logged in; Address is then empty.
	APIKey string
	// AnyDomain: the key may send from any of its tenant's sending domains, which the control plane checks after
	// DATA. Otherwise the envelope sender's domain must be one of Domains (lower case), checked at MAIL FROM.
	AnyDomain bool
	Domains   []string
	// Virus is the policy for the mail the account sends, from its login answer (V4): its tenant's virus_outbound
	// and virus_unscanned. Nil when the login did not say: the server then asks its Recipients
	// (SenderVirusPolicies), else uses scan.DefaultSender.
	Virus *scan.Sender
	// StoreTenant and StoreMailbox are the mailbox's store ids from its login answer, for the outbound spool (#1553):
	// an erased mailbox's waiting mail is erased with it. Empty without the control plane.
	StoreTenant, StoreMailbox string
	// SendLimitHour is the mailbox's own hourly send limit from its login answer (#1553), 0 when it has none or the
	// control plane does not say: the outbound spool's local cap uses the lower of it and its own.
	SendLimitHour int
}

// loggedIn reports whether the account is someone.
func (a Account) loggedIn() bool { return a.Address != "" || a.APIKey != "" }

// mayUse reports whether the account may give from as its envelope sender: a mailbox its own address or one of its
// aliases, a key an address on a domain it may use. Never the null sender.
func (a Account) mayUse(from Path) bool {
	switch {
	case from.Null:
		return false
	case a.APIKey == "":
		return a.ownsAddress(from.Address())
	case a.AnyDomain:
		return true
	}
	_, domain, _ := strings.Cut(from.Address(), "@")
	for _, d := range a.Domains {
		if strings.EqualFold(d, domain) {
			return true
		}
	}
	return false
}

// ownsAddress reports whether address is the mailbox's own or one of its aliases, in any case.
func (a Account) ownsAddress(address string) bool {
	if a.Address == "" || address == "" {
		return false
	}
	if strings.EqualFold(address, a.Address) {
		return true
	}
	for _, alias := range a.Aliases {
		if strings.EqualFold(address, alias) {
			return true
		}
	}
	return false
}

func lowerAll(list []string) []string {
	if list == nil {
		return nil
	}
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = strings.ToLower(s)
	}
	return out
}

// who is the account as the trace and the log name it: the mailbox's address, or the key's id.
func (a Account) who() string {
	if a.APIKey != "" {
		return a.APIKey
	}
	return a.Address
}

// Authenticator checks a user name and password for submission. It returns ErrBadLogin for a wrong user name
// or password, a *Refused when the password is right but the mailbox may not send now, and any other error
// when it cannot tell.
type Authenticator interface {
	Authenticate(ctx context.Context, username, password string, remote netip.Addr) (Account, error)
}

// ErrBadLogin is a wrong user name or password.
var ErrBadLogin = errors.New("smtpd: wrong user name or password")

// Refused is a right password for a mailbox that may not send now (paused, or SMTP not allowed for it).
type Refused struct{ Reason string }

func (r *Refused) Error() string { return "smtpd: login refused: " + r.Reason }

const (
	maxAuthLine  = 12288 // RFC 4954, section 4: the longest AUTH command and response line
	maxUsername  = 254
	maxPassword  = 1024
	authTimeout  = 10 * time.Second
	maxHeaderFix = 1 << 20 // the header section scanned for Date and Message-ID
)

// The names under which submission's refusals are counted.
const (
	CountAuthOK          = "auth_succeeded"
	CountAuthFailed      = "auth_failed"
	CountAuthRefused     = "auth_refused"
	CountAuthUnavailable = "auth_unavailable"
	CountAuthBlocked     = "auth_blocked_per_source"
	CountAuthSlowed      = "auth_slowed_per_account"
	CountAuthWithoutTLS  = "refused_auth_without_tls"
	CountAuthRequired    = "refused_mail_without_auth"
	CountSenderNotOwned  = "refused_sender_not_owned"
	CountOutboundRefused = "refused_outbound_not_available"
	CountTooManyAuthFail = "dropped_too_many_failed_logins"
)

// NewSubmission returns a submission server: New with an Authenticator, cfg.Submission set and a certificate.
func NewSubmission(cfg Config, auth Authenticator, recipients Recipients, deliverer Deliverer, log *slog.Logger) (*Server, error) {
	if auth == nil {
		return nil, errors.New("smtpd: submission needs an authenticator")
	}
	if !cfg.Submission || cfg.TLS == nil && !cfg.InsecureAuth {
		return nil, errors.New("smtpd: submission needs Submission set and a certificate")
	}
	s, err := New(cfg, recipients, deliverer, log)
	if err != nil {
		return nil, err
	}
	s.auth = auth
	return s, nil
}

// ShareLimits makes o count failed logins (per source and per account) together with s, so 587 and 465 are one
// budget. Call it before either serves.
func (s *Server) ShareLimits(o *Server) { o.authFails = s.authFails }

// authFailures counts failed logins per source and per user name in a window. Past AuthFailuresPerSource, a
// source's logins are refused unchecked until its window ends; past AuthFailuresPerAccount, each attempt for
// that user name waits AccountFailureDelay first, a slow-down and never a lock. User names are kept only as
// HMACs under a key made at start (a failed one may be a mistyped password). Bounded by TrackedSources.
type authFailures struct {
	mu        sync.Mutex
	key       []byte
	window    time.Duration
	perSource int
	perName   int
	max       int
	m         map[string]*failCount
}

type failCount struct {
	start time.Time
	n     int
}

func newAuthFailures(cfg Config) *authFailures {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // crypto/rand.Read does not fail (Go 1.24 and later)
	return &authFailures{key: key, window: cfg.AuthFailureWindow, perSource: cfg.AuthFailuresPerSource,
		perName: cfg.AuthFailuresPerAccount, max: cfg.TrackedSources, m: map[string]*failCount{}}
}

func sourceFailKey(p netip.Prefix) string { return "s:" + p.String() }

func (f *authFailures) nameKey(user string) string {
	mac := hmac.New(sha256.New, f.key)
	mac.Write([]byte(strings.ToLower(user)))
	return "n:" + string(mac.Sum(nil))
}

// over reports whether key has reached limit failures in its window.
func (f *authFailures) over(key string, limit int, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.m[key]
	if !ok {
		return false
	}
	if now.Sub(c.start) >= f.window {
		delete(f.m, key)
		return false
	}
	return c.n >= limit
}

func (f *authFailures) fail(key string, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.m[key]
	if ok && now.Sub(c.start) >= f.window {
		c.start, c.n = now, 0
	}
	if !ok {
		if len(f.m) >= f.max {
			for k, v := range f.m {
				if now.Sub(v.start) >= f.window {
					delete(f.m, k)
				}
			}
		}
		if len(f.m) >= f.max {
			return
		}
		c = &failCount{start: now}
		f.m[key] = c
	}
	c.n++
}

// authAllowed: a password may be sent on this connection.
func (s *session) authAllowed() bool { return s.tls || s.cfg.InsecureAuth }

// auth answers AUTH PLAIN and AUTH LOGIN. line is the whole command line, up to maxAuthLine; it is never logged.
func (s *session) auth(line []byte) {
	_, arg, _ := strings.Cut(strings.TrimRight(string(line), " "), " ")
	mech, initial, hasInitial := strings.Cut(arg, " ")
	mech = strings.ToUpper(mech)
	switch {
	case !s.srv.cfg.Submission:
		s.reply(Reply{502, "5.5.1", "AUTH" + replyNotSupported}, CountNotSupported)
		return
	case s.helo == "" || !s.esmtp:
		s.reply(Reply{503, "5.5.1", "Send EHLO first"}, CountBadSequence)
		return
	case s.account.loggedIn():
		s.reply(Reply{503, "5.5.1", "Already authenticated"}, CountBadSequence)
		return
	case s.env != nil:
		s.reply(Reply{503, "5.5.1", "AUTH is not allowed during a mail transaction"}, CountBadSequence)
		return
	case !s.authAllowed():
		s.reply(Reply{538, "5.7.11", "Encryption required: send STARTTLS first"}, CountAuthWithoutTLS)
		return
	case mech != "PLAIN" && mech != "LOGIN":
		s.reply(Reply{504, "5.5.4", "Only PLAIN and LOGIN are offered"}, CountNotSupported)
		return
	case hasInitial && (initial == "" || strings.Contains(initial, " ")):
		s.reply(Reply{501, "5.5.2", "Syntax: AUTH mechanism [initial-response]"}, CountSyntax)
		return
	}
	var user, pass string
	ok := true
	if mech == "PLAIN" {
		resp, cancelled, good := s.saslStep(initial, hasInitial, "")
		if cancelled || !good {
			return
		}
		parts := strings.Split(string(resp), "\x00")
		if len(parts) != 3 || parts[0] != "" && parts[0] != parts[1] {
			ok = false
		} else {
			user, pass = parts[1], parts[2]
		}
	} else {
		u, cancelled, good := s.saslStep(initial, hasInitial, "VXNlcm5hbWU6") // "Username:"
		if cancelled || !good {
			return
		}
		p, cancelled, good := s.saslStep("", false, "UGFzc3dvcmQ6") // "Password:"
		if cancelled || !good {
			return
		}
		user, pass = string(u), string(p)
	}
	if !ok || user == "" || pass == "" || len(user) > maxUsername || len(pass) > maxPassword ||
		strings.ContainsAny(user, "\x00\r\n") {
		user, pass = "", ""
	}
	s.login(mech, user, pass)
}

// saslStep gets one base64 response: the initial one, or a line after "334 challenge". cancelled is true when
// the client sent "*"; ok is false when the reply has been sent already (bad base64, a read error).
func (s *session) saslStep(initial string, hasInitial bool, challenge string) (resp []byte, cancelled, ok bool) {
	if !hasInitial {
		s.write(Reply{334, "", challenge})
		if err := s.flush(); err != nil {
			s.closing, s.reason = true, "write failed"
			return nil, false, false
		}
		line, err := s.readLine(maxAuthLine, s.cfg.IdleTimeout)
		if errors.Is(err, errLineTooLong) {
			s.reply(Reply{500, "5.5.6", "Authentication exchange line is too long"}, CountLineTooLong)
			return nil, false, false
		}
		if err != nil {
			s.ioFailed(err)
			return nil, false, false
		}
		if string(line) == "*" {
			s.reply(Reply{501, "5.0.0", "Authentication cancelled"}, "")
			return nil, true, false
		}
		initial = string(line)
	}
	if initial == "=" {
		return []byte{}, false, true
	}
	b, err := base64.StdEncoding.Strict().DecodeString(initial)
	if err != nil {
		s.reply(Reply{501, "5.5.2", "The response is not base64"}, CountSyntax)
		return nil, false, false
	}
	return b, false, true
}

// login checks the credentials. Neither the password nor a user name that failed is ever logged.
func (s *session) login(mech, user, pass string) {
	cfg, f := s.cfg, s.srv.authFails
	now := s.srv.now()
	if s.hasIP && f.over(sourceFailKey(s.key), cfg.AuthFailuresPerSource, now) {
		s.srv.counts.add(CountAuthBlocked)
		s.traceAuth(mech, "blocked", Account{})
		s.srv.sleep(s.ctx, cfg.AuthFailureDelay)
		s.reply(Reply{454, "4.7.0", "Too many failed logins from your address; try again later"}, "")
		return
	}
	if user != "" && f.over(f.nameKey(user), cfg.AuthFailuresPerAccount, now) {
		s.srv.counts.add(CountAuthSlowed)
		s.srv.sleep(s.ctx, cfg.AccountFailureDelay)
	}
	var acc Account
	err := ErrBadLogin
	if user != "" {
		ctx, cancel := context.WithTimeout(s.ctx, authTimeout)
		acc, err = s.srv.auth.Authenticate(ctx, user, pass, s.remote.Addr())
		cancel()
	}
	var refused *Refused
	switch {
	case err == nil && acc.loggedIn():
		acc.Address = strings.ToLower(acc.Address)
		acc.Aliases = lowerAll(acc.Aliases)
		if acc.APIKey != "" {
			acc.Address, acc.Aliases = "", nil
		}
		s.account = acc
		s.log.Info("smtp auth", "mechanism", mech, "result", "ok", "account", s.account.who(), "tenant", acc.Tenant)
		s.traceAuth(mech, "ok", s.account)
		s.reply(Reply{235, "2.7.0", "Authentication successful"}, CountAuthOK)
	case err == nil || errors.Is(err, ErrBadLogin):
		// The ban tool's line (fail2ban, #1689 S1): the same fixed shape as "imap login failed" and "pop3 login
		// failed": msg, then trace_id (from s.log), then remote_ip, then attempt. Never the user name or password.
		s.log.Info("smtp login failed", "remote_ip", addrString(s.remote), "attempt", s.authFails+1, "mechanism", mech)
		s.traceAuth(mech, "failed", Account{}) // never the user name that failed
		if s.hasIP {
			f.fail(sourceFailKey(s.key), now)
		}
		if user != "" {
			f.fail(f.nameKey(user), now)
		}
		s.srv.sleep(s.ctx, cfg.AuthFailureDelay)
		s.authFails++
		if s.authFails >= cfg.MaxAuthFailures {
			s.srv.counts.add(CountAuthFailed)
			s.srv.counts.add(CountTooManyAuthFail)
			s.closeWith(Reply{421, "4.7.0", s.cfg.Hostname + " Too many failed logins; closing"}, "too many failed logins")
			return
		}
		s.reply(Reply{535, "5.7.8", "Authentication credentials invalid"}, CountAuthFailed)
	case errors.As(err, &refused):
		s.log.Info("smtp auth", "mechanism", mech, "result", "refused", "reason", refused.Reason)
		s.traceAuth(mech, "refused", Account{})
		text := "This mailbox may not send mail now"
		if refused.Reason == "missing_scope" {
			text = "Authentication failed: the API key needs the scope smtp:send"
		}
		s.reply(Reply{535, "5.7.8", text}, CountAuthRefused)
	default:
		s.log.Warn("smtp auth", "mechanism", mech, "result", "unavailable", "error", err.Error())
		s.traceAuth(mech, "unavailable", Account{})
		s.reply(Reply{454, "4.7.0", "Logins cannot be checked now; try again later"}, CountAuthUnavailable)
	}
}

// headerFixer passes a submitted message on to the Delivery, and adds Date and Message-ID at the top when the
// header section has none (RFC 6409, section 8). It also removes every Authentication-Results field that names
// this server as its authserv-id (RFC 8601, section 5): delivery writes our own verdict, and a submitter must
// not pass one off as ours. It holds the header section, at most maxHeaderFix bytes; a longer one is passed on
// as it is, with nothing added or removed (our verdict, at the top, still comes first).
type headerFixer struct {
	d        Delivery
	buf      bytes.Buffer
	scanning bool
	add      bool   // add Date and Message-ID when missing (submission only)
	date     string // the Date value to add
	msgID    string // the Message-ID value to add
	host     string // our authserv-id
}

func newHeaderFixer(d Delivery, now time.Time, trace, hostname string) *headerFixer {
	return &headerFixer{d: d, scanning: true, add: true, date: now.Format(time.RFC1123Z), msgID: "<" + trace + "@" + hostname + ">", host: hostname}
}

// newResultsFilter is the header fixer for port 25 once SPF is checked (M1.8): it only removes the
// Authentication-Results fields under our name and adds nothing, since mail from outside is passed on as sent.
func newResultsFilter(d Delivery, hostname string) *headerFixer {
	return &headerFixer{d: d, scanning: true, host: hostname}
}

func (h *headerFixer) Write(p []byte) (int, error) {
	if !h.scanning {
		return h.d.Write(p)
	}
	h.buf.Write(p)
	b := h.buf.Bytes()
	end := bytes.Index(b, []byte("\r\n\r\n"))
	switch {
	case end >= 0 && end+2 <= maxHeaderFix || bytes.HasPrefix(b, crlf):
		return len(p), h.release(true)
	case end >= 0 || h.buf.Len() > maxHeaderFix:
		// A header section longer than the scan, even when its end came in the same write, passes unchanged.
		return len(p), h.release(false)
	}
	return len(p), nil
}

// release writes what is needed and the held bytes, and stops scanning.
func (h *headerFixer) release(fix bool) error {
	h.scanning = false
	held := h.buf.Bytes()
	if fix {
		header := held
		if bytes.HasPrefix(header, crlf) {
			header = nil // a blank first line: no header section, and the rest is the body
		} else if end := bytes.Index(header, []byte("\r\n\r\n")); end >= 0 {
			header = header[:end+2]
		}
		var add strings.Builder
		if h.add && !hasField(header, "date") {
			add.WriteString("Date: " + h.date + "\r\n")
		}
		if h.add && !hasField(header, "message-id") {
			add.WriteString("Message-ID: " + h.msgID + "\r\n")
		}
		if add.Len() > 0 {
			if _, err := h.d.Write([]byte(add.String())); err != nil {
				return err
			}
		}
		if kept := dropOurResults(header, h.host); len(kept) != len(header) {
			if _, err := h.d.Write(kept); err != nil {
				return err
			}
			held = held[len(header):]
		}
	}
	_, err := h.d.Write(held)
	h.buf.Reset()
	return err
}

// dropOurResults returns the header section without the Authentication-Results fields whose authserv-id is
// authserv; it returns header itself when there is none. A field runs to the next line that does not start with
// a space or a tab.
func dropOurResults(header []byte, authserv string) []byte {
	var out []byte
	for rest := header; len(rest) > 0; {
		n := fieldLen(rest)
		switch {
		case ourResults(rest[:n], authserv):
			if out == nil {
				out = append(make([]byte, 0, len(header)), header[:len(header)-len(rest)]...)
			}
		case out != nil:
			out = append(out, rest[:n]...)
		}
		rest = rest[n:]
	}
	if out == nil {
		return header
	}
	return out
}

// fieldLen is the length of the first field of b, with its continuation lines and their CRLFs.
func fieldLen(b []byte) int {
	n := 0
	for {
		i := bytes.Index(b[n:], crlf)
		if i < 0 {
			return len(b)
		}
		n += i + 2
		if n == len(b) || b[n] != ' ' && b[n] != '\t' {
			return n
		}
	}
}

// ourResults reports whether field is an Authentication-Results field whose authserv-id (RFC 8601, section 2.2:
// a token or a quoted string, after any comments) is authserv, in any case, or an X-Mailkern-Spam or
// X-Mailkern-Virus field, which only our delivery writes (M1.11, V3).
func ourResults(field []byte, authserv string) bool {
	colon := bytes.IndexByte(field, ':')
	if colon <= 0 || field[0] == ' ' || field[0] == '\t' {
		return false
	}
	name := strings.TrimRight(string(field[:colon]), " \t")
	if strings.EqualFold(name, "x-mailkern-spam") || strings.EqualFold(name, "x-mailkern-virus") {
		return true
	}
	if !strings.EqualFold(name, "authentication-results") {
		return false
	}
	v := skipCFWS(strings.ReplaceAll(string(field[colon+1:]), "\r\n", ""))
	var id string
	if quoted, ok := strings.CutPrefix(v, `"`); ok {
		var b strings.Builder
		for i := 0; i < len(quoted) && quoted[i] != '"'; i++ {
			if quoted[i] == '\\' && i+1 < len(quoted) {
				i++
			}
			b.WriteByte(quoted[i])
		}
		id = b.String()
	} else {
		end := strings.IndexAny(v, " \t;(")
		if end < 0 {
			end = len(v)
		}
		id = v[:end]
	}
	return strings.EqualFold(id, authserv)
}

// skipCFWS drops leading white space and comments (RFC 5322, section 3.2.2), nested or with quoted pairs.
func skipCFWS(v string) string {
	for {
		v = strings.TrimLeft(v, " \t")
		if !strings.HasPrefix(v, "(") {
			return v
		}
		depth, i := 0, 0
		for ; i < len(v); i++ {
			switch v[i] {
			case '\\':
				i++
				continue
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				break
			}
		}
		if i >= len(v) {
			return ""
		}
		v = v[i+1:]
	}
}

func (h *headerFixer) Commit(ctx context.Context) error {
	if h.scanning {
		// A message that is only a header section, without the blank line.
		if err := h.release(true); err != nil {
			return err
		}
	}
	return h.d.Commit(ctx)
}

func (h *headerFixer) Abort() { h.d.Abort() }

// hasField reports whether a header section has a field of that name (lower case), at the start of a line.
func hasField(header []byte, name string) bool {
	for len(header) > 0 {
		line := header
		if i := bytes.Index(header, crlf); i >= 0 {
			line, header = header[:i], header[i+2:]
		} else {
			header = nil
		}
		if colon := bytes.IndexByte(line, ':'); colon > 0 && line[0] != ' ' && line[0] != '\t' &&
			strings.EqualFold(strings.TrimRight(string(line[:colon]), " \t"), name) {
			return true
		}
	}
	return false
}
