package jmapd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Blobs: upload, download and Blob/copy (M4.6; RFC 8620, 6).
//
//   - A blob id is "B" and a message's blob id (the whole message), "B<blob>p<n>" for part n of it (decoded), or
//     "U" and an upload's id, or "R" and a digest of a mail rule's script (sieve.go). Every one is looked up only in
//     the mailbox of the accountId given: a message blob only while a folder holds the message (in a shared account,
//     a folder the session may read, shared.go), an upload only while it has not expired (store.UploadTTL). A shared
//     account has no mail rule blobs, and takes uploads only when some folder there takes Emails ("i").
//   - POST /jmap/upload/{accountId}/ stores the body, at most maxSizeUpload bytes, maxConcurrentUpload at once per
//     account, and answers 201 with the blob id, its type and size. A mailbox holds at most store.MaxUploads
//     uploads and store.MaxUploadBytes bytes of them.
//   - GET /jmap/download/{accountId}/{blobId}/{name}?accept={type} sends a blob as an attachment named name, of
//     the type asked for (application/octet-stream when none or not a media type). It is never shown inline, the
//     browser may not sniff it, and a sandbox policy goes with it, so a downloaded HTML part cannot run in the
//     server's origin. Ranges work.
//   - "I" and a store.IconKey is a domain icon of the session's tenant, through its own account only
//     (domainicons.go, #1481): always image/png, and the browser may keep it for a day.
//   - Blob/copy copies a blob of one of the session's accounts into another as an upload there (M8.2c).

// The time an upload may take to arrive and a download to leave, past the server's one-minute timeouts.
const blobTransferTime = 15 * time.Minute

// Upload ids are "U" and 32 hex characters.
func uploadOf(id string) string {
	u, ok := strings.CutPrefix(id, "U")
	if !ok || !store.ValidBlobID(u) {
		return ""
	}
	return u
}

// blobAccount resolves the accountId of an upload or a download: the session's own mailbox, or one shared with it
// (shared.go); nil when it is neither.
func (s *Server) blobAccount(acc Account, id string) *mailAcct {
	if id == accountID(acc.Mailbox) {
		h, err := s.store.Open(acc.Mailbox)
		if err != nil {
			return nil
		}
		return &mailAcct{id: id, h: h}
	}
	return s.sharedAccount(acc, id)
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request, acc Account) {
	if s.store == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]any{"type": "about:blank", "status": 503, "detail": "The mail store is not available."})
		return
	}
	// An upload to a shared account goes with the other mailbox's uploads, when some mailbox there takes Emails.
	m := s.blobAccount(acc, r.PathValue("accountId"))
	if m == nil || !m.mayAny(acl.Insert) {
		s.writeJSON(w, http.StatusNotFound, map[string]any{"type": "about:blank", "status": 404, "detail": "No such account."})
		return
	}
	if !s.uploads.take(acc.Mailbox) {
		s.problem(w, &problem{status: 429, typ: errLimit, limit: "maxConcurrentUpload", detail: "Too many uploads at once for this account."})
		return
	}
	defer s.uploads.release(acc.Mailbox)
	if r.ContentLength > int64(s.cfg.MaxSizeUpload) {
		s.problem(w, &problem{status: 413, typ: errLimit, limit: "maxSizeUpload", detail: "The upload is larger than " + strconv.Itoa(s.cfg.MaxSizeUpload) + " bytes."})
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(blobTransferTime))
	typ := mediaType(r.Header.Get("Content-Type"))
	up, err := s.store.PutUpload(m.h.Mailbox(), r.Body, int64(s.cfg.MaxSizeUpload))
	switch {
	case errors.Is(err, store.ErrUploadTooLarge):
		s.problem(w, &problem{status: 413, typ: errLimit, limit: "maxSizeUpload", detail: "The upload is larger than " + strconv.Itoa(s.cfg.MaxSizeUpload) + " bytes."})
		return
	case errors.Is(err, store.ErrUploadsFull):
		w.Header().Set("Retry-After", "600")
		s.writeJSON(w, http.StatusInsufficientStorage, map[string]any{"type": "about:blank", "status": 507, "detail": "This account holds the most uploads it can; use or wait out the earlier ones."})
		return
	case err != nil:
		s.log.Warn("jmap upload failed", "account", acc.Address, "error", err.Error())
		s.writeJSON(w, http.StatusInternalServerError, map[string]any{"type": "about:blank", "status": 500, "detail": "The upload could not be stored."})
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{"accountId": m.id, "blobId": "U" + up.ID, "type": typ, "size": up.Size})
}

