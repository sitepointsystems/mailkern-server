// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package trace

import "testing"

// ForwardSeq (#1755): every recipient a message can have, with every try, has seqs of its own between the delivery's and
// the outbound spool's.
func TestForwardSeq(t *testing.T) {
	const mostRecipients = 1000 // the SMTP server's ceiling
	if got := ForwardSeq(0, 0); got != ForwardSeqBase || got <= DeliverySeq+mostRecipients {
		t.Fatalf("the first: %d", got)
	}
	if got := ForwardSeq(mostRecipients-1, ForwardEnd); got == 0 || got >= OutboundSeq {
		t.Fatalf("the last: %d", got)
	}
	if ForwardSeq(1, 0) != ForwardSeq(0, ForwardEnd)+1 || ForwardSeq(3, 5) != ForwardSeq(3, 4)+1 || ForwardSeq(0, 9999) != ForwardSeq(0, ForwardEnd) {
		t.Fatal("two events share a seq")
	}
	if ForwardSeq(-1, 0) != 0 || ForwardSeq(maxForwardRcpt+1, 0) != 0 {
		t.Fatal("a place that does not exist")
	}
	for _, name := range []string{ForwardQueued, ForwardSent, ForwardWaiting, ForwardFailed, ForwardSkipped} {
		if !Known(name) {
			t.Fatal(name)
		}
	}
}
