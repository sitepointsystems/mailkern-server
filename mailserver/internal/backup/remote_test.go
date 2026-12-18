// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	davUser = "u10001-sub1"
	davPass = "example-dav-password"
)

func davTarget(t *testing.T, base string) (*WebDAV, *fakeDAV) {
	t.Helper()
	fake := newFakeDAV(davUser, davPass)
	srv, client := tlsServer(t, fake)
	w, err := NewWebDAV(srv.URL+base, davUser, davPass, client)
	if err != nil {
		t.Fatal(err)
	}
	return w, fake
}

func s3Target(t *testing.T, prefix string) (*S3, *fakeS3) {
	t.Helper()
	fake := newFakeS3(t)
	srv, client := tlsServer(t, fake)
	s, err := NewS3(S3Config{Endpoint: srv.URL, Region: fake.region, Bucket: fake.bucket, Prefix: prefix,
		AccessKey: fake.access, SecretKey: fake.secret, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	return s, fake
}

// The signer gives the signatures of AWS's own worked examples (Amazon S3 API reference, "Signature Calculations
// for the Authorization Header", the GET object, PUT object and list objects examples).
func TestSigV4KnownVectors(t *testing.T) {
	const access, secret = "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	at := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		method, url string
		hdr         map[string]string
		payload     string
		signed, sig string
	}{
		{
			"GET", "https://examplebucket.s3.amazonaws.com/test.txt", map[string]string{"Range": "bytes=0-9"}, emptySHA,
			"host;range;x-amz-content-sha256;x-amz-date", "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
		},
		{
			"PUT", "https://examplebucket.s3.amazonaws.com/test%24file.text",
			map[string]string{"Date": "Fri, 24 May 2013 00:00:00 GMT", "X-Amz-Storage-Class": "REDUCED_REDUNDANCY"},
			"44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
			"date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class", "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
		},
		{
			"GET", "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J", nil, emptySHA,
			"host;x-amz-content-sha256;x-amz-date", "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7",
		},
	}
	for _, c := range cases {
		req, err := http.NewRequest(c.method, c.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range c.hdr {
			req.Header.Set(k, v)
		}
		signV4(req, c.payload, access, secret, "us-east-1", at)
		want := "AWS4-HMAC-SHA256 Credential=" + access + "/20130524/us-east-1/s3/aws4_request, SignedHeaders=" + c.signed + ", Signature=" + c.sig
		if got := req.Header.Get("Authorization"); got != want {
			t.Errorf("%s %s:\n got %s\nwant %s", c.method, c.url, got, want)
		}
	}
	if got := awsEscape("a b+c/d~é", false); got != "a%20b%2Bc/d~%C3%A9" {
		t.Fatal(got)
	}
}

// remoteCase is one remote target against its fake, for the tests every target type passes.
type remoteCase struct {
	name  string
	open  func(t *testing.T) Target
	names func() []string // what the fake holds, for "nothing left"
}

func remoteCases() []remoteCase {
	var dav *fakeDAV
	var s3 *fakeS3
	return []remoteCase{
		{"webdav", func(t *testing.T) Target {
			w, f := davTarget(t, "/mailkern/backups")
			dav = f
			return w
		}, func() []string { return dav.fileNames() }},
		{"webdav-full-hrefs", func(t *testing.T) Target {
			w, f := davTarget(t, "")
			f.fullURLs = true
			dav = f
			return w
		}, func() []string { return dav.fileNames() }},
		{"s3", func(t *testing.T) Target {
			s, f := s3Target(t, "mailkern")
			s3 = f
			return s
		}, func() []string { return s3.keys() }},
		{"s3-no-prefix", func(t *testing.T) Target {
			s, f := s3Target(t, "")
			s3 = f
			return s
		}, func() []string { return s3.keys() }},
	}
}

// Every remote target writes, lists, reads and deletes as the Target interface says, refuses names out of form,
// and passes its own check.
func TestRemoteTargetsBehaveAsTargets(t *testing.T) {
	for _, c := range remoteCases() {
		t.Run(c.name, func(t *testing.T) {
			tg := c.open(t)
			ctx := context.Background()
			for _, name := range []string{"", "..", "a/../b", "a/b/c", ".hidden", "a/.b", "a b", "/a"} {
				if _, err := tg.Put(ctx, name, strings.NewReader("x")); err == nil {
					t.Fatalf("%q was written", name)
				}
			}
			if top, err := tg.List(ctx, ""); err != nil || len(top) != 0 {
				t.Fatalf("an empty target lists %+v %v", top, err)
			}
			if got, err := tg.List(ctx, "none"); err != nil || len(got) != 0 {
				t.Fatalf("a missing directory lists %+v %v", got, err)
			}
			for i, name := range []string{"set1/a", "set1/b", "set1/c", "set2/a", "top-file"} {
				data := strings.Repeat("x", i+1)
				if n, err := tg.Put(ctx, name, strings.NewReader(data)); err != nil || n != int64(len(data)) {
					t.Fatalf("%s: %d %v", name, n, err)
				}
			}
			// a name is replaced
			if _, err := tg.Put(ctx, "set1/a", io.MultiReader(strings.NewReader("new "), strings.NewReader("content"))); err != nil {
				t.Fatal(err)
			}
			top, err := tg.List(ctx, "")
			if err != nil || fmt.Sprint(top) != "[{set1 true 0} {set2 true 0} {top-file false 5}]" {
				t.Fatalf("%+v %v", top, err)
			}
			in, err := tg.List(ctx, "set1")
			if err != nil || fmt.Sprint(in) != "[{a false 11} {b false 2} {c false 3}]" {
				t.Fatalf("%+v %v", in, err)
			}
			rc, err := tg.Get(ctx, "set1/a")
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(rc)
			rc.Close()
			if string(got) != "new content" {
				t.Fatalf("%q", got)
			}
			if _, err := tg.Get(ctx, "set1/none"); !errors.Is(err, ErrNotFound) {
				t.Fatal(err)
			}
			if err := tg.Delete(ctx, "set1"); err != nil {
				t.Fatal(err)
			}
			if err := tg.Delete(ctx, "set1"); err != nil {
				t.Fatal("a missing name is not an error:", err)
			}
			if err := tg.Delete(ctx, "top-file"); err != nil {
				t.Fatal(err)
			}
			if top, _ := tg.List(ctx, ""); fmt.Sprint(top) != "[{set2 true 0}]" {
				t.Fatalf("%+v", top)
			}
			if err := tg.Delete(ctx, "set2"); err != nil {
				t.Fatal(err)
			}
			if left := c.names(); len(left) != 0 {
				t.Fatalf("left on the target: %v", left)
			}
			// an upload whose source breaks leaves nothing behind
			if _, err := tg.Put(ctx, "set3/file", io.MultiReader(strings.NewReader("part"), errReader{})); err == nil {
				t.Fatal("no error")
			}
			if left := c.names(); len(left) != 0 {
				t.Fatalf("a broken upload left %v", left)
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := tg.Put(cancelled, "x/y", strings.NewReader("z")); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if err := CheckTarget(ctx, tg); err != nil {
				t.Fatal(err)
			}
			if left := c.names(); len(left) != 0 {
				t.Fatalf("the check left %v", left)
			}
		})
	}
}

// A whole backup goes to each remote target and comes back: a set written and listed, every tenant restored with
// its message, event and contact, an encrypted set too, and retention removing the old sets on the target.
func TestABackupSetGoesToARemoteTargetAndComesBack(t *testing.T) {
	for _, c := range remoteCases() {
		t.Run(c.name, func(t *testing.T) {
			in := newInstallation(t)
			tg := c.open(t)
			key := NewKey()
			now := day0
			var ids []string
			for i := range 5 {
				opts := Options{Source: in.source(t), DAV: in.dav(), Days: 2, Now: clock(&now), Log: quiet()}
				if i%2 == 1 {
					opts.Key = &key
				}
				res, err := Run(context.Background(), tg, opts)
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, res.Set.ID)
				now = now.Add(24 * time.Hour)
			}
			sets, incomplete, err := Sets(context.Background(), tg)
			if err != nil || len(incomplete) != 0 {
				t.Fatal(incomplete, err)
			}
			var listed []string
			for _, s := range sets {
				listed = append(listed, s.ID)
			}
			// 2 days: the sets of day 3 and day 4 are within; the third newest stays as MinSets wants
			if fmt.Sprint(listed) != fmt.Sprint([]string{ids[4], ids[3], ids[2]}) {
				t.Fatalf("listed %v of %v", listed, ids)
			}
			for _, mb := range []store.Mailbox{mbA, mbB} {
				_, msg, ev, cd := readBack(t, tg, ids[4], mb, nil)
				if msg != message || ev != event || cd != card {
					t.Fatalf("%q %q %q", msg, ev, cd)
				}
			}
			if _, msg, _, _ := readBack(t, tg, ids[3], mbA, &key); msg != message {
				t.Fatalf("%q", msg)
			}
		})
	}
}

// An S3 file larger than a part goes up in parts and comes back whole; a part that fails aborts the upload and
// leaves no object; a completion that fails inside a 200 answer is a failure.
func TestS3Multipart(t *testing.T) {
	s, fake := s3Target(t, "p")
	s.partSize = 1024
	ctx := context.Background()
	data := bytes.Repeat([]byte("0123456789abcdef"), 230) // 3680 bytes: 4 parts
	if n, err := s.Put(ctx, "set/big", bytes.NewReader(data)); err != nil || n != int64(len(data)) {
		t.Fatal(n, err)
	}
	if fake.parts != 4 || fake.completed != 1 {
		t.Fatalf("%d parts, %d completed", fake.parts, fake.completed)
	}
	rc, err := s.Get(ctx, "set/big")
	if err != nil {
		t.Fatal(err)
	}
	back, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(back, data) {
		t.Fatal("changed on the way")
	}
	// exactly one part's size: a multipart upload of one part
	if n, err := s.Put(ctx, "set/exact", bytes.NewReader(data[:1024])); err != nil || n != 1024 {
		t.Fatal(n, err)
	}
	fake.failPart = 3
	if _, err := s.Put(ctx, "set/broken", bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatal(err)
	}
	if fake.aborted != 1 || len(fake.uploads) != 0 {
		t.Fatalf("aborted %d, open %d", fake.aborted, len(fake.uploads))
	}
	fake.failPart = 0
	if _, err := s.Put(ctx, "set/broken", io.MultiReader(bytes.NewReader(data), errReader{})); err == nil {
		t.Fatal("a broken source went up")
	}
	fake.completeErrorIn200 = true
	if _, err := s.Put(ctx, "set/broken", bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "InternalError") {
		t.Fatal(err)
	}
	if got := fake.keys(); fmt.Sprint(got) != "[p/set/big p/set/exact]" || fake.aborted != 3 || len(fake.uploads) != 0 {
		t.Fatalf("%v aborted %d open %d", got, fake.aborted, len(fake.uploads))
	}
}

// A WebDAV upload the box refuses (it is full) says so and leaves no temporary file behind; nothing is listed.
func TestWebDAVRefusedUploadLeavesNothing(t *testing.T) {
	w, fake := davTarget(t, "/b")
	fake.putLimit = 3
	_, err := w.Put(context.Background(), "set/file", strings.NewReader("more than three"))
	if err == nil || !strings.Contains(err.Error(), "the target is full") {
		t.Fatal(err)
	}
	if got := fake.fileNames(); len(got) != 0 {
		t.Fatal(got)
	}
	if got, _ := w.List(context.Background(), "set"); len(got) != 0 {
		t.Fatal(got)
	}
}

// A connection that fails says why, in words an operator can act on, and never with the password or secret key.
func TestAFailingConnectionSaysWhy(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, tg Target, want string) {
		t.Helper()
		err := CheckTarget(ctx, tg)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q in: %v", want, err)
		}
		for _, secret := range []string{davPass, "wrong-password", "example-secret", "wrong-secret"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("a secret in: %v", err)
			}
		}
	}
	fake := newFakeDAV(davUser, davPass)
	srv, client := tlsServer(t, fake)
	t.Run("wrong password", func(t *testing.T) {
		w, _ := NewWebDAV(srv.URL+"/b", davUser, "wrong-password", client)
		check(t, w, "the login was refused")
	})
	t.Run("untrusted certificate", func(t *testing.T) {
		w, _ := NewWebDAV(srv.URL+"/b", davUser, davPass, NewHTTPClient(nil))
		check(t, w, "TLS certificate is not trusted")
	})
	t.Run("not TLS", func(t *testing.T) {
		plain := httptest.NewServer(fake)
		defer plain.Close()
		w, _ := NewWebDAV(strings.Replace(plain.URL, "http://", "https://", 1), davUser, davPass, client)
		check(t, w, "does not speak TLS")
	})
	t.Run("refused", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		w, _ := NewWebDAV("https://"+addr+"/b", davUser, davPass, client)
		check(t, w, "the connection was refused")
	})
	t.Run("no such name", func(t *testing.T) {
		w, _ := NewWebDAV("https://mailkern-backup.invalid/b", davUser, davPass, client)
		check(t, w, "does not resolve")
	})
	t.Run("redirect", func(t *testing.T) {
		red, rclient := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://user:pw@elsewhere.example.com/b/", http.StatusMovedPermanently)
		}))
		w, _ := NewWebDAV(red.URL+"/b", davUser, davPass, rclient)
		check(t, w, "redirects to https://elsewhere.example.com/b/")
	})
	t.Run("s3 wrong secret", func(t *testing.T) {
		s, fs := s3Target(t, "")
		s.secret = "wrong-secret"
		check(t, s, "the secret key does not match")
		_ = fs
	})
	t.Run("s3 unknown key", func(t *testing.T) {
		s, _ := s3Target(t, "")
		s.access = "OTHER"
		check(t, s, "the store does not know the access key")
	})
	t.Run("s3 no bucket", func(t *testing.T) {
		s, _ := s3Target(t, "")
		s.bucket = "other-bucket"
		check(t, s, "the bucket does not exist")
	})
}

