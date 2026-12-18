// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package hosttest is a Host for an extension's own tests over the core's real stores (the extension API, package
// ext, #1427 S3): the mail store, the calendars, the address books, the out-of-office reply and the settings
// namespace are the ones mk-mail serves, in a temporary directory, made of the same parts as the daemon's Host
// (package internal/exthost). The rest (logins, the submission path, sending as another mailbox, the directory, the
// mounts) is package exttest's in-memory Host, whose fields set what it answers.
//
// A test that wants to see what the other protocols see of the stores asks JMAP, the core's own JMAP server over the
// same mail store.
package hosttest

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/exttest"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/exthost"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Secret is the core's secret the Host keys the extension's key with, as the daemon does with the service token.
const Secret = "hosttest-service-token-for-tests-only"

// Host is exttest's Host with the core's stores.
type Host struct {
	*exttest.Host
	st    *store.Store
	cals  *caldav.Server
	cards *carddav.Direct
}

var _ ext.Host = (*Host)(nil)

// NewFor is New for the extension e itself: its manifest, and, when it implements ext.Legacy, the settings and the
// key it claims taken over as the daemon takes them (API 1.2).
func NewFor(t testing.TB, e ext.Extension, env map[string]string) *Host {
	t.Helper()
	m := e.Manifest()
	if l, ok := e.(ext.Legacy); ok {
		if err := exthost.UseLegacy(m.Name, l.LegacySettings(), l.LegacyKey()); err != nil {
			t.Fatalf("the legacy claims of %s: %v", m.Name, err)
		}
	}
	return New(t, m, env)
}

// New is a Host for an extension with manifest m and the environment env (full variable names), ready for its Start.
func New(t testing.TB, m ext.Manifest, env map[string]string) *Host {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	st, err := store.New(filepath.Join(dir, "mail"), log)
	if err != nil {
		t.Fatal(err)
	}
	cst, err := caldav.OpenStorage(filepath.Join(dir, "calendars"), log)
	if err != nil {
		t.Fatal(err)
	}
	ccfg := caldav.DefaultConfig()
	ccfg.InsecureHTTP = true
	cals, err := caldav.New(ccfg, noLogins{}, elsewhere{}, cst, log)
	if err != nil {
		t.Fatal(err)
	}
	bst, err := carddav.OpenStorage(filepath.Join(dir, "contacts"), log)
	if err != nil {
		t.Fatal(err)
	}
	cards, err := carddav.NewDirect(bst, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{Host: exttest.NewHost(m, env), st: st, cals: cals, cards: cards}
	h.MailStore = func(mb ext.Mailbox) (ext.Mail, error) { return exthost.Mail(st, mb) }
	h.CalendarStore, _ = exthost.Calendars(cals)
	h.ContactStore, _ = exthost.Contacts(cards)
	h.VacationStore = func(mb ext.Mailbox) (ext.Vacation, error) { return exthost.Vacation(st, mb) }
	h.SettingsStore = func(mb ext.Mailbox, key string) (ext.Setting, error) { return exthost.Settings(st, m.Name, mb, key) }
	if h.KeyBytes, err = exthost.Key(Secret, m.Name); err != nil {
		t.Fatal(err)
	}
	exthost.OnChange(st, cals, cards, h.Changed)
	return h
}

// Watch calls f with the mailbox of every change of the stores, besides the extension's own OnChange: another
// watcher, as JMAP's and IMAP's are in mk-mail.
func (h *Host) Watch(f func(ext.Mailbox)) { exthost.OnChange(h.st, h.cals, h.cards, f) }

// BlobOpens counts the message files the mail store opened, to check what a call reads.
func (h *Host) BlobOpens() int64 { return h.st.BlobOpens() }

// Index puts the newest messages of the mailbox into its word index until it holds n, as the core's indexer would
// in time.
func (h *Host) Index(mb ext.Mailbox, n int) error {
	smb, _ := exthost.Mailbox(mb)
	mh, err := h.st.Open(smb)
	if err != nil {
		return err
	}
	x, err := h.st.OpenSearch(smb)
	if err != nil {
		return err
	}
	live, all := mh.LiveBlobs()
	missing, err := x.Reconcile(live, all)
	if err != nil {
		return err
	}
	for _, blob := range missing[:max(0, min(len(missing), n-len(live)+len(missing)))] {
		if err := x.Index(blob); err != nil {
			return err
		}
	}
	return nil
}

// CoreSetting reads a mailbox setting by the core's own name (such as "vacation"), as the core wrote it.
func (h *Host) CoreSetting(mb ext.Mailbox, name string) ([]byte, error) {
	smb, _ := exthost.Mailbox(mb)
	return h.st.ReadSetting(smb, name)
}

// SetCoreSetting writes a mailbox setting by the core's own name, as the core would have written it: what a mailbox
// held before an extension came, such as an earlier release's document.
func (h *Host) SetCoreSetting(mb ext.Mailbox, name string, data []byte) error {
	smb, _ := exthost.Mailbox(mb)
	return h.st.WriteSetting(smb, name, data)
}

// JMAP is the core's JMAP server over the same mail store, where the username and password open acc.
func (h *Host) JMAP(t testing.TB, username, password string, acc ext.Account) http.Handler {
	t.Helper()
	srv, err := jmapd.New(jmapd.DefaultConfig(), jmapLogins{username, password, acc}, h.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler()
}

// JMAPNotes is the JMAP capability of the notes (the notes are messages in the mail store, package applenote).
const JMAPNotes = jmapd.CapNotes

type jmapLogins struct {
	username, password string
	acc                ext.Account
}

func (l jmapLogins) Authenticate(_ context.Context, username, password string, _ netip.Addr) (jmapd.Account, error) {
	if username != l.username || password != l.password {
		return jmapd.Account{}, jmapd.ErrBadLogin
	}
	smb, _ := exthost.Mailbox(l.acc.Mailbox)
	return jmapd.Account{Address: l.acc.Address, Aliases: l.acc.Aliases, Tenant: l.acc.Tenant, Mailbox: smb}, nil
}

// noLogins: the calendars are reached only through the Host, never over CalDAV.
type noLogins struct{}

func (noLogins) Authenticate(http.ResponseWriter, *http.Request) (caldav.Account, bool) {
	return caldav.Account{}, false
}

// elsewhere: every attendee is on another server, so an invitation is sent, never delivered here.
type elsewhere struct{}

func (elsewhere) Lookup(string) (caldav.Account, caldav.Locality, error) {
	return caldav.Account{}, caldav.Elsewhere, nil
}
