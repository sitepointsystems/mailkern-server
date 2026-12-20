package smtpd

import (
	"crypto/tls"
	"net"
	"net/netip"
	"slices"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// SetTrace makes the server record the mail trace's events (docs/MAILSERVER.md, section 3; M1.12) into r: the
// connection's under its trace id, each message's under the message's. Recording never waits and never fails
// the session. Call it before the server serves.
func (s *Server) SetTrace(r trace.Recorder) { s.tracer = r }

const (
	maxTraceReason    = 200 // a reply's text in an event
	maxTraceMessageID = 255
	maxTraceDefects   = 32
)

// replyData is a reply as an event's data: the code, the enhanced status and the text without the trace id
// (which the event has).
func replyData(r Reply) map[string]any {
	return map[string]any{"code": r.Code, "status": r.Status, "reason": clean(r.Text, maxTraceReason, true)}
}

// traceRefused records a connection refused before its session: connected, then rejected with why.
func (s *Server) traceRefused(id string, conn net.Conn, remote netip.AddrPort, r Reply, why string) {
	if s.tracer == nil {
		return
	}
	t := trace.Start(s.tracer, id)
	t.Add(trace.Connected, "", "", map[string]any{
		"remote_ip": addrString(remote), "remote_port": remote.Port(), "listener": conn.LocalAddr().String(),
		"submission": s.cfg.Submission, "tls": s.cfg.ImplicitTLS,
	})
	data := replyData(r)
	data["why"] = why
	t.Add(trace.Rejected, "", "", data)
}

// connected is the first event of a connection.
func (s *session) traceConnected() {
	s.ct.Add(trace.Connected, "", "", map[string]any{
		"remote_ip":   addrString(s.remote),
		"remote_port": s.remote.Port(),
		"listener":    s.raw.LocalAddr().String(),
		"submission":  s.cfg.Submission,
		"tls":         s.cfg.ImplicitTLS,
	})
}

func (s *session) traceTLS(st tls.ConnectionState) {
	s.ct.Add(trace.TLS, "", "", map[string]any{
		"version": tls.VersionName(st.Version),
		"cipher":  tls.CipherSuiteName(st.CipherSuite),
		"sni":     clean(st.ServerName, maxDKIMName, false),
	})
}

// traceAuth records a login: the account and its tenant only when it succeeded.
func (s *session) traceAuth(mech, result string, acc Account) {
	data := map[string]any{"mechanism": clean(mech, 20, false), "result": result}
	if acc.APIKey != "" {
		data["api_key"] = acc.APIKey
	}
	s.ct.Add(trace.Auth, acc.Tenant, acc.Address, data)
}

// traceRcpt records the reply to the RCPT command being answered, when one is.
func (s *session) traceRcpt(r Reply) {
	if s.rcptTrace == nil {
		s.rcptWhy = ""
		return
	}
	t, address, why := s.rcptTrace, s.rcptAddress, s.rcptWhy
	s.rcptTrace, s.rcptAddress, s.rcptWhy = nil, "", ""
	data := replyData(r)
	if why != "" {
		data["why"] = why
	}
	t.Add(trace.Rcpt, "", address, data)
}

// traceResult records how a message ended: accepted with 250, rejected otherwise.
func traceResult(t *trace.Trace, r Reply) { traceResultWhy(t, r, "") }

// traceResultWhy is traceResult with why a refusal was given, when the reply alone does not say it.
func traceResultWhy(t *trace.Trace, r Reply, why string) {
	name := trace.Rejected
	if r.Code == 250 {
		name = trace.Accepted
	}
	data := replyData(r)
	if why != "" && r.Code != 250 {
		data["why"] = why
	}
	t.Add(name, "", "", data)
}

func traceDKIM(t *trace.Trace, o *DKIMOutcome) {
	sigs := make([]map[string]any, 0, len(o.Results))
	for _, r := range o.Results {
		sigs = append(sigs, map[string]any{"domain": r.Domain, "selector": r.Selector, "algorithm": r.Algorithm, "result": r.Status, "reason": r.Reason})
	}
	t.Add(trace.DKIM, "", "", map[string]any{"signatures": sigs})
}

// publishedData is a DMARC record's policy tags as an event's data (M5.6), for the aggregate reports the control
// plane sends: p, sp and np ("" when absent), adkim and aspf ("r" or "s"), and t (testing). Never rua or ruf:
// those are addresses, which an event's data does not hold; the control plane looks them up when it sends.
func publishedData(p *dmarc.Record) map[string]any {
	return map[string]any{
		"p": string(p.P), "sp": string(p.SP), "np": string(p.NP),
		"adkim": string(rune(p.ADKIM)), "aspf": string(rune(p.ASPF)), "t": p.Testing,
	}
}

func traceDMARC(t *trace.Trace, o *DMARCOutcome) {
	results := make([]map[string]any, 0, len(o.Results))
	for _, r := range o.Results {
		res := map[string]any{
			"result": string(r.Result), "from_domain": r.Author, "policy_domain": r.PolicyDomain, "org_domain": r.OrgDomain,
			"policy": string(r.Policy), "disposition": string(r.Disposition), "spf_aligned": r.SPFAligned, "dkim_aligned": r.DKIMAligned,
			"reason": r.Reason,
		}
		if r.Published != nil {
			res["published"] = publishedData(r.Published)
		}
		results = append(results, res)
	}
	t.Add(trace.DMARC, "", "", map[string]any{"results": results, "lookups": o.Lookups})
}

// traceVerdict records the verdict, with what the parse found: the Message-ID, the number of header fields and
// the names of the defects.
func traceVerdict(t *trace.Trace, m *mimeparse.Message, o *SpamOutcome, policies []spam.Thresholds) {
	rules := make([]map[string]any, 0, len(o.Hits))
	for _, h := range o.Hits {
		rules = append(rules, map[string]any{"rule": h.Rule, "score": h.Score.String()})
	}
	defects := []string{}
	for _, d := range m.Defects {
		if !slices.Contains(defects, d.Name) && len(defects) < maxTraceDefects {
			defects = append(defects, clean(d.Name, 64, false))
		}
	}
	data := map[string]any{
		"score": o.Score.String(), "rules": rules, "outcome": string(o.Outcome),
		"header_fields": len(m.Fields), "defects": defects,
	}
	// The thresholds when every recipient has the same policy. Recipients of tenants with different policies are
	// "mixed": each copy's own outcome is on its stored or quarantined event (M1.11 part 2), as this event goes
	// to every tenant the message reached and must not tell one tenant another's policy.
	// A list that decided for a recipient (M1.11 part 3) makes them mixed too: no tenant learns another's lists.
	// So does a learning filter's rule (M6.2): it is the tenant's own, on its copy's stored or quarantined event.
	if len(policies) > 0 && !o.Listed && o.Learned == nil && !slices.ContainsFunc(policies, func(p spam.Thresholds) bool { return p != policies[0] }) {
		th := policies[0]
		data["thresholds"] = map[string]string{"tag": threshold(th.Tag), "quarantine": threshold(th.Quarantine), "reject": threshold(th.Reject)}
	} else {
		data["mixed_policies"] = true
	}
	if id := m.MessageID; id != nil && id.Valid {
		data["message_id"] = clean(id.ID, maxTraceMessageID, false)
	}
	t.Add(trace.SpamVerdict, "", "", data)
}
