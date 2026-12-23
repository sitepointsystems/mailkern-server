// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

// The notes of a Microsoft 365 mailbox (#1697 S2b), read with ShortNotes.Read, never changed: Outlook's Notes folder,
// the sticky notes, at GET /me/notes (Graph v1.0; tried on a tenant by the plan's probe S2a). Every run lists them
// whole, and the engine tells by the version what changed. OneNote is another store and is not read.
//
// A note comes as its title, its body as HTML, its categories and its two dates. Graph gives no colour. Its pictures
// are attachments, which a note here cannot hold: they are left out and counted.

var _ migrate.NoteSource = (*Source)(nil)

const (
	// notesPageSize is how many notes a page asks for: each comes with its body, and a page is at most maxListing.
	notesPageSize = 50
	// noteFields are the fields a listing asks for.
	noteFields = "id,subject,body,categories,createdDateTime,lastModifiedDateTime,changeKey,isDeleted,hasAttachments"
	// maxNoteBody is the largest body that is converted; the converted one is held to applenote.MaxHTML.
	maxNoteBody = 4 * applenote.MaxHTML

	// noteMalformed is a note that is not the JSON it should be.
	noteMalformed = "malformed"
	// What a note can lose: a picture or another file, and a category a note here cannot have.
	noteLostAttachments = "attachments"
	noteLostCategories  = "categories"
)

type wireNote struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Body    struct {
		ContentType string `json:"contentType"`
		Content     string `json:"content"`
	} `json:"body"`
	Categories     []string `json:"categories"`
	Created        string   `json:"createdDateTime"`
	LastModified   string   `json:"lastModifiedDateTime"`
	ChangeKey      string   `json:"changeKey"`
	IsDeleted      bool     `json:"isDeleted"`
	HasAttachments bool     `json:"hasAttachments"`
}

// Notes lists the notes, a page a call; one deleted at the source (isDeleted) is left out.
func (s *Source) Notes(ctx context.Context, cursor string) (migrate.NotePage, error) {
	u := cursor
	if u == "" {
		u = s.c.cfg.Graph + "/me/notes?$select=" + noteFields + "&$top=" + strconv.Itoa(notesPageSize)
	}
	var page struct {
		Value    []json.RawMessage `json:"value"`
		NextLink string            `json:"@odata.nextLink"`
	}
	if err := s.getJSON(ctx, u, "a note listing", &page); err != nil {
		return migrate.NotePage{}, err
	}
	if page.NextLink == u {
		return migrate.NotePage{}, errors.New("graph: a note listing that does not move on")
	}
	out := migrate.NotePage{Next: page.NextLink}
	for _, raw := range page.Value {
		if n, ok := convertNote(raw); ok {
			out.Notes = append(out.Notes, n)
		}
	}
	return out, nil
}

// convertNote is one note of a listing as the engine takes it; false for a deleted one. A note that does not read has
// a Reason, and its id when that does read.
func convertNote(raw []byte) (migrate.SourceNote, bool) {
	var w wireNote
	err := json.Unmarshal(raw, &w) // a field of another type is an error that leaves the other fields read
	if w.IsDeleted {
		return migrate.SourceNote{}, false
	}
	if err != nil {
		return migrate.SourceNote{ID: w.ID, Version: w.ChangeKey, Reason: noteMalformed}, true
	}
	n := migrate.SourceNote{ID: w.ID, Created: noteTime(w.Created), Updated: noteTime(w.LastModified), Lost: map[string]int{}}
	if w.ChangeKey != "" || w.LastModified != "" {
		n.Version = w.ChangeKey + "\x00" + w.LastModified
	}
	pictures := 0
	switch {
	case len(w.Body.Content) > maxNoteBody:
		n.Reason = migrate.NoteTooLarge
		return n, true
	case strings.EqualFold(w.Body.ContentType, "text"):
		n.HTML = applenote.FromText(strings.ReplaceAll(w.Body.Content, "\x00", ""))
	default:
		n.HTML, pictures = noteHTML(w.Body.Content)
	}
	if len(n.HTML) > applenote.MaxHTML {
		n.HTML, n.Reason = "", migrate.NoteTooLarge
		return n, true
	}
	if w.HasAttachments {
		pictures = max(pictures, 1) // Graph says that there are some, not how many
	}
	if pictures > 0 {
		n.Lost[noteLostAttachments] = pictures
	}
	if n.Title = noteTitle(w.Subject); n.Title == "" {
		n.Title = applenote.TitleOf(applenote.Text(n.HTML))
	}
	for _, c := range w.Categories {
		all, ok := applenote.CleanCategories(append(n.Categories[:len(n.Categories):len(n.Categories)], c))
		if !ok {
			n.Lost[noteLostCategories]++
			continue
		}
		n.Categories = all
	}
	return n, true
}

// noteTime reads one of Graph's times; zero when it is none, or outside the years a message's date can say.
func noteTime(v string) time.Time {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil || t.UTC().Year() < 1970 || t.UTC().Year() > 9999 {
		return time.Time{}
	}
	return t.UTC().Truncate(time.Second)
}

// noteTitle is a subject as a note's title: one line, within the title's size.
func noteTitle(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, strings.ToValidUTF8(s, "\uFFFD"))), " ")
	if len(s) > applenote.MaxTitle {
		n := applenote.MaxTitle
		for !utf8.RuneStart(s[n]) {
			n--
		}
		s = strings.TrimSpace(s[:n])
	}
	return s
}

