// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

// Lock locks nothing: mk-mail runs in a Linux container, and this only lets the package compile on Windows.
func (osFS) Lock(string, bool) (unlock func(), ok bool, err error) { return func() {}, true, nil }
