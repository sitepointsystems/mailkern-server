package jmapd

import (
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A message's body as JMAP describes it (RFC 8621, 4.1.4): its parts, the text, HTML and attachment lists of
// the RFC's algorithm, body values and the preview. The parts are mimeparse's; a part's id is its index there.

// Limits of the body work for one request.
const (
	maxBodyValue      = 4 << 20  // one body value, whatever the client asks
	maxBodyValueTotal = 16 << 20 // all body values of one Email/get
	previewRunes      = 256
	previewRead       = 16 << 10 // decoded text read for a preview
)

// openedMessage is a message file, open and parsed.
type openedMessage struct {
	*mailtext.Message // its Parsed is nil when the message is beyond the parser's limits
	m                 store.Message
	rc                io.Closer
	ra                io.ReaderAt
	parts             map[int][]mailtext.Field
}

var errNotReaderAt = errors.New("jmapd: the message file cannot be read at offsets")

func openMessage(h *store.Handle, m store.Message) (*openedMessage, error) {
	rc, err := h.OpenMessage(m)
	if err != nil {
		return nil, err
	}
	ra, ok := rc.(io.ReaderAt)
	if !ok {
		rc.Close()
		return nil, errNotReaderAt
	}
	om, err := readMessage(m, ra, rc)
	if err != nil {
		rc.Close()
		return nil, err
	}
	return om, nil
}

// readMessage parses a message read through ra; rc is closed by close.
func readMessage(m store.Message, ra io.ReaderAt, rc io.Closer) (*openedMessage, error) {
	msg, err := mailtext.Read(ra, m.Size)
	if err != nil {
		return nil, err
	}
	return &openedMessage{Message: msg, m: m, rc: rc, ra: ra, parts: map[int][]mailtext.Field{}}, nil
}

func (om *openedMessage) close() { om.rc.Close() }

// partFields are a part's raw header fields.
func (om *openedMessage) partFields(idx int) []mailtext.Field {
	if idx == 0 {
		return om.Fields
	}
	if f, ok := om.parts[idx]; ok {
		return f
	}
	var out []mailtext.Field
	if h, _, err := mimeparse.ParseHeaders(om.ra, om.Parsed.Parts[idx].Header, mimeparse.DefaultLimits()); err == nil {
		out = mailtext.ReadFields(om.ra, h.Fields)
	}
	om.parts[idx] = out
	return out
}

// decodedSize is a part's size after its transfer encoding is undone.
func (om *openedMessage) decodedSize(pt mimeparse.Part) int64 {
	switch pt.TransferEncoding {
	case "base64":
		var n int64
		buf := make([]byte, 32<<10)
		for at := pt.Body.Start; at < pt.Body.End; {
			k, err := om.ra.ReadAt(buf[:min(int64(len(buf)), pt.Body.End-at)], at)
			for _, c := range buf[:k] {
				if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' {
					n++
				}
			}
			at += int64(k)
			if err != nil || k == 0 {
				break
			}
		}
		return n * 3 / 4
	case "quoted-printable":
		if b, err := mimeparse.DecodeBody(om.ra, pt, mimeparse.MaxDecodeBytes); err == nil {
			return int64(len(b.Data))
		}
	}
	return pt.Body.End - pt.Body.Start
}

// The EmailBodyPart properties (RFC 8621, 4.1.4).
var (
	bodyPartProperties     = []string{"partId", "blobId", "size", "headers", "name", "type", "charset", "disposition", "cid", "language", "location", "subParts"}
	defaultBodyPartProps   = []string{"partId", "blobId", "size", "name", "type", "charset", "disposition", "cid", "language", "location"}
	defaultStructureExtras = []string{"subParts"}
)

func partBlobID(blob string, idx int) string { return "B" + blob + "p" + strconv.Itoa(idx) }

// partObject is one EmailBodyPart with the properties asked for; subParts only in the structure.
func (om *openedMessage) partObject(bp *mailtext.Part, props []string, structure bool) map[string]any {
	pt := om.Parsed.Parts[bp.Index]
	out := map[string]any{}
	for _, p := range props {
		switch p {
		case "partId":
			out[p] = nilIf(bp.Multipart, strconv.Itoa(bp.Index))
		case "blobId":
			out[p] = nilIf(bp.Multipart, partBlobID(om.m.Blob, bp.Index))
		case "size":
			if bp.Multipart {
				out[p] = 0
			} else {
				out[p] = om.decodedSize(pt)
			}
		case "headers":
			hs := []map[string]string{}
			for _, f := range om.partFields(bp.Index) {
				hs = append(hs, map[string]string{"name": f.Name, "value": f.Value})
			}
			out[p] = hs
		case "name":
			out[p] = nilIf(bp.Name == "", bp.Name)
		case "type":
			out[p] = bp.Type
		case "charset":
			var cs any
			if strings.HasPrefix(bp.Type, "text/") {
				cs = "us-ascii"
				if v, ok := pt.ContentType.Param("charset"); ok && v != "" {
					cs = v
				}
			}
			out[p] = cs
		case "disposition":
			out[p] = nilIf(bp.Disposition == "", bp.Disposition)
		case "cid":
			cid := strings.Trim(strings.TrimSpace(pt.ContentID), "<>")
			out[p] = nilIf(cid == "", cid)
		case "language":
			if len(pt.Language) == 0 {
				out[p] = nil
			} else {
				out[p] = pt.Language
			}
		case "location":
			out[p] = nilIf(pt.Location == "", pt.Location)
		case "subParts":
			if structure && bp.Multipart {
				subs := []map[string]any{}
				for _, c := range bp.Children {
					subs = append(subs, om.partObject(c, props, true))
				}
				out[p] = subs
			} else if structure {
				out[p] = nil
			}
		default:
			if hp, ok := parseHeaderProperty(p); ok {
				out[p] = hp.value(om.partFields(bp.Index))
			}
		}
	}
	return out
}

func nilIf(cond bool, v any) any {
	if cond {
		return nil
	}
	return v
}

// bodyValue is an EmailBodyValue (RFC 8621, 4.1.4).
type bodyValue struct {
	Value             string `json:"value"`
	IsEncodingProblem bool   `json:"isEncodingProblem"`
	IsTruncated       bool   `json:"isTruncated"`
}

// textOf decodes a text part into at most max bytes of UTF-8.
func (om *openedMessage) textOf(idx, max int) (mimeparse.TextBody, error) {
	return mimeparse.DecodeText(om.ra, om.Parsed.Parts[idx], max)
}

// value is a part's body value within max bytes.
func (om *openedMessage) value(idx, max int) bodyValue {
	if max <= 0 {
		return bodyValue{IsTruncated: true}
	}
	tb, err := om.textOf(idx, max)
	if err != nil {
		return bodyValue{IsEncodingProblem: true}
	}
	return bodyValue{Value: tb.Text, IsEncodingProblem: tb.Undecoded, IsTruncated: tb.Truncated}
}

// preview is the start of the first text body part, as plain text, at most 256 characters (RFC 8621, 4.1.4).
func (om *openedMessage) preview() string {
	text, _, _ := om.BodyLists()
	for _, p := range text {
		if p.Type != "text/plain" && p.Type != "text/html" {
			continue
		}
		tb, err := om.textOf(p.Index, previewRead)
		if err != nil {
			continue
		}
		s := tb.Text
		if p.Type == "text/html" {
			s = mailtext.HTMLToText(s)
		}
		s = mailtext.Collapse(s)
		if utf8.RuneCountInString(s) > previewRunes {
			r := []rune(s)
			s = string(r[:previewRunes])
		}
		return s
	}
	return ""
}
