// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// Apple Mail on an iPhone that hangs or shows an empty mail (#2483): bodies in every structure mail comes in, answers
// a phone on a slow line can take, and what the request log says of them (requestlog_test.go).

// structured is a message with the given content type and body.
func structured(subject, contentType, body string) string {
	return "From: news@example.com\r\nTo: phone@mail.example.com\r\nSubject: " + subject +
		"\r\nDate: Mon, 7 Dec 2026 10:00:00 +0000\r\nMIME-Version: 1.0\r\nContent-Type: " + contentType + "\r\n\r\n" + body
}

// parts is a multipart body; each part is its header lines, an empty line and its text.
func parts(boundary string, list ...string) string {
	var b strings.Builder
	for _, p := range list {
		b.WriteString("--" + boundary + "\r\n" + p + "\r\n")
	}
	return b.String() + "--" + boundary + "--\r\n"
}

const (
	textPart = "Content-Type: text/plain; charset=utf-8\r\n\r\n"
	htmlPart = "Content-Type: text/html; charset=utf-8\r\n\r\n"
	pdfPart  = "Content-Type: application/pdf; name=\"a.pdf\"\r\nContent-Disposition: attachment; filename=\"a.pdf\"\r\n\r\n%PDF-1.4"
)

func nested(kind, boundary string, list ...string) string {
	return "Content-Type: multipart/" + kind + "; boundary=\"" + boundary + "\"\r\n\r\n" + parts(boundary, list...)
}

