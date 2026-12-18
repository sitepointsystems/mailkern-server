// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The tenant directory (work item #780): the mailboxes of one tenant whose address or an alias holds a text, for the
// address book a phone searches through an extension. The control plane answers only for
// the tenant named in the path, so a mailbox never finds another tenant's.

// DirectoryEntry is one mailbox of a tenant's directory.
type DirectoryEntry struct {
	Address string
	Aliases []string
}

// Limits of a directory search.
const (
	MaxDirectoryQuery   = 256
	MaxDirectoryEntries = 100
)

type wireDirectory struct {
	Entries []struct {
		Address string   `json:"address"`
		Aliases []string `json:"aliases"`
	} `json:"entries"`
}

// DecodeDirectory reads and checks a directory answer.
func DecodeDirectory(data []byte) ([]DirectoryEntry, error) {
	var w wireDirectory
	if err := decodeStrict(data, &w); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Entries == nil || len(w.Entries) > MaxDirectoryEntries {
		return nil, fmt.Errorf("%w: a bad directory answer", ErrUnavailable)
	}
	out := make([]DirectoryEntry, 0, len(w.Entries))
	for _, e := range w.Entries {
		local, domain, ok := strings.Cut(e.Address, "@")
		if !ok || local == "" || domain == "" || len(e.Address) > maxAddress || e.Address != strings.ToLower(e.Address) || !printable(e.Address) {
			return nil, fmt.Errorf("%w: a bad directory address", ErrUnavailable)
		}
		if err := checkAliases(e.Aliases); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		out = append(out, DirectoryEntry{Address: e.Address, Aliases: e.Aliases})
	}
	return out, nil
}

// Directory searches the tenant's directory for query (any case), at most limit entries (1 to
// MaxDirectoryEntries). tenant is the tenant's public id, as a login's answer gives it.
func (c *Client) Directory(ctx context.Context, tenant, query string, limit int) ([]DirectoryEntry, error) {
	valid := utf8.ValidString(query) // before ToLower, which would mend it
	query = strings.ToLower(strings.TrimSpace(query))
	if !valid || !validID(tenant, "tnt") || query == "" || len(query) > MaxDirectoryQuery ||
		strings.ContainsFunc(query, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, errors.New("controlplane: not a directory search")
	}
	limit = min(max(limit, 1), MaxDirectoryEntries)
	path := "/internal/v1/tenants/" + url.PathEscape(tenant) + "/directory?q=" + url.QueryEscape(query) + "&limit=" + strconv.Itoa(limit)
	status, body, err := c.do(ctx, http.MethodGet, path, nil)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusNotFound:
		return nil, nil // a tenant gone: nobody to find
	case status != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeDirectory(body)
}
