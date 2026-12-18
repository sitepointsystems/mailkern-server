// Package reportin reads DMARC aggregate reports (RFC 9990, RFC 7489 appendix C) and SMTP TLS reports (RFC 8460)
// that arrive as mail in a mailbox (M6.5, docs/MAILSERVER.md section 7; work item #455).
//
// The delivery hands it each message it stored whose header says it is a report (a Subject with "Report Domain:",
// or a TLS-Report-Domain field). Read parses the message strictly, finds the report among its parts (gzip, zip or
// plain XML for DMARC, gzip or plain JSON for TLS-RPT; the content decides, not the name), unpacks it and reads it
// into a Report: who sent it, about which domain, for which time, the totals and at most MaxRows summary rows. The
// message itself stays in the mailbox as it came.
//
// Reports are the class of input behind memory exhaustion advisories against other mail servers in 2026, so every
// size and count is bounded before it is allocated: the attachment (MaxPartBytes), the unpacked report
// (MaxUnpackedBytes and MaxRatio times the packed size; MaxJSONBytes for TLS-RPT), one zip entry, the XML's depth,
// tokens and values, no DOCTYPE and no entities beyond XML's own five, the records and the rows kept. Anything
// beyond a limit refuses the report, never the mail.
package reportin

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Kinds of report.
const (
	KindDMARC  = "dmarc"
	KindTLSRPT = "tlsrpt"
)

// Limits. Each is a constant: a report that needs more is not one we read.
const (
	// MaxPartBytes is the most a report attachment may decode to before it is unpacked.
	MaxPartBytes = 4 << 20
	// MaxUnpackedBytes is the most a packed report may unpack to; MaxRatio bounds it by the packed size too.
	MaxUnpackedBytes = 32 << 20
	MaxRatio         = 100
	// MaxJSONBytes is the most a TLS report's JSON may be, unpacked.
	MaxJSONBytes = 1 << 20
	// MaxDepth is the deepest an XML element may be nested; the DMARC format needs 5.
	MaxDepth = 16
	// MaxTokens is the most XML tokens a report may have.
	MaxTokens = 2_000_000
	// MaxValueBytes is the longest text an element we read may hold.
	MaxValueBytes = 1024
	// MaxRecords is the most records (DMARC) or failure details (TLS-RPT) a report may have.
	MaxRecords = 50_000
	// MaxPolicies is the most policies a TLS report may have.
	MaxPolicies = 100
	// MaxRows is the most summary rows a Report keeps; the rest is counted in RowsDropped.
	MaxRows = 500
	// MaxCandidates is the most parts of one message tried as a report.
	MaxCandidates = 3
	// MaxHeaderScan is how much of a message's header Looks reads.
	MaxHeaderScan = 256 << 10
	// MaxCount is the most one record may count, and maxTotal the most a report may.
	MaxCount = 1_000_000_000
	maxTotal = 1 << 50
	// MaxSpan is the longest time a report may cover.
	MaxSpan = 366 * 24 * time.Hour
	// maxText is the longest org name or report id kept.
	maxText = 255
)

// ErrNotAReport is a message without a report we can read; the other errors say why a report was refused.
var ErrNotAReport = errors.New("reportin: not a report")

// Refusal is a report beyond a limit or out of its format.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return "reportin: report refused: " + r.Reason }

func refuse(format string, a ...any) error { return &Refusal{Reason: fmt.Sprintf(format, a...)} }