// bodyOptions asks for a body as iOS does: HTML or plain text cut at a size, or the whole MIME message.
func bodyOptions(kind string) *Node {
	return E("AirSync:Options", T("AirSync:FilterType", "0"), T("AirSync:MIMESupport", "2"),
		E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", kind), T("AirSyncBase:TruncationSize", "500000")))
}

// A body shows every text a person can read in another mail program, whatever the structure and the form asked for.
func TestBodyIsNeverEmpty(t *testing.T) {
	mixed := `multipart/mixed; boundary="m"`
	alternative := `multipart/alternative; boundary="m"`
	manyFields := strings.Repeat("X-Trace: hop\r\n", 1100) // beyond the parser's limits
	cases := []struct {
		name, msg string
		want      []string // in the HTML and in the plain body, in this order
		atts      int
	}{
		{"an empty text before the HTML", structured("s1", mixed, parts("m", textPart+"\r\n", htmlPart+"<p>Hello-one</p>")), []string{"Hello-one"}, 0},
		{"an empty text, a file, the text", structured("s2", mixed, parts("m", textPart+" \r\n", pdfPart, textPart+"Hello-two")), []string{"Hello-two"}, 1},
		{"a text and then HTML", structured("s3", mixed, parts("m", textPart+"First-three", htmlPart+"<p>Second-three</p>")), []string{"First-three", "Second-three"}, 0},
		{"a list's footer", structured("s4", mixed, parts("m", htmlPart+"<p>Body-four</p>", textPart+"Footer-four")), []string{"Body-four", "Footer-four"}, 0},
		{"alternative, empty HTML", structured("s5", alternative, parts("m", textPart+"Hello-five", htmlPart+"<html><body>&nbsp;</body></html>")), []string{"Hello-five"}, 0},
		{"alternative, empty text", structured("s6", alternative, parts("m", textPart+"\r\n", htmlPart+"<p>Hello-six</p>")), []string{"Hello-six"}, 0},
		{"alternative with a related part", structured("s7", alternative, parts("m", textPart+"\r\n", nested("related", "r", htmlPart+"<p>Hello-seven</p>",
			"Content-Type: image/png\r\nContent-ID: <pic>\r\n\r\npng"))), []string{"Hello-seven"}, 1},
		{"Apple Mail with a file between", structured("s8", alternative, parts("m", textPart+"\r\n",
			nested("mixed", "x", htmlPart+"<p>Before-eight</p>", pdfPart, htmlPart+"<p>After-eight</p>"))), []string{"Before-eight", "After-eight"}, 1},
		{"HTML only", structured("s9", "text/html; charset=utf-8", "<p>Hello-nine</p>"), []string{"Hello-nine"}, 0},
		{"an unknown charset", structured("s10", "text/plain; charset=x-unknown-7", "Hello-ten"), []string{"Hello-ten"}, 0},
		{"a header beyond the limits", manyFields + structured("s11", "text/plain", "Hello-eleven"), []string{"Hello-eleven"}, 0},
		{"a named text file stays a file", structured("s12", mixed, parts("m", textPart+"Hello-twelve",
			"Content-Type: text/plain; name=\"notes.txt\"\r\n\r\nin the file")), []string{"Hello-twelve"}, 1},
	}
	c := newMailClient(t)
	byID := map[string]int{}
	for i, tc := range cases {
		m := c.add("INBOX", tc.msg, time.Now().Add(-time.Duration(i)*time.Minute), 0)
		byID[itemID(c.ids["INBOX"], m.UID)] = i
	}
	for _, kind := range []string{"1", "2", "4"} {
		_, all := c.drain("INBOX", c.prime("INBOX", bodyOptions(kind)))
		if len(all) != len(cases) {
			t.Fatalf("type %s: %d of %d messages", kind, len(all), len(cases))
		}
		for _, add := range all {
			tc := cases[byID[add.ChildText("AirSync:ServerId")]]
			app := add.Child("AirSync:ApplicationData")
			body := app.Child("AirSyncBase:Body")
			data := body.ChildText("AirSyncBase:Data")
			if d := body.Child("AirSyncBase:Data"); d != nil && len(d.Opaque) > 0 {
				data = string(d.Opaque)
			}
			at := 0
			for _, w := range tc.want {
				i := strings.Index(data[at:], w)
				if i < 0 {
					t.Errorf("%s, type %s: %q is missing in %.300q", tc.name, kind, w, data)
					break
				}
				at += i
			}
			if kind != "4" && strings.Contains(data, "in the file") {
				t.Errorf("%s, type %s: the file's text is in the body", tc.name, kind)
			}
			if n := len(app.Child("AirSyncBase:Attachments").childrenOrNil()); kind != "4" && n != tc.atts {
				t.Errorf("%s, type %s: %d attachments, want %d", tc.name, kind, n, tc.atts)
			}
		}
	}
}

// newsletter is an HTML mail of about size bytes with an empty text part, as many senders write them.
func newsletter(n, size int) string {
	row := "<tr><td style=\"padding:0 12px\">News of the week, row after row</td></tr>\r\n"
	return structured("Newsletter "+strconv.Itoa(n), `multipart/mixed; boundary="m"`, parts("m", textPart+"\r\n",
		htmlPart+"<html><body><p>Letter-"+strconv.Itoa(n)+"-start</p><table>"+strings.Repeat(row, size/len(row))+"</table><p>Letter-"+strconv.Itoa(n)+"-end</p></body></html>"))
}

// TestIPhoneLargeMailWalk is Apple Mail's round over an inbox of long HTML mail: FolderSync, Sync until nothing is
// left, a mail opened (ItemOperations), a Search, and a Ping that tells of new mail. No answer holds much more than
// maxSyncBytes, and every mail arrives once, with its body.
func TestIPhoneLargeMailWalk(t *testing.T) {
	c := newMailClient(t)
	const mails, size = 24, 300 << 10
	want := map[string]int{}
	for i := range mails {
		m := c.add("INBOX", newsletter(i, size), time.Now().Add(-time.Duration(i)*time.Hour), 0)
		want[itemID(c.ids["INBOX"], m.UID)] = i
	}
	folderClient{t, c.h, c.key}.sync("0")
	key := c.prime("INBOX", bodyOptions("2"))
	seenIDs := map[string]bool{}
	answers := 0
	for more := true; more; answers++ {
		w, out := do(t, c.h, call{query: query("Sync"), user: testUser, pass: testPW, version: c.version, policyKey: c.key,
			body: E("AirSync:Sync", E("AirSync:Collections", collection(c.ids["INBOX"], key, T("AirSync:WindowSize", "100"))))})
		if n := w.Body.Len(); n > maxSyncBytes+2*size {
			t.Fatalf("answer %d has %d bytes", answers, n)
		}
		got := out.Child("AirSync:Collections").Child("AirSync:Collection")
		list := commands(got, "Add")
		if got.ChildText("AirSync:Status") != syncOK || len(list) == 0 {
			t.Fatalf("answer %d: status %s, %d mails", answers, got.ChildText("AirSync:Status"), len(list))
		}
		for _, a := range list {
			id := a.ChildText("AirSync:ServerId")
			n, known := want[id]
			data := a.Child("AirSync:ApplicationData").Child("AirSyncBase:Body").ChildText("AirSyncBase:Data")
			if !known || seenIDs[id] || !strings.Contains(data, fmt.Sprintf("Letter-%d-start", n)) || !strings.Contains(data, fmt.Sprintf("Letter-%d-end", n)) {
				t.Fatalf("mail %s: known %v, seen before %v, %d bytes of body", id, known, seenIDs[id], len(data))
			}
			seenIDs[id] = true
		}
		key, more = got.ChildText("AirSync:SyncKey"), got.Child("AirSync:MoreAvailable") != nil
	}
	if len(seenIDs) != mails || answers < 3 {
		t.Fatalf("%d of %d mails in %d answers", len(seenIDs), mails, answers)
	}

	// opened
	id := slices.Sorted(func(yield func(string) bool) {
		for k := range want {
			if !yield(k) {
				return
			}
		}
	})[0]
	collID, uid, _ := strings.Cut(id, ":")
	_, out := c.post("ItemOperations", E("ItemOperations:ItemOperations", E("ItemOperations:Fetch", T("ItemOperations:Store", "Mailbox"),
		T("AirSync:CollectionId", collID), T("AirSync:ServerId", collID+":"+uid),
		E("ItemOperations:Options", E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "2"))))))
	f := out.Child("ItemOperations:Response").Child("ItemOperations:Fetch")
	if data := f.Child("ItemOperations:Properties").Child("AirSyncBase:Body").ChildText("AirSyncBase:Data"); f.ChildText("ItemOperations:Status") != ioOK ||
		!strings.Contains(data, fmt.Sprintf("Letter-%d-end", want[id])) {
		t.Fatalf("opened: status %s, %d bytes", f.ChildText("ItemOperations:Status"), len(data))
	}

	// searched, a Range after the other: each says how far it came
	next := 0
	for i := 0; next < mails; i++ {
		_, out := c.post("Search", E("Search:Search", E("Search:Store", T("Search:Name", "Mailbox"),
			E("Search:Query", E("Search:And", T("AirSync:Class", "Email"), T("Search:FreeText", "newsletter"))),
			E("Search:Options", T("Search:Range", fmt.Sprintf("%d-99", next)), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "2"))))))
		st := out.Child("Search:Response").Child("Search:Store")
		results := 0
		for _, r := range st.childrenOrNil() {
			if r.Name == "Search:Result" {
				results++
			}
		}
		if results == 0 || st.ChildText("Search:Range") != fmt.Sprintf("%d-%d", next, next+results-1) || st.ChildText("Search:Total") != strconv.Itoa(mails) ||
			results*size > maxSyncBytes+2*size {
			t.Fatalf("search from %d: %d results, Range %s, Total %s", next, results, st.ChildText("Search:Range"), st.ChildText("Search:Total"))
		}
		next += results
	}

	// told of new mail
	ping := c.pingAsync(pingReq(600, [2]string{c.ids["INBOX"], "Email"}))
	waitHeld(t, c.h, 1)
	c.add("INBOX", newsletter(99, size), time.Now(), 0)
	pingStatus(t, await(t, ping, 5*time.Second), pingChanges)
	if _, all := c.drain("INBOX", key); len(all) != 1 {
		t.Fatalf("after the Ping: %d", len(all))
	}
}

