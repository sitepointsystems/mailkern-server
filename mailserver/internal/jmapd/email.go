package jmapd

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Email objects (RFC 8621, 4) and Email/get (M4.3).
//
//   - An Email id is "e" and the message's blob id: blob ids are unique in a mailbox and never reused, so the id
//     stays while the message does, and it is looked up only in the mailbox of the accountId given: the
//     session's own, or a shared account's, among the folders the session may read there (shared.go).
//   - blobId is "B" and the blob id for the whole message, and "B<blob>p<part index>" for a part; the download of
//     both comes with M4.6.
//   - threadId is "t" and the blob id of the thread's first message, given by the store when the message came in
//     (thread.go).
//   - mailboxIds holds the one folder the message is in. keywords are the IMAP flags ($seen, $answered,
//     $flagged, $draft) and the message's keywords in lower case; \Deleted has no JMAP keyword.
//   - The header and body properties read the message file, parsed by mimeparse; a message beyond the parser's
//     limits has its metadata and null for what needs the parse.

const (
	maxQueryLimit = 1000 // Email/query gives at most this many ids at once
)

func emailID(blob string) string { return "e" + blob }

// blobOf is the blob id of an Email id, or "" for an id that is not one.
func blobOf(id string) string {
	b, ok := strings.CutPrefix(id, "e")
	if !ok || !store.ValidBlobID(b) {
		return ""
	}
	return b
}

// emailLoc is where a message is.
type emailLoc struct {
	folder string
	msg    store.Message
}

// emailIndex is every message of a mailbox, by blob, and the state they are of.
type emailIndex struct {
	byBlob map[string]emailLoc
	all    []emailLoc
	state  string
	// byThread groups the messages by thread, oldest first; made on first use (thread.go)
	byThread map[string][]emailLoc
}

func indexEmails(h *store.Handle) (emailIndex, error) {
	return indexEmailsIn(h, nil, h.State()), nil
}

// indexEmailsIn indexes the messages of the folders keep holds (nil: every folder), under the state given: a
// shared account's (shared.go).
func indexEmailsIn(h *store.Handle, keep func(folder string) bool, state string) emailIndex {
	ix := emailIndex{byBlob: map[string]emailLoc{}, state: state}
	for _, fi := range h.Folders() {
		if keep != nil && !keep(fi.ID) {
			continue
		}
		msgs, err := h.Messages(fi.ID)
		if err != nil {
			continue // a damaged folder is stopped and logged by the store; its messages are not listed
		}
		for _, m := range msgs {
			loc := emailLoc{folder: fi.ID, msg: m}
			ix.byBlob[m.Blob] = loc
			ix.all = append(ix.all, loc)
		}
	}
	return ix
}

var systemKeywords = []struct {
	flag    store.Flag
	keyword string
}{
	{store.FlagSeen, "$seen"}, {store.FlagAnswered, "$answered"}, {store.FlagFlagged, "$flagged"}, {store.FlagDraft, "$draft"},
}

func keywordsOf(m store.Message) map[string]bool {
	out := map[string]bool{}
	for _, sk := range systemKeywords {
		if m.Flags&sk.flag != 0 {
			out[sk.keyword] = true
		}
	}
	for _, k := range m.Keywords {
		out[strings.ToLower(k)] = true
	}
	return out
}

func hasKeyword(m store.Message, kw string) bool {
	return keywordsOf(m)[strings.ToLower(kw)]
}

