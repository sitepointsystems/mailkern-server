package controlplane

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The delivery reports for mailbox senders (M2.5, docs/MAILSERVER.md section 5, "Bounces and feedback"): a message
// a mailbox sent that did not reach a recipient, or is still delayed after a day, has a report waiting in the control
// plane. Reports asks for the waiting ones; ReportDone confirms one once its notification is in the inbound spool.
// Nothing of it is cached.

// Limits of a report answer.
const (
	MaxReports       = 50
	maxReportID      = 40
	maxDiagnostic    = 1000
	maxReportSubject = 2000
	maxMessageID     = 255
	MaxReportHeaders = 8 << 10
)

var (
	reportIDForm = regexp.MustCompile(`^rpt_[0-9A-HJKMNP-TV-Z]{26}$`)
	statusForm   = regexp.MustCompile(`^[245]\.[0-9]{1,3}\.[0-9]{1,3}$`)
)

// Report is one waiting delivery report.
type Report struct {
	ID         string
	Failed     bool // true: the message did not reach the recipient; false: it is still delayed
	Mailbox    string
	Recipient  string
	Status     string // RFC 3463, 5.x.x when failed, 4.x.x when delayed
	Diagnostic string // what the receiving side or the sending service said; may be empty
	OccurredAt time.Time
	MessageID  string // the message's Message-ID header, with its angle brackets; may be empty
	Subject    string
	SentAt     time.Time
	Headers    string // the message's header section, CRLF line ends; empty when no longer stored
}

type wireReports struct {
	Reports []struct {
		ID         string  `json:"id"`
		Kind       string  `json:"kind"`
		Mailbox    string  `json:"mailbox"`
		Recipient  string  `json:"recipient"`
		Status     string  `json:"status"`
		Diagnostic *string `json:"diagnostic"`
		OccurredAt string  `json:"occurred_at"`
		Message    struct {
			ID        string `json:"id"`
			MessageID string `json:"message_id"`
			Subject   string `json:"subject"`
			SentAt    string `json:"sent_at"`
		} `json:"message"`
		Headers *string `json:"headers"`
	} `json:"reports"`
}

// Reports asks for at most limit waiting reports, oldest first.
func (c *Client) Reports(ctx context.Context, limit int) ([]Report, error) {
	if limit < 1 || limit > MaxReports {
		return nil, fmt.Errorf("controlplane: a report limit of 1 to %d", MaxReports)
	}
	u := *c.base
	u.Path = "/internal/v1/reports"
	u.RawQuery = url.Values{"limit": {strconv.Itoa(limit)}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	status, body, err := c.send(c.http, req)
	switch {
	case err != nil:
		return nil, err
	case status != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	reports, err := DecodeReports(body)
	if err == nil && len(reports) > limit {
		err = fmt.Errorf("%w: more reports than asked for", ErrUnavailable)
	}
	return reports, err
}

// ReportDone confirms a report. An unknown report is not an error: it may have been closed meanwhile.
func (c *Client) ReportDone(ctx context.Context, id string) error {
	if !reportIDForm.MatchString(id) {
		return fmt.Errorf("controlplane: a bad report id")
	}
	status, body, err := c.do(ctx, http.MethodPost, "/internal/v1/reports/"+id+"/done", nil)
	switch {
	case err != nil:
		return err
	case status == http.StatusNotFound:
		if _, perr := problemCode(body); perr != nil {
			return perr
		}
		return nil
	case status == http.StatusNoContent:
		return nil
	}
	return fmt.Errorf("%w: status %d", ErrUnavailable, status)
}

// DecodeReports reads and checks a reports answer: every field in its form and within its limits, or nothing.
func DecodeReports(data []byte) ([]Report, error) {
	var w wireReports
	if err := decodeStrict(data, &w); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Reports == nil || len(w.Reports) > MaxReports {
		return nil, fmt.Errorf("%w: no reports list or too many", ErrUnavailable)
	}
	out := make([]Report, 0, len(w.Reports))
	seen := map[string]bool{}
	for _, r := range w.Reports {
		rep := Report{ID: r.ID, Failed: r.Kind == "failed", Mailbox: r.Mailbox, Recipient: r.Recipient, Status: r.Status,
			MessageID: r.Message.MessageID, Subject: r.Message.Subject}
		var err1, err2 error
		rep.OccurredAt, err1 = time.Parse(time.RFC3339Nano, r.OccurredAt)
		rep.SentAt, err2 = time.Parse(time.RFC3339Nano, r.Message.SentAt)
		if r.Diagnostic != nil {
			rep.Diagnostic = *r.Diagnostic
		}
		if r.Headers != nil {
			rep.Headers = *r.Headers
		}
		switch {
		case !reportIDForm.MatchString(r.ID) || seen[r.ID]:
			return nil, fmt.Errorf("%w: a bad or repeated report id", ErrUnavailable)
		case r.Kind != "failed" && r.Kind != "delayed":
			return nil, fmt.Errorf("%w: an unknown kind", ErrUnavailable)
		case !mailAddress(r.Mailbox) || !mailAddress(r.Recipient):
			return nil, fmt.Errorf("%w: a bad address", ErrUnavailable)
		case !statusForm.MatchString(r.Status) || (rep.Failed && r.Status[0] != '5') || (!rep.Failed && r.Status[0] != '4'):
			return nil, fmt.Errorf("%w: a bad status", ErrUnavailable)
		case err1 != nil || err2 != nil:
			return nil, fmt.Errorf("%w: a bad time", ErrUnavailable)
		case len(rep.Diagnostic) > maxDiagnostic || !utf8.ValidString(rep.Diagnostic):
			return nil, fmt.Errorf("%w: a bad diagnostic", ErrUnavailable)
		case len(rep.Subject) > maxReportSubject || !utf8.ValidString(rep.Subject):
			return nil, fmt.Errorf("%w: a bad subject", ErrUnavailable)
		case len(rep.MessageID) > maxMessageID || !printableOrEmpty(rep.MessageID):
			return nil, fmt.Errorf("%w: a bad Message-ID", ErrUnavailable)
		case len(rep.Headers) > MaxReportHeaders || !utf8.ValidString(rep.Headers) || (rep.Headers != "" && !headerSection(rep.Headers)):
			return nil, fmt.Errorf("%w: a bad header section", ErrUnavailable)
		}
		seen[r.ID] = true
		out = append(out, rep)
	}
	return out, nil
}

// mailAddress: local@domain, printable ASCII without space, angle brackets or quotes, at most 254 bytes.
func mailAddress(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && local != "" && domain != "" && !strings.Contains(domain, "@") && len(s) <= maxAddress && printable(s) &&
		!strings.ContainsAny(s, `<>"\`)
}

func printableOrEmpty(s string) bool { return s == "" || printable(s) }

// headerSection: lines that end with CRLF and no bare CR or LF, ending with CRLF; every line a field or its
// continuation.
func headerSection(s string) bool {
	if !strings.HasSuffix(s, "\r\n") || strings.Contains(s, "\r\n\r\n") {
		return false
	}
	for _, line := range strings.Split(strings.TrimSuffix(s, "\r\n"), "\r\n") {
		if line == "" || strings.ContainsAny(line, "\r\n\x00") {
			return false
		}
		if line[0] != ' ' && line[0] != '\t' && strings.IndexByte(line, ':') < 1 {
			return false
		}
	}
	return true
}