// slowRender makes rendering a message take a time on the handler's clock.
func slowRender(t *testing.T, h *Handler, each time.Duration) {
	base := time.Now()
	var passed time.Duration
	h.now = func() time.Time { return base.Add(passed) }
	render := renderHook
	renderHook = func(mm *mailMsg, colID string, opts syncOptions, version string, drafts bool) *Node {
		passed += each
		return render(mm, colID, opts, version, drafts)
	}
	t.Cleanup(func() { renderHook = render })
}

// Work that takes long is answered in parts, each with at least one mail, so a phone always comes further.
func TestSyncEndsByTime(t *testing.T) {
	for _, tc := range []struct {
		name string
		each time.Duration
		want []int
	}{
		{"two seconds a mail", 2 * time.Second, []int{3, 3, 1}},
		{"a mail slower than the limit", 2 * maxSyncWork, []int{1, 1, 1, 1, 1, 1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newMailClient(t)
			for i := range 7 {
				c.add("INBOX", plainMessage("Mail "+strconv.Itoa(i), "Text"), time.Now().Add(-time.Duration(i)*time.Hour), 0)
			}
			key := c.prime("INBOX", nil)
			slowRender(t, c.h, tc.each)
			var got []int
			for more := true; more && len(got) < 10; {
				a := c.syncOne(collection(c.ids["INBOX"], key))
				got = append(got, len(commands(a, "Add")))
				key, more = a.ChildText("AirSync:SyncKey"), a.Child("AirSync:MoreAvailable") != nil
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("mails in each answer: %v, want %v", got, tc.want)
			}
		})
	}
}

