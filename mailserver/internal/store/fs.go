package store

import (
	"errors"
	"io"
	"io/fs"
	"os"
)

// fileSystem is the part of the file system the store uses. The daemon uses osFS; the tests put one in its
// place that fails at a chosen step.
type fileSystem interface {
	// Create makes a new file for writing, mode 0600; it fails when the name exists.
	Create(name string) (file, error)
	Rename(oldpath, newpath string) error
	Remove(name string) error
	// SyncDir makes the directory's entries durable.
	SyncDir(name string) error
	// Mkdir makes one directory, mode 0700, and reports whether it made it; an existing directory is not an
	// error.
	Mkdir(name string) (bool, error)
	ReadDir(name string) ([]fs.DirEntry, error)
	// Lstat does not follow a symbolic link, so a link planted in the store is seen as one.
	Lstat(name string) (fs.FileInfo, error)
	// Open opens a file for reading.
	Open(name string) (io.ReadCloser, error)
	// Append opens a file for appending, creating it with mode 0600 when it is missing.
	Append(name string) (file, error)
	// Truncate cuts a file to size and makes that durable.
	Truncate(name string, size int64) error
	// Link makes newname a second name of the file oldname (a hard link); it fails when newname exists.
	Link(oldname, newname string) error
	// Lock takes the one lock there is on a directory, against other processes too, until unlock is called or the
	// process ends. While another has it, Lock waits, or without wait answers false.
	Lock(dir string, wait bool) (unlock func(), ok bool, err error)
}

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

func (osFS) Mkdir(name string) (bool, error) {
	err := os.Mkdir(name, 0o700)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrExist) {
		info, serr := os.Lstat(name)
		if serr == nil && info.IsDir() {
			return false, nil
		}
		return false, errors.New("store: " + name + " exists and is not a directory")
	}
	return false, err
}

func (osFS) ReadDir(name string) ([]fs.DirEntry, error) { return os.ReadDir(name) }
func (osFS) Lstat(name string) (fs.FileInfo, error)     { return os.Lstat(name) }
func (osFS) Open(name string) (io.ReadCloser, error)    { return os.Open(name) }
func (osFS) Link(oldname, newname string) error         { return os.Link(oldname, newname) }

func (osFS) Append(name string) (file, error) {
	return os.OpenFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
}

func (osFS) Truncate(name string, size int64) error {
	f, err := os.OpenFile(name, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
