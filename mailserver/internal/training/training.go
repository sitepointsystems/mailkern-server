// Package training teaches the learning filter from the users' own judgement (docs/MAILSERVER.md, section 7 M6;
// M6.2): a message moved or copied into Junk, or given the $Junk keyword, is spam; one moved or copied out of Junk
// (not into Trash), or given $NotJunk, is ham.
//
// The read protocols (IMAP and JMAP) call Flag for each such action. Flag records the action in the mail trace
// at once (flagged_spam or flagged_ham) and queues the training, so a client never waits for it. One worker (Run)
// reads each queued message from the store, takes its tokens as the verdict does (spam.BayesText and
// bayes.Tokenize) and teaches the tenant's database, a batch at a time. A message is known by a SHA-256 of its
// file: taught twice the same way it counts once, and taught the other way the first lesson is taken back
// (bayes.DB.Teach). The worker never reads another tenant's database: the tenant is the mailbox's.
package training

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// The folder roles a signal names (store.FolderInfo.Role); a folder without a role is "other".
const (
	RoleJunk  = "junk"
	RoleTrash = "trash"
	roleOther = "other"
)

// The ways a user judges a message.
const (
	ViaMove    = "move"
	ViaCopy    = "copy"
	ViaKeyword = "keyword"
)

// The keywords of RFC 5788's registry that mean junk and not junk; IMAP and JMAP spell them alike, and keywords
// compare without case.
const (
	KeywordJunk    = "$Junk"
	KeywordNotJunk = "$NotJunk"
)

// Role is a folder's role as a signal names it: its special-use role, or "other".
func Role(r string) string {
	if r == "" {
		return roleOther
	}
	return r
}

// FromFolders is what a message going from one folder to another (by role) says: into Junk is spam; out of Junk
// is ham, unless it goes into Trash (deleting spam says nothing about it). Anything else says nothing.
func FromFolders(fromRole, toRole string) (spam, ok bool) {
	switch {
	case fromRole == toRole:
		return false, false
	case toRole == RoleJunk:
		return true, true
	case fromRole == RoleJunk && toRole != RoleTrash:
		return false, true
	}
	return false, false
}

// FromKeywords is what a change of a message's keywords says: $Junk added is spam, $NotJunk added is ham. Both
// added at once, or a keyword taken away, says nothing.
func FromKeywords(before, after []string) (spam, ok bool) {
	addedJunk := has(after, KeywordJunk) && !has(before, KeywordJunk)
	addedNot := has(after, KeywordNotJunk) && !has(before, KeywordNotJunk)
	if addedJunk == addedNot {
		return false, false
	}
	return addedJunk, true
}

func has(list []string, k string) bool {
	for _, x := range list {
		if strings.EqualFold(x, k) {
			return true
		}
	}
	return false
}

// Signal is one user action on one message that judges it.
type Signal struct {
	Mailbox store.Mailbox
	// Message is the message as it is after the action, in its folder now: its file is read for the lesson.
	Message store.Message
	Spam    bool
	// From and To are the folders' roles (Role): the same for a keyword.
	From, To string
	// Via is ViaMove, ViaCopy or ViaKeyword; Protocol is "imap" or "jmap".
	Via, Protocol string
}

// Limits of the trainer.
const (
	// QueueSize is the most signals waiting for the worker; past it a signal is still traced but not taught,
	// and counted.
	QueueSize = 4096
	// maxHeader is the most bytes of a message read for its trace id.
	maxHeader = 64 << 10
)

// Counts are the trainer's figures, for the health endpoint and the tests.
type Counts struct {
	Signals, Learnt, Relearnt, Known, Dropped, Unreadable, Failed uint64
}

// Trainer takes the signals and teaches the tenants' databases.
type Trainer struct {
	st      *store.Store
	tenants *bayes.Tenants
	rec     trace.Recorder
	log     *slog.Logger
	now     func() time.Time
	queue   chan Signal

	mu     sync.Mutex
	counts Counts
	// pending counts the signals queued and not yet taught; idle is closed and replaced when it comes to zero.
	pending int
	idle    chan struct{}
}

// New makes a trainer over the store's mailboxes and the tenants' databases, recording into rec.
func New(st *store.Store, tenants *bayes.Tenants, rec trace.Recorder, log *slog.Logger) *Trainer {
	if rec == nil {
		rec = trace.Discard{}
	}
	return &Trainer{st: st, tenants: tenants, rec: rec, log: log, now: time.Now, queue: make(chan Signal, QueueSize), idle: make(chan struct{})}
}

