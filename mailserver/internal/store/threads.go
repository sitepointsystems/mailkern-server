package store

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime"
	"strings"
	"unicode/utf8"
)

// Threads (M4.5). A message belongs to a thread for as long as it lives (RFC 8621, 3: a threadId never changes),
// so the store decides the thread once, when the message comes in, and keeps it in the message's append record.
//
// The rule is the one RFC 8621 leaves to the server, in its simplest safe form: a new message joins the thread of
// a message it shares a Message-ID with (its own id, In-Reply-To or References, either way round, so a reply
// that arrives before what it answers still finds it), but only when the two have the same base subject (the
// subject without Re:, Fwd: and a [list] tag, as RFC 5256 describes). A message with none of these starts its
// own thread. A thread's id is the blob id of the message that started it.
//
// The append record keeps short hashes of the ids and the subject (threadKey), not the header itself, so the
// index can be rebuilt from the folder indexes alone and stays small: at most maxThreadRefs references a
// message, the nearest ones.
//
// The thread index of a mailbox is built in memory on first use from every folder's messages, then kept up to
// date by every append, move and expunge. Messages stored before M4.5 have no keys; each is its own thread, as
// it was shown before.

const (
	maxThreadRefs   = 20       // the references a message keeps for threading: the nearest ones
	maxThreadHeader = 64 << 10 // the header bytes read to find the ids and the subject
	threadKeyLen    = 16       // hex characters of a key
	maxKeyThreads   = 8        // threads remembered for one key
)

// threadKey is the hash of a Message-ID or a base subject, as kept in the index.
func threadKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:threadKeyLen]
}

func validThreadKey(k string) bool {
	if len(k) != threadKeyLen {
		return false
	}
	for i := 0; i < len(k); i++ {
		if c := k[i]; !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// validThreadKeys checks the thread keys of an append record: each empty or a key, at most maxThreadRefs
// references.
func validThreadKeys(r record) bool {
	if r.ThreadID != "" && !validThreadKey(r.ThreadID) || r.ThreadSubj != "" && !validThreadKey(r.ThreadSubj) || len(r.ThreadRefs) > maxThreadRefs {
		return false
	}
	for _, k := range r.ThreadRefs {
		if !validThreadKey(k) {
			return false
		}
	}
	return true
}

// threadInfo is what threading needs of a message: the key of its own Message-ID, the keys of the ids it
// refers to (nearest first) and the key of its base subject.
type threadInfo struct {
	id   string
	refs []string
	subj string
}

// readThreadInfo reads a message's header (at most maxThreadHeader bytes) for its Message-ID, In-Reply-To,
// References and Subject. A header it cannot read gives what it found so far.
func readThreadInfo(r io.Reader) threadInfo {
	br := bufio.NewReader(io.LimitReader(r, maxThreadHeader))
	var fields []string // unfolded "name:value" lines
	for {
		line, err := br.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break // the end of the header, or of the input
		}
		if (trimmed[0] == ' ' || trimmed[0] == '\t') && len(fields) > 0 {
			fields[len(fields)-1] += " " + strings.TrimLeft(trimmed, " \t")
		} else {
			fields = append(fields, trimmed)
		}
		if err != nil {
			break
		}
	}
	var msgID, subject string
	var inReplyTo, references []string
	seenID, seenSubject := false, false
	for _, f := range fields {
		name, value, ok := strings.Cut(f, ":")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "message-id":
			if !seenID {
				if ids := msgIDs(value); len(ids) > 0 {
					msgID = ids[0]
				}
				seenID = true
			}
		case "in-reply-to":
			inReplyTo = append(inReplyTo, msgIDs(value)...)
		case "references":
			references = append(references, msgIDs(value)...)
		case "subject":
			if !seenSubject {
				subject, seenSubject = value, true
			}
		}
	}
	var ti threadInfo
	if msgID != "" {
		ti.id = threadKey(msgID)
	}
	// nearest first: In-Reply-To, then References from the last
	seen := map[string]bool{ti.id: true}
	add := func(id string) {
		k := threadKey(id)
		if !seen[k] && len(ti.refs) < maxThreadRefs {
			seen[k] = true
			ti.refs = append(ti.refs, k)
		}
	}
	for _, id := range inReplyTo {
		add(id)
	}
	for i := len(references) - 1; i >= 0; i-- {
		add(references[i])
	}
	ti.subj = threadKey(threadSubject(subject))
	return ti
}

// MessageIDKey is the key to ask Message.MayHaveID for; text is a whole Message-ID, with its angle brackets or
// without. ok is false when it does not look like one.
func MessageIDKey(text string) (key string, ok bool) {
	id := strings.TrimSpace(text)
	if !strings.HasPrefix(id, "<") {
		left, right, at := strings.Cut(id, "@")
		if !at || left == "" || right == "" {
			return "", false
		}
		id = "<" + id + ">"
	}
	ids := msgIDs(id)
	if len(ids) != 1 || len(ids[0]) != len(id)-2 {
		return "", false
	}
	return threadKey(ids[0]), true
}

// MayHaveID reports whether the message can have the Message-ID of a key, without reading it. It is true too for one
// whose Message-ID is not known: it has none, or not in its form, or came before the keys were kept.
func (m Message) MayHaveID(key string) bool { return m.threadID == "" || m.threadID == key }

