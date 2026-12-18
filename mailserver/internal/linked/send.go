// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Sending as a linked account (work item #1033, slice L3; docs/MAILSERVER.md section 7): a message sent with the
// Identity of a linked address goes out through that account's own SMTP server, never through this installation's
// outbound path.
//
//   - Puller.Send asks the control plane for the sign-in at that moment, so an account that was paused or removed a
//     moment ago sends nothing. MAIL FROM is the linked address.
//   - The message is sent once the server has taken it whole: a server that refuses the sender, any one recipient or
//     the message gets nothing (the session ends before DATA, or the server's answer to it is the refusal), and the
//     answer is a *SendRefusal. One recipient refused refuses them all, as the submission path here does.
//   - A connection that ends after the message and before the server's answer is ErrUnsure: the message may be sent.
//   - Once taken, the message is put into the Sent folder of the account's own copy here, read, under its Message-ID
//     in the ledger, so the pull does not store the provider's own copy again. The sync (sync.go) then looks for it in
//     Sent at the other server, and puts it there when the provider did not keep it. So the sent message is in the
//     linked account's Sent from the moment it counts as sent. When it could not be put there, Send says so
//     (copied false), and the caller keeps the draft.

// SendRefusal is a message the account's SMTP server, or its sign-in, refused: nothing was sent. Recipients names the
// recipients refused with the reply each had; otherwise Reply is the reply to the whole message.
type SendRefusal struct {
	Recipients map[string]string
	Reply      string
	Code       int
}

func (r *SendRefusal) Error() string {
	return "linked: the message was refused with " + strconv.Itoa(r.Code)
}

// ErrUnsure is a message handed to the server whose answer never came: it may be sent or not.
var ErrUnsure = errors.New("linked: the connection ended before the SMTP server answered for the message")

// Limits of a send within the caller's own time.
const (
	sendTimeout = 110 * time.Second
	maxMailAddr = 254
)

// SendSMTP sends msg through the account's SMTP server from the envelope sender from to rcpts. See the top of the file
// for its errors; ErrUnavailable is a server that cannot be reached now, and nothing was sent.
func SendSMTP(ctx context.Context, a SMTPAccount, from string, rcpts []string, msg []byte, o imap.Options) error {
	if err := a.Check(); err != nil {
		return err
	}
	if len(rcpts) == 0 {
		return errors.New("linked: a message without recipients")
	}
	utf8 := false
	for _, addr := range append([]string{from}, rcpts...) {
		if !sendableAddress(addr) {
			return &SendRefusal{Code: 553, Reply: "553 an address that cannot be sent to"}
		}
		utf8 = utf8 || !ascii(addr)
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	c, caps, err := openSMTP(ctx, a, o)
	if err != nil {
		if r := Reason(err); r == ReasonSignInRefused {
			return &SendRefusal{Code: 535, Reply: "535 the account's server refused the sign-in: sign in to the linked account again"}
		}
		return err
	}
	defer c.c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.c.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	msg = crlf(msg)
	mail := "MAIL FROM:<" + from + ">"
	if caps["SIZE"] {
		mail += " SIZE=" + strconv.Itoa(len(msg))
	}
	if !ascii(string(msg)) {
		if !caps["8BITMIME"] {
			return c.refuse(&SendRefusal{Code: 554, Reply: "554 the account's server takes only 7-bit mail, and this message is not"})
		}
		mail += " BODY=8BITMIME"
	}
	if utf8 {
		if !caps["SMTPUTF8"] {
			return c.refuse(&SendRefusal{Code: 553, Reply: "553 the account's server does not take an address with other letters than a-z"})
		}
		mail += " SMTPUTF8"
	}
	if err := c.command(mail, 250); err != nil {
		return c.refused(err)
	}
	refused := map[string]string{}
	for _, r := range rcpts {
		if err := c.send("RCPT TO:<" + r + ">"); err != nil {
			return err
		}
		code, lines, err := c.reply()
		if err != nil {
			return err
		}
		if code != 250 && code != 251 {
			refused[r] = replyText(code, strings.Join(lines, " "))
		}
	}
	if len(refused) > 0 {
		return c.refuse(&SendRefusal{Code: 550, Reply: "550 recipients refused", Recipients: refused})
	}
	if err := c.command("DATA", 354); err != nil {
		return c.refused(err)
	}
	if _, err := c.c.Write(dotStuffed(msg)); err != nil {
		return fmt.Errorf("%w: the connection ended in the message", ErrUnavailable) // without its end: not taken
	}
	if err := c.send("."); err != nil {
		return ErrUnsure
	}
	if _, err := c.expect(250); err != nil {
		var r *errReply
		if errors.As(err, &r) {
			return c.refused(err)
		}
		return ErrUnsure
	}
	_ = c.command("QUIT", 221)
	return nil
}

// refuse ends the session without a message and answers r.
func (c *smtpConn) refuse(r *SendRefusal) error {
	_ = c.command("QUIT", 221)
	return r
}

// refused is the server's reply as a SendRefusal; any other error as it is.
func (c *smtpConn) refused(err error) error {
	var r *errReply
	if !errors.As(err, &r) {
		return err
	}
	return c.refuse(&SendRefusal{Code: r.code, Reply: replyText(r.code, r.text)})
}

// replyText is a reply for the person who sends: its code and text, cut to a line.
func replyText(code int, text string) string {
	text = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, ""))
	if len(text) > 300 {
		text = strings.ToValidUTF8(text[:300], "")
	}
	return strings.TrimSpace(strconv.Itoa(code) + " " + text)
}

