// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sieve

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

const plainMail = "Return-Path: <sender@example.org>\r\n" +
	"From: \"Sender Person\" <Sender@Example.org>\r\n" +
	"To: one@example.com, \"List\" <list@lists.example.net>\r\n" +
	"Cc: other@example.com\r\n" +
	"Subject: =?UTF-8?Q?Faktura_n=C3=A6ste_m=C3=A5ned?=\r\n" +
	"X-Mailkern-Spam: no, score=0.5\r\n" +
	"List-Id: <news.lists.example.net>\r\n" +
	"\r\n" +
	"Hello, the invoice is attached.\r\n"

const mixedMail = "From: billing@example.net\r\n" +
	"To: one@example.com\r\n" +
	"Subject: Your invoice\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=\"b1\"\r\n" +
	"\r\n" +
	"--b1\r\n" +
	"Content-Type: multipart/alternative; boundary=\"b2\"\r\n" +
	"\r\n" +
	"--b2\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Pay by Friday, please. Bel=C3=B8b: 100\r\n" +
	"--b2\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"\r\n" +
	"<p>Pay by <b>Friday</b> &amp; thank you</p><script>secretword()</script>\r\n" +
	"--b2--\r\n" +
	"--b1\r\n" +
	"Content-Type: application/pdf; name=\"invoice.pdf\"\r\n" +
	"Content-Disposition: attachment; filename=\"invoice.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"JVBERi0xLjQK\r\n" +
	"--b1--\r\n"