// Counts gives the figures so far.
func (t *Trainer) Counts() Counts {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.counts
}

func (t *Trainer) add(f func(*Counts)) {
	t.mu.Lock()
	f(&t.counts)
	t.mu.Unlock()
}

// Flag takes one signal: it records flagged_spam or flagged_ham and queues the lesson. It never blocks on the
// worker. The event goes into the message's own trace when the message carries our Received field with its trace
// id (a delivered message), at trace.FlagSeq; otherwise into the session's trace, sess (the IMAP connection's,
// or the JMAP request's), which may be nil.
func (t *Trainer) Flag(sess *trace.Trace, s Signal) {
	if t == nil || !s.Mailbox.Valid() {
		return
	}
	t.add(func(c *Counts) { c.Signals++ })
	name := trace.FlaggedHam
	if s.Spam {
		name = trace.FlaggedSpam
	}
	data := map[string]any{"mailbox": s.Mailbox.ID, "from": Role(s.From), "to": Role(s.To), "via": s.Via, "protocol": s.Protocol}
	at := t.now().UTC()
	msgTrace := t.messageTrace(s)
	if seq := trace.FlagSeq(at, s.Spam); msgTrace != "" && seq != 0 {
		t.rec.Record(trace.Event{TraceID: msgTrace, Seq: seq, At: at, Name: name, Tenant: s.Mailbox.Tenant, Data: data})
	} else {
		if msgTrace != "" {
			data["message_trace_id"] = msgTrace
		}
		sess.Add(name, s.Mailbox.Tenant, "", data)
	}
	t.mu.Lock()
	t.pending++
	t.mu.Unlock()
	select {
	case t.queue <- s:
	default:
		t.done(1)
		t.add(func(c *Counts) { c.Dropped++ })
		t.log.Warn("bayes training queue full: a signal is traced but not taught", "tenant", s.Mailbox.Tenant, "mailbox", s.Mailbox.ID)
	}
}

// messageTrace is the trace id in the message's own Received field, or "".
func (t *Trainer) messageTrace(s Signal) string {
	rc, err := t.st.OpenBlob(s.Mailbox, s.Message.Blob)
	if err != nil {
		return ""
	}
	defer rc.Close()
	return MessageTraceID(io.LimitReader(rc, maxHeader))
}

// MessageTraceID reads a message's header and gives the message trace id of its first Received field when that
// field is ours ("by <host> (Mailkern) with <protocol> id tr_…", package delivery's Prefix), else "". Only a
// message trace id (with its ".n") is taken. The header is read up to its end or the reader's.
func MessageTraceID(r io.Reader) string {
	br := bufio.NewReader(r)
	var field []byte
	inReceived := false
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// a line longer than the buffer: not one of ours; read past it
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			if inReceived {
				return ""
			}
			if err != nil {
				return ""
			}
			continue
		}
		trimmed := bytes.TrimRight(line, "\r\n")
		folded := len(trimmed) > 0 && (trimmed[0] == ' ' || trimmed[0] == '\t')
		if inReceived {
			if folded {
				field = append(field, ' ')
				field = append(field, bytes.TrimSpace(trimmed)...)
				if len(field) > 4096 {
					return ""
				}
			} else {
				return ourTraceID(string(field))
			}
		}
		if len(trimmed) == 0 || err != nil {
			return "" // the end of the header, or of what is read, before a Received field
		}
		if !folded {
			name, value, ok := bytes.Cut(trimmed, []byte(":"))
			if ok && strings.EqualFold(string(bytes.TrimSpace(name)), "Received") {
				inReceived = true
				field = append(field[:0], bytes.TrimSpace(value)...)
			}
		}
	}
}

// ourTraceID takes the trace id from the value of a Received field we wrote.
func ourTraceID(v string) string {
	f := strings.Fields(v)
	for i := 0; i+5 < len(f); i++ {
		if f[i] == "by" && f[i+2] == "(Mailkern)" && f[i+3] == "with" && f[i+5] == "id" && i+6 < len(f) {
			id := strings.TrimSuffix(f[i+6], ";")
			if traceid.Valid(id) && strings.Contains(id, ".") {
				return id
			}
			return ""
		}
	}
	return ""
}

