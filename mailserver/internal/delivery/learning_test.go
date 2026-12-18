package delivery

import (
	"context"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
)

// A recipient's learning filter rule comes from its own tenant's database, once that has passed its floor; an
// unknown recipient, or Recipients without a filter, have none (M6.2).
func TestRecipientsBayesHit(t *testing.T) {
	e := setup(t)
	r := NewRecipients(directoryStub{e.res}, e.store)
	ctx := context.Background()
	spammy := bayes.Tokenize(bayes.Text{Subject: "winner prize", Bodies: []string{"claim your lottery jackpot now"}})
	if _, ok := r.BayesHit(ctx, rcpt("one@example.com"), spammy); ok {
		t.Fatal("a rule without a filter")
	}
	set := bayes.DefaultSettings
	set.Floor = bayes.Floor{Spam: 20, Ham: 20}
	tenants, err := bayes.NewTenants(e.store, set)
	if err != nil {
		t.Fatal(err)
	}
	r.SetLearning(tenants)
	hammy := bayes.Tokenize(bayes.Text{Subject: "meeting agenda", Bodies: []string{"the project review minutes are attached"}})
	var lessons []bayes.Lesson
	for i := range 20 {
		lessons = append(lessons, bayes.Lesson{Key: bayes.MessageKey(4 * i), Tokens: spammy, Spam: true}, bayes.Lesson{Key: bayes.MessageKey(4*i + 2), Tokens: hammy})
	}
	if _, err := tenants.Teach(one.Tenant, lessons); err != nil {
		t.Fatal(err)
	}
	if h, ok := r.BayesHit(ctx, rcpt("one@example.com"), spammy); !ok || h.Rule != "bayes_99" {
		t.Fatalf("%+v %v", h, ok)
	}
	if h, ok := r.BayesHit(ctx, rcpt("one@example.com"), hammy); !ok || h.Rule != "bayes_00" {
		t.Fatalf("%+v %v", h, ok)
	}
	if _, ok := r.BayesHit(ctx, rcpt("two@example.com"), spammy); ok {
		t.Fatal("another tenant's database scored")
	}
	if _, ok := r.BayesHit(ctx, rcpt("nobody@example.com"), spammy); ok {
		t.Fatal("an unknown recipient scored")
	}
}
