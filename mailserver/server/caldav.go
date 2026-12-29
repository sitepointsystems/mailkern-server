// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/davauth"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/delivery"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/directory"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/discovery"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/domainicons"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/erasure"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/pim"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/profilesign"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/usage"
)

// CalDAV in mk-mail (M7.5c, work item #657): the listener behind the proxy, its logins, the directory of calendar
// users, invitations by mail out through the submission path and in from the delivery.
const (
	envCalDAVAddr = "MK_MAIL_CALDAV_ADDR"
	envCalDAVDir  = "MK_MAIL_CALDAV_DIR"
	// envCardDAVDir is where the address books are kept, default contacts/ under the store's root (M7.7).
	envCardDAVDir = "MK_MAIL_CARDDAV_DIR"
)

// The CalDAV listener's HTTP limits: JMAP's, with more time to write, as a calendar's REPORT is streamed.
const (
	calDAVReadHeaderTimeout = 10 * time.Second
	calDAVReadTimeout       = time.Minute
	calDAVWriteTimeout      = 2 * time.Minute
	calDAVIdleTimeout       = 2 * time.Minute
	calDAVMaxHeaderBytes    = 16 << 10
	calDAVShutdownTimeout   = 10 * time.Second
	// calDAVLookupTimeout bounds one calendar user lookup, and calDAVSubmitTimeout one invitation handed to the
	// submission path.
	calDAVLookupTimeout = 10 * time.Second
	calDAVSubmitTimeout = time.Minute
)

// fileDAVLogins checks CalDAV logins against the mailbox file.
type fileDAVLogins struct{ dir *directory.Directory }

func (f fileDAVLogins) Check(_ context.Context, username, password string, _ netip.Addr) (davauth.Account, error) {
	mb, ok := f.dir.Authenticate(username, password)
	if !ok {
		return davauth.Account{}, davauth.ErrBadLogin
	}
	return davauth.Account{Address: strings.ToLower(username), Tenant: mb.Tenant, Mailbox: mb}, nil
}

// controlPlaneDAVLogins checks CalDAV logins with the control plane's /internal/v1/auth, protocol "caldav", so a
// mailbox with CalDAV turned off is refused (the answer to question 751: a protocol of its own). CardDAV's logins
// (#683) are checked the same way under the same protocol: the principal both find their homes through is the
// CalDAV server's, so a mailbox whose CalDAV is off could not discover its address books anyway.
type controlPlaneDAVLogins struct{ client *controlplane.Client }

func (c controlPlaneDAVLogins) Check(ctx context.Context, username, password string, remote netip.Addr) (davauth.Account, error) {
	ip := ""
	if remote.IsValid() {
		ip = remote.String()
	}
	m, err := c.client.Auth(ctx, username, password, "caldav", ip)
	var refused *controlplane.Refused
	switch {
	case err == nil && m.Paused:
		return davauth.Account{}, &davauth.Refused{Reason: "mailbox_paused"}
	case err == nil:
		return davauth.Account{Address: m.Address, Aliases: m.Aliases, Tenant: m.TenantID, Mailbox: m.Store}, nil
	case errors.Is(err, controlplane.ErrBadLogin):
		return davauth.Account{}, davauth.ErrBadLogin
	case errors.As(err, &refused):
		return davauth.Account{}, &davauth.Refused{Reason: refused.Code}
	default:
		return davauth.Account{}, davauth.ErrUnavailable
	}
}

// calAuth adapts the login guard to the CalDAV server.
type calAuth struct{ guard *davauth.Guard }

func (a calAuth) Authenticate(w http.ResponseWriter, r *http.Request) (caldav.Account, bool) {
	acc, ok := a.guard.Login(w, r)
	return caldav.Account{Address: acc.Address, Aliases: acc.Aliases, Mailbox: acc.Mailbox}, ok
}

// calDirectory finds calendar users through the map of mailboxes SMTP uses (the mailbox file or the control
// plane): an address SMTP accepts is a mailbox here, one it calls unknown is a user that does not exist, one of
// another domain lives elsewhere, and one that cannot be looked up now is an error.
type calDirectory struct{ dir delivery.Directory }

