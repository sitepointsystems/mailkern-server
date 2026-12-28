package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// The mail trace's events go to the control plane (M1.13, docs/MAILSERVER.md section 3): POST
// /internal/v1/trace-events with {"events": [...]}, the entries as the journal holds them. The control plane keeps
// each event once by its trace id and seq, so posting a batch again adds nothing.

// Limits of one call, the contract's.
const (
	MaxTraceEvents    = 500
	MaxTraceBodyBytes = 1 << 20
)

// ErrTraceRefused is a batch the control plane refused as a whole (400, 413, 415 or 422): sending it again
// cannot succeed.
var ErrTraceRefused = errors.New("controlplane: the trace events were refused")

// ErrTraceFailed is a batch the control plane failed on: it answered 500, or was reached and did not answer in time.
// An event in the batch may be the cause, or the control plane may be failing on everything (#2358). The error is
// ErrUnavailable too, as is ErrTraceDenied's.
var ErrTraceFailed = errors.New("controlplane: the control plane failed on the trace events")

// ErrTraceDenied is a call the control plane did not let in (401 or 403): the service token is wrong.
var ErrTraceDenied = errors.New("controlplane: the control plane did not accept the service token")

// TraceResult is the control plane's count of the events it kept and those it skipped as not valid.
type TraceResult struct {
	Accepted int
	Skipped  int
}

type wireTraceResult struct {
	Accepted *int `json:"accepted"`
	Skipped  *int `json:"skipped"`
}

// TraceEvents posts one batch: 1 to MaxTraceEvents entries, at most MaxTraceBodyBytes encoded.
func (c *Client) TraceEvents(ctx context.Context, entries []trace.Entry) (TraceResult, error) {
	if len(entries) == 0 || len(entries) > MaxTraceEvents {
		return TraceResult{}, fmt.Errorf("controlplane: a batch of 1 to %d trace events", MaxTraceEvents)
	}
	body, err := EncodeTraceEvents(entries)
	if err != nil {
		return TraceResult{}, err
	}
	status, answer, err := c.do(ctx, http.MethodPost, "/internal/v1/trace-events", body)
	var bare notJSON
	if errors.As(err, &bare) && bare.status == http.StatusInternalServerError {
		status, err = bare.status, nil // PHP itself gave up, before our own error answer
	}
	switch {
	case err == nil && status == http.StatusInternalServerError:
		return TraceResult{}, fmt.Errorf("%w: %w: status %d", ErrUnavailable, ErrTraceFailed, status)
	case err != nil && ctx.Err() == nil && answerTimedOut(err):
		return TraceResult{}, fmt.Errorf("%w: %w: no answer in time", ErrUnavailable, ErrTraceFailed)
	case err != nil:
		return TraceResult{}, err
	case status == http.StatusOK:
		return DecodeTraceResult(answer, len(entries))
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return TraceResult{}, fmt.Errorf("%w: %w: status %d", ErrUnavailable, ErrTraceDenied, status)
	case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge || status == http.StatusUnsupportedMediaType ||
		status == http.StatusUnprocessableEntity:
		return TraceResult{}, fmt.Errorf("%w: status %d", ErrTraceRefused, status)
	}
	return TraceResult{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
}

// answerTimedOut reports whether the control plane was reached but did not answer in time.
func answerTimedOut(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// EncodeTraceEvents is the request's body, or an error when it would be larger than the contract allows.
func EncodeTraceEvents(entries []trace.Entry) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(struct {
		Events []trace.Entry `json:"events"`
	}{entries}); err != nil {
		return nil, fmt.Errorf("controlplane: %w", err)
	}
	if buf.Len() > MaxTraceBodyBytes {
		return nil, fmt.Errorf("controlplane: %d bytes of trace events, more than %d", buf.Len(), MaxTraceBodyBytes)
	}
	return buf.Bytes(), nil
}

// DecodeTraceResult reads and checks the answer to a batch of sent events: two counts that add up to it.
func DecodeTraceResult(data []byte, sent int) (TraceResult, error) {
	var w wireTraceResult
	if err := decodeStrict(data, &w); err != nil {
		return TraceResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Accepted == nil || w.Skipped == nil || *w.Accepted < 0 || *w.Skipped < 0 || *w.Accepted+*w.Skipped != sent {
		return TraceResult{}, fmt.Errorf("%w: the counts do not add up to the events sent", ErrUnavailable)
	}
	return TraceResult{Accepted: *w.Accepted, Skipped: *w.Skipped}, nil
}
