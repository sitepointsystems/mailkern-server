// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package store_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/imapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The measurement of docs/SEARCH-INDEX.md, slice 5.7: the searches of its section 1 on the built index, with IMAP's.
// An extension's searches are not measured here (#1427 S3). It prints the document's tables.

const (
	measureUser = "one@example.com"
	measurePass = "a password for the test"
	measureWarm = 5 // repeats behind "warm, again", which is their median
	measureCold = 3 // repeats behind each cold time, of which the median and the longest are given
)

type imapLogin struct{ mb store.Mailbox }

func (l imapLogin) Authenticate(context.Context, string, string, netip.Addr) (imapd.Account, error) {
	return imapd.Account{Address: measureUser, Tenant: "tnt_test", Mailbox: l.mb}, nil
}

// measuredServer is one start of mk-mail over a filled store: a new store, which has nothing in memory, and the two
// protocols that search. The indexer does not run, so nothing else works during a measurement.
type measuredServer struct {
	t       *testing.T
	st      *store.Store
	mb      store.Mailbox
	jmap    *httptest.Server

	imap    net.Conn
	lines   *bufio.Reader
	ids     *measuredIDs
	stopped []func()
}

// measuredIDs is what a client remembers from before a restart.
type measuredIDs struct{ account, inbox string }

func startMeasured(t *testing.T, root string, mb store.Mailbox, ids *measuredIDs) *measuredServer {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	st, err := store.NewWithoutSync(root, log)
	if err != nil {
		t.Fatal(err)
	}
	js, err := jmapd.New(jmapd.DefaultConfig(), scaleLogin{mb}, st, log)
	if err != nil {
		t.Fatal(err)
	}
	s := &measuredServer{t: t, st: st, mb: mb, ids: ids, jmap: httptest.NewServer(js.Handler())}
	s.stopped = append(s.stopped, s.jmap.Close)
	return s
}

func (s *measuredServer) stop() {
	for _, f := range s.stopped {
		f()
	}
}

func (s *measuredServer) post(url, contentType string, body []byte, header map[string]string) []byte {
	s.t.Helper()
	method := http.MethodPost
	if body == nil {
		method = http.MethodGet
	}
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.SetBasicAuth(measureUser, measurePass)
	req.Header.Set("Content-Type", contentType)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		s.t.Fatalf("%s: %v, %d %s", url, err, resp.StatusCode, out)
	}
	return out
}

// call posts one JMAP method call and reads its answer into v.
func (s *measuredServer) call(method, args string, v any) {
	s.t.Helper()
	proxied := map[string]string{"X-Forwarded-Proto": "https"}
	if s.ids.account == "" {
		var session struct{ PrimaryAccounts map[string]string }
		if err := json.Unmarshal(s.post(s.jmap.URL+"/jmap/session", "application/json", nil, proxied), &session); err != nil {
			s.t.Fatal(err)
		}
		s.ids.account = session.PrimaryAccounts["urn:ietf:params:jmap:mail"]
	}
	out := s.post(s.jmap.URL+"/jmap/api", "application/json", []byte(`{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[["`+
		method+`",{"accountId":"`+s.ids.account+`",`+args+`},"q"]]}`), proxied)
	var r struct{ MethodResponses [][]json.RawMessage }
	if json.Unmarshal(out, &r) != nil || len(r.MethodResponses) != 1 || string(r.MethodResponses[0][0]) != `"`+method+`"` || json.Unmarshal(r.MethodResponses[0][1], v) != nil {
		s.t.Fatalf("%s", out)
	}
}

// email is the webmail's search: the newest 50 and the total.
func (s *measuredServer) email(args string) int {
	s.t.Helper()
	var q struct{ Total int }
	s.call("Email/query", `"limit":50,"calculateTotal":true,`+strings.ReplaceAll(args, "INBOX", s.ids.inbox), &q)
	return q.Total
}

// command sends an IMAP command and returns its untagged lines.
func (s *measuredServer) command(c string) []string {
	s.t.Helper()
	if _, err := io.WriteString(s.imap, "a "+c+"\r\n"); err != nil {
		s.t.Fatal(err)
	}
	var out []string
	for {
		l, err := s.lines.ReadString('\n')
		if err != nil {
			s.t.Fatal(err)
		}
		if strings.HasPrefix(l, "a ") {
			if !strings.HasPrefix(l, "a OK") {
				s.t.Fatalf("%s: %s", c, l)
			}
			return out
		}
		out = append(out, l)
	}
}

func (s *measuredServer) selectInbox() {
	s.t.Helper()
	cfg := imapd.DefaultConfig("mail.example.com")
	cfg.InsecureAuth = true
	// The server's warnings and errors are kept, shown when the test fails: they were discarded before #1221.
	srv, err := imapd.New(cfg, imapLogin{s.mb}, s.st, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		s.t.Fatal(err)
	}
	server, client := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); srv.ServeConn(context.Background(), server) }()
	s.stopped = append(s.stopped, func() { client.Close(); <-done })
	s.imap, s.lines = client, bufio.NewReader(client)
	if _, err := s.lines.ReadString('\n'); err != nil {
		s.t.Fatal(err)
	}
	s.command(`LOGIN "` + measureUser + `" "` + measurePass + `"`)
	s.command("SELECT INBOX")
}

