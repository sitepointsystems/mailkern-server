// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"html"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// A message of the IMAP store as the Email class shows it ([MS-ASEMAIL], with the body and attachments of
// [MS-ASAIRS]). The message is read from its file, parsed by package mimeparse and never changed: the body a device
// is given is the text part, the HTML part or the whole MIME message, as its BodyPreference and MIMESupport ask.
//
// Ids: an item's ServerId (and a search result's LongId) is "<collection id>:<UID>", the collection id being the
// folder's server id from the device's folder id map (folders.go); an attachment's FileReference is
// "<collection id>:<UID>:<part index>", the part index being mimeparse's.

// Body types ([MS-ASAIRS] 2.2.2.22.1).
const (
	bodyPlain = 1
	bodyHTML  = 2
	bodyRTF   = 3
	bodyMIME  = 4
)

// Limits of the body work for one item.
const (
	maxTextRead = 4 << 20  // decoded text read for one body
	maxMIMERead = 50 << 20 // a whole message given as MIME
	maxPreview  = 255      // [MS-ASAIRS] 2.2.2.38: Preview is at most 255 characters
	previewRead = 16 << 10
	maxUnparsed = 1 << 20 // of a message the parser refused
)

// mailMsg is a message file, open and parsed.
type mailMsg struct {
	m   ext.Message
	rc  io.Closer
	ra  io.ReaderAt
	msg *mimeparse.Message // nil when the message is beyond the parser's limits

	walked        bool
	plain, rich   []bodyPart // what the plain and the HTML body show, in order (walk)
	textIdx       int        // the first text/plain part of plain, -1 for none
	htmlIdx       int        // the first text/html part of rich, -1 for none
	failed        error      // the last text that could not be read from the file
	atts          []int
	inline        map[int]bool
	headerScanned map[string]string
}

var errNoReaderAt = errors.New("eas: the message file cannot be read at offsets")

func openMail(mh ext.Mail, m ext.Message) (*mailMsg, error) {
	rc, err := mh.OpenMessage(m)
	if err != nil {
		return nil, err
	}
	ra, ok := rc.(io.ReaderAt)
	if !ok {
		rc.Close()
		return nil, errNoReaderAt
	}
	mm := &mailMsg{m: m, rc: rc, ra: ra, textIdx: -1, htmlIdx: -1}
	msg, err := mimeparse.ParseStructure(ra, m.Size, mimeparse.DefaultLimits())
	var refused *mimeparse.Refusal
	switch {
	case err == nil:
		mm.msg = msg
	case !errors.As(err, &refused):
		rc.Close()
		return nil, err
	}
	return mm, nil
}

func (mm *mailMsg) close() { mm.rc.Close() }

func partType(pt mimeparse.Part) string {
	if pt.ContentType.Type == "" {
		return "text/plain"
	}
	return pt.ContentType.Type + "/" + pt.ContentType.Subtype
}

func isAttachmentDisposition(pt mimeparse.Part) bool {
	return pt.Disposition != nil && pt.Disposition.Type == "attachment"
}

// bodyPart is a text part shown in the message's body.
type bodyPart struct {
	idx  int
	html bool
}

