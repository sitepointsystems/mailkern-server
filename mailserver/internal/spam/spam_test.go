package spam

import (
	"bytes"
	"encoding/base64"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

var now = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// load reads a test message with CRLF line ends.
func load(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.ReplaceAll(bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n"))
}

func evaluate(t *testing.T, msg []byte, in Input) Result {
	t.Helper()
	m, err := mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	in.Message, in.File, in.Now = m, bytes.NewReader(msg), now
	r, err := Evaluate(in)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func rules(r Result) []string {
	var out []string
	for _, h := range r.Hits {
		out = append(out, h.Rule)
	}
	return out
}

func TestEachRuleOnItsMessage(t *testing.T) {
	gtubeB64 := "From: t@example.org\r\nDate: Sat, 05 Dec 2026 10:00:00 +0000\r\nMessage-ID: <g@example.org>\r\nMIME-Version: 1.0\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(append([]byte("Hello.\r\n"), gtube...)) + "\r\n"
	badCharset := "From: t@example.org\r\nDate: Sat, 05 Dec 2026 10:00:00 +0000\r\nMessage-ID: <c@example.org>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\nBad \xff\xfe bytes.\r\n"
	for name, tc := range map[string]struct {
		msg   []byte
		in    Input
		want  []string
		score Score
	}{
		"ham":                {load(t, "ham.eml"), Input{}, nil, 0},
		"gtube in qp":        {load(t, "gtube.eml"), Input{}, []string{"gtube"}, GTUBEScore},
		"gtube in base64":    {[]byte(gtubeB64), Input{}, []string{"gtube"}, GTUBEScore},
		"headers":            {load(t, "headers.eml"), Input{}, []string{"date_missing", "message_id_missing", "from_name_other_address"}, 45},
		"future, two Froms":  {load(t, "future.eml"), Input{}, []string{"date_in_future", "from_multiple"}, 35},
		"html phish":         {load(t, "html-phish.eml"), Input{}, []string{"html_only", "html_little_text", "link_text_other_domain"}, 50},
		"attachments":        {load(t, "attachments.eml"), Input{}, []string{"executable_attachment", "executable_in_disk_image"}, 100},
		"a charset mismatch": {[]byte(badCharset), Input{}, []string{"charset_mismatch"}, 5},
		"envelope": {load(t, "ham.eml"), Input{NullSender: true, Recipients: 2, SPF: "fail", DMARCChecked: true, DMARCNone: true},
			[]string{"null_sender_many_recipients", "spf_fail_without_dmarc"}, 50},
		"softfail and quarantine": {load(t, "ham.eml"), Input{SPF: "softfail", DMARCChecked: true, DMARCQuarantine: true},
			[]string{"spf_softfail", "dmarc_quarantine"}, 60},
		"spf fail with a policy": {load(t, "ham.eml"), Input{SPF: "fail", DMARCChecked: true}, nil, 0},
	} {
		r := evaluate(t, tc.msg, tc.in)
		if !slices.Equal(rules(r), tc.want) || r.Score != tc.score {
			t.Fatalf("%s: %v %s, want %v %s", name, rules(r), r.Score, tc.want, tc.score)
		}
	}
}

func TestEveryRuleIsNamedAndScoredWithinTheRange(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range Rules {
		if seen[r.Name] || r.About == "" || r.Name == "" || strings.Trim(r.Name, "abcdefghijklmnopqrstuvwxyz_") != "" {
			t.Fatalf("%+v", r)
		}
		seen[r.Name] = true
		if r.Name != "gtube" && (r.Score < 1 || r.Score > 50) {
			t.Fatalf("%s scores %s", r.Name, r.Score)
		}
	}
	if len(Rules) > MaxHits {
		t.Fatal("more rules than MaxHits")
	}
}

func TestThresholds(t *testing.T) {
	d := DefaultThresholds
	for s, want := range map[Score]Outcome{0: Accept, 49: Accept, 50: Tag, 99: Tag, 100: Quarantine, 149: Quarantine, 150: Reject, GTUBEScore: Reject} {
		if got := d.Decide(s); got != want {
			t.Fatalf("%s: %s, want %s", s, got, want)
		}
	}
	// an outcome switched off: the next milder one that is on
	noReject := Thresholds{Tag: 50, Quarantine: 100, Reject: Off}
	if noReject.Decide(GTUBEScore) != Quarantine || (Thresholds{Off, Off, Off}).Decide(GTUBEScore) != Accept {
		t.Fatal("off")
	}
	for _, bad := range []Thresholds{{0, 100, 150}, {50, 50, 150}, {100, 50, Off}, {50, 100, MaxThreshold + 1}, {-2, Off, Off}} {
		if bad.Validate() == nil {
			t.Fatalf("%+v: valid", bad)
		}
	}
	for _, good := range []Thresholds{DefaultThresholds, {Off, Off, Off}, {Off, 30, Off}, {1, 2, MaxThreshold}} {
		if err := good.Validate(); err != nil {
			t.Fatalf("%+v: %v", good, err)
		}
	}
	if Score(75).String() != "7.5" || Score(10000).String() != "1000.0" || Score(-5).String() != "-0.5" {
		t.Fatal("String")
	}
}

func TestHTMLReading(t *testing.T) {
	if n := visibleRunes([]byte("<p>a &amp;  b</p><script>hidden</script><style>x</style><!-- c -->d"), 100); n != 6 {
		t.Fatalf("%d", n) // "a & b" and "d": a tag ends a word without counting as a character
	}
	ls := links([]byte(`<A HREF='https://a.example/x' class=y>Click <b>here</b></a><a href=https://b.example>https://B.example/</a><a name="x">no</a>`))
	if len(ls) != 3 || ls[0].href != "https://a.example/x" || ls[0].text != "Click here" || ls[1].href != "https://b.example" || ls[2].href != "" {
		t.Fatalf("%+v", ls)
	}
	for in, want := range map[string]string{"https://WWW.Example.com/x": "example.com", "www.example.com": "example.com", "example.com": "", "javascript:x": ""} {
		if got, _ := linkHost(in); got != want {
			t.Fatalf("%s: %q", in, got)
		}
	}
	// an unclosed comment, tag or script ends the scan without a panic
	for _, b := range []string{"<!-- x", "<a href='x", "<script>never closed", "<", "</", "<1>", strings.Repeat("<b>", 300000)} {
		_ = visibleRunes([]byte(b), 100)
		_ = links([]byte(b))
	}
}

// The budget: a message of many large parts is read at most MaxScan.
func TestTheScanBudget(t *testing.T) {
	var b strings.Builder
	b.WriteString("From: t@example.org\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=z\r\n\r\n")
	part := strings.Repeat(strings.Repeat("a", 76)+"\r\n", (MaxPartScan/78)+100)
	for i := 0; i < 12; i++ {
		b.WriteString("--z\r\nContent-Type: text/plain\r\n\r\n" + part)
	}
	b.WriteString("--z\r\nContent-Type: text/plain\r\n\r\n" + string(gtube) + "\r\n--z--\r\n")
	msg := []byte(b.String())
	m, err := mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	s := &scan{in: Input{Message: m, File: bytes.NewReader(msg), Now: now}, budget: MaxScan, decoded: map[int][]byte{}}
	total := 0
	for _, i := range s.leaves() {
		total += len(s.body(i))
	}
	if total > MaxScan || s.gtube() {
		t.Fatalf("read %d; gtube past the budget found: %v", total, s.gtube())
	}
}

// FuzzEvaluate: whatever the message, the rules end without a panic, within their limits.
func FuzzEvaluate(f *testing.F) {
	for _, name := range []string{"ham.eml", "gtube.eml", "headers.eml", "html-phish.eml", "attachments.eml"} {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, msg []byte) {
		m, err := mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits())
		if err != nil {
			return
		}
		r, err := Evaluate(Input{Message: m, File: bytes.NewReader(msg), Now: now, SPF: "fail", DMARCChecked: true, DMARCNone: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Hits) > MaxHits || r.Score < 0 {
			t.Fatalf("%+v", r)
		}
		sum := Score(0)
		for _, h := range r.Hits {
			sum += h.Score
		}
		if sum != r.Score {
			t.Fatalf("%+v", r)
		}
	})
}
