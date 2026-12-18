// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package discovery

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// MaxBody is the most a request may send: the ids of MaxMailboxes mailboxes with their labels, and the conditions.
const MaxBody = 4 << 20

// The calls' paths.
const (
	SearchPath = "/internal/v1/discovery/search"
	ExportPath = "/internal/v1/discovery/export"
)

// ExportFormat names the manifest's format.
const ExportFormat = "mailkern-discovery-export"

// Request is one call. Tenant is the tenant's store id; Mailboxes the store ids of the mailboxes searched, all of
// that tenant. After and Before are Unix seconds. Limit is the hits of a search or the messages of an export. Labels
// name the mailboxes, by store id, as the control plane knows them; an export writes them into its manifest.
type Request struct {
	Tenant    string           `json:"tenant"`
	Mailboxes []string         `json:"mailboxes"`
	Labels    map[string]Label `json:"labels,omitempty"`
	Text      string           `json:"text,omitempty"`
	From      string           `json:"from,omitempty"`
	To        string           `json:"to,omitempty"`
	Subject   string           `json:"subject,omitempty"`
	After     *int64           `json:"after,omitempty"`
	Before    *int64           `json:"before,omitempty"`
	Held      string           `json:"held,omitempty"`
	Cursor    string           `json:"cursor,omitempty"`
	Limit     int              `json:"limit,omitempty"`
}

// Label is how the control plane names a mailbox: its public id and its address.
type Label struct {
	ID      string `json:"id"`
	Address string `json:"address"`
}

// Limits of a label.
const (
	maxLabelID      = 40
	maxLabelAddress = 254
)

// validLabel reports whether a label is short, printable text: an id of [a-z0-9_] and an address without spaces or
// control characters.
func validLabel(l Label) bool {
	if l.ID == "" || len(l.ID) > maxLabelID || len(l.Address) > maxLabelAddress || !utf8.ValidString(l.Address) {
		return false
	}
	for _, c := range l.ID {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return !strings.ContainsFunc(l.Address, func(r rune) bool { return r <= ' ' || r == 0x7f || r == utf8.RuneError })
}

// maxUnix bounds the dates: the year 9999.
const maxUnix = 253402300799

// Decode reads one request strictly: one JSON object of known fields, valid store ids, 1 to MaxMailboxes mailboxes
// once each, texts of UTF-8 within MaxText bytes, dates within years 1970 to 9999, and a known held.
func Decode(r io.Reader) (Request, Query, []string, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxBody+1))
	if err != nil {
		return Request{}, Query{}, nil, err
	}
	if len(body) > MaxBody {
		return Request{}, Query{}, nil, errors.New("discovery: the request is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req Request
	if err := dec.Decode(&req); err != nil {
		return Request{}, Query{}, nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Request{}, Query{}, nil, errors.New("discovery: more than one value")
	}
	if !store.ValidStoreID(req.Tenant) {
		return Request{}, Query{}, nil, errors.New("discovery: not a valid tenant id")
	}
	if len(req.Mailboxes) == 0 || len(req.Mailboxes) > MaxMailboxes {
		return Request{}, Query{}, nil, errors.New("discovery: 1 to 10,000 mailboxes")
	}
	ids := slices.Clone(req.Mailboxes)
	slices.Sort(ids)
	for i, id := range ids {
		if !store.ValidStoreID(id) || i > 0 && ids[i-1] == id {
			return Request{}, Query{}, nil, errors.New("discovery: a mailbox id is not valid or given twice")
		}
	}
	if len(req.Labels) > len(ids) {
		return Request{}, Query{}, nil, errors.New("discovery: more labels than mailboxes")
	}
	for id, l := range req.Labels {
		if _, found := slices.BinarySearch(ids, id); !found || !validLabel(l) {
			return Request{}, Query{}, nil, errors.New("discovery: a label is not of a mailbox searched, or not valid")
		}
	}
	for _, s := range []string{req.Text, req.From, req.To, req.Subject} {
		if !utf8.ValidString(s) || len(s) > MaxText {
			return Request{}, Query{}, nil, errors.New("discovery: a text is not UTF-8 or too long")
		}
	}
	q := Query{Text: req.Text, From: req.From, To: req.To, Subject: req.Subject, Held: HeldInclude}
	for _, d := range []struct {
		v   *int64
		out *time.Time
	}{{req.After, &q.After}, {req.Before, &q.Before}} {
		if d.v == nil {
			continue
		}
		if *d.v < 0 || *d.v > maxUnix {
			return Request{}, Query{}, nil, errors.New("discovery: a date is out of range")
		}
		*d.out = time.Unix(*d.v, 0).UTC()
	}
	switch Held(req.Held) {
	case "":
	case HeldInclude, HeldOnly, HeldExclude:
		q.Held = Held(req.Held)
	default:
		return Request{}, Query{}, nil, errors.New("discovery: held is include, only or exclude")
	}
	if req.Limit < 0 {
		return Request{}, Query{}, nil, errors.New("discovery: a negative limit")
	}
	return req, q, ids, nil
}

// Handler serves the two calls with the token. A nil store (mk-mail runs without one) answers 503
// discovery_unavailable.
func Handler(st *store.Store, token string, log *slog.Logger) http.Handler {
	h := &handler{st: st, token: []byte(token), log: log, now: time.Now}
	mux := http.NewServeMux()
	mux.HandleFunc(SearchPath, h.guard(h.search))
	mux.HandleFunc(ExportPath, h.guard(h.export))
	return mux
}

type handler struct {
	st    *store.Store
	token []byte
	log   *slog.Logger
	now   func() time.Time
}

type problem struct {
	Error string `json:"error"`
}

type call struct {
	ctx       context.Context
	req       Request
	q         Query
	conds     []mailtext.Condition
	mailboxes []string // sorted
	after     position
}

func (h *handler) guard(next func(http.ResponseWriter, call)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(h.token) == 0 || subtle.ConstantTimeCompare([]byte(given), h.token) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			answer(w, http.StatusUnauthorized, problem{"unauthenticated"})
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			answer(w, http.StatusMethodNotAllowed, problem{"method_not_allowed"})
			return
		}
		req, q, ids, err := Decode(http.MaxBytesReader(w, r.Body, MaxBody))
		if err != nil {
			answer(w, http.StatusBadRequest, problem{"invalid_request"})
			return
		}
		if h.st == nil {
			answer(w, http.StatusServiceUnavailable, problem{"discovery_unavailable"})
			return
		}
		c := call{ctx: r.Context(), req: req, q: q, mailboxes: ids}
		if c.conds, err = q.conditions(); err != nil {
			answer(w, http.StatusBadRequest, problem{"too_many_words"})
			return
		}
		if req.Cursor != "" {
			if c.after, err = parseCursor(req.Cursor, ids); err != nil {
				answer(w, http.StatusBadRequest, problem{"invalid_cursor"})
				return
			}
		}
		next(w, c)
	}
}