// walk finds what the body shows and the attachments, close to RFC 8621, 4.1.4 (textBody and htmlBody), so a text a
// person can read in another mail program is never only an attachment here, and never missing:
//
//   - rich and plain are the parts the HTML and the plain body show, in order. They differ only in a
//     multipart/alternative, whose first HTML branch goes to rich and whose first plain one to plain.
//   - Elsewhere every text/plain and text/html leaf that is no attachment is shown, in both: a newsletter's empty text
//     part before its HTML, Apple Mail's HTML before and after a file, a mailing list's footer.
//   - An attachment by its disposition, a later text with a file name, a later part of a multipart/related, every
//     other leaf and every attached message are attachments; those of a multipart/related that have a Content-ID are
//     inline ones.
func (mm *mailMsg) walk() {
	if mm.walked {
		return
	}
	mm.walked, mm.inline = true, map[int]bool{}
	if mm.msg == nil || len(mm.msg.Parts) == 0 {
		return
	}
	named := func(pt mimeparse.Part) bool {
		if pt.Disposition != nil {
			if n, _ := pt.Disposition.Param("filename"); n != "" {
				return true
			}
		}
		n, _ := pt.ContentType.Param("name")
		return n != ""
	}
	var visit func(idx int, related bool) (plain, rich []bodyPart)
	visit = func(idx int, related bool) (plain, rich []bodyPart) {
		sub := mm.msg.Parts[idx].ContentType.Subtype
		for _, c := range mm.msg.Parts[idx].Children {
			cp := mm.msg.Parts[c]
			t := partType(cp)
			var p, r []bodyPart
			switch {
			case cp.Kind == mimeparse.KindMultipart:
				p, r = visit(c, sub == "related")
			case cp.Kind == mimeparse.KindLeaf && !isAttachmentDisposition(cp) && (t == "text/plain" || t == "text/html") &&
				(len(rich) == 0 && len(plain) == 0 || sub == "alternative" || sub != "related" && !named(cp)):
				p = []bodyPart{{c, t == "text/html"}}
				r = p
			default:
				mm.atts = append(mm.atts, c)
				if (sub == "related" || related) && cp.ContentID != "" && !isAttachmentDisposition(cp) {
					mm.inline[c] = true
				}
			}
			if sub != "alternative" {
				plain, rich = append(plain, p...), append(rich, r...)
				continue
			}
			switch isHTML := slices.ContainsFunc(r, func(b bodyPart) bool { return b.html }); {
			case len(r) == 0:
			case isHTML && rich == nil:
				rich = r
			case !isHTML && plain == nil:
				plain = p
			default: // a second form of the same kind
				for _, b := range r {
					mm.atts = append(mm.atts, b.idx)
				}
			}
		}
		if sub == "alternative" {
			if rich == nil {
				rich = plain
			}
			if plain == nil {
				plain = rich
			}
		}
		return plain, rich
	}
	switch pt := mm.msg.Parts[0]; {
	case pt.Kind == mimeparse.KindMultipart:
		mm.plain, mm.rich = visit(0, false)
	case pt.Kind == mimeparse.KindMessage || !strings.HasPrefix(partType(pt), "text/"):
		mm.atts = append(mm.atts, 0)
	default:
		mm.plain = []bodyPart{{0, partType(pt) == "text/html"}}
		mm.rich = mm.plain
	}
	for _, b := range mm.plain {
		if !b.html && mm.textIdx < 0 {
			mm.textIdx = b.idx
		}
	}
	for _, b := range mm.rich {
		if b.html && mm.htmlIdx < 0 {
			mm.htmlIdx = b.idx
		}
	}
}

// header is the first top-level field of that name, unfolded and trimmed, RFC 2047 words not decoded.
func (mm *mailMsg) header(name string) string {
	if mm.msg == nil {
		return ""
	}
	if v, ok := mm.headerScanned[name]; ok {
		return v
	}
	v := ""
	for _, f := range mm.msg.Fields {
		if !strings.EqualFold(f.Name, name) || f.Range.End-f.Range.Start > 64<<10 {
			continue
		}
		b := make([]byte, f.Range.End-f.Range.Start)
		if n, _ := mm.ra.ReadAt(b, f.Range.Start); n == len(b) {
			s := string(b)
			if i := strings.IndexByte(s, ':'); i >= 0 {
				s = s[i+1:]
			}
			s = strings.NewReplacer("\r\n", "", "\n", "", "\r", "").Replace(s)
			v = strings.TrimSpace(s)
		}
		break
	}
	if mm.headerScanned == nil {
		mm.headerScanned = map[string]string{}
	}
	mm.headerScanned[name] = v
	return v
}

