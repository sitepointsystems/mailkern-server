package mimeparse

import "fmt"

// The SMTP reply for a refused message (docs/MAILSERVER.md section 4, stage 6).
const (
	RefusalCode   = 554
	RefusalStatus = "5.6.0"
)

// Refusals: a message beyond tolerance. Parse stops at the first one.
const (
	RefuseHeaderSectionTooLarge = "header_section_too_large" // a header section over MaxHeaderBytes
	RefuseTooManyHeaderFields   = "too_many_header_fields"   // over MaxFields in one header section
	RefuseHeaderFieldTooLong    = "header_field_too_long"    // a field over MaxFieldBytes once unfolded
	RefuseNULInHeader           = "nul_in_header"            // a NUL byte in a header field
	RefuseNestingTooDeep        = "nesting_too_deep"         // a part or an attached message below MaxDepth
	RefuseTooManyParts          = "too_many_parts"           // over MaxParts body parts
)

// Defects: the message is described, and the defect is recorded for the rules of M1.9 to score. Nothing is
// repaired silently: where a defect leads the parser to a reading (a default content type, the first of two
// fields), the defect says so.
const (
	DefectHeaderTooLong            = "header_too_long"               // a header line over 998 bytes (RFC 5322 2.1.1)
	DefectBareCRInHeader           = "bare_cr_in_header"             // a CR not followed by LF in a header line
	DefectBareLFInHeader           = "bare_lf_in_header"             // a header line ending in LF without CR
	DefectControlCharInHeader      = "control_char_in_header"        // a control character other than TAB
	DefectEightBitInHeader         = "eight_bit_in_header"           // a byte over 127; we offer no SMTPUTF8
	DefectMissingHeaderSeparator   = "missing_header_separator"      // a line that is not a field before the blank line; the body starts there
	DefectContinuationWithoutField = "continuation_without_field"    // a header section starting with a folded line
	DefectBadDate                  = "bad_date"                      // Date does not parse
	DefectBadMessageID             = "bad_message_id"                // Message-ID is not <left@right>
	DefectBadFrom                  = "bad_from"                      // From does not parse as an address list
	DefectBadSender                = "bad_sender"                    // Sender is not exactly one address
	DefectBadReplyTo               = "bad_reply_to"                  // Reply-To does not parse
	DefectBadTo                    = "bad_to"                        // To does not parse
	DefectBadCc                    = "bad_cc"                        // Cc does not parse
	DefectMultipleFromNoSender     = "multiple_from_without_sender"  // more than one From address and no Sender (RFC 5322 3.6.2)
	DefectBadMIMEVersion           = "bad_mime_version"              // MIME-Version is not 1.0
	DefectMissingMIMEVersion       = "missing_mime_version"          // MIME fields at the top without MIME-Version
	DefectBadEncodedWord           = "bad_encoded_word"              // an RFC 2047 word whose encoding or charset bytes are invalid
	DefectControlCharInEncodedWord = "control_char_in_encoded_word"  // a decoded word holds a control character
	DefectBadContentType           = "bad_content_type"              // Content-Type does not parse; the part is read as text/plain
	DefectBadContentDisposition    = "bad_content_disposition"       // Content-Disposition does not parse
	DefectDuplicateParameter       = "duplicate_parameter"           // a parameter given twice; the first counts
	DefectUnquotedSpecial          = "unquoted_special_in_parameter" // a parameter value with a special character and no quotes
	DefectBadParameterContinuation = "bad_parameter_continuation"    // RFC 2231 sections missing, or a bad extended value
	DefectUnknownTransferEncoding  = "unknown_transfer_encoding"     // not 7bit, 8bit, binary, quoted-printable or base64
	DefectCompositeWithEncoding    = "composite_with_encoding"       // a multipart or message/rfc822 part with base64 or quoted-printable
	DefectMissingBoundary          = "missing_boundary"              // a multipart without a boundary; read as one leaf
	DefectBadBoundary              = "bad_boundary"                  // over 70 characters, or characters RFC 2046 does not allow
	DefectNestedBoundaryReused     = "nested_boundary_reused"        // a multipart reusing the boundary of one around it
	DefectUnterminatedMultipart    = "unterminated_multipart"        // no closing delimiter before the end or an outer delimiter
	DefectEmptyMultipart           = "empty_multipart"               // a closing delimiter before any part
	DefectBadBcc                   = "bad_bcc"                       // Bcc is neither empty nor an address list
	DefectBadBase64                = "bad_base64"                    // a byte outside the base64 alphabet; ignored as RFC 2045 6.8 says
	DefectBadBase64Padding         = "bad_base64_padding"            // "=" out of place, data after it, or an incomplete last group
	DefectBadQuotedPrintable       = "bad_quoted_printable"          // "=" not followed by two hex digits or a line end; kept as written
	DefectEightBitInSevenBit       = "eight_bit_in_seven_bit"        // a byte over 127 in a body declared 7bit or with no encoding
	DefectBadCharsetBytes          = "bad_charset_bytes"             // a text body whose bytes are not valid in its declared charset
)

// Duplicate fields are named "duplicate_" and the field name in lower case with "-" as "_", for example
// duplicate_from and duplicate_message_id; DuplicateDefect gives the name.
func DuplicateDefect(field string) string {
	b := []byte("duplicate_" + field)
	for i := len("duplicate_"); i < len(b); i++ {
		switch c := b[i]; {
		case c == '-':
			b[i] = '_'
		case 'A' <= c && c <= 'Z':
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// Defect is one kind of defect in one part. Repeats in the same part are counted, not listed, so the list stays
// small whatever the message holds.
type Defect struct {
	Name   string `json:"name"`
	Part   int    `json:"part"`             // index in Message.Parts
	Offset int64  `json:"offset"`           // byte offset in the file of the first occurrence
	Count  int    `json:"count"`            // occurrences in the part
	Detail string `json:"detail,omitempty"` // of the first occurrence: a field name, never message content
}

// Refusal is the error for a message beyond tolerance.
type Refusal struct {
	Name   string
	Part   int
	Offset int64
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("mimeparse: message refused (%s in part %d at byte %d)", r.Name, r.Part, r.Offset)
}

type defectKey struct {
	name string
	part int
}

type defects struct {
	list  []Defect
	index map[defectKey]int
}

func (d *defects) add(name string, part int, offset int64, detail string) {
	k := defectKey{name, part}
	if i, ok := d.index[k]; ok {
		d.list[i].Count++
		return
	}
	if d.index == nil {
		d.index = make(map[defectKey]int)
	}
	d.index[k] = len(d.list)
	d.list = append(d.list, Defect{Name: name, Part: part, Offset: offset, Count: 1, Detail: detail})
}
