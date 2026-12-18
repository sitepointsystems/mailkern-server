// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Part is a node of the JMAP body structure (RFC 8621, 4.1.4): a multipart with its sub-parts, or a leaf. An
// attached message is a leaf (message/rfc822), as JMAP has it.
type Part struct {
	Index                   int // in mimeparse.Message.Parts
	Type, Disposition, Name string
	Multipart               bool
	Children                []*Part
}

func buildTree(msg *mimeparse.Message, idx int) *Part {
	pt := msg.Parts[idx]
	p := &Part{Index: idx, Type: partType(pt), Name: partName(pt), Multipart: pt.Kind == mimeparse.KindMultipart}
	if pt.Disposition != nil {
		p.Disposition = pt.Disposition.Type
	}
	if p.Multipart {
		for _, c := range pt.Children {
			p.Children = append(p.Children, buildTree(msg, c))
		}
	}
	return p
}

func partType(pt mimeparse.Part) string {
	if pt.ContentType.Type == "" {
		return "text/plain"
	}
	return pt.ContentType.Type + "/" + pt.ContentType.Subtype
}

// partName is the file name: the disposition's filename, else the type's name, RFC 2047 words decoded.
func partName(pt mimeparse.Part) string {
	var n string
	if pt.Disposition != nil {
		n, _ = pt.Disposition.Param("filename")
	}
	if n == "" {
		n, _ = pt.ContentType.Param("name")
	}
	if strings.Contains(n, "=?") {
		n = AsText(n)
	}
	return n
}

func isInlineMedia(t string) bool {
	return strings.HasPrefix(t, "image/") || strings.HasPrefix(t, "audio/") || strings.HasPrefix(t, "video/")
}

// parseStructure is the algorithm of RFC 8621, 4.1.4, line for line: text and html are nil where the RFC's are
// null. One thing is added: the RFC appends to a null list for an alternative inside the text or the HTML branch of
// another one; here such a part is an attachment, so it is not lost.
func parseStructure(parts []*Part, multipartType string, inAlternative bool, html, text, attachments *[]*Part) {
	textLength, htmlLength := -1, -1
	if text != nil {
		textLength = len(*text)
	}
	if html != nil {
		htmlLength = len(*html)
	}
	for i, part := range parts {
		isInline := part.Disposition != "attachment" &&
			(part.Type == "text/plain" || part.Type == "text/html" || isInlineMedia(part.Type)) &&
			(i == 0 || (multipartType != "related" && (isInlineMedia(part.Type) || part.Name == "")))
		switch {
		case part.Multipart:
			sub := part.Type[strings.IndexByte(part.Type, '/')+1:]
			parseStructure(part.Children, sub, inAlternative || sub == "alternative", html, text, attachments)
		case isInline:
			if multipartType == "alternative" {
				switch {
				case part.Type == "text/plain" && text != nil:
					*text = append(*text, part)
				case part.Type == "text/html" && html != nil:
					*html = append(*html, part)
				default:
					*attachments = append(*attachments, part)
				}
				continue
			} else if inAlternative {
				if part.Type == "text/plain" {
					html = nil
				}
				if part.Type == "text/html" {
					text = nil
				}
			}
			if text != nil {
				*text = append(*text, part)
			}
			if html != nil {
				*html = append(*html, part)
			}
			if (text == nil || html == nil) && isInlineMedia(part.Type) {
				*attachments = append(*attachments, part)
			}
		default:
			*attachments = append(*attachments, part)
		}
	}
	if multipartType == "alternative" && text != nil && html != nil {
		if textLength == len(*text) && htmlLength != len(*html) {
			*text = append(*text, (*html)[htmlLength:]...)
		}
		if htmlLength == len(*html) && textLength != len(*text) {
			*html = append(*html, (*text)[textLength:]...)
		}
	}
}

// BodyLists are the textBody, htmlBody and attachments lists of RFC 8621, 4.1.4; nil for a message the parser
// refused.
func (m *Message) BodyLists() (text, html, attachments []*Part) {
	if !m.listed && m.Tree != nil {
		m.text, m.html, m.attachments = []*Part{}, []*Part{}, []*Part{}
		parseStructure([]*Part{m.Tree}, "mixed", false, &m.html, &m.text, &m.attachments)
	}
	m.listed = true
	return m.text, m.html, m.attachments
}

// HasAttachment: a part the client offers to download, which an inline picture of an HTML body is not.
func (m *Message) HasAttachment() bool {
	_, _, attachments := m.BodyLists()
	for _, p := range attachments {
		if !(isInlineMedia(p.Type) && p.Disposition != "attachment" && m.Parsed.Parts[p.Index].ContentID != "") {
			return true
		}
	}
	return false
}