// walker is the walk of a call that looks for budget; the answer may be written until writeMargin after that.
func (h *handler) walker(w http.ResponseWriter, c call, budget time.Duration) *walker {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(max(budget, 0) + writeMargin))
	deadline := h.now().Add(budget)
	if d, ok := c.ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	return &walker{st: h.st, tenant: c.req.Tenant, q: c.q, conds: c.conds, deadline: deadline, now: h.now}
}

// Hit is one message of a search's answer. Dates are Unix seconds; Removed and Sent are left out when not known.
type Hit struct {
	Mailbox       string `json:"mailbox"`
	Area          string `json:"area"`
	FolderID      string `json:"folder_id,omitempty"`
	Folder        string `json:"folder"`
	UID           uint32 `json:"uid,omitempty"`
	Blob          string `json:"blob"`
	InternalDate  int64  `json:"internal_date"`
	Removed       int64  `json:"removed,omitempty"`
	Size          int64  `json:"size"`
	From          string `json:"from"`
	To            string `json:"to"`
	Subject       string `json:"subject"`
	Sent          int64  `json:"sent,omitempty"`
	HasAttachment bool   `json:"has_attachment"`
}

// SearchAnswer is the answer of a search. Next is the cursor to go on with, empty when the search is done.
// Examined counts the messages looked at, Unreadable the messages and folders that could not be read.
type SearchAnswer struct {
	Hits       []Hit  `json:"hits"`
	Next       string `json:"next"`
	Examined   int    `json:"examined"`
	Unreadable int    `json:"unreadable"`
}

