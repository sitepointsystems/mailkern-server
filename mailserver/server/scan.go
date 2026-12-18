// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"fmt"
	"strconv"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan/clamd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
)

// The virus scanner's settings (docs/VIRUS-SCANNING.md, section 5).
const (
	envScanAddr        = "MK_MAIL_SCAN_ADDR"
	envScanTimeout     = "MK_MAIL_SCAN_TIMEOUT"
	envScanMaxBytes    = "MK_MAIL_SCAN_MAX_BYTES"
	envScanConcurrency = "MK_MAIL_SCAN_CONCURRENCY"
)

// openScanner makes the virus scanner from the environment: clamd at MK_MAIL_SCAN_ADDR, within the limits, with its
// state watched. Without an address it is nil and nothing is scanned, but a limit that is set is still checked. It does
// not connect: a scanner that is away or starting is each tenant's policy's matter, never a reason not to start.
func openScanner(getenv func(string) string) (*scan.Monitor, error) {
	var l scan.Limits
	if v := getenv(envScanTimeout); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", envScanTimeout, err)
		}
		if d == 0 {
			return nil, fmt.Errorf("%s: 0 is no limit to scan within", envScanTimeout) // Limits reads 0 as the default
		}
		l.Timeout = d
	}
	if v := getenv(envScanMaxBytes); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", envScanMaxBytes, err)
		}
		if n == 0 {
			return nil, fmt.Errorf("%s: 0 is no limit to scan within", envScanMaxBytes)
		}
		l.MaxBytes = n
	}
	if v := getenv(envScanConcurrency); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", envScanConcurrency, err)
		}
		if n == 0 {
			return nil, fmt.Errorf("%s: 0 is no limit to scan within", envScanConcurrency)
		}
		l.Concurrency = n
	}
	if err := l.Validate(); err != nil {
		return nil, fmt.Errorf("MK_MAIL_SCAN_*: %w", err)
	}
	addr := getenv(envScanAddr)
	if addr == "" {
		return nil, nil
	}
	c, err := clamd.New(addr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", envScanAddr, err)
	}
	return scan.Watch(scan.Limit(c, l)), nil
}

// setScan gives a server the scanner when there is one: port 25 (V3), and each submission path, the listeners on 587
// and 465 and the one behind JMAP, the extensions, CalDAV and the vacation replies (V4). They share the one scanner, so
// MK_MAIL_SCAN_CONCURRENCY bounds the scans of all of them together.
func setScan(srv *smtpd.Server, scanner *scan.Monitor) {
	if scanner != nil && srv != nil { // a nil *scan.Monitor must not become a non-nil Scanner
		srv.SetScan(scanner)
	}
}
