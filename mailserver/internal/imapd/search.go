package imapd

import (
	"errors"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The keys of SEARCH and UID SEARCH (RFC 3501, 6.4.4). How they are answered is in searchmatch.go.

const (
	maxSearchKeys  = 256
	maxSearchDepth = 16
)

type searchKey struct {
	op       string
	str      string
	field    string
	date     time.Time
	n        int64
	set      seqSet
	resolved resolved
	flag     store.Flag
	kids     []*searchKey
	cond     int // of a text key, its condition in the search (conditions)
}

var errBadCharset = errors.New("imapd: unknown charset")

// searchProgram reads the whole argument list of SEARCH: an optional CHARSET and the keys, which are ANDed.
func (p *parser) searchProgram() (*searchKey, error) {
	start := p.i
	if a, err := p.atom(); err == nil && strings.EqualFold(a, "CHARSET") {
		if p.sp() != nil {
			return nil, errSyntax
		}
		cs, err := p.astring()
		if err != nil || p.sp() != nil {
			return nil, errSyntax
		}
		if !strings.EqualFold(cs, "UTF-8") && !strings.EqualFold(cs, "US-ASCII") {
			return nil, errBadCharset
		}
	} else {
		p.i = start
	}
	budget := maxSearchKeys
	root := &searchKey{op: "AND"}
	for {
		k, err := p.searchKey(0, &budget)
		if err != nil {
			return nil, err
		}
		root.kids = append(root.kids, k)
		if p.done() {
			return root, nil
		}
		if err := p.sp(); err != nil {
			return nil, err
		}
	}
}

var noArgKeys = map[string]bool{
	"ALL": true, "ANSWERED": true, "DELETED": true, "DRAFT": true, "FLAGGED": true, "NEW": true, "OLD": true,
	"RECENT": true, "SEEN": true, "UNANSWERED": true, "UNDELETED": true, "UNDRAFT": true, "UNFLAGGED": true,
	"UNSEEN": true,
}

var stringKeys = map[string]bool{"BCC": true, "CC": true, "FROM": true, "SUBJECT": true, "TO": true, "BODY": true, "TEXT": true}

var dateKeys = map[string]bool{"BEFORE": true, "ON": true, "SINCE": true, "SENTBEFORE": true, "SENTON": true, "SENTSINCE": true}

func (p *parser) searchKey(depth int, budget *int) (*searchKey, error) {
	*budget--
	if *budget < 0 || depth > maxSearchDepth {
		return nil, errSyntax
	}
	switch c := p.peek(); {
	case c == '(':
		p.i++
		k := &searchKey{op: "AND"}
		for {
			kid, err := p.searchKey(depth+1, budget)
			if err != nil {
				return nil, err
			}
			k.kids = append(k.kids, kid)
			if p.peek() == ')' {
				p.i++
				return k, nil
			}
			if err := p.sp(); err != nil {
				return nil, err
			}
		}
	case c == '*' || c >= '0' && c <= '9':
		set, err := p.seqSet()
		if err != nil {
			return nil, err
		}
		return &searchKey{op: "SEQ", set: set}, nil
	}
	a, err := p.atom()
	if err != nil {
		return nil, err
	}
	op := strings.ToUpper(a)
	k := &searchKey{op: op}
	if noArgKeys[op] {
		return k, nil
	}
	if p.sp() != nil {
		return nil, errSyntax
	}
	switch {
	case stringKeys[op]:
		k.str, err = p.astring()
	case op == "HEADER":
		k.field, err = p.astring()
		if err == nil {
			err = p.sp()
		}
		if err == nil {
			k.str, err = p.astring()
		}
		if err == nil && (k.field == "" || len(k.field) > maxHeaderName) {
			err = errSyntax
		}
	case op == "KEYWORD" || op == "UNKEYWORD":
		k.str, err = p.atom()
	case dateKeys[op]:
		k.date, err = p.searchDate()
	case op == "LARGER" || op == "SMALLER":
		k.n, err = p.number()
	case op == "UID":
		k.set, err = p.seqSet()
	case op == "NOT":
		var kid *searchKey
		if kid, err = p.searchKey(depth+1, budget); err == nil {
			k.kids = []*searchKey{kid}
		}
	case op == "OR":
		var a, b *searchKey
		if a, err = p.searchKey(depth+1, budget); err == nil {
			if err = p.sp(); err == nil {
				if b, err = p.searchKey(depth+1, budget); err == nil {
					k.kids = []*searchKey{a, b}
				}
			}
		}
	default:
		return nil, errSyntax
	}
	if err != nil {
		return nil, errSyntax
	}
	return k, nil
}

// searchDate reads date = date-text / DQUOTE date-text DQUOTE, date-text = d-Mon-yyyy.
func (p *parser) searchDate() (time.Time, error) {
	quoted := p.peek() == '"'
	if quoted {
		p.i++
	}
	start := p.i
	for c := p.peek(); c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-'; c = p.peek() {
		p.i++
	}
	t, err := time.Parse("2-Jan-2006", string(p.b[start:p.i]))
	if err != nil {
		return time.Time{}, errSyntax
	}
	if quoted {
		if p.peek() != '"' {
			return time.Time{}, errSyntax
		}
		p.i++
	}
	return t, nil
}
