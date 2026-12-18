// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// noEnv sets nothing but the trace, which is off so the test writes nothing outside its temp dirs.
func noEnv(k string) string {
	if k == envTraceDir {
		return off
	}
	return ""
}

func TestServeAnswersTheHealthcheckAndStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan listening, 1)
	var logs bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-internal-addr", "127.0.0.1:0", "-smtp-addr", "off"}, noEnv, &bytes.Buffer{}, &logs, ready)
	}()

	var addr string
	select {
	case got := <-ready:
		addr = got.Internal
	case code := <-done:
		t.Fatalf("serve ended with %d before listening: %s", code, logs.String())
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not start")
	}

	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"healthcheck", "-internal-addr", addr}, noEnv, &out, &errOut, nil); code != 0 {
		t.Fatalf("healthcheck of a running daemon: exit %d, %s", code, errOut.String())
	}
	if strings.TrimSpace(out.String()) != "ok" {
		t.Fatalf("healthcheck printed %q", out.String())
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve exit %d after cancel: %s", code, logs.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop after cancel")
	}
	for _, want := range []string{`"msg":"mk-mail started"`, `"mail_listeners":0`, `"msg":"mk-mail stopped"`} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log lacks %s:\n%s", want, logs.String())
		}
	}

	if code := run(context.Background(), []string{"healthcheck", "-internal-addr", addr}, noEnv, &out, &errOut, nil); code != 1 {
		t.Fatalf("healthcheck of a stopped daemon: exit %d, want 1", code)
	}
}

func TestTheInternalAddressComesFromTheFlagThenTheEnvironment(t *testing.T) {
	env := func(k string) string {
		if k == envInternalAddr {
			return "127.0.0.1:1" // nothing listens on port 1
		}
		return ""
	}
	var errOut bytes.Buffer
	if code := run(context.Background(), []string{"healthcheck"}, env, &bytes.Buffer{}, &errOut, nil); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errOut.String(), "127.0.0.1:1") {
		t.Fatalf("the environment's address was not used: %s", errOut.String())
	}
}

func TestBadInputExitsWith2(t *testing.T) {
	cases := [][]string{
		{"nonsense"},
		{"serve", "-no-such-flag"},
		{"serve", "extra"},
		{"serve", "-internal-addr", "no-port"},
		{"serve", "-smtp-addr", "no-port"},
	}
	for _, args := range cases {
		if code := run(context.Background(), args, noEnv, &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 2 {
			t.Fatalf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestServeFailsWhenTheAddressIsTaken(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan listening, 1)
	go run(ctx, []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "off"}, noEnv, &bytes.Buffer{}, &bytes.Buffer{}, ready)
	addr := (<-ready).Internal
	if code := run(context.Background(), []string{"-internal-addr", addr, "-smtp-addr", "off"}, noEnv, &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
}

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	if code := run(context.Background(), []string{"version"}, noEnv, &out, &bytes.Buffer{}, nil); code != 0 || !strings.HasPrefix(out.String(), "mk-mail ") {
		t.Fatalf("exit %d, %q", code, out.String())
	}
}
