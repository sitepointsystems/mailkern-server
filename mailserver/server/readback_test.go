// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/passhash"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// mbOther is a mailbox of another tenant than mbOne's, on its own domain.
var mbOther = store.Mailbox{Tenant: "22222222-2222-4222-8222-222222222222", ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}

// twoTenantFile is a mailbox file with one@example.com (mbOne, tenant 1111…, password mailkern-test-pw) and
// one@example.net (mbOther, tenant 2222…, its own password).
func twoTenantFile(t *testing.T) string {
	t.Helper()
	entry := func(addr, pw string, mb store.Mailbox) string {
		h, err := passhash.PBKDF2{Iterations: 100_000}.Hash(pw)
		if err != nil {
			t.Fatal(err)
		}
		return `{"address":"` + addr + `","tenant":"` + mb.Tenant + `","mailbox":"` + mb.ID + `","password_hash":"` + h + `"}`
	}
	p := filepath.Join(t.TempDir(), "mailkern-mailboxes.json")
	body := `{"version":1,"postmaster":"one@example.com","mailboxes":[` + entry("one@example.com", "mailkern-test-pw", mbOne) + "," +
		entry("one@example.net", "mailkern-test-pw-other", mbOther) + `]}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// sendTo delivers one message over SMTP and waits until the delivery has taken n messages in all.
func sendTo(t *testing.T, addrs listening, rcpt, msg string, n float64) {
	t.Helper()
	s, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	expect(t, s, 220, "ESMTP")
	for _, cmd := range []string{"EHLO client.example.org", "MAIL FROM:<sender@example.org> BODY=8BITMIME", "RCPT TO:<" + rcpt + ">"} {
		_ = s.PrintfLine("%s", cmd)
		expect(t, s, 250, "")
	}
	_ = s.PrintfLine("DATA")
	expect(t, s, 354, "")
	w := s.DotWriter()
	_, _ = io.WriteString(w, msg)
	_ = w.Close()
	expect(t, s, 250, "queued")
	deadline := time.Now().Add(5 * time.Second)
	for healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"] != n && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
}

// jmapClient makes JMAP requests as one mailbox, as the proxy forwards them.
type jmapClient struct {
	t          *testing.T
	base       string
	user, pass string
}

func (c jmapClient) get(path string) (int, http.Header, []byte) {
	c.t.Helper()
	req, err := http.NewRequest(http.MethodGet, c.base+path, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	req.SetBasicAuth(c.user, c.pass)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

// calls posts method calls and returns each response's name and arguments.
func (c jmapClient) calls(calls string) [][]any {
	c.t.Helper()
	status, _, v := jmapCall(c.t, http.MethodPost, c.base+"/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[`+calls+`]}`, c.user, c.pass)
	if status != 200 {
		c.t.Fatalf("%d %v", status, v)
	}
	var out [][]any
	for _, r := range v["methodResponses"].([]any) {
		out = append(out, r.([]any))
	}
	return out
}

// emails is the account's messages with their blob and thread ids, by Email/query and Email/get.
func (c jmapClient) emails(acct string) []map[string]any {
	c.t.Helper()
	rs := c.calls(`["Email/query",{"accountId":"` + acct + `"},"q"],["Email/get",{"accountId":"` + acct + `","#ids":{"resultOf":"q","name":"Email/query","path":"/ids"},"properties":["blobId","threadId","size"]},"g"]`)
	var out []map[string]any
	for _, e := range rs[1][1].(map[string]any)["list"].([]any) {
		out = append(out, e.(map[string]any))
	}
	return out
}

