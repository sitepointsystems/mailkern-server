// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
)

// outboundDamaged lists the outbound spool's damaged entries (#1553, docs/MAILSERVER.md section 1, "The outbound
// spool"): the files mk-mail moved to damaged/ because an envelope or its message could not be read. mk-mail never
// hands them over and never deletes them; an operator looks at them and removes them. It changes nothing.
func outboundDamaged(args []string, stdout, stderr io.Writer) int {
	set := flag.NewFlagSet("outbound-damaged", flag.ContinueOnError)
	set.SetOutput(stderr)
	dir := set.String("dir", spool.DefaultOutboundDir, "the outbound spool (MK_MAIL_OUTBOUND_SPOOL_DIR)")
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintf(stderr, "mk-admin outbound-damaged: [-dir DIR]\n\n%s", usage)
		return 2
	}
	entries, err := os.ReadDir(filepath.Join(*dir, "damaged"))
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(stdout, "outbound-damaged files=0")
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin outbound-damaged: %v\n", err)
		return 1
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		switch {
		case a.Name() < b.Name():
			return -1
		case a.Name() > b.Name():
			return 1
		}
		return 0
	})
	n := 0
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		n++
		fmt.Fprintf(stdout, "damaged %s bytes=%d modified=%s\n", e.Name(), info.Size(), info.ModTime().UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(stdout, "outbound-damaged files=%d\n", n)
	return 0
}
