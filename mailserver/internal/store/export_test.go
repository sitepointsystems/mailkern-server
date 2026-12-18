// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import "log/slog"

// NewWithoutSync is New without the fsyncs, for a test that fills a large store.
func NewWithoutSync(root string, log *slog.Logger) (*Store, error) {
	return newStore(root, noSyncFS{}, log)
}
