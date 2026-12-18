package store

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"time"
)

// Uploads (M4.6): the files a JMAP client uploads (RFC 8620, 6.1) before it uses them, as an attachment of a
// message it writes or as a message it imports. They live outside the mailbox, under
// tenants/<tenant>/uploads/<mailbox>/<id>.up, so a backup leaves them out and no folder or client lists them.
//
// An upload is written as a message is (tmp/, fsync, rename, fsync of the directory) and kept for UploadTTL,
// past the hour RFC 8620 asks for; each new upload first removes the mailbox's expired ones. A mailbox holds at
// most MaxUploads uploads and MaxUploadBytes bytes of them, so uploads cannot fill the disk around the quota.

const (
	UploadTTL      = 2 * time.Hour
	MaxUploads     = 100
	MaxUploadBytes = 200 << 20
)

// Errors of the uploads.
var (
	ErrUploadTooLarge = errors.New("store: the upload is larger than allowed")
	ErrUploadsFull    = errors.New("store: the mailbox holds the most uploads it can; try again later")
)

// Upload is one stored upload.
type Upload struct {
	ID   string
	Size int64
}

// PutUpload stores body, of at most max bytes, as a new upload of the mailbox.
func (s *Store) PutUpload(mb Mailbox, body io.Reader, max int64) (Upload, error) {
	if s.gone(mb) {
		return Upload{}, ErrGone
	}
	dir, err := Path(s.root, Loc{Kind: KindUploads, Mailbox: mb})
	if err != nil {
		return Upload{}, err
	}
	count, bytes, err := s.sweepUploads(mb)
	if err != nil {
		return Upload{}, err
	}
	if count >= MaxUploads || bytes >= MaxUploadBytes {
		return Upload{}, ErrUploadsFull
	}
	id := newBlobID()
	tmp, _ := Path(s.root, Loc{Kind: KindTmp, Blob: id})
	final, _ := Path(s.root, Loc{Kind: KindUpload, Mailbox: mb, Blob: id})
	if err := s.realDirs(dir); err != nil {
		return Upload{}, err
	}
	f, err := s.fs.Create(tmp)
	if err != nil {
		return Upload{}, fmt.Errorf("store: create: %w", err)
	}
	limit := min(max, MaxUploadBytes-bytes)
	counted := &countingReader{r: io.LimitReader(body, limit+1)}
	if step, err := s.write(f, nil, counted, tmp, final); err != nil {
		_ = s.fs.Remove(tmp)
		_ = s.fs.Remove(final)
		return Upload{}, fmt.Errorf("store: %s: %w", step, err)
	}
	if counted.n > limit {
		_ = s.fs.Remove(final)
		if counted.n > max {
			return Upload{}, ErrUploadTooLarge
		}
		return Upload{}, ErrUploadsFull
	}
	return Upload{ID: id, Size: counted.n}, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// Mailbox returns the handle's mailbox.
func (h *Handle) Mailbox() Mailbox { return h.mb }

// OpenUpload opens an upload of the mailbox that has not expired, and returns its size. Only a regular file is
// opened; a missing or expired upload is fs.ErrNotExist.
func (s *Store) OpenUpload(mb Mailbox, id string) (io.ReadCloser, int64, error) {
	p, err := Path(s.root, Loc{Kind: KindUpload, Mailbox: mb, Blob: id})
	if err != nil {
		return nil, 0, fmt.Errorf("store: %w", fs.ErrNotExist)
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return nil, 0, err
	}
	info, err := s.fs.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, 0, fmt.Errorf("store: %w", fs.ErrNotExist)
	case err != nil:
		return nil, 0, fmt.Errorf("store: %w", err)
	case !info.Mode().IsRegular():
		return nil, 0, errors.New("store: an upload's path is not a regular file")
	case s.now().Sub(info.ModTime()) > UploadTTL:
		return nil, 0, fmt.Errorf("store: %w", fs.ErrNotExist)
	}
	rc, err := s.fs.Open(p)
	if err != nil {
		return nil, 0, fmt.Errorf("store: %w", err)
	}
	return rc, info.Size(), nil
}

// sweepUploads removes the mailbox's expired uploads and returns how many are left and their size. Anything in
// the directory that is not an upload is left alone and logged.
func (s *Store) sweepUploads(mb Mailbox) (count int, bytes int64, err error) {
	dir, _ := Path(s.root, Loc{Kind: KindUploads, Mailbox: mb})
	if err := s.realDirs(dir); err != nil {
		return 0, 0, err
	}
	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("store: %w", err)
	}
	now := s.now()
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".up")
		if !ok || !ValidBlobID(id) || !e.Type().IsRegular() {
			s.log.Warn("not an upload in an uploads directory", "tenant", mb.Tenant, "mailbox", mb.ID, "name", printableName(e.Name()))
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // removed meanwhile
		}
		if now.Sub(info.ModTime()) > UploadTTL {
			p, _ := Path(s.root, Loc{Kind: KindUpload, Mailbox: mb, Blob: id})
			_ = s.fs.Remove(p)
			continue
		}
		count++
		bytes += info.Size()
	}
	return count, bytes, nil
}
