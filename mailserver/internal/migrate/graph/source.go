// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

// PageSize is how many messages a listing page asks for (Prefer: odata.maxpagesize).
const PageSize = 100

// wellKnown are Graph's well-known folder names and the kind each is to the engine.
var wellKnown = []struct {
	name string
	kind migrate.Kind
}{
	{"inbox", migrate.KindInbox},
	{"sentitems", migrate.KindSent},
	{"drafts", migrate.KindDrafts},
	{"deleteditems", migrate.KindTrash},
	{"junkemail", migrate.KindJunk},
	{"archive", migrate.KindArchive},
}

// messageFields are the fields a listing asks for: the id, the Message-ID, the received time, the read state, the flag.
const messageFields = "id,internetMessageId,receivedDateTime,isRead,isDraft,flag"

// Source is one Microsoft 365 mailbox (the signed-in person's own, or the shared one of Config.Mailbox), read over
// Graph, as the engine's migrate.Source. It never changes or deletes anything at the source: Mail.Read cannot.
type Source struct {
	c *client
	// archiveID is the Online Archive's id, found by the run's Folders (Config.Archive); "" without one
	archiveID string
}

var (
	_ migrate.Source       = (*Source)(nil)
	_ migrate.FamilySource = (*Source)(nil)
)

// OfFamily is true for a cursor of a shared mailbox's listing: Graph's address of one has /users/{address} (or
// /users('id')) where that of a person's own mailbox has /me.
func (s *Source) OfFamily(cursor string) bool {
	rest, ok := strings.CutPrefix(cursor, s.c.cfg.Graph+"/")
	if !ok {
		return false
	}
	rest = strings.ToLower(rest)
	return strings.HasPrefix(rest, "users/") || strings.HasPrefix(rest, "users(")
}

// New is the source of the mailbox the tokens sign in to, or of the shared mailbox cfg names.
func New(cfg Config, tokens *Tokens) (*Source, error) {
	cfg, err := cfg.Check()
	if err != nil {
		return nil, err
	}
	if tokens == nil {
		return nil, errors.New("graph: a source needs its tokens")
	}
	return &Source{c: newClient(cfg, tokens)}, nil
}

type wireFolder struct {
	ID               string `json:"id"`
	DisplayName      string `json:"displayName"`
	ChildFolderCount int    `json:"childFolderCount"`
}

// Folders lists every folder of the mailbox, the well-known ones by their kind, children under their parents. It
// stops listing past migrate.MaxSourceFolders, which the engine then refuses as too many. With Config.Archive the
// Online Archive's folders follow (archive.go); an archive that does not answer as it should is a migrate.PartEnded
// error with the mailbox's folders.
func (s *Source) Folders(ctx context.Context) ([]migrate.Folder, error) {
	folders, err := s.mailboxFolders(ctx)
	if err != nil || !s.c.cfg.Archive {
		return folders, err
	}
	archive, err := s.archiveFolders(ctx, folders)
	if err = archived(ctx, err); err != nil {
		var a *archiveError
		if errors.As(err, &a) {
			return folders, err
		}
		return nil, err
	}
	return append(folders, archive...), nil
}

// opened is err, or ErrMailboxRefused when it says that a shared mailbox does not open for the person: 403, or 404 for
// the mailbox itself (whole). An error of the person's own mailbox stays as it is.
func (s *Source) opened(err error, whole bool) error {
	if st := statusOf(err); s.c.cfg.Mailbox != "" && (st == http.StatusForbidden || whole && st == http.StatusNotFound) {
		return ErrMailboxRefused
	}
	return err
}

// mailboxFolders lists the mailbox's own folders. A shared mailbox the person may not open is ErrMailboxRefused.
func (s *Source) mailboxFolders(ctx context.Context) ([]migrate.Folder, error) {
	kinds := map[string]migrate.Kind{}
	for _, w := range wellKnown {
		var f wireFolder
		err := s.getJSON(ctx, s.c.cfg.mailbox()+"/mailFolders/"+w.name+"?$select=id", "a well-known folder", &f)
		switch {
		case statusOf(err) == http.StatusNotFound:
			continue // the mailbox has no such folder (an archive is made on first use)
		case err != nil:
			return nil, s.opened(err, false)
		}
		if f.ID != "" {
			kinds[f.ID] = w.kind
		}
	}
	type pending struct{ id, url string }
	const sel = "?$select=id,displayName,childFolderCount&$top=100"
	queue := []pending{{"", s.c.cfg.mailbox() + "/mailFolders" + sel}}
	var out []migrate.Folder
	seen := map[string]bool{}
	for len(queue) > 0 && len(out) <= migrate.MaxSourceFolders {
		p := queue[0]
		queue = queue[1:]
		next := p.url
		for next != "" && len(out) <= migrate.MaxSourceFolders {
			var page struct {
				Value    []wireFolder `json:"value"`
				NextLink string       `json:"@odata.nextLink"`
			}
			err := s.getJSON(ctx, next, "a folder listing", &page)
			if p.id != "" && statusOf(err) == http.StatusNotFound {
				break // the folder went away while it was listed
			}
			if err != nil {
				return nil, s.opened(err, p.id == "")
			}
			for _, f := range page.Value {
				if f.ID == "" || len(f.ID) > migrate.MaxSourceID || seen[f.ID] {
					continue
				}
				seen[f.ID] = true
				out = append(out, migrate.Folder{ID: f.ID, ParentID: p.id, Name: f.DisplayName, Kind: kinds[f.ID]})
				if f.ChildFolderCount > 0 {
					queue = append(queue, pending{f.ID, s.c.cfg.mailbox() + "/mailFolders/" + url.PathEscape(f.ID) + "/childFolders" + sel})
				}
			}
			if page.NextLink == next {
				return nil, errors.New("graph: a folder listing that does not move on")
			}
			next = page.NextLink
		}
	}
	return out, nil
}

