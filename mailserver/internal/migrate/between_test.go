// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"context"
	"errors"
	"testing"
)

// Job.Between (#1155): a linked account's sync runs between the pages of a pull. It is called with each page in the
// ledger, sees the folders placed so far (Placed, not whole) during a first run and the whole placement of the run
// before during a later one; an error it answers stops the run, and the next run stores nothing twice.

type betweenCall struct {
	stored, placed, kinds int
	whole                 bool
}

func TestBetweenSeesEachPageStoredAndThePlacementSoFar(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := labelled()
	src.add("INBOX", Message{ID: "inbox-2"})
	src.add("INBOX", Message{ID: "inbox-3"}) // three in the Inbox: two pages of two
	var calls []betweenCall
	j := dedupe(src)
	j.Between = func(context.Context) error {
		folders, kinds, whole := e.Placed(mb, origin)
		calls = append(calls, betweenCall{stored: total(t, st), placed: len(folders), kinds: len(kinds), whole: whole})
		return nil
	}
	if p, err := e.Run(context.Background(), j); err != nil || p.State != StateFinished {
		t.Fatalf("%v %+v", err, p)
	}
	// Inbox: two pages; Work, Travel, Trash: one each
	if len(calls) != 5 {
		t.Fatalf("Between was called %d times, want 5: %+v", len(calls), calls)
	}
	if c := calls[0]; c.stored != 2 || c.placed != 1 || c.whole || c.kinds != 4 {
		t.Errorf("after the first page: %+v, want the page stored, the Inbox placed, not whole, every kind", c)
	}
	if c := calls[1]; c.stored != 3 || c.placed != 1 {
		t.Errorf("after the Inbox: %+v", c)
	}
	if c := calls[4]; c.placed != 4 || c.whole {
		t.Errorf("after the last folder, the run not ended: %+v", c)
	}
	if folders, kinds, whole := e.Placed(mb, origin); len(folders) != 4 || len(kinds) != 4 || !whole {
		t.Errorf("after the run: %d folders, %d kinds, whole %v", len(folders), len(kinds), whole)
	}

	// a later run keeps the whole placement until it ends
	calls = nil
	src.add("INBOX", Message{ID: "inbox-4"})
	if _, err := e.Run(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if !c.whole || c.placed != 4 {
			t.Fatalf("during a later run: %+v, want the whole placement of the run before", c)
		}
	}
}

func TestAnErrorBetweenStopsTheRunAndTheNextStoresNothingTwice(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := labelled()
	src.add("INBOX", Message{ID: "inbox-2"})
	src.add("INBOX", Message{ID: "inbox-3"})
	broken := errors.New("the sync lost its connection")
	j := dedupe(src)
	j.Between = func(context.Context) error { return broken }
	if _, err := e.Run(context.Background(), j); !errors.Is(err, broken) {
		t.Fatalf("the run ended with %v, want the error of Between", err)
	}
	if got := total(t, st); got != 2 {
		t.Errorf("%d stored before the error, want the first page's 2", got)
	}
	if _, _, whole := e.Placed(mb, origin); whole {
		t.Error("a run that stopped half-way placed every folder")
	}
	opened := len(src.opened)

	j.Between = nil
	if p, err := e.Run(context.Background(), j); err != nil || p.State != StateFinished {
		t.Fatalf("%v %+v", err, p)
	}
	if got := total(t, st); got != 5 {
		t.Errorf("%d messages after the second run, want 5", got)
	}
	for _, id := range src.opened[:opened] {
		for _, again := range src.opened[opened:] {
			if id == again {
				t.Errorf("%s was downloaded twice", id)
			}
		}
	}
}
