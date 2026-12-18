package smtpd

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

// listRecipients are fakeRecipients with allow and block lists (M1.11 part 3), by local part.
type listRecipients struct {
	fakeRecipients
	lists map[string]spam.Lists
}

func (l *listRecipients) SenderLists(_ context.Context, r Path) (spam.Lists, bool) {
	v, ok := l.lists[r.Local]
	return v, ok
}

func listServer(t *testing.T, lists map[string]spam.Lists) (*Server, *fakeDeliverer) {
	t.Helper()
	del := &fakeDeliverer{readable: true}
	srv, _ := newTestServer(t, nil, &listRecipients{lists: lists}, del)
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	return srv, del
}

func parseMsg(t *testing.T, msg string) *mimeparse.Message {
	t.Helper()
	m, err := mimeparse.Parse(strings.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func allowList(entries ...string) spam.Lists {
	return spam.Lists{Tenant: spam.List{Allow: entries, Block: []string{}}}
}

func TestAnAllowedSenderIsAcceptedWhateverItsScore(t *testing.T) {
	srv, del := listServer(t, map[string]spam.Lists{"known": allowList("sender.example")})
	sendData(t, srv, exeMsg, 250)
	if o := del.envs[0].Spam; o == nil || o.Score != 50 || o.Outcome != spam.Accept || !o.Listed {
		t.Fatalf("%+v", o)
	}
}

func TestGTUBEStillAppliesToAnAllowedSender(t *testing.T) {
	srv, del := listServer(t, map[string]spam.Lists{"known": allowList("a@sender.example")})
	sendData(t, srv, strings.Replace(hamMsg, "Hi.", gtube, 1), 550, "5.7.1", "Message refused as spam")
	if _, committed, aborted := del.counts(); committed != 0 || aborted != 1 {
		t.Fatalf("committed %d aborted %d", committed, aborted)
	}
}

func TestDMARCRejectStillAppliesToAnAllowedSender(t *testing.T) {
	del := &fakeDeliverer{readable: true}
	srv, _ := newTestServer(t, nil, &listRecipients{lists: map[string]spam.Lists{"known": allowList("bank.example")}}, del)
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	srv.SetDKIM(&fakeDKIM{})
	srv.SetDMARC(&fakeDMARC{disposition: dmarc.PolicyReject})
	sendData(t, srv, "From: ceo@bank.example\r\nSubject: x\r\n\r\nPay.\r\n", 550, "5.7.1", "DMARC policy of bank.example")
	if _, committed, _ := del.counts(); committed != 0 {
		t.Fatal("stored")
	}
}

func TestABlockedSenderIsRefused(t *testing.T) {
	block := spam.Lists{Mailbox: spam.List{Allow: []string{}, Block: []string{"news@sender.example"}}, Tenant: spam.List{Allow: []string{"sender.example"}, Block: []string{}}}
	srv, del := listServer(t, map[string]spam.Lists{"known": block})
	// the From field names the blocked address; the mailbox's block wins over the tenant's allow
	sendData(t, srv, hamMsg, 550, "5.7.1", "blocked by the recipient")
	if _, committed, aborted := del.counts(); committed != 0 || aborted != 1 {
		t.Fatalf("committed %d aborted %d", committed, aborted)
	}
	if c := srv.Counters(); c["sender_blocked"] != 1 {
		t.Fatalf("%v", c)
	}
}

func TestABlockForOneRecipientQuarantinesItsCopyOnly(t *testing.T) {
	block := spam.Lists{Tenant: spam.List{Allow: []string{}, Block: []string{"sender.example"}}}
	srv, del := listServer(t, map[string]spam.Lists{"other": block})
	sendTo(t, srv, hamMsg, 250)
	o := del.envs[0].Spam
	if o == nil || o.Outcome != spam.Quarantine || !slices.Equal(o.Recipients, []spam.Outcome{spam.Accept, spam.Quarantine}) || !o.Listed {
		t.Fatalf("%+v", o)
	}
}

func TestMessageSenders(t *testing.T) {
	env := &Envelope{From: Path{Local: "Bounce", Domain: "mail.example"}}
	m := parseMsg(t, "From: A <a@one.example>, b@two.example\r\n\r\nx\r\n")
	if got := messageSenders(env, m); !slices.Equal(got, []string{"Bounce@mail.example", "a@one.example", "b@two.example"}) {
		t.Fatalf("%v", got)
	}
	if got := messageSenders(&Envelope{From: Path{Null: true}}, parseMsg(t, "Subject: none\r\n\r\nx\r\n")); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if v := allowList("mail.example").Verdict(messageSenders(env, m)); v != spam.Allowed {
		t.Fatalf("case: %q", v)
	}
}
