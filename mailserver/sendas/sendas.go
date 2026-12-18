// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package sendas decides who a submitted message says wrote and sent it (M8.2d, work item #943): the one rule the
// SMTP submission path, JMAP's EmailSubmission and the extensions' sends share.
//
//   - Own: every From address is the account's own address or one of its aliases, and so is every Sender address.
//   - Send as: From is one address, of a mailbox the account may send as (a shared mailbox it is a member of, or a
//     mailbox that grants it "p" on its Inbox; acl.Service.SendAs), and there is no Sender, or Sender is that same
//     address.
//   - On behalf of: From is one such address and Sender is one address, the account's own or one of its aliases.
//
// Anything else is refused, with the same answer as an address the account does not own, so a refusal never tells
// whether a mailbox exists or shares something. The header is read with mimeparse; a From or Sender field that is
// malformed, given twice or cut short by the parser's limits is refused.
package sendas

import (
	"bytes"
	"errors"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Mode is how a message presents its sender.
type Mode string

// The modes.
const (
	Own      Mode = "own"
	SendAs   Mode = "send_as"
	OnBehalf Mode = "on_behalf"
)

// Decision is what Decide found: the mode, and for SendAs and OnBehalf the address of the other mailbox, lower case.
type Decision struct {
	Mode    Mode
	Address string
}

// Delegated reports whether the message is sent as or on behalf of another mailbox.
func (d Decision) Delegated() bool { return d.Mode == SendAs || d.Mode == OnBehalf }

// Decide applies the rule to the From and Sender addresses. own reports whether an address is the account's own or
// one of its aliases; may whether the account may send as the mailbox at an address, and is asked only for a sole
// From address the account does not own. ok is false when the message may not be sent. An empty From is refused:
// the callers add the account's address first where a message without one is allowed.
func Decide(from, sender []string, own, may func(string) bool) (Decision, bool) {
	if len(from) == 0 || len(sender) > 1 {
		return Decision{}, false
	}
	if all(from, own) && all(sender, own) {
		return Decision{Mode: Own}, true
	}
	if len(from) != 1 || own(from[0]) || !validAddress(from[0]) || !may(from[0]) {
		return Decision{}, false
	}
	shared := strings.ToLower(from[0])
	switch {
	case len(sender) == 0, strings.EqualFold(sender[0], shared):
		return Decision{Mode: SendAs, Address: shared}, true
	case own(sender[0]):
		return Decision{Mode: OnBehalf, Address: shared}, true
	}
	return Decision{}, false
}

func all(list []string, own func(string) bool) bool {
	for _, a := range list {
		if !own(a) {
			return false
		}
	}
	return true
}

// validAddress is a plain local@domain without spaces or controls, at most 254 bytes: the only form a mailbox's
// address takes.
func validAddress(a string) bool {
	local, domain, ok := strings.Cut(a, "@")
	if !ok || local == "" || domain == "" || len(a) > 254 || strings.Contains(domain, "@") {
		return false
	}
	for i := 0; i < len(a); i++ {
		if a[i] <= ' ' || a[i] >= 0x7f {
			return false
		}
	}
	return true
}

// ErrHeader is a header section whose From or Sender cannot be read: refused as a sender the account does not own.
var ErrHeader = errors.New("sendas: the From or Sender field cannot be read")

// Senders reads the From and Sender addresses of a header section (its fields, with or without the blank line that
// ends them). A header without a From field has none; a From or Sender field that is malformed, empty, given more
// than once or that has a group or a dropped address is ErrHeader.
func Senders(header []byte) (from, sender []string, err error) {
	h, _, err := mimeparse.ParseHeaders(bytes.NewReader(header), mimeparse.Range{Start: 0, End: int64(len(header))}, mimeparse.DefaultLimits())
	if err != nil {
		return nil, nil, ErrHeader
	}
	return FromHeaders(h)
}

// FromHeaders is Senders for a header section already parsed.
func FromHeaders(h *mimeparse.Headers) (from, sender []string, err error) {
	senderFields := 0
	for _, f := range h.Fields {
		if strings.EqualFold(f.Name, "Sender") {
			senderFields++
		}
	}
	switch {
	case h.FromFields > 1, senderFields > 1:
		return nil, nil, ErrHeader
	case h.FromFields == 1 && h.From == nil:
		return nil, nil, ErrHeader
	case senderFields == 1 && h.Sender == nil:
		return nil, nil, ErrHeader
	}
	if from, err = addresses(h.From); err != nil {
		return nil, nil, err
	}
	if h.FromFields == 1 && len(from) == 0 {
		return nil, nil, ErrHeader
	}
	if sender, err = addresses(h.Sender); err != nil {
		return nil, nil, err
	}
	if senderFields == 1 && len(sender) != 1 {
		return nil, nil, ErrHeader
	}
	return from, sender, nil
}

func addresses(l *mimeparse.AddressList) ([]string, error) {
	if l == nil {
		return nil, nil
	}
	if l.Malformed || l.Dropped > 0 || len(l.Groups) > 0 {
		return nil, ErrHeader
	}
	out := make([]string, 0, len(l.Addresses))
	for _, a := range l.Addresses {
		out = append(out, a.Addr)
	}
	return out, nil
}