func mail(t *testing.T, s string) *Mail {
	t.Helper()
	m, err := NewMail(strings.NewReader(s), int64(len(s)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func run1(t *testing.T, script, msg string) Result {
	t.Helper()
	s, err := Compile(script)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	res, err := s.Run(mail(t, msg), Context{EnvelopeFrom: "sender@example.org", EnvelopeTo: "one@example.com",
		FolderExists: func(n string) bool { return n == "Work" }})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return res
}

// filed names where a result files the copy: "INBOX" for keep, else the folder (with its mailbox id), with flags.
func filed(r Result) string {
	var parts []string
	for _, f := range r.Filings {
		p := "INBOX"
		if !f.Keep {
			p = f.Folder
			if f.MailboxID != "" {
				p += "#" + f.MailboxID
			}
		}
		if len(f.Flags) > 0 {
			p += "[" + strings.Join(f.Flags, " ") + "]"
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ",")
}

// The tests a rules list needs, each true and false on the same message.
func TestTests(t *testing.T) {
	for _, c := range []struct {
		name, test, msg string
		want            bool
	}{
		{"from contains", `address :contains "from" "example.org"`, plainMail, true},
		{"from domain is, case-insensitive", `address :domain :is "from" "EXAMPLE.ORG"`, plainMail, true},
		{"from localpart", `address :localpart :is "from" "sender"`, plainMail, true},
		{"from other", `address :is "from" "someone@example.org"`, plainMail, false},
		{"to or cc", `address :is ["to","cc"] "other@example.com"`, plainMail, true},
		{"to of a list", `address :domain :is "to" "lists.example.net"`, plainMail, true},
		{"subject decoded", `header :contains "subject" "næste"`, plainMail, true},
		{"subject octet case", `header :comparator "i;octet" :contains "subject" "faktura"`, plainMail, false},
		{"subject matches", `header :matches "subject" "Faktura*måned"`, plainMail, true},
		{"subject matches ?", `header :matches "subject" "Faktur? *"`, plainMail, true},
		{"subject matches not", `header :matches "subject" "*invoice*"`, plainMail, false},
		{"header contains", `header :contains "list-id" "news.lists"`, plainMail, true},
		{"spam header we add", `header :contains "x-mailkern-spam" "no,"`, plainMail, true},
		{"exists", `exists ["list-id","subject"]`, plainMail, true},
		{"exists not", `exists ["list-id","x-nope"]`, plainMail, false},
		{"size over", `size :over 100`, plainMail, true},
		{"size under", `size :under 1K`, plainMail, true},
		{"size over 1M", `size :over 1M`, plainMail, false},
		{"body text", `body :contains "invoice is attached"`, plainMail, true},
		{"body in qp text", `body :contains "beløb"`, mixedMail, true},
		{"body html made text", `body :contains "& thank you"`, mixedMail, true},
		{"body html tags are not text", `body :contains "<b>"`, mixedMail, false},
		{"body leaves scripts out", `body :contains "secretword"`, mixedMail, false},
		{"body leaves attachments out", `body :contains "%PDF"`, mixedMail, false},
		{"body content pdf", `body :content "application/pdf" :contains "%PDF"`, mixedMail, true},
		{"body raw", `body :raw :contains "JVBERi0xLjQK"`, mixedMail, true},
		{"has attachment", `header :mime :anychild :contains "content-disposition" "attachment"`, mixedMail, true},
		{"has attachment, none", `header :mime :anychild :contains "content-disposition" "attachment"`, plainMail, false},
		{"attachment name", `header :mime :anychild :param "filename" :matches "content-disposition" "*.pdf"`, mixedMail, true},
		{"content type", `header :mime :contenttype :is "content-type" "multipart/mixed"`, mixedMail, true},
		{"content type default", `header :mime :type :is "content-type" "text"`, plainMail, true},
		{"envelope from", `envelope :domain :is "from" "example.org"`, plainMail, true},
		{"envelope to", `envelope :is "to" "one@example.com"`, plainMail, true},
		{"mailboxexists", `mailboxexists ["Work", "INBOX"]`, plainMail, true},
		{"mailboxexists not", `mailboxexists "Nope"`, plainMail, false},
		{"not", `not exists "x-nope"`, plainMail, true},
		{"allof", `allof (true, address :domain :is "from" "example.org")`, plainMail, true},
		{"anyof", `anyof (false, size :over 10M)`, plainMail, false},
		{"unicode casemap", `header :comparator "i;unicode-casemap" :contains "subject" "NÆSTE"`, plainMail, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			script := `require ["body","envelope","fileinto","mime","mailbox","comparator-i;unicode-casemap"]; if ` + c.test + ` { fileinto "Hit"; }`
			got := filed(run1(t, script, c.msg)) == "Hit"
			if got != c.want {
				t.Fatalf("%s: %v, want %v", c.test, got, c.want)
			}
		})
	}
}

// The actions: fileinto with :copy, :create, :flags and :mailboxid, keep, discard, redirect, stop, the flag
// commands and the implicit keep.
func TestActions(t *testing.T) {
	const req = `require ["fileinto","copy","imap4flags","mailbox","mailboxid"];` + "\n"
	for _, c := range []struct {
		name, script, want string
		redirects          []string
	}{
		{"nothing is implicit keep", ``, "INBOX", nil},
		{"fileinto cancels keep", `fileinto "Work";`, "Work", nil},
		{"fileinto INBOX is keep", `fileinto "inbox";`, "INBOX", nil},
		{"fileinto :copy keeps", `fileinto :copy "Work";`, "Work,INBOX", nil},
		{"one copy per folder", `fileinto "Work"; fileinto "Work"; keep; keep;`, "Work,INBOX", nil},
		{"mailboxid", `fileinto :mailboxid "fabc" :create "Work";`, "Work#fabc", nil},
		{"flags on fileinto", `fileinto :flags ["\\seen", "$Important"] "Work";`, `Work[\Seen $important]`, nil},
		{"flags variable", `addflag "\\Flagged"; addflag "a b"; removeflag "a"; fileinto "Work";`, `Work[\Flagged b]`, nil},
		{"setflag replaces", `addflag "x"; setflag "\\Seen";`, `INBOX[\Seen]`, nil},
		{"hasflag", `addflag "\\Seen"; if hasflag :is "\\seen" { fileinto "Read"; }`, `Read[\Seen]`, nil},
		{"discard", `discard;`, "", nil},
		{"discard then keep", `discard; keep;`, "INBOX", nil},
		{"stop", `fileinto "A"; stop; fileinto "B";`, "A", nil},
		{"redirect cancels keep", `redirect "Two@Example.com";`, "", []string{"two@example.com"}},
		{"redirect :copy keeps", `redirect :copy "two@example.com"; redirect :copy "two@example.com";`, "INBOX", []string{"two@example.com"}},
		{"if elsif else", `if false { fileinto "A"; } elsif true { fileinto "B"; } else { fileinto "C"; }`, "B", nil},
		{"else", `if false { fileinto "A"; } else { fileinto "C"; }`, "C", nil},
		{"multiline string", "fileinto text:\r\nWork\r\n.\r\n;", "Work\r\n", nil},
		{"comments", "# a comment\r\n/* and\r\nanother */ fileinto \"Work\"; # end", "Work", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := run1(t, req+c.script, plainMail)
			if got := filed(r); got != c.want {
				t.Fatalf("filed %q, want %q (%+v)", got, c.want, r)
			}
			if !slices.Equal(r.Redirects, c.redirects) {
				t.Fatalf("redirects %v, want %v", r.Redirects, c.redirects)
			}
		})
	}
}

// A script that cannot be used is an *Error with its line: never a run that loses mail.
func TestCompileErrors(t *testing.T) {
	for _, c := range []struct{ script, want string }{
		{`fileinto "A";`, `line 1: fileinto needs require "fileinto"`},
		{`require "vacation-seconds";`, `the extension "vacation-seconds" is not supported`},
		{"require \"fileinto\";\nkeep;\nrequire \"copy\";", "line 3: require must come before"},
		{"keep", `expected ";" or a block after keep`},
		{`if true keep;`, `if takes one test and a block`},
		{`elsif true { keep; }`, `elsif without an if`},
		{`frobnicate;`, `unknown command "frobnicate"`},
		{`if frob { keep; }`, `unknown test "frob"`},
		{`if header :is "subject" { keep; }`, `header takes 2 arguments after its tags, not 1`},
		{`if header :is :contains "s" "x" { keep; }`, `:is and :contains cannot go together`},
		{`if header "s" :is "x" { keep; }`, `the tag :is must come before`},
		{`if header :comparator "i;nope" "s" "x" { keep; }`, `the comparator "i;nope" is not supported`},
		{`if header :comparator "i;unicode-casemap" "s" "x" { keep; }`, `needs require "comparator-i;unicode-casemap"`},
		{`if address "subject" "x" { keep; }`, `it is not a field of addresses`},
		{`if size 10 { keep; }`, `size takes :over or :under`},
		{`if header :anychild "s" "x" { keep; }`, `needs require "mime"`},
		{`redirect "not an address";`, `redirect's address is not a mail address`},
		{`require "imap4flags"; addflag "\\Recent";`, `is not a flag a rule may set`},
		{`vacation "away";`, `vacation is not supported here`},
		{`reject "no";`, `reject is not supported`},
		{`keep; "dangling`, `a string is not closed`},
		{`/* open`, `a /* comment is not closed`},
		{`if size :over 99999999999999999999 { keep; }`, `a number is too large`},
		{"if true {\n keep;\n", `line 3: expected "}"`},
		{"\xff", `the script is not UTF-8`},
	} {
		_, err := Compile(c.script)
		var se *Error
		if !errors.As(err, &se) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", c.script, err, c.want)
		}
	}
	if _, err := Compile(strings.Repeat(" ", MaxScriptSize+1)); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a script over the size: %v", err)
	}
	if _, err := Compile(strings.Repeat("keep;", MaxNodes+1)); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("a script over the rules count: %v", err)
	}
	deep := strings.Repeat("if true {", MaxDepth+2) + strings.Repeat("}", MaxDepth+2)
	if _, err := Compile(deep); err == nil || !strings.Contains(err.Error(), "nest deeper") {
		t.Errorf("a script nested too deep: %v", err)
	}
	s, err := Compile(`require ["copy"]; redirect "A@example.com"; redirect :copy "b@example.com"; redirect "a@example.com";`)
	if err != nil || !slices.Equal(s.RedirectAddresses(), []string{"a@example.com", "b@example.com"}) || !slices.Equal(s.Requires(), []string{"copy"}) {
		t.Fatalf("%v %v", s, err)
	}
}

