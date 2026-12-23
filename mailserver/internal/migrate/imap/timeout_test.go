// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imap

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/health"
)

// A check that runs out of time answers 502 source_unavailable, although the internal port's own read and write
// timeouts ended long before it (#1876): not an empty reply.
func TestACheckOutOfTimeAnswersUnavailable(t *testing.T) {
	t.Parallel()
	silent := Options{Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done() // an address nothing answers from
		return nil, ctx.Err()
	}}
	const timeout = time.Second
	h := handlerWithin(timeout, "service-token", silent, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := health.NewServerFor(health.Info{Internal: h})
	srv.ReadTimeout, srv.WriteTimeout = timeout/5, timeout/5 // shorter than the check, as 10 s are than 25 s
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	body := `{"host":"imap.example.com","username":"person@example.com","password":"` + srcPass + `"}`
	req, err := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+CheckPath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer service-token")
	began := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer resp.Body.Close()
	var a struct{ Code string }
	if err := json.NewDecoder(resp.Body).Decode(&a); err != nil || resp.StatusCode != http.StatusBadGateway || a.Code != "source_unavailable" {
		t.Errorf("%d %q %v", resp.StatusCode, a.Code, err)
	}
	if took := time.Since(began); took < timeout {
		t.Errorf("given up after %s, before the check's own %s", took, timeout)
	}
}