// search is IMAP's SEARCH in the Inbox.
func (s *measuredServer) search(criteria string) int {
	s.t.Helper()
	out := s.command("SEARCH " + criteria)
	if len(out) != 1 || !strings.HasPrefix(out[0], "* SEARCH") {
		s.t.Fatalf("%.200q", out)
	}
	return len(strings.Fields(out[0])) - 2
}

// measuredSearch is a row of the tables.
type measuredSearch struct {
	protocol, name string
	total          func(n int) int // of n messages; nil: only printed
	opens          int64           // files read with the index; -1: only printed
	run            func(*measuredServer) int
}

func took(d time.Duration) string {
	if d >= 10*time.Second {
		return fmt.Sprintf("%.1f s", d.Seconds())
	}
	if d >= time.Second {
		return fmt.Sprintf("%.2f s", d.Seconds())
	}
	return fmt.Sprintf("%d ms", d.Round(time.Millisecond).Milliseconds())
}

// TestSearchMeasurement repeats section 1 of docs/SEARCH-INDEX.md on the built index, at 10,000 and 100,000 messages,
// and prints the tables of its "5.7 as built". It holds the number of matches and of files read, not the times, which are
// the machine's: the design's two limits are held by TestSearchLatency. It runs only with MK_SEARCH_SCALE=1, because
// it takes about 12 minutes and 2.3 GB.
func TestSearchMeasurement(t *testing.T) {
	if os.Getenv("MK_SEARCH_SCALE") != "1" {
		t.Skip("MK_SEARCH_SCALE=1 runs it")
	}
	for _, n := range []int{10_000, scaleMessages} {
		t.Run(strconv.Itoa(n), func(t *testing.T) { measureMailbox(t, n) })
	}
}

