package passhash

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

// fast keeps the tests quick; the daemon uses DefaultIterations.
var fast = PBKDF2{Iterations: minIterations}

func TestHashAndVerify(t *testing.T) {
	h, err := fast.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$pbkdf2-sha256$i=100000$") || Check(h) != nil {
		t.Fatalf("encoded %q", h)
	}
	for _, c := range []struct {
		pw   string
		want bool
	}{{"correct horse", true}, {"correct horse ", false}, {"Correct horse", false}, {"", false}, {strings.Repeat("x", MaxPassword+1), false}} {
		ok, err := Verify(c.pw, h)
		if err != nil || ok != c.want {
			t.Fatalf("%q: %v %v", c.pw, ok, err)
		}
	}
	// a new salt every time
	h2, _ := fast.Hash("correct horse")
	if h2 == h {
		t.Fatal("the same hash twice")
	}
}

// The standard library's PBKDF2 with the salt from the encoded form gives the stored key: the format holds
// what it says.
func TestFormatAgainstStandardLibrary(t *testing.T) {
	h, _ := fast.Hash("secret-mailkern-test")
	f := strings.Split(h, "$")
	salt, _ := base64.RawStdEncoding.DecodeString(f[3])
	key, _ := pbkdf2.Key(sha256.New, "secret-mailkern-test", salt, minIterations, 32)
	if base64.RawStdEncoding.EncodeToString(key) != f[4] {
		t.Fatal("the key does not match the standard library's")
	}
}

func TestDefault(t *testing.T) {
	if Default.(PBKDF2).Iterations != 600_000 {
		t.Fatal("default iterations")
	}
	if _, err := Default.Hash(""); err != ErrPassword {
		t.Fatalf("empty password: %v", err)
	}
	if _, err := (PBKDF2{Iterations: 1000}).Hash("x"); err == nil {
		t.Fatal("too few iterations accepted")
	}
}

func TestRefusedForms(t *testing.T) {
	good, _ := fast.Hash("pw")
	f := strings.Split(good, "$")
	salt, key := f[3], f[4]
	// a plaintext password, another scheme, then each field out of its form
	for _, bad := range []string{
		"",
		"pw",
		"$2y$10$abcdefghijklmnopqrstuuabcdefghijklmnopqrstuvwxyz012",
		"$pbkdf2-sha256$i=99999$" + salt + "$" + key,
		"$pbkdf2-sha256$i=5000001$" + salt + "$" + key,
		"$pbkdf2-sha256$i=0100000$" + salt + "$" + key,
		"$pbkdf2-sha256$i=$" + salt + "$" + key,
		"$pbkdf2-sha256$n=100000$" + salt + "$" + key,
		"$pbkdf2-sha256$i=100000$" + salt[:10] + "$" + key, // short salt
		"$pbkdf2-sha256$i=100000$" + salt + "$" + key[:20], // short key
		"$pbkdf2-sha256$i=100000$" + salt + "==$" + key,    // padding
		"$pbkdf2-sha256$i=100000$" + salt + "$" + key + "$",
		"$pbkdf2-sha1$i=100000$" + salt + "$" + key,
		"$pbkdf2-sha256$i=100000$" + strings.Repeat("A", 300) + "$" + key,
	} {
		if Check(bad) == nil {
			t.Fatalf("%q accepted", bad)
		}
		if ok, err := Verify("pw", bad); ok || err == nil {
			t.Fatalf("%q verified", bad)
		}
	}
}

// FuzzVerify feeds stored values: never a panic, never a match for a value that Check refuses, and a value
// Check accepts survives being encoded again.
func FuzzVerify(f *testing.F) {
	good, _ := fast.Hash("pw")
	f.Add("pw", good)
	f.Add("pw", "$pbkdf2-sha256$i=100000$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	f.Fuzz(func(t *testing.T, pw, encoded string) {
		p, err := parse(encoded)
		if err != nil {
			if ok, _ := Verify(pw, encoded); ok {
				t.Fatalf("%q matched a refused value", encoded)
			}
			return
		}
		if p.iterations > 200_000 {
			return // keep each input fast
		}
		enc := base64.RawStdEncoding
		again := "$pbkdf2-sha256$i=" + strings.TrimPrefix(strings.Split(encoded, "$")[2], "i=") + "$" + enc.EncodeToString(p.salt) + "$" + enc.EncodeToString(p.key)
		if again != encoded {
			t.Fatalf("%q is not canonical: %q", encoded, again)
		}
		if _, err := Verify(pw, encoded); err != nil {
			t.Fatal(err)
		}
	})
}
