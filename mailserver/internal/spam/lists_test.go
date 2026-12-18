package spam

import (
	"strings"
	"testing"
)

func TestListVerdict(t *testing.T) {
	l := Lists{
		Mailbox: List{Allow: []string{"friend@spam.example"}, Block: []string{"pest@good.example"}},
		Tenant:  List{Allow: []string{"good.example"}, Block: []string{"spam.example", "pest@good.example"}},
	}
	for _, c := range []struct {
		senders []string
		want    ListVerdict
	}{
		{nil, Unlisted},
		{[]string{"someone@other.example"}, Unlisted},
		{[]string{"anyone@good.example"}, Allowed},
		{[]string{"anyone@mail.good.example"}, Allowed},         // a domain names its subdomains
		{[]string{"anyone@notgood.example"}, Unlisted},          // but not a name that ends the same
		{[]string{"PEST@Good.Example"}, Blocked},                // the mailbox's block, in any case
		{[]string{"friend@spam.example"}, Allowed},              // the mailbox's allow beats the tenant's block
		{[]string{"other@spam.example"}, Blocked},               // the tenant's block
		{[]string{"x@good.example", "y@spam.example"}, Blocked}, // within a level block wins
		{[]string{"", "@"}, Unlisted},
	} {
		if got := l.Verdict(c.senders); got != c.want {
			t.Errorf("%v: %q, want %q", c.senders, got, c.want)
		}
	}
}

func TestValidListEntry(t *testing.T) {
	for _, e := range []string{"example.com", "a@example.com", "a.b+c@mail.example.com", "x-y_z@d.example"} {
		if !ValidListEntry(e) {
			t.Errorf("%q refused", e)
		}
	}
	for _, e := range []string{"", "com", "A@example.com", "a@b@example.com", "@example.com", "a@", "a@com", ".example.com",
		"example.com.", "a..b.example", "a b@example.com", "a/b@example.com", `a"b@example.com`, "<a@example.com>", "a,b@example.com",
		"é@example.com", strings.Repeat("a", 250) + "@x.example"} {
		if ValidListEntry(e) {
			t.Errorf("%q accepted", e)
		}
	}
}

func TestCheckLists(t *testing.T) {
	if err := CheckLists(Lists{}); err != nil {
		t.Fatal(err)
	}
	if CheckLists(Lists{Tenant: List{Allow: []string{"a.example"}, Block: []string{"a.example"}}}) == nil {
		t.Fatal("an entry twice on a level")
	}
	if err := CheckLists(Lists{Mailbox: List{Allow: []string{"a.example"}}, Tenant: List{Block: []string{"a.example"}}}); err != nil {
		t.Fatalf("one entry on each level: %v", err)
	}
	many := make([]string, MaxListEntries+1)
	for i := range many {
		many[i] = "d" + strings.Repeat("x", i%50) + string(rune('a'+i%26)) + ".example" + string(rune('a'+i/26))
	}
	if CheckLists(Lists{Tenant: List{Allow: many[:MaxListEntries]}}) != nil {
		t.Fatal("the cap refused")
	}
	if CheckLists(Lists{Tenant: List{Allow: many}}) == nil {
		t.Fatal("past the cap")
	}
	if CheckLists(Lists{Tenant: List{Block: []string{"Bad Entry"}}}) == nil {
		t.Fatal("a bad entry")
	}
}

func TestDecideListed(t *testing.T) {
	d := DefaultThresholds
	gtube := Result{Score: GTUBEScore + 10, Hits: []Hit{{"gtube", GTUBEScore}, {"no_date", 10}}}
	spammy := Result{Score: 200, Hits: []Hit{{"no_date", 200}}}
	for _, c := range []struct {
		res  Result
		v    ListVerdict
		want Outcome
	}{
		{spammy, Unlisted, Reject},
		{spammy, Allowed, Accept},
		{gtube, Allowed, Reject},
		{Result{}, Blocked, Reject},
		{Result{Score: 60}, Unlisted, Tag},
	} {
		if got := d.DecideListed(c.res, c.v); got != c.want {
			t.Errorf("%+v %q: %s, want %s", c.res, c.v, got, c.want)
		}
	}
}

func FuzzListVerdict(f *testing.F) {
	f.Add("a@example.com", "example.com", "x@sub.example.com", "")
	f.Add("ex.ample", "b@ex.ample", "B@EX.AMPLE", "c@d.ex.ample")
	f.Fuzz(func(t *testing.T, allow, block, sender1, sender2 string) {
		l := Lists{Tenant: List{Allow: []string{allow}, Block: []string{block}}}
		if CheckLists(l) != nil {
			return
		}
		v := l.Verdict([]string{sender1, sender2})
		if v == Allowed && (listed([]string{block}, []string{strings.ToLower(sender1)}) || listed([]string{block}, []string{strings.ToLower(sender2)})) {
			t.Fatalf("allowed although blocked: %q %q %q %q", allow, block, sender1, sender2)
		}
		if v == Unlisted && (strings.ToLower(sender1) == allow || strings.ToLower(sender1) == block) {
			t.Fatalf("an exact entry did not match: %q %q %q", allow, block, sender1)
		}
		if v != Unlisted && v != Allowed && v != Blocked {
			t.Fatalf("%q", v)
		}
	})
}