func measureMailbox(t *testing.T, n int) {
	root := filepath.Join(t.TempDir(), "store")
	mb := scaleMailbox
	w := newScaleWriter()
	sender := w.words[7] // one of the 2,000 words names are made of
	fillScale(t, root, mb, w, n)

	email := func(args string) func(*measuredServer) int {
		return func(s *measuredServer) int { return s.email(args) }
	}
	search := func(criteria string) func(*measuredServer) int {
		return func(s *measuredServer) int { return s.search(criteria) }
	}
	one := func(in int) func(int) int { return func(n int) int { return n / in } }
	const month = `"after":"2026-03-01T00:00:00Z","before":"2026-04-01T00:00:00Z"`
	none := func(int) int { return 0 }
	searches := []measuredSearch{
		{"JMAP", "`inMailbox` Inbox, newest 50", func(n int) int { return n / 5 * 4 }, 0, email(`"filter":{"inMailbox":"INBOX"}`)},
		{"JMAP", "`text`, a word in 0.1%", one(1000), 0, email(`"filter":{"text":"kvartalsrapport"}`)},
		{"JMAP", "`text`, a word in 5%", one(20), 0, email(`"filter":{"text":"projektplan"}`)},
		{"JMAP", "`text`, no match", none, 0, email(`"filter":{"text":"nosuchwordhere"}`)},
		{"JMAP", "`from`, the start of a name", nil, 0, email(`"filter":{"from":"` + sender[:4] + `"}`)},
		{"JMAP", "`subject`, a word in 2%", one(50), 0, email(`"filter":{"subject":"budget"}`)},
		{"JMAP", "`after` and `before`, one month", nil, 0, email(`"filter":{` + month + `}`)},
		{"JMAP", "`text` and one month", nil, 0, email(`"filter":{"text":"projektplan",` + month + `}`)},
		{"JMAP", "`hasAttachment`", nil, 0, email(`"filter":{"hasAttachment":true}`)},
		{"JMAP", "Inbox sorted by `from`", func(n int) int { return n / 5 * 4 }, 0, email(`"filter":{"inMailbox":"INBOX"},"sort":[{"property":"from"}]`)},
		{"IMAP", "`TEXT`, a word in 0.1%", one(1000), 0, search("TEXT kvartalsrapport")},
		{"IMAP", "`TEXT`, no match", none, 0, search("TEXT nosuchwordhere")},
		{"IMAP", "`SUBJECT`, a word in 2%", one(50), 0, search("SUBJECT budget")},
		{"IMAP", "`TEXT` and one month", nil, 0, search("TEXT projektplan SINCE 1-Mar-2026 BEFORE 1-Apr-2026")},
		{"IMAP", "`SENTSINCE` one month ago", nil, -1, search("SENTSINCE 1-Dec-2026")},
	}

	// What a client knows from before.
	ids := &measuredIDs{}
	s := startMeasured(t, root, mb, ids)
	var boxes struct{ IDs []string }
	s.call("Mailbox/query", `"filter":{"role":"inbox"}`, &boxes)
	if len(boxes.IDs) != 1 {
		t.Fatalf("%v", boxes)
	}
	ids.inbox = boxes.IDs[0]

	// ready is a start of mk-mail after which the folders were read once, as any client does before it searches.
	ready := func(r measuredSearch) *measuredServer {
		t.Helper()
		s := startMeasured(t, root, mb, ids)
		if _, err := s.st.Open(mb); err != nil {
			t.Fatal(err)
		}
		if r.protocol == "IMAP" {
			s.selectInbox()
		}
		return s
	}
	timed := func(s *measuredServer, r measuredSearch, indexed bool) (int, time.Duration, int64) {
		t.Helper()
		opens, start := s.st.BlobOpens(), time.Now()
		got := r.run(s)
		d := time.Since(start)
		opens = s.st.BlobOpens() - opens
		if r.total != nil && got != r.total(n) || indexed && r.opens >= 0 && opens != r.opens {
			t.Errorf("%s %s: %d messages, %d files read", r.protocol, r.name, got, opens)
		}
		return got, d, opens
	}
	s.stop()

	// Without an index, as the first search in a mailbox that is not indexed yet: today's code reads every message.
	without := make([]time.Duration, len(searches))
	for i, r := range searches {
		t.Logf("without an index: %s %s", r.protocol, r.name)
		s := ready(r)
		_, without[i], _ = timed(s, r, false)
		s.stop()
	}

	start := time.Now()
	status := indexScale(t, root, n)
	indexed := time.Since(start)
	onDisk := int64(0)
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || filepath.Base(filepath.Dir(path)) != "search" {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		onDisk += info.Size()
		files++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("TABLE indexed %d messages in %v, %.2f ms a message; %.1f MiB in %d files on disk, %.1f MiB counted in memory", n, indexed.Round(100*time.Millisecond),
		float64(indexed.Microseconds())/1000/float64(n), float64(onDisk)/(1<<20), files, float64(status.MemoryBytes)/(1<<20))

	t.Logf("TABLE | search | matches | files read | no index, warm | cold, first request | cold, folders read | warm, 1st | warm, again |")
	for i, r := range searches {
		t.Logf("with the index: %s %s", r.protocol, r.name)
		cold := func(open func() *measuredServer) string {
			var all []time.Duration
			for range measureCold {
				s := open()
				dropCaches(t, root)
				_, d, _ := timed(s, r, true)
				all = append(all, d)
				s.stop()
			}
			slices.Sort(all)
			return took(all[len(all)/2]) + " (" + took(all[len(all)-1]) + ")"
		}
		first := "" // an IMAP client has read the folder before it searches
		if r.protocol != "IMAP" {
			first = cold(func() *measuredServer { return startMeasured(t, root, mb, ids) })
		}
		read := cold(func() *measuredServer { return ready(r) })
		s := ready(r)
		got, warm, opens := timed(s, r, true)
		var again []time.Duration
		for range measureWarm {
			_, d, _ := timed(s, r, true)
			again = append(again, d)
		}
		s.stop()
		slices.Sort(again)
		t.Logf("TABLE | %s %s | %d | %d | %s | %s | %s | %s | %s |", r.protocol, r.name, got, opens, took(without[i]), first, read, took(warm), took(again[len(again)/2]))
	}
	measurePhases(t, root, mb)
}

// measurePhases times the parts of a search alone, as "Where the time goes" of section 1 does.
func measurePhases(t *testing.T, root string, mb store.Mailbox) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	word, err := mailtext.ParseCondition("kvartalsrapport")
	if err != nil {
		t.Fatal(err)
	}
	phase := func(name string, f func()) {
		start := time.Now()
		f()
		t.Logf("TABLE | %s | %.2f ms |", name, float64(time.Since(start).Microseconds())/1000)
	}
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	for _, state := range []string{"cold", "warm"} {
		st, err := store.NewWithoutSync(root, log)
		if err != nil {
			t.Fatal(err)
		}
		if state == "cold" {
			dropCaches(t, root)
		}
		var h *store.Handle
		phase("read the folders from disk, "+state, func() {
			if h, err = st.Open(mb); err != nil {
				t.Fatal(err)
			}
		})
		blobs, _ := h.LiveBlobs()
		before := heap()
		find := func() {
			if _, err := h.Find([]mailtext.Condition{word}, blobs); err != nil {
				t.Fatal(err)
			}
		}
		phase("open the index and look up a word, "+state, find)
		if state == "cold" {
			continue
		}
		t.Logf("TABLE the open index takes %.1f MiB of heap", float64(heap()-before)/(1<<20))
		phase("look up a word in the open index", find)
		phase("list the folder indexes (in memory)", func() { h.LiveBlobs() })
		x, err := st.OpenSearch(mb)
		if err != nil {
			t.Fatal(err)
		}
		phase("reconcile the index with the folders, as at a start", func() {
			live, all := h.LiveBlobs()
			if missing, err := x.Reconcile(live, all); err != nil || len(missing) != 0 {
				t.Fatalf("%d missing, %v", len(missing), err)
			}
		})
		runtime.KeepAlive(h)
	}
}
