package imapd

import (
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// target is a message a command names: its sequence number in this session and its index entry.
type target struct {
	seq int
	msg store.Message
}

var errBadSequence = errors.New("imapd: a sequence number the client was never told about")

// targets resolves a sequence set against the selected folder. Sequence numbers are those the client knows
// (s.sel.uids); a number above them is an error (errBadSequence). UIDs not in the folder are skipped (RFC 9051,
// 6.4.9). A message another session expunged since is skipped too: the client hears of it at the next NOOP.
// A folder of another mailbox whose read right was taken away since it was selected gives errNoPerm.
func (s *session) targets(set seqSet, byUID bool) ([]target, error) {
	if !s.selRights().Has(acl.Read) {
		return nil, errNoPerm
	}
	msgs, err := s.sel.h.Messages(s.sel.id)
	if err != nil {
		return nil, err
	}
	uids := s.sel.uids
	var out []target
	add := func(seq int, uid uint32) {
		i, ok := slices.BinarySearchFunc(msgs, uid, func(m store.Message, uid uint32) int {
			switch {
			case m.UID < uid:
				return -1
			case m.UID > uid:
				return 1
			}
			return 0
		})
		if ok {
			out = append(out, target{seq: seq, msg: msgs[i]})
		}
	}
	if byUID {
		var max uint32
		if len(uids) > 0 {
			max = uids[len(uids)-1]
		}
		r := set.resolve(max)
		for i, uid := range uids {
			if r.contains(uid) {
				add(i+1, uid)
			}
		}
		return out, nil
	}
	if len(uids) == 0 {
		// Clients send "1:*" or "*" to an empty folder (FETCH 1:* FLAGS right after SELECT): nothing matches, and
		// that is not an error. A number on its own is one.
		for _, rg := range set {
			if rg.lo != 0 && rg.hi != 0 {
				return nil, errBadSequence
			}
		}
		return nil, nil
	}
	r := set.resolve(uint32(len(uids)))
	if r.highest() > uint32(len(uids)) {
		return nil, errBadSequence
	}
	for i, uid := range uids {
		if r.contains(uint32(i + 1)) {
			add(i+1, uid)
		}
	}
	return out, nil
}

// msgData is one message's file, opened and parsed only when a command needs it.
type msgData struct {
	h      *store.Handle
	m      store.Message
	rc     io.ReadCloser
	ra     io.ReaderAt
	parsed *mimeparse.Message
	tried  bool
	err    error
}

var errNotReaderAt = errors.New("imapd: the message file cannot be read at offsets")

func (d *msgData) open() error {
	if d.ra != nil {
		return nil
	}
	rc, err := d.h.OpenMessage(d.m)
	if err != nil {
		return err
	}
	ra, ok := rc.(io.ReaderAt)
	if !ok {
		rc.Close()
		return errNotReaderAt
	}
	d.rc, d.ra = rc, ra
	return nil
}

// parse returns the message's description; a message beyond the parser's limits gives an error, and the
// commands then fall back to what needs no parse.
func (d *msgData) parse() (*mimeparse.Message, error) {
	if !d.tried {
		d.tried = true
		if d.err = d.open(); d.err == nil {
			d.parsed, d.err = mimeparse.ParseStructure(d.ra, d.m.Size, mimeparse.DefaultLimits())
		}
	}
	return d.parsed, d.err
}

func (d *msgData) close() {
	if d.rc != nil {
		d.rc.Close()
		d.rc, d.ra = nil, nil
	}
}

// flagList writes a message's flags as an IMAP list.
func flagList(f store.Flag, keywords []string) string {
	var b strings.Builder
	b.WriteByte('(')
	add := func(s string) {
		if b.Len() > 1 {
			b.WriteByte(' ')
		}
		b.WriteString(s)
	}
	for _, sf := range systemFlags {
		if f&sf.flag != 0 {
			add(sf.name)
		}
	}
	for _, k := range keywords {
		add(k)
	}
	b.WriteByte(')')
	return b.String()
}

var systemFlags = []struct {
	name string
	flag store.Flag
}{
	{`\Seen`, store.FlagSeen},
	{`\Answered`, store.FlagAnswered},
	{`\Flagged`, store.FlagFlagged},
	{`\Deleted`, store.FlagDeleted},
	{`\Draft`, store.FlagDraft},
}

// internalDate writes INTERNALDATE's date-time: "dd-Mon-yyyy hh:mm:ss +zzzz", the day padded with a space.
func internalDate(t time.Time) string {
	return `"` + t.Format("_2-Jan-2006 15:04:05 -0700") + `"`
}

func uidString(u uint32) string { return strconv.FormatUint(uint64(u), 10) }