// validKeyword: 1 to 255 bytes of printable ASCII without ( ) { ] % * " \ (RFC 8621, 4.1.1).
func validKeyword(k string) bool {
	if k == "" || len(k) > 255 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c <= 0x20 || c >= 0x7f || strings.IndexByte(`(){]%*"\`, c) >= 0 {
			return false
		}
	}
	return true
}

// The Email properties (RFC 8621, 4.1) and the default list of Email/get (4.2).
var (
	metadataProperties = []string{"id", "blobId", "threadId", "mailboxIds", "keywords", "size", "receivedAt"}
	headerConvenience  = []string{"messageId", "inReplyTo", "references", "sender", "from", "to", "cc", "bcc", "replyTo", "subject", "sentAt", "headers"}
	bodyProperties     = []string{"bodyStructure", "bodyValues", "textBody", "htmlBody", "attachments", "hasAttachment", "preview"}
	defaultEmailProps  = []string{"id", "blobId", "threadId", "mailboxIds", "keywords", "size", "receivedAt", "messageId", "inReplyTo", "references", "sender", "from", "to", "cc", "bcc", "replyTo", "subject", "sentAt", "hasAttachment", "preview", "bodyValues", "textBody", "htmlBody", "attachments"}
)

// convenience maps the header convenience properties to their field and form.
var convenience = map[string][2]string{
	"messageId": {"Message-ID", formMessageIDs}, "inReplyTo": {"In-Reply-To", formMessageIDs}, "references": {"References", formMessageIDs},
	"sender": {"Sender", formAddresses}, "from": {"From", formAddresses}, "to": {"To", formAddresses}, "cc": {"Cc", formAddresses},
	"bcc": {"Bcc", formAddresses}, "replyTo": {"Reply-To", formAddresses}, "subject": {"Subject", formText}, "sentAt": {"Date", formDate},
}

func knownEmailProperty(p string) bool {
	if slices.Contains(metadataProperties, p) || slices.Contains(headerConvenience, p) || slices.Contains(bodyProperties, p) {
		return true
	}
	_, ok := parseHeaderProperty(p)
	return ok
}

func knownBodyPartProperty(p string) bool {
	if slices.Contains(bodyPartProperties, p) {
		return true
	}
	_, ok := parseHeaderProperty(p)
	return ok
}

// needsFile: a property read from the message file, not the index.
func needsFile(props []string) bool {
	for _, p := range props {
		if !slices.Contains(metadataProperties, p) {
			return true
		}
	}
	return false
}

type emailGetArgs struct {
	AccountID           *string   `json:"accountId"`
	IDs                 *[]string `json:"ids"`
	Properties          *[]string `json:"properties"`
	BodyProperties      *[]string `json:"bodyProperties"`
	FetchTextBodyValues bool      `json:"fetchTextBodyValues"`
	FetchHTMLBodyValues bool      `json:"fetchHTMLBodyValues"`
	FetchAllBodyValues  bool      `json:"fetchAllBodyValues"`
	MaxBodyValueBytes   int64     `json:"maxBodyValueBytes"`
}

func emailGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a emailGetArgs
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	h := m.h
	props := defaultEmailProps
	if a.Properties != nil {
		props = []string{"id"}
		for _, p := range *a.Properties {
			if !knownEmailProperty(p) {
				return nil, invalidArguments("Email has no property " + printable(p, 100) + ".")
			}
			if !slices.Contains(props, p) {
				props = append(props, p)
			}
		}
	}
	partProps := defaultBodyPartProps
	if a.BodyProperties != nil {
		partProps = nil
		for _, p := range *a.BodyProperties {
			if !knownBodyPartProperty(p) {
				return nil, invalidArguments("EmailBodyPart has no property " + printable(p, 100) + ".")
			}
			if !slices.Contains(partProps, p) {
				partProps = append(partProps, p)
			}
		}
	}
	if a.MaxBodyValueBytes < 0 {
		return nil, invalidArguments("maxBodyValueBytes must not be negative.")
	}
	ix, err := m.index()
	if err != nil {
		return nil, c.storeFailed(err)
	}
	var ids []string
	if a.IDs == nil {
		for _, loc := range ix.all {
			ids = append(ids, emailID(loc.msg.Blob))
		}
	} else {
		ids = *a.IDs
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet emails."}
	}
	g := &emailGetter{c: c, h: h, props: props, partProps: partProps, a: a, budget: maxBodyValueTotal}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		real, ok := c.resolveID(id)
		loc, there := ix.byBlob[blobOf(real)]
		if !ok || !there {
			notFound = append(notFound, id)
			continue
		}
		obj, err := g.object(loc)
		if err != nil {
			// the file went between the index and the read (an expunge): not found
			notFound = append(notFound, id)
			continue
		}
		list = append(list, obj)
	}
	return map[string]any{"accountId": *a.AccountID, "state": ix.state, "list": list, "notFound": notFound}, nil
}

type emailGetter struct {
	c         *call
	h         *store.Handle
	props     []string
	partProps []string
	a         emailGetArgs
	budget    int
}

func (g *emailGetter) object(loc emailLoc) (map[string]any, error) {
	var om *openedMessage
	if needsFile(g.props) {
		var err error
		if om, err = openMessage(g.h, loc.msg); err != nil {
			return nil, err
		}
		defer om.close()
	}
	return g.fill(loc, om), nil
}

// fill makes the object; om is the opened message, nil when no property needs it.
func (g *emailGetter) fill(loc emailLoc, om *openedMessage) map[string]any {
	m := loc.msg
	out := map[string]any{}
	for _, p := range g.props {
		switch p {
		case "id":
			out[p] = emailID(m.Blob)
		case "blobId":
			out[p] = "B" + m.Blob
		case "threadId":
			out[p] = threadID(m)
		case "mailboxIds":
			out[p] = map[string]bool{mailboxID(loc.folder): true}
		case "keywords":
			out[p] = keywordsOf(m)
		case "size":
			out[p] = m.Size
		case "receivedAt":
			out[p] = m.InternalDate.UTC().Format(time.RFC3339)
		case "headers":
			hs := []map[string]string{}
			for _, f := range om.Fields {
				hs = append(hs, map[string]string{"name": f.Name, "value": f.Value})
			}
			out[p] = hs
		case "hasAttachment":
			out[p] = om.Parsed != nil && om.HasAttachment()
		case "preview":
			if om.Parsed == nil {
				out[p] = ""
			} else {
				out[p] = om.preview()
			}
		case "bodyStructure":
			if om.Parsed == nil {
				out[p] = nil
			} else {
				out[p] = om.partObject(om.Tree, append(slices.Clone(g.partProps), defaultStructureExtras...), true)
			}
		case "textBody", "htmlBody", "attachments":
			if om.Parsed == nil {
				out[p] = []any{}
				continue
			}
			text, html, attachments := om.BodyLists()
			list := map[string][]*mailtext.Part{"textBody": text, "htmlBody": html, "attachments": attachments}[p]
			objs := []map[string]any{}
			for _, bp := range list {
				objs = append(objs, om.partObject(bp, g.partProps, false))
			}
			out[p] = objs
		case "bodyValues":
			out[p] = g.bodyValues(om)
		default:
			if cv, ok := convenience[p]; ok {
				out[p] = lastField(om.Fields, cv[0], cv[1])
			} else if hp, ok := parseHeaderProperty(p); ok {
				out[p] = hp.value(om.Fields)
			}
		}
	}
	return out
}

// bodyValues decodes the text parts asked for, each within maxBodyValueBytes and the server's limits.
func (g *emailGetter) bodyValues(om *openedMessage) map[string]bodyValue {
	out := map[string]bodyValue{}
	if om.Parsed == nil {
		return out
	}
	text, html, _ := om.BodyLists()
	var parts []*mailtext.Part
	switch {
	case g.a.FetchAllBodyValues:
		var walk func(*mailtext.Part)
		walk = func(bp *mailtext.Part) {
			if bp.Multipart {
				for _, c := range bp.Children {
					walk(c)
				}
			} else if strings.HasPrefix(bp.Type, "text/") {
				parts = append(parts, bp)
			}
		}
		walk(om.Tree)
	default:
		if g.a.FetchTextBodyValues {
			parts = append(parts, text...)
		}
		if g.a.FetchHTMLBodyValues {
			parts = append(parts, html...)
		}
	}
	for _, bp := range parts {
		id := strconv.Itoa(bp.Index)
		if _, done := out[id]; done || !strings.HasPrefix(bp.Type, "text/") {
			continue
		}
		limit := min(maxBodyValue, g.budget)
		if g.a.MaxBodyValueBytes > 0 {
			limit = int(min(int64(limit), g.a.MaxBodyValueBytes))
		}
		v := om.value(bp.Index, limit)
		g.budget -= len(v.Value)
		out[id] = v
	}
	return out
}
