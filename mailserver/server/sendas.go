// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Sending as or on behalf of another mailbox (M8.2d, work item #943): the rule is acl.Service.SendAs (a shared
// mailbox's members, and "p" on a mailbox's Inbox), the submission path asks it through sendAsDelegation and keeps
// the copy of what was sent in that mailbox's Sent folder; an extension asks it through its Host (MaySendAs).

// sendAsDelegation is smtpd.Delegation over the sharing service and the mail store.
type sendAsDelegation struct {
	sharing *acl.Service
	store   *store.Store
	log     *slog.Logger
	now     func() time.Time
}

func newSendAsDelegation(sharing *acl.Service, st *store.Store, log *slog.Logger) *sendAsDelegation {
	return &sendAsDelegation{sharing: sharing, store: st, log: log, now: time.Now}
}

// viewer is the mailbox that logged in, found by its address; a shared mailbox never logs in.
func (d *sendAsDelegation) viewer(acc smtpd.Account) (store.Mailbox, bool) {
	p, ok := d.sharing.Principal(acc.Address)
	if !ok || p.Shared || !strings.EqualFold(p.Address, acc.Address) {
		return store.Mailbox{}, false
	}
	return p.Mailbox, true
}

func (d *sendAsDelegation) MaySendAs(acc smtpd.Account, address string) bool {
	v, ok := d.viewer(acc)
	if !ok {
		return false
	}
	_, ok = d.sharing.SendAs(v, address)
	return ok
}

// KeepSent appends the message, read, to the Sent folder of the mailbox at address. The right was checked when the
// message was taken; it is not asked again, so a copy is never lost to a change between the two.
func (d *sendAsDelegation) KeepSent(acc smtpd.Account, address string, msg []byte) error {
	var h *store.Handle
	err := errors.New("sendas: the mailbox is not known")
	if p, ok := d.sharing.Principal(address); ok && strings.EqualFold(p.Address, address) {
		h, err = d.store.Open(p.Mailbox)
	}
	if err == nil {
		err = errors.New("sendas: the mailbox has no Sent folder")
		for _, f := range h.Folders() {
			if f.Role == "sent" {
				_, err = h.Append(f.ID, bytes.NewReader(msg), d.now(), store.FlagSeen, nil)
				break
			}
		}
	}
	if err != nil {
		d.log.Warn("the copy of a message sent as another mailbox could not be saved", "account", acc.Address, "sent_as", address, "error", err.Error())
	}
	return err
}
