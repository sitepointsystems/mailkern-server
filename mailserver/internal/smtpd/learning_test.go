package smtpd

import (
	"context"
	"slices"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// learningRecipients are policyRecipients whose tenants' learning filters have an opinion, by local part.
type learningRecipients struct {
	policyRecipients
	hits   map[string]string
	tokens int
}

func (l *learningRecipients) BayesHit(_ context.Context, r Path, tokens []bayes.Token) (spam.Hit, bool) {
	l.tokens = len(tokens)
	for _, rule := range spam.BayesRules {
		if rule.Name == l.hits[r.Local] {
			return spam.Hit{Rule: rule.Name, Score: rule.Score}, true
		}
	}
	return spam.Hit{}, false
}

// Each recipient's tenant's learning filter adds its rule to that recipient's score alone (M6.2): the shared
// verdict keeps the shared score and rules, and calls the policies mixed, so no tenant sees another's filter.
func TestTheLearningFilterScoresEachRecipient(t *testing.T) {
	rec := &learningRecipients{hits: map[string]string{"known": "bayes_00", "other": "bayes_99"}}
	del := &fakeDeliverer{readable: true}
	srv, _ := newTestServer(t, nil, rec, del)
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	mem := &trace.Memory{}
	srv.SetTrace(mem)
	sendTo(t, srv, exeMsg, 250) // 5.0: tag for both without the filter
	o := del.envs[0].Spam
	if o == nil || o.Score != 50 || o.Outcome != spam.Tag || !slices.Equal(o.Recipients, []spam.Outcome{spam.Accept, spam.Tag}) ||
		!slices.Equal(o.Learned, []string{"bayes_00", "bayes_99"}) || slices.ContainsFunc(o.Hits, func(h spam.Hit) bool { return h.Rule == "bayes_99" }) {
		t.Fatalf("%+v", o)
	}
	if rec.tokens == 0 {
		t.Fatal("the filter was given no tokens")
	}
	if c := srv.Counters(); c["spam_learned"] != 1 {
		t.Fatalf("%v", c)
	}
	for _, e := range mem.Events("") {
		if e.Name == trace.SpamVerdict && (e.Data["mixed_policies"] != true || e.Data["thresholds"] != nil) {
			t.Fatalf("%+v", e.Data)
		}
	}

	// With no opinion anywhere, nothing changes.
	rec2 := &learningRecipients{}
	del2 := &fakeDeliverer{readable: true}
	srv2, _ := newTestServer(t, nil, rec2, del2)
	_ = srv2.SetSpam(spam.DefaultThresholds)
	sendTo(t, srv2, exeMsg, 250)
	if o := del2.envs[0].Spam; o.Learned != nil || o.Outcome != spam.Tag {
		t.Fatalf("%+v", o)
	}
}

func TestDecideLearned(t *testing.T) {
	res := spam.Result{Score: 45, Hits: []spam.Hit{{Rule: "a", Score: 45}}}
	d := spam.DefaultThresholds
	hit := func(name string) spam.Hit {
		for _, r := range spam.BayesRules {
			if r.Name == name {
				return spam.Hit{Rule: r.Name, Score: r.Score}
			}
		}
		t.Fatal(name)
		return spam.Hit{}
	}
	o := DecideLearned(res, []spam.Thresholds{d, d, d}, nil, []spam.Hit{hit("bayes_60"), {}, hit("bayes_00")})
	if !slices.Equal(o.Recipients, []spam.Outcome{spam.Tag, spam.Accept, spam.Accept}) || o.Outcome != spam.Tag ||
		!slices.Equal(o.Learned, []string{"bayes_60", "", "bayes_00"}) || o.Score != 45 || len(o.Hits) != 1 {
		t.Fatalf("%+v", o)
	}
	// An allowed sender stays accepted whatever the filter says; a learned rule can push a message to reject.
	o = DecideLearned(spam.Result{Score: 140}, []spam.Thresholds{d, d}, []spam.ListVerdict{spam.Allowed}, []spam.Hit{hit("bayes_99"), hit("bayes_99")})
	if !slices.Equal(o.Recipients, []spam.Outcome{spam.Accept, spam.Quarantine}) {
		t.Fatalf("%+v", o)
	}
	if o = DecideLearned(spam.Result{Score: 140}, []spam.Thresholds{d}, nil, []spam.Hit{hit("bayes_99")}); o.Outcome != spam.Reject {
		t.Fatalf("%+v", o)
	}
	if o = DecideLearned(res, []spam.Thresholds{d}, nil, nil); o.Learned != nil {
		t.Fatalf("%+v", o)
	}
}