// One budget for the whole answer: contacts with long notes are bounded too, and a folder that gets no room says
// there is more.
func TestSyncBudgetIsForTheWholeAnswer(t *testing.T) {
	c := newPIMClient(t)
	const people, note = 12, 400 << 10
	for i := range people {
		card := strings.Replace(sampleCard, "UID:0f1c", fmt.Sprintf("NOTE:%s\r\nUID:%04d", strings.Repeat("n", note), i), 1)
		if _, err := c.cards.CreateCard(c.mb, c.defaultBook(), []byte(card)); err != nil {
			t.Fatal(err)
		}
	}
	c.add("INBOX", plainMessage("Waiting", "Text"), time.Now(), 0)
	people9, inbox := c.prime("type:9", bodyOptions("1")), c.prime("INBOX", nil)
	contacts, mails := 0, 0
	for i := 0; ; i++ {
		w, out := do(t, c.h, call{query: query("Sync"), user: testUser, pass: testPW, version: c.version, policyKey: c.key,
			body: E("AirSync:Sync", E("AirSync:Collections", collection(c.ids["type:9"], people9), collection(c.ids["INBOX"], inbox)))})
		if w.Body.Len() > maxSyncBytes+2*note {
			t.Fatalf("answer %d has %d bytes", i, w.Body.Len())
		}
		if out == nil || i > people {
			break
		}
		more := false
		for _, coll := range out.Child("AirSync:Collections").childrenOrNil() {
			n := len(commands(coll, "Add"))
			more = more || coll.Child("AirSync:MoreAvailable") != nil
			if coll.ChildText("AirSync:CollectionId") == c.ids["INBOX"] {
				inbox, mails = coll.ChildText("AirSync:SyncKey"), mails+n
				if i == 0 && (n != 0 || coll.Child("AirSync:MoreAvailable") == nil) {
					t.Fatalf("the inbox after a full answer: %d mails, more %v", n, coll.Child("AirSync:MoreAvailable") != nil)
				}
			} else {
				people9, contacts = coll.ChildText("AirSync:SyncKey"), contacts+n
			}
		}
		if !more {
			break
		}
	}
	if contacts != people || mails != 1 {
		t.Fatalf("%d of %d contacts, %d mails", contacts, people, mails)
	}
}

// deadlines is a response that remembers its write deadline.
type deadlines struct {
	*httptest.ResponseRecorder
	at time.Time
}

func (d *deadlines) SetWriteDeadline(t time.Time) error { d.at = t; return nil }

