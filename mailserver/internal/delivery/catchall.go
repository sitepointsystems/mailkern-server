// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Catch-all copies (work item #1705, plan #1695 slice S3): a mail domain's catch-all mailbox takes the mail to every
// address of the domain that is no mailbox and no alias.
//
//   - One copy per original recipient: a message to two such addresses gives the catch-all mailbox two copies, each
//     with its own X-Original-To, so what reads the mailbox can file each by the address it was sent to. Mail to a
//     mailbox's own address and its aliases stays one copy per mailbox.
//   - Each catch-all copy has a spool reference of its own (catchAllRef), so a delivery repeated after a crash finds
//     the copies it made and makes only the others.
//   - The mailbox's rules run on each copy, and the vacation response answers none.
//   - The copy's stored event in the trace says via: catch_all.

// viaCatchAll is via in the stored event of a catch-all copy.
const viaCatchAll = "catch_all"

// CatchAlls is a Resolver that also tells whether the recipient reached its mailbox through the domain's catch-all, in
// the same answer as the mailbox: two answers could disagree, and a catch-all copy taken for the mailbox's own would be
// merged away. Without it (the mailbox-file mode) nothing is a catch-all copy.
//
// err is a lookup that got no answer (#1773): temporary, so the recipient waits and never expires for it. Not ok
// without an error is the answer that no mailbox takes the recipient's mail: mb is empty for an unknown address, and
// names the mailbox when it is known but its tenant is suspended (#1776).
type CatchAlls interface {
	ResolveCatchAll(recipient string) (mb store.Mailbox, catchAll, ok bool, err error)
}

// resolve is a recipient's mailbox, and whether its domain's catch-all took it; err as CatchAlls says.
func (a *Agent) resolve(rcpt string) (mb store.Mailbox, catchAll, ok bool, err error) {
	if r, is := a.resolver.(CatchAlls); is {
		return r.ResolveCatchAll(rcpt)
	}
	mb, ok = a.resolver.Resolve(rcpt)
	return mb, false, ok, nil
}

// suspended reports whether a resolve's answer is a known mailbox that takes no mail while its tenant is suspended
// (#1776).
func suspended(mb store.Mailbox, ok bool) bool { return !ok && mb != (store.Mailbox{}) }

// catchAllRef is the spool reference of the catch-all copy for recipient i: the entry's id and the place of the first
// recipient with the same address in any case. It depends on the envelope alone, never on which recipients resolved in
// this attempt, so every attempt gives the same copy the same reference. The first copy has a suffix too: the bare id
// is the reference of a copy for the mailbox's own address or alias in the same message.
func catchAllRef(spoolID string, recipients []string, i int) string {
	for j, r := range recipients[:i] {
		if strings.EqualFold(r, recipients[i]) {
			i = j
			break
		}
	}
	return spoolID + "-c" + strconv.Itoa(i)
}
