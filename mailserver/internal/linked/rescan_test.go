// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The review of the faster flag changes (#1324): a server with CONDSTORE is listed whole every RescanEvery all the
// same; a large Inbox without CONDSTORE is not listed every minute; and the ways a server may offer CONDSTORE, or not
// quite: without ENABLE, an ENABLE that enables nothing, and a folder with NOMODSEQ.
//
// "Not before" is shown without waiting on a clock: the worker's clock (Puller.Now) runs with the real one plus a jump
// the test makes, so an hour passes when the test says so, and until then a few checks of the folder are counted at
// the fake provider and the change has not come.

// clock is the real time plus what the test has added.
type clock struct{ jumped atomic.Int64 }

func (c *clock) now() time.Time       { return time.Now().Add(time.Duration(c.jumped.Load())) }
func (c *clock) jump(d time.Duration) { c.jumped.Add(int64(d)) }
func (c *clock) on(p *Puller)         { p.Now = c.now }

// notBefore sets a flag there, lets the worker check the folder three more times, and fails when the change came all
// the same, or the folder was listed whole meanwhile.
func notBefore(t *testing.T, cs *condstore, here, there side, folder, subject string) {
	t.Helper()
	eventually(t, "the sync's listing of "+folder, func() bool { return cs.lists(folder) > 0 })
	whole, opened := cs.lists(folder), cs.opens(folder)
	there.flag(subject, store.FlagSeen, 0)
	eventually(t, "three more checks of "+folder, func() bool { return cs.opens(folder) >= opened+3 })
	if here.flags(subject) != 0 || cs.lists(folder) != whole {
		t.Fatalf("before it was due: the flag here %v, %d whole listings more", here.flags(subject), cs.lists(folder)-whole)
	}
}

func TestWithCondstoreAFolderIsListedWholeEveryHourWhenItsCounterDoesNotMove(t *testing.T) {
	t.Parallel()
	var cs *condstore
	var c clock
	here, there, _ := waiting(t, func(o *otherServer) imap.Options {
		cs = newCondstore(t, o.st)
		cs.frozen = true // its HIGHESTMODSEQ does not move for the change
		return cs.start(t, o.opts)
	}, c.on, func(p *Puller) { p.RescanEvery = time.Hour })
	notBefore(t, cs, here, there, "Work", "work 1")
	whole := cs.lists("Work")
	c.jump(time.Hour) // the safety rescan is due
	eventually(t, "the flag here, by the hour's whole listing", func() bool { return here.flags("work 1")&store.FlagSeen != 0 })
	if cs.lists("Work") <= whole {
		t.Error("the change came without a whole listing")
	}
}

func TestWithoutCondstoreALargeInboxIsListedEveryScanNotEveryMinute(t *testing.T) {
	t.Parallel()
	var cs *condstore
	var c clock
	here, there, _ := waiting(t, func(o *otherServer) imap.Options {
		cs = newCondstore(t, o.st)
		cs.plain = true // our own server as it is: no CONDSTORE
		return cs.start(t, o.opts)
	}, c.on, func(p *Puller) {
		p.MinuteInbox = 1 // the test's Inbox of two is "large"
		p.ScanEvery = time.Hour
	})
	notBefore(t, cs, here, there, "INBOX", "inbox 1")
	whole := cs.lists("INBOX")
	c.jump(time.Hour) // ScanEvery has passed
	eventually(t, "the flag here, by the scan", func() bool { return here.flags("inbox 1")&store.FlagSeen != 0 })
	if cs.lists("INBOX") <= whole {
		t.Error("the change came without a whole listing")
	}
}

func TestWithCondstoreAndWithoutEnableEachFolderIsOpenedWithCondstore(t *testing.T) {
	t.Parallel()
	var cs *condstore
	here, there, logs := waiting(t, func(o *otherServer) imap.Options {
		cs = newCondstore(t, o.st)
		cs.noEnable = true
		return cs.start(t, o.opts)
	})
	eventually(t, "the sync's listing of Work", func() bool { return cs.lists("Work") > 0 })
	there.flag("work 1", store.FlagSeen, 0)
	eventually(t, "the flag here", func() bool { return here.flags("work 1")&store.FlagSeen != 0 })
	if cs.count("ENABLE") != 0 {
		t.Error("ENABLE was sent to a server that does not offer it")
	}
	if cs.count(" (CONDSTORE)") == 0 || cs.told("Work") == 0 {
		t.Errorf("CONDSTORE was not used: %d opens with it, %d changes told", cs.count(" (CONDSTORE)"), cs.told("Work"))
	}
	if !strings.Contains(logs.String(), "condstore=true") {
		t.Error("the capabilities line does not say CONDSTORE is in use")
	}
}

func TestAnEnableThatEnablesNothingLeavesCondstoreOff(t *testing.T) {
	t.Parallel()
	var cs *condstore
	here, there, logs := waiting(t, func(o *otherServer) imap.Options {
		cs = newCondstore(t, o.st)
		cs.silentEnable = true
		return cs.start(t, o.opts)
	}, func(p *Puller) { p.ScanEvery = time.Second }) // the timed scan, as on a server without CONDSTORE
	there.flag("work 1", store.FlagSeen, 0)
	eventually(t, "the flag here, by the timed scan", func() bool { return here.flags("work 1")&store.FlagSeen != 0 })
	if !strings.Contains(logs.String(), "condstore=false") {
		t.Errorf("CONDSTORE was taken as on after an ENABLE that enabled nothing: %q", logs.String())
	}
	if cs.count("CHANGEDSINCE") != 0 || cs.count(" (CONDSTORE)") != 0 {
		t.Error("CONDSTORE was used half way")
	}
}

func TestAFolderWithNomodseqFallsBackToTheTimedScan(t *testing.T) {
	t.Parallel()
	var cs *condstore
	here, there, _ := waiting(t, func(o *otherServer) imap.Options {
		cs = newCondstore(t, o.st)
		cs.nomodseq["work"] = true
		return cs.start(t, o.opts)
	}, func(p *Puller) { p.ScanEvery = time.Second })
	eventually(t, "the sync's listing of Work", func() bool { return cs.lists("Work") > 0 })
	there.flag("work 1", store.FlagSeen, 0)
	eventually(t, "the flag here, by the timed scan", func() bool { return here.flags("work 1")&store.FlagSeen != 0 })
	if cs.told("Work") != 0 {
		t.Error("CHANGEDSINCE was asked of a folder with NOMODSEQ")
	}
	// the Inbox has a counter, and goes on with it
	eventually(t, "the sync's listing of the Inbox", func() bool { return cs.lists("INBOX") > 0 })
	there.flag("inbox 1", store.FlagSeen, 0)
	eventually(t, "the Inbox flag here", func() bool { return here.flags("inbox 1")&store.FlagSeen != 0 })
}
