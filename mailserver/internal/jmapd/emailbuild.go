package jmapd

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Making a message from an Email object (Email/set create, RFC 8621, 4.6; M4.4).
//
//   - The header comes from the convenience properties, "header:Name[:form][:all]" and "headers", each field
//     written in the form it was given in: text and names as RFC 2047 words when they are not ASCII, addresses
//     with net/mail, dates as RFC 5322 dates. A field named twice is refused, and so is any Content-* or
//     MIME-Version field on the Email: the server writes those.
//   - The body is bodyStructure, or textBody, htmlBody and attachments put together as section 4.6 suggests: the
//     text and HTML as multipart/alternative, inline parts with a cid beside the HTML in multipart/related, the
//     rest in multipart/mixed.
//   - A part's content is a bodyValues value (text, as UTF-8: 7bit when it is short ASCII lines, else
//     quoted-printable) or a blob: a message in this mailbox ("B<blob>") or one of its parts ("B<blob>p<n>"),
//     base64 unless it is clean text. Uploads come with M4.6.
//   - Date and Message-ID are added when not given. The whole message is at most maxCreatedEmail bytes, no line
//     is over 998 bytes, and every line ends with CRLF.

const (
	maxCreatedEmail = 20 << 20 // the largest message Email/set or Email/import makes
	maxCreateParts  = 100      // parts in one created message
	maxCreateDepth  = 8        // multipart nesting in one created message
	foldWidth       = 76
	maxHeaderLine   = 998
)

// blobReader gives a blob's content, at most max bytes; ok is false for a blob that is not there.
type blobReader func(blobID string, max int) (data []byte, ok bool, err error)

// buildFail is a reason the object cannot be made into a message: a SetError.
type buildFail struct{ se setError }

func (b *buildFail) Error() string { return b.se.Description }

func failProps(desc string, props ...string) *buildFail {
	return &buildFail{setError{Type: "invalidProperties", Description: desc, Properties: props}}
}

// createPart is an EmailBodyPart given in a create.
type createPart struct {
	prop        string // the property it came from, for errors
	partID      string
	blobID      string
	typ         string
	charset     string
	disposition string
	cid         string
	language    []string
	location    string
	name        string
	fields      []mailtext.Field
	subParts    []*createPart
}

// The EmailBodyPart properties a create may give.
var createPartProps = map[string]bool{"partId": true, "blobId": true, "type": true, "charset": true, "disposition": true,
	"cid": true, "language": true, "location": true, "name": true, "headers": true, "subParts": true, "size": true}

// emailBuilder makes one message.
type emailBuilder struct {
	obj        map[string]json.RawMessage
	values     map[string]bodyValue
	usedValues map[string]bool
	blobs      blobReader
	parts      int
	domain     string // for a Message-ID
	now        time.Time
}

// build makes the message, or says why not.
func (b *emailBuilder) build() ([]byte, *setError) {
	msg, err := b.make()
	if err != nil {
		if bf, ok := err.(*buildFail); ok {
			return nil, &bf.se
		}
		return nil, &setError{Type: "invalidProperties", Description: printable(err.Error(), 200)}
	}
	return msg, nil
}

func (b *emailBuilder) make() ([]byte, error) {
	if raw, ok := b.obj["bodyValues"]; ok {
		if json.Unmarshal(raw, &b.values) != nil {
			return nil, failProps("bodyValues is a map of EmailBodyValue objects.", "bodyValues")
		}
		for id, v := range b.values {
			if v.IsTruncated || v.IsEncodingProblem {
				return nil, failProps("A body value to set is neither truncated nor an encoding problem.", "bodyValues/"+id)
			}
		}
	}
	b.usedValues = map[string]bool{}
	var header bytes.Buffer
	if err := b.writeHeader(&header); err != nil {
		return nil, err
	}
	root, err := b.structure()
	if err != nil {
		return nil, err
	}
	for id := range b.values {
		if !b.usedValues[id] {
			return nil, failProps("A body value no part names.", "bodyValues/"+id)
		}
	}
	var out bytes.Buffer
	out.Write(header.Bytes())
	out.WriteString("MIME-Version: 1.0\r\n")
	if err := b.writePart(&out, root); err != nil {
		return nil, err
	}
	if out.Len() > maxCreatedEmail {
		return nil, &buildFail{setError{Type: "tooLarge", Description: "The message would be over " + strconv.Itoa(maxCreatedEmail) + " bytes."}}
	}
	return out.Bytes(), nil
}

