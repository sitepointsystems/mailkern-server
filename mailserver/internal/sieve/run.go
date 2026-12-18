// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sieve

import (
	"errors"
	"slices"
	"strings"
	"time"
)

// Running a script on a message (RFC 5228, sections 2.10 and 4): the commands in order, the implicit keep unless
// an action cancels it, the flags of imap4flags (RFC 5232) in one internal variable. The run makes no change
// itself: it answers what to do (Result), and the delivery does it. A run that errs answers nothing but its error,
// and the caller files the message into the Inbox, as RFC 5228, 2.10.6 asks: a rule never loses a message.

// RunTime is the longest a run may take.
const RunTime = time.Second

// MaxWork bounds the comparisons of a run: the bytes they read and the steps of :matches patterns. It ends a run of
// a large script on a large message in a fraction of RunTime, so one mailbox's rules never hold up the delivery of
// the others' mail.
const MaxWork = 64 << 20

// The errors of a run.
var (
	ErrTooSlow      = errors.New("sieve: the script ran longer than its time")
	ErrTooManyRedir = errors.New("sieve: the script redirects more often than allowed")
)

// Context is what a run knows besides the message.
type Context struct {
	// EnvelopeFrom is the SMTP MAIL FROM ("" for the null sender); EnvelopeTo the recipient this copy is for.
	EnvelopeFrom, EnvelopeTo string
	// FolderExists answers mailboxexists; nil has no folder.
	FolderExists func(name string) bool
	// Now is the clock for the run's time limit; nil is time.Now.
	Now func() time.Time
}

// Filing is one copy to file: into the Inbox (Keep) or into a folder, by its JMAP id when the script gave one
// that exists and by its name otherwise, with its flags.
type Filing struct {
	Keep      bool
	Folder    string
	MailboxID string
	Create    bool
	// Flags are IMAP system flags (\Seen, \Answered, \Flagged, \Deleted, \Draft) and keywords in lower case.
	Flags []string
}

// Result is what a run decided.
type Result struct {
	Filings []Filing
	// Redirects are the addresses to forward a copy to, lower case, each once.
	Redirects []string
	// Actions name what the script did, for the log: "keep", "fileinto", "redirect", "discard", "flags" and
	// "implicit keep".
	Actions []string
}

type stopRun struct{}

func (stopRun) Error() string { return "stop" }

type run struct {
	m        *Mail
	ctx      Context
	deadline time.Time
	now      func() time.Time
	work     int
	budget   int
	flags    []string
	implicit bool
	res      Result
}

// Run runs the script on a message.
func (s *Script) Run(m *Mail, ctx Context) (Result, error) {
	now := ctx.Now
	if now == nil {
		now = time.Now
	}
	r := &run{m: m, ctx: ctx, now: now, deadline: now().Add(RunTime), budget: MaxWork, implicit: true}
	err := r.block(s.cmds)
	var stop stopRun
	if err != nil && !errors.As(err, &stop) {
		return Result{}, err
	}
	if r.implicit {
		r.file(Filing{Keep: true, Flags: slices.Clone(r.flags)})
		r.action("implicit keep")
	}
	return r.res, nil
}

func (r *run) action(name string) {
	if !slices.Contains(r.res.Actions, name) {
		r.res.Actions = append(r.res.Actions, name)
	}
}

// file adds a copy unless the same place has one already (RFC 5228, 2.10.3: one copy per folder).
func (r *run) file(f Filing) {
	for _, have := range r.res.Filings {
		if have.Keep == f.Keep && strings.EqualFold(have.Folder, f.Folder) && have.MailboxID == f.MailboxID {
			return
		}
	}
	r.res.Filings = append(r.res.Filings, f)
}

func (r *run) tick() error {
	r.work++
	if r.work&63 == 0 && r.now().After(r.deadline) {
		return ErrTooSlow
	}
	return nil
}

