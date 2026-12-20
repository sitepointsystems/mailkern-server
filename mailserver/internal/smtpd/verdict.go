package smtpd

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

// Contents is a Delivery that gives back what was written to it, for the verdict to read; the spool's does.
// The reader is valid until the closer is closed.
type Contents interface {
	Contents() (io.ReaderAt, int64, io.Closer, error)
}

// SpamOutcome is the verdict on a message (stage 12): its score, the rules that fired and the outcome.
type SpamOutcome struct {
	spam.Result
	// Outcome is the message's: reject when every recipient's policy rejects it (then nothing is stored), else
	// the strictest outcome a recipient gets.
	Outcome spam.Outcome
	// Recipients is each recipient's outcome, in the order of Envelope.Recipients (M1.11 part 2): accept, tag or
	// quarantine; a recipient whose policy rejects a message that others take gets quarantine. Nil when the
	// message is rejected.
	Recipients []spam.Outcome
	// Listed is set when an allow or block list decided for a recipient (M1.11 part 3): the trace then calls the
	// policies mixed, as the shared verdict must not tell a tenant another's lists.
	Listed bool
	// Learned is the learning filter's rule for each recipient, in the order of Envelope.Recipients, "" for none
	// (M6.2): its tenant's database's opinion, added to Score for that recipient alone. Nil when no recipient has
	// one. Result's Score and Hits stay the shared ones, without it.
	Learned []string
}

// LearningFilter gives a recipient's learning filter rule (M6.2): the rule its tenant's database fires for the
// message's tokens, if any (spam.BayesHit). The server's Recipients may implement it.
type LearningFilter interface {
	BayesHit(ctx context.Context, recipient Path, tokens []bayes.Token) (spam.Hit, bool)
}

// learnedFor gives each recipient's learning filter rule, or nil when the Recipients have no filter or no
// recipient's tenant has an opinion. The tokens are taken once, as the trainer takes them (package training).
func (srv *Server) learnedFor(ctx context.Context, env *Envelope, in spam.Input) []spam.Hit {
	f, ok := srv.recipients.(LearningFilter)
	if !ok {
		return nil
	}
	text, err := spam.BayesText(in)
	if err != nil {
		return nil
	}
	tokens := bayes.Tokenize(text)
	out := make([]spam.Hit, len(env.Recipients))
	found := false
	for i, r := range env.Recipients {
		if h, ok := f.BayesHit(ctx, r, tokens); ok {
			out[i], found = h, true
		}
	}
	if !found {
		return nil
	}
	return out
}

// SpamPolicies gives a recipient's spam thresholds: its tenant's policy (M1.11 part 2). The server's Recipients
// may implement it; false (unknown now, or the control plane away) uses the thresholds of SetSpam.
type SpamPolicies interface {
	SpamPolicy(ctx context.Context, recipient Path) (spam.Thresholds, bool)
}

// SetSpam makes a port 25 server judge every message at the end of DATA (stages 6, 9, 10 and 12; M1.11), with
// these thresholds for each recipient whose tenant's policy is not known (SpamPolicies). The message as spooled is parsed
// strictly: one beyond mimeparse's limits is refused with 554 5.6.0. The rules and GTUBE score it, and the
// outcome is accept (Inbox), tag (Junk) or quarantine, which go with the envelope, or reject, refused with
// 550 5.7.1 so nothing is stored and no bounce is ever sent by us. Call it before the server serves.
func (s *Server) SetSpam(t spam.Thresholds) error {
	if err := t.Validate(); err != nil {
		return err
	}
	s.spam = &t
	return nil
}

var replySpam = Reply{550, "5.7.1", "Message refused as spam"}

// verdictGate judges the message when it is complete, around the Delivery that keeps it (the spool), so it
// reads exactly what will be stored: after the header filter has passed everything on, and after the checks
// of SPF, DKIM and DMARC have put their results into the envelope.
type verdictGate struct {
	d   Delivery
	s   *session
	env *Envelope
}

func (g *verdictGate) Write(p []byte) (int, error) { return g.d.Write(p) }
func (g *verdictGate) Abort()                      { g.d.Abort() }

func (g *verdictGate) Commit(ctx context.Context) error {
	c, ok := g.d.(Contents)
	if !ok {
		return g.d.Commit(ctx) // a Delivery that cannot be read back is not judged
	}
	if refuse := g.judge(ctx, c); refuse != nil {
		g.d.Abort()
		return refuse
	}
	return g.d.Commit(ctx)
}

