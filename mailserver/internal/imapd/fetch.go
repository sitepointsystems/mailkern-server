package imapd

import (
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// FETCH and UID FETCH (RFC 3501, 6.4.5 and 7.4.2).

const maxFetchAtts = 64

type fetchAtt struct {
	name   string // the item as the response names it, before any section
	sec    section
	hasSec bool
	peek   bool
}

// setsSeen: fetching the item marks the message \Seen (RFC 3501, 6.4.5).
func (a fetchAtt) setsSeen() bool {
	return a.hasSec && !a.peek || a.name == "RFC822" || a.name == "RFC822.TEXT"
}

var fetchMacros = map[string][]string{
	"ALL":  {"FLAGS", "INTERNALDATE", "RFC822.SIZE", "ENVELOPE"},
	"FAST": {"FLAGS", "INTERNALDATE", "RFC822.SIZE"},
	"FULL": {"FLAGS", "INTERNALDATE", "RFC822.SIZE", "ENVELOPE", "BODY"},
}

var plainAtts = map[string]bool{
	"ENVELOPE": true, "FLAGS": true, "INTERNALDATE": true, "RFC822": true, "RFC822.HEADER": true, "RFC822.SIZE": true,
	"RFC822.TEXT": true, "BODY": true, "BODYSTRUCTURE": true, "UID": true,
}

// fetchAtts reads a macro, one item, or a parenthesised list of items.
func (p *parser) fetchAtts() ([]fetchAtt, error) {
	if p.peek() != '(' {
		start := p.i
		name := p.fetchName()
		if m, ok := fetchMacros[name]; ok {
			atts := make([]fetchAtt, len(m))
			for i, n := range m {
				atts[i] = fetchAtt{name: n}
			}
			return atts, nil
		}
		p.i = start
		a, err := p.fetchAtt()
		if err != nil {
			return nil, err
		}
		return []fetchAtt{a}, nil
	}
	p.i++
	var atts []fetchAtt
	for {
		a, err := p.fetchAtt()
		if err != nil || len(atts) == maxFetchAtts {
			return nil, errSyntax
		}
		atts = append(atts, a)
		if p.peek() == ')' {
			p.i++
			return atts, nil
		}
		if err := p.sp(); err != nil {
			return nil, err
		}
	}
}

// fetchName reads an item's name: letters, digits and dots, in upper case.
func (p *parser) fetchName() string {
	start := p.i
	for c := p.peek(); c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.'; c = p.peek() {
		p.i++
	}
	return strings.ToUpper(string(p.b[start:p.i]))
}

func (p *parser) fetchAtt() (fetchAtt, error) {
	name := p.fetchName()
	if (name == "BODY" || name == "BODY.PEEK") && p.peek() == '[' {
		s, err := p.section()
		if err != nil {
			return fetchAtt{}, err
		}
		return fetchAtt{name: "BODY", sec: s, hasSec: true, peek: name == "BODY.PEEK"}, nil
	}
	if !plainAtts[name] {
		return fetchAtt{}, errSyntax
	}
	return fetchAtt{name: name}, nil
}

func (s *session) fetch(tag string, p *parser, byUID bool) {
	cmd := "FETCH"
	if byUID {
		cmd = "UID FETCH"
	}
	if s.state != stateSelected {
		s.bad(tag, cmd+" needs a selected folder")
		return
	}
	set, err := p.seqSet()
	if err == nil {
		err = p.sp()
	}
	var atts []fetchAtt
	if err == nil {
		atts, err = p.fetchAtts()
	}
	if err == nil {
		err = p.end()
	}
	if err != nil {
		s.bad(tag, cmd+" takes a sequence set and the items to fetch")
		return
	}
	if byUID {
		has := false
		for _, a := range atts {
			has = has || a.name == "UID"
		}
		if !has {
			atts = append([]fetchAtt{{name: "UID"}}, atts...)
		}
	}
	targets, err := s.targets(set, byUID)
	if errors.Is(err, errBadSequence) {
		s.bad(tag, "Invalid message sequence number")
		return
	}
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	markSeen := false
	for _, a := range atts {
		markSeen = markSeen || a.setsSeen()
	}
	markSeen = markSeen && !s.sel.readOnly && s.selRights().Has(acl.Seen)
	failed := 0
	for _, t := range targets {
		if s.ctx.Err() != nil {
			break
		}
		ok, fatal := s.fetchOne(t, atts, markSeen)
		if fatal {
			s.state = stateLogout
			return
		}
		if !ok {
			failed++
		}
	}
	s.srv.counts.add(CountFetch)
	if failed > 0 {
		s.tagged(tag, "NO", "[SERVERBUG] "+strconv.Itoa(failed)+" messages could not be read")
		return
	}
	s.tagged(tag, "OK", cmd+" completed")
}

// fetchItem is one item of a FETCH response: text, or a name followed by a literal of pieces of the file.
type fetchItem struct {
	text   string
	pieces []piece
	isData bool
}

