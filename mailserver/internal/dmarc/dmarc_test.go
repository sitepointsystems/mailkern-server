package dmarc

import (
	"context"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
)

func TestParseRecord(t *testing.T) {
	r, err := ParseRecord("v=DMARC1; p=reject; sp=quarantine; np=reject; adkim=s; aspf=r; psd=n; t=y; rua=mailto:dmarc@example.com; pct=50; x-future=1;")
	if err != nil {
		t.Fatal(err)
	}
	if r.P != PolicyReject || r.SP != PolicyQuarantine || r.NP != PolicyReject || r.ADKIM != 's' || r.ASPF != 'r' || r.PSD != 'n' || !r.Testing {
		t.Fatalf("%+v", r)
	}
	// defaults, and values outside their range count as absent
	r, err = ParseRecord("v = DMARC1 ;P=Bogus; sp=; adkim=x; psd=maybe")
	if err != nil || r.P != PolicyNone || r.SP != "" || r.ADKIM != 'r' || r.ASPF != 'r' || r.PSD != 'u' || r.Testing {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []string{
		"", "p=reject; v=DMARC1", "v=DMARC2; p=reject", "v=dmarc1; p=reject", "v=DMARC1; p=reject; p=none",
		"v=DMARC1; reject", "v=DMARC1; =x", "v=DMARC1; p=reject" + strings.Repeat("; x=1", 40),
		"v=DMARC1; p=" + strings.Repeat("a", MaxRecord),
	} {
		if _, err := ParseRecord(bad); err == nil {
			t.Fatalf("%q: accepted", bad)
		}
	}
	if IsDMARC("v=spf1 -all") || !IsDMARC("v=DMARC1") || !IsDMARC(" v=DMARC1 ;p=none") {
		t.Fatal("IsDMARC")
	}
}

func TestPath(t *testing.T) {
	if got := strings.Join(path("a.b.mail.example.com"), " "); got != "a.b.mail.example.com b.mail.example.com mail.example.com example.com com" {
		t.Fatal(got)
	}
	// 8 labels or more: then the last 7, and one fewer each time, 8 names at most
	got := path("a.b.c.d.e.f.g.h.i.example")
	if len(got) != MaxWalk || got[1] != "d.e.f.g.h.i.example" || got[7] != "example" {
		t.Fatalf("%q", got)
	}
	if below("a.b.example.com", "com") != "example.com" || below("example.com", "com") != "example.com" {
		t.Fatal("below")
	}
}

func check(t *testing.T, z *dnsq.Zone, author string, ids Identifiers) Outcome {
	t.Helper()
	out, _ := Checker{DNS: z}.Check(context.Background(), []string{author}, ids)
	if len(out) != 1 {
		t.Fatalf("%d outcomes", len(out))
	}
	return out[0]
}

func TestAlignmentAndPolicy(t *testing.T) {
	z := dnsq.NewZone().
		Set("TXT", "_dmarc.example.com", "v=DMARC1; p=reject; sp=quarantine; np=reject").
		Set("TXT", "_dmarc.strict.example", "v=DMARC1; p=reject; adkim=s; aspf=s").
		Set("TXT", "_dmarc.trying.example", "v=DMARC1; p=reject; t=y").
		Set("TXT", "_dmarc.loose.example", "v=DMARC1; p=quarantine").
		Set("A", "news.example.com", "192.0.2.1")
	for name, tc := range map[string]struct {
		author      string
		ids         Identifiers
		result      Result
		policy      Policy
		disposition Policy
		spf, dkim   bool
	}{
		"dkim, the same domain":          {"example.com", Identifiers{DKIMDomains: []string{"Example.COM."}}, Pass, PolicyReject, PolicyNone, false, true},
		"spf, relaxed by the org domain": {"example.com", Identifiers{SPFDomain: "bounces.example.com"}, Pass, PolicyReject, PolicyNone, true, false},
		"dkim of another domain":         {"example.com", Identifiers{SPFDomain: "example.net", DKIMDomains: []string{"example.net", "com"}}, Fail, PolicyReject, PolicyReject, false, false},
		"a look-alike suffix":            {"example.com", Identifiers{DKIMDomains: []string{"badexample.com"}}, Fail, PolicyReject, PolicyReject, false, false},
		"nothing authenticated":          {"example.com", Identifiers{}, Fail, PolicyReject, PolicyReject, false, false},
		"a subdomain gets sp":            {"news.example.com", Identifiers{}, Fail, PolicyQuarantine, PolicyQuarantine, false, false},
		"a subdomain aligned relaxed":    {"news.example.com", Identifiers{DKIMDomains: []string{"example.com"}}, Pass, PolicyQuarantine, PolicyNone, false, true},
		"a name that does not exist":     {"nowhere.example.com", Identifiers{}, Fail, PolicyReject, PolicyReject, false, false},
		"strict: a subdomain is not":     {"strict.example", Identifiers{SPFDomain: "mail.strict.example", DKIMDomains: []string{"mail.strict.example"}}, Fail, PolicyReject, PolicyReject, false, false},
		"strict: the same name is":       {"strict.example", Identifiers{DKIMDomains: []string{"strict.example"}}, Pass, PolicyReject, PolicyNone, false, true},
		"t=y: one step less":             {"trying.example", Identifiers{}, Fail, PolicyQuarantine, PolicyQuarantine, false, false},
		"quarantine":                     {"loose.example", Identifiers{}, Fail, PolicyQuarantine, PolicyQuarantine, false, false},
		"no policy":                      {"example.org", Identifiers{}, None, PolicyNone, PolicyNone, false, false},
		// #709: no policy, so no verdict, but the trace still says what is aligned (relaxed, the default)
		"no policy, both aligned":        {"example.org", Identifiers{SPFDomain: "example.org", DKIMDomains: []string{"example.org"}}, None, PolicyNone, PolicyNone, true, true},
		"no policy, a provider's domain": {"example.org", Identifiers{SPFDomain: "bounces.provider.example", DKIMDomains: []string{"provider.example"}}, None, PolicyNone, PolicyNone, false, false},
		"no policy, dkim only":           {"example.org", Identifiers{SPFDomain: "bounces.provider.example", DKIMDomains: []string{"provider.example", "example.org"}}, None, PolicyNone, PolicyNone, false, true},
	} {
		o := check(t, z, tc.author, tc.ids)
		if o.Result != tc.result || o.Policy != tc.policy || o.Disposition != tc.disposition || o.SPFAligned != tc.spf || o.DKIMAligned != tc.dkim {
			t.Fatalf("%s: %+v", name, o)
		}
		if o.Result != Pass && o.Reason == "" {
			t.Fatalf("%s: no reason", name)
		}
		// the record found, for the aggregate reports (M5.6)
		if (o.Published != nil) != (o.Result != None) || o.Published != nil && o.Published.P == "" {
			t.Fatalf("%s: published %+v", name, o.Published)
		}
	}
}

// RFC 9989 section 4.10.2: psd=y marks a public suffix, psd=n an Organizational Domain; without either, the
// record with the fewest labels.
func TestOrganizationalDomain(t *testing.T) {
	z := dnsq.NewZone().
		Set("TXT", "_dmarc.example", "v=DMARC1; p=none; psd=y").
		Set("TXT", "_dmarc.shop.example", "v=DMARC1; p=reject").
		Set("TXT", "_dmarc.tenant.host.example", "v=DMARC1; p=reject; psd=n").
		Set("TXT", "_dmarc.host.example", "v=DMARC1; p=none")
	w := &walker{ctx: context.Background(), dns: z, cache: map[string]answer{}}
	for domain, want := range map[string]string{
		"mail.shop.example":        "shop.example",        // psd=y at example
		"shop.example":             "shop.example",        // its own record, then psd=y at example: one below is itself
		"a.b.tenant.host.example":  "tenant.host.example", // psd=n
		"other.host.example":       "host.example",        // psd=y at example is above: one below it
		"unknown.elsewhere.test":   "unknown.elsewhere.test",
		"sub.unknown.example.test": "sub.unknown.example.test",
	} {
		if got, err := w.orgDomain(domain); err != nil || got != want {
			t.Fatalf("%s: %q %v", domain, got, err)
		}
	}
	// two shops under the same public suffix are not aligned
	o := check(t, z, "shop.example", Identifiers{DKIMDomains: []string{"attacker.example"}})
	if o.Result != Fail || o.OrgDomain != "shop.example" {
		t.Fatalf("%+v", o)
	}
}

func TestDNSFailuresAndLimits(t *testing.T) {
	z := dnsq.NewZone().Fail("TXT", "_dmarc.example.com")
	if o := check(t, z, "example.com", Identifiers{DKIMDomains: []string{"example.com"}}); o.Result != TempError {
		t.Fatalf("%+v", o)
	}
	// a failure on the way up is a temperror too: never a pass or none by accident
	z = dnsq.NewZone().Fail("TXT", "_dmarc.com")
	if o := check(t, z, "mail.example.com", Identifiers{}); o.Result != TempError {
		t.Fatalf("%+v", o)
	}
	// np needs the domain's existence: a failure there is a temperror unless something is aligned
	z = dnsq.NewZone().Set("TXT", "_dmarc.example.com", "v=DMARC1; p=none; np=reject").Fail("A", "gone.example.com")
	if o := check(t, z, "gone.example.com", Identifiers{}); o.Result != TempError {
		t.Fatalf("%+v", o)
	}
	// two DMARC records at a name: neither counts and the walk goes on
	z = dnsq.NewZone().Set("TXT", "_dmarc.example.com", "v=DMARC1; p=reject", "v=DMARC1; p=none").Set("TXT", "_dmarc.com", "v=DMARC1; p=quarantine; psd=y")
	if o := check(t, z, "example.com", Identifiers{}); o.PolicyDomain != "com" || o.Disposition != PolicyQuarantine {
		t.Fatalf("%+v", o)
	}
	// an invalid DMARC record next to a valid one: none counts
	z = dnsq.NewZone().Set("TXT", "_dmarc.example.com", "v=DMARC1; p=reject", "v=DMARC1; broken", "v=spf1 -all")
	if o := check(t, z, "example.com", Identifiers{}); o.Result != None {
		t.Fatalf("%+v", o)
	}
	// the budget: MaxAuthors authors, each with a long walk, never more than MaxLookups lookups
	z = dnsq.NewZone()
	authors := []string{}
	for _, a := range []string{"a", "b", "c", "d", "e", "f"} {
		authors = append(authors, a+".1.2.3.4.5.6.7."+a+"x.example")
	}
	out, lookups := Checker{DNS: z}.Check(context.Background(), authors, Identifiers{DKIMDomains: authors})
	if len(out) != MaxAuthors || lookups > MaxLookups || z.Lookups() > MaxLookups {
		t.Fatalf("%d outcomes, %d lookups, zone %d", len(out), lookups, z.Lookups())
	}
	// a From domain that is not a domain name
	if o := check(t, dnsq.NewZone(), "localhost", Identifiers{}); o.Result != PermError {
		t.Fatalf("%+v", o)
	}
}

func TestTheBudgetEndsInTempError(t *testing.T) {
	z := dnsq.NewZone()
	authors := []string{"a.b.c.d.e.f.g.one.example", "a.b.c.d.e.f.g.two.example", "a.b.c.d.e.f.g.three.example", "a.b.c.d.e.f.g.four.example", "a.b.c.d.e.f.g.five.example", "a.b.c.d.e.f.g.six.example"}
	out, lookups := Checker{DNS: z}.Check(context.Background(), authors[:MaxAuthors], Identifiers{})
	// 4 walks of 8 names, "example" shared: 4*7+1 = 29 lookups, all within the budget, all none
	if lookups != 29 {
		t.Fatalf("%d lookups", lookups)
	}
	for _, o := range out {
		if o.Result != None {
			t.Fatalf("%+v", o)
		}
	}
	w := &walker{ctx: context.Background(), dns: z, cache: map[string]answer{}, lookups: MaxLookups}
	if o := w.evaluate("fresh.example", Identifiers{}); o.Result != TempError {
		t.Fatalf("%+v", o)
	}
}

func FuzzParseRecord(f *testing.F) {
	for _, s := range []string{"v=DMARC1; p=reject", "v=DMARC1;p=none;sp=quarantine;np=reject;adkim=s;aspf=s;psd=y;t=y", "v=DMARC1; p", "v=DMARC1;;;"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := ParseRecord(s)
		if err != nil {
			return
		}
		if _, ok := policy(string(r.P)); !ok {
			t.Fatalf("p %q", r.P)
		}
		for _, p := range []Policy{r.SP, r.NP} {
			if _, ok := policy(string(p)); p != "" && !ok {
				t.Fatalf("policy %q", p)
			}
		}
		if !strings.ContainsRune("rs", rune(r.ADKIM)) || !strings.ContainsRune("rs", rune(r.ASPF)) || !strings.ContainsRune("ynu", rune(r.PSD)) {
			t.Fatalf("%+v", r)
		}
	})
}