func (mm *mailMsg) subject() string {
	if mm.msg == nil || mm.msg.Subject == nil {
		return ""
	}
	return clean(mm.msg.Subject.Decoded)
}

// clean makes a header text safe for WBXML: valid UTF-8 without NUL or other controls but tab.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	return strings.Map(func(r rune) rune {
		if r == '\t' || r >= ' ' && r != 0x7f {
			return r
		}
		return -1
	}, s)
}

// addressText writes an address list as ActiveSync shows it: "\"Name\" <addr>", comma separated.
func addressText(l *mimeparse.AddressList) string {
	if l == nil {
		return ""
	}
	var parts []string
	for _, a := range l.Addresses {
		name := ""
		if a.Name != nil {
			name = clean(a.Name.Decoded)
		}
		addr := clean(a.Addr)
		if name == "" {
			parts = append(parts, addr)
			continue
		}
		parts = append(parts, `"`+strings.ReplaceAll(name, `"`, `'`)+`" <`+addr+`>`)
	}
	return strings.Join(parts, ", ")
}

// displayTo is the names of the To recipients, "; " separated, an address where there is no name.
func displayTo(l *mimeparse.AddressList) string {
	if l == nil {
		return ""
	}
	var parts []string
	for _, a := range l.Addresses {
		if a.Name != nil && strings.TrimSpace(a.Name.Decoded) != "" {
			parts = append(parts, clean(a.Name.Decoded))
		} else {
			parts = append(parts, clean(a.Addr))
		}
	}
	return strings.Join(parts, "; ")
}

// threadTopic is the subject without its reply and forward prefixes.
func threadTopic(s string) string {
	for {
		t := strings.TrimSpace(s)
		low := asciiLower(t) // t is cut at offsets taken from low, so they must line up
		cut := false
		for _, p := range []string{"re:", "fwd:", "fw:", "aw:", "wg:", "sv:", "vs:"} {
			if strings.HasPrefix(low, p) {
				t, cut = t[len(p):], true
				break
			}
		}
		if !cut {
			return t
		}
		s = t
	}
}

// importance is 0 low, 1 normal, 2 high, from Importance or X-Priority.
func (mm *mailMsg) importance() string {
	switch strings.ToLower(mm.header("Importance")) {
	case "high":
		return "2"
	case "low":
		return "0"
	}
	if p := mm.header("X-Priority"); p != "" {
		switch p[0] {
		case '1', '2':
			return "2"
		case '4', '5':
			return "0"
		}
	}
	return "1"
}

func (mm *mailMsg) smime() (signed, encrypted bool) {
	if mm.msg == nil || len(mm.msg.Parts) == 0 {
		return false, false
	}
	t := partType(mm.msg.Parts[0])
	return t == "multipart/signed", t == "application/pkcs7-mime" || t == "application/x-pkcs7-mime"
}

func (mm *mailMsg) messageClass() string {
	switch signed, encrypted := mm.smime(); {
	case signed:
		return "IPM.Note.SMIME.MultipartSigned"
	case encrypted:
		return "IPM.Note.SMIME"
	}
	return "IPM.Note"
}

// text decodes a text part into at most max bytes of UTF-8.
func (mm *mailMsg) text(idx, max int) (string, bool) {
	if idx < 0 || mm.msg == nil {
		return "", false
	}
	tb, err := mimeparse.DecodeText(mm.ra, mm.msg.Parts[idx], max)
	if err != nil {
		mm.failed = err
		return "", false
	}
	return strings.ReplaceAll(tb.Text, "\x00", ""), tb.Truncated
}

// plainText is the message's body as plain text: its plain parts, the HTML ones made text. When that is blank it is
// the HTML body made text, so an empty text part does not hide what the message says.
func (mm *mailMsg) plainText(max int) string {
	mm.walk()
	if mm.msg == nil {
		return mm.unparsed(max)
	}
	s := mm.joinPlain(mm.plain, max)
	if strings.TrimSpace(s) == "" && !slices.Equal(mm.plain, mm.rich) {
		if r := mm.joinPlain(mm.rich, max); strings.TrimSpace(r) != "" {
			return r
		}
	}
	return s
}

