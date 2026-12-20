package spam

import (
	"bytes"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Limits of what the rules decode: at most MaxPartScan bytes of one part and MaxScan of one message. A part past
// the budget is not read; the rules never hold more.
const (
	MaxPartScan = 1 << 20
	MaxScan     = 8 << 20
	// MaxHits bounds the rules recorded for one message.
	MaxHits = 32
)

// gtube is the test string of the Apache SpamAssassin documentation, built from parts so it does not mark this
// file itself.
var gtube = []byte("XJS*C4JDBQADN1.NSBN3*2IDNEN*GTUBE-STANDARD-" + "ANTI-UBE-TEST-EMAIL*C.34X")

// Input is what the rules read.
type Input struct {
	Message *mimeparse.Message
	File    io.ReaderAt // the message file Message describes
	Now     time.Time
	// From the session.
	NullSender bool
	Recipients int
	SPF        string // the SPF result; "" when it was not checked
	// DMARCChecked: DMARCNone says no author domain had a policy; DMARCQuarantine that one failed under quarantine.
	DMARCChecked, DMARCNone, DMARCQuarantine bool
	// The connection's checks (#1554): the reverse DNS result ("none", "mismatch" score; "" when it was not checked
	// or not scored, and "pass" or "temperror" never do), and the HELO name's.
	RDNS        string
	HeloOurName bool // the HELO names our own host or address, from outside
	HeloNotFQDN bool // the HELO is neither a full domain name nor an address literal
	// Extra are hits scored outside the rules: the blocklists set to score (#1554), one per list that lists the client.
	Extra []Hit
}

// Rule is one test with its score.
type Rule struct {
	Name  string
	Score Score
	About string
	test  func(*scan) bool
}

// Rules are the M1 starting set (section 4, "Rules"), GTUBE first.
var Rules = []Rule{
	{"gtube", GTUBEScore, "the GTUBE test string in a decoded body", (*scan).gtube},
	{"date_missing", 10, "no Date field", func(s *scan) bool { return s.in.Message.Date == nil }},
	{"date_in_future", 15, "a Date more than 7 days ahead", (*scan).dateInFuture},
	{"message_id_missing", 10, "no Message-ID field", func(s *scan) bool { return s.in.Message.MessageID == nil }},
	{"from_missing", 20, "no From field", func(s *scan) bool { return s.in.Message.FromFields == 0 }},
	{"from_multiple", 20, "more than one From field", func(s *scan) bool { return s.in.Message.FromFields > 1 }},
	{"from_unreadable", 20, "a From field that does not parse", (*scan).fromUnreadable},
	{"from_name_other_address", 25, "a display name holding another address than the From's own", (*scan).fromNameOtherAddress},
	{"html_only", 10, "an HTML body without a text part", (*scan).htmlOnly},
	{"html_little_text", 10, "an HTML body with under 100 visible characters", (*scan).htmlLittleText},
	{"link_text_other_domain", 30, "a link whose text is a URL on another host than its target", (*scan).linkTextOtherDomain},
	{"executable_attachment", 50, "an executable attachment, by name or content", (*scan).executable},
	{"executable_in_disk_image", 50, "a disk image (.iso, .img) holding an executable", (*scan).executableInImage},
	{"charset_mismatch", 5, "a text body whose bytes are not valid in its declared charset", (*scan).charsetMismatch},
	{"null_sender_many_recipients", 20, "a null sender with more than one recipient", func(s *scan) bool { return s.in.NullSender && s.in.Recipients > 1 }},
	{"spf_softfail", 10, "SPF softfail", func(s *scan) bool { return s.in.SPF == "softfail" }},
	{"spf_fail_without_dmarc", 30, "SPF fail where the From domain has no DMARC policy", func(s *scan) bool {
		return s.in.SPF == "fail" && s.in.DMARCChecked && s.in.DMARCNone
	}},
	{"dmarc_quarantine", 50, "DMARC failed under the From domain's quarantine policy", func(s *scan) bool { return s.in.DMARCQuarantine }},
	{"rdns_none", 10, "the client's IP has no reverse DNS", func(s *scan) bool { return s.in.RDNS == "none" }},
	{"rdns_mismatch", 5, "no reverse DNS name of the client's IP resolves back to it", func(s *scan) bool { return s.in.RDNS == "mismatch" }},
	{"helo_is_our_name", 25, "a client from outside named our own host or address in HELO", func(s *scan) bool { return s.in.HeloOurName }},
	{"helo_not_fqdn", 5, "a HELO name that is not a full domain name or an address literal", func(s *scan) bool { return s.in.HeloNotFQDN }},
}

// Evaluate runs every rule. A read error of the message file is returned; the rules that ran are not.
func Evaluate(in Input) (Result, error) {
	s := &scan{in: in, budget: MaxScan, decoded: map[int][]byte{}}
	var r Result
	for _, rule := range Rules {
		if rule.test(s) {
			if len(r.Hits) < MaxHits {
				r.Hits = append(r.Hits, Hit{rule.Name, rule.Score})
			}
			r.Score += rule.Score
		}
		if s.err != nil {
			return Result{}, s.err
		}
	}
	for _, h := range in.Extra {
		if len(r.Hits) < MaxHits {
			r.Hits = append(r.Hits, h)
		}
		r.Score += h.Score
	}
	return r, nil
}

// scan holds what the rules decoded, so each part is read once.
type scan struct {
	in      Input
	budget  int
	decoded map[int][]byte
	err     error
}

// body decodes a leaf part, within the budget; nil when it is past it.
func (s *scan) body(i int) []byte {
	if b, ok := s.decoded[i]; ok {
		return b
	}
	var out []byte
	if s.budget > 0 && s.err == nil {
		b, err := mimeparse.DecodeBody(s.in.File, s.in.Message.Parts[i], min(MaxPartScan, s.budget))
		if err != nil {
			s.err = err
			return nil
		}
		out = b.Data
		s.budget -= len(out)
	}
	s.decoded[i] = out
	return out
}

// leaves are the indexes of the parts that have a body of their own.
func (s *scan) leaves() []int {
	var out []int
	for i, p := range s.in.Message.Parts {
		if p.Kind == mimeparse.KindLeaf {
			out = append(out, i)
		}
	}
	return out
}

func attachment(p mimeparse.Part) bool {
	return p.Disposition != nil && p.Disposition.Type == "attachment" || filename(p) != ""
}

// filename is a part's file name, from Content-Disposition or the Content-Type name, in lower case.
func filename(p mimeparse.Part) string {
	if p.Disposition != nil {
		if v, ok := p.Disposition.Param("filename"); ok && v != "" {
			return strings.ToLower(v)
		}
	}
	v, _ := p.ContentType.Param("name")
	return strings.ToLower(v)
}

func (s *scan) gtube() bool {
	for _, i := range s.leaves() {
		if bytes.Contains(s.body(i), gtube) {
			return true
		}
	}
	return false
}

func (s *scan) dateInFuture() bool {
	d := s.in.Message.Date
	return d != nil && d.Valid && d.Time != nil && d.Time.After(s.in.Now.Add(7*24*time.Hour))
}

func (s *scan) fromUnreadable() bool {
	f := s.in.Message.From
	return f != nil && (f.Malformed || len(f.Addresses) == 0)
}

var addressInText = regexp.MustCompile(`[A-Za-z0-9._%+\-]{1,64}@[A-Za-z0-9\-]{1,63}(\.[A-Za-z0-9\-]{1,63})+`)

func (s *scan) fromNameOtherAddress() bool {
	f := s.in.Message.From
	if f == nil {
		return false
	}
	for _, a := range f.Addresses {
		if a.Name == nil {
			continue
		}
		for _, in := range addressInText.FindAllString(a.Name.Decoded, 10) {
			if !strings.EqualFold(in, a.Addr) {
				return true
			}
		}
	}
	return false
}

// text parts that are the message, not attachments
func (s *scan) bodies(subtype string) []int {
	var out []int
	for _, i := range s.leaves() {
		p := s.in.Message.Parts[i]
		if p.ContentType.Type == "text" && p.ContentType.Subtype == subtype && !attachment(p) {
			out = append(out, i)
		}
	}
	return out
}

func (s *scan) htmlOnly() bool {
	return len(s.bodies("html")) > 0 && len(s.bodies("plain")) == 0
}

func (s *scan) htmlLittleText() bool {
	for _, i := range s.bodies("html") {
		if b := s.body(i); b != nil && visibleRunes(b, 100) < 100 {
			return true
		}
	}
	return false
}

func (s *scan) linkTextOtherDomain() bool {
	for _, i := range s.bodies("html") {
		for _, l := range links(s.body(i)) {
			shown, ok := linkHost(l.text)
			if !ok {
				continue
			}
			target, ok := linkHost(l.href)
			if ok && target != shown {
				return true
			}
		}
	}
	return false
}

var executableNames = []string{".exe", ".scr", ".js", ".vbs", ".bat", ".cmd", ".com", ".pif", ".msi", ".jse", ".wsf", ".lnk", ".hta"}

func (s *scan) executable() bool {
	for _, i := range s.leaves() {
		p := s.in.Message.Parts[i]
		if slices.Contains(executableNames, path.Ext(filename(p))) {
			return true
		}
		if attachment(p) || p.ContentType.Type == "application" {
			if b := s.body(i); len(b) >= 2 && b[0] == 'M' && b[1] == 'Z' {
				return true
			}
		}
	}
	return false
}

// executableInImage: an ISO 9660 image names its files "NAME.EXT;1", in ASCII and, with Joliet, in UTF-16BE.
// The directories of a small image are near its start, within the part's scan.
func (s *scan) executableInImage() bool {
	for _, i := range s.leaves() {
		p := s.in.Message.Parts[i]
		ext := path.Ext(filename(p))
		if ext != ".iso" && ext != ".img" && !(p.ContentType.Type == "application" && p.ContentType.Subtype == "x-iso9660-image") {
			continue
		}
		b := bytes.ToUpper(s.body(i))
		for _, e := range executableNames {
			name := strings.ToUpper(e) + ";1"
			if bytes.Contains(b, []byte(name)) || bytes.Contains(b, utf16be(name)) {
				return true
			}
		}
	}
	return false
}

func utf16be(s string) []byte {
	out := make([]byte, 0, 2*len(s))
	for i := 0; i < len(s); i++ {
		out = append(out, 0, s[i])
	}
	return out
}

func (s *scan) charsetMismatch() bool {
	return slices.ContainsFunc(s.in.Message.Defects, func(d mimeparse.Defect) bool { return d.Name == mimeparse.DefectBadCharsetBytes })
}
