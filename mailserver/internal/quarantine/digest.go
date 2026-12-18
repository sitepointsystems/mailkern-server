package quarantine

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The quarantine digest (M6.4; docs/MAILSERVER.md section 4): the control plane writes a plain-text message that
// lists a mailbox's held messages, and mk-mail puts it into that mailbox's Inbox through
// POST /internal/v1/quarantine/digest. Nothing goes out: the digest never leaves the store, never meets the spam
// filter, and costs no sending. mk-mail takes only a message that looks like what the control plane writes
// (CheckDigest), so this call cannot be used to drop arbitrary mail into a mailbox even with the token.

// MaxDigest is the most a digest message may be: 50 entries of a cut subject and an address fit well within it.
const MaxDigest = 64 << 10

// MaxDigestBody is the most a digest request may send: the message escaped in JSON (CR and LF take two bytes
// each, a control character six) and the ids.
const MaxDigestBody = 6*MaxDigest + MaxBody

// MaxDigestLine is the longest line a digest may have, without its CRLF (RFC 5322 section 2.1.1).
const MaxDigestLine = 998

// DigestRequest names the mailbox, the digest (a blob id the control plane derives from the mailbox and the
// period, so a repeat is recognised) and the message.
type DigestRequest struct {
	Tenant  string `json:"tenant"`
	Mailbox string `json:"mailbox"`
	Digest  string `json:"digest"`
	Message string `json:"message"`
}

// Delivered is the answer to a digest: the folder and UID it has, and whether it was there already (UID 0 when
// that copy has been expunged since: a digest is delivered once).
type Delivered struct {
	Folder   string `json:"folder"`
	UID      uint32 `json:"uid"`
	Repeated bool   `json:"repeated"`
}

// digestFields are the header fields a digest must have exactly once.
var digestFields = []string{"from", "to", "subject", "date", "message-id", "auto-submitted"}

func (h *handler) digest(w http.ResponseWriter, r *http.Request) {
	if !h.allowed(w, r) {
		return
	}
	req, err := DecodeDigest(http.MaxBytesReader(w, r.Body, MaxDigestBody))
	if err != nil {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	if h.st == nil {
		answer(w, http.StatusServiceUnavailable, problem{"store_unavailable"})
		return
	}
	mb := store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}
	d, err := h.st.DeliverDigest(mb, req.Digest, []byte(req.Message))
	switch {
	case errors.Is(err, store.ErrOverQuota):
		answer(w, http.StatusConflict, problem{"over_quota"})
	case errors.Is(err, store.ErrFolderFull):
		answer(w, http.StatusConflict, problem{"folder_full"})
	case err != nil:
		h.log.Error("quarantine digest failed", "tenant", mb.Tenant, "mailbox", mb.ID, "digest", req.Digest, "error", err.Error())
		answer(w, http.StatusInternalServerError, problem{"store_error"})
	default:
		h.log.Info("quarantine digest delivered", "tenant", mb.Tenant, "mailbox", mb.ID, "digest", req.Digest, "uid", d.UID, "repeated", d.Repeated)
		answer(w, http.StatusOK, Delivered{Folder: d.Folder, UID: d.UID, Repeated: d.Repeated})
	}
}

// DecodeDigest reads one digest request strictly: one JSON object with exactly the four fields, valid store ids,
// a blob id for the digest, and a message CheckDigest takes.
func DecodeDigest(r io.Reader) (DigestRequest, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxDigestBody+1))
	if err != nil {
		return DigestRequest{}, err
	}
	if len(body) > MaxDigestBody {
		return DigestRequest{}, errors.New("quarantine: the digest request is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req DigestRequest
	if err := dec.Decode(&req); err != nil {
		return DigestRequest{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return DigestRequest{}, errors.New("quarantine: more than one value")
	}
	if !(store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}).Valid() || !store.ValidBlobID(req.Digest) {
		return DigestRequest{}, errors.New("quarantine: not valid store ids")
	}
	if err := CheckDigest([]byte(req.Message)); err != nil {
		return DigestRequest{}, err
	}
	return req, nil
}

// CheckDigest takes only a message of the form the control plane writes: at most MaxDigest bytes of valid UTF-8
// without NUL, every line ended by CRLF and at most MaxDigestLine bytes long, a header section of printable ASCII
// (encoded words for anything else) with From, To, Subject, Date, Message-ID and Auto-Submitted exactly once and
// Auto-Submitted saying auto-generated, then an empty line and a body.
func CheckDigest(msg []byte) error {
	if len(msg) == 0 || len(msg) > MaxDigest {
		return errors.New("quarantine: a digest is 1 byte to 64 KiB")
	}
	if !utf8.Valid(msg) || bytes.IndexByte(msg, 0) >= 0 {
		return errors.New("quarantine: a digest is UTF-8 without NUL")
	}
	if !bytes.HasSuffix(msg, []byte("\r\n")) {
		return errors.New("quarantine: a digest ends with CRLF")
	}
	lines := strings.Split(string(msg[:len(msg)-2]), "\r\n")
	seen := map[string]int{}
	var autoSubmitted string
	inHeader := true
	for i, line := range lines {
		if strings.ContainsAny(line, "\r\n") {
			return errors.New("quarantine: a bare CR or LF in a digest")
		}
		if len(line) > MaxDigestLine {
			return errors.New("quarantine: a digest line is longer than 998 bytes")
		}
		if !inHeader {
			continue
		}
		if line == "" {
			inHeader = false
			continue
		}
		for j := 0; j < len(line); j++ {
			if c := line[j]; c != '\t' && (c < 0x20 || c > 0x7e) {
				return errors.New("quarantine: a digest's header is printable ASCII")
			}
		}
		if line[0] == ' ' || line[0] == '\t' {
			if i == 0 {
				return errors.New("quarantine: a digest starts with a continuation line")
			}
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || name == "" || strings.ContainsAny(name, " \t") {
			return errors.New("quarantine: a digest's header line is not a field")
		}
		key := strings.ToLower(name)
		seen[key]++
		if key == "auto-submitted" {
			autoSubmitted = strings.TrimSpace(value)
		}
	}
	if inHeader {
		return errors.New("quarantine: a digest has no body")
	}
	for _, f := range digestFields {
		if seen[f] != 1 {
			return errors.New("quarantine: a digest has each of From, To, Subject, Date, Message-ID and Auto-Submitted once")
		}
	}
	if !strings.EqualFold(autoSubmitted, "auto-generated") {
		return errors.New("quarantine: a digest is Auto-Submitted: auto-generated")
	}
	return nil
}
