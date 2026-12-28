// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"time"
)

// Imports (M8.5, package migrate): mail brought over from another provider is written straight into a folder, as an
// IMAP APPEND writes it, never through the delivery, so no filter, rule, automatic reply or forward ever sees it.
// Each message carries a reference of the import in its folder's index (the spool reference a delivery carries), so
// a write repeated after a crash finds the copy it made; the import engine keeps a ledger of what it brought over in
// the mailbox's imports/ directory, so a message is stored once however often the import runs.

// MaxImportLog is the largest import ledger read: about a million messages' lines.
const MaxImportLog = 128 << 20

// MaxImportedMessage is the largest message an import writes: the store's largest message file.
const MaxImportedMessage = maxBlobSize

// ErrImportTooLarge is an imported message larger than MaxImportedMessage; nothing of it is kept.
var ErrImportTooLarge = errors.New("store: the imported message is larger than a message can be")

// capped reads r and fails with ErrImportTooLarge past MaxImportedMessage bytes.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, ErrImportTooLarge
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return 0, ErrImportTooLarge
	}
	return n, err
}

// ImportRef is the reference an imported message carries in its folder's index: "import:" and its blob id.
func ImportRef(blob string) string { return "import:" + blob }

// ImportMessage writes one imported message into a folder of the mailbox as blob, dated date, with flags, within the
// mailbox's quota, once: a message the folder already holds under its reference is answered as it is (with
// repeated true; a UID of 0 when it was expunged since). size, when above 0, is the size the source gave: a message
// that cannot fit is ErrOverQuota before anything is read. A file the folder does not take (over the quota, a full
// folder) is removed again, so a paused import leaves nothing behind.
func (s *Store) ImportMessage(mb Mailbox, folder, blob string, date time.Time, flags Flag, size int64, body io.Reader) (m Message, repeated bool, err error) {
	if !ValidBlobID(blob) {
		return Message{}, false, errors.New("store: an imported message's id is a blob id")
	}
	if size > MaxImportedMessage {
		return Message{}, false, ErrImportTooLarge
	}
	h, err := s.Open(mb)
	if err != nil {
		return Message{}, false, err
	}
	ref := ImportRef(blob)
	if done, err := h.HasSpoolRef(folder, ref); err != nil {
		return Message{}, false, err
	} else if done {
		m, err := h.AddBlob(folder, blob, date, flags, nil, ref)
		if errors.Is(err, ErrNoMessage) || errors.Is(err, fs.ErrNotExist) {
			return Message{}, true, nil
		}
		return m, true, err
	}
	have, err := s.Has(mb, blob)
	if err != nil {
		return Message{}, false, err
	}
	if !have {
		if !h.Fits(max(size, 0)) {
			return Message{}, false, fmt.Errorf("%w: mailbox %s", ErrOverQuota, mb.ID)
		}
		if _, err := s.Deliver(mb, blob, nil, &capped{r: body, left: MaxImportedMessage}); err != nil {
			return Message{}, false, err
		}
	}
	// a write that stopped after the file and before the record finishes here, with the file it wrote
	m, err = h.AddBlob(folder, blob, date, flags, nil, ref)
	if err != nil {
		h.removeBlob(blob)
		return Message{}, false, err
	}
	return m, false, nil
}

// ReadImportLog reads an import's ledger in the mailbox (key in the form of a blob id): empty when it has none yet.
func (s *Store) ReadImportLog(mb Mailbox, key string) ([]byte, error) {
	p, err := Path(s.root, Loc{Kind: KindImportLog, Mailbox: mb, Blob: key})
	if err != nil {
		return nil, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return nil, err
	}
	info, err := s.fs.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("store: %w", err)
	case !info.Mode().IsRegular():
		return nil, errors.New("store: an import ledger is not a regular file")
	}
	data, err := s.readFile(p, MaxImportLog)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return data, nil
}

// ImportLogs is the keys of the logs in the mailbox's imports/ directory, of every kind.
func (s *Store) ImportLogs(mb Mailbox) ([]string, error) {
	dir, err := Path(s.root, Loc{Kind: KindImports, Mailbox: mb})
	if err != nil {
		return nil, err
	}
	if err := s.realDirs(dir); err != nil {
		return nil, err
	}
	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	var keys []string
	for _, e := range entries {
		if key, ok := strings.CutSuffix(e.Name(), ".log"); ok && ValidBlobID(key) && e.Type().IsRegular() {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// ReplaceImportLog writes a log of the mailbox's imports/ directory anew, whole or not at all.
func (s *Store) ReplaceImportLog(mb Mailbox, key string, data []byte) error {
	if len(data) > MaxImportLog || len(data) > 0 && !bytes.HasSuffix(data, []byte("\n")) {
		return errors.New("store: an import ledger takes whole lines, within its size")
	}
	if s.gone(mb) {
		return ErrGone
	}
	p, err := Path(s.root, Loc{Kind: KindImportLog, Mailbox: mb, Blob: key})
	if err != nil {
		return err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return err
	}
	return s.writeAtomic(p, func(w io.Writer) error { _, err := w.Write(data); return err })
}

// AppendImportLog adds lines to an import's ledger and makes them durable. A write that fails is cut off again, so
// the ledger never ends in half a line it did not mean; a crash in the middle can leave one, which its reader drops.
func (s *Store) AppendImportLog(mb Mailbox, key string, lines []byte) error {
	if len(lines) == 0 || !bytes.HasSuffix(lines, []byte("\n")) {
		return errors.New("store: an import ledger takes whole lines")
	}
	if s.gone(mb) {
		return ErrGone
	}
	p, err := Path(s.root, Loc{Kind: KindImportLog, Mailbox: mb, Blob: key})
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := s.realDirs(dir); err != nil {
		return err
	}
	if err := s.mkdirs(dir); err != nil {
		return err
	}
	var size int64
	info, err := s.fs.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Errorf("store: %w", err)
	case !info.Mode().IsRegular():
		return errors.New("store: an import ledger is not a regular file")
	default:
		size = info.Size()
	}
	if size+int64(len(lines)) > MaxImportLog {
		return errors.New("store: the import ledger is full")
	}
	w, err := s.fs.Append(p)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	_, err = w.Write(lines)
	if err == nil {
		err = w.Sync()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = s.fs.Truncate(p, size)
		return fmt.Errorf("store: %w", err)
	}
	if size == 0 {
		if err := s.fs.SyncDir(dir); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}
	return nil
}
