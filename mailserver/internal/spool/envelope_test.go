package spool

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const validEnvelope = `{"version":1,"id":"ABCDEFGHIJKLMNOPQRSTUVWXYZ","trace_id":"tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1",` +
	`"session_trace_id":"tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ","received_at":"2026-12-05T12:00:00.123456789Z",` +
	`"remote_ip":"2001:db8::1","helo":"client.example.org","tls":true,"mail_from":"",` +
	`"recipients":["known@example.com","Postmaster"],"body":"7BIT","size":42,` +
	`"sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","verdict":"accept"}`

func TestReadEnvelopeAcceptsWhatTheSpoolWrites(t *testing.T) {
	e, err := ReadEnvelope([]byte(validEnvelope))
	if err != nil {
		t.Fatal(err)
	}
	if e.ID != "ABCDEFGHIJKLMNOPQRSTUVWXYZ" || e.MailFrom != "" || len(e.Recipients) != 2 || !e.TLS || e.Size != 42 {
		t.Fatalf("%+v", e)
	}
	if _, err := ReadEnvelope([]byte(validEnvelope + "\n")); err != nil {
		t.Fatalf("a trailing newline: %v", err)
	}
	// A submission: the account that logged in, inside TLS.
	sub, err := ReadEnvelope([]byte(strings.Replace(validEnvelope, `"tls":true,`, `"tls":true,"auth":"known@example.com",`, 1)))
	if err != nil || sub.Auth != "known@example.com" {
		t.Fatalf("%+v %v", sub, err)
	}
	// Mail received on 25 with its SPF outcome (M1.8).
	withSPF, err := ReadEnvelope([]byte(strings.Replace(validEnvelope, `"verdict":"accept"`, `"verdict":"accept",`+spfJSON, 1)))
	if err != nil || withSPF.SPF == nil || withSPF.SPF.Result != "softfail" || withSPF.SPF.Mechanism != "~all" {
		t.Fatalf("%+v %v", withSPF.SPF, err)
	}
}

const spfJSON = `"spf":{"result":"softfail","identity":"helo","domain":"client.example.org","mechanism":"~all","lookups":2,"void_lookups":0}`

const dkimJSON = `"dkim":{"signatures":[{"result":"fail","reason":"body hash did not verify","domain":"sender.example",` +
	`"selector":"s1","algorithm":"rsa-sha256","body_length":-1}]}`