func (d calDirectory) Lookup(address string) (caldav.Account, caldav.Locality, error) {
	address = strings.ToLower(address)
	local, domain, ok := strings.Cut(address, "@")
	if !ok || local == "" || domain == "" || strings.ContainsAny(domain, "@[]") {
		return caldav.Account{}, caldav.Elsewhere, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), calDAVLookupTimeout)
	defer cancel()
	switch d.dir.Lookup(ctx, smtpd.Path{Local: local, Domain: domain}) {
	case smtpd.RecipientAccept:
		mb, ok := d.dir.Resolve(address)
		if !ok {
			return caldav.Account{}, caldav.Elsewhere, errors.New("a mailbox of this server could not be resolved now")
		}
		return caldav.Account{Address: address, Mailbox: mb}, caldav.Here, nil
	case smtpd.RecipientUnknown:
		return caldav.Account{}, caldav.NoSuchUser, nil
	case smtpd.RecipientNotLocal:
		return caldav.Account{}, caldav.Elsewhere, nil
	default:
		return caldav.Account{}, caldav.Elsewhere, errors.New("the calendar user cannot be looked up now")
	}
}

// calMailer sends the scheduling messages for other servers and tenants (iMIP) down the submission path, as JMAP's
// EmailSubmission does: signed, limited and traced as any mail the account sends. Without the control plane there
// is no outbound path, and a message for another server is refused (the attendee's SCHEDULE-STATUS says 5.1).
type calMailer struct{ srv *smtpd.Server }

func (m calMailer) HandITIP(from caldav.Account, sender, to string, mail []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), calDAVSubmitTimeout)
	defer cancel()
	aliases := make([]string, len(from.Aliases))
	for i, a := range from.Aliases {
		aliases[i] = strings.ToLower(a)
	}
	// sender is the account's address or one of its aliases (a reply goes from the alias the invitation named); the
	// submission checks it as it checks any envelope sender.
	_, err := m.srv.Submit(ctx, smtpd.Submission{
		Account: smtpd.Account{Address: strings.ToLower(from.Address), Aliases: aliases, Tenant: from.Mailbox.Tenant},
		From:    strings.ToLower(sender), To: []string{strings.ToLower(to)}, Message: mail,
	})
	return err
}

// calInvitations gives the invitations the delivery finds in Inbox mail to the CalDAV server, which places them in
// the recipient's calendar (iMIP in, M7.5b). What it did is logged with the message's trace id; the mail stays in
// the Inbox whatever the outcome.
type calInvitations struct {
	srv *caldav.Server
	// own gives the addresses of the mailbox a recipient delivers into, its own first; false when they cannot be told
	// now (#2509).
	own func(recipient string) ([]string, bool)
	log *slog.Logger
}

func (c calInvitations) Offer(inv delivery.Invitation) {
	in := caldav.Incoming{
		Recipient: caldav.Account{Address: inv.Recipient, Mailbox: inv.Mailbox},
		Partial:   true, Message: inv.Message, Trust: inv.Trust,
	}
	if own, ok := c.own(inv.Recipient); ok && len(own) > 0 {
		in.Recipient.Address, in.Recipient.Aliases = own[0], append(slices.Clone(own[1:]), inv.Recipient)
		in.Partial = false
	}
	out, err := c.srv.ReceiveMail(in)
	attrs := []any{"trace_id", inv.TraceID, "tenant", inv.Mailbox.Tenant, "mailbox", inv.Mailbox.ID}
	if err != nil {
		c.log.Error("a calendar invitation by mail could not be placed", append(attrs, "error", err.Error())...)
		return
	}
	c.log.Info("a calendar invitation by mail", append(attrs, "method", inv.Message.Method, "outcome", string(out))...)
}

// calDAVListener is the CalDAV listener, open and ready to serve.
type calDAVListener struct {
	guard  *davauth.Guard // its logins, which the change feed drops (#1548)
	server *http.Server
	ln     net.Listener
	// cal is the CalDAV server; nil when the calendar storage cannot be used, and then every request is 503.
	cal *caldav.Server
	// contacts reads the address books for the control plane (M7.7); nil when their storage cannot be used.
	contacts *carddav.Contacts
	// cards is the address book storage contacts reads, which the CardDAV listener serves (#683); nil as contacts.
	cards *carddav.Storage
	// calStore is the calendar storage cal serves; nil as cal. An erasure removes accounts from both (#1546).
	calStore *caldav.Storage
}

