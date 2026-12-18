// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"os"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/searchindex"
)

// The subscriptions view (#1156, S1): a message's row says whether it offers an unsubscribe and who sent it, and an
// index of version 1, made before the row held that, is made anew without counting as damage, so the messages it
// held get the flag when the indexer passes them again.
func TestAnIndexOfAnEarlierVersionIsMadeAnew(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	news := appendText(t, h, h.Inbox(), "From: \"The Shop\" <News@Example.com>\r\nList-Unsubscribe: <https://example.com/leave>\r\n"+
		"Authentication-Results: mx.example.com; dmarc=fail header.from=example.com\r\nSubject: offers\r\n\r\nbuy\r\n")
	plain := appendText(t, h, h.Inbox(), "From: ada@example.com\r\nSubject: hello\r\n\r\nhi\r\n")
	x, err := s.OpenSearch(mbA)
	if err != nil {
		t.Fatal(err)
	}
	live, all := h.LiveBlobs()
	index := func() {
		t.Helper()
		missing, err := x.Reconcile(live, all)
		if err != nil {
			t.Fatal(err)
		}
		for _, blob := range missing {
			if err := x.Index(blob); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows := func() map[string]searchindex.Row {
		t.Helper()
		blobs := []string{news.Blob, plain.Blob}
		f, err := h.Find(nil, blobs)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]searchindex.Row{}
		for i, blob := range blobs {
			if f.Held(i) {
				out[blob] = f.Row(i)
			}
		}
		return out
	}
	index()
	if err := x.Flush(); err != nil {
		t.Fatal(err)
	}
	got := rows()
	want := searchindex.Row{From: "the shop", Subject: "offers", Unsubscribe: true, Sender: "news@example.com", SenderName: "The Shop", FailedChecks: true}
	if got[news.Blob] != want || got[plain.Blob].Unsubscribe || got[plain.Blob].Sender != "" || got[plain.Blob].FailedChecks {
		t.Fatalf("rows %+v", got)
	}

	// the same index as version 1 wrote it
	p, _ := Path(s.root, Loc{Kind: KindSearchManifest, Mailbox: mbA})
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(data), `"version":2`, `"version":1`, 1)
	if old == string(data) {
		t.Fatalf("not version 2: %s", data)
	}
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	missing, err := x.Reconcile(live, all)
	if err != nil || len(missing) != 2 {
		t.Fatalf("%v missing after the upgrade: %v", missing, err)
	}
	if n := s.searchDamage.Load(); n != 0 {
		t.Errorf("an earlier version counted as damage %d times", n)
	}
	for _, blob := range missing {
		if err := x.Index(blob); err != nil {
			t.Fatal(err)
		}
	}
	if got := rows(); got[news.Blob] != want {
		t.Errorf("after the upgrade %+v", got)
	}
	// a version from the future is not this program's: damage, as before
	if err := os.WriteFile(p, []byte(`{"version":3,"segments":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Reconcile(live, all); err != nil {
		t.Fatal(err)
	}
	if n := s.searchDamage.Load(); n != 1 {
		t.Errorf("a later version: damage counted %d times", n)
	}
}
