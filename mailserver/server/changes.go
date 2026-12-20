// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// loginForgetter is a login cache of its own outside the control plane's client: JMAP's and each DAV guard's.
type loginForgetter interface {
	ForgetMailbox(store.Mailbox)
	ForgetTenant(tenant string)
	ForgetAll()
}

// feedListeners hands each change of the control plane's feed (#1548) to the login caches outside the client: a
// change to a mailbox drops its logins there, a tenant's change all of the tenant's, a reset everything.
type feedListeners struct {
	logins []loginForgetter
}

func (f *feedListeners) add(l loginForgetter) { f.logins = append(f.logins, l) }

// MailChanged drops what the change names. Only the mailbox kinds and tenant.changed touch logins.
func (f *feedListeners) MailChanged(ch controlplane.Change) {
	switch ch.Kind {
	case controlplane.ChangeMailboxCredentials, controlplane.ChangeMailboxAccess, controlplane.ChangeMailboxChanged,
		controlplane.ChangeMailboxCreated, controlplane.ChangeMailboxDeleted, controlplane.ChangeMailboxRestored:
		for _, l := range f.logins {
			l.ForgetMailbox(ch.Mailbox)
		}
	case controlplane.ChangeTenantChanged:
		for _, l := range f.logins {
			l.ForgetTenant(ch.Tenant)
		}
	case controlplane.ChangeDomainChanged:
		// a domain taken away changes the logins of its mailboxes; which they are is not known here, so all go
		for _, l := range f.logins {
			l.ForgetAll()
		}
	}
}

// MailReset drops every login.
func (f *feedListeners) MailReset() {
	for _, l := range f.logins {
		l.ForgetAll()
	}
}
