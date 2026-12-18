// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// FuzzSharedAccountCalls: any arguments to the mail methods, with any accountId, against another mailbox that
// shares one folder with the session, give an answer or a method error that encodes, never a panic or a
// serverFail; no answer names the folder, the Email or the words the session may not see, and the session's rights
// never grow.
func FuzzSharedAccountCalls(f *testing.F) {
	for _, s := range []string{
		`{"accountId":"ACCT","ids":null}`,
		`{"accountId":"ACCT","ids":["HIDDENBOX","HIDDENMAIL","SHOWNMAIL"],"properties":["subject","mailboxIds","preview","threadId"]}`,
		`{"accountId":"ACCT","sinceState":"STATE","maxChanges":1}`,
		`{"accountId":"ACCT","sinceState":"STATE~","maxChanges":9223372036854775807}`,
		`{"accountId":"ACCT","filter":{"inMailbox":"HIDDENBOX"},"calculateTotal":true}`,
		`{"accountId":"ACCT","filter":{"operator":"OR","conditions":[{"text":"hidden"},{"inMailboxOtherThan":["SHOWNBOX"]}]},"collapseThreads":true}`,
		`{"accountId":"ACCT","create":{"a":{"name":"A","parentId":"SHOWNBOX"},"b":{"name":"B"}},"update":{"HIDDENBOX":{"name":"C"},"SHOWNBOX":{"shareWith":{"OWNACCT":{"mayReadItems":true}}}},"destroy":["HIDDENBOX","SHOWNBOX"]}`,
		`{"accountId":"ACCT","update":{"SHOWNMAIL":{"mailboxIds":{"HIDDENBOX":true}},"HIDDENMAIL":{"keywords/$seen":true}},"destroy":["HIDDENMAIL"]}`,
		`{"fromAccountId":"ACCT","accountId":"OWNACCT","create":{"c":{"id":"HIDDENMAIL","mailboxIds":{"OWNBOX":true}}},"onSuccessDestroyOriginal":true}`,
		`{"fromAccountId":"ACCT","accountId":"OWNACCT","blobIds":["BHIDDENBLOB","BHIDDENBLOBp0"]}`,
		`{"accountId":"m55555555555545558555555555555555","ids":null}`,
	} {
		for m := range len(sharedFuzzMethods) {
			f.Add(uint8(m), []byte(s))
		}
	}
	st, err := store.New(f.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	srv, err := New(DefaultConfig(), &fakeAuth{}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	svc, err := acl.New(st, sharingDir{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	srv.SetSharing(svc)
	h, err := st.Open(mbTwo)
	if err != nil {
		f.Fatal(err)
	}
	shown, err := h.CreateFolder("Shown")
	if err != nil {
		f.Fatal(err)
	}
	hiddenBox, err := h.CreateFolder("Hidden")
	if err != nil {
		f.Fatal(err)
	}
	shownMsg, err := h.Append(shown.ID, strings.NewReader(alphaMessage), time.Now(), 0, nil)
	if err != nil {
		f.Fatal(err)
	}
	hiddenMsg, err := h.Append(hiddenBox.ID, strings.NewReader(privateMessage), time.Now(), 0, nil)
	if err != nil {
		f.Fatal(err)
	}
	if err := svc.Grant(mbTwo, shown.ID, userOne, acl.Lookup|acl.Read|acl.Seen); err != nil {
		f.Fatal(err)
	}
	own, err := st.Open(mbOne)
	if err != nil {
		f.Fatal(err)
	}
	acc := Account{Address: userOne, Mailbox: mbOne}
	state := srv.sharedAccount(acc, accountID(mbTwo)).state()
	replace := strings.NewReplacer("OWNACCT", accountID(mbOne), "OWNBOX", mailboxID(own.Inbox()), "ACCT", accountID(mbTwo),
		"HIDDENBOX", mailboxID(hiddenBox.ID), "SHOWNBOX", mailboxID(shown.ID), "HIDDENMAIL", emailID(hiddenMsg.Blob),
		"SHOWNMAIL", emailID(shownMsg.Blob), "HIDDENBLOB", hiddenMsg.Blob, "STATE", state)
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		if !checkDepth(raw, DefaultConfig().MaxDepth) {
			return
		}
		var args map[string]json.RawMessage
		if json.Unmarshal([]byte(replace.Replace(string(raw))), &args) != nil || args == nil {
			return
		}
		name := sharedFuzzMethods[int(which)%len(sharedFuzzMethods)]
		c := &call{srv: srv, account: acc, using: map[string]bool{CapCore: true, CapMail: true}, created: map[string]string{}}
		res, merr := methods[name].run(c, args)
		if merr != nil {
			if merr.Type == "" || merr.Type == "serverFail" {
				t.Fatalf("%s: %+v", name, merr)
			}
			return
		}
		if w, ok := res.(withFollowUps); ok {
			res = []any{w.main, w.then}
		}
		out, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		// The hidden folder's id may come back only where the client gave it: as a notFound or a SetError key.
		for _, w := range [][]byte{[]byte("hidden words"), []byte("hidden@example.com"), []byte(`"name":"Hidden"`)} {
			if bytes.Contains(out, w) {
				t.Fatalf("%s shows %s: %s", name, w, out)
			}
		}
		if got := svc.Rights(mbOne, mbTwo, hiddenBox.ID); got != 0 {
			t.Fatalf("rights on the hidden folder: %s", got)
		}
		if got := svc.Rights(mbOne, mbTwo, shown.ID); got != acl.Lookup|acl.Read|acl.Seen {
			t.Fatalf("rights on the shown folder: %s", got)
		}
		if msgs, err := h.Messages(hiddenBox.ID); err != nil || len(msgs) == 0 || msgs[0].Flags != 0 {
			t.Fatalf("the hidden Email changed: %+v %v", msgs, err)
		}
	})
}

var sharedFuzzMethods = []string{"Mailbox/get", "Mailbox/changes", "Mailbox/query", "Mailbox/set", "Email/get", "Email/query",
	"Email/changes", "Email/set", "Email/copy", "Thread/get", "Thread/changes", "Blob/copy"}

// FuzzSharedState: any state string given to a shared account's /changes is brought forward or answers
// cannotCalculateChanges; the new state given is one the account accepts again.
func FuzzSharedState(f *testing.F) {
	for _, s := range []string{"", "~", "0-0~", "x-1~abc", "~~", "STATE", "STATE~x", "0-18446744073709551615~"} {
		f.Add(s)
	}
	srv, st := fuzzServer(f)
	svc, err := acl.New(st, sharingDir{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	srv.SetSharing(svc)
	h, err := st.Open(mbTwo)
	if err != nil {
		f.Fatal(err)
	}
	if err := svc.Grant(mbTwo, h.Inbox(), userOne, acl.Lookup|acl.Read); err != nil {
		f.Fatal(err)
	}
	acc := Account{Address: userOne, Mailbox: mbOne}
	state := srv.sharedAccount(acc, accountID(mbTwo)).state()
	f.Fuzz(func(t *testing.T, since string) {
		since = strings.ReplaceAll(since, "STATE", state)
		for _, name := range []string{"Mailbox/changes", "Email/changes", "Thread/changes"} {
			c := &call{srv: srv, account: acc, using: map[string]bool{CapCore: true, CapMail: true}, created: map[string]string{}}
			raw, _ := json.Marshal(since)
			res, merr := methods[name].run(c, map[string]json.RawMessage{"accountId": json.RawMessage(`"` + accountID(mbTwo) + `"`), "sinceState": raw})
			if merr != nil {
				if merr.Type != "cannotCalculateChanges" {
					t.Fatalf("%s: %+v", name, merr)
				}
				continue
			}
			if ns := res.(map[string]any)["newState"].(string); ns != state {
				t.Fatalf("%s: %q from %q, want %q", name, ns, since, state)
			}
		}
	})
}
