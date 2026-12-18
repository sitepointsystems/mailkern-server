package directory

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/passhash"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	tenant = "11111111-1111-4111-8111-111111111111"
	boxOne = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	boxTwo = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

var hashOne, hashTwo string

func init() {
	fast := passhash.PBKDF2{Iterations: 100_000}
	hashOne, _ = fast.Hash("mailkern-pw-one")
	hashTwo, _ = fast.Hash("mailkern-pw-two")
}

func file(postmaster string, entries ...string) string {
	return `{"version":1,"postmaster":"` + postmaster + `","mailboxes":[` + strings.Join(entries, ",") + `]}`
}

func entry(address, mailbox, hash string) string {
	return `{"address":"` + address + `","tenant":"` + tenant + `","mailbox":"` + mailbox + `","password_hash":"` + hash + `"}`
}

func sample(t *testing.T, postmaster string) *Directory {
	t.Helper()
	d, err := Parse([]byte(file(postmaster, entry("one@example.com", boxOne, hashOne), entry("two.x+y@mail.example.net", boxTwo, hashTwo))))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLookup(t *testing.T) {
	d := sample(t, "one@example.com")
	ctx := context.Background()
	for _, c := range []struct {
		p    smtpd.Path
		want smtpd.RecipientVerdict
	}{
		{smtpd.Path{Local: "one", Domain: "example.com"}, smtpd.RecipientAccept},
		{smtpd.Path{Local: "ONE", Domain: "example.com"}, smtpd.RecipientAccept},
		{smtpd.Path{Local: "two.x+y", Domain: "mail.example.net"}, smtpd.RecipientAccept},
		{smtpd.Path{Local: "nobody", Domain: "example.com"}, smtpd.RecipientUnknown},
		{smtpd.Path{Local: "one", Domain: "example.org"}, smtpd.RecipientNotLocal},
		{smtpd.Path{Local: "one", Domain: "[192.0.2.1]", Literal: true}, smtpd.RecipientNotLocal},
		{smtpd.Path{Local: "Postmaster", Postmaster: true}, smtpd.RecipientAccept},
		{smtpd.Path{Local: "postmaster", Domain: "mail.example.net"}, smtpd.RecipientAccept},
	} {
		if got := d.Lookup(ctx, c.p); got != c.want {
			t.Fatalf("%v: %v, want %v", c.p, got, c.want)
		}
	}
	// without a postmaster the bare <Postmaster> waits (451) and postmaster@ is unknown
	d = sample(t, "")
	if d.Lookup(ctx, smtpd.Path{Local: "Postmaster", Postmaster: true}) != smtpd.RecipientTempFail ||
		d.Lookup(ctx, smtpd.Path{Local: "postmaster", Domain: "example.com"}) != smtpd.RecipientUnknown {
		t.Fatal("postmaster without a postmaster mailbox")
	}
}

func TestResolve(t *testing.T) {
	d := sample(t, "one@example.com")
	one := store.Mailbox{Tenant: tenant, ID: boxOne}
	for _, c := range []struct {
		rcpt string
		want store.Mailbox
		ok   bool
	}{
		{"one@example.com", one, true},
		{"One@example.com", one, true},
		{"Postmaster", one, true},
		{"postmaster@mail.example.net", one, true},
		{"two.x+y@mail.example.net", store.Mailbox{Tenant: tenant, ID: boxTwo}, true},
		{"nobody@example.com", store.Mailbox{}, false},
		{"one", store.Mailbox{}, false},
		{"", store.Mailbox{}, false},
	} {
		got, ok := d.Resolve(c.rcpt)
		if got != c.want || ok != c.ok {
			t.Fatalf("%q: %v %v", c.rcpt, got, ok)
		}
	}
}

func TestAuthenticate(t *testing.T) {
	d := sample(t, "")
	if mb, ok := d.Authenticate("ONE@example.com", "mailkern-pw-one"); !ok || mb.ID != boxOne {
		t.Fatal("the right password was refused")
	}
	for _, c := range [][2]string{{"one@example.com", "mailkern-pw-two"}, {"one@example.com", ""}, {"nobody@example.com", "mailkern-pw-one"}, {"", ""}} {
		if _, ok := d.Authenticate(c[0], c[1]); ok {
			t.Fatalf("%q accepted", c)
		}
	}
}

func TestRefusedFiles(t *testing.T) {
	good := entry("one@example.com", boxOne, hashOne)
	for name, data := range map[string]string{
		"not json":           "{",
		"unknown field":      `{"version":1,"mailboxes":[],"extra":1}`,
		"version":            `{"version":2,"mailboxes":[]}`,
		"trailing data":      file("", good) + "{}",
		"plaintext password": file("", entry("one@example.com", boxOne, "mailkern-pw-one")),
		"empty password":     file("", entry("one@example.com", boxOne, "")),
		"upper-case address": file("", entry("One@example.com", boxOne, hashOne)),
		"no domain dot":      file("", entry("one@localhost", boxOne, hashOne)),
		"bad label":          file("", entry("one@-example.com", boxOne, hashOne)),
		"quoted local part":  file("", entry(`\"a b\"@example.com`, boxOne, hashOne)),
		"dot at start":       file("", entry(".one@example.com", boxOne, hashOne)),
		"two dots":           file("", entry("o..ne@example.com", boxOne, hashOne)),
		"long local part":    file("", entry(strings.Repeat("a", 65)+"@example.com", boxOne, hashOne)),
		"bad mailbox id":     file("", entry("one@example.com", "../../etc", hashOne)),
		"upper-case id":      file("", entry("one@example.com", strings.ToUpper(boxOne), hashOne)),
		"address twice":      file("", good, entry("one@example.com", boxTwo, hashTwo)),
		"mailbox twice":      file("", good, entry("two@example.com", boxOne, hashTwo)),
		"unknown postmaster": file("two@example.com", good),
		"too large":          file("", good) + strings.Repeat(" ", MaxFileBytes),
		"too many":           file("", strings.TrimSuffix(strings.Repeat(good+",", MaxMailboxes+1), ",")),
	} {
		_, err := Parse([]byte(data))
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if strings.Contains(err.Error(), "mailkern-pw") || strings.Contains(err.Error(), "$pbkdf2") {
			t.Fatalf("%s: the error shows a secret: %v", name, err)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "mailkern-mailboxes.json")
	if err := os.WriteFile(p, []byte(file("", entry("one@example.com", boxOne, hashOne))), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Load(p)
	if err != nil || d.Len() != 1 || strings.Join(d.Domains(), ",") != "example.com" {
		t.Fatalf("%v", err)
	}
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("a file others can write was loaded: %v", err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("a directory was loaded")
	}
	if _, err := Load(filepath.Join(dir, "mailkern-missing.json")); err == nil {
		t.Fatal("a missing file was loaded")
	}
}

func TestQuotas(t *testing.T) {
	one := store.Mailbox{Tenant: tenant, ID: boxOne}
	two := store.Mailbox{Tenant: tenant, ID: boxTwo}
	own := strings.TrimSuffix(entry("one@example.com", boxOne, hashOne), "}") + `,"quota":{"bytes":5000}}`
	plain := entry("two@example.com", boxTwo, hashTwo)
	// no quota anywhere: no limit
	d, err := Parse([]byte(file("", plain)))
	if err != nil || !reflect.DeepEqual(d.Quota(two), store.Quota{}) {
		t.Fatalf("%v %v", err, d.Quota(two))
	}
	// the mailbox's own quota, else the default
	withDefault := strings.Replace(file("", own, plain), `"mailboxes"`, `"default_quota":{"bytes":100,"messages":7},"mailboxes"`, 1)
	d, err = Parse([]byte(withDefault))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Quota(one), store.Quota{Bytes: 5000}) || !reflect.DeepEqual(d.Quota(two), store.Quota{Bytes: 100, Messages: 7}) {
		t.Fatalf("%v %v", d.Quota(one), d.Quota(two))
	}
	if !reflect.DeepEqual(d.Quota(store.Mailbox{Tenant: tenant, ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}), store.Quota{}) {
		t.Fatal("a mailbox the file does not have got a quota")
	}
	for name, q := range map[string]string{
		"negative bytes":    `{"bytes":-1}`,
		"negative messages": `{"messages":-1}`,
		"above 1 TiB":       `{"bytes":1099511627777}`,
		"too many messages": `{"messages":10000001}`,
		"unknown field":     `{"bytes":1,"tenant_bytes":2}`,
		"not a number":      `{"bytes":"1"}`,
	} {
		bad := strings.TrimSuffix(plain, "}") + `,"quota":` + q + `}`
		if _, err := Parse([]byte(file("", bad))); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if _, err := Parse([]byte(strings.Replace(file("", plain), `"mailboxes"`, `"default_quota":`+q+`,"mailboxes"`, 1))); err == nil {
			t.Fatalf("default %s: accepted", name)
		}
	}
}

// FuzzParse feeds mailbox files: never a panic, and what loads is consistent.
func FuzzParse(f *testing.F) {
	f.Add([]byte(file("one@example.com", entry("one@example.com", boxOne, hashOne))))
	f.Add([]byte(strings.Replace(file("", strings.TrimSuffix(entry("one@example.com", boxOne, hashOne), "}")+`,"quota":{"bytes":5,"messages":2}}`),
		`"mailboxes"`, `"default_quota":{"messages":9},"mailboxes"`, 1)))
	f.Add([]byte(`{"version":1,"mailboxes":[{"address":"a@b.c","tenant":"","mailbox":"","password_hash":""}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := Parse(data)
		if err != nil {
			return
		}
		for a, acc := range d.accounts {
			if a != strings.ToLower(a) || !acc.mailbox.Valid() || passhash.Check(acc.hash) != nil {
				t.Fatalf("%q loaded as %+v", a, acc)
			}
			if mb, ok := d.Resolve(a); !ok || mb != acc.mailbox {
				t.Fatalf("%q does not resolve", a)
			}
			if q := d.Quota(acc.mailbox); q.Bytes < 0 || q.Bytes > maxQuotaBytes || q.Messages < 0 || q.Messages > maxQuotaMessages {
				t.Fatalf("%q has quota %+v", a, q)
			}
		}
		for dom := range d.domains {
			if !ValidDomain(dom) {
				t.Fatalf("domain %q", dom)
			}
		}
	})
}
