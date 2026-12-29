// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package logfile

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newClock() *clock { return &clock{time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)} }

func must(t *testing.T, cfg Config, c *clock) *Writer {
	t.Helper()
	w, err := open(cfg, c.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func put(t *testing.T, w *Writer, line string) {
	t.Helper()
	if n, err := w.Write([]byte(line)); n != len(line) || err != nil {
		t.Fatalf("%d %v", n, err)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func content(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// What was logged before a stop is there after it, and the next start goes on in the same file, on a line of its own
// even when a crash cut the last one.
func TestLinesSurviveARestart(t *testing.T) {
	cfg, c := DefaultConfig(filepath.Join(t.TempDir(), "spool", "log")), newClock()
	w := must(t, cfg, c)
	put(t, w, "one\n")
	put(t, w, "tw") // cut by the crash
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	put(t, w, "after the close\n")
	put(t, must(t, cfg, c), "three\n")
	if got := names(t, cfg.Dir); !slices.Equal(got, []string{"mk-mail-20260310-0001.log"}) {
		t.Fatal(got)
	}
	if got := content(t, cfg.Dir, "mk-mail-20260310-0001.log"); got != "one\ntw\nthree\n" {
		t.Errorf("%q", got)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{cfg.Dir: 0o700, filepath.Join(cfg.Dir, "mk-mail-20260310-0001.log"): 0o600} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
				t.Errorf("%s: %v %v", path, info.Mode(), err)
			}
		}
	}
}

// A new file starts at the size and at the day (UTC); no line is split or lost.
func TestANewFileBySizeAndDay(t *testing.T) {
	cfg, c := Config{Dir: t.TempDir(), FileBytes: 10, TotalBytes: 1000, Days: 14}, newClock()
	w := must(t, cfg, c)
	for _, line := range []string{"12345\n", "123\n", "x\n", "a line above the size\n", "y\n"} {
		put(t, w, line)
	}
	c.t = c.t.Add(12 * time.Hour)
	put(t, w, "z\n")
	want := map[string]string{
		"mk-mail-20260310-0001.log": "12345\n123\n", "mk-mail-20260310-0002.log": "x\n", "mk-mail-20260310-0003.log": "a line above the size\n",
		"mk-mail-20260310-0004.log": "y\n", "mk-mail-20260311-0001.log": "z\n",
	}
	if got := names(t, cfg.Dir); len(got) != len(want) {
		t.Fatal(got)
	}
	for name, text := range want {
		if got := content(t, cfg.Dir, name); got != text {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Files go after the days, and the oldest when they are too much; what is not the log's stays.
func TestOldAndTooManyFilesAreRemoved(t *testing.T) {
	cfg, c := Config{Dir: t.TempDir(), FileBytes: 10, TotalBytes: 30, Days: 2}, newClock()
	for name, text := range map[string]string{
		"mk-mail-20260307-0001.log": "old\n", "mk-mail-20260308-0001.log": "kept\n", "notes.txt": "mine", "mk-mail-20200101-0001.log.gz": "mine",
	} {
		if err := os.WriteFile(filepath.Join(cfg.Dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := must(t, cfg, c)
	other := []string{"mk-mail-20200101-0001.log.gz", "notes.txt"}
	check := func(want ...string) {
		t.Helper()
		got := names(t, cfg.Dir)
		if want = append(want, other...); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Errorf("%v, want %v", got, want)
		}
	}
	check("mk-mail-20260308-0001.log", "mk-mail-20260310-0001.log")
	for i := 1; i <= 5; i++ {
		put(t, w, fmt.Sprintf("line %d..\n", i)) // 9 bytes: a file each
	}
	check("mk-mail-20260310-0003.log", "mk-mail-20260310-0004.log", "mk-mail-20260310-0005.log")
}

// A disk or directory that fails costs lines, not the daemon: told once, tried again after a minute.
func TestAFailureIsToldOnceAndTriedAgain(t *testing.T) {
	var told []error
	cfg, c := DefaultConfig(filepath.Join(t.TempDir(), "log")), newClock()
	cfg.Failed = func(err error) { told = append(told, err) }
	w := must(t, cfg, c)
	put(t, w, "one\n")
	_ = w.f.Close() // every write fails now
	put(t, w, "two\n")
	put(t, w, "three\n")
	if len(told) != 1 {
		t.Fatalf("told %v", told)
	}
	c.t = c.t.Add(retryAfter)
	put(t, w, "four\n")
	if got := content(t, cfg.Dir, "mk-mail-20260310-0001.log"); got != "one\nfour\n" || len(told) != 1 {
		t.Errorf("%q, told %v", got, told)
	}
	_ = w.f.Close()
	put(t, w, "five\n")
	if len(told) != 2 {
		t.Errorf("a new failure is told again: %v", told)
	}
}

// An outage over many tries is told once, and the log comes back by itself.
func TestALongOutageIsToldOnce(t *testing.T) {
	told := 0
	cfg, c := DefaultConfig(filepath.Join(t.TempDir(), "log")), newClock()
	cfg.Failed = func(error) { told++ }
	w := must(t, cfg, c)
	_ = w.f.Close()
	if err := os.RemoveAll(cfg.Dir); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		put(t, w, "lost\n")
		c.t = c.t.Add(retryAfter)
	}
	if told != 1 {
		t.Errorf("told %d times", told)
	}
	if err := os.Mkdir(cfg.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, w, "back\n")
	if got := content(t, cfg.Dir, "mk-mail-20260310-0001.log"); got != "back\n" {
		t.Errorf("%q", got)
	}
}

func TestADirectoryThatCannotBeUsed(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"", "log", blocker, filepath.Join(blocker, "log")} {
		if w, err := Open(DefaultConfig(dir)); err == nil {
			t.Errorf("%q: %v", dir, w)
		}
	}
}

// Lines from many goroutines stay whole.
func TestManyWriters(t *testing.T) {
	cfg := Config{Dir: t.TempDir(), FileBytes: 2000, TotalBytes: 1 << 20, Days: 14}
	w := must(t, cfg, newClock())
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 100 {
				_, _ = fmt.Fprintf(w, "line %d %02d end\n", g, i)
			}
		})
	}
	wg.Wait()
	lines := 0
	for _, name := range names(t, cfg.Dir) {
		text := content(t, cfg.Dir, name)
		if len(text) > 2000 {
			t.Errorf("%s has %d bytes", name, len(text))
		}
		for line := range strings.Lines(text) {
			if lines++; !strings.HasPrefix(line, "line ") || !strings.HasSuffix(line, " end\n") {
				t.Errorf("%q", line)
			}
		}
	}
	if lines != 800 {
		t.Errorf("%d lines", lines)
	}
}