// writeHeader writes the Email's own fields, then Date and Message-ID when they were not given.
func (b *emailBuilder) writeHeader(out *bytes.Buffer) error {
	props := make([]string, 0, len(b.obj))
	for p := range b.obj {
		props = append(props, p)
	}
	slices.Sort(props)
	given := map[string]string{} // field name, lower case, to the property that gave it
	claim := func(field, prop string) error {
		n := strings.ToLower(field)
		if strings.HasPrefix(n, "content-") || n == "mime-version" {
			return failProps("Content-* and MIME-Version fields are written by the server; set them on body parts.", prop)
		}
		if other, ok := given[n]; ok {
			return failProps("The "+field+" field is given twice.", other, prop)
		}
		given[n] = prop
		return nil
	}
	for _, p := range props {
		raw := b.obj[p]
		switch {
		case p == "headers":
			var hs []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			}
			if json.Unmarshal(raw, &hs) != nil {
				return failProps("headers is a list of name and value.", p)
			}
			names := map[string]bool{}
			for _, h := range hs {
				n := strings.ToLower(h.Name)
				if !names[n] {
					if err := claim(h.Name, p); err != nil {
						return err
					}
					names[n] = true
				}
				if err := writeRawField(out, h.Name, h.Value, p); err != nil {
					return err
				}
			}
		case convenience[p] != [2]string{}:
			cv := convenience[p]
			if string(raw) == "null" {
				continue
			}
			if err := claim(cv[0], p); err != nil {
				return err
			}
			if err := writeFormField(out, cv[0], cv[1], raw, p); err != nil {
				return err
			}
		case strings.HasPrefix(p, "header:"):
			hp, ok := parseHeaderProperty(p)
			if !ok {
				return failProps("Not a header property.", p)
			}
			if err := claim(hp.name, p); err != nil {
				return err
			}
			if !hp.all {
				if string(raw) == "null" {
					continue
				}
				if err := writeFormField(out, hp.name, hp.form, raw, p); err != nil {
					return err
				}
				continue
			}
			var vals []json.RawMessage
			if json.Unmarshal(raw, &vals) != nil {
				return failProps("A header property with :all is a list.", p)
			}
			for _, v := range vals {
				if err := writeFormField(out, hp.name, hp.form, v, p); err != nil {
					return err
				}
			}
		}
	}
	if _, ok := given["date"]; !ok {
		writeFolded(out, "Date", " "+b.now.Format(time.RFC1123Z))
	}
	if _, ok := given["message-id"]; !ok {
		var r [12]byte
		_, _ = rand.Read(r[:])
		writeFolded(out, "Message-ID", " <"+hex.EncodeToString(r[:])+"@"+b.domain+">")
	}
	return nil
}

// validFieldName: printable ASCII without a colon (RFC 5322, 3.6.8).
func validFieldName(n string) bool {
	if n == "" || len(n) > 255 {
		return false
	}
	for i := 0; i < len(n); i++ {
		if c := n[i]; c <= ' ' || c >= 0x7f || c == ':' {
			return false
		}
	}
	return true
}

// writeRawField writes a field whose value is given as it is to be written (asRaw): no line over 998 bytes, and
// a line break only where the value folds (CRLF and white space).
func writeRawField(out *bytes.Buffer, name, value, prop string) error {
	if !validFieldName(name) {
		return failProps("A header field name is not printable ASCII without a colon.", prop)
	}
	if !utf8.ValidString(value) {
		return failProps("A header value is not UTF-8.", prop)
	}
	line := len(name) + 1
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c == '\r':
			if i+2 >= len(value) || value[i+1] != '\n' || (value[i+2] != ' ' && value[i+2] != '\t') {
				return failProps("A header value breaks a line other than to fold it.", prop)
			}
			i++
			line = 0
			continue
		case c == '\n' || c == 0 || (c < ' ' && c != '\t'):
			return failProps("A header value holds a control character.", prop)
		}
		if line++; line > maxHeaderLine {
			return failProps("A header line would be over 998 bytes.", prop)
		}
	}
	out.WriteString(name + ":" + value + "\r\n")
	return nil
}

