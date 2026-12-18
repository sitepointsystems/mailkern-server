// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import "io/fs"

// checkPrivateFile checks nothing on Windows: a file's mode bits say nothing there, and its ACL is the operator's
// to set (docs/OPERATIONS.md says so).
func checkPrivateFile(string, fs.FileInfo) error { return nil }
