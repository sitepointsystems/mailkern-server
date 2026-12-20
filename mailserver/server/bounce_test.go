// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/delivery"
)

type fakeOutbound struct {
	req controlplane.OutboundRequest
	err error
}

func (f *fakeOutbound) Outbound(_ context.Context, req controlplane.OutboundRequest) (controlplane.OutboundResult, error) {
	f.req = req
	return controlplane.OutboundResult{SubmissionID: "sub_1", Created: true, Queued: req.To}, f.err
}

// #1547: the outside bounce is the outbound call with the flag, the full mailbox as the account and no sender; a
// refusal is for good, an absent control plane is tried again, and without a control plane it is refused.
func TestTheBounceMailerOutbound(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	f := &fakeOutbound{}
	m := newBounceMailer(nil, f, "mx.example.com", log)
	const trace = "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1"
	if err := m.Outbound(context.Background(), trace, "one@example.com", "sender@example.org", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if !f.req.Bounce || f.req.Account != "one@example.com" || f.req.From != "" || f.req.TraceID != trace || len(f.req.To) != 1 {
		t.Fatalf("%+v", f.req)
	}
	f.err = &controlplane.OutboundRefused{Status: 422, Code: "validation_failed"}
	if err := m.Outbound(context.Background(), trace, "one@example.com", "sender@example.org", []byte("x")); !errors.Is(err, delivery.ErrBounceRefused) {
		t.Fatalf("a refusal: %v", err)
	}
	f.err = controlplane.ErrUnavailable
	if err := m.Outbound(context.Background(), trace, "one@example.com", "sender@example.org", []byte("x")); err == nil || errors.Is(err, delivery.ErrBounceRefused) {
		t.Fatalf("unavailable: %v", err)
	}
	none := newBounceMailer(nil, nil, "mx.example.com", log)
	if err := none.Outbound(context.Background(), trace, "one@example.com", "sender@example.org", []byte("x")); !errors.Is(err, delivery.ErrBounceRefused) {
		t.Fatalf("no control plane: %v", err)
	}
}
