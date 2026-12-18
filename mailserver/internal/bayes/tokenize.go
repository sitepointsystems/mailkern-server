package bayes

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of what one message gives the filter.
const (
	// MaxText is the most bytes of text read from one message: the subject, the From addresses, the bodies and
	// the attachments' names together. The rest is not read.
	MaxText = 512 << 10
	// MaxSubject is the most bytes of the subject read.
	MaxSubject = 1000
	// MaxMessageTokens is the most distinct tokens taken from one message; the rest are left out.
	MaxMessageTokens = 3000
	// MaxAddresses and MaxAttachments bound the From addresses and attachments read.
	MaxAddresses   = 8
	MaxAttachments = 50
)

// Words shorter than minWord runes are left out; longer than maxWord they become a "skip" token of their first
// rune and length, as in SpamBayes, so long strings of noise do not fill the database.
const (
	minWord = 3
	maxWord = 20
	// maxHostLabels is how many parent domains of a link's host are tokens: "url:a.b.example.com" also gives
	// "url:b.example.com" and "url:example.com".
	maxHostLabels = 4
)

// Text is what the filter reads of a message. The caller takes it from the parsed message (package spam,
// BayesText): the decoded subject, the From addresses, the readable text of each body that is not an attachment
// (HTML as the text a reader sees), and each attachment's file name and content type.
type Text struct {
	Subject     string
	From        []string
	Bodies      []string
	Attachments []Attachment
}

// Attachment is an attachment's file name, in lower case, and its content type, such as "application/pdf".
type Attachment struct {
	Name, Type string
}

// Tokenize gives the distinct tokens of a message, at most MaxMessageTokens, in the order first seen. Words are
// split at white space, in lower case, with the punctuation around them taken off. Subject words, From
// addresses and their domains, link hosts, address domains and attachments have their own prefix, so "free" in a
// subject is another token than "free" in a body.
func Tokenize(t Text) []Token {
	k := tokenizer{budget: MaxText, seen: make(map[Token]struct{})}
	k.words("subject:", cut(t.Subject, MaxSubject))
	for i, a := range t.From {
		if i >= MaxAddresses {
			break
		}
		a = strings.ToLower(k.take(a))
		if at := strings.LastIndexByte(a, '@'); at > 0 && at < len(a)-1 {
			k.add("from:" + a)
			k.add("from-domain:" + a[at+1:])
		}
	}
	for i, a := range t.Attachments {
		if i >= MaxAttachments {
			break
		}
		name := strings.ToLower(k.take(a.Name))
		if dot := strings.LastIndexByte(name, '.'); dot >= 0 && len(name)-dot <= 10 {
			k.add("attach-ext:" + name[dot+1:])
		}
		if typ := strings.ToLower(k.take(a.Type)); typ != "" {
			k.add("attach-type:" + typ)
		}
	}
	for _, b := range t.Bodies {
		k.words("", b)
	}
	return k.out
}

type tokenizer struct {
	budget int
	seen   map[Token]struct{}
	out    []Token
}

// take gives as much of s as the budget allows, and spends it.
func (k *tokenizer) take(s string) string {
	s = cut(s, max(k.budget, 0))
	k.budget -= len(s)
	return s
}

func (k *tokenizer) add(s string) {
	if len(k.out) >= MaxMessageTokens {
		return
	}
	t := HashToken(s)
	if _, ok := k.seen[t]; ok {
		return
	}
	k.seen[t] = struct{}{}
	k.out = append(k.out, t)
}

func (k *tokenizer) words(prefix, text string) {
	text = k.take(text)
	for len(text) > 0 && len(k.out) < MaxMessageTokens {
		i := strings.IndexFunc(text, notSpace)
		if i < 0 {
			return
		}
		text = text[i:]
		j := strings.IndexFunc(text, unicode.IsSpace)
		if j < 0 {
			j = len(text)
		}
		k.word(prefix, text[:j])
		text = text[j:]
	}
}

func notSpace(r rune) bool { return !unicode.IsSpace(r) }

// word turns one white-space separated word into its token.
func (k *tokenizer) word(prefix, w string) {
	w = strings.ToValidUTF8(strings.ToLower(w), "�")
	if strings.Contains(w, "://") || strings.HasPrefix(w, "www.") {
		k.host(w)
		return
	}
	w = strings.TrimFunc(w, notWordRune)
	if at := strings.IndexByte(w, '@'); at > 0 && at == strings.LastIndexByte(w, '@') && at < len(w)-1 {
		k.add("email:" + w[at+1:])
		return
	}
	switch n := utf8.RuneCountInString(w); {
	case n < minWord:
	case n > maxWord:
		r, _ := utf8.DecodeRuneInString(w)
		k.add("skip:" + string(r) + " " + strconv.Itoa(len(w)/10*10))
	default:
		k.add(prefix + w)
	}
}

// host gives the tokens of a link's host and its parent domains.
func (k *tokenizer) host(w string) {
	if i := strings.Index(w, "://"); i >= 0 {
		w = w[i+3:]
	}
	if i := strings.IndexAny(w, "/?#\\\"'<>"); i >= 0 {
		w = w[:i]
	}
	if i := strings.LastIndexByte(w, '@'); i >= 0 {
		w = w[i+1:]
	}
	if i := strings.LastIndexByte(w, ':'); i >= 0 && !strings.Contains(w[i:], "]") {
		w = w[:i]
	}
	w = strings.TrimSuffix(strings.TrimPrefix(w, "www."), ".")
	if w == "" || len(w) > 253 {
		return
	}
	k.add("url:" + w)
	for n := 0; n < maxHostLabels; n++ {
		dot := strings.IndexByte(w, '.')
		if dot < 0 || strings.IndexByte(w[dot+1:], '.') < 0 {
			return // the last two labels are the last token
		}
		w = w[dot+1:]
		k.add("url:" + w)
	}
}

// notWordRune is what is taken off around a word: anything but a letter, a digit or a currency sign.
func notWordRune(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.Is(unicode.Sc, r)
}

// cut gives at most n bytes of s, ending on a whole rune.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