// mediaType is a Content-Type or accept value as a clean media type, or application/octet-stream.
func mediaType(v string) string {
	mt, params, err := mime.ParseMediaType(v)
	if err != nil || !strings.Contains(mt, "/") || strings.HasPrefix(mt, "multipart/") && params["boundary"] == "" {
		return "application/octet-stream"
	}
	keep := map[string]string{}
	if cs, ok := params["charset"]; ok {
		keep["charset"] = cs
	}
	if b, ok := params["boundary"]; ok {
		keep["boundary"] = b
	}
	if out := mime.FormatMediaType(mt, keep); out != "" {
		return out
	}
	return "application/octet-stream"
}

func (s *Server) download(w http.ResponseWriter, r *http.Request, acc Account) {
	notFound := func() {
		s.writeJSON(w, http.StatusNotFound, map[string]any{"type": "about:blank", "status": 404, "detail": "No such blob."})
	}
	if key := iconOf(r.PathValue("blobId")); key != "" {
		s.downloadIcon(w, r, acc, key) // a domain icon of the tenant (domainicons.go)
		return
	}
	if s.store == nil {
		notFound()
		return
	}
	m := s.blobAccount(acc, r.PathValue("accountId"))
	if m == nil {
		notFound()
		return
	}
	content, size, err := s.openBlob(m, r.PathValue("blobId"))
	if errors.Is(err, errBlobTooLarge) {
		s.writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"type": "about:blank", "status": 413, "detail": "This part is too large to decode; download the whole message."})
		return
	}
	if err != nil {
		notFound()
		return
	}
	defer content.Close()
	name := r.PathValue("name")
	if name == "" || len(name) > 255 {
		name = "download"
	}
	hdr := w.Header()
	hdr.Set("Content-Type", mediaType(r.URL.Query().Get("accept")))
	hdr.Set("Content-Disposition", disposition(name))
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hdr.Set("Cache-Control", "private, no-store")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(blobTransferTime))
	if rs, ok := content.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "", time.Time{}, rs)
		return
	}
	hdr.Set("Content-Length", strconv.FormatInt(size, 10))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, content)
}

// disposition is an attachment's Content-Disposition with its file name (RFC 6266, with RFC 2231 for names that
// are not plain ASCII).
func disposition(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if d := mime.FormatMediaType("attachment", map[string]string{"filename": name}); d != "" {
		return d
	}
	return "attachment"
}

var errBlobTooLarge = errors.New("jmapd: the blob is too large to serve")

type readSeekCloser struct {
	*bytes.Reader
}

func (readSeekCloser) Close() error { return nil }

// openBlob opens one of the account's blobs for reading. A shared account's blobs are the uploads to it and the
// Emails the session may read, with their parts; its mail rules are the owner's.
func (s *Server) openBlob(m *mailAcct, id string) (io.ReadCloser, int64, error) {
	h := m.h
	if u := uploadOf(id); u != "" {
		return s.store.OpenUpload(h.Mailbox(), u)
	}
	if strings.HasPrefix(id, "R") {
		if m.shared {
			return nil, 0, fs.ErrNotExist
		}
		return s.openScriptBlob(h.Mailbox(), id) // a mail rule's script (sieve.go)
	}
	blob, part, ok := parseMessageBlob(id)
	if !ok {
		return nil, 0, fs.ErrNotExist
	}
	ix, err := m.index()
	if err != nil {
		return nil, 0, err
	}
	loc, found := ix.byBlob[blob]
	if !found {
		return nil, 0, fs.ErrNotExist
	}
	if part < 0 {
		rc, err := h.OpenMessage(loc.msg)
		return rc, loc.msg.Size, err
	}
	om, err := openMessage(h, loc.msg)
	if err != nil {
		return nil, 0, err
	}
	defer om.close()
	if om.Parsed == nil || part >= len(om.Parsed.Parts) || om.Parsed.Parts[part].Kind == mimeparse.KindMultipart {
		return nil, 0, fs.ErrNotExist
	}
	body, err := mimeparse.DecodeBody(om.ra, om.Parsed.Parts[part], mimeparse.MaxDecodeBytes)
	if err != nil {
		return nil, 0, err
	}
	if body.Truncated {
		return nil, 0, errBlobTooLarge
	}
	return readSeekCloser{bytes.NewReader(body.Data)}, int64(len(body.Data)), nil
}

