// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

// The contacts of a Microsoft 365 mailbox (#1147 S1), read with Contacts.Read, never changed: the default Contacts
// folder and every folder under it, each by its delta query, each contact with its photo, as a vCard
// (contactcard.go).

var _ migrate.ContactSource = (*Source)(nil)

const (
	// maxPhoto is the largest photo a card takes; a larger one is left out of the card.
	maxPhoto = 512 << 10
	// maxCard is the largest card with a photo; a larger one goes without it.
	maxCard = 1 << 20
	// defaultContactsName is the name of the default Contacts folder when Graph does not give it.
	defaultContactsName = "Contacts"
)

type wireContactFolder struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

// ContactFolders lists the default Contacts folder and every folder under it, a folder under another one named
// "<parent> / <name>". Graph gives the default folder's id only on a contact in it (parentFolderId): a default folder
// without contacts is not listed, and a later run finds it once it has some.
func (s *Source) ContactFolders(ctx context.Context) ([]migrate.ContactFolder, error) {
	var out []migrate.ContactFolder
	seen := map[string]bool{}
	var one struct {
		Value []struct {
			ParentFolderID string `json:"parentFolderId"`
		} `json:"value"`
	}
	if err := s.getJSON(ctx, s.c.cfg.Graph+"/me/contacts?$select=parentFolderId&$top=1", "a contact listing", &one); err != nil {
		return nil, err
	}
	if len(one.Value) > 0 && one.Value[0].ParentFolderID != "" && len(one.Value[0].ParentFolderID) <= migrate.MaxSourceID {
		id := one.Value[0].ParentFolderID
		var f wireContactFolder
		err := s.getJSON(ctx, s.c.cfg.Graph+"/me/contactFolders/"+url.PathEscape(id)+"?$select=id,displayName", "a contact folder", &f)
		switch {
		case statusOf(err) == http.StatusNotFound:
		case err != nil:
			return nil, err
		}
		name := f.DisplayName
		if name == "" {
			name = defaultContactsName
		}
		seen[id] = true
		out = append(out, migrate.ContactFolder{ID: id, Name: name})
	}
	type pending struct{ id, name, url string }
	const sel = "?$select=id,displayName&$top=100"
	queue := []pending{{"", "", s.c.cfg.Graph + "/me/contactFolders" + sel}}
	for len(queue) > 0 && len(out) <= migrate.MaxContactFolders {
		p := queue[0]
		queue = queue[1:]
		next := p.url
		for next != "" && len(out) <= migrate.MaxContactFolders {
			var page struct {
				Value    []wireContactFolder `json:"value"`
				NextLink string              `json:"@odata.nextLink"`
			}
			err := s.getJSON(ctx, next, "a contact folder listing", &page)
			if p.id != "" && statusOf(err) == http.StatusNotFound {
				break // the folder went away while it was listed
			}
			if err != nil {
				return nil, err
			}
			for _, f := range page.Value {
				if f.ID == "" || len(f.ID) > migrate.MaxSourceID || seen[f.ID] {
					continue
				}
				seen[f.ID] = true
				name := f.DisplayName
				if p.name != "" {
					name = p.name + " / " + name
				}
				out = append(out, migrate.ContactFolder{ID: f.ID, Name: name})
				queue = append(queue, pending{f.ID, name, s.c.cfg.Graph + "/me/contactFolders/" + url.PathEscape(f.ID) + "/childFolders" + sel})
			}
			if page.NextLink == next {
				return nil, errors.New("graph: a contact folder listing that does not move on")
			}
			next = page.NextLink
		}
	}
	return out, nil
}

func (s *Source) contactDeltaURL(f migrate.ContactFolder) string {
	return s.c.cfg.Graph + "/me/contactFolders/" + url.PathEscape(f.ID) + "/contacts/delta?$select=" + contactFields
}

// Contacts lists a contact folder's contacts by its delta query, as Messages lists a folder's messages: a contact
// removed at the source is left out (the import never deletes), a folder that went away is done, and a delta link
// Graph has forgotten starts the folder again. Each contact comes with its photo, as a vCard; one that cannot be
// written as one comes without a card.
func (s *Source) Contacts(ctx context.Context, f migrate.ContactFolder, cursor string) (migrate.ContactPage, error) {
	u := cursor
	if u == "" {
		u = s.contactDeltaURL(f)
	}
	var page struct {
		Value     []wireContact `json:"value"`
		NextLink  string        `json:"@odata.nextLink"`
		DeltaLink string        `json:"@odata.deltaLink"`
	}
	prefer := fmt.Sprintf("odata.maxpagesize=%d", PageSize)
	err := s.getJSON(ctx, u, "a contact listing", &page, prefer)
	if cursor != "" && statusOf(err) == http.StatusGone {
		page.Value, page.NextLink, page.DeltaLink = nil, "", ""
		err = s.getJSON(ctx, s.contactDeltaURL(f), "a contact listing", &page, prefer)
	}
	if statusOf(err) == http.StatusNotFound {
		return migrate.ContactPage{Done: true, Next: cursor}, nil
	}
	if err != nil {
		return migrate.ContactPage{}, err
	}
	var live []*wireContact
	for i := range page.Value {
		c := &page.Value[i]
		if len(c.Removed) > 0 && string(c.Removed) != "null" || c.ID == "" {
			continue
		}
		live = append(live, c)
	}
	photos := make([]*photo, len(live))
	errs := make([]error, len(live))
	var wg sync.WaitGroup
	for i, c := range live {
		wg.Add(1)
		go func() {
			defer wg.Done()
			photos[i], errs[i] = s.contactPhoto(ctx, f, c.ID)
		}()
	}
	wg.Wait()
	out := migrate.ContactPage{Contacts: make([]migrate.Contact, 0, len(live))}
	for i, c := range live {
		if errs[i] != nil {
			return migrate.ContactPage{}, errs[i]
		}
		card, err := contactCard(c, photos[i])
		if err == nil && len(card) > maxCard && photos[i] != nil {
			card, err = contactCard(c, nil)
		}
		if err != nil {
			card = nil
		}
		out.Contacts = append(out.Contacts, migrate.Contact{ID: c.ID, Card: card, Version: c.ChangeKey + "\x00" + c.LastModified})
	}
	switch {
	case page.DeltaLink != "":
		out.Next, out.Done = page.DeltaLink, true
	case page.NextLink != "":
		out.Next = page.NextLink
	default:
		return migrate.ContactPage{}, errors.New("graph: a contact listing without its next or delta link")
	}
	return out, nil
}

// photoTypes are the photos a card takes.
var photoTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/gif": true}

// contactPhoto is a contact's photo; nil when it has none, or one a card does not take. An answer of Graph other than
// a refusal of the photo (4xx) is an error: the run stops and is tried again.
func (s *Source) contactPhoto(ctx context.Context, f migrate.ContactFolder, id string) (*photo, error) {
	u := s.c.cfg.Graph + "/me/contactFolders/" + url.PathEscape(f.ID) + "/contacts/" + url.PathEscape(id) + "/photo/$value"
	resp, err := s.c.get(ctx, u, "a contact's photo")
	if st := statusOf(err); st >= 400 && st < 500 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if !photoTypes[mt] {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPhoto+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: a contact's photo could not be read", ErrUnavailable)
	}
	if len(data) == 0 || len(data) > maxPhoto {
		return nil, nil
	}
	return &photo{mediaType: mt, data: data}, nil
}
