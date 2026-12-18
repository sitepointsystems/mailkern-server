// Package reports puts delivery reports into mailbox senders' Inboxes (M2.5, docs/MAILSERVER.md section 5, "Bounces
// and feedback").
//
// Every PollInterval it asks the control plane for the waiting reports (controlplane.Reports), writes each as a
// delivery status notification (package dsn) into the inbound spool, addressed to the mailbox that sent the message,
// from the null sender, and then confirms it (controlplane.ReportDone). The delivery worker takes it from the spool
// into the Inbox like any received message, with the mailbox's quota. It is taken from the control plane, not pushed
// by it, so a report waits there while mk-mail is down and nothing new needs to reach mk-mail.
//
// A report is confirmed only after its notification is on disk. If the confirmation is lost, the next poll writes
// it again: the sender may get one notification twice, never none.
package reports

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dsn"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// PollInterval is the time between polls; BatchSize the reports asked for at once.
const (
	PollInterval = 30 * time.Second
	BatchSize    = 20
)

// Source is the control plane's side.
type Source interface {
	Reports(ctx context.Context, limit int) ([]controlplane.Report, error)
	ReportDone(ctx context.Context, id string) error
}

// Poller moves reports from the control plane into the spool.
type Poller struct {
	src      Source
	spool    smtpd.Deliverer
	hostname string
	log      *slog.Logger
	now      func() time.Time
}

// New makes the poller.
func New(src Source, spool smtpd.Deliverer, hostname string, log *slog.Logger) (*Poller, error) {
	if src == nil || spool == nil || hostname == "" || log == nil {
		return nil, errors.New("reports: the source, the spool, the hostname and the log are required")
	}
	return &Poller{src: src, spool: spool, hostname: hostname, log: log, now: time.Now}, nil
}

// Run polls until ctx ends.
func (p *Poller) Run(ctx context.Context) {
	t := time.NewTicker(PollInterval)
	defer t.Stop()
	for {
		p.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll does one round: it returns how many reports were spooled and confirmed. A report that cannot be spooled
// now stays waiting in the control plane, and the round ends, so the next one tries again.
func (p *Poller) Poll(ctx context.Context) int {
	list, err := p.src.Reports(ctx, BatchSize)
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("delivery reports unavailable", "error", err.Error())
		}
		return 0
	}
	done := 0
	for _, r := range list {
		session := traceid.New() // each report is its own "session": the spool wants the message's id under one
		trace := session + ".1"
		msg, err := dsn.Build(r, p.hostname, p.now())
		if err != nil {
			// The control plane checked the report and so did the decoder; this cannot pass, so it is closed.
			p.log.Error("delivery report cannot be written; closed", "report_id", r.ID, "error", err.Error())
			_ = p.src.ReportDone(ctx, r.ID)
			continue
		}
		if err := p.spoolIt(ctx, r, session, trace, msg); err != nil {
			p.log.Warn("delivery report not spooled; tried again later", "report_id", r.ID, "trace_id", trace, "error", err.Error())
			return done
		}
		if err := p.src.ReportDone(ctx, r.ID); err != nil {
			p.log.Warn("delivery report spooled but not confirmed; it may come twice", "report_id", r.ID, "trace_id", trace, "error", err.Error())
			return done
		}
		kind := "delayed"
		if r.Failed {
			kind = "failed"
		}
		p.log.Info("delivery report spooled", "report_id", r.ID, "trace_id", trace, "kind", kind, "status", r.Status)
		done++
	}
	return done
}

func (p *Poller) spoolIt(ctx context.Context, r controlplane.Report, session, trace string, msg []byte) error {
	rcpt, err := smtpd.ParsePath(r.Mailbox, false)
	if err != nil {
		return err
	}
	env := &smtpd.Envelope{
		TraceID: trace, SessionTraceID: session, Helo: p.hostname, ESMTP: true,
		From: smtpd.Path{Null: true}, Recipients: []smtpd.Path{rcpt}, Body: "8BITMIME",
		DeclaredSize: int64(len(msg)), ReceivedAt: p.now().UTC(),
	}
	d, err := p.spool.Open(ctx, env)
	if err != nil {
		return err
	}
	if _, err := d.Write(msg); err != nil {
		d.Abort()
		return err
	}
	return d.Commit(ctx)
}