// fetchOne answers one message. ok is false when the message could not be read (nothing was written for it);
// fatal is true when writing failed half-way, and the session cannot go on.
func (s *session) fetchOne(t target, atts []fetchAtt, markSeen bool) (ok, fatal bool) {
	d := &msgData{h: s.sel.h, m: t.msg}
	defer d.close()
	m := t.msg
	flagsChanged := false
	if markSeen && m.Flags&store.FlagSeen == 0 {
		if nm, err := s.sel.h.SetFlags(s.sel.id, m.UID, m.Flags|store.FlagSeen, m.Keywords); err == nil {
			m, flagsChanged = nm, true
			s.heard(nm)
		}
	}
	items := make([]fetchItem, 0, len(atts)+1)
	sawFlags := false
	lim := mimeparse.DefaultLimits()
	for _, a := range atts {
		switch a.name {
		case "UID":
			items = append(items, fetchItem{text: "UID " + uidString(m.UID)})
		case "FLAGS":
			sawFlags = true
			items = append(items, fetchItem{text: "FLAGS " + flagList(m.Flags, m.Keywords)})
		case "INTERNALDATE":
			items = append(items, fetchItem{text: "INTERNALDATE " + internalDate(m.InternalDate)})
		case "RFC822.SIZE":
			items = append(items, fetchItem{text: "RFC822.SIZE " + strconv.FormatInt(m.Size, 10)})
		case "ENVELOPE":
			if err := d.open(); err != nil {
				return s.unreadable(m, err), false
			}
			text := emptyEnvelope
			if pm, err := d.parse(); err == nil {
				var b strings.Builder
				writeEnvelope(&b, mimeparse.EnvelopeOf(&pm.Headers))
				text = b.String()
			}
			items = append(items, fetchItem{text: "ENVELOPE " + text})
		case "BODY", "BODYSTRUCTURE":
			if a.hasSec {
				break
			}
			if err := d.open(); err != nil {
				return s.unreadable(m, err), false
			}
			bs := fallbackBody(m.Size)
			if pm, err := d.parse(); err == nil {
				if got, err := pm.BodyStructure(d.ra, 0, lim); err == nil {
					bs = got
				}
			}
			var b strings.Builder
			writeBody(&b, bs, a.name == "BODYSTRUCTURE")
			items = append(items, fetchItem{text: a.name + " " + b.String()})
		}
		if a.hasSec || a.name == "RFC822" || a.name == "RFC822.HEADER" || a.name == "RFC822.TEXT" {
			sec, label := a.sec, ""
			switch a.name {
			case "RFC822":
				sec, label = section{}, "RFC822"
			case "RFC822.HEADER":
				sec, label = section{text: "HEADER"}, "RFC822.HEADER"
			case "RFC822.TEXT":
				sec, label = section{text: "TEXT"}, "RFC822.TEXT"
			default:
				label = "BODY[" + sec.spec() + "]"
				if sec.partial {
					label += "<" + strconv.FormatInt(sec.start, 10) + ">"
				}
			}
			if err := d.open(); err != nil {
				return s.unreadable(m, err), false
			}
			pieces, err := sectionData(d, sec)
			switch {
			case err == nil:
			case errors.Is(err, errNoSuchPart):
				pieces = nil
			case d.parsed == nil && d.tried:
				// The parser refused the message: the whole file stands for the body, and the header is empty.
				pieces = refusedSection(m.Size, sec)
			default:
				return s.unreadable(m, err), false
			}
			if sec.partial {
				pieces = cut(pieces, sec.start, sec.count)
			}
			items = append(items, fetchItem{text: label, pieces: pieces, isData: true})
		}
	}
	if flagsChanged && !sawFlags {
		items = append(items, fetchItem{text: "FLAGS " + flagList(m.Flags, m.Keywords)})
	}
	s.armWrite()
	s.bw.WriteString("* " + strconv.Itoa(t.seq) + " FETCH (")
	for i, it := range items {
		if i > 0 {
			s.bw.WriteByte(' ')
		}
		s.bw.WriteString(it.text)
		if !it.isData {
			continue
		}
		var n int64
		for _, pc := range it.pieces {
			n += pc.size()
		}
		if n == 0 {
			s.bw.WriteString(` ""`)
			continue
		}
		s.bw.WriteString(" {" + strconv.FormatInt(n, 10) + "}\r\n")
		for _, pc := range it.pieces {
			if !pc.file {
				s.bw.Write(pc.b)
				continue
			}
			got, err := io.Copy(s.bw, io.NewSectionReader(d.ra, pc.off, pc.n))
			if err != nil || got != pc.n {
				// The literal's length is on the wire already: the session cannot be put right.
				s.srv.log.Error("imap fetch broke off", s.logAttrs("account", s.account.Address, "uid", m.UID, "copied", got)...)
				return false, true
			}
		}
	}
	s.bw.WriteString(")\r\n")
	return true, false
}

// refusedSection is a section of a message the parser refused: the whole file is the text, and the header is
// empty.
func refusedSection(size int64, sec section) []piece {
	switch sec.text {
	case "HEADER", "HEADER.FIELDS", "HEADER.FIELDS.NOT", "MIME":
		return []piece{{b: crlf}}
	}
	return []piece{{file: true, off: 0, n: size}}
}

func (s *session) unreadable(m store.Message, err error) bool {
	s.srv.log.Error("imap message cannot be read", s.logAttrs("account", s.account.Address, "uid", m.UID, "error", err.Error())...)
	return false
}
