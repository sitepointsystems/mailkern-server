package mimeparse

import (
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// What a part keeps of its Content-Type and Content-Disposition parameters, so a message of many parts has a
// small description: at most maxParams parameters per field (the rest counted in ParamsDropped), each value cut
// at maxParamValue bytes and then marked Truncated. The boundary is matched on its full value all the same.
const (
	maxParams     = 16
	maxParamValue = 256
	maxToken      = 127 // RFC 6838 4.2: type and subtype names
	maxSection    = 999 // RFC 2231 section numbers
)

// MediaType is a parsed Content-Type, or a Content-Disposition (then Type is the disposition and Subtype is
// empty). Names are in lower case.
type MediaType struct {
	Type          string  `json:"type"`
	Subtype       string  `json:"subtype,omitempty"`
	Params        []Param `json:"params,omitempty"`
	ParamsDropped int     `json:"params_dropped,omitempty"`
	Defaulted     bool    `json:"defaulted,omitempty"` // no field, or one that did not parse: the RFC 2045 default
}

// Param is one parameter, RFC 2231 sections joined and its extended value decoded.
type Param struct {
	Name      string `json:"name"`
	Value     string `json:"value"`
	Charset   string `json:"charset,omitempty"`  // of an RFC 2231 extended value
	Language  string `json:"language,omitempty"` // of an RFC 2231 extended value
	Truncated bool   `json:"truncated,omitempty"`
	Undecoded bool   `json:"undecoded,omitempty"` // an extended value in a charset we do not convert, kept percent-encoded
}

// Param returns the value of a parameter and whether it is there.
func (m MediaType) Param(name string) (string, bool) {
	for _, p := range m.Params {
		if p.Name == name {
			return p.Value, true
		}
	}
	return "", false
}

// mediaResult is what parseMediaType found besides the media type.
type mediaResult struct {
	typeOK       bool   // the type (and subtype) parsed
	paramsOK     bool   // the parameters parsed to the end of the field
	duplicate    bool   // a parameter given twice
	unquoted     bool   // a value with special characters and no quotes
	continuation bool   // RFC 2231 sections missing or a bad extended value
	boundary     string // the full boundary value
	hasBoundary  bool
}

type rawParam struct {
	name  string // lower case, as written with its * and section
	value string
}

// parseMediaType parses a Content-Type value, or a Content-Disposition value when disposition is set
// (RFC 2045 5.1, RFC 2183, RFC 2231). Comments and white space may stand between the tokens. Our own code and
// not mime.ParseMediaType, because that one drops an RFC 2231 value in another charset than UTF-8 or US-ASCII
// without a word, loses every parameter on one syntax error, does not allow comments, and gives no account of
// what it tolerated.
func parseMediaType(s string, disposition bool) (MediaType, mediaResult) {
	var mt MediaType
	var res mediaResult
	i, ok := skipCFWS(s, 0)
	if !ok {
		return mt, res
	}
	var t string
	if t, i = token(s, i); t == "" || len(t) > maxToken {
		return mt, res
	}
	mt.Type = strings.ToLower(t)
	if !disposition {
		if i, ok = skipCFWS(s, i); !ok || i >= len(s) || s[i] != '/' {
			return mt, res
		}
		if i, ok = skipCFWS(s, i+1); !ok {
			return mt, res
		}
		if t, i = token(s, i); t == "" || len(t) > maxToken {
			return mt, res
		}
		mt.Subtype = strings.ToLower(t)
	}
	res.typeOK = true
	var raws []rawParam
	res.paramsOK = true
	for {
		if i, ok = skipCFWS(s, i); !ok {
			res.paramsOK = false
			break
		}
		if i >= len(s) {
			break
		}
		if s[i] != ';' {
			res.paramsOK = false
			break
		}
		if i, ok = skipCFWS(s, i+1); !ok {
			res.paramsOK = false
			break
		}
		if i >= len(s) { // a trailing ";" is common and harmless
			break
		}
		var name string
		if name, i = token(s, i); name == "" {
			res.paramsOK = false
			break
		}
		if i, ok = skipCFWS(s, i); !ok || i >= len(s) || s[i] != '=' {
			res.paramsOK = false
			break
		}
		if i, ok = skipCFWS(s, i+1); !ok || i >= len(s) {
			res.paramsOK = false
			break
		}
		var value string
		if s[i] == '"' {
			p := &addrParser{s: s, i: i}
			if value, ok = p.quoted(); !ok {
				res.paramsOK = false
				break
			}
			i = p.i
		} else {
			start := i
			for i < len(s) && s[i] != ';' && s[i] != ' ' && s[i] != '\t' && s[i] != '"' && s[i] != '(' {
				if !isTokenChar(s[i]) {
					res.unquoted = true
				}
				i++
			}
			value = s[start:i]
		}
		raws = append(raws, rawParam{strings.ToLower(name), value})
	}
	mt.Params, mt.ParamsDropped = joinParams(raws, &res)
	return mt, res
}

// token reads an RFC 2045 token from i.
func token(s string, i int) (string, int) {
	start := i
	for i < len(s) && isTokenChar(s[i]) {
		i++
	}
	return s[start:i], i
}

func isTokenChar(c byte) bool {
	return c > ' ' && c < 0x7f && strings.IndexByte(`()<>@,;:\"/[]?=`, c) < 0
}

type piece struct {
	value    string
	extended bool
}

type joined struct {
	plain       *string
	single      *string // name*=charset'lang'value
	sections    map[int]piece
	order       int
	hasSections bool
}

// joinParams joins RFC 2231 sections, decodes extended values and prefers an extended value to a plain one of
// the same name (a client sending both filename and filename* does so on purpose).
func joinParams(raws []rawParam, res *mediaResult) ([]Param, int) {
	byName := map[string]*joined{}
	var names []string
	for _, r := range raws {
		base, section, extended, ok := splitParamName(r.name)
		if !ok {
			res.continuation = true
			continue
		}
		j := byName[base]
		if j == nil {
			j = &joined{order: len(names)}
			byName[base] = j
			names = append(names, base)
		}
		v := r.value
		switch {
		case section < 0 && !extended:
			if j.plain != nil {
				res.duplicate = true
				continue
			}
			j.plain = &v
		case section < 0:
			if j.single != nil {
				res.duplicate = true
				continue
			}
			j.single = &v
		default:
			if j.sections == nil {
				j.sections = map[int]piece{}
			}
			if _, dup := j.sections[section]; dup {
				res.duplicate = true
				continue
			}
			j.sections[section] = piece{v, extended}
			j.hasSections = true
		}
	}
	var params []Param
	dropped := 0
	for _, name := range names {
		j := byName[name]
		var p Param
		switch {
		case j.single != nil:
			if j.hasSections {
				res.duplicate = true
			}
			p = extendedParam(name, *j.single, res)
		case j.hasSections:
			p = sectionsParam(name, j.sections, res)
		default:
			p = Param{Name: name, Value: *j.plain}
		}
		if name == "boundary" {
			res.boundary, res.hasBoundary = p.Value, true
		}
		if len(params) == maxParams {
			dropped++
			continue
		}
		p.Value, p.Truncated = cut(p.Value, maxParamValue)
		params = append(params, p)
	}
	return params, dropped
}

// splitParamName splits "title*1*" into "title", 1, true. section is -1 without a section number.
func splitParamName(name string) (base string, section int, extended, ok bool) {
	section = -1
	if strings.HasSuffix(name, "*") {
		extended = true
		name = name[:len(name)-1]
	}
	star := strings.IndexByte(name, '*')
	if star < 0 {
		return name, section, extended, name != ""
	}
	digits := name[star+1:]
	if digits == "" || len(digits) > 3 || len(digits) > 1 && digits[0] == '0' {
		return "", 0, false, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n > maxSection || name[:star] == "" {
		return "", 0, false, false
	}
	return name[:star], n, extended, true
}

// extendedParam decodes charset'language'percent-encoded.
func extendedParam(name, v string, res *mediaResult) Param {
	charset, lang, rest, ok := splitExtended(v)
	if !ok {
		res.continuation = true
		return Param{Name: name, Value: v, Undecoded: true}
	}
	return decodeExtended(name, charset, lang, rest, nil, res)
}

func splitExtended(v string) (charset, lang, rest string, ok bool) {
	q1 := strings.IndexByte(v, '\'')
	if q1 < 0 {
		return "", "", "", false
	}
	q2 := strings.IndexByte(v[q1+1:], '\'')
	if q2 < 0 {
		return "", "", "", false
	}
	return v[:q1], v[q1+1 : q1+1+q2], v[q1+2+q2:], true
}

// sectionsParam joins name*0, name*1, ... in order; a gap ends the value there and is a defect.
func sectionsParam(name string, sections map[int]piece, res *mediaResult) Param {
	keys := make([]int, 0, len(sections))
	for k := range sections {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	n := 0
	for n < len(keys) && keys[n] == n {
		n++
	}
	if n < len(keys) {
		res.continuation = true
	}
	if n == 0 {
		return Param{Name: name, Undecoded: true}
	}
	first := sections[0]
	if !first.extended {
		var b strings.Builder
		for k := 0; k < n; k++ {
			if sections[k].extended { // an extended section needs the charset that only section 0 can give
				res.continuation = true
				break
			}
			b.WriteString(sections[k].value)
		}
		return Param{Name: name, Value: b.String()}
	}
	charset, lang, rest, ok := splitExtended(first.value)
	if !ok {
		res.continuation = true
		return Param{Name: name, Value: first.value, Undecoded: true}
	}
	more := make([]piece, 0, n-1)
	for k := 1; k < n; k++ {
		more = append(more, sections[k])
	}
	return decodeExtended(name, charset, lang, rest, more, res)
}

// decodeExtended percent-decodes the first value and the extended pieces, takes plain pieces as they are, and
// converts the bytes from charset. A charset we do not convert keeps the value as written.
func decodeExtended(name, charset, lang, first string, more []piece, res *mediaResult) Param {
	var written strings.Builder
	written.WriteString(first)
	raw, ok := percentDecode(first, nil)
	for _, p := range more {
		written.WriteString(p.value)
		if !ok {
			continue
		}
		if p.extended {
			raw, ok = percentDecode(p.value, raw)
		} else {
			raw = append(raw, p.value...)
		}
	}
	p := Param{Name: name, Charset: charset, Language: lang}
	if !ok {
		res.continuation = true
		p.Value, p.Undecoded = written.String(), true
		return p
	}
	cs := charset
	if cs == "" {
		cs = "us-ascii"
	}
	s, known, valid := toUTF8(cs, raw)
	if !known {
		p.Value, p.Undecoded = written.String(), true
		return p
	}
	if !valid {
		res.continuation = true
	}
	p.Value = s
	return p
}

func percentDecode(s string, out []byte) ([]byte, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			out = append(out, s[i])
			continue
		}
		if i+2 >= len(s) {
			return out, false
		}
		h, ok1 := unhex(s[i+1])
		l, ok2 := unhex(s[i+2])
		if !ok1 || !ok2 {
			return out, false
		}
		out = append(out, h<<4|l)
		i += 2
	}
	return out, true
}

// cut shortens s to at most n bytes at a rune boundary.
func cut(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n], true
}