func (h *handler) search(w http.ResponseWriter, c call) {
	limit := c.req.Limit
	if limit == 0 {
		limit = DefaultPage
	}
	if limit > MaxPage {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	wk := h.walker(w, c, searchTime)
	out := SearchAnswer{Hits: []Hit{}}
	err := wk.run(c.mailboxes, c.after, func(f Found) bool {
		hl, ok := headline(h.st, c.req.Tenant, f)
		if !ok {
			wk.unreadable++
		}
		out.Hits = append(out.Hits, hitOf(f, hl))
		return len(out.Hits) < limit
	})
	if errors.Is(err, store.ErrSearchTooBroad) {
		answer(w, http.StatusBadRequest, problem{"search_too_broad"})
		return
	}
	if err != nil {
		h.log.Error("discovery: a search could not read the store", "tenant", c.req.Tenant, "error", err.Error())
		answer(w, http.StatusServiceUnavailable, problem{"store_unavailable"})
		return
	}
	if wk.stopped {
		out.Next = wk.next.String()
	}
	out.Examined, out.Unreadable = wk.examined, wk.unreadable
	answer(w, http.StatusOK, out)
}

func hitOf(f Found, hl Headline) Hit {
	hit := Hit{Mailbox: f.Mailbox, Area: f.Area, FolderID: f.FolderID, Folder: f.Folder, UID: f.UID, Blob: f.Blob,
		InternalDate: f.InternalDate.Unix(), Size: f.Size, From: hl.From, To: hl.To, Subject: hl.Subject, HasAttachment: hl.HasAttachment}
	if !f.Removed.IsZero() {
		hit.Removed = f.Removed.Unix()
	}
	if !hl.Sent.IsZero() {
		hit.Sent = hl.Sent.Unix()
	}
	return hit
}

// Manifest is the export's manifest.json, the last file of the ZIP: what the query was, every message in the file
// with the SHA-256 of its bytes, the messages that could not be read, and where to go on.
type Manifest struct {
	Format     string           `json:"format"`
	Version    int              `json:"version"`
	Tenant     string           `json:"tenant"`
	Created    string           `json:"created"`
	Query      ManifestQuery    `json:"query"`
	Messages   []ManifestEntry  `json:"messages"`
	Unreadable []ManifestPlace  `json:"unreadable"`
	Next       string           `json:"next"`
	Complete   bool             `json:"complete"`
	Counts     map[string]int64 `json:"counts"`
}

// ManifestQuery echoes the query an export answered.
type ManifestQuery struct {
	Mailboxes int    `json:"mailboxes"`
	Text      string `json:"text,omitempty"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Subject   string `json:"subject,omitempty"`
	After     string `json:"after,omitempty"`
	Before    string `json:"before,omitempty"`
	Held      string `json:"held"`
	Cursor    string `json:"cursor,omitempty"`
}

// ManifestPlace names a message by where it is.
type ManifestPlace struct {
	Mailbox        string `json:"mailbox"`
	MailboxID      string `json:"mailbox_id,omitempty"`
	MailboxAddress string `json:"mailbox_address,omitempty"`
	Area           string `json:"area"`
	FolderID       string `json:"folder_id,omitempty"`
	Folder         string `json:"folder"`
	UID            uint32 `json:"uid,omitempty"`
	Blob           string `json:"blob"`
}

// ManifestEntry is one message in the ZIP: its path there, where it is, its dates, size and digest.
type ManifestEntry struct {
	Path string `json:"path"`
	ManifestPlace
	InternalDate string `json:"internal_date"`
	Removed      string `json:"removed,omitempty"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
}

// export writes the ZIP. The status and headers go first, so a failure after them ends the ZIP without its manifest:
// a ZIP without manifest.json is not a whole export.
func (h *handler) export(w http.ResponseWriter, c call) {
	limit := c.req.Limit
	if limit == 0 {
		limit = DefaultExportMessages
	}
	if limit > MaxExportMessages {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	// The store is checked before the first byte, so a store that cannot be read answers an error, not a cut ZIP.
	if _, err := h.st.MailboxIDs(c.req.Tenant); err != nil {
		h.log.Error("discovery: an export could not read the store", "tenant", c.req.Tenant, "error", err.Error())
		answer(w, http.StatusServiceUnavailable, problem{"store_unavailable"})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	zw := zip.NewWriter(w)
	created := h.now().UTC()
	man := Manifest{Format: ExportFormat, Version: 1, Tenant: c.req.Tenant, Created: created.Format(time.RFC3339),
		Query: manifestQuery(c), Messages: []ManifestEntry{}, Unreadable: []ManifestPlace{}, Counts: map[string]int64{}}
	wk := h.walker(w, c, exportTime)
	var written int64
	var failed error
	err := wk.run(c.mailboxes, c.after, func(f Found) bool {
		l := c.req.Labels[f.Mailbox]
		place := ManifestPlace{Mailbox: f.Mailbox, MailboxID: l.ID, MailboxAddress: l.Address, Area: f.Area, FolderID: f.FolderID, Folder: f.Folder, UID: f.UID, Blob: f.Blob}
		entry, err := h.addMessage(zw, c.req.Tenant, f, created)
		switch {
		case errors.Is(err, errWrite):
			failed = err
			return false
		case err != nil:
			wk.unreadable++
			man.Unreadable = append(man.Unreadable, place)
		default:
			entry.ManifestPlace = place
			man.Messages = append(man.Messages, entry)
			written += entry.Size
		}
		return len(man.Messages)+len(man.Unreadable) < limit && written < maxExportBytes
	})
	if failed != nil {
		h.log.Warn("discovery: an export was not written to the end", "tenant", c.req.Tenant, "error", failed.Error())
		return // the ZIP has no end: the caller sees a cut file
	}
	if err != nil {
		h.log.Error("discovery: an export could not read the store", "tenant", c.req.Tenant, "error", err.Error())
		return // the same: no manifest, no end
	}
	if wk.stopped {
		man.Next = wk.next.String()
	}
	man.Complete = man.Next == ""
	man.Counts["messages"] = int64(len(man.Messages))
	man.Counts["bytes"] = written
	man.Counts["unreadable"] = int64(len(man.Unreadable))
	man.Counts["examined"] = int64(wk.examined)
	data, _ := json.MarshalIndent(man, "", "  ")
	mw, err := zw.CreateHeader(&zip.FileHeader{Name: "manifest.json", Method: zip.Deflate, Modified: created})
	if err == nil {
		_, err = mw.Write(data)
	}
	if err == nil {
		err = zw.Close()
	}
	if err != nil {
		h.log.Warn("discovery: an export was not written to the end", "tenant", c.req.Tenant, "error", err.Error())
		return
	}
	h.log.Info("discovery: export written", "tenant", c.req.Tenant, "mailboxes", len(c.mailboxes),
		"messages", len(man.Messages), "bytes", written, "unreadable", len(man.Unreadable), "complete", man.Complete)
}

// errWrite is a failure to write the ZIP to the caller: the export stops.
var errWrite = errors.New("discovery: the export could not be written")

// addMessage copies one message into the ZIP as messages/<mailbox>/<folder id or held>/<uid or blob>.eml, with its
// SHA-256. A message that cannot be opened is an error other than errWrite, and nothing of it is in the ZIP; one cut
// short while it is copied leaves a partial file and is errWrite, as the ZIP cannot take the file back.
func (h *handler) addMessage(zw *zip.Writer, tenant string, f Found, created time.Time) (ManifestEntry, error) {
	rc, err := f.open(h.st, tenant)
	if err != nil {
		return ManifestEntry{}, err
	}
	defer rc.Close()
	area := f.FolderID
	if f.Area == areaHeld {
		area = heldArea
	}
	name := "messages/" + f.Mailbox + "/" + area + "/" + f.key + ".eml"
	fw, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: created})
	if err != nil {
		return ManifestEntry{}, errors.Join(errWrite, err)
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(fw, sum), io.LimitReader(rc, f.Size+1))
	if err != nil {
		return ManifestEntry{}, errors.Join(errWrite, err)
	}
	e := ManifestEntry{Path: name, InternalDate: f.InternalDate.UTC().Format(time.RFC3339), Size: n, SHA256: hex.EncodeToString(sum.Sum(nil))}
	if !f.Removed.IsZero() {
		e.Removed = f.Removed.UTC().Format(time.RFC3339)
	}
	return e, nil
}

func manifestQuery(c call) ManifestQuery {
	mq := ManifestQuery{Mailboxes: len(c.mailboxes), Text: c.q.Text, From: c.q.From, To: c.q.To, Subject: c.q.Subject, Held: string(c.q.Held), Cursor: c.req.Cursor}
	if !c.q.After.IsZero() {
		mq.After = c.q.After.Format(time.RFC3339)
	}
	if !c.q.Before.IsZero() {
		mq.Before = c.q.Before.Format(time.RFC3339)
	}
	return mq
}

func answer(w http.ResponseWriter, status int, v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}