// judge parses the message, has it scanned for viruses (virus.go) and scores it, and returns the refusal when it is
// not to be stored.
func (g *verdictGate) judge(ctx context.Context, c Contents) error {
	s, env := g.s, g.env
	r, size, closer, err := c.Contents()
	if err != nil {
		return err
	}
	defer closer.Close()
	m, err := mimeparse.Parse(r, size, mimeparse.DefaultLimits())
	var refusal *mimeparse.Refusal
	if errors.As(err, &refusal) {
		s.srv.counts.add("parse_refused")
		s.log.Info("smtp verdict", "message_trace_id", env.TraceID, "outcome", "refused", "reason", refusal.Name)
		return Reply{mimeparse.RefusalCode, mimeparse.RefusalStatus, "The message is beyond our limits (" + refusal.Name + ")"}
	}
	if err != nil {
		return err
	}
	if refuse := g.scan(ctx, r, size, m); refuse != nil {
		return refuse
	}
	in := spam.Input{Message: m, File: r, Now: time.Now(), NullSender: env.From.Null, Recipients: len(env.Recipients)}
	// the connect-time checks (#1554): a temperror, or reverse DNS under the log policy, is "" and never scores
	in.RDNS = s.rdnsScored()
	helo := s.heloFacts(env.Helo)
	in.HeloOurName, in.HeloNotFQDN = helo.ourName, helo.notFQDN()
	in.Extra = s.dnsblVerdict().Hits
	if env.SPF != nil {
		in.SPF = string(env.SPF.Result)
	}
	if env.DMARC != nil {
		in.DMARCChecked, in.DMARCNone = true, true
		for _, o := range env.DMARC.Results {
			if o.Result != dmarc.None {
				in.DMARCNone = false
			}
			if o.Disposition == dmarc.PolicyQuarantine {
				in.DMARCQuarantine = true
			}
		}
	}
	res, err := spam.Evaluate(in)
	if err != nil {
		return err
	}
	policies := make([]spam.Thresholds, len(env.Recipients))
	listed := make([]spam.ListVerdict, len(env.Recipients))
	senders := messageSenders(env, m)
	for i, r := range env.Recipients {
		policies[i] = s.srv.policyFor(ctx, r)
		listed[i] = s.srv.listsFor(ctx, r).Verdict(senders)
	}
	learned := s.srv.learnedFor(ctx, env, in)
	env.Spam = DecideLearned(res, policies, listed, learned)
	if learned != nil {
		s.srv.counts.add("spam_learned")
	}
	outcome := env.Spam.Outcome
	traceVerdict(env.events, m, env.Spam, policies)
	names := make([]string, 0, len(res.Hits))
	for _, h := range res.Hits {
		names = append(names, h.Rule)
	}
	s.srv.counts.add("spam_" + string(outcome))
	if outcome != spam.Reject && slices.Contains(env.Spam.Recipients, spam.Quarantine) && slices.ContainsFunc(policies, func(t spam.Thresholds) bool { return t.Decide(res.Score) == spam.Reject }) {
		s.srv.counts.add("spam_reject_as_quarantine")
	}
	s.log.Info("smtp verdict", "message_trace_id", env.TraceID, "outcome", string(outcome), "score", res.Score.String(),
		"rules", strings.Join(names, ","), "recipients", len(env.Recipients), "policies", policySummary(policies))
	if outcome == spam.Reject {
		if !slices.ContainsFunc(listed, func(v spam.ListVerdict) bool { return v != spam.Blocked }) {
			s.srv.counts.add("sender_blocked")
			return replyBlocked
		}
		return replySpam
	}
	return nil
}

var replyBlocked = Reply{550, "5.7.1", "Message refused: the sender is blocked by the recipient"}

// SenderLists gives a recipient's allow and block lists (M1.11 part 3): its mailbox's and its tenant's. The
// server's Recipients may implement it; false (unknown now, or the control plane away) is no lists.
type SenderLists interface {
	SenderLists(ctx context.Context, recipient Path) (spam.Lists, bool)
}

// listsFor is a recipient's lists when the Recipients know them, else none.
func (srv *Server) listsFor(ctx context.Context, r Path) spam.Lists {
	if l, ok := srv.recipients.(SenderLists); ok {
		if lists, ok := l.SenderLists(ctx, r); ok && spam.CheckLists(lists) == nil {
			return lists
		}
	}
	return spam.Lists{}
}

