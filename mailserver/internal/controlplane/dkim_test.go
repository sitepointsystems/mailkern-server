package controlplane

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dkim"
)

// The keys are fetched, parsed, cached for 15 minutes and served for up to an hour while the control plane is
// down; an unknown domain is not local.
func TestDKIMKeys(t *testing.T) {
	f, c := newFake(t)
	keys, err := c.DKIMKeys(ctx, "Mail.Example.com")
	if err != nil || len(keys) != 1 || keys[0].Selector != "mailkern-202612e" || keys[0].Domain != "mail.example.com" {
		t.Fatalf("%+v %v", keys, err)
	}
	if _, ok := keys[0].Private.(ed25519.PrivateKey); !ok {
		t.Fatalf("%T", keys[0].Private)
	}
	// the fixture's key is the RFC 8032 test key, whose public half is published in RFC 8463's example
	rec, _ := dkim.PublicKeyRecord(keys[0].Private)
	if rec != "v=DKIM1; k=ed25519; p=11qYAYKxCrfVS/7TyWQHOg7hcvPapiMlrwIaaPcHURo=" {
		t.Fatal(rec)
	}
	const path = "GET /internal/v1/dkim-keys/mail.example.com"
	f.advance(14 * time.Minute)
	c.DKIMKeys(ctx, "mail.example.com")
	if f.count(path) != 1 {
		t.Fatal("not cached for 15 minutes")
	}
	f.advance(2 * time.Minute)
	c.DKIMKeys(ctx, "mail.example.com")
	if f.count(path) != 2 {
		t.Fatal("cached past 15 minutes")
	}
	f.setDown(true)
	f.advance(30 * time.Minute)
	if keys, err := c.DKIMKeys(ctx, "mail.example.com"); err != nil || len(keys) != 1 {
		t.Fatalf("no stale keys while down: %v", err)
	}
	f.advance(31 * time.Minute)
	if _, err := c.DKIMKeys(ctx, "mail.example.com"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stale past an hour: %v", err)
	}
	f.setDown(false)
	if _, err := c.DKIMKeys(ctx, "other.example.org"); !errors.Is(err, ErrNotLocal) {
		t.Fatal(err)
	}
	if _, err := c.DKIMKeys(ctx, "a@b"); !errors.Is(err, ErrNotLocal) {
		t.Fatal(err)
	}
}

func pkcs8(t *testing.T, k any) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der)
}

// An answer is used whole or not at all, and a key's error never shows it.
func TestDecodeDKIMKeys(t *testing.T) {
	r, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	_, e, _ := ed25519.GenerateKey(rand.Reader)
	ok := `{"domain":"example.com","keys":[{"selector":"mailkern-202612r","algorithm":"rsa-sha256","private_key":"` + pkcs8(t, r) +
		`"},{"selector":"mailkern-202612e","algorithm":"ed25519-sha256","private_key":"` + pkcs8(t, e) + `"}]}`
	keys, err := DecodeDKIMKeys([]byte(ok), "example.com")
	if err != nil || len(keys) != 2 {
		t.Fatal(err)
	}
	if _, err := dkim.NewSigner(keys); err != nil {
		t.Fatal(err)
	}
	if keys, err := DecodeDKIMKeys([]byte(`{"domain":"example.com","keys":[]}`), "example.com"); err != nil || len(keys) != 0 {
		t.Fatal("no keys is an answer", err)
	}
	for name, body := range map[string]string{
		"another domain":    strings.Replace(ok, `"domain":"example.com"`, `"domain":"example.org"`, 1),
		"no keys field":     `{"domain":"example.com"}`,
		"an unknown field":  `{"domain":"example.com","keys":[],"x":1}`,
		"wrong algorithm":   strings.Replace(ok, `"algorithm":"rsa-sha256"`, `"algorithm":"ed25519-sha256"`, 1),
		"a small RSA key":   strings.Replace(ok, pkcs8(t, r), pkcs8(t, small), 1),
		"not base64":        strings.Replace(ok, pkcs8(t, e), "!!!", 1),
		"not a key":         strings.Replace(ok, pkcs8(t, e), base64.StdEncoding.EncodeToString([]byte("mailkern-not-a-key")), 1),
		"an upper selector": strings.Replace(ok, "mailkern-202612e", "Mailkern-202612e", 1),
		"five keys":         `{"domain":"example.com","keys":[` + strings.Repeat(`{"selector":"s","algorithm":"x","private_key":""},`, 4) + `{"selector":"s","algorithm":"x","private_key":""}]}`,
	} {
		_, err := DecodeDKIMKeys([]byte(body), "example.com")
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(err.Error(), pkcs8(t, e)[20:40]) || strings.Contains(err.Error(), pkcs8(t, r)[40:60]) {
			t.Fatalf("%s: the error shows the key", name)
		}
	}
}

// FuzzDecodeDKIMKeys feeds DKIM key answers: never a panic, and what decodes signs.
func FuzzDecodeDKIMKeys(f *testing.F) {
	f.Add(fixture(f, "dkim-keys.json"))
	f.Add([]byte(`{"domain":"mail.example.com","keys":[]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		keys, err := DecodeDKIMKeys(data, "mail.example.com")
		if err != nil {
			if !errors.Is(err, ErrUnavailable) {
				t.Fatal(err)
			}
			return
		}
		if len(keys) > maxDKIMKeys {
			t.Fatalf("%d keys", len(keys))
		}
		if len(keys) > 0 {
			if _, err := dkim.NewSigner(keys); err != nil {
				t.Fatal(err)
			}
		}
	})
}
