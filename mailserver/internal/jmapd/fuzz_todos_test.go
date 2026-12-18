// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

var todoMethods = []string{"Todo/set", "Todo/query", "Todo/get", "Todo/changes", "Todo/tags", "TodoComment/set", "TodoComment/query", "TodoComment/get", "TodoComment/changes"}

// FuzzTodoCalls: any arguments to the Todo and TodoComment methods, over one account's todos kept across inputs, give
// an answer or a method error that encodes, never serverFail or a panic; every to-do stored stays one the iCalendar
// parser and its rules accept, and the changes since the state before lead to the state after.
func FuzzTodoCalls(f *testing.F) {
	for _, s := range []string{
		`{"accountId":"ACCT","create":{"a":{"title":"A","due":"2026-12-14T14:00:00Z","tags":["x"],"priority":"high"},"b":{"title":"B","parentId":"#a"}},"update":{"#b":{"done":true},"TODO":{"title":"C","parentId":"#a"}}}`,
		`{"accountId":"ACCT","update":{"TODO":{"description":"x\ny","due":"2026-12-14","tags":null,"done":true}},"destroy":["TODO"],"onDestroySubtasks":"leave"}`,
		`{"accountId":"ACCT","destroy":["TODO","#x"],"onDestroySubtasks":"destroy","onCompleteSubtasks":"complete","ifInState":"STATE"}`,
		`{"accountId":"ACCT","timeZone":"Europe/Copenhagen","filter":{"operator":"NOT","conditions":[{"text":"a","view":"today"},{"parentId":null,"done":false}]},"sort":[{"property":"due","isAscending":false}],"position":-1,"calculateTotal":true}`,
		`{"accountId":"ACCT","timeZone":"UTC","anchor":"TODO","anchorOffset":-9223372036854775808,"limit":1}`,
		`{"accountId":"ACCT","ids":["TODO"],"properties":["title","due"]}`,
		`{"accountId":"ACCT","ids":null}`,
		`{"accountId":"ACCT","sinceState":"STATE","maxChanges":1}`,
		`{"accountId":"ACCT","create":{"c":{"todoId":"TODO","text":"hi"}},"update":{"#c":{"text":"there"}},"destroy":["#c"]}`,
		`{"accountId":"ACCT","filter":{"todoId":"TODO","since":"2026-12-14T14:00:00.5Z"}}`,
	} {
		for m := range len(todoMethods) {
			f.Add(uint8(m), []byte(s))
		}
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := New(DefaultConfig(), &fakeAuth{}, nil, log)
	if err != nil {
		f.Fatal(err)
	}
	st, err := caldav.OpenStorage(f.TempDir(), log)
	if err != nil {
		f.Fatal(err)
	}
	cfg := caldav.DefaultConfig()
	cfg.MaxObjects, cfg.MaxCalendars = 100, 4
	cal, err := caldav.New(cfg, calAuth{}, calDir{}, st, log)
	if err != nil {
		f.Fatal(err)
	}
	srv.SetCalendars(cal)
	title := "base"
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		if len(raw) > 64<<10 || !checkDepth(raw, DefaultConfig().MaxDepth) {
			return
		}
		book, err := cal.TodoBook(accOne)
		if err != nil {
			t.Fatal(err)
		}
		if len(book.Todos()) == 0 {
			if _, err := cal.CreateTodo(accOne, "", caldav.TodoPatch{Title: &title}); err != nil {
				t.Fatal(err)
			}
			if book, err = cal.TodoBook(accOne); err != nil {
				t.Fatal(err)
			}
		}
		raw = bytes.ReplaceAll(raw, []byte("ACCT"), []byte(accountID(mbOne)))
		raw = bytes.ReplaceAll(raw, []byte("TODO"), []byte(book.Todos()[0].ID))
		raw = bytes.ReplaceAll(raw, []byte("STATE"), []byte(book.State))
		var args map[string]json.RawMessage
		if json.Unmarshal(raw, &args) != nil || args == nil {
			return
		}
		c := &call{srv: srv, account: Account{Address: userOne, Mailbox: mbOne}, using: map[string]bool{CapCore: true, CapTodos: true}, created: map[string]string{}}
		res, merr := methods[todoMethods[int(which)%len(todoMethods)]].run(c, args)
		if merr != nil {
			if merr.Type == "" || merr.Type == "serverFail" {
				t.Fatalf("%+v", merr)
			}
			return
		}
		if b, err := json.Marshal(res); err != nil || bytes.Contains(b, []byte(`"type":"serverFail"`)) {
			t.Fatalf("%v %s", err, b)
		}
		after, err := cal.TodoBook(accOne)
		if err != nil {
			t.Fatal(err)
		}
		if ch, err := cal.TodoChanges(accOne, book.State, 5000); err != nil || ch.NewState != after.State || ch.HasMore {
			t.Fatalf("changes %+v, state %s: %v", ch, after.State, err)
		}
		snap, err := cal.Snapshot(accOne)
		if err != nil {
			t.Fatal(err)
		}
		for i := range snap.Tasks {
			data, err := cal.ReadTask(accOne, &snap.Tasks[i])
			if err != nil {
				t.Fatal(err)
			}
			obj, err := ical.Parse(data)
			if err == nil {
				err = ical.Validate(obj)
			}
			if err != nil {
				t.Fatalf("a stored to-do is not valid: %v\n%s", err, data)
			}
		}
	})
}