// writeFolded writes name and value, folded before white space so lines stay near foldWidth. value starts with
// a space; a word longer than a line stays whole.
func writeFolded(out *bytes.Buffer, name, value string) {
	out.WriteString(name + ":")
	line := len(name) + 1
	for value != "" {
		// the next piece: the white space before a word, and the word
		i := 1
		for i < len(value) && value[i] != ' ' {
			i++
		}
		piece := value[:i]
		value = value[i:]
		if line+len(piece) > foldWidth && line > len(name)+1 {
			out.WriteString("\r\n")
			line = 0
		}
		out.WriteString(piece)
		line += len(piece)
	}
	out.WriteString("\r\n")
}

// writeFormField writes one field from a value in a parsed form.
func writeFormField(out *bytes.Buffer, name, form string, raw json.RawMessage, prop string) error {
	if !validFieldName(name) {
		return failProps("A header field name is not printable ASCII without a colon.", prop)
	}
	bad := func(what string) error { return failProps("The value is not "+what+".", prop) }
	var value string
	switch form {
	case formRaw:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return bad("a string")
		}
		return writeRawField(out, name, s, prop)
	case formText:
		var s string
		if json.Unmarshal(raw, &s) != nil || !utf8.ValidString(s) {
			return bad("a string")
		}
		value = " " + encodeText(s)
	case formAddresses:
		var list []mailtext.Address
		if json.Unmarshal(raw, &list) != nil || list == nil {
			return bad("a list of EmailAddress objects")
		}
		v, ok := encodeAddresses(list)
		if !ok {
			return bad("a list of valid addresses")
		}
		value = v
	case formGroupedAddresses:
		var groups []addressGroup
		if json.Unmarshal(raw, &groups) != nil || groups == nil {
			return bad("a list of EmailAddressGroup objects")
		}
		var parts []string
		for _, g := range groups {
			v, ok := encodeAddresses(g.Addresses)
			if !ok {
				return bad("a list of valid groups")
			}
			if g.Name == nil {
				if v != "" {
					parts = append(parts, strings.TrimPrefix(v, " "))
				}
				continue
			}
			parts = append(parts, encodePhrase(*g.Name)+":"+v+";")
		}
		value = " " + strings.Join(parts, ", ")
	case formMessageIDs:
		var ids []string
		if json.Unmarshal(raw, &ids) != nil || len(ids) == 0 {
			return bad("a list of message ids")
		}
		for _, id := range ids {
			if !validMessageID(id) {
				return bad("a list of message ids")
			}
			value += " <" + id + ">"
		}
	case formDate:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return bad("a Date")
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil || t.Year() < 1900 || t.Year() > 9999 {
			return bad("a Date")
		}
		value = " " + t.Format(time.RFC1123Z)
	case formURLs:
		var urls []string
		if json.Unmarshal(raw, &urls) != nil || len(urls) == 0 {
			return bad("a list of URLs")
		}
		for i, u := range urls {
			if u == "" || len(u) > 900 || strings.ContainsAny(u, " \t\r\n<>") || !isASCII(u) {
				return bad("a list of URLs")
			}
			if i > 0 {
				value += ","
			}
			value += " <" + u + ">"
		}
	default:
		return bad("in a known form")
	}
	if value == "" {
		value = " "
	}
	writeFolded(out, name, value)
	return nil
}

// validMessageID: an id that a Message-ID, In-Reply-To or References field may be written with.
func validMessageID(id string) bool {
	at := strings.IndexByte(id, '@')
	return at > 0 && at != len(id)-1 && len(id) <= 500 && !strings.ContainsAny(id, " \t\r\n<>\"()") && isASCII(id)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 || s[i] < ' ' {
			return false
		}
	}
	return true
}

// encodeText is unstructured text: line breaks become spaces, and text that is not printable ASCII becomes RFC
// 2047 words.
func encodeText(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(s)
	return mime.QEncoding.Encode("utf-8", s)
}