func (mm *mailMsg) joinPlain(parts []bodyPart, max int) string {
	var out []string
	for _, b := range parts {
		s, _ := mm.text(b.idx, max)
		if b.html {
			s = mailtext.HTMLToLines(s)
		}
		if len(parts) == 1 {
			return s
		}
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
		if max -= len(s); max <= 0 {
			break
		}
	}
	return strings.Join(out, "\r\n")
}

// richText is the message's body as HTML: its HTML parts as they are, the plain ones made HTML. When that is blank it
// is the plain body made HTML.
func (mm *mailMsg) richText(max int) string {
	mm.walk()
	if mm.msg == nil {
		return plainToHTML(mm.unparsed(max))
	}
	if mm.htmlIdx < 0 {
		return plainToHTML(mm.plainText(max))
	}
	var out strings.Builder
	left := max
	for _, b := range mm.rich {
		if left <= 0 {
			break
		}
		s, _ := mm.text(b.idx, left)
		left -= len(s)
		if !b.html {
			if strings.TrimSpace(s) == "" {
				continue
			}
			s = "<pre>" + html.EscapeString(s) + "</pre>"
		}
		out.WriteString(s)
	}
	s := out.String()
	if blankHTML(s) && !slices.Equal(mm.plain, mm.rich) {
		if t := mm.joinPlain(mm.plain, max); strings.TrimSpace(t) != "" {
			return plainToHTML(t)
		}
	}
	return s
}

// blankHTML tells whether HTML shows nothing: no text and no picture. Only short HTML is looked at.
func blankHTML(s string) bool {
	return len(s) <= 64<<10 && !strings.Contains(asciiLower(s), "<img") && mailtext.Collapse(mailtext.HTMLToLines(s)) == ""
}

// unparsed is the text of a message beyond the parser's limits: what follows its header, as it is in the file.
func (mm *mailMsg) unparsed(max int) string {
	b := mm.raw(int64(min(max, maxUnparsed)))
	if i := bytes.Index(b, []byte("\r\n\r\n")); i >= 0 {
		b = b[i+4:]
	}
	return strings.ReplaceAll(strings.ToValidUTF8(string(b), "�"), "\x00", "")
}

