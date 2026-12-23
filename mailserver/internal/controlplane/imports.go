// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The import engine's reports (M8.5 slice I2, POST /internal/v1/mailbox-imports/{id}/progress): an import's counts
// and state, and the control plane's answer whether to go on.

// ErrUnknownImport is a report about an import the control plane does not know (any more).
var ErrUnknownImport = errors.New("controlplane: no such import")

var importIDForm = regexp.MustCompile(`^mim_[0-9A-Z]{26}$`)

// ImportReporter reports the engine's progress to the control plane: it is the engine's migrate.Reporter.
type ImportReporter struct{ client *Client }

// NewImportReporter is the engine's reporter over c.
func NewImportReporter(c *Client) *ImportReporter { return &ImportReporter{client: c} }

type wireImportProgress struct {
	State        string  `json:"state"`
	Reason       *string `json:"reason"`
	FoldersTotal int     `json:"folders_total"`
	FoldersDone  int     `json:"folders_done"`
	Messages     int64   `json:"messages"`
	Bytes        int64   `json:"bytes"`
	Errors       int     `json:"errors"`
	LastError    *string `json:"last_error"`
	// Contacts is sent only for an import that brings contacts (#1147), which only a control plane that knows it
	// queues.
	Contacts *wireContactCounts `json:"contacts,omitempty"`
	// Calendar is sent only for an import that brings the calendars (#1697), as Contacts is.
	Calendar *wireCalendarCounts `json:"calendar,omitempty"`
	// Notes is sent only for an import that brings the notes (#1697), as Contacts is.
	Notes *wireNoteCounts `json:"notes,omitempty"`
	// ArchiveMessages are the messages, of those in Messages, that came from the Online Archive (#1117); sent only
	// once one did, which only an import the control plane queued with "archive" brings.
	ArchiveMessages *int64 `json:"archive_messages,omitempty"`
}

type wireContactCounts struct {
	Imported int64 `json:"imported"`
	LeftOut  int64 `json:"left_out"`
}

// wireCalendarCounts are the events in the calendars and those left out, a series as one: why (reasons), what the ones
// in the calendars lost (lost), and the source's calendars not brought (skipped_calendars), each by name and only when
// there are any.
type wireCalendarCounts struct {
	Imported int64            `json:"imported"`
	LeftOut  int64            `json:"left_out"`
	Reasons  map[string]int64 `json:"reasons,omitempty"`
	Lost     map[string]int64 `json:"lost,omitempty"`
	Skipped  map[string]int64 `json:"skipped_calendars,omitempty"`
}

// wireNoteCounts are the notes in the Notes folder and those left out: why (reasons), what the ones in the folder lost
// (lost), and the source's mail folders left out for the notes (skipped_folders), as wireCalendarCounts has them.
type wireNoteCounts struct {
	Imported int64            `json:"imported"`
	LeftOut  int64            `json:"left_out"`
	Reasons  map[string]int64 `json:"reasons,omitempty"`
	Lost     map[string]int64 `json:"lost,omitempty"`
	Skipped  map[string]int64 `json:"skipped_folders,omitempty"`
}

// ImportAnswer is the control plane's answer to a report.
type ImportAnswer struct {
	State, Reason string
	GoOn          bool
}

var importStates = map[string]bool{"waiting_for_sign_in": true, "queued": true, "running": true, "paused": true, "finished": true, "cancelled": true, "failed": true}

// Report sends one report; goOn is the control plane's go_on.
func (r *ImportReporter) Report(ctx context.Context, importID string, p migrate.Progress) (bool, error) {
	a, err := r.client.ImportProgress(ctx, importID, p)
	return a.GoOn, err
}

