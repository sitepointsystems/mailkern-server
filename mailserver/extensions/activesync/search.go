// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

// Search of the mailbox (Search with Store Mailbox, [MS-ASCMD] 2.2.1.16) and Find (16.1, 2.2.1.2), work item #779.
// Both look for the free text in the folders named (with the folders below them for DeepTraversal), or in every mail
// folder, the newest first. It matches as the text condition of Email/query (docs/SEARCH-INDEX.md, 4.4 and "5.6 as
// built"): each word from the start of a word, in the subject, the addresses or the text, and words in quotes together.
// The mailbox's word index answers it; a message the index does not hold yet, and one that has the words of a phrase,
// is read. A search of the address book (Store GAL) looks in the tenant's directory (gal.go).

// Limits of a search.
const (
	maxSearchResults = 100 // one answer's results; the device asks for the next Range
	maxSearchText    = 256
)

// maxPhraseReads is how many messages that the index holds one search reads to check a phrase, the newest first, as in
// Email/query. Those after them are left out. Tests lower it.
var maxPhraseReads = 2_000

// Search statuses ([MS-ASCMD] 2.2.3.177.14).
const (
	searchOK          = "1"
	searchProtocol    = "2"
	searchServerError = "3"
	searchNeedFolders = "11"
)

type searchQuery struct {
	text          mailtext.Condition
	colls         []string // collection ids; none: every mail folder
	deep          bool
	after, before time.Time
}

type searchHit struct {
	colID  string
	folder ext.FolderInfo
	m      ext.Message
}

// freeText reads the free text of a query; false for none, and for more than a search takes.
func freeText(s string) (mailtext.Condition, bool) {
	if len(s) > maxSearchText || strings.TrimSpace(s) == "" {
		return mailtext.Condition{}, false
	}
	c, err := mailtext.ParseCondition(s)
	return c, err == nil
}

// errSearchFolder is a search in a folder that is not there, or holds no mail.
var errSearchFolder = errors.New("eas: no such mail folder")

// searchMail runs a query over the folders the device knows (ids: folder key to collection id). Its errors are
// errSearchFolder and ext.ErrSearchTooBroad.
func (h *Handler) searchMail(acc Account, mh ext.Mail, ids map[string]string, q searchQuery) ([]searchHit, error) {
	var folders []ext.FolderInfo
	all := mh.Folders()
	byID := map[string]ext.FolderInfo{}
	for _, f := range all {
		byID[f.ID] = f
	}
	keyOf := map[string]string{}
	for k, id := range ids {
		keyOf[id] = k
	}
	mailFolder := func(f ext.FolderInfo) bool {
		_, known := ids[f.ID]
		return known && f.Name != applenote.Folder && !applenote.InNotes(f.Name)
	}
	if len(q.colls) == 0 {
		for _, f := range all {
			if mailFolder(f) {
				folders = append(folders, f)
			}
		}
	} else {
		seen := map[string]bool{}
		for _, c := range q.colls {
			f, ok := byID[keyOf[c]]
			if !ok || !mailFolder(f) {
				return nil, errSearchFolder
			}
			for _, g := range all {
				if (g.ID == f.ID || q.deep && strings.HasPrefix(g.Name, f.Name+ext.FolderDelimiter)) && mailFolder(g) && !seen[g.ID] {
					seen[g.ID] = true
					folders = append(folders, g)
				}
			}
		}
	}
	var cands []searchHit
	for _, f := range folders {
		msgs, err := mh.Messages(f.ID)
		if err != nil {
			continue
		}
		for _, m := range msgs {
			if m.Flags&ext.FlagDeleted != 0 || !q.after.IsZero() && !m.InternalDate.After(q.after) || !q.before.IsZero() && !m.InternalDate.Before(q.before) {
				continue
			}
			cands = append(cands, searchHit{colID: ids[f.ID], folder: f, m: m})
		}
	}
	// in the same order each time, as the device asks for one Range after the other
	slices.SortStableFunc(cands, func(a, b searchHit) int { return b.m.InternalDate.Compare(a.m.InternalDate) })
	blobs := make([]string, len(cands))
	for i, c := range cands {
		blobs[i] = c.m.Blob
	}
	found, err := mh.Find([]mailtext.Condition{q.text}, blobs)
	if errors.Is(err, ext.ErrSearchTooBroad) {
		return nil, err
	}
	if err != nil { // the messages it could not answer for are read
		h.log.Error("activesync search: part of the word index could not be read", "account", acc.Address, "error", err.Error())
	}
	var hits []searchHit
	phrase, reads, left := q.text.HasPhrase(), 0, 0
	for i, c := range cands {
		held := found.Held(i)
		switch {
		case held && !found.Meets(i, 0):
			continue
		case held && phrase && reads >= maxPhraseReads:
			left++
			continue
		case !held || phrase:
			r, done := mh.SearchReader(c.m)
			var yes bool
			if held {
				reads++
				yes = r.HasPhrases(q.text)
			} else {
				yes = r.Meets(q.text)
			}
			done()
			if !yes {
				continue
			}
		}
		hits = append(hits, c)
	}
	if left > 0 {
		h.log.Warn("activesync search: a phrase was looked for in the newest messages only", "account", acc.Address, "read", reads, "left_out", left)
	}
	return hits, nil
}

