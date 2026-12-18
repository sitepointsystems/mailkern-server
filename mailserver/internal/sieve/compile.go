// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sieve

import (
	"fmt"
	"slices"
	"strings"
)

// The commands and tests this implementation runs, and the extensions a script may require. An extension's
// command, test or tag used without its require is an error, as RFC 5228, section 3.2 says.

// Extensions are the Sieve extensions this implementation offers, as JMAP's sieveExtensions lists them.
var Extensions = []string{
	"body",                         // RFC 5173
	"comparator-i;ascii-casemap",   // RFC 4790; always there
	"comparator-i;octet",           // RFC 4790; always there
	"comparator-i;unicode-casemap", // RFC 5051, case folding without normalisation
	"copy",                         // RFC 3894
	"envelope",                     // RFC 5228
	"fileinto",                     // RFC 5228
	"imap4flags",                   // RFC 5232, without variables
	"mailbox",                      // RFC 5490: fileinto :create and mailboxexists
	"mailboxid",                    // RFC 9042: fileinto :mailboxid
	"mime",                         // RFC 5703: :mime and :anychild on header, address and exists
}

// The limits of a script (JMAP's maxSizeScript and maxNumberRedirects, and those of the rules the brief asks for).
const (
	// MaxScriptSize is the largest script, in bytes.
	MaxScriptSize = 64 << 10
	// MaxScriptName is the longest script name, in bytes.
	MaxScriptName = 512
	// MaxScripts is the most scripts an account keeps.
	MaxScripts = 16
	// MaxRedirects is the most redirects one run of a script makes.
	MaxRedirects = 4
	// MaxNodes is the most commands and tests in a script: a rule a client writes is a handful of them.
	MaxNodes = 2000
	// MaxDepth is the deepest nesting of blocks and tests.
	MaxDepth = 24
)

// --- the compiled script ---

// Script is a script that compiled: it can be run on any number of messages, also at once.
type Script struct {
	cmds      []command
	requires  []string
	redirects []string
}

// Requires are the extensions the script requires.
func (s *Script) Requires() []string { return slices.Clone(s.requires) }

// RedirectAddresses are the addresses the script's redirect commands name, lower case, each once.
func (s *Script) RedirectAddresses() []string { return slices.Clone(s.redirects) }

type command interface{ isCommand() }

type ifCmd struct {
	tests  []test // the if's and each elsif's
	blocks [][]command
	orElse []command // nil without else
}

type stopCmd struct{}
type discardCmd struct{}

type keepCmd struct {
	flags    []string
	hasFlags bool
}

type fileintoCmd struct {
	folder    string
	mailboxID string
	create    bool
	copy      bool
	flags     []string
	hasFlags  bool
}

type redirectCmd struct {
	address string
	copy    bool
}

const (
	flagSet = iota
	flagAdd
	flagRemove
)

type flagCmd struct {
	op    int
	flags []string
}

func (ifCmd) isCommand()       {}
func (stopCmd) isCommand()     {}
func (discardCmd) isCommand()  {}
func (keepCmd) isCommand()     {}
func (fileintoCmd) isCommand() {}
func (redirectCmd) isCommand() {}
func (flagCmd) isCommand()     {}

type test interface{ isTest() }

type matcher struct {
	cmp   comparator
	match matchType
}

// mimeOpts are the :mime options of RFC 5703 on header, address and exists.
type mimeOpts struct {
	mime, anychild bool
	option         string   // "type", "subtype", "contenttype", "param" or ""
	params         []string // for "param"
}

type headerTest struct {
	names, keys []string
	m           matcher
	mo          mimeOpts
}

type addressTest struct {
	names, keys []string
	part        string // "all", "localpart" or "domain"
	m           matcher
	mo          mimeOpts
}

type envelopeTest struct {
	parts, keys []string
	part        string
	m           matcher
}

type existsTest struct {
	names []string
	mo    mimeOpts
}

type sizeTest struct {
	over  bool
	limit int64
}

type bodyTest struct {
	keys      []string
	m         matcher
	transform string // "text", "raw" or "content"
	types     []string
}

type hasflagTest struct {
	keys []string
	m    matcher
}

type mailboxExistsTest struct{ names []string }

type notTest struct{ t test }
type allofTest struct{ ts []test }
type anyofTest struct{ ts []test }
type constTest bool

