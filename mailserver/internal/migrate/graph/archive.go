// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

// The Online Archive (#1116), read as Microsoft's page "Use mail APIs with Exchange archive mailboxes (preview)"
// describes it, at Graph's beta address, only for an import with Config.Archive:
//
//   - the archive's id is inPlaceArchiveMailboxId of GET /me/settings/exchange (User.Read.All), never made here; a
//     user without an archive has none, and the import is the mailbox's alone;
//   - its folders are listed at /users/{archive}/mailFolders and their childFolders. Well-known names do not work in
//     an archive's paths, so a top folder's kind is its wellKnownName when Graph gives one, else the kind of the
//     mailbox's own top folder of the same name (the archive mirrors the mailbox's names, in its language);
//   - each folder's messages by its own delta query, its own cursor in the ledger, each message as MIME ($value);
//   - a read may answer 308 Permanent Redirect to an auxiliary archive: followed to the full Location only when that
//     is under Graph's beta address (client.getArchive).
//
// Its folders are the part ArchivePart (migrate.Folder.Part), their ids and its messages' ids prefixed, so nothing
// of it is taken for the mailbox's own. An answer that is not as the page says (a status it does not name, JSON that
// does not read, a redirect elsewhere, a listing that does not move on) ends the archive's part of the run only
// (migrate.PartEnded); throttling and Graph not answering are tried again as for the mailbox, and a revoked sign-in
// ends the import as always.

// ArchivePart is the part of the source the Online Archive's folders are in.
const ArchivePart = "archive"

// archivePrefix goes before the ids of the archive's folders and messages.
const archivePrefix = "archive:"

// archiveWhy is what the import's report says when the archive's part ended.
const archiveWhy = "the Online Archive did not answer as Microsoft describes it (a preview) and was left out for now; " +
	"what came from it is kept"