// folderIDs copies the device's folder id map, or nil before its first FolderSync.
func (h *Handler) folderIDs(acc Account, req request) (map[string]string, error) {
	s, err := h.readStateLocked(acc)
	if err != nil {
		return nil, err
	}
	d := s.Devices[strings.ToLower(req.DeviceID)]
	if d == nil || d.Hierarchy == nil {
		return nil, nil
	}
	return d.Hierarchy.IDs, nil
}

// pageOf is the part of hits a Range asks for, with the range answered; a range past the end gives none.
func pageOf(hits []searchHit, rng string) ([]searchHit, string, bool) {
	lo, hi := 0, maxSearchResults-1
	if rng != "" {
		var ok bool
		if lo, hi, ok = parseRange(rng); !ok {
			return nil, "", false
		}
	}
	hi = min(hi, lo+maxSearchResults-1, len(hits)-1)
	if lo >= len(hits) {
		return nil, "", true
	}
	return hits[lo : hi+1], strconv.Itoa(lo) + "-" + strconv.Itoa(hi), true
}

// search answers Search.
func (h *Handler) search(acc Account, req request, in *Node) (*Node, int) {
	root := func(status string, rest ...*Node) (*Node, int) {
		return E("Search:Search", append([]*Node{T("Search:Status", status)}, rest...)...), http.StatusOK
	}
	store1 := func(status string, rest ...*Node) (*Node, int) {
		return root(searchOK, E("Search:Response", E("Search:Store", append([]*Node{T("Search:Status", status)}, rest...)...)))
	}
	if ok, status := h.provisioned(acc, req); !ok {
		return root(status)
	}
	st := in.Child("Search:Store")
	if in == nil || in.Name != "Search:Search" || st == nil {
		return root(searchProtocol)
	}
	switch strings.ToLower(st.ChildText("Search:Name")) {
	case "gal":
		return root(searchOK, E("Search:Response", E("Search:Store", h.searchGAL(acc, req, st)...)))
	case "mailbox":
	default:
		return store1(searchProtocol)
	}
	q := searchQuery{deep: st.Child("Search:Options").Child("Search:DeepTraversal") != nil}
	and := st.Child("Search:Query").Child("Search:And")
	if and == nil {
		return store1(searchProtocol)
	}
	text := ""
	for _, c := range and.Children {
		switch c.Name {
		case "AirSync:Class":
			if c.Text != "Email" {
				return store1(searchProtocol)
			}
		case "AirSync:CollectionId":
			q.colls = append(q.colls, c.Text)
		case "Search:FreeText":
			text = c.Text
		case "Search:GreaterThan", "Search:LessThan":
			if c.Child("Email:DateReceived") == nil {
				return store1(searchProtocol)
			}
			t, err := time.Parse("2006-01-02T15:04:05.000Z", c.ChildText("Search:Value"))
			if err != nil {
				return store1(searchProtocol)
			}
			if c.Name == "Search:GreaterThan" {
				q.after = t
			} else {
				q.before = t
			}
		case "Search:ConversationId":
			return store1(searchProtocol) // conversations are not served
		default:
			return store1(searchProtocol)
		}
	}
	var ok bool
	if q.text, ok = freeText(text); !ok || len(q.colls) > maxSearchCollections {
		return store1(searchProtocol)
	}
	ids, err := h.folderIDs(acc, req)
	if err != nil {
		return store1(searchServerError)
	}
	if ids == nil {
		return store1(searchNeedFolders)
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		return store1(searchServerError)
	}
	hits, err := h.searchMail(acc, mh, ids, q)
	switch {
	case errors.Is(err, errSearchFolder):
		return store1(searchNeedFolders)
	case err != nil: // too broad: as a text with too many words
		return store1(searchProtocol)
	}
	page, rng, ok := pageOf(hits, st.Child("Search:Options").ChildText("Search:Range"))
	if !ok {
		return store1(searchProtocol)
	}
	opts := syncOptions{Body: []bodyPref{{Type: bodyPlain, Truncation: 512}}}
	if o := parseOptions(&Node{Children: []*Node{{Name: "AirSync:Options", Children: st.Child("Search:Options").childrenOrNil()}}}); o != nil && len(o.Body) > 0 {
		opts = *o
	}
	var rest []*Node
	budget := syncBudget{bytes: maxSyncBytes, until: h.now().Add(maxSyncWork), now: h.now}
	for i, hit := range page {
		if i > 0 && !budget.more() { // the device asks for the next Range
			lo, _, _ := parseRange(rng)
			rng = strconv.Itoa(lo) + "-" + strconv.Itoa(lo+i-1)
			break
		}
		mm, err := openMail(mh, hit.m)
		if err != nil {
			continue
		}
		data, ok := h.renderEmail(acc, hit.m.UID, mm, hit.colID, opts, req.Version, hit.folder.Role == "drafts")
		mm.close()
		if !ok {
			continue
		}
		budget.take(data)
		rest = append(rest, E("Search:Result", T("AirSync:Class", "Email"), T("Search:LongId", itemID(hit.colID, hit.m.UID)),
			T("AirSync:CollectionId", hit.colID), &Node{Name: "Search:Properties", Children: data.Children}))
	}
	if len(rest) == 0 {
		rest = append(rest, E("Search:Result"))
	} else {
		rest = append(rest, T("Search:Range", rng))
	}
	rest = append(rest, T("Search:Total", strconv.Itoa(len(hits))))
	return store1(searchOK, rest...)
}