// maxListSenders is the most senders the lists are asked about: the envelope sender and From's first addresses.
const maxListSenders = 1 + 8

// messageSenders are the addresses the lists judge: the envelope sender (none for the null sender) and the
// addresses of the From field. DMARC has already refused a From whose domain says reject and failed.
func messageSenders(env *Envelope, m *mimeparse.Message) []string {
	var out []string
	if !env.From.Null && env.From.Domain != "" && !env.From.Literal {
		out = append(out, env.From.Local+"@"+env.From.Domain)
	}
	if m.From != nil && m.FromFields == 1 && !m.From.Malformed {
		for _, a := range m.From.Addresses {
			if len(out) >= maxListSenders {
				break
			}
			if strings.Count(a.Addr, "@") == 1 && len(a.Addr) <= spam.MaxListEntry {
				out = append(out, a.Addr)
			}
		}
	}
	return out
}

// policyFor is a recipient's thresholds: its tenant's policy when the Recipients know it, else SetSpam's.
func (srv *Server) policyFor(ctx context.Context, r Path) spam.Thresholds {
	if p, ok := srv.recipients.(SpamPolicies); ok {
		if t, ok := p.SpamPolicy(ctx, r); ok && t.Validate() == nil {
			return t
		}
	}
	return *srv.spam
}

// Decide is the verdict for recipients with their own policies (docs/MAILSERVER.md section 4, "Several recipients
// with different policies"): SMTP has one answer for all of them, so the message is rejected only when every
// recipient's policy rejects it. Otherwise it is taken, and a recipient whose policy rejects gets it in quarantine.
// The message's outcome is then the strictest one a recipient gets.
func Decide(res spam.Result, policies []spam.Thresholds) *SpamOutcome {
	return DecideListed(res, policies, nil)
}

// DecideListed is Decide with each recipient's list verdict (M1.11 part 3; nil or a short slice is unlisted): a
// blocked recipient counts as one whose policy rejects, an allowed one is accepted unless GTUBE fired.
func DecideListed(res spam.Result, policies []spam.Thresholds, listed []spam.ListVerdict) *SpamOutcome {
	return DecideLearned(res, policies, listed, nil)
}

// DecideLearned is DecideListed with each recipient's learning filter rule (M6.2; nil, a short slice or a Hit
// without a Rule is none): a recipient's outcome comes from the shared score plus its own rule's.
func DecideLearned(res spam.Result, policies []spam.Thresholds, listed []spam.ListVerdict, learned []spam.Hit) *SpamOutcome {
	o := &SpamOutcome{Result: res, Outcome: spam.Reject}
	outs := make([]spam.Outcome, len(policies))
	all := len(policies) > 0
	for i, t := range policies {
		v := spam.Unlisted
		if i < len(listed) {
			v = listed[i]
		}
		own := res
		if i < len(learned) && learned[i].Rule != "" {
			if o.Learned == nil {
				o.Learned = make([]string, len(policies))
			}
			o.Learned[i] = learned[i].Rule
			own.Score += learned[i].Score
			own.Hits = append(slices.Clip(res.Hits), learned[i])
		}
		outs[i] = t.DecideListed(own, v)
		if v != spam.Unlisted {
			o.Listed = true
		}
		if outs[i] != spam.Reject {
			all = false
		}
	}
	if all {
		return o
	}
	rank := map[spam.Outcome]int{spam.Accept: 0, spam.Tag: 1, spam.Quarantine: 2}
	o.Outcome = spam.Accept
	for i := range outs {
		if outs[i] == spam.Reject {
			outs[i] = spam.Quarantine
		}
		if rank[outs[i]] > rank[o.Outcome] {
			o.Outcome = outs[i]
		}
	}
	o.Recipients = outs
	return o
}

// policySummary names the policies in a log line: one, or "mixed" when the recipients' differ.
func policySummary(policies []spam.Thresholds) string {
	if len(policies) == 0 || slices.ContainsFunc(policies, func(t spam.Thresholds) bool { return t != policies[0] }) {
		return "mixed"
	}
	t := policies[0]
	return threshold(t.Tag) + "/" + threshold(t.Quarantine) + "/" + threshold(t.Reject)
}

func threshold(t spam.Score) string {
	if t == spam.Off {
		return "off"
	}
	return t.String()
}
