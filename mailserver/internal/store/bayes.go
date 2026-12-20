package store

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
)

// ReadBayes reads a tenant's token database of the learning filter (M6.1, package bayes), at most max bytes. A
// tenant without one gives an error that is fs.ErrNotExist. A link or other non-regular file in its place is
// refused.
func (s *Store) ReadBayes(tenant string, max int64) ([]byte, error) {
	p, err := Path(s.root, Loc{Kind: KindBayes, Mailbox: Mailbox{Tenant: tenant}})
	if err != nil {
		return nil, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return nil, err
	}
	info, err := s.fs.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("store: bayes.db is not a regular file")
	}
	data, err := s.readFile(p, max)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return data, nil
}

// WriteBayes replaces a tenant's token database: written in tmp/, fsynced and renamed, so a crash leaves the old
// file or the new one, never a part.
func (s *Store) WriteBayes(tenant string, data []byte) error {
	p, err := Path(s.root, Loc{Kind: KindBayes, Mailbox: Mailbox{Tenant: tenant}})
	if err != nil {
		return err
	}
	if s.tenantErased(tenant) { // nothing is made again under an erased tenant's id (#1569)
		return ErrGone
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return err
	}
	return s.writeAtomic(p, func(w io.Writer) error {
		_, err := io.Copy(w, bytes.NewReader(data))
		return err
	})
}
