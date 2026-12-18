// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// internalPost posts body to the daemon's internal port with token.
func internalPost(t *testing.T, addr, path, token, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return resp.StatusCode, out
}

// smtpHello opens and closes one SMTP session, as every daemon test does (startDaemon checks the log for it).
func smtpHello(t *testing.T, addrs listening) {
	t.Helper()
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")
}

// With the control plane and CalDAV on, the internal port serves the mailboxes' calendars and contacts (M7.7) next
// to the quarantine, behind the same service token.
func TestTheInternalPortServesCalendarsAndContacts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	cp := fakeControlPlane(t)
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envControlPlane: cp.URL, envServiceToken: testServiceToken, envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envCalDAVAddr: "127.0.0.1:0",
	})
	smtpHello(t, addrs)
	ids := `{"tenant":"` + mbOne.Tenant + `","mailbox":"` + mbOne.ID + `"}`
	status, body := internalPost(t, addrs.Internal, "/internal/v1/calendars/list", testServiceToken, ids)
	cals, _ := body["calendars"].([]any)
	if status != 200 || len(cals) != 1 || cals[0].(map[string]any)["name"] != "calendar" {
		t.Fatalf("calendars: %d %v", status, body)
	}
	status, body = internalPost(t, addrs.Internal, "/internal/v1/contacts/books", testServiceToken, ids)
	books, _ := body["address_books"].([]any)
	if status != 200 || len(books) != 1 || books[0].(map[string]any)["name"] != "contacts" {
		t.Fatalf("address books: %d %v", status, body)
	}
	if status, _ := internalPost(t, addrs.Internal, "/internal/v1/calendars/list", "wrong", ids); status != 401 {
		t.Fatalf("a wrong token: %d", status)
	}
	// the quarantine's calls are still there
	if status, body := internalPost(t, addrs.Internal, "/internal/v1/quarantine/release", testServiceToken, "{}"); status != 400 || body["error"] != "invalid_request" {
		t.Fatalf("quarantine: %d %v", status, body)
	}
	// the calendars and the contacts live in their own directories under the store
	for _, f := range []string{"calendars/accounts/%s/%s/calendars.json", "contacts/accounts/%s/%s/addressbooks.json"} {
		if _, err := os.Stat(filepath.Join(root, fmt.Sprintf(f, mbOne.Tenant, mbOne.ID))); err != nil {
			t.Fatal(err)
		}
	}

	// A calendar file and a contacts file imported (M8.6, #471), through the daemon's own stores.
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:imported\r\nDTSTAMP:20270101T000000Z\r\nDTSTART:20270105T090000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	req := strings.TrimSuffix(ids, "}") + `,"address":"one@example.com","data":"` + base64.StdEncoding.EncodeToString([]byte(ics)) + `"}`
	status, body = internalPost(t, addrs.Internal, "/internal/v1/calendars/import", testServiceToken, req)
	if counts, _ := body["counts"].(map[string]any); status != 200 || counts["created"] != float64(1) {
		t.Fatalf("calendar import: %d %v", status, body)
	}
	vcf := "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Ann Example\r\nEND:VCARD\r\n"
	req = strings.TrimSuffix(ids, "}") + `,"new":true,"data":"` + base64.StdEncoding.EncodeToString([]byte(vcf)) + `"}`
	status, body = internalPost(t, addrs.Internal, "/internal/v1/contacts/import", testServiceToken, req)
	if counts, _ := body["counts"].(map[string]any); status != 200 || counts["created"] != float64(1) {
		t.Fatalf("contacts import: %d %v", status, body)
	}

	// A todo and a comment on it (#1080), on the calendars' storage.
	as := strings.TrimSuffix(ids, "}") + `,"address":"one@example.com"`
	status, body = internalPost(t, addrs.Internal, "/internal/v1/todos/create", testServiceToken, as+`,"title":"Write"}`)
	if status != 200 || body["title"] != "Write" {
		t.Fatalf("a todo: %d %v", status, body)
	}
	status, body = internalPost(t, addrs.Internal, "/internal/v1/todo-comments/create", testServiceToken, as+`,"todo":"`+body["id"].(string)+`","text":"Soon","author":{"kind":"key","id":"k","name":"n"}}`)
	if status != 200 || body["text"] != "Soon" {
		t.Fatalf("a comment: %d %v", status, body)
	}
}

// Without the CalDAV listener no calendar program can have made calendars: the calls say the calendars and the
// contacts cannot be read. The notes still can.
func TestWithoutCalDAVTheCallsAnswer503(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	cp := fakeControlPlane(t)
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envControlPlane: cp.URL, envServiceToken: testServiceToken, envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"),
	})
	smtpHello(t, addrs)
	ids := `{"tenant":"` + mbOne.Tenant + `","mailbox":"` + mbOne.ID + `"}`
	if status, body := internalPost(t, addrs.Internal, "/internal/v1/calendars/list", testServiceToken, ids); status != 503 || body["error"] != "calendars_unavailable" {
		t.Fatalf("calendars: %d %v", status, body)
	}
	if status, body := internalPost(t, addrs.Internal, "/internal/v1/contacts/books", testServiceToken, ids); status != 503 || body["error"] != "contacts_unavailable" {
		t.Fatalf("contacts: %d %v", status, body)
	}
	// the notes are the mail store's, so they are served without CalDAV and without JMAP (#741)
	status, body := internalPost(t, addrs.Internal, "/internal/v1/notes/list", testServiceToken, ids)
	if notes, ok := body["notes"].([]any); status != 200 || !ok || len(notes) != 0 || body["total"] != float64(0) || body["next"] != float64(-1) {
		t.Fatalf("notes: %d %v", status, body)
	}
	if status, body := internalPost(t, addrs.Internal, "/internal/v1/notes/get", testServiceToken, `{"tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`","note":"n0123456789abcdef01234567"}`); status != 404 || body["error"] != "not_found" {
		t.Fatalf("a note that is not there: %d %v", status, body)
	}
	if status, _ := internalPost(t, addrs.Internal, "/internal/v1/notes/list", "wrong", ids); status != 401 {
		t.Fatalf("a wrong token: %d", status)
	}
}

// The address books may not share the calendars' directory.
func TestTheContactsDirectoryIsChecked(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	for _, bad := range []string{"relative/contacts", filepath.Join(root, "calendars")} {
		env := map[string]string{
			envMailboxes: mailboxFile(t), envStoreDir: root, envCalDAVAddr: "127.0.0.1:0", envCardDAVDir: bad,
			envSpoolDir: t.TempDir(), envTraceDir: off,
		}
		var logs strings.Builder
		code := run(t.Context(), []string{"serve", "-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, func(k string) string { return env[k] }, io.Discard, &logs, nil)
		if code != 1 || !strings.Contains(logs.String(), envCardDAVDir) {
			t.Fatalf("%s: exit %d, %s", bad, code, logs.String())
		}
	}
}