// The limits of a run: redirects, and the time and work no script and no message may pass.
func TestRunLimits(t *testing.T) {
	var b strings.Builder
	b.WriteString(`require "copy";`)
	for i := 0; i <= MaxRedirects; i++ {
		b.WriteString(`redirect :copy "u` + string(rune('a'+i)) + `@example.com";`)
	}
	s, err := Compile(b.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(mail(t, plainMail), Context{}); !errors.Is(err, ErrTooManyRedir) {
		t.Fatalf("%v", err)
	}

	// a pattern that backtracks on a long value runs out of work, not of time
	long := "From: a@example.org\r\nSubject: " + strings.Repeat("a", 60000) + "\r\n\r\nx\r\n"
	pat := "*" + strings.Repeat("a", 4000) + "b"
	s, err = Compile(`require "fileinto"; if header :matches "subject" ["` + pat + `","` + pat + `"] { fileinto "X"; }`)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := s.Run(mail(t, long), Context{}); !errors.Is(err, ErrTooSlow) {
		t.Fatalf("%v", err)
	}
	if d := time.Since(start); d > 5*RunTime {
		t.Fatalf("the run took %v", d)
	}

	// and a clock past the deadline ends a run
	n := 0
	clock := func() time.Time { n++; return time.Unix(int64(n)*10, 0) }
	s, _ = Compile(strings.Repeat("keep;", 200))
	if _, err := s.Run(mail(t, plainMail), Context{Now: clock}); !errors.Is(err, ErrTooSlow) {
		t.Fatalf("%v", err)
	}
}

// The example in docs/JMAP-RULES.md, as the webmail would write it, compiles and files as the page says.
func TestTheWebmailExample(t *testing.T) {
	const script = `require ["fileinto", "mailboxid", "imap4flags", "copy", "body", "mime"];

# Mailkern webmail rules v1
# rule: Invoices
if allof (address :domain :is "from" "billing.example.net",
          header :mime :anychild :contains "content-disposition" "attachment") {
  addflag "$invoice";
  fileinto :mailboxid "f0b8e0c3e9a8d4a1b9f0f0e1d2c3b4a59" "Bills";
  stop;
}
# rule: Newsletters
if header :contains "list-id" "news.example.org" {
  fileinto :flags ["\\Seen"] :mailboxid "f6c3a0e1b2d34c5e8f9a0b1c2d3e4f5a6" "Newsletters";
}
`
	invoice := strings.Replace(mixedMail, "From: billing@example.net", "From: billing@billing.example.net", 1)
	if got := filed(run1(t, script, invoice)); got != "Bills#f0b8e0c3e9a8d4a1b9f0f0e1d2c3b4a59[$invoice]" {
		t.Fatalf("%q", got)
	}
	news := strings.Replace(plainMail, "news.lists.example.net", "news.example.org", 1)
	if got := filed(run1(t, script, news)); got != `Newsletters#f6c3a0e1b2d34c5e8f9a0b1c2d3e4f5a6[\Seen]` {
		t.Fatalf("%q", got)
	}
	if got := filed(run1(t, script, plainMail)); got != "INBOX" {
		t.Fatalf("%q", got)
	}
}

func TestGlob(t *testing.T) {
	budget := 1 << 20
	for _, c := range []struct {
		s, p string
		want bool
	}{
		{"", "", true}, {"", "*", true}, {"a", "", false}, {"abc", "a*c", true}, {"abc", "a?c", true},
		{"ac", "a?c", false}, {"a*c", `a\*c`, true}, {"abc", `a\*c`, false}, {"a?c", `a\?c`, true},
		{"æøå", "???", true}, {"aXbXc", "*b*", true}, {"mississippi", "*ss*ss*", true}, {"abc", "*d", false},
	} {
		if got := glob(c.s, c.p, false, &budget); got != c.want {
			t.Errorf("glob(%q, %q) = %v", c.s, c.p, got)
		}
	}
	if !glob("æ", "??", true, &budget) || glob("æ", "?", true, &budget) {
		t.Error("i;octet counts octets")
	}
}

func TestMailAddress(t *testing.T) {
	for in, want := range map[string]string{"Two@Example.COM": "two@example.com", " a.b+c@x-y.example ": "a.b+c@x-y.example"} {
		if got, ok := mailAddress(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "a", "@x", "a@", "a@b@c", "a b@c", "<a@b>", "a@-b.c", "a@b..c", `"a"@b`, "a@b_c"} {
		if _, ok := mailAddress(bad); ok {
			t.Errorf("%q passed", bad)
		}
	}
}

func FuzzCompile(f *testing.F) {
	f.Add(`require ["fileinto","imap4flags"]; if header :contains "subject" "x" { fileinto :flags "\\Seen" "A"; stop; }`)
	f.Add("fileinto text:\r\n..x\r\n.\r\n;")
	f.Add(`if anyof (not exists "a", size :over 1K) { discard; } else { keep; }`)
	f.Fuzz(func(t *testing.T, src string) {
		s, err := Compile(src)
		if err != nil {
			var se *Error
			if !errors.As(err, &se) {
				t.Fatalf("not an *Error: %v", err)
			}
			return
		}
		if _, err := s.Run(mail(t, mixedMail), Context{}); err != nil && !errors.Is(err, ErrTooSlow) && !errors.Is(err, ErrTooManyRedir) {
			t.Fatalf("run: %v", err)
		}
	})
}

// htmlMail is a message whose only text is an html part holding html.
func htmlMail(html string) string {
	return "From: sender@example.org\r\nTo: one@example.com\r\nSubject: x\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n" + html + "\r\n"
}

// #835 fix: a character whose lower case is shorter (the Kelvin sign, I with a dot, the Ohm sign) before a tag made
// htmlToText index past the end of its lower-cased copy and panic, for every body :text test on such a mail.
func TestBodyTextWithShorterLowerCase(t *testing.T) {
	for _, c := range []struct {
		name, html, word string
		want             bool
	}{
		{"kelvin sign", "K<b>x</b>", "x", true},
		{"two kelvin signs before the last tag", "xKK<b>", "x", true},
		{"kelvin sign, tag is not text", "K<b>x</b>", "<b>", false},
		{"I with a dot, script left out", "İ<script>x</script>y", "x", false},
		{"I with a dot, text after the script", "İ<script>x</script>y", "y", true},
		{"ohm sign, style left out", "Ω<style>x</style>y", "x", false},
		{"ohm sign, text after the style", "Ω<style>x</style>y", "y", true},
		{"many before an unclosed script", strings.Repeat("K", 50) + "<SCRIPT>x", "x", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			script := `require ["body","fileinto"]; if body :text :contains "` + c.word + `" { fileinto "Hit"; }`
			if got := filed(run1(t, script, htmlMail(c.html))) == "Hit"; got != c.want {
				t.Fatalf("%q in %q: %v, want %v", c.word, c.html, got, c.want)
			}
		})
	}
}

// FuzzHTMLToText: no input panics, and the text of a script or style element after plain text (no tag, entity or
// angle bracket of its own) never reaches the output.
func FuzzHTMLToText(f *testing.F) {
	for _, s := range []string{"K<b>", "İ<script>x</script>y", "Ω<style>x</style>y", "<p>a &amp; b</p>", "<", "a<b", "<SCRIPT>", "K<scrKpt>", "KİΩ"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_ = htmlToText(s)
		const marker = "mkfuzzsecret"
		if strings.ContainsAny(s, "<>&") || strings.Contains(s, marker) {
			return
		}
		for _, tag := range []string{"script", "style", "SCRIPT", "Style"} {
			wrapped := s + "<" + tag + ">" + marker + "</" + tag + ">" + s
			if out := htmlToText(wrapped); strings.Contains(out, marker) || strings.Contains(out, "<") {
				t.Fatalf("tag text reached the output: %q gave %q", wrapped, out)
			}
		}
	})
}
