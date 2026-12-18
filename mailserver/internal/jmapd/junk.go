package jmapd

import (
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/training"
)

// SetTraining makes the server tell the learning filter's trainer each Junk and Not-junk action (M6.2): an
// Email/set that moves an Email into the Junk mailbox or out of it, or adds the $junk or $notjunk keyword. Events
// that are not in a message's own trace go into a trace of the API request, through rec. Call it before the
// server serves.
func (s *Server) SetTraining(t *training.Trainer, rec trace.Recorder) {
	s.trainer, s.traceRec = t, rec
}

// requestTrace is the API request's trace, made on first use with an id of its own.
func (c *call) requestTrace() *trace.Trace {
	if c.tr == nil && c.srv.traceRec != nil {
		c.tr = trace.Start(c.srv.traceRec, traceid.New())
	}
	return c.tr
}

// flagJunk tells the trainer what an update of an Email says, if anything: a change of mailbox into or out of
// Junk first, else a keyword added.
func (c *call) flagJunk(h *store.Handle, v mailboxView, before store.Message, fromFolder string, after store.Message, toFolder string) {
	t := c.srv.trainer
	if t == nil {
		return
	}
	from, to := v.byID[mailboxID(fromFolder)].Role, v.byID[mailboxID(toFolder)].Role
	sig := training.Signal{Mailbox: h.Mailbox(), Message: after, From: from, To: to, Protocol: "jmap"}
	var ok bool
	if fromFolder != toFolder {
		sig.Spam, ok = training.FromFolders(from, to)
		sig.Via = training.ViaMove
	}
	if !ok {
		sig.Spam, ok = training.FromKeywords(before.Keywords, after.Keywords)
		sig.Via = training.ViaKeyword
	}
	if ok {
		t.Flag(c.requestTrace(), sig)
	}
}