// ImportProgress sends an import's progress and reads the answer. An unknown import is ErrUnknownImport.
func (c *Client) ImportProgress(ctx context.Context, importID string, p migrate.Progress) (ImportAnswer, error) {
	if !importIDForm.MatchString(importID) {
		return ImportAnswer{}, errors.New("controlplane: a bad import id")
	}
	w := wireImportProgress{
		State: p.State, FoldersTotal: max(p.FoldersTotal, 0), FoldersDone: max(p.FoldersDone, 0),
		Messages: max(p.Messages, 0), Bytes: max(p.Bytes, 0), Errors: max(p.Errors, 0),
	}
	if p.Reason != "" {
		w.Reason = &p.Reason
	}
	if p.Contacts != nil {
		w.Contacts = &wireContactCounts{Imported: max(p.Contacts.Imported, 0), LeftOut: max(p.Contacts.LeftOut, 0)}
	}
	if c := p.Calendar; c != nil {
		w.Calendar = &wireCalendarCounts{Imported: max(c.Imported, 0), LeftOut: max(c.LeftOut, 0), Reasons: c.Reasons, Lost: c.Lost, Skipped: c.Skipped}
	}
	if c := p.Notes; c != nil {
		w.Notes = &wireNoteCounts{Imported: max(c.Imported, 0), LeftOut: max(c.LeftOut, 0), Reasons: c.Reasons, Lost: c.Lost, Skipped: c.Skipped}
	}
	if n := p.PartMessages; n > 0 { // the Online Archive is the one part besides the mailbox
		w.ArchiveMessages = &n
	}
	if p.LastError != "" {
		last := p.LastError
		if len(last) > 255 {
			last = last[:255]
		}
		w.LastError = &last
	}
	body, err := json.Marshal(w)
	if err != nil {
		return ImportAnswer{}, err
	}
	status, data, err := c.do(ctx, http.MethodPost, "/internal/v1/mailbox-imports/"+importID+"/progress", body)
	switch {
	case err != nil:
		return ImportAnswer{}, err
	case status == http.StatusNotFound:
		return ImportAnswer{}, problemError(data, map[string]error{"not_found": ErrUnknownImport})
	case status != http.StatusOK:
		return ImportAnswer{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeImportAnswer(data)
}

// DecodeImportAnswer reads and checks the answer to a report.
func DecodeImportAnswer(data []byte) (ImportAnswer, error) {
	var w struct {
		State       string          `json:"state"`
		StateReason json.RawMessage `json:"state_reason"`
		GoOn        *bool           `json:"go_on"`
	}
	if err := decodeStrict(data, &w); err != nil {
		return ImportAnswer{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var reason *string
	if len(w.StateReason) == 0 || json.Unmarshal(w.StateReason, &reason) != nil {
		return ImportAnswer{}, fmt.Errorf("%w: missing fields", ErrUnavailable)
	}
	if !importStates[w.State] || w.GoOn == nil || reason != nil && (len(*reason) > 64 || !printable(*reason)) {
		return ImportAnswer{}, fmt.Errorf("%w: a bad import answer", ErrUnavailable)
	}
	a := ImportAnswer{State: w.State, GoOn: *w.GoOn && w.State == "running"}
	if reason != nil {
		a.Reason = *reason
	}
	return a, nil
}

// The import queue (M8.5 slice I3): GET /internal/v1/mailbox-imports answers the imports the engine is to run
// (queued, or running and picked up again after a restart), without any secret; POST
// /internal/v1/mailbox-imports/{id}/token answers one import's refresh token, opened, for the run about to start.

// MaxRunnable is the most imports one answer of the queue lists.
const MaxRunnable = 100

// ErrNoToken is an import that holds no refresh token (it ended, or was paused or cancelled meanwhile).
var ErrNoToken = errors.New("controlplane: the import holds no token")

// ImportQueue is the engine's queue over the control plane: it is the Runner's migrate.Queue.
type ImportQueue struct{ client *Client }

// NewImportQueue is the import queue over c.
func NewImportQueue(c *Client) *ImportQueue { return &ImportQueue{client: c} }

// Runnable lists the imports to run.
func (q *ImportQueue) Runnable(ctx context.Context) ([]migrate.Queued, error) {
	return q.client.RunnableImports(ctx)
}

// Token is an import's refresh token.
func (q *ImportQueue) Token(ctx context.Context, importID string) (string, error) {
	return q.client.ImportToken(ctx, importID)
}

// RunnableImports asks for the imports to run.
func (c *Client) RunnableImports(ctx context.Context) ([]migrate.Queued, error) {
	status, data, err := c.do(ctx, http.MethodGet, "/internal/v1/mailbox-imports", nil)
	switch {
	case err != nil:
		return nil, err
	case status != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeRunnableImports(data)
}

// The sources the queue names: Microsoft 365 (slice I3), and any other server over IMAP (slice I5), whose account is
// "<host>[:<port>]/<user name>" and always given.
const (
	SourceMicrosoft365 = "microsoft_365"
	SourceIMAP         = "imap"
)

var importSources = map[string]bool{SourceMicrosoft365: true, SourceIMAP: true}

// DecodeRunnableImports reads and checks the queue's answer: at most MaxRunnable imports, each with its id, a source
// of the known kinds, the store ids of its mailbox and the account or null (never null over IMAP), none twice. app is
// the Microsoft 365 app the import signed in with; null or absent is the mail server's own, and IMAP has none.
// brings is what the import brings (#1147): "mail", and "contacts" for a Microsoft 365 import that brings its
// contacts too, "calendar" for one that brings its calendars too and "notes" for one that brings its notes too (#1697),
// "archive" for one that reads the Online Archive too (#1116); null or absent is the mail only. shared_mailbox is the
// address of the shared mailbox a Microsoft 365 import of the mail alone reads (#1855); null or absent is the account's
// own mailbox.
func DecodeRunnableImports(data []byte) ([]migrate.Queued, error) {
	var w struct {
		Imports []struct {
			ID             string  `json:"id"`
			Source         string  `json:"source"`
			TenantStoreID  string  `json:"tenant_store_id"`
			MailboxStoreID string  `json:"mailbox_store_id"`
			Account        *string `json:"account"`
			App            *struct {
				ClientID string `json:"client_id"`
				Tenant   string `json:"tenant"`
			} `json:"app"`
			Brings        []string `json:"brings"`
			SharedMailbox *string  `json:"shared_mailbox"`
		} `json:"imports"`
	}
	if err := decodeStrict(data, &w); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Imports == nil || len(w.Imports) > MaxRunnable {
		return nil, fmt.Errorf("%w: a bad import queue", ErrUnavailable)
	}
	out := make([]migrate.Queued, 0, len(w.Imports))
	seen := map[string]bool{}
	for _, i := range w.Imports {
		q := migrate.Queued{ID: i.ID, Source: i.Source, Mailbox: store.Mailbox{Tenant: i.TenantStoreID, ID: i.MailboxStoreID}}
		if i.Account != nil {
			q.Account = *i.Account
		}
		if i.App != nil {
			q.App = &migrate.App{ClientID: i.App.ClientID, Tenant: i.App.Tenant}
		}
		if !importIDForm.MatchString(q.ID) || seen[q.ID] || !importSources[q.Source] || !q.Mailbox.Valid() ||
			len(q.Account) > 254 || !printable(q.Account) || strings.ContainsAny(q.Account, " \t\"<>") ||
			q.Source == SourceIMAP && (!strings.Contains(q.Account, "/") || q.App != nil) {
			return nil, fmt.Errorf("%w: a bad import in the queue", ErrUnavailable)
		}
		if i.Brings != nil {
			kinds := map[string]bool{}
			for _, k := range i.Brings {
				if kinds[k] || k != "mail" && (k != "contacts" && k != "calendar" && k != "notes" && k != "archive" || q.Source != SourceMicrosoft365) {
					return nil, fmt.Errorf("%w: a bad import in the queue", ErrUnavailable)
				}
				kinds[k] = true
			}
			if !kinds["mail"] { // the mail is always brought, until an import can leave it out
				return nil, fmt.Errorf("%w: a bad import in the queue", ErrUnavailable)
			}
			q.Contacts, q.Calendar, q.Notes, q.Archive = kinds["contacts"], kinds["calendar"], kinds["notes"], kinds["archive"]
		}
		if m := i.SharedMailbox; m != nil {
			if q.Source != SourceMicrosoft365 || len(*m) > 254 || !strings.Contains(*m, "@") || !printable(*m) ||
				strings.ContainsAny(*m, " \t\"<>") || q.Contacts || q.Calendar || q.Notes || q.Archive {
				return nil, fmt.Errorf("%w: a bad import in the queue", ErrUnavailable)
			}
			q.SharedMailbox = *m
		}
		seen[q.ID] = true
		out = append(out, q)
	}
	return out, nil
}

// ImportToken asks for an import's secret: the refresh token of a Microsoft 365 sign-in, or the password supplied
// for an import over IMAP. An import that holds none is ErrNoToken; an unknown one ErrUnknownImport. The secret is
// never logged or put in an error.
func (c *Client) ImportToken(ctx context.Context, importID string) (string, error) {
	if !importIDForm.MatchString(importID) {
		return "", errors.New("controlplane: a bad import id")
	}
	status, data, err := c.do(ctx, http.MethodPost, "/internal/v1/mailbox-imports/"+importID+"/token", []byte("{}"))
	switch {
	case err != nil:
		return "", err
	case status == http.StatusNotFound:
		return "", problemError(data, map[string]error{"not_found": ErrUnknownImport, "no_token": ErrNoToken})
	case status != http.StatusOK:
		return "", fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	var w struct {
		RefreshToken string `json:"refresh_token"`
	}
	if decodeStrict(data, &w) != nil || w.RefreshToken == "" || len(w.RefreshToken) > 16384 || !printable(w.RefreshToken) {
		return "", fmt.Errorf("%w: a bad token answer", ErrUnavailable)
	}
	return w.RefreshToken, nil
}
