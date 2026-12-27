// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/linked"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/graph"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Imports from Microsoft 365 (M8.5 slice I3): the app registered in Microsoft Entra, a public client (no secret). It is
// the default, for a sign-in or an import that names no app of its own (#1094).
const (
	envM365ClientID = "MK_MAIL_M365_CLIENT_ID"
	envM365Tenant   = "MK_MAIL_M365_TENANT"
)

// errNotConfigured is a queued Microsoft 365 import without an app on a mail server that has none.
type errNotConfigured struct{}

func (errNotConfigured) Error() string       { return "imports from Microsoft 365 are not configured here" }
func (errNotConfigured) FatalReason() string { return "source_unavailable" }

// errBadApp is a queued Microsoft 365 import whose app's client id or tenant is not one.
type errBadApp struct{}

func (errBadApp) Error() string       { return "the import's Microsoft 365 app does not read" }
func (errBadApp) FatalReason() string { return "source_unavailable" }

// errBadAccount is a queued IMAP import whose account name does not read.
type errBadAccount struct{}

func (errBadAccount) Error() string       { return "the import's IMAP account does not read" }
func (errBadAccount) FatalReason() string { return "source_unavailable" }

// openImports makes, with the control plane, the import calls on the internal port (the Microsoft 365 sign-in, the
// check of an IMAP account) and the runner of the imports. A Microsoft 365 sign-in or import uses the app it names,
// else the one of MK_MAIL_M365_CLIENT_ID; with neither the sign-in answers 503 not_configured and a queued import
// ends. A client id or tenant in the settings that is not one stops the daemon.
func openImports(getenv func(string) string, client *controlplane.Client, st *store.Store, linkedOpts imap.Options, log *slog.Logger) (http.Handler, *migrate.Runner, error) {
	return openImportsWith(getenv, client, st, graph.Config{}, imap.Options{}, linkedOpts, log)
}

// envLinkedMaxSynced is the most linked accounts synced at once, all mailboxes together (#2240).
const envLinkedMaxSynced = "MK_MAIL_LINKED_MAX_SYNCED"

// linkedMaxSynced reads it: 1 to controlplane.MaxLinkedPull, linked.DefaultMaxWorkers when it is not set. Anything else
// stops the daemon.
func linkedMaxSynced(getenv func(string) string) (int, error) {
	v := strings.TrimSpace(getenv(envLinkedMaxSynced))
	if v == "" {
		return linked.DefaultMaxWorkers, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > controlplane.MaxLinkedPull {
		return 0, fmt.Errorf("%s: a whole number from 1 to %d is needed", envLinkedMaxSynced, controlplane.MaxLinkedPull)
	}
	return n, nil
}

// openLinkedPull makes the linked accounts' pull (#1032) over the control plane, and has the store take each linked
// account's quota from it (the allowance its mailbox's copies share, #1199), every other mailbox's from quotas. nil
// without a store; a bad MK_MAIL_LINKED_MAX_SYNCED is refused either way.
func openLinkedPull(getenv func(string) string, client *controlplane.Client, st *store.Store, quotas store.QuotaSource, opts imap.Options, log *slog.Logger) (*linked.Puller, error) {
	maxSynced, err := linkedMaxSynced(getenv)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, nil
	}
	p, err := linked.NewPuller(controlplane.NewLinkedControl(client), st, log)
	if err != nil {
		return nil, err
	}
	p.MaxWorkers = maxSynced
	p.IMAP, p.SMTP = opts, opts
	st.SetQuotas(linkedQuotas{pull: p, others: quotas})
	return p, nil
}

// linkedQuotas are the store's quotas with the linked accounts': a linked account's from the pull's list.
type linkedQuotas struct {
	pull   *linked.Puller
	others store.QuotaSource
}

func (q linkedQuotas) Quota(mb store.Mailbox) store.Quota {
	if v, ok := q.pull.Quota(mb); ok {
		return v
	}
	if q.others == nil {
		return store.Quota{}
	}
	return q.others.Quota(mb)
}

// linkedMail is the pull's list in jmapd's terms: the linked accounts' mail accounts of a mailbox.
type linkedMail struct{ pull *linked.Puller }

