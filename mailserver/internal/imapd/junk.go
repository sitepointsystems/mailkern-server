package imapd

import (
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/training"
)

// SetTraining makes the server tell the learning filter's trainer each Junk and Not-junk action (M6.2): COPY or
// MOVE into the Junk folder or out of it, and STORE of $Junk or $NotJunk. Events the session records itself go
// into the connection's trace through rec. Call it before the server serves.
func (s *Server) SetTraining(t *training.Trainer, rec trace.Recorder) {
	s.trainer, s.traceRec = t, rec
}

// sessionTrace is the connection's trace for the events the session records, made on first use.
func (s *session) sessionTrace() *trace.Trace {
	if s.tr == nil && s.srv.traceRec != nil {
		s.tr = trace.Start(s.srv.traceRec, s.trace)
	}
	return s.tr
}

// folderRole is the role of the selected mailbox's folder with id, "" when it has none or is gone.
func (s *session) folderRole(id string) string {
	for _, f := range s.sel.h.Folders() {
		if f.ID == id {
			return f.Role
		}
	}
	return ""
}

// flagFolders tells the trainer about messages copied or moved from the selected folder into another with role
// to, as they are there now, in mailbox mb (the session's own, or one shared with it).
func (s *session) flagFolders(mb store.Mailbox, fromRole, toRole, via string, msgs []store.Message) {
	if s.srv.trainer == nil {
		return
	}
	isSpam, ok := training.FromFolders(fromRole, toRole)
	if !ok {
		return
	}
	for _, m := range msgs {
		s.srv.trainer.Flag(s.sessionTrace(), training.Signal{Mailbox: mb, Message: m, Spam: isSpam,
			From: fromRole, To: toRole, Via: via, Protocol: "imap"})
	}
}

// flagKeywords tells the trainer about a STORE that added $Junk or $NotJunk to a message of the selected folder.
func (s *session) flagKeywords(before []string, m store.Message) {
	if s.srv.trainer == nil {
		return
	}
	isSpam, ok := training.FromKeywords(before, m.Keywords)
	if !ok {
		return
	}
	role := s.folderRole(s.sel.id)
	s.srv.trainer.Flag(s.sessionTrace(), training.Signal{Mailbox: s.sel.h.Mailbox(), Message: m, Spam: isSpam,
		From: role, To: role, Via: training.ViaKeyword, Protocol: "imap"})
}