// The target's JSON: each type with its own fields only, the secrets never in a description, the addresses
// https only and without a user or password in them.
func TestTargetConfig(t *testing.T) {
	good := []string{
		`{"type":"local","path":"/mnt/backup"}`,
		`{"type":"webdav","url":"https://u10001-sub1.your-storagebox.de/mailkern","user":"u10001-sub1","password":"pw-one"}`,
		`{"type":"s3","endpoint":"https://fsn1.your-objectstorage.com","region":"fsn1","bucket":"example-backups","prefix":"mk","accessKey":"AK","secretKey":"sk-two"}`,
	}
	for _, g := range good {
		c, err := ParseTargetConfig([]byte(g))
		if err != nil {
			t.Fatal(g, err)
		}
		tg, err := OpenTarget(c, nil)
		if err != nil {
			t.Fatal(g, err)
		}
		for _, s := range []string{c.String(), fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), tg.String()} {
			if strings.Contains(s, "pw-one") || strings.Contains(s, "sk-two") {
				t.Fatalf("a secret in %q", s)
			}
		}
	}
	bad := map[string]string{
		`{"type":"ftp"}`:                              "not a target type",
		`{"type":"local","path":"relative"}`:          "clean absolute path",
		`{"type":"local","path":"/x","password":"p"}`: `no field "password"`,
		`{"type":"webdav","url":"http://box.example.com","user":"u","password":"p"}`:                                   "https://",
		`{"type":"webdav","url":"https://u:p@box.example.com","user":"u","password":"p"}`:                              "must not hold a user",
		`{"type":"webdav","url":"https://box.example.com/a b","user":"u","password":"p"}`:                              "may hold only",
		`{"type":"webdav","url":"https://box.example.com?x=1","user":"u","password":"p"}`:                              "query",
		`{"type":"webdav","url":"https://box.example.com","user":"u"}`:                                                 "a user and a password",
		`{"type":"s3","endpoint":"https://s3.example.com","region":"r","bucket":"B!","accessKey":"a","secretKey":"s"}`: "bucket name",
		`{"type":"s3","endpoint":"https://s3.example.com","bucket":"bucket","accessKey":"a","secretKey":"s"}`:          "region",
		`{"type":"s3","endpoint":"https://s3.example.com","region":"r","bucket":"bucket","accessKey":"a"}`:             "secret key",
		`{"type":"webdav","nope":1}`:                   "unknown field",
		`{"type":"webdav","password":"secret-in-error`: "the target does not read",
		`{"type":1}`:                      `field "type" has the wrong type`,
		`{"type":"local","path":"/a"} {}`: "more than one",
	}
	for in, want := range bad {
		c, err := ParseTargetConfig([]byte(in))
		if err == nil {
			_, err = OpenTarget(c, nil)
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", in, want, err)
		}
		if err != nil && strings.Contains(err.Error(), "secret-in-error") {
			t.Errorf("the input in the error: %v", err)
		}
	}
}