func (headerTest) isTest()        {}
func (addressTest) isTest()       {}
func (envelopeTest) isTest()      {}
func (existsTest) isTest()        {}
func (sizeTest) isTest()          {}
func (bodyTest) isTest()          {}
func (hasflagTest) isTest()       {}
func (mailboxExistsTest) isTest() {}
func (notTest) isTest()           {}
func (allofTest) isTest()         {}
func (anyofTest) isTest()         {}
func (constTest) isTest()         {}

// Compile parses and checks a script. Its error is an *Error.
func Compile(src string) (*Script, error) {
	tree, err := parseTree(src)
	if err != nil {
		return nil, err
	}
	c := &compiler{have: map[string]bool{}, redirects: map[string]bool{}}
	s := &Script{}
	i := 0
	for ; i < len(tree) && tree[i].name == "require"; i++ {
		n := tree[i]
		if err := c.noTestsOrBlock(n); err != nil {
			return nil, err
		}
		a, err := c.args(n, nil, []argKind{argStrings})
		if err != nil {
			return nil, err
		}
		for _, ext := range a.pos[0].strs {
			if !slices.Contains(Extensions, ext) {
				return nil, errAt(n.line, "the extension %q is not supported", ext)
			}
			if !c.have[ext] {
				c.have[ext] = true
				s.requires = append(s.requires, ext)
			}
		}
	}
	s.cmds, err = c.block(tree[i:])
	if err != nil {
		return nil, err
	}
	for a := range c.redirects {
		s.redirects = append(s.redirects, a)
	}
	slices.Sort(s.redirects)
	return s, nil
}

func errAt(line int, format string, a ...any) error {
	return &Error{Line: line, Msg: fmt.Sprintf(format, a...)}
}

type compiler struct {
	have      map[string]bool
	redirects map[string]bool
}

func (c *compiler) need(line int, ext, what string) error {
	if !c.have[ext] {
		return errAt(line, "%s needs require %q", what, ext)
	}
	return nil
}

func (c *compiler) noTestsOrBlock(n *node) error {
	if len(n.tests) > 0 || n.testList {
		return errAt(n.line, "%s takes no test", n.name)
	}
	if n.hasBlock {
		return errAt(n.line, "%s takes no block", n.name)
	}
	return nil
}

func (c *compiler) block(nodes []*node) ([]command, error) {
	var out []command
	for i := 0; i < len(nodes); i++ {
		n := nodes[i]
		switch n.name {
		case "if":
			cmd := ifCmd{}
			t, b, err := c.branch(n)
			if err != nil {
				return nil, err
			}
			cmd.tests, cmd.blocks = append(cmd.tests, t), append(cmd.blocks, b)
			for i+1 < len(nodes) && nodes[i+1].name == "elsif" {
				i++
				t, b, err := c.branch(nodes[i])
				if err != nil {
					return nil, err
				}
				cmd.tests, cmd.blocks = append(cmd.tests, t), append(cmd.blocks, b)
			}
			if i+1 < len(nodes) && nodes[i+1].name == "else" {
				i++
				e := nodes[i]
				if len(e.args) > 0 || len(e.tests) > 0 || e.testList || !e.hasBlock {
					return nil, errAt(e.line, "else takes a block and nothing else")
				}
				b, err := c.block(e.block)
				if err != nil {
					return nil, err
				}
				cmd.orElse = b
				if cmd.orElse == nil {
					cmd.orElse = []command{}
				}
			}
			out = append(out, cmd)
		case "elsif", "else":
			return nil, errAt(n.line, "%s without an if before it", n.name)
		case "require":
			return nil, errAt(n.line, "require must come before the other commands")
		default:
			cmd, err := c.action(n)
			if err != nil {
				return nil, err
			}
			out = append(out, cmd)
		}
	}
	return out, nil
}

func (c *compiler) branch(n *node) (test, []command, error) {
	if len(n.args) > 0 || len(n.tests) != 1 || n.testList || !n.hasBlock {
		return nil, nil, errAt(n.line, "%s takes one test and a block", n.name)
	}
	t, err := c.test(n.tests[0])
	if err != nil {
		return nil, nil, err
	}
	b, err := c.block(n.block)
	return t, b, err
}

