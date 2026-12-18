// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The review of the remote targets (work item #1290): what a store or a peer that misbehaves must not do to a run.

// A store whose listing ignores the prefix must not make the removal of one set remove the whole bucket.
func TestS3DeleteRemovesOnlyWhatIsUnderTheName(t *testing.T) {
	s, fake := s3Target(t, "p")
	ctx := context.Background()
	for _, n := range []string{"set1/a", "set1/b", "set2/c"} {
		if _, err := s.Put(ctx, n, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	fake.objects["other/x"] = []byte("not ours")
	fake.objects["p/set10/d"] = []byte("a set whose name starts the same")
	fake.ignorePrefix = true
	fake.mu.Unlock()
	if err := s.Delete(ctx, "set1"); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(fake.keys()); got != "[other/x p/set10/d p/set2/c]" {
		t.Fatal(got)
	}
}

// An upload that fails and cannot be aborted says so, with the upload's id, never a secret; through a run too,
// when reading the store was what failed.
func TestS3AnAbortThatFailsIsReported(t *testing.T) {
	s, fake := s3Target(t, "p")
	s.partSize = 1024
	fake.failPart = 2
	fake.failAbort = true
	data := bytes.Repeat([]byte("0123456789abcdef"), 200)
	_, err := s.Put(context.Background(), "set/big", bytes.NewReader(data))
	var stray *StrayUploadError
	if err == nil || !errors.As(err, &stray) || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatal(err)
	}
	if len(fake.uploads) != 1 || !strings.Contains(err.Error(), "upload id "+stray.UploadID) || stray.Key != "p/set/big" {
		t.Fatalf("open %d: %v", len(fake.uploads), err)
	}
	if strings.Contains(err.Error(), fake.secret) {
		t.Fatalf("the secret in: %v", err)
	}

	// a run: the source breaks after more than a part, the abort fails, the error says both
	fake.failPart = 0
	in := newInstallation(t)
	now := day0
	_, err = Run(context.Background(), s, Options{Source: bigFailingSource{Source: in.source(t), tenant: tenantA}, DAV: in.dav(),
		Days: 1, Now: clock(&now), Log: quiet()})
	if err == nil || !strings.Contains(err.Error(), "the disk failed") || !errors.As(err, &stray) ||
		!strings.Contains(err.Error(), "its parts stay on the store") {
		t.Fatal(err)
	}
}

// bigFailingSource writes more than an S3 part of what does not compress for tenant, then fails.
type bigFailingSource struct {
	Source
	tenant string
}

func (f bigFailingSource) BackupTenantWith(tenant string, w io.Writer, opts store.BackupOptions) (store.BackupStats, error) {
	if tenant != f.tenant {
		return f.Source.BackupTenantWith(tenant, w, opts)
	}
	noise := make([]byte, 256<<10)
	_, _ = rand.Read(noise)
	if _, err := w.Write(noise); err != nil {
		return store.BackupStats{}, err
	}
	return store.BackupStats{}, errors.New("the disk failed")
}

// stallServer is a TLS server that answers through h, and a client of it that gives up after idle without a byte
// moving. release ends the handlers that wait on it, before the server closes.
func stallServer(t *testing.T, idle time.Duration, h func(w http.ResponseWriter, r *http.Request, release <-chan struct{})) (*httptest.Server, *http.Client) {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h(w, r, release) }))
	t.Cleanup(srv.Close)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, newHTTPClient(pool, idle)
}

// zeros is a source that never ends.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// A peer that stalls a transfer, a download it stops sending or an upload it stops reading, ends the transfer
// once nothing moved for the idle time; it does not hold the run for ever.
func TestAStalledTransferEnds(t *testing.T) {
	const idle = 300 * time.Millisecond
	// the context is only the test's own bound: the idle time must end the transfer long before it
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("download", func(t *testing.T) {
		srv, client := stallServer(t, idle, func(w http.ResponseWriter, r *http.Request, release <-chan struct{}) {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte("the first bytes"))
			w.(http.Flusher).Flush()
			<-release
		})
		w, err := NewWebDAV(srv.URL+"/b", davUser, davPass, client)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		rc, err := w.Get(ctx, "set/file")
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(rc)
		rc.Close()
		if err == nil || ctx.Err() != nil || !isNetTimeout(err) || time.Since(start) > 10*time.Second {
			t.Fatalf("after %v: %v", time.Since(start), err)
		}
	})
	t.Run("upload", func(t *testing.T) {
		srv, client := stallServer(t, idle, func(w http.ResponseWriter, r *http.Request, release <-chan struct{}) {
			if r.Method != http.MethodPut {
				w.WriteHeader(http.StatusCreated) // MKCOL, DELETE
				return
			}
			<-release // never reads the body
		})
		w, err := NewWebDAV(srv.URL+"/b", davUser, davPass, client)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = w.Put(ctx, "set/file", zeros{})
		if err == nil || ctx.Err() != nil || !isNetTimeout(err) || time.Since(start) > 20*time.Second {
			t.Fatalf("after %v: %v", time.Since(start), err)
		}
	})
}

// A file the server labels Content-Encoding: gzip comes back as the bytes stored, not inflated, and the client
// does not ask for compression.
func TestAGzipLabelledFileComesBackAsStored(t *testing.T) {
	var stored bytes.Buffer
	zw := gzip.NewWriter(&stored)
	_, _ = zw.Write([]byte("a tenant's tar"))
	_ = zw.Close()
	var asked string
	srv, client := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(stored.Bytes())
	}))
	w, err := NewWebDAV(srv.URL+"/b", davUser, davPass, client)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := w.Get(context.Background(), "set/mail-x.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(got, stored.Bytes()) || asked != "" {
		t.Fatalf("asked %q, %d bytes, %v", asked, len(got), err)
	}
}

// The check uploads as a tenant's file goes up (chunked on WebDAV), and says what it does not try.
func TestTheCheckUploadsAsARealSetDoes(t *testing.T) {
	w, fake := davTarget(t, "/b")
	if err := CheckTarget(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(fake.putLengths) != "[-1]" {
		t.Fatalf("PUT lengths %v: not chunked", fake.putLengths)
	}
	if CheckNotTried(w) != "" {
		t.Fatal(CheckNotTried(w))
	}
	s, _ := s3Target(t, "")
	if err := CheckTarget(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if note := CheckNotTried(s); !strings.Contains(note, "multipart upload") || !strings.Contains(note, "16 MiB") {
		t.Fatal(note)
	}
}

// An address that does not parse, or has no host, is refused without the password typed into it.
func TestAnAddressInAnErrorHasNoPassword(t *testing.T) {
	for _, raw := range []string{"https://user:sec%zzret@box.example.com/b", "https://user:secret-pw@/b"} {
		_, err := NewWebDAV(raw, davUser, davPass, nil)
		if err == nil || strings.Contains(err.Error(), "zzret") || strings.Contains(err.Error(), "secret-pw") {
			t.Fatalf("%s: %v", raw, err)
		}
		_, err = NewS3(S3Config{Endpoint: raw, Region: "fsn1", Bucket: "example-backups", AccessKey: "a", SecretKey: "s"})
		if err == nil || strings.Contains(err.Error(), "zzret") || strings.Contains(err.Error(), "secret-pw") {
			t.Fatalf("%s: %v", raw, err)
		}
	}
}