func (l linkedMail) Of(owner store.Mailbox) []jmapd.LinkedMailAccount {
	var out []jmapd.LinkedMailAccount
	for _, a := range l.pull.Of(owner) {
		out = append(out, jmapd.LinkedMailAccount{ID: a.ID, Store: a.Store, Address: a.Address, Name: a.Name, Active: a.Active && a.SMTP.Host != ""})
	}
	return out
}

// SendLinked sends a message as a linked account, through its own SMTP server (#1033).
func (l linkedMail) SendLinked(ctx context.Context, owner store.Mailbox, id string, rcpts []string, msg []byte) (bool, error) {
	copied, err := l.pull.Send(ctx, owner, id, rcpts, msg)
	var refused *linked.SendRefusal
	switch {
	case errors.As(err, &refused):
		return false, &jmapd.SubmitRefusal{Recipients: refused.Recipients, Reply: refused.Reply, Code: refused.Code, Temporary: refused.Code < 500}
	case errors.Is(err, linked.ErrUnsure):
		return false, jmapd.ErrLinkedUnsure
	}
	return copied, err
}

// openImportsWith is openImports with Microsoft's addresses in m365 and the IMAP source's options (tests).
// linkedOpts are those of the linked accounts' test.
func openImportsWith(getenv func(string) string, client *controlplane.Client, st *store.Store, m365 graph.Config, imapOpts, linkedOpts imap.Options, log *slog.Logger) (http.Handler, *migrate.Runner, error) {
	m365.ClientID, m365.Tenant = getenv(envM365ClientID), getenv(envM365Tenant)
	mux := http.NewServeMux()
	mux.Handle("/internal/v1/imports/microsoft365/", graph.Handler(m365, getenv(envServiceToken), log))
	mux.Handle(imap.CheckPath, imap.Handler(getenv(envServiceToken), imapOpts, log))
	mux.Handle(linked.CheckPath, linked.Handler(getenv(envServiceToken), linkedOpts, log)) // the linked accounts' test (#1031)
	if m365.ClientID == "" {
		log.Info("no default app for imports from Microsoft 365: only those that name their own run", "setting", envM365ClientID)
	} else {
		checked, err := m365.Check()
		if err != nil {
			return nil, nil, fmt.Errorf("%s, %s: %w", envM365ClientID, envM365Tenant, err)
		}
		log.Info("imports from Microsoft 365 have a default app", "tenant", checked.Tenant)
	}
	if st == nil {
		return mux, nil, nil // no store: nothing to import into; the start says why
	}
	engine, err := migrate.New(st, controlplane.NewImportReporter(client), log)
	if err != nil {
		return nil, nil, err
	}
	queue := controlplane.NewImportQueue(client)
	open := func(ctx context.Context, q migrate.Queued) (migrate.Source, error) {
		switch q.Source {
		case controlplane.SourceIMAP:
			acct, err := imap.ParseName(q.Account)
			if err != nil {
				return nil, errBadAccount{}
			}
			if acct.Password, err = queue.Token(ctx, q.ID); err != nil {
				return nil, err
			}
			return imap.New(acct, imapOpts)
		case controlplane.SourceMicrosoft365:
			cfg := m365
			if q.App != nil {
				var err error
				if cfg, err = m365.WithApp(q.App.ClientID, q.App.Tenant); err != nil {
					return nil, errBadApp{}
				}
			} else if cfg.ClientID == "" {
				return nil, errNotConfigured{}
			}
			cfg.Archive = q.Archive   // the Online Archive too, and the scope that finds it (#1116)
			cfg.Contacts = q.Contacts // the contacts too, and the scope that reads them (#1147)
			cfg.Calendar = q.Calendar // the calendars too, and the scope that reads them (#1697)
			cfg.Notes = q.Notes       // the notes too, and the scope that reads them (#1697)
			// the shared mailbox to read, and the scope that reads it (#1855)
			cfg.Mailbox = q.SharedMailbox
			token, err := queue.Token(ctx, q.ID)
			if err != nil {
				return nil, err
			}
			tokens, err := graph.NewTokens(cfg, token)
			if err != nil {
				return nil, err
			}
			return graph.New(cfg, tokens)
		}
		return nil, errors.New("imports: a source this mail server does not know")
	}
	runner, err := migrate.NewRunner(engine, queue, open, log)
	if err != nil {
		return nil, nil, err
	}
	return mux, runner, nil
}
