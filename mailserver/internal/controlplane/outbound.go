package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// The outbound call (M2.3, docs/MAILSERVER.md section 5, "Relay"): POST /internal/v1/outbound hands a submitted,
// signed message for recipients on other domains to the control plane's sending path, the same as smtp.submit:
// the tenant's own SES connection, suppressions, the ledger and webhooks. The body is the message itself
// (message/rfc822); the envelope travels in headers. The trace id is the idempotency key, so a call repeated
// after a timeout stores the message once. Nothing of it is cached, and neither the message nor an address is
// put in an error.

// Limits of the outbound call.
const (
	OutboundTimeout       = 60 * time.Second
	MaxOutboundMessage    = 10 << 20
	MaxOutboundRecipients = 50
	maxSubmissionID       = 64
	maxDetail             = 200
)

var traceIDForm = regexp.MustCompile(`^tr_[A-Z2-7]{26}\.[1-9][0-9]{0,6}$`)

// OutboundRequest is one message for the sending path.
type OutboundRequest struct {
	TraceID string
	Account string // the mailbox that logged in, or empty for an API key
	APIKey  string // the API key that logged in (M2.8), or empty for a mailbox: exactly one of the two
	From    string // MAIL FROM: the mailbox's address, or an address on a domain the key may use
	// SentAs is From when it is another mailbox's that Account sends as or on behalf of (M8.2d), sent as the header
	// Mailkern-Sent-As; "" otherwise.
	SentAs  string
	To      []string
	Message []byte
	// Bounce marks a delivery status notification for mail that waited past its deadline in the inbound spool
	// (#1547): Account is the mailbox that stayed full, From is empty, and the header Mailkern-Bounce: 1 is sent.
	Bounce bool
	// SpooledAt is when a message that waited in mk-mail's outbound spool (#1553) was submitted, sent as the header
	// Mailkern-Spooled-At: the control plane records that time in the ledger and the audit. Zero for a message
	// handed over at once.
	SpooledAt time.Time
}

// OutboundResult is the sending path's answer: each recipient queued for sending or suppressed (the tenant's
// suppression list holds it, so it is recorded and not sent).
type OutboundResult struct {
	SubmissionID string
	Created      bool // false: this trace id was stored before, and nothing new was
	Queued       []string
	Suppressed   []string
}

// OutboundRefused is the control plane's refusal of a message: Status is 403 (the sender may not send, or is paused
// for sending), 409 (the tenant may not send), 413 (too large), 422 (the message or its domain cannot be sent) or 429
// (the mailbox's send limit is reached, for now). Detail is the problem's explanation, printable ASCII, at most 200
// characters, for the SMTP reply.
type OutboundRefused struct {
	Status       int
	Code, Detail string
}

func (r *OutboundRefused) Error() string {
	return fmt.Sprintf("controlplane: outbound refused: %d %s", r.Status, r.Code)
}

