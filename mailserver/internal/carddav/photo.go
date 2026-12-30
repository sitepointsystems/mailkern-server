// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package carddav

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// The photo of a contact for the control plane (work item #2759). Only a photo embedded in the card counts: base64
// (ENCODING=b, version 3.0) or a data: address (version 4.0). An address elsewhere is no photo and is never fetched.
// The size limit is the card's own (Config.MaxCardBytes when it is stored, vcard.MaxCardBytes when it is read).

// photoTypes are the images that are given; the type comes from the bytes, never from what the card says.
var photoTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true, "image/gif": true}

// ContactPhoto is the photo of a contact.
type ContactPhoto struct {
	ContentType string `json:"content_type"`
	Data        []byte `json:"data"`
	// Version is the photo_version of the contact: it changes when the bytes of the photo change.
	Version string `json:"version"`
}

// Photo reads the photo of one contact by its ContactID; ErrNotFound when the contact is not there or has none.
func (c *Contacts) Photo(mb store.Mailbox, bookID, contactID string) (ContactPhoto, error) {
	name, ok := contactName(contactID)
	if !ok {
		return ContactPhoto{}, ErrNotFound
	}
	book, idx, err := c.lockedBook(mb, bookID)
	if err != nil {
		return ContactPhoto{}, err
	}
	card := idx.Cards[name]
	if card == nil {
		return ContactPhoto{}, ErrNotFound
	}
	v, err := c.readParsed(mb, book.ID, card)
	if err != nil {
		return ContactPhoto{}, ErrNotFound // removed or replaced meanwhile, as Contact
	}
	data, contentType := photoOf(v)
	if data == nil {
		return ContactPhoto{}, ErrNotFound
	}
	return ContactPhoto{ContentType: contentType, Data: data, Version: photoSum(data)}, nil
}

// photoOf is the card's first embedded photo of a type that is given, and that type; nil when it has none.
func photoOf(c *vcard.Card) ([]byte, string) {
	for _, p := range c.PropsNamed("PHOTO") {
		data := embedded(p)
		if t := http.DetectContentType(data); photoTypes[t] {
			return data, t
		}
	}
	return nil, ""
}

// photoVersion is the version of the card's photo, empty when it has none.
func photoVersion(c *vcard.Card) string {
	data, _ := photoOf(c)
	if data == nil {
		return ""
	}
	return photoSum(data)
}

func photoSum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

// embedded is the bytes a property holds itself; nil for an address elsewhere and for what cannot be decoded.
func embedded(p *vcard.Property) []byte {
	for _, e := range p.ParamValues("ENCODING") {
		if strings.EqualFold(e, "b") {
			return decodeBase64(p.Value)
		}
	}
	v := p.Value
	if len(v) < 5 || !strings.EqualFold(v[:5], "data:") {
		return nil
	}
	if strings.Contains(v, `\`) { // some programs escape the ; and the , of the address
		v = vcard.UnescapeText(v)
	}
	head, body, ok := strings.Cut(v[5:], ",")
	if !ok {
		return nil
	}
	body, err := url.PathUnescape(body)
	if err != nil {
		return nil
	}
	if !strings.HasSuffix(strings.ToLower(head), ";base64") {
		return []byte(body)
	}
	return decodeBase64(body)
}

// decodeBase64 reads base64 with or without padding (some programs leave it out).
func decodeBase64(s string) []byte {
	b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return nil
	}
	return b
}
