package imapd

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/training"
)

// The Junk actions over IMAP reach the trainer (M6.2): MOVE and COPY into Junk, MOVE out of it, STORE of $Junk
// and $NotJunk. Moves between other folders, into Trash out of Junk, and a keyword the message has already say
// nothing.
func TestJunkActionsTrain(t *testing.T) {
	srv := newTestServer(t, nil)
	srv.deliverRaw(t, "INBOX", plainMessage, dayOne, 0, nil)
	srv.deliverRaw(t, "INBOX", mixedMessage, dayTwo, 0, nil)
	srv.deliverRaw(t, "INBOX", plainMessage, dayTwo, 0, nil)
	tenants, err := bayes.NewTenants(srv.store, bayes.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	rec := &trace.Memory{}
	trainer := training.New(srv.store, tenants, rec, slog.New(slog.DiscardHandler))
	srv.SetTraining(trainer, rec)
	c := loggedIn(t, srv)
	c.fullOK("SELECT INBOX")
	c.fullOK("MOVE 1 Junk")                   // spam, by move
	c.fullOK("COPY 1 Archive")                // nothing
	c.fullOK("STORE 1 +FLAGS ($Junk)")        // spam, by keyword
	c.fullOK("STORE 1 +FLAGS.SILENT ($Junk)") // already: nothing
	c.fullOK("STORE 2 FLAGS ($NotJunk)")      // ham, by keyword
	c.fullOK("SELECT Junk")
	c.fullOK("COPY 1 INBOX") // ham, by copy
	c.fullOK("MOVE 1 Trash") // deleting spam: nothing
	c.fullOK("SELECT Archive")
	c.fullOK("COPY 1 Junk") // spam, by copy

	evs := rec.Events("")
	var got []string
	for _, e := range evs {
		got = append(got, e.Name+"/"+e.Data["via"].(string)+"/"+e.Data["from"].(string)+"/"+e.Data["to"].(string))
		if e.Tenant != tenantStore || e.Data["protocol"] != "imap" || e.Data["mailbox"] != mailboxOne {
			t.Fatalf("%+v", e)
		}
	}
	want := []string{
		"flagged_spam/move/inbox/junk",
		"flagged_spam/keyword/inbox/inbox",
		"flagged_ham/keyword/inbox/inbox",
		"flagged_ham/copy/junk/inbox",
		"flagged_spam/copy/archive/junk",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	// The test messages carry no Received field of ours: the events are the connection's, numbered from 1.
	for i, e := range evs {
		if e.TraceID != evs[0].TraceID || e.Seq != uint32(i+1) {
			t.Fatalf("%+v", e)
		}
	}
	if c := trainer.Counts(); c.Signals != 5 {
		t.Fatalf("%+v", c)
	}
}
