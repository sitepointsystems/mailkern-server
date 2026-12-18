package controlplane

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/reportin"
)

// DMARC and TLS reports read from delivered mail go to the control plane (M6.5, docs/MAILSERVER.md section 7):
// POST /internal/v1/inbound-reports with one reportin.Item. The control plane keeps it once per tenant, kind,
// reporting organisation and report id, and only when the report is about one of the tenant's own domains; the
// answer says whether it was kept and, when not, why.

// MaxInboundReportBody is the contract's limit of one call.
const MaxInboundReportBody = reportin.MaxItemBytes

const maxInboundReason = 64

type wireInboundAnswer struct {
	Kept   *bool   `json:"kept"`
	Reason *string `json:"reason"`
}

// InboundReport posts one queued report. A body the control plane refuses as a whole (400, 413, 415, 422) is
// reportin.ErrRefused: sending it again cannot succeed.
func (c *Client) InboundReport(ctx context.Context, body []byte) (reportin.Answer, error) {
	if len(body) == 0 || len(body) > MaxInboundReportBody {
		return reportin.Answer{}, fmt.Errorf("%w: a body of 1 to %d bytes", reportin.ErrRefused, MaxInboundReportBody)
	}
	status, answer, err := c.do(ctx, http.MethodPost, "/internal/v1/inbound-reports", bytes.Clone(body))
	switch {
	case err != nil:
		return reportin.Answer{}, err
	case status == http.StatusOK:
		return DecodeInboundAnswer(answer)
	case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge || status == http.StatusUnsupportedMediaType ||
		status == http.StatusUnprocessableEntity:
		return reportin.Answer{}, fmt.Errorf("%w: status %d", reportin.ErrRefused, status)
	}
	return reportin.Answer{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
}

// DecodeInboundAnswer reads the answer: kept, and a short reason when not.
func DecodeInboundAnswer(data []byte) (reportin.Answer, error) {
	var w wireInboundAnswer
	if err := decodeStrict(data, &w); err != nil {
		return reportin.Answer{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Kept == nil {
		return reportin.Answer{}, fmt.Errorf("%w: no kept", ErrUnavailable)
	}
	a := reportin.Answer{Kept: *w.Kept}
	if w.Reason != nil {
		if len(*w.Reason) > maxInboundReason || !utf8.ValidString(*w.Reason) || !printableOrEmpty(*w.Reason) {
			return reportin.Answer{}, fmt.Errorf("%w: a bad reason", ErrUnavailable)
		}
		a.Reason = *w.Reason
	}
	return a, nil
}