type wireMessage struct {
	ID string `json:"id"`
	// MessageID is absent from a delta link saved before the listing asked for it (#2219)
	MessageID string          `json:"internetMessageId"`
	Received  string          `json:"receivedDateTime"`
	IsRead    bool            `json:"isRead"`
	IsDraft   bool            `json:"isDraft"`
	Removed   json.RawMessage `json:"@removed"`
	Flag      struct {
		Status string `json:"flagStatus"`
	} `json:"flag"`
}

// deltaURL is where a folder's delta query starts.
func (s *Source) deltaURL(f migrate.Folder) string {
	return s.c.cfg.mailbox() + "/mailFolders/" + url.PathEscape(f.ID) + "/messages/delta?$select=" + messageFields
}

// Messages lists a folder's messages by its delta query: cursor is the address of the next page, or the delta link
// of a folder read to its end, which then gives only what changed since. A message removed at the source is left
// out (the import never deletes); a folder that went away is done; a delta link Graph has forgotten starts the folder
// again from the start, and the ledger keeps what is in the mailbox already from being stored twice.
func (s *Source) Messages(ctx context.Context, f migrate.Folder, cursor string) (migrate.Page, error) {
	if f.Part == ArchivePart {
		return s.archiveMessages(ctx, f, cursor)
	}
	return s.listMessages(ctx, false, s.deltaURL(f), cursor)
}

// listMessages reads one page of a delta query that starts at start, from cursor; archive reads it at Graph's beta
// address.
func (s *Source) listMessages(ctx context.Context, archive bool, start, cursor string) (migrate.Page, error) {
	u := cursor
	if u == "" {
		u = start
	}
	var page struct {
		Value     []wireMessage `json:"value"`
		NextLink  string        `json:"@odata.nextLink"`
		DeltaLink string        `json:"@odata.deltaLink"`
	}
	prefer := fmt.Sprintf("odata.maxpagesize=%d", PageSize)
	err := s.getJSONVia(ctx, archive, u, "a message listing", &page, prefer)
	if cursor != "" && statusOf(err) == http.StatusGone {
		page.Value, page.NextLink, page.DeltaLink = nil, "", ""
		err = s.getJSONVia(ctx, archive, start, "a message listing", &page, prefer)
	}
	if statusOf(err) == http.StatusNotFound {
		return migrate.Page{Done: true, Next: cursor}, nil
	}
	if err != nil {
		return migrate.Page{}, err
	}
	out := migrate.Page{Messages: make([]migrate.Message, 0, len(page.Value))}
	for _, m := range page.Value {
		if len(m.Removed) > 0 && string(m.Removed) != "null" {
			continue
		}
		msg := migrate.Message{ID: m.ID, MessageID: m.MessageID, Read: m.IsRead, Draft: m.IsDraft, Flagged: m.Flag.Status == "flagged"}
		if t, err := time.Parse(time.RFC3339, m.Received); err == nil {
			msg.Received = t.UTC()
		}
		out.Messages = append(out.Messages, msg)
	}
	switch {
	case page.DeltaLink != "":
		out.Next, out.Done = page.DeltaLink, true
	case page.NextLink != "":
		out.Next = page.NextLink
	default:
		return migrate.Page{}, errors.New("graph: a message listing without its next or delta link")
	}
	return out, nil
}

// Open fetches one message as MIME. A message deleted at the source since it was listed is an error that says so
// (Permanent): the engine counts it and does not ask again.
func (s *Source) Open(ctx context.Context, f migrate.Folder, m migrate.Message) (io.ReadCloser, error) {
	if m.ID == "" {
		return nil, &statusError{what: "a message", status: http.StatusNotFound}
	}
	var resp *http.Response
	var err error
	if f.Part == ArchivePart {
		resp, err = s.archiveOpen(ctx, m)
	} else {
		resp, err = s.c.get(ctx, s.c.cfg.mailbox()+"/messages/"+url.PathEscape(m.ID)+"/$value", "a message")
	}
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// answerError is an answer of Graph that does not read: too large, or not the JSON it should be.
type answerError struct{ why string }

func (e *answerError) Error() string { return "graph: " + e.why }

// getJSON reads a JSON answer of at most maxListing bytes into v.
func (s *Source) getJSON(ctx context.Context, u, what string, v any, prefer ...string) error {
	return s.getJSONVia(ctx, false, u, what, v, prefer...)
}

// getJSONVia is getJSON, at Graph's beta address with archive.
func (s *Source) getJSONVia(ctx context.Context, archive bool, u, what string, v any, prefer ...string) error {
	var resp *http.Response
	var err error
	if archive {
		resp, err = s.c.getArchive(ctx, u, what, prefer...)
	} else {
		resp, err = s.c.get(ctx, u, what, prefer...)
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxListing+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %s could not be read", ErrUnavailable, what)
	}
	if len(data) > maxListing {
		return &answerError{what + " is larger than allowed"}
	}
	if err := json.Unmarshal(data, v); err != nil {
		return &answerError{what + " is not the JSON it should be"}
	}
	return nil
}
