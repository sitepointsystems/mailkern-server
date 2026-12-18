package smtpd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dkim"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// DKIMTimeout bounds the key lookups of one message after its end of DATA (docs/MAILSERVER.md, section 4, the
// DNS work per message). A lookup still waiting then ends with temperror.
const DKIMTimeout = 15 * time.Second

var dkimTimeout = DKIMTimeout // the tests shorten it

// Limits on what a DKIM result may carry into the envelope; longer values are cut.
const (
	maxDKIMReason    = 200
	maxDKIMName      = 255
	maxDKIMAlgorithm = 32
)

// DKIMVerifier checks the DKIM signatures of a message read from msg (stage 7; M1.9). DKIMWithDNS is one.
type DKIMVerifier interface {
	Verify(ctx context.Context, msg io.Reader) ([]dkim.Result, error)
}

// DKIMOutcome is what the check found: one result per signature checked, none when the message has no
// signature.
type DKIMOutcome struct {
	Results []dkim.Result
}

// DKIMWithDNS verifies with the keys DNS publishes (dkim.Verify): a name without a record is no key, any other
// DNS failure a temperror.
type DKIMWithDNS struct {
	DNS dnsq.Resolver
	Now func() time.Time // x= expiry; time.Now when nil
}

// Verify implements DKIMVerifier.
func (v DKIMWithDNS) Verify(ctx context.Context, msg io.Reader) ([]dkim.Result, error) {
	now := time.Now()
	if v.Now != nil {
		now = v.Now()
	}
	return dkim.Verify(ctx, msg, func(ctx context.Context, name string) ([]string, error) {
		txt, err := v.DNS.TXT(ctx, name)
		switch {
		case errors.Is(err, dnsq.ErrNotFound):
			return nil, nil
		case err != nil:
			return nil, &dkim.TempLookupError{Err: err}
		}
		return txt, nil
	}, now)
}

// SetDKIM makes a port 25 server verify the DKIM signatures of every message as it arrives. The results go
// with the envelope (Envelope.DKIM), the delivery writes them into Authentication-Results, and every
// Authentication-Results field the sender wrote under our name is removed. No result refuses mail here: DMARC
// and the verdict decide (stages 8 and 12). Submission servers do not verify. Call it before the server serves.
func (s *Server) SetDKIM(v DKIMVerifier) { s.dkim = v }

// dkimTee passes the message on to the Delivery and, as it goes, to the verifier, which reads it from a pipe
// in its own goroutine. The verifier reads to the end of the message before it looks up a key, so a write
// never waits on DNS; whatever it does not read is drained, so a write never waits forever.
type dkimTee struct {
	d      Delivery
	s      *session
	env    *Envelope
	pw     *io.PipeWriter
	cancel context.CancelFunc
	done   chan struct{}
	broken bool // the pipe failed: the verifier has stopped reading

	results []dkim.Result
	err     error

	// The header section, kept for DMARC's From field (SetDMARC): its fields without the blank line, at most
	// the parser's MaxHeaderBytes.
	hdr     bytes.Buffer
	hdrDone bool
	hdrOver bool
}

// keepHeader keeps the bytes of the header section until its blank line.
func (t *dkimTee) keepHeader(p []byte) {
	if t.hdr.Len() == 0 && bytes.HasPrefix(p, crlf) {
		t.hdrDone = true // no header section at all
		return
	}
	from := max(t.hdr.Len()-3, 0)
	t.hdr.Write(p)
	b := t.hdr.Bytes()
	if i := bytes.Index(b[from:], []byte("\r\n\r\n")); i >= 0 {
		t.hdr.Truncate(from + i + 2)
		t.hdrDone = true
	}
	if t.hdr.Len() > mimeparse.DefaultLimits().MaxHeaderBytes {
		t.hdr = bytes.Buffer{}
		t.hdrDone, t.hdrOver = true, true
	}
}

func (s *session) newDKIMTee(d Delivery, env *Envelope) *dkimTee {
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(s.ctx)
	t := &dkimTee{d: d, s: s, env: env, pw: pw, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(t.done)
		t.results, t.err = s.srv.dkim.Verify(ctx, pr)
		_, _ = io.Copy(io.Discard, pr)
		_ = pr.Close()
	}()
	return t
}

func (t *dkimTee) Write(p []byte) (int, error) {
	n, err := t.d.Write(p)
	if err != nil {
		return n, err
	}
	if t.s.srv.dmarc != nil && !t.hdrDone {
		t.keepHeader(p)
	}
	if !t.broken {
		if _, err := t.pw.Write(p); err != nil {
			t.broken = true
		}
	}
	return n, nil
}

// Commit ends the message for the verifier, waits for its results, at most DKIMTimeout, puts them into the
// envelope and commits the Delivery.
func (t *dkimTee) Commit(ctx context.Context) error {
	_ = t.pw.Close()
	timer := time.NewTimer(dkimTimeout)
	select {
	case <-t.done:
	case <-timer.C:
		t.cancel()
		<-t.done
	}
	timer.Stop()
	t.cancel()
	t.env.DKIM = t.outcome()
	traceDKIM(t.env.events, t.env.DKIM)
	s := t.s
	if len(t.env.DKIM.Results) == 0 {
		s.srv.counts.add("dkim_none")
		s.log.Info("smtp dkim", "message_trace_id", t.env.TraceID, "result", dkim.None)
	}
	for _, r := range t.env.DKIM.Results {
		s.srv.counts.add("dkim_" + r.Status)
		s.log.Info("smtp dkim", "message_trace_id", t.env.TraceID, "result", r.Status, "reason", r.Reason, "domain", r.Domain,
			"selector", r.Selector, "algorithm", r.Algorithm)
	}
	if s.srv.dmarc != nil {
		if refuse := t.checkDMARC(ctx); refuse != nil {
			t.d.Abort()
			return *refuse
		}
	}
	return t.d.Commit(ctx)
}

// Abort stops the verifier and aborts the Delivery.
func (t *dkimTee) Abort() {
	t.cancel()
	_ = t.pw.CloseWithError(errors.New("smtpd: message aborted"))
	<-t.done
	t.d.Abort()
}

// outcome makes the results safe to carry: a message DKIM cannot read (a header section beyond its limits) is
// one permerror, and every value is printable and cut to its limit.
func (t *dkimTee) outcome() *DKIMOutcome {
	if t.err != nil {
		return &DKIMOutcome{Results: []dkim.Result{{Status: dkim.PermError, Reason: "the header section cannot be read", BodyLength: -1}}}
	}
	out := &DKIMOutcome{Results: make([]dkim.Result, 0, len(t.results))}
	for _, r := range t.results {
		switch r.Status {
		case dkim.Pass, dkim.Fail, dkim.PermError, dkim.TempError:
		default:
			r.Status = dkim.PermError
		}
		r.Reason = clean(r.Reason, maxDKIMReason, true)
		r.Domain = clean(r.Domain, maxDKIMName, false)
		r.Selector = clean(r.Selector, maxDKIMName, false)
		r.Algorithm = clean(r.Algorithm, maxDKIMAlgorithm, false)
		if r.BodyLength < -1 {
			r.BodyLength = -1
		}
		out.Results = append(out.Results, r)
	}
	return out
}

// clean replaces every byte outside printable ASCII (and the space, unless spaces) with '?' and cuts s to max
// bytes.
func clean(s string, max int, spaces bool) string {
	if len(s) > max {
		s = s[:max]
	}
	b := []byte(s)
	for i, c := range b {
		if c < 0x21 && !(spaces && c == ' ') || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}
