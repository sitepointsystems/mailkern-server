package trace

import (
	"testing"
	"time"
)

// FlagSeq (M6.2): two numbers a second from 2026, above the delivery's and a release's seqs, and 0 outside its
// range. The flagged events are known events.
func TestFlagSeq(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if FlagSeq(start, true) != FlagSeqBase || FlagSeq(start, false) != FlagSeqBase+1 {
		t.Fatal("at the start")
	}
	if FlagSeq(start.Add(time.Second+time.Millisecond), true) != FlagSeqBase+2 {
		t.Fatal("a second later")
	}
	if FlagSeqBase <= DeliverySeq*2 {
		t.Fatal("below a release's seqs")
	}
	if FlagSeq(start.Add(-time.Second), true) != 0 {
		t.Fatal("before 2026")
	}
	last := start.Add(time.Duration((1<<32-1-FlagSeqBase)/2) * time.Second)
	if got := FlagSeq(last, false); got != 1<<32-1 {
		t.Fatalf("the last second: %d", got)
	}
	if FlagSeq(last.Add(time.Second), true) != 0 {
		t.Fatal("past the range")
	}
	if !Known(FlaggedSpam) || !Known(FlaggedHam) {
		t.Fatal("not known")
	}
}
