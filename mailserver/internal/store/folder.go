package store

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// Flag is a message's set of IMAP system flags (RFC 9051, 2.3.2). \Recent is a session's, not stored.
type Flag uint8

// The system flags.
const (
	FlagSeen Flag = 1 << iota
	FlagAnswered
	FlagFlagged
	FlagDeleted
	FlagDraft
	flagMask = FlagSeen | FlagAnswered | FlagFlagged | FlagDeleted | FlagDraft
)

// Limits of a folder's index.
const (
	// MaxMessagesPerFolder bounds a folder's index in memory.
	MaxMessagesPerFolder = 1_000_000
	// MaxKeywordsPerMessage and MaxKeywordsPerFolder bound the keywords (RFC 9051, 2.3.2); a new keyword past
	// the folder's limit is refused, so PERMANENTFLAGS stays a short list.
	MaxKeywordsPerMessage = 32
	MaxKeywordsPerFolder  = 256
	maxKeyword            = 64
	// maxBlobSize is the largest message file: the SMTP ceiling with room for our header fields.
	maxBlobSize = 64 << 20
	maxSpoolRef = 64
)

// The log is folded into a new snapshot past either figure (docs/MAILSERVER.md, section 2); tests lower them.
var (
	snapshotRecords       = 10_000
	snapshotBytes   int64 = 4 << 20
)

// Message is one message in a folder's index.
type Message struct {
	UID          uint32
	Blob         string
	Size         int64
	InternalDate time.Time
	// Added is when the message came into this folder, by delivery, append, copy or move (M8.3); zero for a
	// message indexed before it was recorded. InFolderSince gives the time to count from.
	Added    time.Time
	Flags    Flag
	Keywords []string
	ModSeq   uint64
	// Thread is the id of the message's thread: the blob id of the message that started it (threads.go). It
	// never changes.
	Thread string

	// the thread keys (threads.go), read only
	threadID   string
	threadRefs []string
	threadSubj string
}

// InFolderSince is when the message came into its folder, or, when that was not recorded, its internal date.
func (m Message) InFolderSince() time.Time {
	if !m.Added.IsZero() {
		return m.Added
	}
	return m.InternalDate
}

// threadFields fills the thread fields of an append record from a message.
func (m Message) threadFields(r *record) {
	if m.Thread != m.Blob {
		r.Thread = m.Thread
	}
	r.ThreadID, r.ThreadRefs, r.ThreadSubj = m.threadID, m.threadRefs, m.threadSubj
}

type uidRange [2]uint32

// folder is a folder's index in memory: the messages by UID, the header fields, the expunged UIDs and the spool
// references, rebuilt from the snapshot and the log.
type folder struct {
	id          string
	uidValidity uint32
	uidNext     uint32
	highest     uint64
	msgs        []Message // sorted by UID
	expunged    []uidRange
	spoolRefs   map[string]uint32
	keywords    map[string]int // how many messages carry each keyword

	header     bool   // a header record was applied
	fromSnap   bool   // the folder was loaded from a snapshot
	snapModSeq uint64 // the snapshot's highest modseq; log records at or below it are already in it
	logRecords int
	logBytes   int64
}

func newFolder(id string) *folder {
	return &folder{id: id, spoolRefs: map[string]uint32{}, keywords: map[string]int{}}
}

// validKeyword: an IMAP atom of at most 64 bytes, not a system flag (RFC 9051, 9: flag-keyword).
func validKeyword(k string) bool {
	if k == "" || len(k) > maxKeyword || k[0] == '\\' {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c <= 0x20 || c >= 0x7f || strings.IndexByte(`(){%*"\]`, c) >= 0 {
			return false
		}
	}
	return true
}