// headerOf parses a message's header as a mail reader does.
func headerOf(t *testing.T, b []byte) mail.Header {
	t.Helper()
	m, err := mail.ReadMessage(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return m.Header
}

// The read-back (docs/MAILSERVER.md section 8, test 15) on the daemon: one message received over SMTP is the
// same bytes over IMAP (BODY.PEEK[]), POP3 (RETR, unstuffed) and JMAP (Email/get's blobId, then the download), and
// the three parse to the same header.
func TestIMAPPOP3AndJMAPReadTheSameBytes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	certFile, keyFile, clientTLS := certFiles(t)
	addrs := startIMAP(t, map[string]string{
		envHostname: imapHost, envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCert: certFile, envTLSKey: keyFile,
		envPOP3SAddr: "127.0.0.1:0", envJMAPAddr: "127.0.0.1:0",
	})
	sendTo(t, addrs, "one@example.com", readBackMessage, 1)

	tc, err := tls.Dial("tcp", addrs.IMAPS, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	imap := &imapConn{t: t, conn: tc, r: bufio.NewReader(tc)}
	imap.line()
	imap.want("LOGIN one@example.com mailkern-test-pw", "OK")
	imap.want("SELECT INBOX", "OK")
	viaIMAP, size := imapBody(t, imap, 1)
	if !bytes.HasSuffix(viaIMAP, []byte(readBackMessage)) || size != len(viaIMAP) {
		t.Fatalf("IMAP: %d bytes, size %d", len(viaIMAP), size)
	}
	imap.want("LOGOUT", "OK")

	pc, err := tls.Dial("tcp", addrs.POP3S, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	pop := newPopConn(t, pc)
	pop.do("USER one@example.com", "+OK")
	pop.do("PASS mailkern-test-pw", "+OK")
	pop.do("RETR 1", "+OK "+strconv.Itoa(size)+" octets")
	viaPOP3 := pop.body()
	pop.do("QUIT", "+OK")

	acct := "m" + strings.ReplaceAll(mbOne.ID, "-", "")
	jc := jmapClient{t: t, base: "http://" + addrs.JMAP, user: "one@example.com", pass: "mailkern-test-pw"}
	emails := jc.emails(acct)
	if len(emails) != 1 || emails[0]["size"] != float64(size) {
		t.Fatalf("%v", emails)
	}
	status, h, viaJMAP := jc.get("/jmap/download/" + acct + "/" + emails[0]["blobId"].(string) + "/m.eml?accept=message/rfc822")
	if status != 200 || h.Get("Content-Type") != "message/rfc822" {
		t.Fatalf("%d %v", status, h)
	}

	if !bytes.Equal(viaPOP3, viaIMAP) {
		t.Fatalf("POP3 and IMAP differ:\n%q\n%q", viaPOP3, viaIMAP)
	}
	if !bytes.Equal(viaJMAP, viaIMAP) {
		t.Fatalf("JMAP and IMAP differ:\n%q\n%q", viaJMAP, viaIMAP)
	}
	header := headerOf(t, viaIMAP)
	if !reflect.DeepEqual(header, headerOf(t, viaPOP3)) || !reflect.DeepEqual(header, headerOf(t, viaJMAP)) {
		t.Fatal("the parsed headers differ")
	}
	if subject, _ := new(mime.WordDecoder).DecodeHeader(header.Get("Subject")); subject != "Grüße with a long subject that a client folds over two lines" {
		t.Fatalf("%q", subject)
	}
}

// Test 14's JMAP part on the daemon: two tenants' mailboxes, each with a message. One's password does not open the
// other's mailbox; one's account, Email, Thread and blob ids find nothing in the other's session; and each message
// lies under its own tenant's directory of the store only.
func TestJMAPKeepsTenantsApart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: twoTenantFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envJMAPAddr: "127.0.0.1:0",
	})
	msg := func(marker string) string {
		return "From: sender@example.org\r\nSubject: for one tenant\r\nMessage-ID: <" + marker + "@example.org>\r\n\r\nThe body: " + marker + ".\r\n"
	}
	sendTo(t, addrs, "one@example.com", msg("marker-tenant-one"), 1)
	sendTo(t, addrs, "one@example.net", msg("marker-tenant-two"), 2)

	base := "http://" + addrs.JMAP
	a := jmapClient{t: t, base: base, user: "one@example.com", pass: "mailkern-test-pw"}
	b := jmapClient{t: t, base: base, user: "one@example.net", pass: "mailkern-test-pw-other"}
	acctA := "m" + strings.ReplaceAll(mbOne.ID, "-", "")
	acctB := "m" + strings.ReplaceAll(mbOther.ID, "-", "")

	// A's password on B's address, and B's on A's: refused.
	for _, c := range []jmapClient{{t, base, b.user, a.pass}, {t, base, a.user, b.pass}} {
		if status, _, _ := c.get("/.well-known/jmap"); status != 401 {
			t.Fatalf("%s with the other's password: %d", c.user, status)
		}
	}
	// Each session has its own account only.
	_, _, raw := b.get("/.well-known/jmap")
	var sess map[string]any
	_ = json.Unmarshal(raw, &sess)
	if accts := sess["accounts"].(map[string]any); len(accts) != 1 || accts[acctB] == nil {
		t.Fatalf("%v", accts)
	}

	emailsA := a.emails(acctA)
	if len(emailsA) != 1 {
		t.Fatalf("%v", emailsA)
	}
	idA, blobA, threadA := emailsA[0]["id"].(string), emailsA[0]["blobId"].(string), emailsA[0]["threadId"].(string)
	rs := b.calls(`["Email/get",{"accountId":"` + acctB + `","ids":["` + idA + `"]},"g"],` +
		`["Thread/get",{"accountId":"` + acctB + `","ids":["` + threadA + `"]},"t"],` +
		`["Email/set",{"accountId":"` + acctB + `","update":{"` + idA + `":{"keywords/$seen":true}},"destroy":["` + idA + `"]},"s"],` +
		`["Email/get",{"accountId":"` + acctA + `","ids":["` + idA + `"]},"x"]`)
	if got := rs[0][1].(map[string]any); len(got["list"].([]any)) != 0 || anyStrings(got["notFound"])[0] != idA {
		t.Fatalf("Email/get: %v", got)
	}
	if got := rs[1][1].(map[string]any); len(got["list"].([]any)) != 0 || anyStrings(got["notFound"])[0] != threadA {
		t.Fatalf("Thread/get: %v", got)
	}
	if got := rs[2][1].(map[string]any); got["notUpdated"].(map[string]any)[idA].(map[string]any)["type"] != "notFound" ||
		got["notDestroyed"].(map[string]any)[idA].(map[string]any)["type"] != "notFound" {
		t.Fatalf("Email/set: %v", got)
	}
	if rs[3][0] != "error" || rs[3][1].(map[string]any)["type"] != "accountNotFound" {
		t.Fatalf("B naming A's account: %v", rs[3])
	}
	for _, path := range []string{
		"/jmap/download/" + acctB + "/" + blobA + "/a.eml", // A's blob in B's account
		"/jmap/download/" + acctA + "/" + blobA + "/a.eml", // A's account named by B
	} {
		if status, _, body := b.get(path); status != 404 || bytes.Contains(body, []byte("marker-tenant-one")) {
			t.Fatalf("%s: %d %q", path, status, body)
		}
	}
	// A still has its message: nothing B did reached it.
	if status, _, body := a.get("/jmap/download/" + acctA + "/" + blobA + "/a.eml"); status != 200 || !bytes.Contains(body, []byte("marker-tenant-one")) {
		t.Fatalf("%d %q", status, body)
	}

	// Every file holding a tenant's message lies under that tenant's directory.
	tenantDir := func(mb store.Mailbox) string {
		p, err := store.Path(root, store.Loc{Kind: store.KindTenant, Mailbox: mb})
		if err != nil {
			t.Fatal(err)
		}
		return p + string(filepath.Separator)
	}
	tenants, err := store.Path(root, store.Loc{Kind: store.KindTenants})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	_ = filepath.WalkDir(tenants, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		content, _ := os.ReadFile(p)
		for marker, mb := range map[string]store.Mailbox{"marker-tenant-one": mbOne, "marker-tenant-two": mbOther} {
			if bytes.Contains(content, []byte("The body: "+marker)) {
				found[marker]++
				if !strings.HasPrefix(p, tenantDir(mb)) {
					t.Errorf("%s holds %s outside its tenant's directory", p, marker)
				}
			}
		}
		return nil
	})
	if found["marker-tenant-one"] == 0 || found["marker-tenant-two"] == 0 {
		t.Fatalf("%v", found)
	}
}
