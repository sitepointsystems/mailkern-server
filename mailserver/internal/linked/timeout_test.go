// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/health"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
)

// A check that runs out of time answers 200 with unreachable for both servers, although the internal port's own read
// and write timeouts ended long before it (#1875): not an empty reply.
func TestACheckOutOfTimeAnswersUnreachable(t *testing.T) {
	t.Parallel()
	silent := imap.Options{Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done() // an address nothing answers from
		return nil, ctx.Err()
	}}
	const timeout = time.Second
	srv := health.NewServerFor(health.Info{Internal: handlerWithin(timeout, token, silent, quiet())})
	srv.ReadTimeout, srv.WriteTimeout = timeout/5, timeout/5 // shorter than the check, as 10 s are than 25 s
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	b, _ := json.Marshal(map[string]any{
		"imap": map[string]any{"host": host, "username": user, "password": pass},
		"smtp": map[string]any{"host": host, "port": 465, "security": "tls", "username": user, "password": pass},
	})
	req, _ := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+CheckPath, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	began := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer resp.Body.Close()
	var a struct{ IMAP, SMTP Result }
	if err := json.NewDecoder(resp.Body).Decode(&a); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %v", resp.StatusCode, err)
	}
	if a.IMAP.State != StateUnreachable || a.IMAP.Reason != nil || a.SMTP.State != StateUnreachable || a.SMTP.Reason != nil {
		t.Errorf("imap %+v, smtp %+v", a.IMAP, a.SMTP)
	}
	if took := time.Since(began); took < timeout {
		t.Errorf("given up after %s, before the check's own %s", took, timeout)
	}
}