func (mm *mailMsg) preview(n int) string {
	if n <= 0 {
		return ""
	}
	s := mailtext.Collapse(mm.plainText(previewRead))
	if n > maxPreview {
		n = maxPreview
	}
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

// raw reads the first max bytes of the message file.
func (mm *mailMsg) raw(max int64) []byte {
	n := mm.m.Size
	if n > max {
		n = max
	}
	b := make([]byte, n)
	k, _ := mm.ra.ReadAt(b, 0)
	return b[:k]
}

// pickBody chooses the body type for a device's preferences: the whole message where MIME is asked for and allowed
// (MIMESupport 2, or 1 for an S/MIME message), else HTML where asked for, else plain text.
func (mm *mailMsg) pickBody(prefs []bodyPref, mimeSupport int) bodyPref {
	signed, encrypted := mm.smime()
	byType := map[int]bodyPref{}
	for _, p := range prefs {
		if _, ok := byType[p.Type]; !ok {
			byType[p.Type] = p
		}
	}
	if p, ok := byType[bodyMIME]; ok && (mimeSupport == 2 || mimeSupport == 1 && (signed || encrypted)) {
		return p
	}
	if p, ok := byType[bodyHTML]; ok {
		return p
	}
	if p, ok := byType[bodyPlain]; ok {
		return p
	}
	if p, ok := byType[bodyMIME]; ok && len(byType) == 1 {
		// MIME alone without MIMESupport: plain text, with its truncation
		return bodyPref{Type: bodyPlain, Truncation: p.Truncation, AllOrNone: p.AllOrNone, Preview: p.Preview}
	}
	if p, ok := byType[bodyRTF]; ok {
		return bodyPref{Type: bodyPlain, Truncation: p.Truncation, AllOrNone: p.AllOrNone, Preview: p.Preview}
	}
	return bodyPref{Type: bodyPlain}
}

// bodyNode is airsyncbase:Body in the chosen type, truncated as the preference says.
func (mm *mailMsg) bodyNode(p bodyPref, version string) *Node {
	mm.walk()
	var data []byte
	var full int64
	truncated := false
	switch p.Type {
	case bodyMIME:
		full = mm.m.Size
		max := int64(maxMIMERead)
		if p.Truncation > 0 && p.Truncation < max {
			max = p.Truncation
		}
		data = mm.raw(max)
		if full > max { // also a message above maxMIMERead, which was cut without saying so
			data, truncated = cutRune(data), true
		}
	case bodyHTML:
		s := mm.richText(maxTextRead)
		data, full = []byte(s), int64(len(s))
	default:
		s := mm.plainText(maxTextRead)
		data, full = []byte(s), int64(len(s))
	}
	if p.Truncation > 0 && full > p.Truncation {
		truncated = true
		if p.AllOrNone {
			data = nil
		} else if int64(len(data)) > p.Truncation {
			data = data[:p.Truncation]
			for len(data) > 0 && !utf8.Valid(data) {
				data = data[:len(data)-1]
			}
		}
	}
	n := E("AirSyncBase:Body", T("AirSyncBase:Type", strconv.Itoa(p.Type)), T("AirSyncBase:EstimatedDataSize", strconv.FormatInt(full, 10)))
	if truncated {
		n.Children = append(n.Children, T("AirSyncBase:Truncated", "1"))
	}
	if len(data) > 0 {
		d := &Node{Name: "AirSyncBase:Data"}
		if utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 {
			d.Text = string(data)
		} else {
			d.Opaque = data
		}
		n.Children = append(n.Children, d)
	}
	if p.Preview > 0 { // 14.0 and later, which is every version served
		if pv := mm.preview(p.Preview); pv != "" {
			n.Children = append(n.Children, T("AirSyncBase:Preview", pv))
		}
	}
	return n
}

// cutRune takes the start of a character that a cut left at the end of b off it (#2625). A cut in the middle of one
// made a UTF-8 message look like none, so it went as opaque data. A message in another charset may lose its last
// bytes with it; it was cut there anyway.
func cutRune(b []byte) []byte {
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if tail := b[len(b)-i:]; utf8.RuneStart(tail[0]) {
			if !utf8.FullRune(tail) {
				return b[:len(b)-i]
			}
			break
		}
	}
	return b
}

func plainToHTML(s string) string {
	return "<html><body><pre>" + html.EscapeString(s) + "</pre></body></html>"
}

// asciiLower lower-cases the ASCII letters of s and leaves every other byte as it is, so the result has the same
// length and the same offsets as s (strings.ToLower does not: some characters lower to fewer bytes).
func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// renderEmail is emailData for one message, guarded: a panic while rendering (a bug reached by a crafted message)
// is logged with the message's UID only, and ok is false, so the caller skips that one message instead of failing
// the whole command, and the device's next request does not hit it again in a loop.
func (h *Handler) renderEmail(acc Account, uid uint32, mm *mailMsg, colID string, opts syncOptions, version string, drafts bool) (data *Node, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			h.log.Error("activesync message could not be rendered; skipped", "account", acc.Address, "uid", uid, "panic", fmt.Sprint(r))
			data, ok = nil, false
		}
	}()
	data = renderHook(mm, colID, opts, version, drafts)
	if mm.failed != nil {
		h.log.Warn("activesync message text could not be read", "tenant", acc.Tenant, "mailbox", acc.Mailbox.ID, "uid", uid, "error", mm.failed.Error())
	}
	return data, true
}