func (c *compiler) action(n *node) (command, error) {
	if err := c.noTestsOrBlock(n); err != nil {
		return nil, err
	}
	switch n.name {
	case "stop":
		_, err := c.args(n, nil, nil)
		return stopCmd{}, err
	case "discard":
		_, err := c.args(n, nil, nil)
		return discardCmd{}, err
	case "keep":
		a, err := c.args(n, map[string]tagSpec{"flags": {value: argStrings, ext: "imap4flags"}}, nil)
		if err != nil {
			return nil, err
		}
		cmd := keepCmd{}
		if f, ok := a.tags["flags"]; ok {
			if cmd.flags, err = checkFlags(f.line, f.strs); err != nil {
				return nil, err
			}
			cmd.hasFlags = true
		}
		return cmd, nil
	case "fileinto":
		if err := c.need(n.line, "fileinto", "fileinto"); err != nil {
			return nil, err
		}
		a, err := c.args(n, map[string]tagSpec{
			"copy":      {ext: "copy"},
			"create":    {ext: "mailbox"},
			"flags":     {value: argStrings, ext: "imap4flags"},
			"mailboxid": {value: argStrings, single: true, ext: "mailboxid"},
		}, []argKind{argStrings})
		if err != nil {
			return nil, err
		}
		cmd := fileintoCmd{copy: a.has("copy"), create: a.has("create")}
		if cmd.folder, err = single(a.pos[0], "fileinto's folder"); err != nil {
			return nil, err
		}
		if strings.TrimSpace(cmd.folder) == "" {
			return nil, errAt(n.line, "fileinto names no folder")
		}
		if m, ok := a.tags["mailboxid"]; ok {
			cmd.mailboxID = m.strs[0]
		}
		if f, ok := a.tags["flags"]; ok {
			if cmd.flags, err = checkFlags(f.line, f.strs); err != nil {
				return nil, err
			}
			cmd.hasFlags = true
		}
		return cmd, nil
	case "redirect":
		a, err := c.args(n, map[string]tagSpec{"copy": {ext: "copy"}}, []argKind{argStrings})
		if err != nil {
			return nil, err
		}
		addr, err := single(a.pos[0], "redirect's address")
		if err != nil {
			return nil, err
		}
		addr, ok := mailAddress(addr)
		if !ok {
			return nil, errAt(n.line, "redirect's address is not a mail address")
		}
		c.redirects[addr] = true
		return redirectCmd{address: addr, copy: a.has("copy")}, nil
	case "setflag", "addflag", "removeflag":
		if err := c.need(n.line, "imap4flags", n.name); err != nil {
			return nil, err
		}
		a, err := c.args(n, nil, []argKind{argStrings})
		if err != nil {
			return nil, err
		}
		flags, err := checkFlags(n.line, a.pos[0].strs)
		if err != nil {
			return nil, err
		}
		return flagCmd{op: map[string]int{"setflag": flagSet, "addflag": flagAdd, "removeflag": flagRemove}[n.name], flags: flags}, nil
	case "vacation":
		return nil, errAt(n.line, "vacation is not supported here; use the vacation response")
	case "reject", "ereject":
		return nil, errAt(n.line, "%s is not supported: this server never answers a sender from a rule", n.name)
	}
	return nil, errAt(n.line, "unknown command %q", n.name)
}

