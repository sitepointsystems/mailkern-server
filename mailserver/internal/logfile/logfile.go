// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package logfile keeps the daemon's log lines in files on the mail volume (#2621). Docker's log of a container goes
// with the container, so a redeploy used to take the lines that say what happened before it.
//
// The files are mk-mail-<UTC day>-<number>.log, mode 0600, one JSON object a line, as on standard error. A new one
// starts with each day and when a line would take it over Config.FileBytes. Files older than Config.Days, and the
// oldest ones when they are together over Config.TotalBytes, are removed. Files with any other name are left alone.
//
// The log never stops the daemon: a line that cannot be written is dropped (standard error has it), Config.Failed is
// told once, and a minute later the file is tried again.
package logfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config is the log's settings.
type Config struct {
	Dir        string // absolute; made with mode 0700 when missing
	FileBytes  int64
	TotalBytes int64 // of every file together
	Days       int   // how long a file is kept
	// Failed is told of the first error after things went well; nil: nobody is. It must not write to the Writer.
	Failed func(error)
}

// DefaultConfig keeps two weeks, at most 256 MiB.
func DefaultConfig(dir string) Config {
	return Config{Dir: dir, FileBytes: 16 << 20, TotalBytes: 256 << 20, Days: 14}
}

// Validate checks the settings.
func (c Config) Validate() error {
	switch {
	case c.Dir == "" || !filepath.IsAbs(c.Dir) || filepath.Clean(c.Dir) != c.Dir:
		return errors.New("logfile: the directory must be an absolute, clean path")
	case c.FileBytes < 1 || c.TotalBytes < 2*c.FileBytes:
		return errors.New("logfile: TotalBytes must be at least two files")
	case c.Days < 1:
		return errors.New("logfile: Days must be at least 1")
	}
	return nil
}

const (
	dayLayout  = "20060102"
	retryAfter = time.Minute
)

var fileName = regexp.MustCompile(`^mk-mail-(\d{8})-(\d{4,9})\.log$`)

// Writer appends to the files. It is for every goroutine.
type Writer struct {
	cfg Config
	now func() time.Time

	mu     sync.Mutex
	f      *os.File // nil after an error, and after Close
	day    string
	size   int64
	retry  time.Time // after an error: when to try again
	closed bool
}

// Open makes the directory and opens today's file, the last one of an earlier start when it has room. It returns an
// error when the directory cannot be used; the daemon then logs to standard error alone.
func Open(cfg Config) (*Writer, error) { return open(cfg, time.Now) }

func open(cfg Config, now func() time.Time) (*Writer, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("logfile: %w", err)
	}
	w := &Writer{cfg: cfg, now: now}
	if err := w.next(0); err != nil {
		return nil, fmt.Errorf("logfile: %w", err)
	}
	return w, nil
}

// Write appends one line. It always reports success: the log is not worth an error to who writes it.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.f == nil && w.now().Before(w.retry) {
		return len(p), nil
	}
	if w.f == nil || w.now().UTC().Format(dayLayout) != w.day || w.size > 0 && w.size+int64(len(p)) > w.cfg.FileBytes {
		if err := w.next(int64(len(p))); err != nil {
			w.fail(err)
			return len(p), nil
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	if err != nil {
		w.fail(err)
	}
	return len(p), nil
}

// Close closes the file; later lines are dropped.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

func (w *Writer) fail(err error) {
	if w.f != nil {
		_ = w.f.Close()
		w.f = nil
	}
	first := w.retry.IsZero()
	w.retry = w.now().Add(retryAfter)
	if first && w.cfg.Failed != nil {
		w.cfg.Failed(err)
	}
}

type file struct {
	name, day string
	n         int
	size      int64
}

// files are the log's own files, the oldest first.
func (w *Writer) files() ([]file, error) {
	entries, err := os.ReadDir(w.cfg.Dir)
	if err != nil {
		return nil, err
	}
	var list []file
	for _, e := range entries {
		m := fileName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // removed meanwhile
		}
		n, _ := strconv.Atoi(m[2])
		list = append(list, file{e.Name(), m[1], n, info.Size()})
	}
	slices.SortFunc(list, func(a, b file) int {
		if c := strings.Compare(a.day, b.day); c != 0 {
			return c
		}
		return a.n - b.n
	})
	return list, nil
}

// next opens the file for a line of size need: today's last one when the line fits in it, else a new one. Then it
// removes what is too old or too much.
func (w *Writer) next(need int64) error {
	if w.f != nil {
		_ = w.f.Close()
		w.f = nil
	}
	list, err := w.files()
	if err != nil {
		return err
	}
	now := w.now().UTC()
	day := now.Format(dayLayout)
	cur := file{day: day, n: 1}
	for _, f := range list {
		if f.day == day {
			cur = f
		}
	}
	if cur.size > 0 && cur.size+need > w.cfg.FileBytes {
		cur = file{day: day, n: cur.n + 1}
	}
	cur.name = fmt.Sprintf("mk-mail-%s-%04d.log", cur.day, cur.n)
	f, err := os.OpenFile(filepath.Join(w.cfg.Dir, cur.name), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if cur.size > 0 { // a crash can leave half a line; the next one starts on its own
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, cur.size-1); err == nil && last[0] != '\n' {
			if n, err := f.Write([]byte("\n")); err == nil {
				cur.size += int64(n)
			}
		} else if err != nil && !errors.Is(err, io.EOF) {
			_ = f.Close()
			return err
		}
	}
	w.f, w.day, w.size, w.retry = f, day, cur.size, time.Time{}

	oldest := now.AddDate(0, 0, -w.cfg.Days).Format(dayLayout)
	total := w.cfg.FileBytes // the open one, full
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].name == cur.name {
			continue
		}
		if total += list[i].size; total > w.cfg.TotalBytes || list[i].day < oldest {
			_ = os.Remove(filepath.Join(w.cfg.Dir, list[i].name))
		}
	}
	return nil
}