const maxSearchCollections = 20

// childrenOrNil is n's children, nil for a nil n.
func (n *Node) childrenOrNil() []*Node {
	if n == nil {
		return nil
	}
	return n.Children
}

// Find statuses ([MS-ASCMD] 2.2.3.177.5 for Find).
const (
	findOK          = "1"
	findBadRequest  = "2"
	findNeedFolders = "3"
)

// find answers Find for the mailbox, or for the address book (the tenant's directory, gal.go).
func (h *Handler) find(acc Account, req request, in *Node) (*Node, int) {
	root := func(status string, rest ...*Node) (*Node, int) {
		return E("Find:Find", append([]*Node{T("Find:Status", status)}, rest...)...), http.StatusOK
	}
	response := func(rest ...*Node) (*Node, int) {
		return root(findOK, E("Find:Response", append([]*Node{T("ItemOperations:Store", "Mailbox"), T("Find:Status", findOK)}, rest...)...))
	}
	if ok, status := h.provisioned(acc, req); !ok {
		return root(status)
	}
	exec := in.Child("Find:ExecuteSearch")
	if in == nil || in.Name != "Find:Find" || exec == nil || in.ChildText("Find:SearchId") == "" {
		return root(findBadRequest)
	}
	if gal := exec.Child("Find:GalSearchCriterion"); gal != nil {
		rest := h.findGAL(acc, req, gal)
		if rest == nil {
			return root(findBadRequest)
		}
		return root(findOK, E("Find:Response", append([]*Node{T("ItemOperations:Store", "GAL"), T("Find:Status", findOK)}, rest...)...))
	}
	crit := exec.Child("Find:MailBoxSearchCriterion")
	query := crit.Child("Find:Query")
	if crit == nil || query == nil {
		return root(findBadRequest)
	}
	q := searchQuery{deep: crit.Child("Find:Options").Child("Find:DeepTraversal") != nil}
	if cl := query.ChildText("AirSync:Class"); cl != "" && cl != "Email" {
		return root(findBadRequest)
	}
	if c := query.ChildText("AirSync:CollectionId"); c != "" {
		q.colls = []string{c}
	}
	var ok bool
	if q.text, ok = freeText(query.ChildText("Find:FreeText")); !ok {
		return root(findBadRequest)
	}
	ids, err := h.folderIDs(acc, req)
	if err != nil {
		return root(findBadRequest)
	}
	if ids == nil {
		return root(findNeedFolders)
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		return root(findBadRequest)
	}
	hits, err := h.searchMail(acc, mh, ids, q)
	switch {
	case errors.Is(err, errSearchFolder):
		return root(findNeedFolders)
	case err != nil: // too broad: as a text with too many words
		return root(findBadRequest)
	}
	page, rng, ok := pageOf(hits, crit.Child("Find:Options").ChildText("Find:Range"))
	if !ok {
		return root(findBadRequest)
	}
	var rest []*Node
	for _, hit := range page {
		mm, err := openMail(mh, hit.m)
		if err != nil {
			continue
		}
		p := E("Find:Properties")
		add := func(name, v string) {
			if v != "" {
				p.Children = append(p.Children, T(name, v))
			}
		}
		subj := mm.subject()
		add("Email:Subject", subj)
		add("Email:DateReceived", easTime(hit.m.InternalDate))
		if mm.msg != nil {
			add("Email:DisplayTo", displayTo(mm.msg.To))
			add("Find:DisplayCc", displayTo(mm.msg.Cc))
			add("Find:DisplayBcc", displayTo(mm.msg.Bcc))
		}
		add("Email:Importance", mm.importance())
		p.Children = append(p.Children, readNode(hit.m))
		draft := "0"
		if hit.m.Flags&ext.FlagDraft != 0 {
			draft = "1"
		}
		add("Email2:IsDraft", draft)
		add("Find:Preview", mm.preview(maxPreview))
		mm.walk()
		hasAtt := "0"
		if len(mm.atts) > 0 {
			hasAtt = "1"
		}
		add("Find:HasAttachments", hasAtt)
		if mm.msg != nil {
			add("Email:From", addressText(mm.msg.From))
		}
		mm.close()
		rest = append(rest, E("Find:Result", T("AirSync:Class", "Email"), T("AirSync:ServerId", itemID(hit.colID, hit.m.UID)),
			T("AirSync:CollectionId", hit.colID), p))
	}
	if len(rest) > 0 {
		rest = append(rest, T("Find:Range", rng))
	}
	rest = append(rest, T("Find:Total", strconv.Itoa(len(hits))))
	return response(rest...)
}