func (c *compiler) tests(ns []*node) ([]test, error) {
	out := make([]test, 0, len(ns))
	for _, n := range ns {
		t, err := c.test(n)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// The tags shared by the tests: comparator, match type, address part and the mime options.
var (
	matchTags = map[string]tagSpec{
		"comparator": {value: argStrings, single: true},
		"is":         {group: "match"},
		"contains":   {group: "match"},
		"matches":    {group: "match"},
	}
	addressTags = map[string]tagSpec{"all": {group: "part"}, "localpart": {group: "part"}, "domain": {group: "part"}}
	mimeTags    = map[string]tagSpec{
		"mime":        {ext: "mime"},
		"anychild":    {ext: "mime"},
		"type":        {ext: "mime", group: "mimeopt"},
		"subtype":     {ext: "mime", group: "mimeopt"},
		"contenttype": {ext: "mime", group: "mimeopt"},
		"param":       {ext: "mime", group: "mimeopt", value: argStrings},
	}
)

func merge(maps ...map[string]tagSpec) map[string]tagSpec {
	out := map[string]tagSpec{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func (c *compiler) test(n *node) (test, error) {
	switch n.name {
	case "true", "false", "not", "allof", "anyof":
	default:
		if len(n.tests) > 0 || n.testList {
			return nil, errAt(n.line, "%s takes no test", n.name)
		}
	}
	switch n.name {
	case "true", "false":
		if len(n.args) > 0 || len(n.tests) > 0 || n.testList {
			return nil, errAt(n.line, "%s takes nothing", n.name)
		}
		return constTest(n.name == "true"), nil
	case "not":
		if len(n.args) > 0 || len(n.tests) != 1 || n.testList {
			return nil, errAt(n.line, "not takes one test")
		}
		t, err := c.test(n.tests[0])
		return notTest{t}, err
	case "allof", "anyof":
		if len(n.args) > 0 || !n.testList || len(n.tests) == 0 {
			return nil, errAt(n.line, "%s takes a list of tests", n.name)
		}
		ts, err := c.tests(n.tests)
		if err != nil {
			return nil, err
		}
		if n.name == "allof" {
			return allofTest{ts}, nil
		}
		return anyofTest{ts}, nil
	case "header":
		a, err := c.args(n, merge(matchTags, mimeTags), []argKind{argStrings, argStrings})
		if err != nil {
			return nil, err
		}
		m, err := c.matcher(n, a)
		if err != nil {
			return nil, err
		}
		mo, err := c.mimeOpts(n, a, true)
		if err != nil {
			return nil, err
		}
		names, err := headerNames(n.line, a.pos[0].strs)
		return headerTest{names: names, keys: a.pos[1].strs, m: m, mo: mo}, err
	case "address":
		a, err := c.args(n, merge(matchTags, addressTags, mimeTags), []argKind{argStrings, argStrings})
		if err != nil {
			return nil, err
		}
		m, err := c.matcher(n, a)
		if err != nil {
			return nil, err
		}
		mo, err := c.mimeOpts(n, a, false)
		if err != nil {
			return nil, err
		}
		names, err := headerNames(n.line, a.pos[0].strs)
		if err != nil {
			return nil, err
		}
		for _, h := range names {
			if !addressHeader(h) {
				return nil, errAt(n.line, "address cannot read %q: it is not a field of addresses", h)
			}
		}
		return addressTest{names: names, keys: a.pos[1].strs, part: a.group("part", "all"), m: m, mo: mo}, nil
	case "envelope":
		if err := c.need(n.line, "envelope", "envelope"); err != nil {
			return nil, err
		}
		a, err := c.args(n, merge(matchTags, addressTags), []argKind{argStrings, argStrings})
		if err != nil {
			return nil, err
		}
		m, err := c.matcher(n, a)
		if err != nil {
			return nil, err
		}
		var parts []string
		for _, p := range a.pos[0].strs {
			p = strings.ToLower(p)
			if p != "from" && p != "to" {
				return nil, errAt(n.line, "envelope knows \"from\" and \"to\", not %q", p)
			}
			parts = append(parts, p)
		}
		return envelopeTest{parts: parts, keys: a.pos[1].strs, part: a.group("part", "all"), m: m}, nil
	case "exists":
		a, err := c.args(n, map[string]tagSpec{"mime": mimeTags["mime"], "anychild": mimeTags["anychild"]}, []argKind{argStrings})
		if err != nil {
			return nil, err
		}
		mo, err := c.mimeOpts(n, a, false)
		if err != nil {
			return nil, err
		}
		names, err := headerNames(n.line, a.pos[0].strs)
		return existsTest{names: names, mo: mo}, err
	case "size":
		a, err := c.args(n, map[string]tagSpec{"over": {group: "size"}, "under": {group: "size"}}, []argKind{argNumber})
		if err != nil {
			return nil, err
		}
		g := a.group("size", "")
		if g == "" {
			return nil, errAt(n.line, "size takes :over or :under")
		}
		return sizeTest{over: g == "over", limit: int64(a.pos[0].num)}, nil
	case "body":
		if err := c.need(n.line, "body", "body"); err != nil {
			return nil, err
		}
		a, err := c.args(n, merge(matchTags, map[string]tagSpec{
			"raw":     {group: "transform"},
			"text":    {group: "transform"},
			"content": {group: "transform", value: argStrings},
		}), []argKind{argStrings})
		if err != nil {
			return nil, err
		}
		m, err := c.matcher(n, a)
		if err != nil {
			return nil, err
		}
		bt := bodyTest{keys: a.pos[0].strs, m: m, transform: a.group("transform", "text")}
		if bt.transform == "content" {
			for _, t := range a.tags["content"].strs {
				bt.types = append(bt.types, strings.ToLower(strings.TrimSpace(t)))
			}
		}
		return bt, nil
	case "hasflag":
		if err := c.need(n.line, "imap4flags", "hasflag"); err != nil {
			return nil, err
		}
		a, err := c.args(n, matchTags, []argKind{argStrings})
		if err != nil {
			return nil, err
		}
		m, err := c.matcher(n, a)
		return hasflagTest{keys: a.pos[0].strs, m: m}, err
	case "mailboxexists":
		if err := c.need(n.line, "mailbox", "mailboxexists"); err != nil {
			return nil, err
		}
		a, err := c.args(n, nil, []argKind{argStrings})
		if err != nil {
			return nil, err
		}
		return mailboxExistsTest{names: a.pos[0].strs}, nil
	}
	return nil, errAt(n.line, "unknown test %q", n.name)
}

func (c *compiler) matcher(n *node, a parsedArgs) (matcher, error) {
	m := matcher{cmp: cmpASCIICase, match: matchType(a.group("match", "is"))}
	if t, ok := a.tags["comparator"]; ok {
		name := strings.ToLower(t.strs[0])
		cmp, ok := comparators[name]
		if !ok {
			return m, errAt(t.line, "the comparator %q is not supported", t.strs[0])
		}
		if cmp == cmpUnicodeCase {
			if err := c.need(t.line, "comparator-"+name, "the comparator "+name); err != nil {
				return m, err
			}
		}
		m.cmp = cmp
	}
	return m, nil
}

func (c *compiler) mimeOpts(n *node, a parsedArgs, options bool) (mimeOpts, error) {
	mo := mimeOpts{mime: a.has("mime"), anychild: a.has("anychild"), option: a.group("mimeopt", "")}
	if (mo.anychild || mo.option != "") && !mo.mime {
		return mo, errAt(n.line, ":anychild, :type, :subtype, :contenttype and :param go with :mime")
	}
	if mo.option != "" && !options {
		return mo, errAt(n.line, "%s takes no :%s", n.name, mo.option)
	}
	if mo.option == "param" {
		mo.params = a.tags["param"].strs
	}
	return mo, nil
}

// --- arguments ---

type tagSpec struct {
	value  argKind // argStrings or argNumber when the tag takes a value; argTag when it takes none
	single bool    // the value is one string
	ext    string  // the extension it needs
	group  string  // tags of one group exclude one another
}

type parsedArgs struct {
	tags   map[string]arg // a tag's value; for a tag without one, an arg with only its line
	groups map[string]string
	pos    []arg
}

func (a parsedArgs) has(tag string) bool { _, ok := a.tags[tag]; return ok }

func (a parsedArgs) group(g, def string) string {
	if v, ok := a.groups[g]; ok {
		return v
	}
	return def
}

// args reads a node's tagged arguments, in any order before the positional ones, and its positional ones.
func (c *compiler) args(n *node, specs map[string]tagSpec, positional []argKind) (parsedArgs, error) {
	out := parsedArgs{tags: map[string]arg{}, groups: map[string]string{}}
	i := 0
	for ; i < len(n.args) && n.args[i].kind == argTag; i++ {
		t := n.args[i]
		spec, ok := specs[t.tag]
		if !ok {
			return out, errAt(t.line, "%s takes no :%s", n.name, t.tag)
		}
		if spec.ext != "" {
			if err := c.need(t.line, spec.ext, ":"+t.tag); err != nil {
				return out, err
			}
		}
		if _, dup := out.tags[t.tag]; dup {
			return out, errAt(t.line, ":%s is given twice", t.tag)
		}
		if spec.group != "" {
			if other, dup := out.groups[spec.group]; dup {
				return out, errAt(t.line, ":%s and :%s cannot go together", other, t.tag)
			}
			out.groups[spec.group] = t.tag
		}
		val := arg{kind: argTag, line: t.line}
		if spec.value != argTag {
			if i+1 >= len(n.args) || n.args[i+1].kind != spec.value {
				return out, errAt(t.line, ":%s needs a value", t.tag)
			}
			i++
			val = n.args[i]
			if spec.single && len(val.strs) != 1 {
				return out, errAt(t.line, ":%s takes one string", t.tag)
			}
		}
		out.tags[t.tag] = val
	}
	rest := n.args[i:]
	if len(rest) != len(positional) {
		for _, a := range rest {
			if a.kind == argTag {
				return out, errAt(a.line, "the tag :%s must come before %s's other arguments", a.tag, n.name)
			}
		}
		return out, errAt(n.line, "%s takes %d arguments after its tags, not %d", n.name, len(positional), len(rest))
	}
	for k, a := range rest {
		if a.kind != positional[k] {
			want := map[argKind]string{argStrings: "a string or a string list", argNumber: "a number"}[positional[k]]
			return out, errAt(a.line, "argument %d of %s must be %s", k+1, n.name, want)
		}
	}
	out.pos = rest
	return out, nil
}

func single(a arg, what string) (string, error) {
	if len(a.strs) != 1 {
		return "", errAt(a.line, "%s is one string", what)
	}
	return a.strs[0], nil
}

// headerNames checks header field names (RFC 5322, 3.6.8: printable ASCII but colon), lower case.
func headerNames(line int, names []string) ([]string, error) {
	out := make([]string, 0, len(names))
	for _, h := range names {
		if h == "" || len(h) > 255 {
			return nil, errAt(line, "a header name is empty or too long")
		}
		for i := 0; i < len(h); i++ {
			if h[i] <= ' ' || h[i] >= 0x7f || h[i] == ':' {
				return nil, errAt(line, "%q is not a header name", h)
			}
		}
		out = append(out, strings.ToLower(h))
	}
	return out, nil
}

// addressHeader: the fields of addresses the address test reads (RFC 5228, 5.1).
func addressHeader(h string) bool {
	switch h {
	case "from", "to", "cc", "bcc", "sender", "reply-to", "resent-from", "resent-to", "resent-cc", "resent-bcc",
		"resent-sender", "resent-reply-to", "return-path", "delivered-to", "x-original-to", "envelope-to":
		return true
	}
	return false
}

// mailAddress checks a redirect address: local@domain in printable ASCII without white space, quotes, angle
// brackets or a second "@", the domain a host name. It answers it in lower case.
func mailAddress(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) > 254 {
		return "", false
	}
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || domain == "" || len(local) > 64 || strings.Contains(domain, "@") {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f || strings.IndexByte(`"<>()[]\,;:`, c) >= 0 {
			return "", false
		}
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for i := 0; i < len(label); i++ {
			if c := label[i]; !(isAlpha(c) || c >= '0' && c <= '9' || c == '-') {
				return "", false
			}
		}
	}
	return strings.ToLower(s), true
}

// The IMAP system flags a script may set (RFC 5232, 3), by their lower-case names.
var systemFlags = map[string]string{`\seen`: `\Seen`, `\answered`: `\Answered`, `\flagged`: `\Flagged`, `\deleted`: `\Deleted`, `\draft`: `\Draft`}

// checkFlags splits a flag list's strings at spaces (RFC 5232, 3) and checks each: a system flag but \Recent, or a
// keyword that is an IMAP atom of at most 64 bytes. System flags come out in their usual case, keywords in lower
// case (JMAP's), each once.
func checkFlags(line int, strs []string) ([]string, error) {
	var out []string
	for _, s := range strs {
		for _, f := range strings.Fields(s) {
			norm, err := normalFlag(f)
			if err != nil {
				return nil, errAt(line, "%s", err.Error())
			}
			if !slices.Contains(out, norm) {
				out = append(out, norm)
			}
		}
	}
	return out, nil
}

func normalFlag(f string) (string, error) {
	low := strings.ToLower(f)
	if strings.HasPrefix(f, `\`) {
		if sys, ok := systemFlags[low]; ok {
			return sys, nil
		}
		return "", fmt.Errorf("%q is not a flag a rule may set", f)
	}
	if len(f) > 64 {
		return "", fmt.Errorf("the keyword %q is longer than 64 bytes", f)
	}
	for i := 0; i < len(f); i++ {
		if c := f[i]; c <= 0x20 || c >= 0x7f || strings.IndexByte(`(){%*"\]`, c) >= 0 {
			return "", fmt.Errorf("%q is not a keyword", f)
		}
	}
	return low, nil
}
