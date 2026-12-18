package spool

import (
	"errors"
	"io"
	"io/fs"
	"os"
)

// fileSystem is the part of the file system the spool uses. The daemon uses osFS; the tests put one in its
// place that fails or "crashes" at a chosen step.
type fileSystem interface {
	// Create makes a new file for writing, mode 0600; it fails when the name exists.
	Create(name string) (file, error)
	Rename(oldpath, newpath string) error
	Remove(name string) error
	// SyncDir makes the directory's entries (creates, renames, removes) durable.
	SyncDir(name string) error
	// MkdirAll makes the directory and its parents, and sets the directory's own mode to 0700.
	MkdirAll(name string) error
	ReadDir(name string) ([]fs.DirEntry, error)
	// ReadFile reads at most max bytes; a larger file is an error.
	ReadFile(name string, max int64) ([]byte, error)
	Stat(name string) (fs.FileInfo, error)
	// Open opens a file for reading.
	Open(name string) (io.ReadCloser, error)
}

// file is a file being written.
type file interface {
	io.Writer
	Sync() error
	Close() error
}

type osFS struct{}

func (osFS) Create(name string) (file, error) {
	return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func (osFS) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }
func (osFS) Remove(name string) error             { return os.Remove(name) }

func (osFS) SyncDir(name string) error {
	d, err := os.Open(name)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

func (osFS) MkdirAll(name string) error {
	if err := os.MkdirAll(name, 0o700); err != nil {
		return err
	}
	return os.Chmod(name, 0o700)
}

func (osFS) ReadDir(name string) ([]fs.DirEntry, error) { return os.ReadDir(name) }
func (osFS) Stat(name string) (fs.FileInfo, error)      { return os.Stat(name) }
func (osFS) Open(name string) (io.ReadCloser, error)    { return os.Open(name) }

var errTooLarge = errors.New("file too large")

func (osFS) ReadFile(name string, max int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errTooLarge
	}
	return data, nil
}
