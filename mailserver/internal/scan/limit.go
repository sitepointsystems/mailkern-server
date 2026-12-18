// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package scan

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Limits are the platform's limits on scanning (docs/VIRUS-SCANNING.md, section 5).
type Limits struct {
	Timeout     time.Duration // one scan, the wait for a slot included; 0 is DefaultTimeout
	MaxBytes    int64         // the largest message sent to the scanner; 0 is DefaultMaxBytes
	Concurrency int           // scans at once; 0 is DefaultConcurrency
}

// The defaults and bounds of section 5.
const (
	DefaultTimeout     = 60 * time.Second
	DefaultMaxBytes    = 25 << 20 // the message size limit
	DefaultConcurrency = 4

	MinTimeout     = 5 * time.Second
	MaxTimeout     = 300 * time.Second
	CeilingBytes   = 50 << 20 // Mailkern's message ceiling
	MaxConcurrency = 32
)

// Validate checks the limits against the bounds of section 5, a zero field counting as its default. Limit itself
// takes any positive values, so tests can use short timeouts; the configuration is checked with Validate.
func (l Limits) Validate() error {
	l = l.withDefaults()
	var problems []error
	if l.Timeout < MinTimeout || l.Timeout > MaxTimeout {
		problems = append(problems, fmt.Errorf("scan timeout %s is outside %s to %s", l.Timeout, MinTimeout, MaxTimeout))
	}
	if l.MaxBytes < 1 || l.MaxBytes > CeilingBytes {
		problems = append(problems, fmt.Errorf("scan max bytes %d is outside 1 to %d", l.MaxBytes, CeilingBytes))
	}
	if l.Concurrency < 1 || l.Concurrency > MaxConcurrency {
		problems = append(problems, fmt.Errorf("scan concurrency %d is outside 1 to %d", l.Concurrency, MaxConcurrency))
	}
	return errors.Join(problems...)
}

func (l Limits) withDefaults() Limits {
	if l.Timeout == 0 {
		l.Timeout = DefaultTimeout
	}
	if l.MaxBytes == 0 {
		l.MaxBytes = DefaultMaxBytes
	}
	if l.Concurrency == 0 {
		l.Concurrency = DefaultConcurrency
	}
	return l
}

// Limit applies the limits around any scanner, so each scanner stays small:
//   - a message larger than MaxBytes (or with a negative size or no reader) is Unscanned, too_large (error), and
//     the scanner is not called;
//   - at most Concurrency scans run at once; one that finds no free slot before its deadline is Unscanned, busy;
//   - every scan has the Timeout as its deadline (or the caller's, when that is sooner); past it the verdict is
//     Unscanned, timeout, even when the scanner does not return. Its slot is then freed only when it does, so the
//     semaphore bounds the scanner's connections and not only the callers. Until then it may still read the
//     message: after a timeout the caller may close Message.R, but must not reuse the memory behind it;
//   - the verdict is bounded: a known result, at most 8 names of at most 128 printable ASCII bytes, a known reason,
//     and Took from the call to the answer, the wait for the slot included.
//
// A negative limit is treated as its default.
func Limit(s Scanner, l Limits) Scanner {
	if l.Timeout < 0 {
		l.Timeout = 0
	}
	if l.MaxBytes < 0 {
		l.MaxBytes = 0
	}
	if l.Concurrency < 0 {
		l.Concurrency = 0
	}
	l = l.withDefaults()
	return &limited{s: s, l: l, slots: make(chan struct{}, l.Concurrency)}
}

type limited struct {
	s     Scanner
	l     Limits
	slots chan struct{}
}

func (x *limited) Name() string { return x.s.Name() }

func (x *limited) Scan(ctx context.Context, m Message) Verdict {
	start := time.Now()
	v := x.scan(ctx, m)
	v = v.clean()
	v.Took = time.Since(start)
	return v
}

func (x *limited) scan(ctx context.Context, m Message) Verdict {
	if m.R == nil || m.Size < 0 {
		return Unscannable(ReasonError)
	}
	if m.Size > x.l.MaxBytes {
		return Unscannable(ReasonTooLarge)
	}
	ctx, cancel := context.WithTimeout(ctx, x.l.Timeout)
	defer cancel()
	select {
	case x.slots <- struct{}{}:
	case <-ctx.Done():
		return Unscannable(ReasonBusy)
	}
	answer := make(chan Verdict, 1)
	go func() {
		defer func() { <-x.slots }()
		answer <- x.s.Scan(ctx, m)
	}()
	select {
	case v := <-answer:
		if v.Result == Unscanned && ctx.Err() != nil && v.Reason != ReasonTooLarge {
			v.Reason = ReasonTimeout
		}
		return v
	case <-ctx.Done():
		return Unscannable(ReasonTimeout)
	}
}

// Status asks the scanner within the Timeout. It takes no slot: a status question is cheap and must answer while
// every slot is busy with a scan.
func (x *limited) Status(ctx context.Context) Status {
	ctx, cancel := context.WithTimeout(ctx, x.l.Timeout)
	defer cancel()
	st := x.s.Status(ctx)
	st.Engine, st.Signatures = CleanName(st.Engine), CleanName(st.Signatures)
	if st.CheckedAt.IsZero() {
		st.CheckedAt = time.Now()
	}
	return st
}
