// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runOnce starts serve with env, stops it when it is ready, and returns its exit code and standard error.
func runOnce(t *testing.T, env map[string]string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr bytes.Buffer
	ready, done := make(chan listening, 1), make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-internal-addr", "127.0.0.1:0", "-smtp-addr", "off"}, func(k string) string { return env[k] }, &bytes.Buffer{}, &stderr, ready)
	}()
	for limit := time.After(20 * time.Second); ; {
		select {
		case <-ready:
			cancel()
		case code := <-done:
			return code, stderr.String()
		case <-limit:
			t.Fatal("serve did not end")
		}
	}
}

func logged(t *testing.T, dir string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "mk-mail-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
	}
	return all.String()
}

// Two containers after each other on one volume: the second one's volume still has every line of the first (#2621).
func TestTheLogSurvivesARedeploy(t *testing.T) {
	root := t.TempDir()
	env := map[string]string{envHostname: "mx.example.com", envStoreDir: root, envTraceDir: off, envSpoolDir: filepath.Join(root, "spool", "inbound")}
	code, first := runOnce(t, env)
	if code != 0 || !strings.Contains(first, "mk-mail stopped") {
		t.Fatalf("exit %d: %s", code, first)
	}
	code, second := runOnce(t, env)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, second)
	}
	if got := logged(t, filepath.Join(root, "spool", "log")); got != first+second {
		t.Errorf("the files have\n%s\nstandard error had\n%s%s", got, first, second)
	}
}

func TestTheLogDirectorySetting(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		dir  string
		code int
		says string // on standard error
	}{
		"another directory": {filepath.Join(root, "elsewhere"), 0, "mk-mail stopped"},
		"off":               {off, 0, "mk-mail stopped"},
		"not usable":        {filepath.Join(blocker, "log"), 0, "the log is on standard error alone"},
		"relative":          {"log", 1, "MK_MAIL_LOG_DIR"},
	} {
		t.Run(name, func(t *testing.T) {
			store := t.TempDir()
			code, stderr := runOnce(t, map[string]string{envHostname: "mx.example.com", envStoreDir: store, envTraceDir: off, envSpoolDir: filepath.Join(store, "spool", "inbound"), envLogDir: tc.dir})
			if code != tc.code || !strings.Contains(stderr, tc.says) {
				t.Errorf("exit %d: %s", code, stderr)
			}
			if _, err := os.Stat(filepath.Join(store, "spool", "log")); !os.IsNotExist(err) {
				t.Errorf("the default directory was made: %v", err)
			}
			if name == "another directory" && logged(t, tc.dir) != stderr {
				t.Errorf("the files have %q", logged(t, tc.dir))
			}
		})
	}
}
