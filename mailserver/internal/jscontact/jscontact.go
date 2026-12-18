// Package jscontact converts between vCard (RFC 6350 and RFC 2426, package vcard) and JSContact (RFC 9553), as
// RFC 9555 describes, for JMAP for contacts (RFC 9610; M7.8 of docs/MAILSERVER.md section 7, work item #463).
// The cards stay stored as vCards, the form CardDAV clients read and write; JMAP shows them as JSContact Card
// objects and writes them back as vCards.
//
// FromVCard reads a card that vcard.Parse and vcard.Validate accepted. ToVCard writes a JSContact Card as a vCard
// of version 4.0 or 3.0 (the version the card was stored in, so a contacts program that wrote 3.0 still reads it)
// and refuses one whose properties are not of their types, naming the property (*Invalid).
//
// What maps (RFC 9555 section 2, both ways): UID, KIND (3.0: X-ADDRESSBOOKSERVER-KIND), MEMBER (3.0:
// X-ADDRESSBOOKSERVER-MEMBER), PRODID, REV (updated), CREATED, LANGUAGE, FN and N (name, with SORT-AS and a
// DERIVED FN), NICKNAME, ORG, TITLE and ROLE (titles), EMAIL, TEL, ADR, IMPP and SOCIALPROFILE (onlineServices),
// URL and CONTACT-URI (links), PHOTO, LOGO and SOUND (media), BDAY, ANNIVERSARY and DEATHDATE (anniversaries),
// CATEGORIES (keywords), NOTE, LANG (preferredLanguages), RELATED (relatedTo), CALURI and FBURL (calendars),
// CALADRURI (schedulingAddresses), KEY (cryptoKeys), SOURCE and ORG-DIRECTORY (directories), EXPERTISE, HOBBY and
// INTEREST (personalInfo). TYPE gives contexts (home is private), features of a phone and the kinds of a
// relation; PREF (3.0: TYPE=pref) gives pref; PROP-ID gives the id of an entry; X-ABLabel in the same group gives
// label. Parameters that do not map are kept in vCardParams, with the group as "group". A vCard property that
// does not map is kept in vCardProps (RFC 9555 section 2.15.1, value type "unknown", the value as written), and
// a JSContact property that does not map in a JSPROP property (section 2.15.2).
//
// Limits: a card is at most vcard.MaxCardBytes, and every list is bounded by the parser; ToVCard refuses more
// than MaxEntries entries of a map, a JSON value nested deeper than MaxDepth in JSPROP, and a value with a control
// character where none may be.
package jscontact

import (
	"fmt"
	"strings"
)

// Limits of ToVCard.
const (
	// MaxEntries is the most entries of one map (emails, phones, …) or members of a list.
	MaxEntries = 1000
	// MaxDepth is the deepest JSON a JSPROP value may nest.
	MaxDepth = 16
	// MaxIDBytes is the longest entry id (an Id of RFC 8620, 1.2).
	MaxIDBytes = 255
)

// Invalid is a JSContact Card ToVCard refuses: Path names the property (a JSON pointer without the leading
// slash, such as "emails/e1/address"); Reason never quotes a value.
type Invalid struct {
	Path   string
	Reason string
}

func (e *Invalid) Error() string { return "jscontact: " + e.Path + ": " + e.Reason }

func invalid(path, format string, a ...any) *Invalid {
	return &Invalid{Path: path, Reason: fmt.Sprintf(format, a...)}
}

// validID: 1 to 255 characters of the base64url alphabet (RFC 8620, 1.2).
func validID(s string) bool {
	if s == "" || len(s) > MaxIDBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// The kinds of each map's entries, from vCard and back.
var (
	cardKinds       = []string{"individual", "group", "org", "location", "device", "application"}
	phoneFeatures   = map[string]string{"voice": "voice", "text": "text", "fax": "fax", "cell": "mobile", "video": "video", "pager": "pager", "textphone": "textphone", "main-number": "main-number"}
	featureTypes    = map[string]string{"voice": "voice", "text": "text", "fax": "fax", "mobile": "cell", "video": "video", "pager": "pager", "textphone": "textphone", "main-number": "main-number"}
	addressContexts = map[string]bool{"billing": true, "delivery": true}
	personalKinds   = map[string]string{"EXPERTISE": "expertise", "HOBBY": "hobby", "INTEREST": "interest"}
	mediaKinds      = map[string]string{"PHOTO": "photo", "LOGO": "logo", "SOUND": "sound"}
	anniversaryKind = map[string]string{"BDAY": "birth", "ANNIVERSARY": "wedding", "DEATHDATE": "death"}
)

// nComponents are the JSContact kinds of N's five components, in order (RFC 9555 section 2.3.1); the order they
// are listed in a Name.
var (
	nKinds     = []string{"surname", "given", "given2", "title", "credential"}
	nameOrder  = []int{3, 1, 2, 0, 4}
	adrKinds   = []string{"postOfficeBox", "apartment", "name", "locality", "region", "postcode", "country"}
	adrToIndex = map[string]int{"postOfficeBox": 0, "apartment": 1, "name": 2, "locality": 3, "region": 4, "postcode": 5, "country": 6}
)

// controlFree reports whether s has no control character (allowNL: but the line feed).
func controlFree(s string, allowNL bool) bool {
	for _, r := range s {
		if r == '\n' && allowNL {
			continue
		}
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return false
		}
	}
	return true
}

func lower(s string) string { return strings.ToLower(s) }
