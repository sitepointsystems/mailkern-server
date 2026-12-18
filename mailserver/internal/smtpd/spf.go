package smtpd

import (
	"context"
	"net/netip"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spf"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// SPFChecker checks SPF for a transaction on port 25 (docs/MAILSERVER.md section 4, stage 4; M1.8): the client's
// address against the MAIL FROM domain, or the HELO name for the null sender. spf.Checker is one.
type SPFChecker interface {
	Check(ctx context.Context, ip netip.Addr, helo, mailFrom string) spf.Outcome
}

// SetSPF makes a port 25 server check SPF at MAIL FROM. The outcome goes with the envelope (Envelope.SPF), the
// delivery writes it as Received-SPF and Authentication-Results, and every Authentication-Results field the
// sender wrote under our name is removed, as on submission. No result refuses mail here: rejecting on SPF is a
// tenant policy that comes with the verdict (stage 12), off by default. Submission servers do not check SPF.
// Call it before the server serves.
func (s *Server) SetSPF(c SPFChecker) { s.spf = c }

// checkSPF runs the check for the transaction MAIL just started, when there is a checker and a client address.
func (s *session) checkSPF(from Path) {
	if s.srv.spf == nil || s.cfg.Submission || !s.remote.Addr().IsValid() {
		return
	}
	mailFrom := ""
	if !from.Null {
		mailFrom = from.Address()
	}
	o := s.srv.spf.Check(s.ctx, s.remote.Addr(), s.helo, mailFrom)
	s.env.SPF = &o
	s.srv.counts.add("spf_" + string(o.Result))
	s.env.events.Add(trace.SPF, "", "", map[string]any{"result": string(o.Result), "identity": o.Identity, "domain": o.Domain,
		"mechanism": o.Mechanism, "lookups": o.Lookups, "void_lookups": o.VoidLookups})
	s.log.Info("smtp spf", "message_trace_id", s.env.TraceID, "result", string(o.Result), "identity", o.Identity, "domain", o.Domain,
		"mechanism", o.Mechanism, "lookups", o.Lookups, "void_lookups", o.VoidLookups)
}