// renderHook renders a message; tests replace it to make the rendering panic.
var renderHook = (*mailMsg).emailData

// partName is an attachment's file name: the disposition's filename, else the type's name; an attached message
// without one is named by its subject.
func (mm *mailMsg) partName(idx int) string {
	pt := mm.msg.Parts[idx]
	var n string
	if pt.Disposition != nil {
		n, _ = pt.Disposition.Param("filename")
	}
	if n == "" {
		n, _ = pt.ContentType.Param("name")
	}
	if strings.Contains(n, "=?") {
		n = decodeWords(n)
	}
	n = clean(n)
	if n == "" {
		switch {
		case pt.Kind == mimeparse.KindMessage:
			n = "message.eml"
		default:
			n = "attachment"
			if ext := extensionOf(partType(pt)); ext != "" {
				n += ext
			}
		}
	}
	return n
}

// decodeWords decodes RFC 2047 words in a parameter value that a client put there against RFC 2231.
func decodeWords(s string) string {
	field := "Subject: " + s + "\r\n"
	h, _, err := mimeparse.ParseHeaders(strings.NewReader(field), mimeparse.Range{Start: 0, End: int64(len(field))}, mimeparse.DefaultLimits())
	if err != nil || h.Subject == nil {
		return s
	}
	return h.Subject.Decoded
}

func extensionOf(t string) string {
	switch t {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "application/pdf":
		return ".pdf"
	case "text/plain":
		return ".txt"
	case "text/html":
		return ".html"
	case "text/calendar":
		return ".ics"
	}
	return ""
}

// decodedSize is a part's size once its transfer encoding is undone, estimated for base64.
func decodedSize(pt mimeparse.Part) int64 {
	n := pt.Body.End - pt.Body.Start
	if pt.TransferEncoding == "base64" {
		return n * 3 / 4 * 76 / 78 // the line ends are not data
	}
	return n
}

func fileRef(colID string, uid uint32, idx int) string {
	return colID + ":" + strconv.FormatUint(uint64(uid), 10) + ":" + strconv.Itoa(idx)
}

func itemID(colID string, uid uint32) string {
	return colID + ":" + strconv.FormatUint(uint64(uid), 10)
}

// parseItemID reads "<collection id>:<UID>".
func parseItemID(s string) (string, uint32, bool) {
	if len(s) > 2*maxServerID {
		return "", 0, false
	}
	col, u, ok := strings.Cut(s, ":")
	if !ok || col == "" {
		return "", 0, false
	}
	uid, ok := canonicalUint(u, 32)
	if !ok || uid == 0 {
		return "", 0, false
	}
	return col, uint32(uid), true
}

// parseFileRef reads "<collection id>:<UID>:<part index>".
func parseFileRef(s string) (string, uint32, int, bool) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return "", 0, 0, false
	}
	col, uid, ok := parseItemID(s[:i])
	idx, okIdx := canonicalUint(s[i+1:], 32)
	if !ok || !okIdx || idx == 0 || idx > 100000 {
		return "", 0, 0, false
	}
	return col, uid, int(idx), true
}

// canonicalUint reads a decimal number in its canonical form only: ASCII digits, no sign, no whitespace and no
// leading zero unless the number is 0, so that formatting the value gives back s.
func canonicalUint(s string, bitSize int) (uint64, bool) {
	if s == "" || len(s) > 1 && s[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 10, bitSize)
	return n, err == nil
}

func easTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func flagNode(m ext.Message) *Node {
	if m.Flags&ext.FlagFlagged == 0 {
		return E("Email:Flag")
	}
	return E("Email:Flag", T("Email:FlagStatus", "2"), T("Email:FlagType", "Flag for follow up"))
}

func readNode(m ext.Message) *Node {
	if m.Flags&ext.FlagSeen != 0 {
		return T("Email:Read", "1")
	}
	return T("Email:Read", "0")
}