// checkKeywords sorts and checks a message's keywords; added counts those new to the folder.
func (f *folder) checkKeywords(kw []string) ([]string, error) {
	if len(kw) > MaxKeywordsPerMessage {
		return nil, fmt.Errorf("store: more than %d keywords on a message", MaxKeywordsPerMessage)
	}
	out := slices.Clone(kw)
	slices.Sort(out)
	out = slices.Compact(out)
	added := 0
	for _, k := range out {
		if !validKeyword(k) {
			return nil, errors.New("store: a keyword is not an IMAP atom of 1 to 64 characters")
		}
		if f.keywords[k] == 0 {
			added++
		}
	}
	if len(f.keywords)+added > MaxKeywordsPerFolder {
		return nil, fmt.Errorf("store: more than %d keywords in a folder", MaxKeywordsPerFolder)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func (f *folder) countKeywords(kw []string, delta int) {
	for _, k := range kw {
		if f.keywords[k] += delta; f.keywords[k] <= 0 {
			delete(f.keywords, k)
		}
	}
}

// find returns the index of uid in f.msgs.
func (f *folder) find(uid uint32) (int, bool) {
	i := sort.Search(len(f.msgs), func(i int) bool { return f.msgs[i].UID >= uid })
	return i, i < len(f.msgs) && f.msgs[i].UID == uid
}

// addExpunged records uid in the sorted, merged ranges.
func (f *folder) addExpunged(uid uint32) {
	r := f.expunged
	i := sort.Search(len(r), func(i int) bool { return r[i][1] >= uid })
	if i < len(r) && r[i][0] <= uid {
		return
	}
	joinLeft := i > 0 && r[i-1][1]+1 == uid
	joinRight := i < len(r) && uid+1 == r[i][0]
	switch {
	case joinLeft && joinRight:
		r[i-1][1] = r[i][1]
		f.expunged = slices.Delete(r, i, i+1)
	case joinLeft:
		r[i-1][1] = uid
	case joinRight:
		r[i][0] = uid
	default:
		f.expunged = slices.Insert(r, i, uidRange{uid, uid})
	}
}

// apply adds one record to the folder. fromSnapshot selects the snapshot's rules; in the log, a record at or
// below the snapshot's modseq is already in the snapshot and is skipped. Every rule is checked, so a record
// that does not fit stops the folder rather than being half applied.
func (f *folder) apply(r record, fromSnapshot bool) error {
	if !fromSnapshot && f.fromSnap && r.ModSeq <= f.snapModSeq {
		return nil
	}
	if r.T != recHeader && !f.header {
		return errors.New("the first record is not a header")
	}
	switch r.T {
	case recHeader:
		if f.header || r.UIDValidity == 0 || r.UIDNext == 0 || r.UID != 0 || r.Blob != "" || len(r.Ranges) != 0 {
			return errors.New("a bad header")
		}
		f.header, f.uidValidity, f.uidNext, f.highest = true, r.UIDValidity, r.UIDNext, r.ModSeq
		if fromSnapshot {
			f.snapModSeq, f.fromSnap = r.ModSeq, true
		}
		return nil
	case recAppend:
		if err := f.checkAppend(r, fromSnapshot); err != nil {
			return err
		}
		kw, err := f.checkKeywords(r.Keywords)
		if err != nil {
			return err
		}
		thread := r.Thread
		if thread == "" {
			thread = r.Blob // its own thread: the first of one, or a message from before threads
		}
		var added time.Time
		if r.Added > 0 {
			added = time.Unix(r.Added, 0).UTC()
		}
		f.msgs = append(f.msgs, Message{UID: r.UID, Blob: r.Blob, Size: r.Size, InternalDate: time.Unix(r.Date, 0).UTC(), Added: added, Flags: r.Flags, Keywords: kw, ModSeq: r.ModSeq,
			Thread: thread, threadID: r.ThreadID, threadRefs: r.ThreadRefs, threadSubj: r.ThreadSubj})
		f.countKeywords(kw, 1)
		if r.SpoolRef != "" {
			f.spoolRefs[r.SpoolRef] = r.UID
		}
		if !fromSnapshot {
			f.uidNext, f.highest = r.UID+1, r.ModSeq
		}
		return nil
	case recFlags:
		i, ok := f.find(r.UID)
		if fromSnapshot || !ok || r.ModSeq <= f.highest || r.Flags&^flagMask != 0 || r.Blob != "" {
			return errors.New("a bad flags record")
		}
		kw, err := f.checkKeywords(r.Keywords)
		if err != nil {
			return err
		}
		f.countKeywords(f.msgs[i].Keywords, -1)
		f.countKeywords(kw, 1)
		f.msgs[i].Flags, f.msgs[i].Keywords, f.msgs[i].ModSeq = r.Flags, kw, r.ModSeq
		f.highest = r.ModSeq
		return nil
	case recExpunge:
		i, ok := f.find(r.UID)
		if fromSnapshot || !ok || r.ModSeq <= f.highest || r.Blob != "" {
			return errors.New("a bad expunge record")
		}
		f.countKeywords(f.msgs[i].Keywords, -1)
		f.msgs = slices.Delete(f.msgs, i, i+1)
		f.addExpunged(r.UID)
		f.highest = r.ModSeq
		return nil
	case recExpunged:
		if !fromSnapshot || len(r.Ranges) == 0 || len(f.expunged)+len(r.Ranges) > MaxMessagesPerFolder || r.UID != 0 || r.Blob != "" {
			return errors.New("a bad expunged record")
		}
		last := uint32(0)
		if n := len(f.expunged); n > 0 {
			last = f.expunged[n-1][1]
		}
		for _, rg := range r.Ranges {
			// sorted, apart and not touching (touching ranges would have been merged)
			if rg[0] == 0 || rg[0] > rg[1] || last != 0 && rg[0] <= last+1 || rg[1] >= f.uidNext {
				return errors.New("bad expunged ranges")
			}
			last = rg[1]
			f.expunged = append(f.expunged, uidRange(rg))
		}
		return nil
	}
	return fmt.Errorf("an unknown record kind %q", r.T)
}

func (f *folder) checkAppend(r record, fromSnapshot bool) error {
	last := uint32(0)
	if n := len(f.msgs); n > 0 {
		last = f.msgs[n-1].UID
	}
	switch {
	case r.UID == 0 || r.UID <= last || r.UID == ^uint32(0):
		return errors.New("an append with a bad uid")
	case fromSnapshot && (r.UID >= f.uidNext || r.ModSeq > f.highest || r.ModSeq == 0):
		return errors.New("a snapshot message out of the header's range")
	case !fromSnapshot && (r.UID < f.uidNext || r.ModSeq <= f.highest):
		return errors.New("an append that does not move uidnext and modseq on")
	case !ValidBlobID(r.Blob) || r.Size < 0 || r.Size > maxBlobSize || r.Date <= 0 || r.Added < 0 || r.Flags&^flagMask != 0:
		return errors.New("an append with a bad field")
	case len(r.SpoolRef) > maxSpoolRef || !printableASCII(r.SpoolRef) || len(r.Ranges) != 0:
		return errors.New("an append with a bad spool reference")
	case r.Thread != "" && (!ValidBlobID(r.Thread) || r.Thread == r.Blob) || !validThreadKeys(r):
		return errors.New("an append with bad thread fields")
	case len(f.msgs) >= MaxMessagesPerFolder:
		return errors.New("the folder is full")
	}
	return nil
}

func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// snapshotRecords returns the records of a snapshot of f: its header, the live messages, the expunged ranges.
func (f *folder) snapshot(each func(record) error) error {
	if err := each(record{T: recHeader, UIDValidity: f.uidValidity, UIDNext: f.uidNext, ModSeq: f.highest}); err != nil {
		return err
	}
	byUID := make(map[uint32]string, len(f.spoolRefs))
	for ref, uid := range f.spoolRefs {
		byUID[uid] = ref
	}
	for _, m := range f.msgs {
		r := record{T: recAppend, UID: m.UID, Blob: m.Blob, Size: m.Size, Date: m.InternalDate.Unix(), Flags: m.Flags, Keywords: m.Keywords, ModSeq: m.ModSeq, SpoolRef: byUID[m.UID]}
		if !m.Added.IsZero() {
			r.Added = m.Added.Unix()
		}
		m.threadFields(&r)
		if err := each(r); err != nil {
			return err
		}
	}
	// a record is at most 64 KiB, so long range lists are split; each record after the first is new ranges
	for rest := f.expunged; len(rest) > 0; {
		n := min(len(rest), 2000)
		if err := each(record{T: recExpunged, Ranges: toPairs(rest[:n])}); err != nil {
			return err
		}
		rest = rest[n:]
	}
	return nil
}

func toPairs(r []uidRange) [][2]uint32 {
	out := make([][2]uint32, len(r))
	for i, x := range r {
		out[i] = x
	}
	return out
}
