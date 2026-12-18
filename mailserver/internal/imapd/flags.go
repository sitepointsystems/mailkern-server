package imapd

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// STORE and UID STORE (RFC 3501, 6.4.6): replace, add or remove flags and keywords.

const maxKeywordLength = 64 // the store's bound on a keyword

// flagArgs reads a flag list "(...)", or flags separated by spaces up to the end of the command.
func (p *parser) flagArgs() (store.Flag, []string, error) {
	paren := p.peek() == '('
	if paren {
		p.i++
	}
	var flags store.Flag
	var kws []string
	for n := 0; ; n++ {
		if paren && p.peek() == ')' && n == 0 {
			p.i++
			return flags, kws, nil
		}
		if p.peek() == '\\' {
			p.i++
			a, err := p.atom()
			if err != nil {
				return 0, nil, err
			}
			f, ok := systemFlag(a)
			if !ok {
				return 0, nil, errSyntax // \Recent, \* and unknown system flags cannot be stored
			}
			flags |= f
		} else {
			a, err := p.atom()
			if err != nil || len(a) > maxKeywordLength {
				return 0, nil, errSyntax
			}
			if !slices.ContainsFunc(kws, func(k string) bool { return strings.EqualFold(k, a) }) {
				if len(kws) == store.MaxKeywordsPerMessage {
					return 0, nil, errSyntax
				}
				kws = append(kws, a)
			}
		}
		if paren && p.peek() == ')' {
			p.i++
			return flags, kws, nil
		}
		if !paren && p.done() {
			return flags, kws, nil
		}
		if err := p.sp(); err != nil {
			return 0, nil, err
		}
	}
}

func systemFlag(name string) (store.Flag, bool) {
	for _, sf := range systemFlags {
		if strings.EqualFold(sf.name[1:], name) {
			return sf.flag, true
		}
	}
	return 0, false
}

func (s *session) store(tag string, p *parser, byUID bool) {
	cmd := "STORE"
	if byUID {
		cmd = "UID STORE"
	}
	if s.state != stateSelected {
		s.bad(tag, cmd+" needs a selected folder")
		return
	}
	set, err := p.seqSet()
	if err == nil {
		err = p.sp()
	}
	mode := byte(0)
	if c := p.peek(); c == '+' || c == '-' {
		mode = c
		p.i++
	}
	item := ""
	if err == nil {
		item = p.fetchName()
		err = p.sp()
	}
	var flags store.Flag
	var kws []string
	if err == nil {
		flags, kws, err = p.flagArgs()
	}
	if err == nil {
		err = p.end()
	}
	if err != nil || item != "FLAGS" && item != "FLAGS.SILENT" {
		s.bad(tag, cmd+` takes a sequence set, [+|-]FLAGS[.SILENT] and flags`)
		return
	}
	if s.sel.readOnly {
		s.tagged(tag, "NO", "The folder is open read-only")
		return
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
	before, err := s.sel.h.Status(s.sel.id)
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	// A keyword the folder does not have yet counts against its limit.
	known := before.Keywords
	for _, k := range kws {
		if mode != '-' && !slices.ContainsFunc(known, func(x string) bool { return strings.EqualFold(x, k) }) {
			known = append(known, k)
		}
	}
	if len(known) > store.MaxKeywordsPerFolder {
		s.tagged(tag, "NO", "[LIMIT] Too many keywords in this folder")
		return
	}
	silent := item == "FLAGS.SILENT"
	next := func(m store.Message) (store.Flag, []string) {
		nf, nk := m.Flags, m.Keywords
		switch mode {
		case 0:
			nf, nk = flags, canonicalKeywords(kws, before.Keywords)
		case '+':
			nf |= flags
			nk = slices.Clone(nk)
			for _, k := range canonicalKeywords(kws, before.Keywords) {
				if !slices.ContainsFunc(nk, func(x string) bool { return strings.EqualFold(x, k) }) {
					nk = append(nk, k)
				}
			}
		case '-':
			nf &^= flags
			nk = slices.DeleteFunc(slices.Clone(nk), func(x string) bool {
				return slices.ContainsFunc(kws, func(k string) bool { return strings.EqualFold(x, k) })
			})
		}
		return nf, nk
	}
	// In a folder of another mailbox, each change needs its right (RFC 4314): the whole command or nothing.
	if r := s.selRights(); r != acl.All {
		for _, t := range targets {
			nf, nk := next(t.msg)
			if !r.Has(flagRights(t.msg.Flags, t.msg.Keywords, nf, nk)) {
				s.tagged(tag, "NO", "[NOPERM] The folder does not allow changing these flags")
				return
			}
		}
	}
	for _, t := range targets {
		m := t.msg
		nf, nk := next(m)
		if len(nk) > store.MaxKeywordsPerMessage {
			s.tagged(tag, "NO", "[LIMIT] Too many keywords on a message")
			return
		}
		got, err := s.sel.h.SetFlags(s.sel.id, m.UID, nf, nk)
		if errors.Is(err, store.ErrNoMessage) {
			continue // expunged meanwhile by another session
		}
		if err != nil {
			s.storeFailed(tag, err)
			return
		}
		s.heard(got)
		s.flagKeywords(m.Keywords, got)
		if !silent {
			uid := ""
			if byUID {
				uid = "UID " + uidString(got.UID) + " "
			}
			s.untagged(strconv.Itoa(t.seq) + " FETCH (" + uid + "FLAGS " + flagList(got.Flags, got.Keywords) + ")")
		}
	}
	if after, err := s.sel.h.Status(s.sel.id); err == nil && !slices.Equal(after.Keywords, before.Keywords) {
		s.flagsUpdate(after.Keywords)
	}
	s.srv.counts.add(CountStore)
	s.tagged(tag, "OK", cmd+" completed")
}

// canonicalKeywords spells each keyword as the folder already does, so one keyword is not kept twice in two
// cases.
func canonicalKeywords(kws, folder []string) []string {
	out := make([]string, len(kws))
	for i, k := range kws {
		out[i] = k
		for _, f := range folder {
			if strings.EqualFold(f, k) {
				out[i] = f
				break
			}
		}
	}
	return out
}

// flagsUpdate tells the client the flags the folder now has (FLAGS and PERMANENTFLAGS).
func (s *session) flagsUpdate(keywords []string) {
	flags := `\Answered \Flagged \Deleted \Seen \Draft`
	if len(keywords) > 0 {
		flags += " " + strings.Join(keywords, " ")
	}
	s.untagged("FLAGS (" + flags + ")")
	if s.sel.readOnly {
		s.untagged("OK [PERMANENTFLAGS ()] No permanent flags in read-only mode")
	} else {
		s.untagged(`OK [PERMANENTFLAGS (` + permanentFlags(s.selRights(), keywords) + `)] Flags permitted`)
	}
}
