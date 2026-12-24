// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// expiryNotice is the notification below as the control plane's contract test sends it on
// (tests/Contract/InternalApiTest.php), so the two halves of the way to the outside sender hold to one message. Its
// trace id and its boundary, which are random, are fixed in the file, and its line ends are LF.
const expiryNotice = "../controlplane/testdata/expiry-notice.eml"

var reportBoundary = regexp.MustCompile(`mk-report-[0-9a-f]{24}`)

// #1779: mail for a tenant that stays suspended waits 31 days, and its outside sender then gets exactly one
// notification, through that tenant, which does not say that it is suspended.
func TestAnOutsideSenderOfASuspendedTenantGetsOneNotice(t *testing.T) {
	const held = "held@news-published.example"
	e, r, b, rec := lookups(t)
	e.res.set(held, two)
	r.suspended[two.Tenant] = true
	e.putWith(t, msg, withLogin, rcpt(held))
	for d := time.Duration(0); d < 30*day; d += day {
		e.now = received.Add(d)
		if n := e.agent.RunOnce(); n != 0 || len(b.got()) != 0 {
			t.Fatalf("not held on day %d", d/day)
		}
	}
	e.now = received.Add(31 * day)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	// nothing more comes, also after a restart
	e.restart(t)
	e.rewire()
	e.now = e.now.Add(day)
	e.agent.RunOnce()

	calls := b.got()
	if len(calls) != 1 || calls[0].kind != "outbound" || calls[0].account != held || calls[0].to != "sender@example.org" {
		t.Fatalf("%+v", calls)
	}
	if ev := rec.bounced(); len(ev) != 1 || ev[0].Data["sent"] != "outbound" || ev[0].Data["reason"] != "tenant_suspended" || ev[0].Data["why"] != nil {
		t.Fatalf("%+v", ev)
	}
	if strings.Contains(strings.ToLower(strings.ReplaceAll(calls[0].msg, "=\r\n", "")), "suspend") {
		t.Fatalf("the notification says that the tenant is suspended\n%s", calls[0].msg)
	}
	got := strings.ReplaceAll(calls[0].msg, calls[0].trace, "tr_CBCDEFGHIJKLMNOPQRSTUVWXYZ.1")
	got = reportBoundary.ReplaceAllString(got, "mk-report-0123456789abcdef01234567")
	got = strings.ReplaceAll(got, "\r\n", "\n")
	want, err := os.ReadFile(expiryNotice)
	if err != nil || got != string(want) {
		t.Fatalf("%s is not the notification (%v); it is:\n%s", expiryNotice, err, got)
	}
}