// accountStorages are the calendar and contacts storages an erasure removes a mailbox's or a tenant's accounts
// from (#1546, #1569); either is nil when it is not open.
func (l *calDAVListener) accountStorages() (store.AccountStorage, store.AccountStorage) {
	var cals, cards store.AccountStorage // a nil *Storage would be a non-nil interface
	if l != nil && l.calStore != nil {
		cals = l.calStore
	}
	if l != nil && l.cards != nil {
		cards = l.cards
	}
	return cals, cards
}

// The calendar and contacts stores import files too (M8.6, #471): pim finds that out at run time, so a type that
// lost a method would answer 503 instead of failing to build. These lines make it fail to build.
var (
	_ pim.CalendarImporter = (*caldav.Server)(nil)
	_ pim.ContactImporter  = (*carddav.Contacts)(nil)
	_ pim.Todos            = (*caldav.Server)(nil) // the todos too (#1080)
	_ pim.CopyRules        = (*caldav.Server)(nil) // the copy rules (#1144 S2)
)

// pimAPI is the internal API for the mailboxes' calendars, contacts and notes (M7.7 and #741, package pim), mounted
// on the internal port next to the quarantine's when the control plane is used (it holds the service token).
// Without the CalDAV listener the calendar and contact calls answer 503: no calendar program can have made
// calendars then. The notes are the mail store's Notes folders, read whether or not JMAP is on; without the store
// (st nil) their calls answer 503.
func pimAPI(l *calDAVListener, st *store.Store, token string, log *slog.Logger) http.Handler {
	var cal pim.Calendars // a nil *caldav.Server would be a non-nil interface
	var con pim.Contacts
	var notes pim.Notes
	if l != nil && l.cal != nil {
		cal = l.cal
	}
	if l != nil && l.contacts != nil {
		con = l.contacts
	}
	if st != nil {
		if n, err := jmapd.NewNotes(st, log); err == nil {
			notes = n
		}
	}
	return pim.Handler(cal, con, notes, token, log)
}

// internalAPI is what the internal port serves under /internal/v1/: the quarantine's calls, the calendars',
// contacts' and notes', eDiscovery's search and export (M8.4), and the signing of a set-up profile with the mail host's certificate (#728, profiles.go; a
// nil signing answers 503). nil without the control plane, which is the only caller and the holder of the token.
// exts serves the extensions' list and their internal calls (#1427 S2, extensions.go), and the paths an extension
// took over from the core (legacyInternal).
func internalAPI(held http.Handler, l *calDAVListener, st *store.Store, icons *domainicons.Runner, eraser *erasure.Eraser, signing profilesign.Certificate, signIn, exts http.Handler, token string, log *slog.Logger) http.Handler {
	if held == nil {
		return nil
	}
	mux := http.NewServeMux()
	erase := erasure.Handler(eraser, token, log) // an erased mailbox's or tenant's mail (#1546, #1570)
	mux.Handle(erasure.Path, erase)
	mux.Handle(erasure.Path+"/", erase)
	mux.Handle("/internal/v1/quarantine/", held)
	mux.Handle(extListPath, exts)
	mux.Handle(extInternalPrefix, exts)
	if signIn != nil {
		mux.Handle("/internal/v1/imports/", signIn)         // the Microsoft 365 sign-in and the IMAP check (M8.5)
		mux.Handle("/internal/v1/linked-accounts/", signIn) // the connection test of a linked account (#1031)
	}
	p := pimAPI(l, st, token, log)
	mux.Handle("/internal/v1/calendars/", p)
	mux.Handle("/internal/v1/contacts/", p)
	mux.Handle("/internal/v1/notes/", p)
	mux.Handle("/internal/v1/todos/", p)
	mux.Handle("/internal/v1/todo-comments/", p)
	mux.Handle("/internal/v1/discovery/", discovery.Handler(st, token, log)) // eDiscovery across a tenant (M8.4)
	// a nil *store.Store would be a non-nil interface
	var used usage.Store
	if st != nil {
		used = st
	}
	mux.Handle(usage.Path, usage.Handler(used, token, log)) // what the mailboxes hold, for their quota use (#945)
	var tenantUsed usage.TenantStore
	if st != nil {
		tenantUsed = st
	}
	mux.Handle(usage.TenantPath, usage.TenantHandler(tenantUsed, token, log)) // a tenant's total, for its cap (#1550)
	var rm domainicons.Remover                                                // a nil *Runner would be a non-nil interface
	if icons != nil {
		rm = icons
	}
	mux.Handle(domainicons.RemovePath, domainicons.Handler(rm, token, log)) // Remove icons (#1495)
	mux.Handle(profilesign.Path, profilesign.Handler(signing, token, time.Now, log))
	return mux
}

