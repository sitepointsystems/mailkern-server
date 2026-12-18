// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// checkPrivateFile refuses a secret's file other users may read, or one another user owns (who could change it
// to point the backups elsewhere). root's file is accepted, as is the running user's.
func checkPrivateFile(p string, info fs.FileInfo) error {
	return checkPrivateMode(p, info, uint32(os.Getuid()))
}

func checkPrivateMode(p string, info fs.FileInfo, me uint32) error {
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s may be read by other users (mode %04o); chmod 600 it", p, perm)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != me && st.Uid != 0 {
		return fmt.Errorf("%s belongs to another user (uid %d); it must be this user's or root's", p, st.Uid)
	}
	return nil
}
