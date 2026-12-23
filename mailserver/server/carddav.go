// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/davauth"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/domainicons"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/addressbooks"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/calendars"
)

// CardDAV in mk-mail (M7.6b, work item #683): the listener behind the proxy for the address books, with the logins
// of CalDAV.
const envCardDAVAddr = "MK_MAIL_CARDDAV_ADDR"

// cardAuth adapts the login guard to the CardDAV server.
type cardAuth struct{ guard *davauth.Guard }

func (a cardAuth) Authenticate(w http.ResponseWriter, r *http.Request) (carddav.Account, bool) {
	acc, ok := a.guard.Login(w, r)
	return carddav.Account{Address: acc.Address, Mailbox: acc.Mailbox}, ok
}

// cardDAVListener is the CardDAV listener, open and ready to serve.
type cardDAVListener struct {
	guard  *davauth.Guard // its logins, which the change feed drops (#1548)
	server *http.Server
	ln     net.Listener
}

// openCardDAV opens the CardDAV listener when MK_MAIL_CARDDAV_ADDR is set (off by default). Like CalDAV's, it is
// plain HTTP for the proxy, which ends TLS on 443 and routes the mail host name's /.well-known/carddav and
// /dav/addressbooks/ here; a request with credentials must say X-Forwarded-Proto: https. The rest of /dav/, the
// root and the principal, stays CalDAV's: one principal for both, whose CARDDAV:addressbook-home-set names the
// account's address book home. So CardDAV needs CalDAV on. The logins are CalDAV's (the mailbox file, or the control
// plane under protocol "caldav"), through a guard of its own. The address books are those the CalDAV listener
// opened (MK_MAIL_CARDDAV_DIR, default <store>/contacts); a storage that cannot be used does not stop the daemon:
// the listener then answers 503.
func openCardDAV(getenv func(string) string, cal *calDAVListener, logins davauth.Checker, log *slog.Logger) (*cardDAVListener, error) {
	addr := getenv(envCardDAVAddr)
	if addr == "" || addr == off {
		return nil, nil
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, fmt.Errorf("%s %q is not host:port or off: %w", envCardDAVAddr, addr, err)
	}
	if cal == nil || logins == nil {
		return nil, fmt.Errorf("CardDAV needs %s on: its principal and logins are CalDAV's", envCalDAVAddr)
	}
	guard, err := davauth.New(davauth.DefaultConfig("Mailkern CardDAV"), logins, log)
	if err != nil {
		return nil, err
	}
	var handler http.Handler
	if cal.cards == nil {
		handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "The address books cannot be used now; try again later.", http.StatusServiceUnavailable)
		})
	} else {
		srv, err := carddav.New(carddav.DefaultConfig(), cardAuth{guard}, cal.cards, log)
		if err != nil {
			return nil, err
		}
		handler = srv.Handler()
	}
	if cal.cal != nil {
		// the principal names the address book home, so a contacts client finds it through discovery
		cal.cal.SetAddressBookHome(carddav.HomeHref)
	}
	l := &cardDAVListener{guard: guard}
	if l.ln, err = net.Listen("tcp", addr); err != nil {
		return nil, fmt.Errorf("cannot listen on %s %q: %w", envCardDAVAddr, addr, err)
	}
	l.server = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: calDAVReadHeaderTimeout,
		ReadTimeout:       calDAVReadTimeout,
		WriteTimeout:      calDAVWriteTimeout,
		IdleTimeout:       calDAVIdleTimeout,
		MaxHeaderBytes:    calDAVMaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	return l, nil
}

// setJMAPContacts gives the JMAP server the address books (JMAP for contacts, RFC 9610; M7.8, work item #463) when
// JMAP is on and the CalDAV listener opened the contacts storage: the same address books CardDAV serves and the
// control plane reads, with CardDAV's limits. Without them, JMAP offers no contacts capability.
func setJMAPContacts(jmap *jmapListener, cal *calDAVListener) error {
	if jmap == nil || cal == nil || cal.cards == nil {
		return nil
	}
	d, err := carddav.NewDirect(cal.cards, carddav.DefaultConfig())
	if err != nil {
		return err
	}
	jmap.server.SetContacts(d)
	return nil
}

// setImportContacts gives the imports the address books, for the contacts an import brings (#1147).
func setImportContacts(imports *migrate.Runner, cal *calDAVListener) error {
	if imports == nil || cal == nil || cal.cards == nil {
		return nil
	}
	d, err := carddav.NewDirect(cal.cards, carddav.DefaultConfig())
	if err != nil {
		return err
	}
	imports.SetAddressBooks(addressbooks.New(d))
	return nil
}

// setImportCalendars gives the imports the calendars, for the events an import brings (#1697).
func setImportCalendars(imports *migrate.Runner, cal *calDAVListener) {
	if imports == nil || cal == nil || cal.cal == nil {
		return
	}
	imports.SetCalendars(calendars.New(cal.cal))
}

// setIconContacts gives the domain icon lookups (#1480) the address books, for the domains of the contacts.
func setIconContacts(icons *domainicons.Runner, cal *calDAVListener) error {
	if icons == nil || cal == nil || cal.cards == nil {
		return nil
	}
	d, err := carddav.NewDirect(cal.cards, carddav.DefaultConfig())
	if err != nil {
		return err
	}
	icons.SetContacts(d)
	return nil
}

// serve serves until ctx ends, then shuts down within calDAVShutdownTimeout. It returns nil after a shutdown
// through ctx.
func (l *cardDAVListener) serve(ctx context.Context) error {
	l.server.BaseContext = func(net.Listener) context.Context { return ctx }
	errc := make(chan error, 1)
	go func() { errc <- l.server.Serve(l.ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), calDAVShutdownTimeout)
		defer cancel()
		_ = l.server.Shutdown(shutdownCtx)
		<-errc
		return nil
	}
}