// Run teaches the queued signals until ctx ends: a batch of at most bayes.MaxChanges at a time, grouped by
// tenant.
func (t *Trainer) Run(ctx context.Context) {
	for {
		var first Signal
		select {
		case <-ctx.Done():
			return
		case first = <-t.queue:
		}
		batch := []Signal{first}
	drain:
		for len(batch) < bayes.MaxChanges {
			select {
			case s := <-t.queue:
				batch = append(batch, s)
			default:
				break drain
			}
		}
		t.teach(batch)
		t.done(len(batch))
	}
}

// done counts n signals as taught (or dropped).
func (t *Trainer) done(n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pending -= n
	if t.pending == 0 {
		close(t.idle)
		t.idle = make(chan struct{})
	}
}

// Idle waits until the worker has taught every signal taken so far, or ctx ends; for the tests.
func (t *Trainer) Idle(ctx context.Context) error {
	for {
		t.mu.Lock()
		if t.pending == 0 {
			t.mu.Unlock()
			return nil
		}
		idle := t.idle
		t.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-idle:
		}
	}
}

// teach reads the batch's messages and teaches each tenant its own.
func (t *Trainer) teach(batch []Signal) {
	byTenant := map[string][]bayes.Lesson{}
	var order []string
	for _, s := range batch {
		key, tokens, err := t.Lesson(s.Mailbox, s.Message)
		if err != nil {
			t.add(func(c *Counts) { c.Unreadable++ })
			t.log.Info("bayes training skipped a message", "tenant", s.Mailbox.Tenant, "mailbox", s.Mailbox.ID, "blob", s.Message.Blob, "error", err.Error())
			continue
		}
		if _, ok := byTenant[s.Mailbox.Tenant]; !ok {
			order = append(order, s.Mailbox.Tenant)
		}
		byTenant[s.Mailbox.Tenant] = append(byTenant[s.Mailbox.Tenant], bayes.Lesson{Key: key, Tokens: tokens, Spam: s.Spam})
	}
	for _, tenant := range order {
		lessons := byTenant[tenant]
		got, err := t.tenants.Teach(tenant, lessons)
		if err != nil {
			t.add(func(c *Counts) { c.Failed += uint64(len(lessons)) })
			t.log.Error("bayes training failed", "tenant", tenant, "messages", len(lessons), "error", err.Error())
			continue
		}
		t.add(func(c *Counts) {
			for _, g := range got {
				switch g {
				case bayes.Learnt:
					c.Learnt++
				case bayes.Relearnt:
					c.Relearnt++
				case bayes.Known:
					c.Known++
				}
			}
		})
		spamN, hamN, _ := t.tenants.Messages(tenant)
		t.log.Info("bayes trained", "tenant", tenant, "messages", len(lessons), "spam_total", spamN, "ham_total", hamN)
	}
}

// Lesson reads a message from the store as the filter learns it: its key, a SHA-256 of the whole file, and its
// tokens, from the parsed message as the verdict takes them. A message beyond the parser's limits is an error and
// is not taught.
func (t *Trainer) Lesson(mb store.Mailbox, m store.Message) (bayes.MessageKey, []bayes.Token, error) {
	rc, err := t.st.OpenBlob(mb, m.Blob)
	if err != nil {
		return 0, nil, err
	}
	defer rc.Close()
	ra, ok := rc.(io.ReaderAt)
	if !ok {
		return 0, nil, errors.New("training: the message file cannot be read at offsets")
	}
	h := sha256.New()
	size, err := io.Copy(h, rc)
	if err != nil {
		return 0, nil, err
	}
	key := bayes.MessageKey(binary.BigEndian.Uint64(h.Sum(nil)))
	tokens, err := Tokens(ra, size)
	if err != nil {
		return 0, nil, err
	}
	return key, tokens, nil
}

// Tokens are a message file's tokens for the filter, as the verdict and the trainer both take them.
func Tokens(ra io.ReaderAt, size int64) ([]bayes.Token, error) {
	msg, err := mimeparse.Parse(ra, size, mimeparse.DefaultLimits())
	if err != nil {
		return nil, err
	}
	text, err := spam.BayesText(spam.Input{Message: msg, File: ra})
	if err != nil {
		return nil, err
	}
	return bayes.Tokenize(text), nil
}