// encodePhrase is a display name: as it is when it is atoms, quoted when it is other ASCII, RFC 2047 words when
// it is not ASCII.
func encodePhrase(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(s)
	if !isASCII(s) {
		return mime.QEncoding.Encode("utf-8", s)
	}
	atoms := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c == ' ' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-/=?^_`{|}~", c) >= 0) {
			atoms = false
			break
		}
	}
	if atoms && strings.TrimSpace(s) == s && s != "" {
		return s
	}
	return strconv.Quote(s) // ASCII only here: Quote escapes " and \ as RFC 5322 quoted pairs do
}

// validEmail: an ASCII addr-spec that net/mail reads back as itself.
func validEmail(e string) bool {
	if e == "" || len(e) > 254 || !isASCII(e) || strings.ContainsAny(e, " <>,;") {
		return false
	}
	a, err := mail.ParseAddress("<" + e + ">")
	return err == nil && a.Address == e
}

// encodeAddresses is " name <addr>, ..." ("" for none); ok is false for an address that is not valid.
func encodeAddresses(list []mailtext.Address) (string, bool) {
	var parts []string
	for _, a := range list {
		if !validEmail(a.Email) {
			return "", false
		}
		if a.Name != nil && strings.TrimSpace(*a.Name) != "" {
			parts = append(parts, encodePhrase(*a.Name)+" <"+a.Email+">")
		} else {
			parts = append(parts, a.Email)
		}
	}
	if len(parts) == 0 {
		return "", true
	}
	return " " + strings.Join(parts, ", "), true
}

// structure reads the body: bodyStructure, or textBody, htmlBody and attachments.
func (b *emailBuilder) structure() (*createPart, error) {
	_, hasStructure := b.obj["bodyStructure"]
	_, hasText := b.obj["textBody"]
	_, hasHTML := b.obj["htmlBody"]
	_, hasAtt := b.obj["attachments"]
	if hasStructure {
		if hasText || hasHTML || hasAtt {
			return nil, failProps("bodyStructure is given alone, without textBody, htmlBody or attachments.", "bodyStructure")
		}
		return b.readPart(b.obj["bodyStructure"], "bodyStructure", 0)
	}
	list := func(prop string) ([]*createPart, error) {
		raw, ok := b.obj[prop]
		if !ok || string(raw) == "null" {
			return nil, nil
		}
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return nil, failProps(prop+" is a list of EmailBodyPart objects.", prop)
		}
		var out []*createPart
		for _, it := range items {
			p, err := b.readPart(it, prop, 1)
			if err != nil {
				return nil, err
			}
			if p.subParts != nil {
				return nil, failProps("A part of "+prop+" is not multipart.", prop)
			}
			out = append(out, p)
		}
		return out, nil
	}
	text, err := list("textBody")
	if err != nil {
		return nil, err
	}
	html, err := list("htmlBody")
	if err != nil {
		return nil, err
	}
	atts, err := list("attachments")
	if err != nil {
		return nil, err
	}
	switch {
	case len(text) > 1 || len(text) == 1 && text[0].typ != "text/plain":
		return nil, failProps("textBody is at most one text/plain part.", "textBody")
	case len(html) > 1 || len(html) == 1 && html[0].typ != "text/html":
		return nil, failProps("htmlBody is at most one text/html part.", "htmlBody")
	}
	var body *createPart
	switch {
	case len(text) == 1 && len(html) == 1:
		body = &createPart{typ: "multipart/alternative", subParts: []*createPart{text[0], html[0]}}
	case len(text) == 1:
		body = text[0]
	case len(html) == 1:
		body = html[0]
	default:
		empty := ""
		b.values = withValue(b.values, "\x00empty", empty)
		b.usedValues["\x00empty"] = true
		body = &createPart{prop: "textBody", partID: "\x00empty", typ: "text/plain"}
	}
	var inline, rest []*createPart
	for _, a := range atts {
		if a.disposition == "" {
			a.disposition = "attachment"
		}
		if len(html) == 1 && a.cid != "" && a.disposition == "inline" {
			inline = append(inline, a)
		} else {
			rest = append(rest, a)
		}
	}
	if len(inline) > 0 {
		body = &createPart{typ: "multipart/related", subParts: append([]*createPart{body}, inline...)}
	}
	if len(rest) > 0 {
		body = &createPart{typ: "multipart/mixed", subParts: append([]*createPart{body}, rest...)}
	}
	return body, nil
}

func withValue(m map[string]bodyValue, id, v string) map[string]bodyValue {
	if m == nil {
		m = map[string]bodyValue{}
	}
	m[id] = bodyValue{Value: v}
	return m
}

// readPart reads one EmailBodyPart of a create.
func (b *emailBuilder) readPart(raw json.RawMessage, prop string, depth int) (*createPart, error) {
	if b.parts++; b.parts > maxCreateParts {
		return nil, failProps("The message would have more than "+strconv.Itoa(maxCreateParts)+" parts.", prop)
	}
	if depth > maxCreateDepth {
		return nil, failProps("The parts nest too deep.", prop)
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, failProps("A body part is not an object.", prop)
	}
	p := &createPart{prop: prop}
	str := func(k string, into *string) error {
		if v, ok := m[k]; ok && string(v) != "null" {
			if json.Unmarshal(v, into) != nil || !utf8.ValidString(*into) || len(*into) > 1000 {
				return failProps("A body part's "+k+" is not a short string.", prop)
			}
		}
		return nil
	}
	for k, v := range m {
		switch {
		case createPartProps[k]:
		case strings.HasPrefix(k, "header:"):
			hp, ok := parseHeaderProperty(k)
			if !ok {
				return nil, failProps("Not a header property.", prop)
			}
			if strings.HasPrefix(strings.ToLower(hp.name), "content-") {
				return nil, failProps("A part's Content-* fields come from its properties.", prop)
			}
			var buf bytes.Buffer
			vals := []json.RawMessage{v}
			if hp.all && json.Unmarshal(v, &vals) != nil {
				return nil, failProps("A header property with :all is a list.", prop)
			}
			for _, one := range vals {
				if string(one) == "null" {
					continue
				}
				if err := writeFormField(&buf, hp.name, hp.form, one, prop); err != nil {
					return nil, err
				}
			}
			p.fields = append(p.fields, mailtext.Field{Name: hp.name, Value: buf.String()})
		default:
			return nil, failProps("A body part has no property "+printable(k, 60)+".", prop)
		}
	}
	for _, s := range []struct {
		k    string
		into *string
	}{{"partId", &p.partID}, {"blobId", &p.blobID}, {"type", &p.typ}, {"charset", &p.charset}, {"disposition", &p.disposition}, {"cid", &p.cid}, {"location", &p.location}, {"name", &p.name}} {
		if err := str(s.k, s.into); err != nil {
			return nil, err
		}
	}
	p.typ = strings.ToLower(p.typ)
	p.disposition = strings.ToLower(p.disposition)
	if v, ok := m["language"]; ok && string(v) != "null" {
		if json.Unmarshal(v, &p.language) != nil {
			return nil, failProps("A body part's language is a list of strings.", prop)
		}
		for _, l := range p.language {
			if l == "" || len(l) > 35 || strings.Trim(l, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
				return nil, failProps("A body part's language is not a language tag.", prop)
			}
		}
	}
	if v, ok := m["headers"]; ok && string(v) != "null" {
		var hs []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}
		if json.Unmarshal(v, &hs) != nil {
			return nil, failProps("A body part's headers is a list of name and value.", prop)
		}
		for _, h := range hs {
			if strings.HasPrefix(strings.ToLower(h.Name), "content-") || strings.EqualFold(h.Name, "mime-version") {
				return nil, failProps("A part's Content-* fields come from its properties.", prop)
			}
			var buf bytes.Buffer
			if err := writeRawField(&buf, h.Name, h.Value, prop); err != nil {
				return nil, err
			}
			p.fields = append(p.fields, mailtext.Field{Name: h.Name, Value: buf.String()})
		}
	}
	if p.cid != "" && (strings.ContainsAny(p.cid, " \t\r\n<>") || !isASCII(p.cid)) {
		return nil, failProps("A body part's cid is not a content id.", prop)
	}
	if p.location != "" && (strings.ContainsAny(p.location, " \t\r\n") || !isASCII(p.location)) {
		return nil, failProps("A body part's location is not a URL.", prop)
	}
	if p.disposition != "" && p.disposition != "inline" && p.disposition != "attachment" {
		return nil, failProps("A body part's disposition is inline or attachment.", prop)
	}

	if v, ok := m["subParts"]; ok && string(v) != "null" {
		if p.partID != "" || p.blobID != "" || !strings.HasPrefix(p.typ, "multipart/") {
			return nil, failProps("Only a multipart part has subParts, and it has no content of its own.", prop)
		}
		var subs []json.RawMessage
		if json.Unmarshal(v, &subs) != nil || len(subs) == 0 {
			return nil, failProps("subParts is a list of EmailBodyPart objects.", prop)
		}
		for _, s := range subs {
			sp, err := b.readPart(s, prop, depth+1)
			if err != nil {
				return nil, err
			}
			p.subParts = append(p.subParts, sp)
		}
		return p, nil
	}
	switch {
	case strings.HasPrefix(p.typ, "multipart/"):
		return nil, failProps("A multipart part needs subParts.", prop)
	case (p.partID == "") == (p.blobID == ""):
		return nil, failProps("A body part has a partId or a blobId, not both.", prop)
	case p.partID != "":
		if _, ok := b.values[p.partID]; !ok {
			return nil, failProps("partId names no bodyValues entry.", prop)
		}
		if p.typ == "" {
			p.typ = "text/plain"
		}
		if !strings.HasPrefix(p.typ, "text/") || p.charset != "" && !strings.EqualFold(p.charset, "utf-8") {
			return nil, failProps("A part from bodyValues is text, in UTF-8.", prop)
		}
		b.usedValues[p.partID] = true
	default:
		if p.typ == "" {
			p.typ = "application/octet-stream"
		}
	}
	if t, _, err := mime.ParseMediaType(p.typ); err != nil || t != p.typ || strings.Count(p.typ, "/") != 1 {
		return nil, failProps("A body part's type is not a media type.", prop)
	}
	return p, nil
}

// writePart writes a part's Content-* fields, its other fields, a blank line and its body.
func (b *emailBuilder) writePart(out *bytes.Buffer, p *createPart) error {
	params := map[string]string{}
	var body []byte
	cte := ""
	if p.subParts != nil {
		boundary := newBoundary()
		params["boundary"] = boundary
		var inner bytes.Buffer
		for _, sp := range p.subParts {
			inner.WriteString("--" + boundary + "\r\n")
			if err := b.writePart(&inner, sp); err != nil {
				return err
			}
		}
		inner.WriteString("--" + boundary + "--\r\n")
		body = inner.Bytes()
	} else {
		var err error
		if body, cte, err = b.content(p, params); err != nil {
			return err
		}
	}
	if p.name != "" && p.subParts == nil {
		params["name"] = p.name
	}
	ct := mime.FormatMediaType(p.typ, params)
	if ct == "" {
		return failProps("A body part's type or name cannot be written.", p.prop)
	}
	writeFolded(out, "Content-Type", " "+ct)
	if p.disposition != "" {
		dp := map[string]string{}
		if p.name != "" {
			dp["filename"] = p.name
		}
		writeFolded(out, "Content-Disposition", " "+mime.FormatMediaType(p.disposition, dp))
	}
	if p.cid != "" {
		writeFolded(out, "Content-ID", " <"+p.cid+">")
	}
	if len(p.language) > 0 {
		writeFolded(out, "Content-Language", " "+strings.Join(p.language, ", "))
	}
	if p.location != "" {
		writeFolded(out, "Content-Location", " "+p.location)
	}
	if cte != "" {
		out.WriteString("Content-Transfer-Encoding: " + cte + "\r\n")
	}
	for _, f := range p.fields {
		out.WriteString(f.Value)
	}
	out.WriteString("\r\n")
	out.Write(body)
	if out.Len() > maxCreatedEmail+64<<10 {
		return &buildFail{setError{Type: "tooLarge", Description: "The message would be over " + strconv.Itoa(maxCreatedEmail) + " bytes."}}
	}
	return nil
}

// content is a leaf part's encoded body, ending with CRLF, and its transfer encoding.
func (b *emailBuilder) content(p *createPart, params map[string]string) ([]byte, string, error) {
	var data []byte
	if p.partID != "" {
		data = []byte(b.values[p.partID].Value)
		params["charset"] = "utf-8"
	} else {
		d, ok, err := b.blobs(p.blobID, maxCreatedEmail)
		switch {
		case err != nil:
			return nil, "", err
		case !ok:
			return nil, "", &buildFail{setError{Type: "blobNotFound", Description: "A part's blobId is not a blob here.", Properties: []string{p.prop}}}
		}
		data = d
		if p.charset != "" {
			params["charset"] = p.charset
		}
		if p.typ == "message/rfc822" {
			if !cleanLines(data, true) {
				return nil, "", failProps("An attached message must be lines of at most 998 bytes, each ending in CRLF.", p.prop)
			}
			if !bytes.HasSuffix(data, []byte("\r\n")) {
				data = append(data, '\r', '\n')
			}
			if isASCII7(data) {
				return data, "7bit", nil
			}
			return data, "8bit", nil
		}
	}
	if len(data) > maxCreatedEmail {
		return nil, "", &buildFail{setError{Type: "tooLarge", Description: "A part is too large."}}
	}
	if strings.HasPrefix(p.typ, "text/") {
		norm := normalizeLines(data)
		if isASCII7(norm) && cleanLines(norm, false) {
			return norm, "7bit", nil
		}
		if p.partID != "" || utf8.Valid(data) {
			var qp bytes.Buffer
			w := quotedprintable.NewWriter(&qp)
			_, _ = w.Write(norm)
			_ = w.Close()
			if !bytes.HasSuffix(qp.Bytes(), []byte("\r\n")) {
				qp.WriteString("\r\n")
			}
			return qp.Bytes(), "quoted-printable", nil
		}
	}
	enc := base64.StdEncoding.EncodeToString(data)
	var out bytes.Buffer
	out.Grow(len(enc) + len(enc)/38 + 2)
	for len(enc) > 76 {
		out.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	out.WriteString(enc + "\r\n")
	return out.Bytes(), "base64", nil
}

// normalizeLines makes every line break CRLF and ends the text with one.
func normalizeLines(b []byte) []byte {
	s := strings.NewReplacer("\r\n", "\r\n", "\r", "\r\n", "\n", "\r\n").Replace(string(b))
	if s != "" && !strings.HasSuffix(s, "\r\n") {
		s += "\r\n"
	}
	return []byte(s)
}

func isASCII7(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 || c == 0 {
			return false
		}
	}
	return true
}

// cleanLines: every line at most 998 bytes, every CR followed by LF and every LF preceded by CR, no NUL; with
// message, a last line without CRLF is allowed (it gets one).
func cleanLines(b []byte, message bool) bool {
	line := 0
	for i, c := range b {
		switch {
		case c == 0:
			return false
		case c == '\r':
			if i+1 >= len(b) || b[i+1] != '\n' {
				return false
			}
		case c == '\n':
			if i == 0 || b[i-1] != '\r' {
				return false
			}
			line = 0
			continue
		}
		if c != '\r' {
			if line++; line > maxHeaderLine {
				return false
			}
		}
	}
	return message || len(b) == 0 || bytes.HasSuffix(b, []byte("\r\n"))
}

func newBoundary() string {
	var r [15]byte
	_, _ = rand.Read(r[:])
	return "=_mk" + base64.RawURLEncoding.EncodeToString(r[:])
}

// The blob ids a create or an import may name before uploads (M4.6): a message of this mailbox, "B<blob>", and
// one of its parts, "B<blob>p<n>", decoded.
func messageBlobs(h *store.Handle, ix emailIndex) blobReader {
	return func(id string, max int) ([]byte, bool, error) {
		rest, ok := strings.CutPrefix(id, "B")
		if !ok || len(rest) < 32 {
			return nil, false, nil
		}
		blob, part := rest[:32], rest[32:]
		idx := -1
		if part != "" {
			n, err := strconv.Atoi(strings.TrimPrefix(part, "p"))
			if !strings.HasPrefix(part, "p") || err != nil || n < 0 || strconv.Itoa(n) != part[1:] {
				return nil, false, nil
			}
			idx = n
		}
		loc, found := ix.byBlob[blob]
		if !found {
			return nil, false, nil
		}
		if idx < 0 && loc.msg.Size > int64(max) {
			return nil, false, &buildFail{setError{Type: "tooLarge", Description: "A blob is too large."}}
		}
		om, err := openMessage(h, loc.msg)
		if err != nil {
			return nil, false, nil // gone since the index was read
		}
		defer om.close()
		if idx < 0 {
			buf := make([]byte, loc.msg.Size)
			if n, err := om.ra.ReadAt(buf, 0); n != len(buf) {
				return nil, false, err
			}
			return buf, true, nil
		}
		if om.Parsed == nil || idx >= len(om.Parsed.Parts) || om.Parsed.Parts[idx].Kind == mimeparse.KindMultipart {
			return nil, false, nil
		}
		body, err := mimeparse.DecodeBody(om.ra, om.Parsed.Parts[idx], min(max, mimeparse.MaxDecodeBytes))
		if err != nil {
			return nil, false, err
		}
		if body.Truncated {
			return nil, false, &buildFail{setError{Type: "tooLarge", Description: "A blob is too large."}}
		}
		return body.Data, true, nil
	}
}
