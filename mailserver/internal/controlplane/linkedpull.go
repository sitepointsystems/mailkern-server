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
	"unicode"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/linked"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The linked accounts' pull (work item #1032, slice L2; openapi/internal.yaml):
//
//	GET  /internal/v1/linked-accounts/pull            every linked account of the live mailboxes, without a secret
//	POST /internal/v1/linked-accounts/{id}/secret     an active account's password, opened, or access token, for the sign-in about to be
//	POST /internal/v1/linked-accounts/{id}/pause      the pull pauses the account, with its reason
//
// The password is never logged or put in an error here.

// MaxLinkedPull is the most linked accounts one answer lists.
const MaxLinkedPull = 10000

var (
	linkedIDForm     = regexp.MustCompile(`^lnk_[0-9A-Z]{26}$`)
	linkedReasonForm = regexp.MustCompile(`^[a-z][a-z_]{0,63}$`)
)

// ErrUnknownLinked is a linked account the control plane does not know (any more).
var ErrUnknownLinked = errors.New("controlplane: no such linked account")

// LinkedControl is the pull's linked.Control over the control plane.
type LinkedControl struct{ client *Client }

// NewLinkedControl is the pull's control plane over c.
func NewLinkedControl(c *Client) *LinkedControl { return &LinkedControl{client: c} }

var _ linked.Control = (*LinkedControl)(nil)

