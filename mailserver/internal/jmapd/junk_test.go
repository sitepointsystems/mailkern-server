package jmapd

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/training"
)

// The Junk actions over JMAP reach the trainer (M6.2): an Email/set that moves an Email into the Junk mailbox or
// out of it, or adds $junk or $notjunk. A move says more than a keyword set with it; other changes say nothing.
func TestJunkActionsTrain(t *testing.T) {
	ts := newTestServer(t, nil)
	tenants, err := bayes.NewTenants(ts.store, bayes.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	rec := &trace.Memory{}
	trainer := training.New(ts.store, tenants, rec, slog.New(slog.DiscardHandler))
	ts.SetTraining(trainer, rec)
	h := ts.handle(t, mbOne)
	acc := acct(mbOne)
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: x\r\n\r\nwinner\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := emailID(m.Blob)
	junk, inbox, archive := folderOf(t, h, "Junk"), folderOf(t, h, "INBOX"), folderOf(t, h, "Archive")
	update := func(patch string) {
		t.Helper()
		rs := ts.mail(t, `["Email/set",{"accountId":"`+acc+`","update":{"`+id+`":`+patch+`}},"u"]`)
		if u, _ := args(t, rs, 0, "Email/set")["updated"].(map[string]any); len(u) != 1 {
			t.Fatalf("%s: %v", patch, rs)
		}
	}
	update(`{"mailboxIds":{"` + archive + `":true}}`)                    // nothing
	update(`{"keywords/$junk":true,"mailboxIds":{"` + junk + `":true}}`) // spam, by move
	update(`{"keywords/$junk":null,"keywords/$notjunk":true}`)           // ham, by keyword
	update(`{"mailboxIds":{"` + inbox + `":true}}`)                      // ham, by move
	update(`{"keywords/$seen":true}`)                                    // nothing
	update(`{"keywords/$junk":true}`)                                    // spam, by keyword

	var got []string
	for _, e := range rec.Events("") {
		got = append(got, e.Name+"/"+e.Data["via"].(string)+"/"+e.Data["from"].(string)+"/"+e.Data["to"].(string))
		if e.Tenant != mbOne.Tenant || e.Data["protocol"] != "jmap" {
			t.Fatalf("%+v", e)
		}
	}
	want := []string{"flagged_spam/move/archive/junk", "flagged_ham/keyword/junk/junk", "flagged_ham/move/junk/inbox", "flagged_spam/keyword/inbox/inbox"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	// Each API request has a trace of its own.
	evs := rec.Events("")
	if evs[0].TraceID == evs[1].TraceID || evs[0].Seq != 1 {
		t.Fatalf("%+v", evs)
	}
}