// An answer has its own time to reach the phone, from when it is ready, and more the larger it is.
func TestAnswerGetsTimeToArrive(t *testing.T) {
	for _, tc := range []struct {
		size int
		want time.Duration
	}{{0, time.Minute}, {2 << 20, time.Minute + 128*time.Second}, {1 << 30, 15 * time.Minute}} {
		if got := timeToAnswer(tc.size); got != tc.want {
			t.Errorf("%d bytes: %s, want %s", tc.size, got, tc.want)
		}
	}

	c := newMailClient(t)
	c.add("INBOX", newsletter(1, 1<<20), time.Now(), 0)
	key := c.prime("INBOX", E("AirSync:Options", E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "2"))))
	body, err := Encode(E("AirSync:Sync", E("AirSync:Collections", collection(c.ids["INBOX"], key))))
	if err != nil {
		t.Fatal(err)
	}
	request := func(url string) *http.Request {
		r, err := http.NewRequest(http.MethodPost, url+Path+"?"+query("Sync"), strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		r.SetBasicAuth(testUser, testPW)
		r.Header.Set("MS-ASProtocolVersion", c.version)
		r.Header.Set("X-MS-PolicyKey", c.key)
		r.Header.Set("Content-Type", contentType)
		return r
	}
	w := &deadlines{ResponseRecorder: httptest.NewRecorder()}
	before := time.Now()
	c.h.ServeHTTP(w, request(""))
	if got := w.at.Sub(before); w.Body.Len() < 1<<20 || got < timeToAnswer(1<<20) {
		t.Fatalf("%d bytes have %s", w.Body.Len(), got)
	}

	// over a connection whose own write timeout has passed when the answer is ready
	render := renderHook
	renderHook = func(mm *mailMsg, colID string, opts syncOptions, version string, drafts bool) *Node {
		time.Sleep(300 * time.Millisecond)
		return render(mm, colID, opts, version, drafts)
	}
	t.Cleanup(func() { renderHook = render })
	srv := httptest.NewUnstartedServer(c.h)
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	defer srv.Close()
	resp, err := srv.Client().Do(request(srv.URL))
	if err != nil {
		t.Fatalf("the answer was cut: %v", err)
	}
	defer resp.Body.Close()
	var got strings.Builder
	if err := resp.Write(&got); err != nil || !strings.Contains(got.String(), "Letter-1-end") {
		t.Fatalf("the answer was cut after %d bytes: %v", got.Len(), err)
	}
}

// A reply whose own text comes in parts (Apple Mail with a file between) gets the original once, below the last part.
func TestSmartReplyInPartsQuotesOnce(t *testing.T) {
	for _, tc := range []struct{ name, first, last string }{
		{"HTML last", textPart + "Top-line", htmlPart + "<p>Last-line</p>"},
		{"text last", htmlPart + "<p>Top-line</p>", textPart + "Last-line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newMailClient(t)
			sub := &fakeSubmitter{}
			c.h.SetSubmitter(sub)
			orig := c.add("INBOX", htmlMessage("Quarterly report", "parts@example.com"), time.Now(), ext.FlagSeen)
			c.drain("INBOX", c.prime("INBOX", nil))
			mime := "From: phone@mail.example.com\r\nTo: alice@example.com\r\nSubject: Re: Quarterly report\r\nMIME-Version: 1.0\r\n" +
				"Content-Type: multipart/mixed; boundary=\"m\"\r\n\r\n" + parts("m", tc.first, pdfPart, tc.last)
			if _, out := c.post("SmartReply", aospCompose("SmartReply", "p1", E("ComposeMail:Source", T("ComposeMail:FolderId", c.ids["INBOX"]),
				T("ComposeMail:ItemId", itemID(c.ids["INBOX"], orig.UID))), mime)); out != nil {
				t.Fatalf("%+v", out)
			}
			text, html := sentTexts(t, sub.msg)
			all := text + html
			if n := strings.Count(text, "The numbers are in.") + strings.Count(html, "The numbers are <b>in</b>."); n != 1 || !strings.Contains(all, "Top-line") {
				t.Fatalf("the original is there %d times:\n%s", n, sub.msg)
			}
			quotedInHTML := strings.Contains(html, "The numbers are")
			if quotedInHTML != (tc.name == "HTML last") {
				t.Fatalf("the original is not below the last part:\n%s", sub.msg)
			}
		})
	}
}

var errTest = errors.New("the file could not be read")
