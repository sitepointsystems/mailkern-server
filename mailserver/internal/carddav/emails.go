// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package carddav

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// MaxEmails is the most addresses Emails gives for one account.
const MaxEmails = 50_000

// Emails are the email addresses of an account's cards (EMAIL), for the domain icon lookups (#1480). It only reads:
// an account that never had an address book has none, and none is made for it. A card that does not read is passed
// over.
func (d *Direct) Emails(mb store.Mailbox) ([]string, error) {
	acc, err := d.st.accountDir(mb)
	if err != nil {
		return nil, err
	}
	if err := d.st.realDirs(acc); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(acc, "addressbooks.json")); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer d.st.lock(mb)()
	snap, err := d.snapshot(mb)
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range snap.Cards {
		data, err := d.read(mb, &snap.Cards[i])
		if err != nil {
			continue
		}
		card, err := vcard.Parse(data)
		if err != nil {
			continue
		}
		for _, p := range card.PropsNamed("EMAIL") {
			if v := strings.TrimSpace(vcard.UnescapeText(p.Value)); v != "" {
				out = append(out, v)
				if len(out) >= MaxEmails {
					return out, nil
				}
			}
		}
	}
	return out, nil
}