// Report is what a report says, in summary.
type Report struct {
	Kind     string    `json:"kind"`
	Org      string    `json:"org"`
	ReportID string    `json:"report_id"`
	Domain   string    `json:"domain"`
	Begin    time.Time `json:"begin"`
	End      time.Time `json:"end"`
	// Policy is the published DMARC policy (p=) or the TLS policy types, commas between.
	Policy string `json:"policy"`
	// Messages are the DMARC messages or TLS sessions counted; Passed those that passed (DMARC: an aligned DKIM or
	// SPF pass as the reporter evaluated it; TLS: successful sessions), Failed the rest.
	Messages uint64 `json:"messages"`
	Passed   uint64 `json:"passed"`
	Failed   uint64 `json:"failed"`
	// Records are the records or failure details read; Skipped those out of their form, not counted.
	Records int `json:"records"`
	Skipped int `json:"skipped"`
	// Rows sum the records by what they say, largest first; RowsDropped are the rows beyond MaxRows.
	Rows        []Row `json:"rows"`
	RowsDropped int   `json:"rows_dropped"`
}

// Row is one summary row. DMARC rows have SourceIP, Disposition, DKIM, SPF and HeaderFrom; TLS-RPT rows have
// Result, SourceIP (the sending MTA), ReceivingMX and ReceivingIP. Empty fields are left out.
type Row struct {
	Count       uint64 `json:"count"`
	SourceIP    string `json:"source_ip,omitempty"`
	Disposition string `json:"disposition,omitempty"`
	DKIM        string `json:"dkim,omitempty"`
	SPF         string `json:"spf,omitempty"`
	HeaderFrom  string `json:"header_from,omitempty"`
	Result      string `json:"result,omitempty"`
	ReceivingMX string `json:"receiving_mx,omitempty"`
	ReceivingIP string `json:"receiving_ip,omitempty"`
}

// Looks reports whether the message's header says it is a report: a "Report Domain:" in it (RFC 9990 section
// 4.2.1 and RFC 8460 section 5.3 give the Subject that form) or a TLS-Report-Domain field. Only the first
// MaxHeaderScan bytes are read; it is a cheap sieve before Read, never a judgement.
func Looks(r io.ReaderAt, size int64) bool {
	n := min(size, MaxHeaderScan)
	if n <= 0 {
		return false
	}
	buf := make([]byte, n)
	got, err := r.ReadAt(buf, 0)
	if got <= 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return false
	}
	buf = buf[:got]
	if end := bytes.Index(buf, []byte("\r\n\r\n")); end >= 0 {
		buf = buf[:end+2]
	} else if end := bytes.Index(buf, []byte("\n\n")); end >= 0 {
		buf = buf[:end+1]
	}
	lower := bytes.ToLower(buf)
	return bytes.Contains(lower, []byte("report domain:")) || bytes.Contains(lower, []byte("\ntls-report-domain:")) ||
		bytes.HasPrefix(lower, []byte("tls-report-domain:"))
}

// Read finds and reads the report in the message in the first size bytes of r. It returns ErrNotAReport when no
// part is a report, a *Refusal when one is beyond a limit or out of its format, and another error when the message
// cannot be read.
func Read(r io.ReaderAt, size int64) (*Report, error) {
	msg, err := mimeparse.Parse(r, size, mimeparse.DefaultLimits())
	if err != nil {
		var ref *mimeparse.Refusal
		if errors.As(err, &ref) {
			return nil, refuse("the message is beyond the parser's limits")
		}
		return nil, err
	}
	var firstRefusal error
	tried := 0
	for _, pt := range msg.Parts {
		if pt.Kind != mimeparse.KindLeaf || !candidate(pt) {
			continue
		}
		if tried++; tried > MaxCandidates {
			break
		}
		body, err := mimeparse.DecodeBody(r, pt, MaxPartBytes+1)
		if err != nil {
			return nil, err
		}
		if body.Undecoded {
			continue
		}
		if body.Truncated || len(body.Data) > MaxPartBytes {
			if firstRefusal == nil {
				firstRefusal = refuse("the attachment is larger than %d bytes", MaxPartBytes)
			}
			continue
		}
		rep, err := Parse(body.Data)
		if err == nil {
			return rep, nil
		}
		if !errors.Is(err, ErrNotAReport) && firstRefusal == nil {
			firstRefusal = err
		}
	}
	if firstRefusal != nil {
		return nil, firstRefusal
	}
	return nil, ErrNotAReport
}