func (r *run) block(cmds []command) error {
	for _, c := range cmds {
		if err := r.tick(); err != nil {
			return err
		}
		if err := r.command(c); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) command(c command) error {
	switch c := c.(type) {
	case ifCmd:
		for i, t := range c.tests {
			ok, err := r.test(t)
			if err != nil {
				return err
			}
			if ok {
				return r.block(c.blocks[i])
			}
		}
		if c.orElse != nil {
			return r.block(c.orElse)
		}
	case stopCmd:
		return stopRun{}
	case discardCmd:
		r.implicit = false
		r.action("discard")
	case keepCmd:
		flags := r.flags
		if c.hasFlags {
			flags = c.flags
		}
		r.implicit = false
		r.file(Filing{Keep: true, Flags: slices.Clone(flags)})
		r.action("keep")
	case fileintoCmd:
		flags := r.flags
		if c.hasFlags {
			flags = c.flags
		}
		if !c.copy {
			r.implicit = false
		}
		f := Filing{Folder: c.folder, MailboxID: c.mailboxID, Create: c.create, Flags: slices.Clone(flags)}
		if strings.EqualFold(c.folder, "INBOX") && c.mailboxID == "" {
			f = Filing{Keep: true, Flags: f.Flags}
		}
		r.file(f)
		r.action("fileinto")
	case redirectCmd:
		if !c.copy {
			r.implicit = false
		}
		if !slices.Contains(r.res.Redirects, c.address) {
			if len(r.res.Redirects) >= MaxRedirects {
				return ErrTooManyRedir
			}
			r.res.Redirects = append(r.res.Redirects, c.address)
		}
		r.action("redirect")
	case flagCmd:
		switch c.op {
		case flagSet:
			r.flags = slices.Clone(c.flags)
		case flagAdd:
			for _, f := range c.flags {
				if !slices.Contains(r.flags, f) {
					r.flags = append(r.flags, f)
				}
			}
		case flagRemove:
			r.flags = slices.DeleteFunc(r.flags, func(f string) bool { return slices.Contains(c.flags, f) })
		}
		r.action("flags")
	}
	return nil
}

// any reports whether one of the values matches one of the keys.
func (r *run) any(m matcher, values, keys []string) (bool, error) {
	for _, v := range values {
		for _, k := range keys {
			if err := r.tick(); err != nil {
				return false, err
			}
			ok := m.matches(v, k, &r.budget)
			if r.budget < 0 {
				return false, ErrTooSlow
			}
			if ok {
				return true, nil
			}
		}
	}
	return false, nil
}

func (r *run) test(t test) (bool, error) {
	if err := r.tick(); err != nil {
		return false, err
	}
	switch t := t.(type) {
	case constTest:
		return bool(t), nil
	case notTest:
		ok, err := r.test(t.t)
		return !ok, err
	case allofTest:
		for _, x := range t.ts {
			ok, err := r.test(x)
			if err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	case anyofTest:
		for _, x := range t.ts {
			ok, err := r.test(x)
			if err != nil || ok {
				return ok, err
			}
		}
		return false, nil
	case headerTest:
		for _, part := range r.m.parts(t.mo) {
			for _, name := range t.names {
				ok, err := r.any(t.m, r.m.headerValues(part, name, t.mo), t.keys)
				if err != nil || ok {
					return ok, err
				}
			}
		}
		return false, nil
	case addressTest:
		for _, part := range r.m.parts(t.mo) {
			for _, name := range t.names {
				var values []string
				for _, a := range r.m.addresses(part, name) {
					values = append(values, addressPart(a, t.part))
				}
				ok, err := r.any(t.m, values, t.keys)
				if err != nil || ok {
					return ok, err
				}
			}
		}
		return false, nil
	case envelopeTest:
		var values []string
		for _, p := range t.parts {
			a := r.ctx.EnvelopeFrom
			if p == "to" {
				a = r.ctx.EnvelopeTo
			}
			values = append(values, addressPart(a, t.part))
		}
		return r.any(t.m, values, t.keys)
	case existsTest:
		for _, part := range r.m.parts(t.mo) {
			all := true
			for _, name := range t.names {
				if len(r.m.rawValues(part, name)) == 0 {
					all = false
					break
				}
			}
			if all {
				return true, nil
			}
		}
		return false, nil
	case sizeTest:
		if t.over {
			return r.m.Size() > t.limit, nil
		}
		return r.m.Size() < t.limit, nil
	case bodyTest:
		return r.any(t.m, r.m.body(t.transform, t.types), t.keys)
	case hasflagTest:
		var keys []string
		for _, k := range t.keys {
			keys = append(keys, strings.Fields(k)...)
		}
		return r.any(t.m, r.flags, keys)
	case mailboxExistsTest:
		for _, n := range t.names {
			if strings.EqualFold(n, "INBOX") {
				continue
			}
			if r.ctx.FolderExists == nil || !r.ctx.FolderExists(n) {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}