// FuzzCheck: whatever the published record and the identifiers, the check ends within its budget and its
// outcome is consistent.
func FuzzCheck(f *testing.F) {
	f.Add("v=DMARC1; p=reject; adkim=s", "v=DMARC1; p=none; psd=y", "mail.example.com", "example.com")
	f.Add("v=DMARC1; p=quarantine; sp=reject; np=none; t=y", "", "a.b.c.d.e.f.g.h.example.com", "b.c.d.e.f.g.h.example.com")
	f.Fuzz(func(t *testing.T, rec, parent, author, id string) {
		z := dnsq.NewZone().Set("TXT", "_dmarc.example.com", rec).Set("TXT", "_dmarc.com", parent)
		out, lookups := Checker{DNS: z}.Check(context.Background(), []string{author}, Identifiers{SPFDomain: id, DKIMDomains: []string{id, author}})
		if lookups > MaxLookups || len(out) != 1 {
			t.Fatalf("%d lookups, %d outcomes", lookups, len(out))
		}
		o := out[0]
		switch o.Result {
		case Pass:
			if !o.SPFAligned && !o.DKIMAligned || o.Disposition != PolicyNone {
				t.Fatalf("%+v", o)
			}
		case Fail:
			if o.SPFAligned || o.DKIMAligned || o.Disposition != o.Policy || o.PolicyDomain == "" {
				t.Fatalf("%+v", o)
			}
		case None, TempError, PermError:
			if o.Disposition != PolicyNone {
				t.Fatalf("%+v", o)
			}
		default:
			t.Fatalf("%+v", o)
		}
	})
}
