package jmapd

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// upload posts body as user to the account's upload URL.
func (ts *testServer) uploadAs(t *testing.T, user, pass, account, body, contentType string) reply {
	t.Helper()
	return ts.call(t, http.MethodPost, "/jmap/upload/"+account+"/", body, user, pass, map[string]string{"Content-Type": contentType})
}

func downloadPath(account, blobID, name, accept string) string {
	return "/jmap/download/" + account + "/" + blobID + "/" + url.PathEscape(name) + "?accept=" + url.QueryEscape(accept)
}

// Upload and download: the answer of an upload, a download's headers, ranges, other accounts, message and part
// blobs, and a message gone.
func TestUploadAndDownload(t *testing.T) {
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	r := ts.uploadAs(t, userOne, passOne, a, "Notes for the week.\r\n", "text/plain; charset=utf-8; x=\"y\"")
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	up := r.json(t)
	blobID, _ := up["blobId"].(string)
	if up["accountId"] != a || !strings.HasPrefix(blobID, "U") || up["type"] != "text/plain; charset=utf-8" || up["size"] != 21.0 {
		t.Fatalf("%v", up)
	}
	if r := ts.uploadAs(t, userOne, passOne, a, "x", "not a type"); r.json(t)["type"] != "application/octet-stream" {
		t.Fatalf("%s", r.body)
	}

	r = ts.call(t, http.MethodGet, downloadPath(a, blobID, "Notizen für die Woche.txt", "text/html"), "", userOne, passOne, nil)
	if r.status != 200 || string(r.body) != "Notes for the week.\r\n" {
		t.Fatalf("%d %q", r.status, r.body)
	}
	for k, want := range map[string]string{
		"Content-Type":            "text/html",
		"Content-Disposition":     "attachment; filename*=utf-8''Notizen%20f%C3%BCr%20die%20Woche.txt",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
		"Content-Length":          "21",
	} {
		if got := r.header.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
	r = ts.call(t, http.MethodGet, downloadPath(a, blobID, "n.txt", ""), "", userOne, passOne, map[string]string{"Range": "bytes=0-4"})
	if r.status != 206 || string(r.body) != "Notes" || r.header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("a range: %d %q %v", r.status, r.body, r.header)
	}
	if r := ts.call(t, http.MethodHead, downloadPath(a, blobID, "n.txt", ""), "", userOne, passOne, nil); r.status != 200 || len(r.body) != 0 {
		t.Fatalf("HEAD: %d", r.status)
	}

	// another account: neither through its own account id nor through one's
	if r := ts.call(t, http.MethodGet, downloadPath(acct(mbTwo), blobID, "n", ""), "", userTwo, passTwo, nil); r.status != 404 {
		t.Fatalf("two with its own account id: %d", r.status)
	}
	if r := ts.call(t, http.MethodGet, downloadPath(a, blobID, "n", ""), "", userTwo, passTwo, nil); r.status != 404 {
		t.Fatalf("two with one's account id: %d", r.status)
	}
	if r := ts.uploadAs(t, userTwo, passTwo, a, "x", "text/plain"); r.status != 404 {
		t.Fatalf("two uploads into one's account: %d", r.status)
	}
	for _, bad := range []string{"Unope", "B" + strings.Repeat("0", 32), "Bxyz", "e" + strings.Repeat("0", 32), strings.TrimPrefix(blobID, "U")} {
		if r := ts.call(t, http.MethodGet, downloadPath(a, bad, "n", ""), "", userOne, passOne, nil); r.status != 404 {
			t.Fatalf("%s: %d", bad, r.status)
		}
	}

	// a message and its parts
	h := ts.handle(t, mbOne)
	id := put(t, h, h.Inbox(), richMessage, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), 0)
	rs := ts.mail(t, `["Email/get",{"accountId":"`+a+`","ids":["`+id+`"],"properties":["blobId","attachments"]},"g"]`)
	obj := args(t, rs, 0, "Email/get")["list"].([]any)[0].(map[string]any)
	whole := obj["blobId"].(string)
	var pdf string
	for _, p := range obj["attachments"].([]any) {
		if p.(map[string]any)["type"] == "application/pdf" {
			pdf = p.(map[string]any)["blobId"].(string)
		}
	}
	if r := ts.call(t, http.MethodGet, downloadPath(a, whole, "m.eml", "message/rfc822"), "", userOne, passOne, nil); r.status != 200 || string(r.body) != richMessage {
		t.Fatalf("the whole message: %d", r.status)
	}
	if r := ts.call(t, http.MethodGet, downloadPath(a, pdf, "plan.pdf", "application/pdf"), "", userOne, passOne, nil); r.status != 200 || string(r.body) != "%PDF-1.4\n" {
		t.Fatalf("the PDF part, decoded: %d %q", r.status, r.body)
	}
	if r := ts.call(t, http.MethodGet, downloadPath(a, whole+"p99", "x", ""), "", userOne, passOne, nil); r.status != 404 {
		t.Fatalf("no such part: %d", r.status)
	}
	rs = ts.mail(t, `["Email/set",{"accountId":"`+a+`","destroy":["`+id+`"]},"s"]`)
	if r := ts.call(t, http.MethodGet, downloadPath(a, whole, "m.eml", ""), "", userOne, passOne, nil); r.status != 404 {
		t.Fatalf("a destroyed message: %d", r.status)
	}
}

