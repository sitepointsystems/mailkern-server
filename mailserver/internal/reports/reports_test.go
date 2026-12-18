package reports

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
)

var ctx = context.Background()

type fakeSource struct {
	list    []controlplane.Report
	err     error
	doneErr error
	done    []string
}

func (f *fakeSource) Reports(context.Context, int) ([]controlplane.Report, error) {
	return f.list, f.err
}

func (f *fakeSource) ReportDone(_ context.Context, id string) error {
	f.done = append(f.done, id)
	return f.doneErr
}

// fakeSpool keeps what it is given; openErr refuses.
type fakeSpool struct {
	envs    []*smtpd.Envelope
	msgs    [][]byte
	openErr error
}

type fakeEntry struct {
	s   *fakeSpool
	env *smtpd.Envelope
	buf bytes.Buffer
}

func (s *fakeSpool) Open(_ context.Context, env *smtpd.Envelope) (smtpd.Delivery, error) {
	if s.openErr != nil {
		return nil, s.openErr
	}
	return &fakeEntry{s: s, env: env}, nil
}
func (e *fakeEntry) Write(p []byte) (int, error) { return e.buf.Write(p) }
func (e *fakeEntry) Commit(context.Context) error {
	e.s.envs = append(e.s.envs, e.env)
	e.s.msgs = append(e.s.msgs, e.buf.Bytes())
	return nil
}
func (e *fakeEntry) Abort() {}

func report(id string) controlplane.Report {
	return controlplane.Report{ID: id, Failed: true, Mailbox: "one@mail.example.com", Recipient: "friend@example.net", Status: "5.1.1",
		Diagnostic: "smtp; 550 5.1.1 user unknown", OccurredAt: time.Now(), SentAt: time.Now(), Subject: "mailkern report"}
}

func newPoller(t *testing.T, src *fakeSource, sp *fakeSpool) (*Poller, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	p, err := New(src, sp, "mail.example.com", slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return p, logs
}

// Each report is spooled for its mailbox from the null sender, then confirmed.
func TestPollSpoolsAndConfirms(t *testing.T) {
	src := &fakeSource{list: []controlplane.Report{report("rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM"), report("rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTP")}}
	sp := &fakeSpool{}
	p, logs := newPoller(t, src, sp)
	if n := p.Poll(ctx); n != 2 {
		t.Fatalf("%d", n)
	}
	if len(sp.envs) != 2 || strings.Join(src.done, ",") != "rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM,rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTP" {
		t.Fatalf("spooled %d, done %v", len(sp.envs), src.done)
	}
	env := sp.envs[0]
	if !env.From.Null || len(env.Recipients) != 1 || env.Recipients[0].Address() != "one@mail.example.com" || env.Auth != "" ||
		!strings.HasPrefix(env.TraceID, "tr_") || env.TraceID != env.SessionTraceID+".1" || env.DeclaredSize != int64(len(sp.msgs[0])) {
		t.Fatalf("%+v", env)
	}
	if !strings.Contains(string(sp.msgs[0]), "Final-Recipient: rfc822; friend@example.net\r\n") {
		t.Fatalf("%s", sp.msgs[0])
	}
	if strings.Contains(logs.String(), "friend@") || strings.Contains(logs.String(), "mailkern report") {
		t.Fatalf("an address or the subject reached the log: %s", logs.String())
	}
}

// What cannot be spooled now is not confirmed, and the round stops; a lost confirmation stops it too.
func TestPollStopsWithoutConfirming(t *testing.T) {
	src := &fakeSource{list: []controlplane.Report{report("rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM"), report("rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTP")}}
	sp := &fakeSpool{openErr: smtpd.Reply{Code: 452, Status: "4.3.1", Text: "full"}}
	p, _ := newPoller(t, src, sp)
	if n := p.Poll(ctx); n != 0 || len(src.done) != 0 {
		t.Fatalf("%d, done %v", n, src.done)
	}
	sp.openErr = nil
	src.doneErr = controlplane.ErrUnavailable
	if n := p.Poll(ctx); n != 0 || len(src.done) != 1 || len(sp.envs) != 1 {
		t.Fatalf("%d, done %v, spooled %d", n, src.done, len(sp.envs))
	}
	src.err = errors.New("down")
	if n := p.Poll(ctx); n != 0 {
		t.Fatal(n)
	}
}

// A report that cannot be written is closed, not tried forever.
func TestABadReportIsClosed(t *testing.T) {
	bad := report("rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM")
	bad.Mailbox = "not an address"
	src := &fakeSource{list: []controlplane.Report{bad, report("rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTP")}}
	sp := &fakeSpool{}
	p, _ := newPoller(t, src, sp)
	if n := p.Poll(ctx); n != 1 || len(src.done) != 2 || len(sp.envs) != 1 {
		t.Fatalf("%d, done %v, spooled %d", n, src.done, len(sp.envs))
	}
}

func TestNewChecks(t *testing.T) {
	if _, err := New(nil, &fakeSpool{}, "h", slog.Default()); err == nil {
		t.Fatal("no source accepted")
	}
}