func TestReadEnvelopeWithDKIMResults(t *testing.T) {
	withDKIM := func(dkim string) string {
		return strings.Replace(validEnvelope, `"verdict":"accept"`, `"verdict":"accept",`+dkim, 1)
	}
	e, err := ReadEnvelope([]byte(withDKIM(dkimJSON)))
	if err != nil || e.DKIM == nil || len(e.DKIM.Signatures) != 1 || e.DKIM.Signatures[0].Result != "fail" || e.DKIM.Signatures[0].BodyLength != -1 {
		t.Fatalf("%+v %v", e.DKIM, err)
	}
	none, err := ReadEnvelope([]byte(withDKIM(`"dkim":{"signatures":[]}`)))
	if err != nil || none.DKIM == nil || len(none.DKIM.Signatures) != 0 {
		t.Fatalf("no signature: %+v %v", none.DKIM, err)
	}
	six := strings.TrimSuffix(strings.Repeat(`{"result":"pass","domain":"a.example","selector":"s","algorithm":"rsa-sha256","body_length":-1},`, 6), ",")
	for name, bad := range map[string]string{
		"an unknown result":     strings.Replace(dkimJSON, `"fail"`, `"none"`, 1),
		"a reason with CRLF":    strings.Replace(dkimJSON, `did not verify`, `did\r\nX: y`, 1),
		"a long reason":         strings.Replace(dkimJSON, `did not verify`, strings.Repeat("a", 201), 1),
		"a domain with a space": strings.Replace(dkimJSON, `"sender.example"`, `"sender example"`, 1),
		"a long selector":       strings.Replace(dkimJSON, `"s1"`, `"`+strings.Repeat("s", 256)+`"`, 1),
		"a long algorithm":      strings.Replace(dkimJSON, `"rsa-sha256"`, `"`+strings.Repeat("a", 33)+`"`, 1),
		"a body length of -2":   strings.Replace(dkimJSON, `-1`, `-2`, 1),
		"six signatures":        `"dkim":{"signatures":[` + six + `]}`,
		"an unknown field":      strings.Replace(dkimJSON, `"selector"`, `"x":1,"selector"`, 1),
	} {
		if _, err := ReadEnvelope([]byte(withDKIM(bad))); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	sub := strings.Replace(withDKIM(dkimJSON), `"tls":true,`, `"tls":true,"auth":"known@example.com",`, 1)
	if _, err := ReadEnvelope([]byte(sub)); err == nil {
		t.Fatal("dkim on a submission: accepted")
	}
}

const dmarcJSON = `"dmarc":{"results":[{"result":"fail","from_domain":"bank.example","policy_domain":"bank.example",` +
	`"org_domain":"bank.example","policy":"quarantine","disposition":"quarantine","spf_aligned":false,"dkim_aligned":false,` +
	`"reason":"not aligned"}],"lookups":3}`

func TestReadEnvelopeWithDMARCResults(t *testing.T) {
	with := func(s string) string {
		return strings.Replace(validEnvelope, `"verdict":"accept"`, `"verdict":"accept",`+s, 1)
	}
	e, err := ReadEnvelope([]byte(with(dmarcJSON)))
	if err != nil || e.DMARC == nil || e.DMARC.Results[0].Disposition != "quarantine" || e.DMARC.Lookups != 3 {
		t.Fatalf("%+v %v", e.DMARC, err)
	}
	noFrom := `"dmarc":{"results":[{"result":"permerror","from_domain":"","policy_domain":"","org_domain":"","policy":"none","disposition":"none","spf_aligned":false,"dkim_aligned":false,"reason":"no From field"}],"lookups":0}`
	if _, err := ReadEnvelope([]byte(with(noFrom))); err != nil {
		t.Fatalf("no From: %v", err)
	}
	five := `"dmarc":{"results":[` + strings.TrimSuffix(strings.Repeat(`{"result":"none","from_domain":"a.example","policy_domain":"","org_domain":"","policy":"none","disposition":"none","spf_aligned":false,"dkim_aligned":false},`, 5), ",") + `],"lookups":0}`
	for name, bad := range map[string]string{
		"an unknown result":        strings.Replace(dmarcJSON, `"fail"`, `"maybe"`, 1),
		"an unknown policy":        strings.Replace(dmarcJSON, `"policy":"quarantine"`, `"policy":"drop"`, 1),
		"an unknown disposition":   strings.Replace(dmarcJSON, `"disposition":"quarantine"`, `"disposition":""`, 1),
		"no from domain on a fail": strings.Replace(dmarcJSON, `"from_domain":"bank.example"`, `"from_domain":""`, 1),
		"a domain with a space":    strings.Replace(dmarcJSON, `"org_domain":"bank.example"`, `"org_domain":"bank example"`, 1),
		"a reason with CRLF":       strings.Replace(dmarcJSON, `not aligned`, `not\r\nX: y`, 1),
		"too many lookups":         strings.Replace(dmarcJSON, `"lookups":3`, `"lookups":41`, 1),
		"no results":               `"dmarc":{"results":[],"lookups":0}`,
		"five results":             five,
		"an unknown field":         strings.Replace(dmarcJSON, `"lookups":3`, `"lookups":3,"x":1`, 1),
	} {
		if _, err := ReadEnvelope([]byte(with(bad))); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	sub := strings.Replace(with(dmarcJSON), `"tls":true,`, `"tls":true,"auth":"known@example.com",`, 1)
	if _, err := ReadEnvelope([]byte(sub)); err == nil {
		t.Fatal("dmarc on a submission: accepted")
	}
}

const spamJSON = `"spam":{"score_tenths":60,"rules":[{"rule":"date_missing","score_tenths":10},{"rule":"executable_attachment","score_tenths":50}]}`

// M1.11: the verdict and its score.
// Each recipient's own verdict, when their tenants' policies differ (M1.11 part 2).
func TestReadEnvelopeWithVerdictsPerRecipient(t *testing.T) {
	with := func(verdicts string) string {
		return strings.Replace(validEnvelope, `"verdict":"accept"`, `"verdict":"quarantine","verdicts":`+verdicts+`,`+spamJSON, 1)
	}
	e, err := ReadEnvelope([]byte(with(`["tag","quarantine"]`)))
	if err != nil {
		t.Fatal(err)
	}
	if e.VerdictOf(0) != VerdictTag || e.VerdictOf(1) != VerdictQuarantine || e.VerdictOf(5) != VerdictQuarantine ||
		e.VerdictFor("known@example.com") != VerdictTag || e.VerdictFor("Postmaster") != VerdictQuarantine || e.VerdictFor("x@example.com") != VerdictQuarantine {
		t.Fatalf("%+v", e.Verdicts)
	}
	plain, err := ReadEnvelope([]byte(validEnvelope))
	if err != nil || plain.VerdictOf(1) != VerdictAccept || plain.Verdicts != nil {
		t.Fatalf("%+v %v", plain, err)
	}
	for name, bad := range map[string]string{
		"too few":         with(`["tag"]`),
		"too many":        with(`["tag","tag","tag"]`),
		"a reject":        with(`["tag","reject"]`),
		"an unknown one":  with(`["tag","junk"]`),
		"without a score": strings.Replace(validEnvelope, `"verdict":"accept"`, `"verdict":"accept","verdicts":["accept","accept"]`, 1),
	} {
		if _, err := ReadEnvelope([]byte(bad)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

// Each recipient's learning filter rule (M6.2).
func TestReadEnvelopeWithLearnedRules(t *testing.T) {
	with := func(learned string) string {
		return strings.Replace(validEnvelope, `"verdict":"accept"`, `"verdict":"tag","learned":`+learned+`,`+spamJSON, 1)
	}
	e, err := ReadEnvelope([]byte(with(`["bayes_00",""]`)))
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := e.LearnedOf(0); !ok || h.Rule != "bayes_00" || h.Score != -10 {
		t.Fatalf("%+v", h)
	}
	if _, ok := e.LearnedOf(1); ok {
		t.Fatal("a recipient without a rule has one")
	}
	if h, ok := e.LearnedFor("known@example.com"); !ok || h.Rule != "bayes_00" {
		t.Fatal("LearnedFor")
	}
	if _, ok := e.LearnedFor("x@example.com"); ok {
		t.Fatal("LearnedFor someone else")
	}
	if plain, _ := ReadEnvelope([]byte(validEnvelope)); plain.Learned != nil {
		t.Fatal("learned out of nothing")
	}
	for name, bad := range map[string]string{
		"too few":         with(`["bayes_00"]`),
		"an unknown rule": with(`["bayes_50",""]`),
		"another rule":    with(`["gtube",""]`),
		"without a score": strings.Replace(validEnvelope, `"verdict":"accept"`, `"verdict":"accept","learned":["bayes_00",""]`, 1),
	} {
		if _, err := ReadEnvelope([]byte(bad)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func TestReadEnvelopeWithASpamVerdict(t *testing.T) {
	judged := func(verdict, block string) string {
		return strings.Replace(validEnvelope, `"verdict":"accept"`, `"verdict":"`+verdict+`",`+block, 1)
	}
	for _, v := range []string{"accept", "tag", "quarantine"} {
		e, err := ReadEnvelope([]byte(judged(v, spamJSON)))
		if err != nil || e.Verdict != v || e.Spam == nil || e.Spam.Score != 60 || len(e.Spam.Rules) != 2 {
			t.Fatalf("%s: %+v %v", v, e.Spam, err)
		}
	}
	if _, err := ReadEnvelope([]byte(judged("accept", `"spam":{"score_tenths":0,"rules":[]}`))); err != nil {
		t.Fatalf("a clean score: %v", err)
	}
	many := `"spam":{"score_tenths":1000,"rules":[` + strings.TrimSuffix(strings.Repeat(`{"rule":"r","score_tenths":1},`, 33), ",") + `]}`
	for name, bad := range map[string]string{
		"tag without a score":        judged("tag", ""),
		"quarantine without a score": judged("quarantine", ""),
		"a reject":                   judged("reject", spamJSON),
		"a negative score":           judged("tag", strings.Replace(spamJSON, `"score_tenths":60`, `"score_tenths":-1`, 1)),
		"a score over the ceiling":   judged("tag", strings.Replace(spamJSON, `"score_tenths":60`, `"score_tenths":1000001`, 1)),
		"rules above the total":      judged("tag", strings.Replace(spamJSON, `"score_tenths":60`, `"score_tenths":59`, 1)),
		"a rule over GTUBE":          judged("tag", strings.Replace(spamJSON, `"score_tenths":50`, `"score_tenths":10001`, 1)),
		"a negative rule":            judged("tag", strings.Replace(spamJSON, `"score_tenths":10}`, `"score_tenths":-10}`, 1)),
		"an upper-case rule":         judged("tag", strings.Replace(spamJSON, `date_missing`, `Date_missing`, 1)),
		"a rule with CRLF":           judged("tag", strings.Replace(spamJSON, `date_missing`, `date\r\nX: y`, 1)),
		"an empty rule":              judged("tag", strings.Replace(spamJSON, `"date_missing"`, `""`, 1)),
		"a long rule":                judged("tag", strings.Replace(spamJSON, `date_missing`, strings.Repeat("a", 41), 1)),
		"33 rules":                   judged("tag", many),
		"an unknown field":           judged("tag", strings.Replace(spamJSON, `"rules"`, `"x":1,"rules"`, 1)),
	} {
		if _, err := ReadEnvelope([]byte(bad)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	sub := strings.Replace(judged("tag", spamJSON), `"tls":true,`, `"tls":true,"auth":"known@example.com",`, 1)
	if _, err := ReadEnvelope([]byte(sub)); err == nil {
		t.Fatal("a verdict on a submission: accepted")
	}
}

func TestReadEnvelopeRefusesABadSPFOutcome(t *testing.T) {
	for name, bad := range map[string][2]string{
		"an unknown result":     {`"softfail"`, `"maybe"`},
		"an unknown identity":   {`"helo"`, `"pra"`},
		"a domain with a space": {`"client.example.org"`, `"client example"`},
		"a mechanism with CRLF": {`"~all"`, `"~all\r\nX: y"`},
		"a long mechanism":      {`"~all"`, `"` + strings.Repeat("a", 101) + `"`},
		"too many lookups":      {`"lookups":2`, `"lookups":12`},
		"negative voids":        {`"void_lookups":0`, `"void_lookups":-1`},
		"an unknown field":      {`"lookups":2`, `"lookups":2,"x":1`},
	} {
		data := strings.Replace(validEnvelope, `"verdict":"accept"`, `"verdict":"accept",`+strings.Replace(spfJSON, bad[0], bad[1], 1), 1)
		if _, err := ReadEnvelope([]byte(data)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	// SPF is not checked on submission, so a submission's envelope cannot carry it
	sub := strings.Replace(validEnvelope, `"tls":true,`, `"tls":true,"auth":"known@example.com",`, 1)
	if _, err := ReadEnvelope([]byte(strings.Replace(sub, `"verdict":"accept"`, `"verdict":"accept",`+spfJSON, 1))); err == nil {
		t.Fatal("spf on a submission: accepted")
	}
}

func TestReadEnvelopeRefusesEverythingElse(t *testing.T) {
	swap := func(old, new string) string {
		if !strings.Contains(validEnvelope, old) {
			t.Fatalf("the sample lacks %q", old)
		}
		return strings.Replace(validEnvelope, old, new, 1)
	}
	for name, data := range map[string]string{
		"empty":                   "",
		"not json":                "envelope",
		"an array":                "[]",
		"two objects":             validEnvelope + validEnvelope,
		"trailing data":           validEnvelope + " x",
		"an unknown field":        swap(`"version":1,`, `"version":1,"extra":1,`),
		"version 3":               swap(`"version":1`, `"version":3`),
		"version 0":               swap(`"version":1`, `"version":0`),
		"a path in the id":        swap(`"id":"ABCDEFGHIJKLMNOPQRSTUVWXYZ"`, `"id":"../../../../etc/passwd"`),
		"a lower-case id":         swap(`"id":"ABCDEFGHIJKLMNOPQRSTUVWXYZ"`, `"id":"abcdefghijklmnopqrstuvwxyz"`),
		"a trace id of another":   swap(`"trace_id":"tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1"`, `"trace_id":"tr_ZBCDEFGHIJKLMNOPQRSTUVWXYZ.1"`),
		"no message number":       swap(`"trace_id":"tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1"`, `"trace_id":"tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ"`),
		"no time":                 swap(`"received_at":"2026-12-05T12:00:00.123456789Z",`, ``),
		"a bad time":              swap(`2026-12-05T12:00:00.123456789Z`, `yesterday`),
		"a bad ip":                swap(`2001:db8::1`, `example.org`),
		"a helo with a space":     swap(`client.example.org`, `client example`),
		"a recipient with CR LF":  swap(`"known@example.com"`, `"known@example.com\r\nRCPT TO:<x@example.net>"`),
		"a recipient in brackets": swap(`"known@example.com"`, `"<known@example.com>"`),
		"no recipients":           swap(`["known@example.com","Postmaster"]`, `[]`),
		"null recipients":         swap(`["known@example.com","Postmaster"]`, `null`),
		"a sender with a space":   swap(`"mail_from":""`, `"mail_from":"a b@example.org"`),
		"a body type":             swap(`"body":"7BIT"`, `"body":"BINARYMIME"`),
		"a negative size":         swap(`"size":42`, `"size":-1`),
		"a size over the ceiling": swap(`"size":42`, `"size":52428801`),
		"a short hash":            swap(`0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`, `0123`),
		"an upper-case hash":      swap(`0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`, strings.Repeat("AB", 32)),
		"another verdict":         swap(`"verdict":"accept"`, `"verdict":"reject"`),
		"no verdict":              swap(`,"verdict":"accept"`, ``),
		"a string for a number":   swap(`"size":42`, `"size":"42"`),
		"a bad account":           swap(`"tls":true,`, `"tls":true,"auth":"not an address",`),
		"an account without TLS":  swap(`"tls":true,`, `"tls":false,"auth":"known@example.com",`),
		"too large":               validEnvelope[:len(validEnvelope)-1] + `,"x":"` + strings.Repeat("a", MaxEnvelopeBytes) + `"}`,
	} {
		if _, err := ReadEnvelope([]byte(data)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	many := make([]string, maxRecipients+1)
	for i := range many {
		many[i] = "known@example.com"
	}
	list, _ := json.Marshal(many)
	if _, err := ReadEnvelope([]byte(swap(`["known@example.com","Postmaster"]`, string(list)))); err == nil {
		t.Fatal("1001 recipients: accepted")
	}
}

// FuzzReadEnvelope: whatever the bytes, the reader never panics; what it accepts passes its own checks and
// reads back the same after being written again. Seeds are in testdata/fuzz/FuzzReadEnvelope/.
func FuzzReadEnvelope(f *testing.F) {
	f.Fuzz(func(t *testing.T, data []byte) {
		e, err := ReadEnvelope(data)
		if err != nil {
			return
		}
		if err := e.check(); err != nil {
			t.Fatalf("accepted, yet %v", err)
		}
		if !ValidID(e.ID) || len(e.Recipients) == 0 || len(e.Recipients) > maxRecipients {
			t.Fatalf("%+v", e)
		}
		for _, r := range append([]string{e.MailFrom}, e.Recipients...) {
			if strings.ContainsAny(r, "\r\n\x00<> ") {
				t.Fatalf("address %q", r)
			}
		}
		again, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		e2, err := ReadEnvelope(again)
		if err != nil {
			t.Fatalf("written again, it does not read: %v\n%s", err, again)
		}
		again2, _ := json.Marshal(e2)
		if !bytes.Equal(again, again2) {
			t.Fatalf("not stable:\n%s\n%s", again, again2)
		}
	})
}
