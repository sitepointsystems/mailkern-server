// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"slices"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The linked accounts' mail (work item #1032, slice L2; mkclient's docs/LINKED-ACCOUNTS.md). Each linked account of
// the session's mailbox has its mail pulled into a store mailbox of its own (package linked), and the session serves
// it as an account of its own:
//
//   - its id is the store mailbox's accountId, its name the linked address, isPersonal true, and its
//     accountCapabilities hold the mail capability and urn:mailkern:params:jmap:linkedaccount {linkedAccountId}.
//     It has no submission capability: sending as it goes through its Identity in the own account (linkedsend.go).
//   - Every Mailbox, Email and Thread method, upload, download, Blob/copy and Email/copy take that accountId, with
//     every right on every folder: it is the person's own mail. A change made here is written back by the pull (#1033).
//   - The event source watches it, so a pulled message is pushed to an open page.
//   - Only the mailbox that linked the account sees it; any other session gets accountNotFound, as for an account
//     that does not exist.

// CapLinkedAccount is the account capability of a linked account's mail account.
const CapLinkedAccount = "urn:mailkern:params:jmap:linkedaccount"

// LinkedMail is where the session finds its mailbox's linked accounts' mail: the pull, adapted by the daemon.
type LinkedMail interface {
	// Of lists the linked accounts of a mailbox, as last known.
	Of(owner store.Mailbox) []LinkedMailAccount
}

// LinkedMailAccount is one linked account's mail account.
type LinkedMailAccount struct {
	// ID is the control plane's id of the linked account (lnk_...).
	ID string
	// Store is the store mailbox its mail is kept in; Address the linked address.
	Store   store.Mailbox
	Address string
	// Name is the display name of mail sent from it, "" for none; Active is false for a paused account.
	Name   string
	Active bool
}

// SetLinkedMail serves the linked accounts' mail (#1032). Call it before Handler.
func (s *Server) SetLinkedMail(l LinkedMail) { s.linkedMail = l }

// linkedMailAccounts are the session's linked accounts' mail accounts, in the order listed, each store once.
func (s *Server) linkedMailAccounts(acc Account) []LinkedMailAccount {
	if s.linkedMail == nil || s.store == nil {
		return nil
	}
	var out []LinkedMailAccount
	for _, l := range s.linkedMail.Of(acc.Mailbox) {
		if !l.Store.Valid() || l.Store == acc.Mailbox || l.Store.Tenant != acc.Mailbox.Tenant ||
			slices.ContainsFunc(out, func(o LinkedMailAccount) bool { return o.Store == l.Store }) {
			continue
		}
		out = append(out, l)
	}
	return out
}

// linkedAccount resolves a linked account's accountId for the session: nil when it is not one of its mailbox's.
func (s *Server) linkedAccount(acc Account, id string) *mailAcct {
	for _, l := range s.linkedMailAccounts(acc) {
		if accountID(l.Store) != id {
			continue
		}
		h, err := s.store.Open(l.Store)
		if err != nil {
			s.log.Error("jmap linked account cannot be opened", "account", acc.Address, "linked_account", l.ID, "error", err.Error())
			return nil
		}
		return &mailAcct{id: id, h: h, linked: l.ID}
	}
	return nil
}

// linkedInfo is a linked account as the session resource lists it.
func (s *Server) linkedInfo(l LinkedMailAccount) accountInfo {
	return accountInfo{Name: l.Address, IsPersonal: true, AccountCapabilities: map[string]any{
		CapMail:          s.mailCapability(),
		CapLinkedAccount: map[string]any{"linkedAccountId": l.ID},
		CapSubscriptions: map[string]any{},
	}}
}