// Uploads in use: an attachment of a new draft and a message imported, both read back; Blob/copy has no
// other account.
func TestUploadsInEmails(t *testing.T) {
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	h := ts.handle(t, mbOne)
	drafts := mailboxID(must(h.FolderByName("Drafts")).ID)
	att := ts.uploadAs(t, userOne, passOne, a, "%PDF-1.4\n% generated for the test\n", "application/pdf").json(t)["blobId"].(string)
	msg := "From: one@example.com\r\nTo: two@example.com\r\nSubject: Imported\r\nMessage-ID: <imp@example.com>\r\n\r\nBody.\r\n"
	raw := ts.uploadAs(t, userOne, passOne, a, msg, "message/rfc822").json(t)["blobId"].(string)

	rs := ts.mail(t, `["Email/set",{"accountId":"`+a+`","create":{"d":{"mailboxIds":{"`+drafts+`":true},"from":[{"email":"one@example.com"}],"subject":"With a file",`+
		`"bodyValues":{"t":{"value":"See the file."}},"textBody":[{"partId":"t","type":"text/plain"}],`+
		`"attachments":[{"blobId":"`+att+`","type":"application/pdf","name":"plan.pdf"}]}}},"s"],`+
		`["Email/get",{"accountId":"`+a+`","ids":["#d"],"properties":["attachments"]},"g"],`+
		`["Email/import",{"accountId":"`+a+`","emails":{"i":{"blobId":"`+raw+`","mailboxIds":{"`+mailboxID(h.Inbox())+`":true}}}},"i"],`+
		`["Email/import",{"accountId":"`+a+`","emails":{"x":{"blobId":"U`+strings.Repeat("0", 32)+`","mailboxIds":{"`+mailboxID(h.Inbox())+`":true}}}},"x"]`)
	if nc := args(t, rs, 0, "Email/set")["notCreated"]; nc != nil {
		t.Fatalf("%v", nc)
	}
	parts := args(t, rs, 1, "Email/get")["list"].([]any)[0].(map[string]any)["attachments"].([]any)
	if len(parts) != 1 {
		t.Fatalf("%v", parts)
	}
	part := parts[0].(map[string]any)["blobId"].(string)
	if r := ts.call(t, http.MethodGet, downloadPath(a, part, "plan.pdf", "application/pdf"), "", userOne, passOne, nil); string(r.body) != "%PDF-1.4\n% generated for the test\n" {
		t.Fatalf("the attachment read back: %d %q", r.status, r.body)
	}
	imp := args(t, rs, 2, "Email/import")
	created, _ := imp["created"].(map[string]any)
	if created["i"] == nil {
		t.Fatalf("%v", imp)
	}
	if nc := args(t, rs, 3, "Email/import")["notCreated"].(map[string]any)["x"].(map[string]any); nc["type"] != "blobNotFound" {
		t.Fatalf("%v", nc)
	}
	newID := created["i"].(map[string]any)["id"].(string)
	if got := rawEmail(t, h, newID); got != msg {
		t.Fatalf("imported: %q", got)
	}

	for name, c := range map[string]struct{ call, want string }{
		"other":   {`["Blob/copy",{"fromAccountId":"mother","accountId":"` + a + `","blobIds":["` + att + `"]},"c"]`, "fromAccountNotFound"},
		"same":    {`["Blob/copy",{"fromAccountId":"` + a + `","accountId":"` + a + `","blobIds":[]},"c"]`, "invalidArguments"},
		"missing": {`["Blob/copy",{"accountId":"` + a + `"},"c"]`, "invalidArguments"},
	} {
		if got := errType(t, ts.mail(t, c.call), 0); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

// The upload limits: maxSizeUpload with and without a length, and maxConcurrentUpload.
func TestUploadLimits(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxSizeUpload, c.MaxConcurrentUpload = 100, 1 })
	a := acct(mbOne)
	if r := ts.uploadAs(t, userOne, passOne, a, strings.Repeat("x", 101), "text/plain"); r.status != 413 || r.json(t)["limit"] != "maxSizeUpload" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	// without a Content-Length the limit is found while reading
	req, _ := http.NewRequest(http.MethodPost, ts.url+"/jmap/upload/"+a+"/", io.MultiReader(strings.NewReader(strings.Repeat("x", 60)), strings.NewReader(strings.Repeat("y", 60))))
	req.Header.Set("X-Forwarded-Proto", "https")
	req.SetBasicAuth(userOne, passOne)
	req.ContentLength = -1
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 413 {
		t.Fatalf("chunked: %d", resp.StatusCode)
	}

	// one upload at a time: a second while the first is still arriving is refused
	pr, pw := io.Pipe()
	done := make(chan int)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, ts.url+"/jmap/upload/"+a+"/", pr)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.SetBasicAuth(userOne, passOne)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- 0
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	if _, err := pw.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		ts.uploads.mu.Lock()
		defer ts.uploads.mu.Unlock()
		return ts.uploads.n[mbOne] == 1
	})
	if r := ts.uploadAs(t, userOne, passOne, a, "second", "text/plain"); r.status != 429 || r.json(t)["limit"] != "maxConcurrentUpload" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	pw.Close()
	if got := <-done; got != 201 {
		t.Fatalf("the first: %d", got)
	}
	if r := ts.uploadAs(t, userOne, passOne, a, "third", "text/plain"); r.status != 201 {
		t.Fatalf("after the first: %d", r.status)
	}
}

func TestMediaTypeAndDisposition(t *testing.T) {
	for in, want := range map[string]string{
		"":                              "application/octet-stream",
		"text/plain":                    "text/plain",
		"TEXT/HTML; Charset=UTF-8; q=1": "text/html; charset=UTF-8",
		"multipart/mixed":               "application/octet-stream",
		"multipart/mixed; boundary=x":   "multipart/mixed; boundary=x",
		"text":                          "application/octet-stream",
		"text/plain\r\nX-Injected: yes": "application/octet-stream",
	} {
		if got := mediaType(in); got != want {
			t.Errorf("mediaType(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"plan.pdf":      "attachment; filename=plan.pdf",
		"a b.pdf":       `attachment; filename="a b.pdf"`,
		"../../etc/x":   "attachment; filename=.._.._etc_x",
		"line\r\nbreak": "attachment; filename=line__break",
		`quote".txt`:    `attachment; filename="quote\".txt"`,
	} {
		if got := disposition(in); got != want {
			t.Errorf("disposition(%q) = %q, want %q", in, got, want)
		}
	}
}
