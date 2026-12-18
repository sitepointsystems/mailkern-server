// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Sending from a linked account (work item #1033, slice L3; mkclient's docs/LINKED-ACCOUNTS.md).
//
//   - Each active linked account of the session's mailbox is one more Identity, in the list of its own addresses: its
//     id is "l" and a digest of the account's id, its email the linked address, its name the account's display name
//     until the person sets another. A paused account has none. The list is read again at every method call, and the
//     Identity state changes with it, so an account added, paused, resumed or removed shows at once.
//   - EmailSubmission with such an Identity goes to the LinkedSender, which sends it through the account's own SMTP
//     server, and never to the Submitter (this installation's own sending). The Email's From must be the linked
//     address alone, a Sender absent or the same, and MAIL FROM is that address.
//   - The submission is created only once that server has taken the message; everything else is notCreated, so the
//     draft stays where it is. The LinkedSender puts the message into the linked account's Sent. When it could not,
//     an onSuccessDestroyEmail of the draft is not carried out (notDestroyed), so the message is never in no folder.
//   - An address the account owns itself (its own or an alias) keeps its own Identity; one that is a linked account and
//     a mailbox it may send as too is the linked account's.

// LinkedSender sends a message as a linked account of owner, through the account's own SMTP server. A *SubmitRefusal
// is a message that server refused, or an account that cannot send now; ErrLinkedUnsure one that may be sent or not;
// any other error means nothing was sent and it may be tried again. copied is whether the sent message is in the
// account's Sent folder.
type LinkedSender interface {
	SendLinked(ctx context.Context, owner store.Mailbox, id string, rcpts []string, msg []byte) (copied bool, err error)
}

// ErrLinkedUnsure is a message handed to the linked account's server whose answer never came.
var ErrLinkedUnsure = errors.New("jmapd: the linked account's server did not answer for the message")

// SetLinkedSender lets a mailbox send as its linked accounts; without it they have no Identity. Call it before the
// server serves.
func (s *Server) SetLinkedSender(l LinkedSender) { s.linkedSender = l }

// LinkedAccountsChanged wakes the open pages of a mailbox whose linked accounts changed: its Identity state is new.
func (s *Server) LinkedAccountsChanged(owner store.Mailbox) { s.hub.signal(owner) }

// linkedIdentities are the Identities of the session's active linked accounts, by address, each address once.
func (s *Server) linkedIdentities(acc Account) []accountIdentity {
	if s.linkedSender == nil {
		return nil
	}
	var out []accountIdentity
	for _, l := range s.linkedMailAccounts(acc) {
		if !l.Active || acc.owns(l.Address) ||
			slices.ContainsFunc(out, func(i accountIdentity) bool { return strings.EqualFold(i.email, l.Address) }) {
			continue
		}
		sum := sha256.Sum256([]byte(l.ID))
		out = append(out, accountIdentity{id: "l" + hex.EncodeToString(sum[:8]), email: l.Address, name: l.Name, linked: l.ID})
	}
	slices.SortFunc(out, func(a, b accountIdentity) int { return strings.Compare(a.email, b.email) })
	return out
}

// linkedIdentityState is what the linked accounts' Identities add to the Identity state, "" without any.
func (s *Server) linkedIdentityState(acc Account) string {
	list := s.linkedIdentities(acc)
	if len(list) == 0 {
		return ""
	}
	h := sha256.New()
	for _, i := range list {
		h.Write([]byte(i.id + "\n" + i.email + "\n" + i.name + "\n"))
	}
	return "-l" + hex.EncodeToString(h.Sum(nil)[:8])
}

// sendLinked sends a message as a linked account: the submission's fields that tell of it, or why it was not sent.
func (c *call) sendLinked(ctx context.Context, identity accountIdentity, rcpts []string, data []byte) (kept bool, status map[string]deliveryStatus, se *setError) {
	copied, err := c.srv.linkedSender.SendLinked(ctx, c.account.Mailbox, identity.linked, rcpts, data)
	var refused *SubmitRefusal
	switch {
	case errors.As(err, &refused):
		return false, nil, refusalError(refused)
	case errors.Is(err, ErrLinkedUnsure):
		c.srv.log.Warn("jmap linked submission not answered", "account", accountID(c.account.Mailbox), "linked_account", identity.linked)
		return false, nil, &setError{Type: "serverFail", Description: "The connection to the linked account's server ended before it answered. The message may have been sent: look in that account's Sent folder before you send it again."}
	case err != nil:
		c.srv.log.Warn("jmap linked submission failed", "account", accountID(c.account.Mailbox), "linked_account", identity.linked, "error", err.Error())
		return false, nil, &setError{Type: "serverUnavailable", Description: "The linked account's server cannot be reached now; nothing was sent. Try again later."}
	}
	c.srv.log.Info("jmap linked submission sent", "account", accountID(c.account.Mailbox), "linked_account", identity.linked, "recipients", len(rcpts), "copied", copied)
	status = map[string]deliveryStatus{}
	for _, r := range rcpts {
		status[r] = deliveryStatus{SMTPReply: "250 2.0.0 Ok: taken by the linked account's server", Delivered: "queued", Displayed: "unknown"}
	}
	return copied, status, nil
}

// linkedSendTimeout leaves the sender, which ends by itself before, its whole time.
const linkedSendTimeout = submitTimeout + 10*time.Second