// candidate: a part whose media type or file name a report is sent as.
func candidate(pt mimeparse.Part) bool {
	switch pt.ContentType.Type + "/" + pt.ContentType.Subtype {
	case "application/gzip", "application/x-gzip", "application/zip", "application/x-zip", "application/x-zip-compressed",
		"text/xml", "application/xml", "application/tlsrpt+gzip", "application/tlsrpt+json":
		return true
	case "application/octet-stream", "application/json", "text/plain":
		name, _ := pt.ContentType.Param("name")
		if pt.Disposition != nil {
			if n, ok := pt.Disposition.Param("filename"); ok {
				name = n
			}
		}
		name = strings.ToLower(name)
		for _, s := range []string{".xml", ".xml.gz", ".zip", ".gz", ".json", ".json.gz"} {
			if strings.HasSuffix(name, s) {
				return true
			}
		}
	}
	return false
}

// Parse reads one report attachment as decoded from its part: gzip, zip or plain, then XML (DMARC) or JSON
// (TLS-RPT), whichever its content is.
func Parse(data []byte) (*Report, error) {
	content, err := unpack(data)
	if err != nil {
		return nil, err
	}
	defer content.Close()
	br := newPeeker(content)
	first, err := br.firstNonSpace()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, ErrNotAReport
		}
		return nil, err
	}
	switch first {
	case '<':
		return parseDMARC(br)
	case '{':
		return parseTLSRPT(br)
	}
	return nil, ErrNotAReport
}

// cleanText is an org name or report id: valid UTF-8 without control characters, spaces trimmed, 1 to maxText bytes.
func cleanText(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxText || !utf8.ValidString(s) {
		return "", false
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f || (c >= 0x80 && c < 0xa0) || c == ' ' || c == ' ' {
			return "", false
		}
	}
	return s, true
}

// domainName is a DNS name in lower case without its final dot: 1 to 253 bytes, labels of 1 to 63 letters, digits,
// hyphens and underscores, at least two labels.
func domainName(s string) (string, bool) {
	s = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	if len(s) < 3 || len(s) > 253 {
		return "", false
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return "", false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return "", false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
				return "", false
			}
		}
	}
	return s, true
}

// ipAddr is an IP address as netip writes it, or false.
func ipAddr(s string) (string, bool) {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || a.Zone() != "" {
		return "", false
	}
	return a.Unmap().String(), true
}

// word is a result or disposition: lower case letters, digits, hyphens and underscores, at most 32; anything else
// is "other", nothing at all "".
func word(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	if len(s) > 32 {
		return "other"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return "other"
		}
	}
	return s
}

// span checks a report's time range.
func span(begin, end time.Time) error {
	switch {
	case begin.Year() < 2000 || end.Year() > 2100:
		return refuse("the date range is out of bounds")
	case end.Before(begin):
		return refuse("the date range ends before it begins")
	case end.Sub(begin) > MaxSpan:
		return refuse("the date range is longer than a year")
	}
	return nil
}

// rows sums records into rows by everything but the count, keeps the largest MaxRows and says how many were dropped.
type rows struct {
	m     map[Row]uint64
	order []Row
}

func (r *rows) add(key Row, n uint64) {
	if r.m == nil {
		r.m = map[Row]uint64{}
	}
	if _, ok := r.m[key]; !ok {
		r.order = append(r.order, key)
	}
	r.m[key] += n
}

func (r *rows) done() ([]Row, int) {
	out := make([]Row, 0, min(len(r.order), MaxRows))
	for _, k := range r.order {
		k.Count = r.m[k]
		out = append(out, k)
	}
	// largest first, then in the order they came: stable
	sortRows(out)
	dropped := 0
	if len(out) > MaxRows {
		dropped = len(out) - MaxRows
		out = out[:MaxRows]
	}
	return out, dropped
}
