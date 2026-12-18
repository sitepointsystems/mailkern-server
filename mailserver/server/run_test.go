// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server_test

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/server"
)

// The daemon is a library (#1427, S1): a main package outside this one runs the whole command through Run.
func TestRunIsTheCommandForAnotherMainPackage(t *testing.T) {
	noEnv := func(string) string { return "" }
	var out, errOut bytes.Buffer
	if code := server.Run(context.Background(), []string{"version"}, noEnv, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "mk-mail ") {
		t.Fatalf("version: code %d, out %q, err %q", code, out.String(), errOut.String())
	}
	errOut.Reset()
	if code := server.Run(context.Background(), []string{"nonsense"}, noEnv, &bytes.Buffer{}, &errOut); code != 2 || !strings.Contains(errOut.String(), "unknown command") {
		t.Fatalf("an unknown command: code %d, err %q", code, errOut.String())
	}

	// serve runs until its context ends, then stops cleanly with 0
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	env := func(key string) string {
		switch key {
		case "MK_MAIL_INTERNAL_ADDR":
			return addr
		case "MK_MAIL_SMTP_ADDR", "MK_MAIL_TRACE_DIR":
			return "off"
		}
		return ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	var serveErr bytes.Buffer
	go func() { done <- server.Run(ctx, nil, env, &bytes.Buffer{}, &serveErr) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var health bytes.Buffer
		if server.Run(context.Background(), []string{"healthcheck"}, env, &health, &bytes.Buffer{}) == 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("serve did not answer its health check: %s", serveErr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve stopped with %d: %s", code, serveErr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop after its context ended")
	}
}