// archiveIDForm is an archive's id as Graph gives it ("MBX:<hex>@<hex>"), kept to the characters a path takes as is.
var archiveIDForm = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:@._=+-]{0,255}$`)

// archiveError is an answer of the archive that ends its part of the run.
type archiveError struct{ err error }

func (e *archiveError) Error() string     { return "graph: the Online Archive: " + e.err.Error() }
func (e *archiveError) Unwrap() error     { return e.err }
func (e *archiveError) EndedPart() string { return ArchivePart }
func (e *archiveError) PartWhy() string   { return archiveWhy }

// archived is err of a read of the archive: an archiveError, unless a later try may mend it, the sign-in is
// revoked, or the run was cancelled.
func archived(ctx context.Context, err error) error {
	switch {
	case err == nil, ctx.Err() != nil, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, ErrUnavailable), errors.Is(err, ErrSignInRevoked):
		return err
	}
	var a *archiveError
	if errors.As(err, &a) {
		return err
	}
	return &archiveError{err: err}
}

// archiveBase is where the archive's paths start; "" before the archive was found.
func (s *Source) archiveBase() string {
	if s.archiveID == "" {
		return ""
	}
	return s.c.cfg.GraphBeta + "/users/" + url.PathEscape(s.archiveID)
}

// archiveFolders finds the archive and lists its folders. No archive is none and no error.
func (s *Source) archiveFolders(ctx context.Context, mailbox []migrate.Folder) ([]migrate.Folder, error) {
	var settings struct {
		ID string `json:"inPlaceArchiveMailboxId"`
	}
	if err := s.getJSONVia(ctx, true, s.c.cfg.GraphBeta+"/me/settings/exchange", "the mailbox's settings", &settings); err != nil {
		return nil, err
	}
	s.archiveID = ""
	if settings.ID == "" {
		return nil, nil // the user has no Online Archive
	}
	if !archiveIDForm.MatchString(settings.ID) {
		return nil, errors.New("graph: an archive id that does not read")
	}
	s.archiveID = settings.ID

	// the mailbox's own top folders of a kind, by their names
	named := map[string]migrate.Kind{}
	for _, f := range mailbox {
		if f.ParentID == "" && f.Kind != migrate.KindOther {
			named[strings.ToLower(f.Name)] = f.Kind
		}
	}
	kindOf := func(f archiveFolder) migrate.Kind {
		for _, w := range wellKnown {
			if strings.EqualFold(f.WellKnownName, w.name) {
				return w.kind
			}
		}
		return named[strings.ToLower(f.DisplayName)]
	}

	type pending struct{ id, url string }
	const page = "?$top=100" // no $select: the beta's fields, wellKnownName among them when it has it
	queue := []pending{{"", s.archiveBase() + "/mailFolders" + page}}
	var out []migrate.Folder
	seen := map[string]bool{}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		next := p.url
		for next != "" {
			var list struct {
				Value    []archiveFolder `json:"value"`
				NextLink string          `json:"@odata.nextLink"`
			}
			err := s.getJSONVia(ctx, true, next, "an archive folder listing", &list)
			if p.id != "" && statusOf(err) == http.StatusNotFound {
				break // the folder went away while it was listed
			}
			if err != nil {
				return nil, err
			}
			if list.Value == nil {
				return nil, errors.New("graph: an archive folder listing without its folders")
			}
			for _, f := range list.Value {
				if f.ID == "" || len(f.ID)+len(archivePrefix) > migrate.MaxSourceID || seen[f.ID] {
					continue
				}
				seen[f.ID] = true
				if len(out) >= migrate.MaxSourceFolders {
					return nil, errors.New("graph: the archive has more folders than a mailbox can hold")
				}
				mf := migrate.Folder{ID: archivePrefix + f.ID, Name: f.DisplayName, Part: ArchivePart}
				if p.id != "" {
					mf.ParentID = archivePrefix + p.id
				} else {
					mf.Kind = kindOf(f)
				}
				out = append(out, mf)
				if f.ChildFolderCount > 0 {
					queue = append(queue, pending{f.ID, s.archiveBase() + "/mailFolders/" + url.PathEscape(f.ID) + "/childFolders" + page})
				}
			}
			if list.NextLink == next {
				return nil, errors.New("graph: an archive folder listing that does not move on")
			}
			next = list.NextLink
		}
	}
	return out, nil
}

type archiveFolder struct {
	wireFolder
	WellKnownName string `json:"wellKnownName"`
}

// archiveDeltaURL is where an archive folder's delta query starts.
func (s *Source) archiveDeltaURL(f migrate.Folder) string {
	return s.archiveBase() + "/mailFolders/" + url.PathEscape(strings.TrimPrefix(f.ID, archivePrefix)) + "/messages/delta?$select=" + messageFields
}

// archiveMessages is Messages for a folder of the archive.
func (s *Source) archiveMessages(ctx context.Context, f migrate.Folder, cursor string) (migrate.Page, error) {
	if s.archiveID == "" || !strings.HasPrefix(f.ID, archivePrefix) {
		return migrate.Page{}, &archiveError{err: errors.New("graph: an archive folder before the archive was found")}
	}
	page, err := s.listMessages(ctx, true, s.archiveDeltaURL(f), cursor)
	if err != nil {
		return migrate.Page{}, archived(ctx, err)
	}
	for i := range page.Messages {
		page.Messages[i].ID = archivePrefix + page.Messages[i].ID
	}
	return page, nil
}

// archiveOpen is Open for a message of the archive. A message gone from it is Permanent, as in the mailbox.
func (s *Source) archiveOpen(ctx context.Context, m migrate.Message) (*http.Response, error) {
	id, ok := strings.CutPrefix(m.ID, archivePrefix)
	if s.archiveID == "" || !ok || id == "" {
		return nil, &archiveError{err: errors.New("graph: an archive message before the archive was found")}
	}
	resp, err := s.c.getArchive(ctx, s.archiveBase()+"/messages/"+url.PathEscape(id)+"/$value", "an archive message")
	var se *statusError
	if errors.As(err, &se) && se.Permanent() {
		return nil, err
	}
	return resp, archived(ctx, err)
}
