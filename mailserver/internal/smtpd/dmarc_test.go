package smtpd

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dkim"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spf"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// fakeDMARC records what it was asked and answers every author with disposition.
type fakeDMARC struct {
	mu          sync.Mutex
	disposition dmarc.Policy
	authors     [][]string
	ids         []dmarc.Identifiers
}

func (f *fakeDMARC) Check(_ context.Context, authors []string, ids dmarc.Identifiers) ([]dmarc.Outcome, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.authors, f.ids = append(f.authors, authors), append(f.ids, ids)
	var out []dmarc.Outcome
	for _, a := range authors {
		o := dmarc.Outcome{Result: dmarc.Pass, Author: a, PolicyDomain: a, OrgDomain: a, Policy: f.disposition, Disposition: dmarc.PolicyNone}
		if f.disposition != dmarc.PolicyNone {
			o.Result, o.Disposition, o.Reason = dmarc.Fail, f.disposition, "not aligned"
		}
		out = append(out, o)
	}
	return out, 3
}

func dmarcServer(t *testing.T, disposition dmarc.Policy) (*Server, *fakeDeliverer, *fakeDMARC) {
	t.Helper()
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	srv.SetDKIM(&fakeDKIM{results: []dkim.Result{{Status: dkim.Pass, Domain: "signer.example", BodyLength: -1}, {Status: dkim.Fail, Domain: "bad.example", BodyLength: -1}}})
	f := &fakeDMARC{disposition: disposition}
	srv.SetDMARC(f)
	return srv, del, f
}

func sendData(t *testing.T, srv *Server, msg string, code int, contains ...string) {
	t.Helper()
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<a@sender.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(msg + ".\r\n")
	c.expect(code, contains...)
	c.cmd("QUIT", 221)
}

func TestDMARCReadsTheAuthorsAndRecordsTheOutcome(t *testing.T) {
	srv, del, f := dmarcServer(t, dmarc.PolicyQuarantine)
	sendData(t, srv, "Subject: x\r\nFrom: \"Shop\" <news@Shop.Example>, other@shop.example, b@second.example\r\n\r\nHi.\r\n", 250)
	if strings.Join(f.authors[0], " ") != "shop.example second.example" {
		t.Fatalf("%q", f.authors)
	}
	// only the DKIM signatures that passed count; SPF was not checked on a pipe
	if f.ids[0].SPFDomain != "" || strings.Join(f.ids[0].DKIMDomains, " ") != "signer.example" {
		t.Fatalf("%+v", f.ids)
	}
	d := del.envs[0].DMARC
	if d == nil || len(d.Results) != 2 || d.Results[0].Disposition != dmarc.PolicyQuarantine || d.Lookups != 3 {
		t.Fatalf("%+v", d)
	}
	if c := srv.Counters(); c["dmarc_fail"] != 2 || c["dmarc_rejected"] != 0 {
		t.Fatalf("%v", c)
	}
}

func TestIdentifiersTakeOnlyTheMailFromIdentityThatPassed(t *testing.T) {
	env := &Envelope{SPF: &spf.Outcome{Result: spf.Pass, Identity: "mailfrom", Domain: "bounce.example"}}
	if identifiers(env).SPFDomain != "bounce.example" {
		t.Fatal("mailfrom pass")
	}
	for _, o := range []spf.Outcome{{Result: spf.Pass, Identity: "helo", Domain: "h.example"}, {Result: spf.SoftFail, Identity: "mailfrom", Domain: "x.example"}} {
		if identifiers(&Envelope{SPF: &o}).SPFDomain != "" {
			t.Fatalf("%+v counted", o)
		}
	}
}

func TestDMARCRejectIsRefusedAndNothingIsStored(t *testing.T) {
	srv, del, _ := dmarcServer(t, dmarc.PolicyReject)
	sendData(t, srv, "From: ceo@bank.example\r\nSubject: x\r\n\r\nPay.\r\n", 550, "5.7.1", "DMARC policy of bank.example", "trace")
	if _, committed, aborted := del.counts(); committed != 0 || aborted != 1 {
		t.Fatalf("committed %d aborted %d", committed, aborted)
	}
	if c := srv.Counters(); c["dmarc_rejected"] != 1 || c[CountDeliveryRefused] != 1 {
		t.Fatalf("%v", c)
	}
}