// setJMAPCalendars gives the JMAP server the calendars (JMAP for calendars, draft-ietf-jmap-calendars; M7.9, work
// item #464) when JMAP is on and the CalDAV listener opened its storage: the same calendars CalDAV serves, written
// through CalDAV's own checks, limits and scheduling. Without them, JMAP offers no calendars capability.
func setJMAPCalendars(jmap *jmapListener, cal *calDAVListener) {
	if jmap == nil || cal == nil || cal.cal == nil {
		return
	}
	jmap.server.SetCalendars(cal.cal)
}

// openCalDAV opens the CalDAV listener when MK_MAIL_CALDAV_ADDR is set (off by default). Like JMAP's, it is plain
// HTTP for the proxy, which ends TLS on 443 and routes the mail host name's /.well-known/caldav and /dav/ here; a
// request with credentials must say X-Forwarded-Proto: https. It needs the logins (the mailbox file or the control
// plane) and SMTP on, for the directory and the submission path. The calendars are kept under the store's root,
// in calendars/ (MK_MAIL_CALDAV_DIR changes it); a storage that cannot be used does not stop the daemon: the
// listener then answers 503 and the start line says so.
func openCalDAV(getenv func(string) string, logins davauth.Checker, dir caldav.Directory, log *slog.Logger) (*calDAVListener, error) {
	addr := getenv(envCalDAVAddr)
	if addr == "" || addr == off {
		return nil, nil
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, fmt.Errorf("%s %q is not host:port or off: %w", envCalDAVAddr, addr, err)
	}
	if logins == nil || dir == nil {
		return nil, fmt.Errorf("CalDAV needs SMTP on and %s or %s for its logins", envMailboxes, envControlPlane)
	}
	root := setting("", getenv(envCalDAVDir), filepath.Join(setting("", getenv(envStoreDir), store.DefaultRoot), "calendars"))
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, fmt.Errorf("%s %q must be a clean absolute path", envCalDAVDir, root)
	}
	guard, err := davauth.New(davauth.DefaultConfig("Mailkern CalDAV"), logins, log)
	if err != nil {
		return nil, err
	}
	l := &calDAVListener{guard: guard}
	var handler http.Handler
	if st, err := caldav.OpenStorage(root, log); err != nil {
		log.Error("the calendar storage is unavailable; CalDAV answers 503", "dir", root, "error", err.Error())
		handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "The calendars cannot be used now; try again later.", http.StatusServiceUnavailable)
		})
	} else {
		if l.cal, err = caldav.New(caldav.DefaultConfig(), calAuth{guard}, dir, st, log); err != nil {
			return nil, err
		}
		l.calStore = st
		handler = l.cal.Handler()
	}
	// The address books, read by the control plane (M7.7) and served by the CardDAV listener when it is on (#683).
	croot := setting("", getenv(envCardDAVDir), filepath.Join(setting("", getenv(envStoreDir), store.DefaultRoot), "contacts"))
	if !filepath.IsAbs(croot) || filepath.Clean(croot) != croot || croot == root {
		return nil, fmt.Errorf("%s %q must be a clean absolute path, not the calendars'", envCardDAVDir, croot)
	}
	if cst, err := carddav.OpenStorage(croot, log); err != nil {
		log.Error("the contacts storage is unavailable; the control plane cannot read contacts and CardDAV answers 503", "dir", croot, "error", err.Error())
	} else if l.contacts, err = carddav.NewContacts(cst, carddav.DefaultConfig()); err != nil {
		return nil, err
	} else {
		l.cards = cst
	}
	if l.ln, err = net.Listen("tcp", addr); err != nil {
		return nil, fmt.Errorf("cannot listen on %s %q: %w", envCalDAVAddr, addr, err)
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

// serve serves until ctx ends, then shuts down within calDAVShutdownTimeout. It returns nil after a shutdown
// through ctx.
func (l *calDAVListener) serve(ctx context.Context) error {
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
