// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/sendas"
)

// Sending as or on behalf of another mailbox (M8.2d, work item #943).
//
//   - Besides its own address and aliases, an account has an Identity for each mailbox it may send as
//     (acl.Service.SendAsOwners: a shared mailbox it is a member of, or a mailbox that grants it "p" on its Inbox), in
//     every account of the session that has the submission capability. Its id is "d" and a digest of the address,
//     its email the mailbox's address; its name and signatures are the account's own to set, kept with its own
//     identities. They are read again at every method call, so a right taken away removes the Identity at once, and
//     the Identity state changes with them.
//   - EmailSubmission with such an Identity sends with that address as MAIL FROM. The Email's From must then be that
//     address alone, and its Sender absent (send as) or one of the account's own addresses (on behalf of): package
//     sendas's rule, which the submission path checks again. Any other From or Sender is forbiddenFrom, the answer an
//     address the account does not own gets, so it never tells whether a mailbox exists or shares something.
//   - The submission path puts what was sent into that mailbox's Sent folder, records the send mode in the trace and
//     logs who sent as whom; the control plane sends it as that mailbox (smtpd/sendas.go).
//   - Every Identity has two vendor properties (work item #968), so a client tells these from the account's own:
//     "mailkern:sendsFor", that mailbox's address (null for the account's own addresses, its aliases and a linked
//     account), and "mailkern:accountId", that mailbox's accountId while it is an account of the session (it lets the
//     session see a folder, shared.go), else null. Both are read-only: Identity/set accepts them only with the value
//     they have. Send as and on behalf of need the same right, and the Email's Sender chooses between them, so there
//     is no mode. mailkern:accountId follows the session's accounts, so a change of it is a change of the session
//     state, not always of the Identity state.

const (
	propSendsFor        = "mailkern:sendsFor"
	propSendsForAccount = "mailkern:accountId"
)

// sendsFor is mailkern:sendsFor: the address of the mailbox this Identity sends as, or nil for the account's own.
func (i accountIdentity) sendsFor() any {
	if !i.delegated {
		return nil
	}
	return i.email
}

// sendsForAccount is mailkern:accountId: the accountId of the mailbox this Identity sends as while that is an account
// of the session (accounts, from delegatedAccounts), else nil.
func (i accountIdentity) sendsForAccount(accounts map[string]string) any {
	if !i.delegated {
		return nil
	}
	if id, ok := accounts[strings.ToLower(i.email)]; ok {
		return id
	}
	return nil
}

// delegatedAccounts are the session's shared accounts (sharedAccounts), accountId by lower case address of their
// mailbox.
func (s *Server) delegatedAccounts(acc Account) map[string]string {
	out := map[string]string{}
	for _, m := range s.sharedAccounts(acc) {
		out[strings.ToLower(m.owner.Address)] = m.id
	}
	return out
}

// delegatedIdentityID is the Identity id of a mailbox the account may send as.
func delegatedIdentityID(address string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(address)))
	return "d" + hex.EncodeToString(sum[:8])
}

// sendAsAddresses are the addresses of the mailboxes acc may send as, lower case and sorted.
func (s *Server) sendAsAddresses(acc Account) []string {
	if s.sharing == nil || s.store == nil {
		return nil
	}
	var out []string
	for _, p := range s.sharing.SendAsOwners(acc.Mailbox) {
		if p.Mailbox != acc.Mailbox && p.Mailbox.Tenant == acc.Mailbox.Tenant {
			out = append(out, strings.ToLower(p.Address))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// sendIdentities are the account's Identities: its own (Account.identities), then one per active linked account
// (linkedsend.go), then one per mailbox it may send as.
func (s *Server) sendIdentities(acc Account) []accountIdentity {
	out := append(acc.identities(), s.linkedIdentities(acc)...)
	for _, a := range s.sendAsAddresses(acc) {
		if !acc.owns(a) && !slices.ContainsFunc(out, func(i accountIdentity) bool { return strings.EqualFold(i.email, a) }) {
			out = append(out, accountIdentity{id: delegatedIdentityID(a), email: a, delegated: true})
		}
	}
	return out
}

// sendIdentity is the Identity with that id.
func (s *Server) sendIdentity(acc Account, id string) (accountIdentity, bool) {
	for _, i := range s.sendIdentities(acc) {
		if i.id == id {
			return i, true
		}
	}
	return accountIdentity{}, false
}

// identityStateNow is the Identity state of the account's own identities (identityStateOf), followed by a digest of
// the mailboxes it may send as when there are any, so the state changes with them.
func (s *Server) identityStateNow(acc Account) string {
	st := identityStateOf(acc)
	if list := s.sendAsAddresses(acc); len(list) > 0 {
		h := sha256.New()
		for _, a := range list {
			h.Write([]byte(a + "\n"))
		}
		st += "-d" + hex.EncodeToString(h.Sum(nil)[:8])
	}
	return st + s.linkedIdentityState(acc)
}

func emailsOf(list []mailtext.Address) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.Email
	}
	return out
}

// fieldCount is how many top-level fields of that name a message has.
func fieldCount(om *openedMessage, name string) int {
	n := 0
	for _, f := range om.Parsed.Fields {
		if strings.EqualFold(f.Name, name) {
			n++
		}
	}
	return n
}

// checkSenders holds an Email's From and Sender to the rule for the chosen identity: the account's own addresses for
// one of its own, the delegated forms for a mailbox it may send as. false: forbiddenFrom.
func checkSenders(acc Account, identity accountIdentity, from, sender []string) bool {
	if identity.linked != "" { // linkedsend.go: that address alone
		is := func(a string) bool { return strings.EqualFold(a, identity.email) }
		return len(from) == 1 && is(from[0]) && (len(sender) == 0 || len(sender) == 1 && is(sender[0]))
	}
	d, ok := sendas.Decide(from, sender, acc.owns, func(a string) bool { return identity.delegated && strings.EqualFold(a, identity.email) })
	switch {
	case !ok:
		return false
	case identity.delegated:
		return d.Delegated() && d.Address == strings.ToLower(identity.email)
	}
	return d.Mode == sendas.Own
}