// parseMessageBlob reads "B<blob>" (part -1) or "B<blob>p<n>".
func parseMessageBlob(id string) (blob string, part int, ok bool) {
	rest, ok := strings.CutPrefix(id, "B")
	if !ok || len(rest) < 32 || !store.ValidBlobID(rest[:32]) {
		return "", 0, false
	}
	blob, suffix := rest[:32], rest[32:]
	if suffix == "" {
		return blob, -1, true
	}
	n, err := strconv.Atoi(strings.TrimPrefix(suffix, "p"))
	if !strings.HasPrefix(suffix, "p") || err != nil || n < 0 || strconv.Itoa(n) != suffix[1:] {
		return "", 0, false
	}
	return blob, n, true
}

// accountBlobs reads the account's blobs for Email/set and Email/import: messages, their parts and uploads.
func (s *Server) accountBlobs(h *store.Handle, ix emailIndex) blobReader {
	messages := messageBlobs(h, ix)
	return func(id string, max int) ([]byte, bool, error) {
		u := uploadOf(id)
		if u == "" {
			return messages(id, max)
		}
		rc, size, err := s.store.OpenUpload(h.Mailbox(), u)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		defer rc.Close()
		if size > int64(max) {
			return nil, false, &buildFail{setError{Type: "tooLarge", Description: "A blob is too large."}}
		}
		data, err := io.ReadAll(io.LimitReader(rc, int64(max)+1))
		if err != nil {
			return nil, false, err
		}
		if len(data) > max {
			return nil, false, &buildFail{setError{Type: "tooLarge", Description: "A blob is too large."}}
		}
		return data, true, nil
	}
}

// --- Blob/copy (RFC 8620, 6.3) ---

func blobCopy(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		FromAccountID *string   `json:"fromAccountId"`
		AccountID     *string   `json:"accountId"`
		BlobIDs       *[]string `json:"blobIds"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	to, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.FromAccountID == nil || a.BlobIDs == nil {
		return nil, invalidArguments("fromAccountId and blobIds are required.")
	}
	if *a.FromAccountID == *a.AccountID {
		return nil, invalidArguments("fromAccountId must be another account.")
	}
	if len(*a.BlobIDs) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet blobs."}
	}
	from, e := c.mailAccount(a.FromAccountID)
	if e != nil {
		return nil, &methodError{Type: "fromAccountNotFound"}
	}
	copied, notCopied := map[string]string{}, map[string]setError{}
	for _, id := range *a.BlobIDs {
		if _, done := copied[id]; done {
			continue
		}
		if !to.mayAny(acl.Insert) {
			notCopied[id] = *forbidden("The account takes no blobs.")
			continue
		}
		rc, _, err := c.srv.openBlob(from, id)
		if err != nil {
			notCopied[id] = setError{Type: "blobNotFound"}
			continue
		}
		up, err := c.srv.store.PutUpload(to.h.Mailbox(), rc, int64(c.srv.cfg.MaxSizeUpload))
		rc.Close()
		switch {
		case errors.Is(err, store.ErrUploadTooLarge):
			notCopied[id] = setError{Type: "tooLarge"}
		case errors.Is(err, store.ErrUploadsFull):
			notCopied[id] = setError{Type: "overQuota", Description: "The account holds the most uploads it can."}
		case err != nil:
			return nil, c.storeFailed(err)
		default:
			copied[id] = "U" + up.ID
		}
	}
	return map[string]any{"fromAccountId": from.id, "accountId": to.id, "copied": orNil(copied), "notCopied": orNil(notCopied)}, nil
}