// msgIDs returns the ids in angle brackets of a field, without the brackets, in lower case.
func msgIDs(v string) []string {
	var out []string
	for {
		start := strings.IndexByte(v, '<')
		if start < 0 {
			return out
		}
		end := strings.IndexByte(v[start:], '>')
		if end < 0 {
			return out
		}
		id := strings.TrimSpace(v[start+1 : start+end])
		if id != "" && !strings.ContainsAny(id, " \t<") {
			out = append(out, strings.ToLower(id))
		}
		v = v[start+end+1:]
	}
}

var wordDecoder = &mime.WordDecoder{} // UTF-8, US-ASCII and ISO-8859-1; other charsets stay encoded

// threadSubject is a subject decoded (RFC 2047), in lower case, with its white space collapsed and its reply and
// forward marks and [list] tags taken off (RFC 5256, 2.1, in a simple form).
func threadSubject(s string) string {
	if d, err := wordDecoder.DecodeHeader(s); err == nil {
		s = d
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	for {
		before := s
		s = strings.TrimSpace(strings.TrimSuffix(s, "(fwd)"))
		for _, p := range []string{"re:", "fw:", "fwd:", "aw:", "sv:", "wg:"} {
			s = strings.TrimPrefix(s, p)
		}
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "[") {
			if end := strings.IndexByte(s, ']'); end > 0 && end < len(s)-1 {
				s = s[end+1:]
			}
		}
		s = strings.TrimSpace(s)
		if s == before {
			return s
		}
	}
}

// keyThread is one thread a key points to, and the subject key of the message that put it there.
type keyThread struct{ thread, subj string }

// threadIndex is a mailbox's threads in memory.
type threadIndex struct {
	byKey map[string][]keyThread // a Message-ID key: the threads of the messages that have it, as their own or a reference
	count map[string]int         // a thread: how many messages it has (a message in two folders after a crash counts twice)
	stale int                    // keys of removed messages still in byKey; past a bound the index is rebuilt
	size  int                    // messages counted
}

func newThreadIndex() *threadIndex {
	return &threadIndex{byKey: map[string][]keyThread{}, count: map[string]int{}}
}

// find returns the live thread a new message joins, or "".
func (t *threadIndex) find(ti threadInfo) string {
	for _, k := range ti.refs {
		if th := t.lookup(k, ti.subj); th != "" {
			return th
		}
	}
	if ti.id != "" {
		return t.lookup(ti.id, ti.subj)
	}
	return ""
}

func (t *threadIndex) lookup(key, subj string) string {
	for _, kt := range t.byKey[key] {
		if kt.subj == subj && t.count[kt.thread] > 0 {
			return kt.thread
		}
	}
	return ""
}

// add counts a message in its thread and remembers its keys.
func (t *threadIndex) add(m Message) {
	t.count[m.Thread]++
	t.size++
	keys := m.threadRefs
	if m.threadID != "" {
		keys = append(keys[:len(keys):len(keys)], m.threadID)
	}
	for _, k := range keys {
		list := t.byKey[k]
		if containsKeyThread(list, m.Thread, m.threadSubj) {
			continue
		}
		if len(list) >= maxKeyThreads {
			// make room by forgetting a thread that has no message left, or else the oldest
			i := 0
			for j, kt := range list {
				if t.count[kt.thread] == 0 {
					i = j
					break
				}
			}
			list = append(list[:i:i], list[i+1:]...)
		}
		t.byKey[k] = append(list, keyThread{m.Thread, m.threadSubj})
	}
}

func containsKeyThread(list []keyThread, thread, subj string) bool {
	for _, kt := range list {
		if kt.thread == thread && kt.subj == subj {
			return true
		}
	}
	return false
}

// remove uncounts a message; it reports whether its thread has no message left.
func (t *threadIndex) remove(m Message) (gone bool) {
	t.size--
	t.stale++
	if t.count[m.Thread]--; t.count[m.Thread] <= 0 {
		delete(t.count, m.Thread)
		return true
	}
	return false
}

// tooStale: more removed messages' keys than live messages, and more than a few; the index is built again.
func (t *threadIndex) tooStale() bool { return t.stale > 1000 && t.stale > t.size }

// threadsLocked returns the mailbox's thread index, building it from every folder on first use. A folder whose
// index cannot be read adds nothing. Call it with h.mu held.
func (h *Handle) threadsLocked() *threadIndex {
	if h.threads != nil && !h.threads.tooStale() {
		return h.threads
	}
	t := newThreadIndex()
	for _, fi := range h.list.Folders {
		f, err := h.folder(fi.ID)
		if err != nil {
			continue
		}
		for _, m := range f.msgs {
			t.add(m)
		}
	}
	h.threads = t
	return t
}

// messageThreadInfo reads a message file's thread information; a file that cannot be read has none.
func (h *Handle) messageThreadInfo(blob string) threadInfo {
	rc, err := h.s.OpenBlob(h.mb, blob)
	if err != nil {
		return threadInfo{subj: threadKey("")}
	}
	defer rc.Close()
	return readThreadInfo(rc)
}
