// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

const importID = "mim_01KC0Q3W5Z9N7RB4XAV2D6HJTM"

func TestImportProgress(t *testing.T) {
	var mu sync.Mutex
	var sent []map[string]any
	answer := `{"state":"running","state_reason":null,"go_on":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(401)
			return
		}
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/internal/v1/mailbox-imports/") || !strings.HasSuffix(r.URL.Path, "/progress") {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		if r.URL.Path != "/internal/v1/mailbox-imports/"+importID+"/progress" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"not_found"}`)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(400)
			return
		}
		sent = append(sent, body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	rep := NewImportReporter(c)
	goOn, err := rep.Report(ctx, importID, migrate.Progress{State: "running", FoldersTotal: 6, FoldersDone: 2, Messages: 40, Bytes: 12000, Errors: 1, LastError: "the source could not give a message"})
	if err != nil || !goOn {
		t.Fatalf("%v %v", goOn, err)
	}
	want := map[string]any{"state": "running", "reason": nil, "folders_total": 6.0, "folders_done": 2.0, "messages": 40.0, "bytes": 12000.0, "errors": 1.0, "last_error": "the source could not give a message"}
	for k, v := range want {
		if sent[0][k] != v {
			t.Errorf("%s: %v, want %v", k, sent[0][k], v)
		}
	}
	if len(sent[0]) != len(want) {
		t.Errorf("sent %v", sent[0])
	}

	// an import that brings contacts reports their counts (#1147); any other sends none, as before
	if _, err := rep.Report(ctx, importID, migrate.Progress{State: "running", Contacts: &migrate.ContactCounts{Imported: 12, LeftOut: 2}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(sent[1]["contacts"]); string(got) != `{"imported":12,"left_out":2}` {
		t.Errorf("contacts %s", got)
	}
	// one that read the Online Archive reports the archive's messages apart (#1117); none came, none is sent
	if _, err := rep.Report(ctx, importID, migrate.Progress{State: "running", Messages: 40, PartMessages: 9}); err != nil {
		t.Fatal(err)
	}
	if _, err := rep.Report(ctx, importID, migrate.Progress{State: "running", Messages: 40}); err != nil {
		t.Fatal(err)
	}
	if sent[2]["archive_messages"] != 9.0 || sent[3]["archive_messages"] != nil || sent[1]["archive_messages"] != nil {
		t.Errorf("archive_messages %v %v %v", sent[2]["archive_messages"], sent[3]["archive_messages"], sent[1]["archive_messages"])
	}
	if _, ok := sent[3]["archive_messages"]; ok {
		t.Error("archive_messages sent for none")
	}
	// one that brings the calendars reports their counts by name (#1697); any other sends none
	counts := &migrate.CalendarCounts{Imported: 7, LeftOut: 2, Reasons: map[string]int64{"full": 2}, Lost: map[string]int64{"attachments": 3}, Skipped: map[string]int64{"shared": 1}}
	for _, c := range []*migrate.CalendarCounts{counts, {}} {
		if _, err := rep.Report(ctx, importID, migrate.Progress{State: "running", Calendar: c}); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := json.Marshal(sent[4]["calendar"]); string(got) != `{"imported":7,"left_out":2,"lost":{"attachments":3},"reasons":{"full":2},"skipped_calendars":{"shared":1}}` {
		t.Errorf("calendar %s", got)
	}
	if got, _ := json.Marshal(sent[5]["calendar"]); string(got) != `{"imported":0,"left_out":0}` {
		t.Errorf("an empty calendar %s", got)
	}
	if _, ok := sent[3]["calendar"]; ok {
		t.Error("calendar sent for an import without it")
	}
	// so does one that brings the notes (#1697)
	notes := &migrate.NoteCounts{Imported: 4, LeftOut: 1, Reasons: map[string]int64{"too_large": 1}, Lost: map[string]int64{"attachments": 2}, Skipped: map[string]int64{"notes": 1}}
	if _, err := rep.Report(ctx, importID, migrate.Progress{State: "running", Notes: notes}); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(sent[6]["notes"]); string(got) != `{"imported":4,"left_out":1,"lost":{"attachments":2},"reasons":{"too_large":1},"skipped_folders":{"notes":1}}` {
		t.Errorf("notes %s", got)
	}
	if _, ok := sent[5]["notes"]; ok {
		t.Error("notes sent for an import without them")
	}
	sent = sent[:1]

	// a person paused it meanwhile: stop
	answer = string(fixture(t, "import-progress.json"))
	a, err := c.ImportProgress(ctx, importID, migrate.Progress{State: "paused", Reason: "quota_full"})
	if err != nil || a != (ImportAnswer{State: "paused", Reason: "quota_full"}) {
		t.Fatalf("%+v %v", a, err)
	}
	if sent[1]["reason"] != "quota_full" {
		t.Errorf("reason %v", sent[1]["reason"])
	}
	// go_on means nothing unless it runs
	answer = `{"state":"cancelled","state_reason":"by_person","go_on":true}`
	if goOn, err := rep.Report(ctx, importID, migrate.Progress{State: "running"}); err != nil || goOn {
		t.Errorf("%v %v", goOn, err)
	}
	for _, bad := range []string{`{"state":"running","go_on":true}`, `{"state":"elsewhere","state_reason":null,"go_on":true}`, `{"state":"running","state_reason":null,"go_on":true,"x":1}`, `nope`} {
		answer = bad
		if _, err := rep.Report(ctx, importID, migrate.Progress{State: "running"}); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if _, err := c.ImportProgress(ctx, "mim_01KC0Q3W5Z9N7RB4XAV2D6HJTN", migrate.Progress{State: "running"}); !errors.Is(err, ErrUnknownImport) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := c.ImportProgress(ctx, "../reports", migrate.Progress{State: "running"}); err == nil {
		t.Error("a bad id was sent")
	}
}

func TestImportQueueAndToken(t *testing.T) {
	queue := string(fixture(t, "import-queue.json"))
	tokenAnswer := `{"refresh_token":"rt-example-refresh-token"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/mailbox-imports":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, queue)
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/mailbox-imports/"+importID+"/token":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, tokenAnswer)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/token"):
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"no_token"}`)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	q := NewImportQueue(c)
	got, err := q.Runnable(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].ID != importID || got[0].Source != "microsoft_365" || got[0].Mailbox.ID != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" ||
		got[0].Account != "person@source.example" || got[1].Account != "" {
		t.Fatalf("%+v", got)
	}
	// the app an import signed in with (#1094): its own, or none, which is the mail server's
	if got[0].App != nil || got[1].App == nil || *got[1].App != (migrate.App{ClientID: "00000000-0000-4000-8000-000000000002", Tenant: "source.example"}) {
		t.Fatalf("the apps: %+v %+v", got[0].App, got[1].App)
	}
	for app, want := range map[string]*migrate.App{
		`null`: nil,
		// not taken for the mail server's own app: the opener refuses it
		`{}`: {},
		`{"client_id":"00000000-0000-4000-8000-000000000002","tenant":null}`: {ClientID: "00000000-0000-4000-8000-000000000002"},
	} {
		queue = `{"imports":[{"id":"` + importID + `","source":"microsoft_365","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":null,"app":` + app + `}]}`
		if got, err := q.Runnable(ctx); err != nil || len(got) != 1 || (got[0].App == nil) != (want == nil) || want != nil && *got[0].App != *want {
			t.Errorf("app %s: %+v %v", app, got, err)
		}
	}
	// what an import brings (#1147): the mail, and the contacts of a Microsoft 365 import that asks for them
	for brings, contacts := range map[string]bool{`null`: false, `["mail"]`: false, `["mail","contacts"]`: true, `["contacts","mail"]`: true} {
		queue = `{"imports":[{"id":"` + importID + `","source":"microsoft_365","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":null,"brings":` + brings + `}]}`
		if got, err := q.Runnable(ctx); err != nil || len(got) != 1 || got[0].Contacts != contacts {
			t.Errorf("brings %s: %+v %v", brings, got, err)
		}
	}
	// the calendars (#1697): only when asked
	for brings, calendar := range map[string]bool{`null`: false, `["mail","contacts"]`: false, `["mail","calendar"]`: true, `["calendar","contacts","mail"]`: true} {
		queue = `{"imports":[{"id":"` + importID + `","source":"microsoft_365","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":null,"brings":` + brings + `}]}`
		if got, err := q.Runnable(ctx); err != nil || len(got) != 1 || got[0].Calendar != calendar {
			t.Errorf("brings %s: %+v %v", brings, got, err)
		}
	}
	// the notes (#1697): only when asked
	for brings, notes := range map[string]bool{`null`: false, `["mail","calendar"]`: false, `["mail","notes"]`: true, `["notes","calendar","contacts","mail"]`: true} {
		queue = `{"imports":[{"id":"` + importID + `","source":"microsoft_365","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":null,"brings":` + brings + `}]}`
		if got, err := q.Runnable(ctx); err != nil || len(got) != 1 || got[0].Notes != notes {
			t.Errorf("brings %s: %+v %v", brings, got, err)
		}
	}
	// a shared mailbox (#1855): from Microsoft 365 and with the mail alone; anything else is no queue
	for _, c := range []struct{ rest, want string }{
		{`"microsoft_365","account":null`, ""},
		{`"microsoft_365","account":null,"shared_mailbox":null`, ""},
		{`"microsoft_365","account":"person@example.com","shared_mailbox":"support@example.com"`, "support@example.com"},
		{`"microsoft_365","account":null,"shared_mailbox":"support@example.com","brings":["mail"]`, "support@example.com"},
		{`"microsoft_365","account":null,"shared_mailbox":""`, "refused"},
		{`"microsoft_365","account":null,"shared_mailbox":"not an address"`, "refused"},
		{`"microsoft_365","account":null,"shared_mailbox":"support@example.com","brings":["mail","contacts"]`, "refused"},
		{`"microsoft_365","account":null,"shared_mailbox":"support@example.com","brings":["mail","archive"]`, "refused"},
		{`"imap","account":"imap.example.com/person","shared_mailbox":"support@example.com"`, "refused"},
	} {
		queue = `{"imports":[{"id":"` + importID + `","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","source":` + c.rest + `}]}`
		got, err := q.Runnable(ctx)
		if c.want == "refused" {
			if err == nil {
				t.Errorf("%s was taken: %+v", c.rest, got)
			}
		} else if err != nil || len(got) != 1 || got[0].SharedMailbox != c.want {
			t.Errorf("%s: %+v %v", c.rest, got, err)
		}
	}
	// the Online Archive (#1116): only when asked, with the contacts or without
	for brings, archive := range map[string]bool{`null`: false, `["mail","contacts"]`: false, `["mail","archive"]`: true, `["archive","mail","contacts"]`: true} {
		queue = `{"imports":[{"id":"` + importID + `","source":"microsoft_365","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":null,"brings":` + brings + `}]}`
		if got, err := q.Runnable(ctx); err != nil || len(got) != 1 || got[0].Archive != archive {
			t.Errorf("brings %s: %+v %v", brings, got, err)
		}
	}
	queue = `{"imports":[{"id":"` + importID + `","source":"imap","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":"imap.example.com/person","brings":["mail","archive"]}]}`
	if _, err := q.Runnable(ctx); !errors.Is(err, ErrUnavailable) {
		t.Errorf("an IMAP import that brings an archive: %v", err)
	}
	for _, brings := range []string{`[]`, `["contacts"]`, `["archive"]`, `["mail","archive","archive"]`, `["calendar"]`, `["mail","calendar","calendar"]`, `["mail","mail"]`, `["notes"]`, `["mail","notes","notes"]`, `["mail","todos"]`, `"mail"`} {
		queue = `{"imports":[{"id":"` + importID + `","source":"microsoft_365","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":null,"brings":` + brings + `}]}`
		if _, err := q.Runnable(ctx); !errors.Is(err, ErrUnavailable) {
			t.Errorf("brings %s: %v", brings, err)
		}
	}
	queue = `{"imports":[{"id":"` + importID + `","source":"imap","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":"imap.example.com/person","brings":["mail","contacts"]}]}`
	if _, err := q.Runnable(ctx); !errors.Is(err, ErrUnavailable) {
		t.Errorf("an IMAP import that brings contacts: %v", err)
	}
	for _, bad := range []string{
		`{"imports":null}`,
		`{"imports":[{"id":"` + importID + `","source":"imap","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":"imap.example.com/person","app":{"client_id":"00000000-0000-4000-8000-000000000002"}}]}`,
		`{"imports":[{"id":"mim_X","source":"microsoft_365","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":null}]}`,
		`{"imports":[{"id":"` + importID + `","source":"imap","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":null}]}`,
		`{"imports":[{"id":"` + importID + `","source":"microsoft_365","tenant_store_id":"../x","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":null}]}`,
		`{"imports":[{"id":"` + importID + `","source":"microsoft_365","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":"a b@example.com"}]}`,
		`{"imports":[],"more":1}`,
		`{"imports":[{"id":"` + importID + `","source":"imap","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":"person@example.com"}]}`,
		`{"imports":[{"id":"` + importID + `","source":"pop3","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":"imap.example.com/person"}]}`,
	} {
		queue = bad
		if _, err := q.Runnable(ctx); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// An import over IMAP names its server and user name (slice I5).
	queue = `{"imports":[{"id":"` + importID + `","source":"imap","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","account":"imap.example.com:1993/person@example.com"}]}`
	if got, err := q.Runnable(ctx); err != nil || len(got) != 1 || got[0].Source != SourceIMAP || got[0].Account != "imap.example.com:1993/person@example.com" {
		t.Errorf("an import over IMAP: %+v %v", got, err)
	}
	tok, err := q.Token(ctx, importID)
	if err != nil || tok != "rt-example-refresh-token" {
		t.Fatalf("%q %v", tok, err)
	}
	if _, err := q.Token(ctx, "mim_01KC0Q3W5Z9N7RB4XAV2D6HJTN"); !errors.Is(err, ErrNoToken) {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"refresh_token":""}`, `{"refresh_token":"a b"}`, `{}`} {
		tokenAnswer = bad
		_, err := q.Token(ctx, importID)
		if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "rt-") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if _, err := q.Token(ctx, "../x"); err == nil {
		t.Fatal("a bad id was sent")
	}
}
