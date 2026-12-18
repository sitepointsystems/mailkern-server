package smtpd

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dkim"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spf"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// DMARCChecker evaluates DMARC for a message's author domains (stage 8; M1.10). dmarc.Checker is one.
type DMARCChecker interface {
	Check(ctx context.Context, authors []string, ids dmarc.Identifiers) ([]dmarc.Outcome, int)
}

// DMARCOutcome is the evaluation of each author domain of a message.
type DMARCOutcome struct {
	Results []dmarc.Outcome
	Lookups int
}

// SetDMARC makes a port 25 server evaluate DMARC at the end of DATA, once SPF and DKIM have their results; it
// needs SetDKIM. A From field must then be readable: one From field with 1 to dmarc.MaxAuthors domains, in a
// header section within mimeparse's limits, or the message is refused with 554 5.6.0, since an author a reader
// may see but we cannot read could be forged unchecked. A message without a From field shows no author; it is
// recorded as permerror and taken. A fail under a domain's reject policy is refused
// with 550 5.7.1 and nothing is stored; quarantine is recorded for the verdict (M1.11), which also brings the
// tenant's own policy. Call it before the server serves.
func (s *Server) SetDMARC(c DMARCChecker) { s.dmarc = c }

var (
	replyNoFrom       = Reply{554, "5.6.0", "The From field must be one field with readable addresses"}
	replyManyAuthors  = Reply{554, "5.6.0", "The From field names too many domains"}
	replyHeaderTooBig = Reply{554, "5.6.0", "The header section is beyond our limits"}
)

// authors reads the author domains from a header section (its fields, without the blank line that ends them),
// or says how the message is refused.
func authors(header []byte, over bool) ([]string, *Reply) {
	if over {
		return nil, &replyHeaderTooBig
	}
	h, _, err := mimeparse.ParseHeaders(bytes.NewReader(header), mimeparse.Range{Start: 0, End: int64(len(header))}, mimeparse.DefaultLimits())
	var refusal *mimeparse.Refusal
	switch {
	case errors.As(err, &refusal):
		return nil, &replyHeaderTooBig
	case err != nil:
		return nil, &replyNoFrom
	case h.FromFields == 0:
		return nil, nil // no author shown, so none to forge: recorded as a permerror
	case h.FromFields != 1, h.From == nil, h.From.Malformed, len(h.From.Addresses) == 0:
		return nil, &replyNoFrom
	}
	var out []string
	seen := map[string]bool{}
	for _, a := range h.From.Addresses {
		at := strings.LastIndexByte(a.Addr, '@')
		if at < 0 {
			return nil, &replyNoFrom
		}
		d := dnsq.Name(a.Addr[at+1:])
		if d == "" {
			return nil, &replyNoFrom
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	if len(out) > dmarc.MaxAuthors {
		return nil, &replyManyAuthors
	}
	return out, nil
}

// identifiers are what SPF (the MAIL FROM identity) and DKIM authenticated.
func identifiers(env *Envelope) dmarc.Identifiers {
	var ids dmarc.Identifiers
	if env.SPF != nil && env.SPF.Result == spf.Pass && env.SPF.Identity == "mailfrom" {
		ids.SPFDomain = env.SPF.Domain
	}
	if env.DKIM != nil {
		for _, r := range env.DKIM.Results {
			if r.Status == dkim.Pass {
				ids.DKIMDomains = append(ids.DKIMDomains, r.Domain)
			}
		}
	}
	return ids
}

// checkDMARC evaluates DMARC for the message the tee has seen and puts the outcome into the envelope. It returns
// the refusal when the message is not to be stored.
func (t *dkimTee) checkDMARC(ctx context.Context) *Reply {
	s := t.s
	list, refuse := authors(t.hdr.Bytes(), t.hdrOver)
	if refuse != nil {
		s.srv.counts.add("dmarc_unreadable")
		s.log.Info("smtp dmarc", "message_trace_id", t.env.TraceID, "result", "refused", "reason", refuse.Text)
		t.env.events.Add(trace.DMARC, "", "", map[string]any{"results": []any{}, "refused": clean(refuse.Text, maxTraceReason, true)})
		return refuse
	}
	var results []dmarc.Outcome
	lookups := 0
	if len(list) == 0 {
		results = []dmarc.Outcome{{Result: dmarc.PermError, Policy: dmarc.PolicyNone, Disposition: dmarc.PolicyNone, Reason: "no From field"}}
	} else {
		results, lookups = s.srv.dmarc.Check(ctx, list, identifiers(t.env))
	}
	for i := range results {
		// a From domain in UTF-8 or with odd bytes is no domain name to DMARC (permerror); kept printable
		results[i].Author = clean(results[i].Author, maxDKIMName, false)
		results[i].PolicyDomain = clean(results[i].PolicyDomain, maxDKIMName, false)
		results[i].OrgDomain = clean(results[i].OrgDomain, maxDKIMName, false)
		results[i].Reason = clean(results[i].Reason, maxDKIMReason, true)
	}
	t.env.DMARC = &DMARCOutcome{Results: results, Lookups: lookups}
	traceDMARC(t.env.events, t.env.DMARC)
	var reject *dmarc.Outcome
	for i, o := range results {
		s.srv.counts.add("dmarc_" + string(o.Result))
		s.log.Info("smtp dmarc", "message_trace_id", t.env.TraceID, "result", string(o.Result), "from_domain", o.Author,
			"policy_domain", o.PolicyDomain, "org_domain", o.OrgDomain, "policy", string(o.Policy), "disposition", string(o.Disposition),
			"spf_aligned", o.SPFAligned, "dkim_aligned", o.DKIMAligned, "lookups", lookups)
		if o.Disposition == dmarc.PolicyReject && reject == nil {
			reject = &results[i]
		}
	}
	if reject != nil {
		s.srv.counts.add("dmarc_rejected")
		return &Reply{550, "5.7.1", "Rejected by the DMARC policy of " + reject.Author}
	}
	return nil
}