// conversationID is 16 bytes from the message's thread, the same for every message of it.
func conversationID(m ext.Message) []byte {
	sum := sha256.Sum256([]byte("activesync-conversation\x00" + m.Thread))
	return sum[:16]
}

// attachmentsNode lists the attachments, or nil for none.
func (mm *mailMsg) attachmentsNode(colID string) *Node {
	mm.walk()
	if len(mm.atts) == 0 {
		return nil
	}
	n := E("AirSyncBase:Attachments")
	for _, idx := range mm.atts {
		pt := mm.msg.Parts[idx]
		a := E("AirSyncBase:Attachment",
			T("AirSyncBase:DisplayName", mm.partName(idx)),
			T("AirSyncBase:FileReference", fileRef(colID, mm.m.UID, idx)),
			T("AirSyncBase:Method", "1"),
			T("AirSyncBase:EstimatedDataSize", strconv.FormatInt(decodedSize(pt), 10)))
		if cid := clean(strings.Trim(pt.ContentID, "<>")); cid != "" && len(cid) < 256 {
			a.Children = append(a.Children, T("AirSyncBase:ContentId", cid))
		}
		if mm.inline[idx] {
			a.Children = append(a.Children, T("AirSyncBase:IsInline", "1"))
		}
		n.Children = append(n.Children, a)
	}
	return n
}

// emailData is the ApplicationData of a whole message.
func (mm *mailMsg) emailData(colID string, opts syncOptions, version string, drafts bool) *Node {
	d := E("AirSync:ApplicationData")
	add := func(name, v string) {
		if v != "" {
			d.Children = append(d.Children, T(name, v))
		}
	}
	var h mimeparse.Headers
	if mm.msg != nil {
		h = mm.msg.Headers
	}
	add("Email:To", addressText(h.To))
	add("Email:Cc", addressText(h.Cc))
	add("Email:From", addressText(h.From))
	subj := mm.subject()
	add("Email:Subject", subj)
	add("Email:ReplyTo", addressText(h.ReplyTo))
	add("Email:DateReceived", easTime(mm.m.InternalDate))
	add("Email:DisplayTo", displayTo(h.To))
	add("Email:ThreadTopic", threadTopic(subj))
	add("Email:Importance", mm.importance())
	d.Children = append(d.Children, readNode(mm.m))
	if a := mm.attachmentsNode(colID); a != nil {
		d.Children = append(d.Children, a)
	}
	d.Children = append(d.Children, mm.bodyNode(mm.pickBody(opts.Body, opts.MIMESupport), version))
	class, content := mm.messageClass(), "urn:content-classes:message"
	var meeting *Node
	if class == "IPM.Note" {
		if m := mm.meetingOf(); m != nil {
			if c := meetingClass(m); c != "" {
				class = c
				content = "urn:content-classes:calendarmessage" // as in the example of [MS-ASCMD] 4.16.3.2 (#2563)
				meeting = meetingRequestNode(m, version)
			}
		}
	}
	add("Email:MessageClass", class)
	if meeting != nil {
		d.Children = append(d.Children, meeting)
	}
	add("Email:InternetCPID", "65001")
	d.Children = append(d.Children, flagNode(mm.m))
	add("Email:ContentClass", content)
	mm.walk()
	native := "1"
	if mm.htmlIdx >= 0 {
		native = "2"
	}
	add("AirSyncBase:NativeBodyType", native)
	d.Children = append(d.Children, &Node{Name: "Email2:ConversationId", Opaque: conversationID(mm.m)})
	if strings.HasPrefix(version, "16.") {
		draft := "0"
		if mm.m.Flags&ext.FlagDraft != 0 || drafts {
			draft = "1"
		}
		add("Email2:IsDraft", draft)
		if drafts {
			add("Email2:Bcc", addressText(h.Bcc))
		}
	}
	return d
}

// changeData is the ApplicationData of a Change: the read state and the flag.
func changeData(m ext.Message) *Node {
	return E("AirSync:ApplicationData", readNode(m), flagNode(m))
}