func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// sendableAddress: an address that cannot break out of its angle brackets or its line.
func sendableAddress(a string) bool {
	at := strings.LastIndexByte(a, '@')
	return at > 0 && at < len(a)-1 && len(a) <= maxMailAddr && !strings.ContainsFunc(a, func(r rune) bool {
		return r <= 0x20 || r == 0x7f || r == '<' || r == '>' || r == 0xfffd
	})
}

// crlf gives every line of msg its CRLF, the last one too.
func crlf(msg []byte) []byte {
	out := make([]byte, 0, len(msg)+2)
	for i, b := range msg {
		switch {
		case b == '\n' && (i == 0 || msg[i-1] != '\r'):
			out = append(out, '\r', '\n')
		case b == '\r' && (i == len(msg)-1 || msg[i+1] != '\n'):
			out = append(out, '\r', '\n')
		default:
			out = append(out, b)
		}
	}
	if !bytes.HasSuffix(out, []byte("\r\n")) {
		out = append(out, '\r', '\n')
	}
	return out
}

// dotStuffed doubles a dot that starts a line (RFC 5321, 4.5.2); msg has CRLF line ends.
func dotStuffed(msg []byte) []byte {
	if len(msg) > 0 && msg[0] == '.' {
		msg = append([]byte("."), msg...)
	}
	return bytes.ReplaceAll(msg, []byte("\r\n."), []byte("\r\n.."))
}

// withIDs gives a message without a Message-ID or a Date one, at its top: the Message-ID is how the provider's own
// copy of it is known.
func withIDs(msg []byte, from string, now time.Time) []byte {
	var add string
	if migrate.MessageID(msg) == "" {
		var b [16]byte
		_, _ = rand.Read(b[:])
		add += "Message-ID: <" + hex.EncodeToString(b[:]) + from[strings.LastIndexByte(from, '@'):] + ">\r\n"
	}
	if !hasField(msg, "Date") {
		add += "Date: " + now.Format("Mon, 02 Jan 2006 15:04:05 -0700") + "\r\n"
	}
	if add == "" {
		return msg
	}
	return append([]byte(add), msg...)
}

func hasField(msg []byte, name string) bool {
	for len(msg) > 0 {
		line, rest, _ := bytes.Cut(msg, []byte("\n"))
		msg = rest
		if line = bytes.TrimSuffix(line, []byte("\r")); len(line) == 0 {
			return false
		}
		if n, _, ok := bytes.Cut(line, []byte(":")); ok && strings.EqualFold(string(bytes.TrimSpace(n)), name) {
			return true
		}
	}
	return false
}

// Send sends msg as the linked account id of the mailbox owner, through the account's own SMTP server. err nil: the
// server has taken the message; copied is then whether it is in the account's Sent folder here.
func (p *Puller) Send(ctx context.Context, owner store.Mailbox, id string, rcpts []string, msg []byte) (copied bool, err error) {
	p.mu.Lock()
	a, ok := p.accounts[id]
	ok = ok && a.Owner == owner && a.Active && !p.removing[id]
	p.mu.Unlock()
	if !ok || a.Auth != AuthPassword && a.Auth != AuthOAuth {
		return false, &SendRefusal{Code: 550, Reply: "550 the linked account is paused or no longer linked"}
	}
	secret, err := p.control.Secret(ctx, id)
	if errors.Is(err, ErrNoSecret) {
		return false, &SendRefusal{Code: 535, Reply: "535 the linked account is paused, or has to be signed in to again"}
	}
	if err != nil {
		return false, fmt.Errorf("linked: the account's sign-in could not be asked for: %w", err)
	}
	msg = withIDs(msg, a.Address, p.Now())
	smtp := a.SMTP
	smtp.Password, smtp.AccessToken = secret.Password, secret.AccessToken
	if err := SendSMTP(ctx, smtp, a.Address, rcpts, msg, p.SMTP); err != nil {
		return false, err
	}
	if err := p.keepSent(a, msg); err != nil {
		p.log.Error("linked account: a sent message could not be put into its Sent folder; the draft is kept", "linked_account", id, "error", err.Error())
		return false, nil
	}
	p.wake(id)
	return true, nil
}

// keepSent puts a message the server has taken into the account's Sent folder here, and notes that it has to be in
// Sent at the other server too (sync.go).
func (p *Puller) keepSent(a Account, msg []byte) error {
	blob, stored, err := p.engine.Adopt(a.Store, Origin(a), migrate.KindSent, msg, p.Now(), store.FlagSeen)
	if err != nil {
		return err
	}
	if !stored {
		return nil // the pull was faster: the provider's own copy is here already
	}
	if err := p.noteSent(a, blob, p.Now()); err != nil {
		// the copy is here; only its way to the other server is not known after a restart
		p.log.Error("linked account: a sent message is not noted for the other server", "linked_account", a.ID, "error", err.Error())
	}
	return nil
}
