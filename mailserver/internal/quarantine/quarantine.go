// Package quarantine is mk-mail's internal API for the held messages (M1.11 part 3; docs/MAILSERVER.md sections 1
// and 4): the control plane releases a message into its mailbox's Inbox, or removes it, through
// POST /internal/v1/quarantine/release and /delete on the internal port, with the service token it is called
// with in the other direction. /headers (M6.3) answers a summary of a held message's header section for the
// quarantine screen. /digest (M6.4) puts the control plane's digest of held messages into a mailbox's Inbox
// (digest.go). The port is for the container network only and is never published.
package quarantine

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// MaxBody is the most a request may send: three ids and their names.
const MaxBody = 1 << 10

// Store is what the API changes: store.Store.
type Store interface {
	Release(mb store.Mailbox, blob string) (store.Released, error)
	DeleteHeld(mb store.Mailbox, blob string) (bool, error)
	ReadHeld(mb store.Mailbox, blob string, max int64) ([]byte, error)
	DeliverDigest(mb store.Mailbox, id string, msg []byte) (store.Digest, error)
}

// Request names one held message by its store ids, as the quarantined trace event did.
type Request struct {
	Tenant  string `json:"tenant"`
	Mailbox string `json:"mailbox"`
	Blob    string `json:"blob"`
}

// Released is the answer to a release: the folder and the UID the message has now.
type Released struct {
	Folder string `json:"folder"`
	UID    uint32 `json:"uid"`
}

// Deleted is the answer to a removal: false when the quarantine held no such message (it is gone either way).
type Deleted struct {
	Deleted bool `json:"deleted"`
}

// Handler serves the API with the token; a nil store (the store did not open) answers 503. The token must be set:
// without one the daemon does not mount the API.
func Handler(st Store, token string, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	h := &handler{st: st, token: []byte(token), log: log}
	mux.HandleFunc("/internal/v1/quarantine/release", h.guard(h.release))
	mux.HandleFunc("/internal/v1/quarantine/delete", h.guard(h.delete))
	mux.HandleFunc("/internal/v1/quarantine/headers", h.guard(h.headers))
	mux.HandleFunc("/internal/v1/quarantine/digest", h.digest)
	return mux
}

type handler struct {
	st    Store
	token []byte
	log   *slog.Logger
}

// allowed checks the service token, in constant time, and the method; it answers a refusal itself.
func (h *handler) allowed(w http.ResponseWriter, r *http.Request) bool {
	given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(h.token) == 0 || subtle.ConstantTimeCompare([]byte(given), h.token) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		answer(w, http.StatusUnauthorized, problem{"unauthenticated"})
		return false
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		answer(w, http.StatusMethodNotAllowed, problem{"method_not_allowed"})
		return false
	}
	return true
}

func (h *handler) guard(next func(http.ResponseWriter, store.Mailbox, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.allowed(w, r) {
			return
		}
		req, err := Decode(http.MaxBytesReader(w, r.Body, MaxBody))
		if err != nil {
			answer(w, http.StatusBadRequest, problem{"invalid_request"})
			return
		}
		if h.st == nil {
			answer(w, http.StatusServiceUnavailable, problem{"store_unavailable"})
			return
		}
		next(w, store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}, req.Blob)
	}
}

func (h *handler) release(w http.ResponseWriter, mb store.Mailbox, blob string) {
	m, err := h.st.Release(mb, blob)
	switch {
	case errors.Is(err, store.ErrNotHeld):
		answer(w, http.StatusNotFound, problem{"not_held"})
	case errors.Is(err, store.ErrOverQuota):
		answer(w, http.StatusConflict, problem{"over_quota"})
	case err != nil:
		h.log.Error("quarantine release failed", "tenant", mb.Tenant, "mailbox", mb.ID, "blob", blob, "error", err.Error())
		answer(w, http.StatusInternalServerError, problem{"store_error"})
	default:
		h.log.Info("quarantined message released", "tenant", mb.Tenant, "mailbox", mb.ID, "blob", blob, "uid", m.UID)
		answer(w, http.StatusOK, Released{Folder: m.Folder, UID: m.UID})
	}
}

func (h *handler) delete(w http.ResponseWriter, mb store.Mailbox, blob string) {
	gone, err := h.st.DeleteHeld(mb, blob)
	if err != nil {
		h.log.Error("quarantine removal failed", "tenant", mb.Tenant, "mailbox", mb.ID, "blob", blob, "error", err.Error())
		answer(w, http.StatusInternalServerError, problem{"store_error"})
		return
	}
	h.log.Info("quarantined message removed", "tenant", mb.Tenant, "mailbox", mb.ID, "blob", blob, "held", gone)
	answer(w, http.StatusOK, Deleted{Deleted: gone})
}

// headers answers the summary of a held message's header section (M6.3), for the quarantine screen: the subject,
// the addresses, the date and the Message-ID, decoded and cut (Summarize). The body is never read or sent.
func (h *handler) headers(w http.ResponseWriter, mb store.Mailbox, blob string) {
	b, err := h.st.ReadHeld(mb, blob, MaxHeaderRead)
	switch {
	case errors.Is(err, store.ErrNotHeld):
		answer(w, http.StatusNotFound, problem{"not_held"})
	case err != nil:
		h.log.Error("quarantine header read failed", "tenant", mb.Tenant, "mailbox", mb.ID, "blob", blob, "error", err.Error())
		answer(w, http.StatusInternalServerError, problem{"store_error"})
	default:
		answer(w, http.StatusOK, Summarize(b))
	}
}

// Decode reads one request strictly: one JSON object with exactly the three fields, valid store ids and a blob id.
func Decode(r io.Reader) (Request, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxBody+1))
	if err != nil {
		return Request{}, err
	}
	if len(body) > MaxBody {
		return Request{}, errors.New("quarantine: the request is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req Request
	if err := dec.Decode(&req); err != nil {
		return Request{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Request{}, errors.New("quarantine: more than one value")
	}
	if !(store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}).Valid() || !store.ValidBlobID(req.Blob) {
		return Request{}, errors.New("quarantine: not valid store ids")
	}
	return req, nil
}

type problem struct {
	Error string `json:"error"`
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(encode(v))
}

// encode writes v as JSON and a line break. <, > and & stay as they are (the control plane reads JSON, never HTML),
// so a header summary's escaping costs at most twice its bytes and the answer stays under 64 KiB.
func encode(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return b.Bytes()
}