func TestFromFieldsThatCannotBeChecked(t *testing.T) {
	for name, tc := range map[string]struct {
		msg      string
		code     int
		contains string
	}{
		"two From fields":      {"From: a@one.example\r\nFrom: b@two.example\r\n\r\nx\r\n", 554, "5.6.0"},
		"a malformed From":     {"From: <a@one.example\r\n\r\nx\r\n", 554, "5.6.0"},
		"an empty group":       {"From: undisclosed:;\r\n\r\nx\r\n", 554, "5.6.0"},
		"no domain":            {"From: a@\r\n\r\nx\r\n", 554, "5.6.0"},
		"five domains":         {"From: a@1.example, b@2.example, c@3.example, d@4.example, e@5.example\r\n\r\nx\r\n", 554, "too many domains"},
		"a header beyond 1 MB": {"From: a@one.example\r\n" + strings.Repeat("X-Pad: "+strings.Repeat("p", 900)+"\r\n", 1200) + "\r\nx\r\n", 554, "beyond our limits"},
		"a field too long":     {"From: a@one.example\r\nX-Long: " + strings.Repeat("yy\r\n ", 30000) + "z\r\n\r\nx\r\n", 554, "5.6.0"},
	} {
		srv, del, f := dmarcServer(t, dmarc.PolicyNone)
		srv.cfg.MaxMessageSize = 4 << 20
		sendData(t, srv, tc.msg, tc.code, tc.contains)
		if _, committed, _ := del.counts(); committed != 0 || len(f.authors) != 0 {
			t.Fatalf("%s: stored or checked", name)
		}
	}
}

func TestNoFromFieldIsAPermErrorAndTaken(t *testing.T) {
	srv, del, f := dmarcServer(t, dmarc.PolicyReject)
	sendData(t, srv, "Subject: no author\r\n\r\nHi.\r\n", 250)
	d := del.envs[0].DMARC
	if len(f.authors) != 0 || d == nil || len(d.Results) != 1 || d.Results[0].Result != dmarc.PermError || d.Results[0].Author != "" {
		t.Fatalf("%+v", d)
	}
	// without a header section at all, the same
	srv2, del2, _ := dmarcServer(t, dmarc.PolicyReject)
	sendData(t, srv2, "\r\nJust a body.\r\n", 250)
	if d := del2.envs[0].DMARC; d == nil || d.Results[0].Result != dmarc.PermError {
		t.Fatalf("%+v", d)
	}
}

// The header section is found across writes of any size, and the From field after a long header still counts.
func TestTheHeaderIsKeptAcrossWrites(t *testing.T) {
	srv, _, f := dmarcServer(t, dmarc.PolicyNone)
	pad := strings.Repeat("X-Pad: "+strings.Repeat("p", 500)+"\r\n", 300) // 150 KB, many writes
	sendData(t, srv, pad+"From: last@late.example\r\n\r\nFrom: body@not-a-header.example\r\n", 250)
	if len(f.authors) != 1 || strings.Join(f.authors[0], " ") != "late.example" {
		t.Fatalf("%q", f.authors)
	}
}

// The real checker, through the server, on a zone: an outside value that is not a domain name stays printable.
func TestDMARCWithTheRealChecker(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	srv.SetDKIM(&fakeDKIM{})
	srv.SetDMARC(dmarc.Checker{DNS: dnsq.NewZone().Set("TXT", "_dmarc.bank.example", "v=DMARC1; p=quarantine")})
	sendData(t, srv, "From: =?utf-8?q?x?= <a@bänk.example>\r\n\r\nx\r\n", 250)
	d := del.envs[0].DMARC
	if d == nil || d.Results[0].Result != dmarc.PermError || strings.ContainsFunc(d.Results[0].Author, func(r rune) bool { return r > 0x7e }) {
		t.Fatalf("%+v", d)
	}
	sendData(t, srv, "From: a@bank.example\r\n\r\nx\r\n", 250)
	if d := del.envs[1].DMARC; d.Results[0].Result != dmarc.Fail || d.Results[0].Disposition != dmarc.PolicyQuarantine {
		t.Fatalf("%+v", d)
	}
}

// The dmarc event carries the record's policy tags for the aggregate reports (M5.6), never its reporting
// addresses; a domain without a record has none.
func TestTheDMARCEventCarriesThePublishedPolicy(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	srv.SetDKIM(&fakeDKIM{})
	srv.SetDMARC(dmarc.Checker{DNS: dnsq.NewZone().
		Set("TXT", "_dmarc.bank.example", "v=DMARC1; p=quarantine; sp=reject; adkim=s; t=y; rua=mailto:reports@bank.example; ruf=mailto:f@bank.example")})
	m := &trace.Memory{}
	srv.SetTrace(m)
	sendData(t, srv, "From: a@bank.example\r\n\r\nx\r\n", 250)
	sendData(t, srv, "From: a@nopolicy.example\r\n\r\nx\r\n", 250)
	var got []string
	for _, e := range m.Events("") {
		if e.Name == trace.DMARC {
			got = append(got, data(t, e))
		}
	}
	if len(got) != 2 {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(got[0], `"published":{"adkim":"s","aspf":"r","np":"","p":"quarantine","sp":"reject","t":true}`) ||
		strings.Contains(got[0], "@") || strings.Contains(got[0], "mailto") {
		t.Fatalf("%s", got[0])
	}
	if strings.Contains(got[1], "published") || !strings.Contains(got[1], `"result":"none"`) {
		t.Fatalf("%s", got[1])
	}
}
