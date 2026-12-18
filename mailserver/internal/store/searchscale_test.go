// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package store_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The latency test of docs/SEARCH-INDEX.md, slice 5.5, and what it shares with the measurement of slice 5.7
// (searchmeasure_test.go). They are here and not in jmapd because they fill their store without fsyncs, which only this
// package's tests can.

const (
	scaleMessages = 100_000
	scaleWarm     = 300 * time.Millisecond
	scaleCold     = time.Second
)

var scaleMailbox = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"}

// scaleWriter makes the mail of the document's section 1: 150 to 800 words on a Zipf curve over 40,000 words, 30%
// plain text, 55% with an HTML alternative, 15% with an attachment of 20 to 150 KB too.
type scaleWriter struct {
	rnd        *rand.Rand
	zipf       *rand.Zipf
	words      []string
	attachment string
}

func newScaleWriter() *scaleWriter {
	w := &scaleWriter{rnd: rand.New(rand.NewPCG(987, 55))}
	for range 40_000 {
		b := make([]byte, 5+w.rnd.IntN(7))
		for i := range b {
			b[i] = byte('a' + w.rnd.IntN(26))
		}
		w.words = append(w.words, string(b))
	}
	w.zipf = rand.NewZipf(w.rnd, 1.15, 10, uint64(len(w.words)-1))
	data := make([]byte, 110_000)
	for i := range data {
		data[i] = byte(w.rnd.Uint32())
	}
	raw := base64.StdEncoding.EncodeToString(data)
	var b strings.Builder
	for ; len(raw) > 76; raw = raw[76:] {
		b.WriteString(raw[:76] + "\r\n")
	}
	w.attachment = b.String()
	return w
}