// Outbound hands a message to the sending path. Any answer that is not a 201 or a refusal in the contract's form
// is ErrUnavailable: the client is told to try again.
func (c *Client) Outbound(ctx context.Context, r OutboundRequest) (OutboundResult, error) {
	switch {
	case !traceIDForm.MatchString(r.TraceID):
		return OutboundResult{}, errors.New("controlplane: outbound: a bad trace id")
	case r.Bounce && (r.Account == "" || r.APIKey != "" || r.From != "" || r.SentAs != "" || !headerSafe(r.Account)):
		return OutboundResult{}, errors.New("controlplane: outbound: a bounce names the full mailbox and no sender")
	case !r.Bounce && ((r.Account == "") == (r.APIKey == "") || r.Account != "" && !headerSafe(r.Account) ||
		r.APIKey != "" && !validID(r.APIKey, "key") || !headerSafe(r.From)):
		return OutboundResult{}, errors.New("controlplane: outbound: a bad sender")
	case r.SentAs != "" && (r.APIKey != "" || !strings.EqualFold(r.SentAs, r.From)):
		return OutboundResult{}, errors.New("controlplane: outbound: sent as another mailbox, but not from its address")
	case len(r.To) == 0 || len(r.To) > MaxOutboundRecipients:
		return OutboundResult{}, errors.New("controlplane: outbound: no recipients or too many")
	case len(r.Message) == 0 || len(r.Message) > MaxOutboundMessage:
		return OutboundResult{}, errors.New("controlplane: outbound: the message is empty or too large")
	}
	for _, to := range r.To {
		if !headerSafe(to) || strings.Contains(to, ",") {
			return OutboundResult{}, errors.New("controlplane: outbound: a bad recipient")
		}
	}
	u := *c.base
	u.Path = "/internal/v1/outbound"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(r.Message))
	if err != nil {
		return OutboundResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "message/rfc822")
	if r.APIKey != "" {
		req.Header.Set("Mailkern-Api-Key", r.APIKey)
	} else {
		req.Header.Set("Mailkern-Account", r.Account)
	}
	req.Header.Set("Mailkern-Mail-From", r.From)
	if r.SentAs != "" {
		req.Header.Set("Mailkern-Sent-As", r.From)
	}
	if r.Bounce {
		req.Header.Set("Mailkern-Bounce", "1")
	}
	if !r.SpooledAt.IsZero() {
		req.Header.Set("Mailkern-Spooled-At", r.SpooledAt.UTC().Format(time.RFC3339))
	}
	req.Header.Set("Mailkern-Rcpt-To", strings.Join(r.To, ","))
	req.Header.Set("Mailkern-Trace-Id", r.TraceID)
	status, body, err := c.send(c.outboundHTTP, req)
	switch {
	case err != nil:
		return OutboundResult{}, err
	case status == http.StatusCreated:
		return DecodeOutbound(body, r.To)
	case status == http.StatusForbidden || status == http.StatusConflict || status == http.StatusRequestEntityTooLarge ||
		status == http.StatusUnprocessableEntity || status == http.StatusTooManyRequests:
		code, detail, perr := problemDetail(body)
		if perr != nil {
			return OutboundResult{}, perr
		}
		return OutboundResult{}, &OutboundRefused{Status: status, Code: code, Detail: detail}
	}
	return OutboundResult{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
}

// headerSafe: an address that can go in a header as it is: printable ASCII, no space, at most 254 bytes.
func headerSafe(s string) bool {
	return s != "" && len(s) <= maxAddress && printable(s)
}

type wireOutbound struct {
	SubmissionID string `json:"submission_id"`
	Created      *bool  `json:"created"`
	Recipients   []struct {
		To    string `json:"to"`
		State string `json:"state"`
	} `json:"recipients"`
}

// DecodeOutbound reads and checks a 201 answer: every recipient sent is answered once, queued or suppressed, and
// nothing else.
func DecodeOutbound(data []byte, sent []string) (OutboundResult, error) {
	var w wireOutbound
	if err := decodeStrict(data, &w); err != nil {
		return OutboundResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.SubmissionID == "" || len(w.SubmissionID) > maxSubmissionID || !printable(w.SubmissionID) || w.Created == nil {
		return OutboundResult{}, fmt.Errorf("%w: a bad submission", ErrUnavailable)
	}
	want := make(map[string]bool, len(sent))
	for _, to := range sent {
		want[strings.ToLower(to)] = true
	}
	if len(w.Recipients) != len(want) {
		return OutboundResult{}, fmt.Errorf("%w: the recipients do not match", ErrUnavailable)
	}
	res := OutboundResult{SubmissionID: w.SubmissionID, Created: *w.Created}
	for _, r := range w.Recipients {
		to := strings.ToLower(r.To)
		if !want[to] {
			return OutboundResult{}, fmt.Errorf("%w: the recipients do not match", ErrUnavailable)
		}
		delete(want, to)
		switch r.State {
		case "queued":
			res.Queued = append(res.Queued, to)
		case "suppressed":
			res.Suppressed = append(res.Suppressed, to)
		default:
			return OutboundResult{}, fmt.Errorf("%w: an unknown state", ErrUnavailable)
		}
	}
	return res, nil
}

// problemDetail reads a problem's code and its explanation: the detail, or for a validation problem the first
// error's message. The explanation is cut to printable ASCII and 200 characters, as an SMTP reply needs.
func problemDetail(data []byte) (string, string, error) {
	code, err := problemCode(data)
	if err != nil {
		return "", "", err
	}
	var p struct {
		Detail string `json:"detail"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(data, &p)
	detail := p.Detail
	if len(p.Errors) > 0 && p.Errors[0].Message != "" {
		detail = p.Errors[0].Message
	}
	return code, replyText(detail), nil
}

// replyText keeps printable ASCII and spaces, at most maxDetail bytes.
func replyText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < maxDetail; i++ {
		if c := s[i]; c >= 0x20 && c <= 0x7e {
			b.WriteByte(c)
		}
	}
	return strings.TrimSpace(b.String())
}