// Accounts lists the linked accounts.
func (l *LinkedControl) Accounts(ctx context.Context) ([]linked.Account, error) {
	status, data, err := l.client.doLimited(ctx, http.MethodGet, "/internal/v1/linked-accounts/pull", MaxLinkedAnswer)
	switch {
	case err != nil:
		return nil, err
	case status != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeLinkedPull(data)
}

// DecodeLinkedPull reads and checks the list: at most MaxLinkedPull accounts, each with its id, the store ids of its
// mailbox and its own, its IMAP server and login, none twice.
func DecodeLinkedPull(data []byte) ([]linked.Account, error) {
	var w struct {
		Accounts []struct {
			ID             string `json:"id"`
			TenantStoreID  string `json:"tenant_store_id"`
			MailboxStoreID string `json:"mailbox_store_id"`
			StoreID        string `json:"store_id"`
			Address        string `json:"address"`
			IMAP           struct {
				Host string `json:"host"`
				Port int    `json:"port"`
			} `json:"imap"`
			SMTP *struct {
				Host     string `json:"host"`
				Port     int    `json:"port"`
				Security string `json:"security"`
			} `json:"smtp"`
			Here          bool    `json:"here"` // #1840: left out for an account on another server
			DisplayName   *string `json:"display_name"`
			Username      string  `json:"username"`
			Auth          string  `json:"auth"`
			HistoryMonths *int    `json:"history_months"`
			State         string  `json:"state"`
			Version       int     `json:"version"`
			Quota         struct {
				Bytes    int64 `json:"bytes"`
				Messages int   `json:"messages"`
			} `json:"quota"`
		} `json:"linked_accounts"`
	}
	if err := decodeStrict(data, &w); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Accounts == nil || len(w.Accounts) > MaxLinkedPull {
		return nil, fmt.Errorf("%w: a bad linked accounts list", ErrUnavailable)
	}
	out := make([]linked.Account, 0, len(w.Accounts))
	seen := map[string]bool{}
	for _, a := range w.Accounts {
		acct := linked.Account{
			ID: a.ID, Owner: store.Mailbox{Tenant: a.TenantStoreID, ID: a.MailboxStoreID}, Store: store.Mailbox{Tenant: a.TenantStoreID, ID: a.StoreID},
			Address: a.Address, IMAP: imap.Account{Host: a.IMAP.Host, Port: a.IMAP.Port, Username: a.Username, Password: "-"},
			Here: a.Here, Auth: a.Auth, Active: a.State == "active", Version: a.Version, Quota: store.Quota{Bytes: a.Quota.Bytes, Messages: a.Quota.Messages},
		}
		if a.HistoryMonths != nil {
			acct.HistoryMonths = *a.HistoryMonths
		}
		if !linkedIDForm.MatchString(a.ID) || seen[a.ID] || !acct.Owner.Valid() || !acct.Store.Valid() || acct.Owner == acct.Store ||
			a.Address == "" || len(a.Address) > maxAddress || !printable(a.Address) || acct.IMAP.Check() != nil ||
			a.State != "active" && a.State != "paused" || a.Auth == "" || len(a.Auth) > 16 || !printable(a.Auth) ||
			a.HistoryMonths != nil && (*a.HistoryMonths < 1 || *a.HistoryMonths > 600) || a.Version < 1 || a.Quota.Bytes < 0 || a.Quota.Messages < 0 {
			return nil, fmt.Errorf("%w: a bad linked account in the list", ErrUnavailable)
		}
		// where mail is sent through (#1033); a control plane from before it does not say, and nothing is sent then
		if a.SMTP != nil {
			acct.SMTP = linked.SMTPAccount{Host: a.SMTP.Host, Port: a.SMTP.Port, Security: a.SMTP.Security, Username: a.Username, Password: "-"}
			if acct.SMTP.Check() != nil {
				return nil, fmt.Errorf("%w: a bad linked account in the list", ErrUnavailable)
			}
			acct.SMTP.Password = ""
		}
		if a.DisplayName != nil {
			if len(*a.DisplayName) > 1024 || strings.ContainsFunc(*a.DisplayName, unicode.IsControl) {
				return nil, fmt.Errorf("%w: a bad linked account in the list", ErrUnavailable)
			}
			acct.Name = *a.DisplayName
		}
		acct.IMAP.Password = ""
		seen[a.ID] = true
		out = append(out, acct)
	}
	return out, nil
}

// Secret asks for an active account's password, or the access token of one that signs in with Google (#1036). One the
// control plane holds none for is linked.ErrNoSecret.
func (l *LinkedControl) Secret(ctx context.Context, id string) (linked.Secret, error) {
	none := linked.Secret{}
	if !linkedIDForm.MatchString(id) {
		return none, errors.New("controlplane: a bad linked account id")
	}
	status, data, err := l.client.do(ctx, http.MethodPost, "/internal/v1/linked-accounts/"+id+"/secret", []byte("{}"))
	switch {
	case err != nil:
		return none, err
	case status == http.StatusNotFound:
		return none, problemError(data, map[string]error{"not_found": linked.ErrNoSecret, "no_secret": linked.ErrNoSecret})
	case status != http.StatusOK:
		return none, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	var w struct {
		Password    string `json:"password"`
		AccessToken string `json:"access_token"`
	}
	// A password may hold spaces (an app password as Google shows it) or letters of any language: the same rule as
	// imap.Account.Check, so one that passed the connection test is taken here too.
	if decodeStrict(data, &w) != nil || (w.Password == "") == (w.AccessToken == "") || len(w.Password) > 1024 || strings.ContainsAny(w.Password, "\r\n\x00") ||
		w.AccessToken != "" && !imap.ValidAccessToken(w.AccessToken) {
		return none, fmt.Errorf("%w: a bad secret answer", ErrUnavailable)
	}
	return linked.Secret{Password: w.Password, AccessToken: w.AccessToken}, nil
}

// Report pauses an account for reason; the answer is whether it is still active.
func (l *LinkedControl) Report(ctx context.Context, id, reason string) (bool, error) {
	if !linkedIDForm.MatchString(id) || !linkedReasonForm.MatchString(reason) {
		return false, errors.New("controlplane: a bad linked account pause")
	}
	body, _ := json.Marshal(map[string]string{"reason": reason})
	status, data, err := l.client.do(ctx, http.MethodPost, "/internal/v1/linked-accounts/"+id+"/pause", body)
	switch {
	case err != nil:
		return false, err
	case status == http.StatusNotFound:
		return false, problemError(data, map[string]error{"not_found": ErrUnknownLinked})
	case status != http.StatusOK:
		return false, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	var w struct {
		State       string  `json:"state"`
		StateReason *string `json:"state_reason"`
	}
	if decodeStrict(data, &w) != nil || w.State != "active" && w.State != "paused" {
		return false, fmt.Errorf("%w: a bad pause answer", ErrUnavailable)
	}
	return w.State == "active", nil
}
