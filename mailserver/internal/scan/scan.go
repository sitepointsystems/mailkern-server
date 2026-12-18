// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package scan is mk-mail's virus scanning (docs/VIRUS-SCANNING.md, section 4): the Scanner interface every
// scanner sits behind, the Verdict it answers with, the limits around any scanner (Limit), the decision for several
// recipients with their own policies (Decide), the X-Mailkern-Virus header value (Header) and a fixed scanner for
// tests (Fixed). The first scanner is ClamAV's clamd, in scan/clamd. Standard library only.
//
// Monitor keeps a scanner's state for the health answer. Mail received on port 25 is scanned (smtpd's virus.go, slice
// V3); submission is not yet (V4).
package scan

import (
	"context"
	"io"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Result is what a scanner found.
type Result string

const (
	Clean     Result = "clean"
	Infected  Result = "infected"
	Unscanned Result = "unscanned" // the scanner could not say; Reason says why
)

// The reasons of an Unscanned verdict.
const (
	ReasonUnavailable = "unavailable" // the connection was refused, or the dial failed
	ReasonTimeout     = "timeout"     // the scan's deadline passed
	ReasonBusy        = "busy"        // no slot freed before the deadline
	ReasonTooLarge    = "too_large"   // larger than the scanner takes
	ReasonError       = "error"       // the scanner answered an error, nothing, or something unreadable
)

// The bounds of a verdict's names (section 8: the trace's names).
const (
	MaxNames     = 8
	MaxNameBytes = 128
)

// Verdict is one scan's answer. A scanner never returns an error: every failure is Unscanned with a Reason, so
// the caller has one value to decide on and the policy alone decides what a failure means.
type Verdict struct {
	Result     Result
	Names      []string      // what was found: at most 8, each at most 128 printable ASCII bytes
	Reason     string        // Unscanned: "unavailable", "timeout", "busy", "too_large", "error"
	Engine     string        // "clamav 1.5.5"
	Signatures string        // "28196"; "" when the scanner does not say
	Bytes      int64         // what was sent to the scanner
	Took       time.Duration // from the call to the answer, the wait for a free slot included
}

// Message is what a scanner reads: the message as it will be stored or sent, and its parse when there is one, so
// a scanner that takes one file at a time (ICAP) can walk the parts without parsing again.
type Message struct {
	R      io.ReaderAt
	Size   int64
	Parsed *mimeparse.Message // nil when the path did not parse it (submission)
}

// Scanner is a virus scanner behind a socket.
type Scanner interface {
	Name() string // "clamav", "icap": for the trace and the logs
	Scan(ctx context.Context, m Message) Verdict
	Status(ctx context.Context) Status // reachable or not, engine, signatures and their date
}

// Status is what the health page and the admin UI show.
type Status struct {
	Reachable      bool
	Engine         string
	Signatures     string
	SignaturesDate time.Time // zero when unknown
	CheckedAt      time.Time
}

// Unscannable is an Unscanned verdict with its reason.
func Unscannable(reason string) Verdict {
	return Verdict{Result: Unscanned, Reason: reason}
}

// CleanName bounds one name a scanner reported: printable ASCII only (anything else becomes '?'), at most
// MaxNameBytes bytes, without surrounding spaces. A name comes from a socket and ends up in a header, the trace and
// the admin UI, so nothing else may pass.
func CleanName(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < MaxNameBytes; i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e {
			c = '?'
		}
		b.WriteByte(c)
	}
	return strings.TrimSpace(b.String())
}

// cleanNames bounds a verdict's names: each through CleanName, empty ones dropped, at most MaxNames.
func cleanNames(names []string) []string {
	var out []string
	for _, n := range names {
		if len(out) == MaxNames {
			break
		}
		if n = CleanName(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// clean makes a verdict safe to hand on: a known Result (anything else is Unscanned, error), names only with
// Infected and bounded, a known Reason only with Unscanned, and the engine and signatures bounded like a name.
func (v Verdict) clean() Verdict {
	switch v.Result {
	case Clean:
		v.Names, v.Reason = nil, ""
	case Infected:
		v.Names, v.Reason = cleanNames(v.Names), ""
	default:
		v.Result, v.Names = Unscanned, nil
		switch v.Reason {
		case ReasonUnavailable, ReasonTimeout, ReasonBusy, ReasonTooLarge, ReasonError:
		default:
			v.Reason = ReasonError
		}
	}
	v.Engine, v.Signatures = CleanName(v.Engine), CleanName(v.Signatures)
	return v
}

// Fixed is a scanner that always answers v (bounded as Limit bounds a verdict), for tests that need no socket.
// Its Status is reachable, with v's engine and signatures.
func Fixed(v Verdict) Scanner {
	return fixed{v: v.clean()}
}

type fixed struct{ v Verdict }

func (fixed) Name() string { return "fixed" }

func (f fixed) Scan(context.Context, Message) Verdict {
	v := f.v
	v.Names = append([]string(nil), f.v.Names...)
	return v
}

func (f fixed) Status(context.Context) Status {
	return Status{Reachable: true, Engine: f.v.Engine, Signatures: f.v.Signatures, CheckedAt: time.Now()}
}