var (
	// noteDropWhole are the elements left out with what is in them; noteDropTag those of which only the tags go.
	noteDropWhole = map[string]bool{"head": true, "title": true, "script": true, "style": true}
	noteDropTag   = map[string]bool{"html": true, "body": true, "meta": true, "link": true, "base": true}
	// notePicture is an img tag that shows an attachment of the note.
	notePicture = regexp.MustCompile(`(?i)\ssrc\s*=\s*["']?\s*cid:`)
	noteTagName = regexp.MustCompile(`^</?([A-Za-z][A-Za-z0-9]*)`)
)

const (
	// maxNoteTagName is how much of a tag is looked at for its name.
	maxNoteTagName = 32
	// maxNoteTag bounds the search for a tag's end past a ">" in a quoted value.
	maxNoteTag = 1024
)

// noteHTML is an Outlook note's HTML document as the body of a note as the Notes app keeps it (applenote.Build puts it
// in a document of its own): what the body holds, without the head, styles, scripts and comments, and without the
// pictures that are attachments, whose number is the second answer. The rest of the markup stays as it is. It is a
// conversion, not a sanitizer: whoever shows a note treats its HTML as untrusted, as a mail's.
func noteHTML(doc string) (string, int) {
	doc = strings.ReplaceAll(strings.ToValidUTF8(doc, "\uFFFD"), "\x00", "")
	b := noteWriter{lineStart: true}
	pictures := 0
	endless := map[string]bool{} // the elements without an end from here on
	for i := 0; i < len(doc); {
		lt := strings.IndexByte(doc[i:], '<')
		if lt < 0 {
			b.text(doc[i:])
			break
		}
		b.text(doc[i : i+lt])
		i += lt
		rest := doc[i:]
		if strings.HasPrefix(rest, "<!--") {
			end := strings.Index(rest[4:], "-->")
			if end < 0 {
				break // the rest is a comment
			}
			i += 4 + end + 3
			continue
		}
		declaration := strings.HasPrefix(rest, "<!") || strings.HasPrefix(rest, "<?")
		match := noteTagName.FindStringSubmatch(rest[:min(len(rest), maxNoteTagName)])
		if match == nil && !declaration { // such as "a < b"
			b.text("&lt;")
			i++
			continue
		}
		size := tagEnd(rest)
		if size == 0 { // no tag ends any more: text
			b.text(strings.ReplaceAll(rest, "<", "&lt;"))
			break
		}
		i += size
		if declaration {
			continue
		}
		name := strings.ToLower(match[1])
		switch {
		case noteDropWhole[name]:
			if rest[1] == '/' || endless[name] {
				continue
			}
			if end := closingTag(doc[i:], name); end >= 0 {
				i += end
			} else {
				endless[name] = true // what follows an element that never ends is kept
			}
		case noteDropTag[name]:
		case name == "img" && notePicture.MatchString(rest[:size]):
			pictures++
		default:
			b.tag(name, rest[:size])
		}
	}
	return strings.TrimSpace(string(b.out)), pictures
}

// noteWriter writes a note's HTML with the line breaks of its source folded, as a browser reads them: a break is a
// space between words and nothing beside a block. The notes' plain text (applenote.Text) takes a break in the HTML for
// one in the note. What a pre holds is kept.
type noteWriter struct {
	out       []byte
	pre       int
	lineStart bool // nothing on this line yet: a folded break is dropped
	folded    bool // out ends with the space of a folded break
}

var (
	noteBreak = regexp.MustCompile(`[ \t]*[\r\n][ \t\r\n]*`)
	noteBlock = map[string]bool{"div": true, "p": true, "li": true, "ul": true, "ol": true, "table": true, "tbody": true, "thead": true,
		"tr": true, "td": true, "th": true, "blockquote": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
		"pre": true, "hr": true, "br": true}
)

func (w *noteWriter) text(s string) {
	if s == "" {
		return
	}
	folded := false
	if w.pre == 0 && strings.ContainsAny(s, "\r\n") {
		ends := strings.TrimRight(s, " \t\r\n")
		folded = strings.ContainsAny(s[len(ends):], "\r\n")
		s = noteBreak.ReplaceAllString(s, " ")
		if w.lineStart || w.folded {
			s = strings.TrimLeft(s, " ")
		}
		if s == "" {
			return
		}
	}
	w.out = append(w.out, s...)
	w.lineStart, w.folded = false, folded
}

func (w *noteWriter) tag(name, tag string) {
	if noteBlock[name] {
		if w.folded {
			w.out = w.out[:len(w.out)-1]
		}
		w.lineStart, w.folded = true, false
	}
	if name == "pre" {
		if tag[1] != '/' {
			w.pre++
		} else if w.pre > 0 {
			w.pre--
		}
	}
	w.out = append(w.out, tag...)
}

// tagEnd is the length of the tag s begins with: to the first ">" outside a quoted value, or, when a quote does not
// close soon, to the first ">" of all; 0 when there is none.
func tagEnd(s string) int {
	first := strings.IndexByte(s, '>')
	if first < 0 {
		return 0
	}
	quote := byte(0)
	for i := 1; i < len(s) && i < first+maxNoteTag; i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i + 1
		}
	}
	return first + 1
}

// closingTag is where the closing tag of an element begins in s, in any case; -1 when there is none.
func closingTag(s, name string) int {
	for at := 0; ; {
		i := strings.Index(s[at:], "</")
		if i < 0 {
			return -1
		}
		at += i + 2
		end := at + len(name)
		if len(s) >= end && strings.EqualFold(s[at:end], name) && (len(s) == end || strings.IndexByte("> \t\r\n/", s[end]) >= 0) {
			return at - 2
		}
	}
}