func (w *scaleWriter) text(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(w.words[w.zipf.Uint64()])
		if i%12 == 11 {
			b.WriteString("\r\n")
		} else {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

func (w *scaleWriter) name() string {
	return w.words[w.rnd.IntN(2_000)] + " " + w.words[w.rnd.IntN(2_000)]
}

// message is message i. One in 1,000 holds kvartalsrapport, one in 20 projektplan, and one in 50 has budget in its
// subject.
func (w *scaleWriter) message(i int, at time.Time) string {
	from, to := w.name(), w.name()
	body, subject := w.text(150+w.rnd.IntN(651)), w.text(5)
	if i%1000 == 0 {
		body += "the kvartalsrapport is here\r\n"
	}
	if i%20 == 0 {
		body += "our projektplan\r\n"
	}
	if i%50 == 0 {
		subject = "budget " + subject
	}
	head := fmt.Sprintf("From: %s <%s@example.com>\r\nTo: %s <%s@example.org>\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <m%d@example.com>\r\nMIME-Version: 1.0\r\n",
		from, strings.ReplaceAll(from, " ", "."), to, strings.ReplaceAll(to, " ", "."), subject, at.Format(time.RFC1123Z), i)
	plain := "Content-Type: text/plain; charset=utf-8\r\n\r\n" + body
	kind := w.rnd.IntN(100)
	if kind < 30 {
		return head + plain
	}
	both := "Content-Type: multipart/alternative; boundary=alt\r\n\r\n--alt\r\n" + plain + "\r\n--alt\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<html><body><p>" +
		strings.ReplaceAll(body, "\r\n", "</p>\r\n<p>") + "</p></body></html>\r\n--alt--\r\n"
	if kind < 85 {
		return head + both
	}
	size := (20_000 + w.rnd.IntN(130_000)) / 78 * 78
	return head + "Content-Type: multipart/mixed; boundary=mix\r\n\r\n--mix\r\n" + both +
		"\r\n--mix\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=a.pdf\r\n\r\n" +
		w.attachment[:size] + "\r\n--mix--\r\n"
}

// fillScale writes n messages of w into a new mailbox, dated over the five years from 2022 on: 80% in the Inbox, 20% in
// a folder.
func fillScale(t *testing.T, root string, mb store.Mailbox, w *scaleWriter, n int) {
	t.Helper()
	start := time.Now()
	st, err := store.NewWithoutSync(root, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := h.CreateFolder("Filed")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC)
	size := int64(0)
	for i := range n {
		folder := h.Inbox()
		if i%5 == 4 {
			folder = archive.ID
		}
		at := first.Add(time.Duration(i) * (5 * 365 * 24 * time.Hour / time.Duration(n)))
		m, err := h.Append(folder, strings.NewReader(w.message(i, at)), at, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		size += m.Size
	}
	t.Logf("%d messages, %d MiB, written in %v", n, size>>20, time.Since(start).Round(time.Second))
}

// indexScale runs the indexer until it holds the n messages of the store.
func indexScale(t *testing.T, root string, n int) store.IndexerStatus {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	st, err := store.NewWithoutSync(root, log)
	if err != nil {
		t.Fatal(err)
	}
	ix, err := store.NewIndexer(st, store.DefaultSearchMemory, log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); ix.Run(ctx) }()
	for ix.Status().Indexed < uint64(n) {
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
	s := ix.Status()
	if s.Waiting != 0 || s.Unreadable != 0 || s.LastError != "" {
		t.Fatalf("%+v", s)
	}
	return s
}

type scaleLogin struct{ mb store.Mailbox }

func (l scaleLogin) Authenticate(context.Context, string, string, netip.Addr) (jmapd.Account, error) {
	return jmapd.Account{Address: "one@example.com", Tenant: "tnt_test", Mailbox: l.mb}, nil
}

// dropCaches takes the files under dir out of the page cache.
func dropCaches(t *testing.T, dir string) {
	t.Helper()
	syscall.Sync() // a page not written yet stays
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		const dontNeed = 4 // POSIX_FADV_DONTNEED
		if _, _, errno := syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, dontNeed, 0, 0); errno != 0 {
			return errno
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestSearchLatency holds the webmail's query (the newest 50 and the total), posted over HTTP to a mailbox of 100,000
// messages, to the design's times: under 300 ms warm and under 1 s cold, which is the first search after a start with
// nothing of the mailbox in the page cache. It runs only with MK_SEARCH_SCALE=1, because it takes minutes and 2.3 GB.
func TestSearchLatency(t *testing.T) {
	if os.Getenv("MK_SEARCH_SCALE") != "1" {
		t.Skip("MK_SEARCH_SCALE=1 runs it")
	}
	log := slog.New(slog.DiscardHandler)
	root := filepath.Join(t.TempDir(), "store")
	mb := scaleMailbox
	account := "" // the mailbox's accountId, from the session

	fillScale(t, root, mb, newScaleWriter(), scaleMessages)

	// A new process each time: a store and the server.
	serve := func() (*store.Store, func(filter string) ([]string, int, time.Duration, int64)) {
		st, err := store.NewWithoutSync(root, log)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := jmapd.New(jmapd.DefaultConfig(), scaleLogin{mb}, st, log)
		if err != nil {
			t.Fatal(err)
		}
		hs := httptest.NewServer(srv.Handler())
		t.Cleanup(hs.Close)
		call := func(method, path, body string) []byte {
			req, err := http.NewRequest(method, hs.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set("Content-Type", "application/json")
			req.SetBasicAuth("one@example.com", "a password for the test")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			out, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("%v, %d %s", err, resp.StatusCode, out)
			}
			return out
		}
		if account == "" {
			var session struct{ PrimaryAccounts map[string]string }
			if err := json.Unmarshal(call(http.MethodGet, "/jmap/session", ""), &session); err != nil {
				t.Fatal(err)
			}
			account = session.PrimaryAccounts["urn:ietf:params:jmap:mail"]
		}
		return st, func(args string) ([]string, int, time.Duration, int64) {
			opens, start := st.BlobOpens(), time.Now()
			out := call(http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[["Email/query",{"accountId":"`+
				account+`","limit":50,"calculateTotal":true,`+args+`},"q"]]}`)
			took := time.Since(start)
			var v struct{ MethodResponses [][]json.RawMessage }
			var q struct {
				IDs   []string
				Total int
			}
			if json.Unmarshal(out, &v) != nil || string(v.MethodResponses[0][0]) != `"Email/query"` || json.Unmarshal(v.MethodResponses[0][1], &q) != nil {
				t.Fatalf("%s", out)
			}
			return q.IDs, q.Total, took, st.BlobOpens() - opens
		}
	}
	start := time.Now()
	status := indexScale(t, root, scaleMessages)
	t.Logf("indexed in %v; the index takes %d MiB in memory", time.Since(start).Round(time.Second), status.MemoryBytes>>20)

	const recent = `,"after":"2026-11-01T00:00:00Z"`
	searches := []struct {
		name, args string
		total      int   // -1: only logged
		opens      int64 // files
		most       time.Duration
	}{
		{"a word in 0.1%", `"filter":{"text":"kvartalsrapport"}`, 100, 0, scaleWarm},
		{"a word in 5%", `"filter":{"text":"projektplan"}`, 5_000, 0, scaleWarm},
		{"the start of a word", `"filter":{"text":"kvarta"}`, 100, 0, scaleWarm},
		{"two letters", `"filter":{"text":"kv"}`, -1, 0, scaleWarm},
		{"two words", `"filter":{"text":"projektplan kvartalsrapport"}`, 100, 0, scaleWarm},
		{"no match", `"filter":{"text":"nosuchwordhere"}`, 0, 0, scaleWarm},
		{"a subject", `"filter":{"subject":"budget"}`, 2_000, 0, scaleWarm},
		{"text in two months", `"filter":{"text":"projektplan"` + recent + `}`, 164, 0, scaleWarm},
		{"a phrase", `"filter":{"text":"\"the kvartalsrapport\""}`, 100, 100, scaleWarm},
		{"attachments", `"filter":{"hasAttachment":true}`, -1, 0, scaleWarm},
		// not a text search: every message sorted by its row, which costs more than the 300 ms of a search
		{"sorted by sender", `"sort":[{"property":"from"}]`, scaleMessages, 0, 500 * time.Millisecond},
		{"a Message-ID", `"filter":{"header":["Message-ID","m4711@example.com"]}`, 1, 1, scaleWarm},
	}

	// Cold: after a start, the folders read once, as the webmail lists the Inbox before anyone searches.
	for _, s := range searches[:2] {
		st, query := serve()
		if _, err := st.Open(mb); err != nil {
			t.Fatal(err)
		}
		_, n, took, _ := query(`"filter":null`)
		t.Logf("after a start, every message listed: %d in %v", n, took.Round(time.Millisecond))
		dropCaches(t, root)
		_, n, took, opens := query(s.args)
		t.Logf("cold, %s: %d in %v", s.name, n, took.Round(time.Millisecond))
		if n != s.total || opens != s.opens || took > scaleCold {
			t.Errorf("cold, %s: %d messages, %d files opened, %v", s.name, n, opens, took)
		}
	}

	_, query := serve()
	query(searches[0].args)
	for _, s := range searches {
		best, worst := time.Hour, time.Duration(0)
		var n int
		for range 5 {
			_, total, took, opens := query(s.args)
			n, best, worst = total, min(best, took), max(worst, took)
			if s.total >= 0 && total != s.total || opens != s.opens {
				t.Errorf("%s: %d messages and %d files opened", s.name, total, opens)
			}
		}
		t.Logf("warm, %s: %d in %v to %v", s.name, n, best.Round(time.Millisecond), worst.Round(time.Millisecond))
		// The best of five: what the code takes, on a machine that does other work too.
		if best > s.most {
			t.Errorf("warm, %s: %v", s.name, best)
		}
	}
	list := time.Now()
	_, n, _, _ := query(`"filter":null`)
	t.Logf("warm, no filter: %d in %v", n, time.Since(list).Round(time.Millisecond))
}
