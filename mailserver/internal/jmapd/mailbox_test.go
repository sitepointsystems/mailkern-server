package jmapd

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// mail posts method calls with the core and mail capabilities as one@ and returns the responses.
func (ts *testServer) mail(t *testing.T, calls string) [][]any {
	t.Helper()
	return ts.mailAs(t, userOne, passOne, calls)
}

func (ts *testServer) mailAs(t *testing.T, user, pass, calls string) [][]any {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[`+calls+`]}`, user, pass, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

// args returns the arguments of response i, failing unless it is named name.
func args(t *testing.T, rs [][]any, i int, name string) map[string]any {
	t.Helper()
	if len(rs) <= i || rs[i][0] != name {
		t.Fatalf("response %d is not %s: %v", i, name, rs)
	}
	return rs[i][1].(map[string]any)
}

func errType(t *testing.T, rs [][]any, i int) string {
	t.Helper()
	return args(t, rs, i, "error")["type"].(string)
}

func acct(mb store.Mailbox) string { return accountID(mb) }

// handle opens one@'s mailbox in the test server's store.
func (ts *testServer) handle(t *testing.T, mb store.Mailbox) *store.Handle {
	t.Helper()
	h, err := ts.store.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func appendMsg(t *testing.T, h *store.Handle, folder string, flags store.Flag) {
	t.Helper()
	if _, err := h.Append(folder, strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), flags, nil); err != nil {
		t.Fatal(err)
	}
}

// byName finds a Mailbox object in a /get list by name.
func byName(t *testing.T, list []any, name string) map[string]any {
	t.Helper()
	for _, o := range list {
		if m := o.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("no mailbox %q in %v", name, list)
	return nil
}

func ids(v any) []string {
	var out []string
	if v == nil {
		return out
	}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// The session names the mail capability, its limits and the account as the primary one for mail.
func TestSessionHasTheMailCapability(t *testing.T) {
	ts := newTestServer(t, nil)
	v := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	if _, ok := v["capabilities"].(map[string]any)[CapMail]; !ok {
		t.Fatalf("%v", v["capabilities"])
	}
	id := acct(mbOne)
	if v["primaryAccounts"].(map[string]any)[CapMail] != id {
		t.Fatalf("%v", v["primaryAccounts"])
	}
	mc := v["accounts"].(map[string]any)[id].(map[string]any)["accountCapabilities"].(map[string]any)[CapMail].(map[string]any)
	if mc["maxMailboxesPerEmail"] != 1.0 || mc["maxMailboxDepth"] != float64(store.MaxFolderDepth) || mc["mayCreateTopLevelMailbox"] != true {
		t.Fatalf("%v", mc)
	}
}

// Mailbox/get lists the default folders with their roles, counts, rights and hierarchy.
func TestMailboxGet(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	appendMsg(t, h, h.Inbox(), 0)
	appendMsg(t, h, h.Inbox(), store.FlagSeen)
	child, err := h.CreateFolder("Archive/2026")
	if err != nil {
		t.Fatal(err)
	}
	id := acct(mbOne)
	rs := ts.mail(t, `["Mailbox/get",{"accountId":"`+id+`","ids":null},"g"]`)
	a := args(t, rs, 0, "Mailbox/get")
	list := a["list"].([]any)
	if len(list) != 7 || a["state"] != h.State() || len(a["notFound"].([]any)) != 0 {
		t.Fatalf("%v", a)
	}
	inbox := byName(t, list, "INBOX")
	if inbox["role"] != "inbox" || inbox["parentId"] != nil || inbox["totalEmails"] != 2.0 || inbox["unreadEmails"] != 1.0 ||
		inbox["totalThreads"] != 2.0 || inbox["isSubscribed"] != true || inbox["sortOrder"] != 0.0 {
		t.Fatalf("%v", inbox)
	}
	if r := inbox["myRights"].(map[string]any); r["mayRename"] != false || r["mayDelete"] != false || r["mayReadItems"] != true {
		t.Fatalf("%v", r)
	}
	archive := byName(t, list, "Archive")
	sub := byName(t, list, "2026")
	if sub["parentId"] != archive["id"] || sub["id"] != mailboxID(child.ID) || sub["role"] != nil || archive["role"] != "archive" {
		t.Fatalf("%v %v", archive, sub)
	}
	if r := sub["myRights"].(map[string]any); r["mayRename"] != true || r["mayDelete"] != true {
		t.Fatalf("%v", r)
	}

	// Some ids and some properties; id always comes, a repeated id once, an unknown one in notFound.
	rs = ts.mail(t, `["Mailbox/get",{"accountId":"`+id+`","ids":["`+inbox["id"].(string)+`","`+inbox["id"].(string)+`","fnope"],"properties":["name","unreadEmails"]},"g"]`)
	a = args(t, rs, 0, "Mailbox/get")
	list = a["list"].([]any)
	if len(list) != 1 || len(list[0].(map[string]any)) != 3 || list[0].(map[string]any)["unreadEmails"] != 1.0 || !slices.Equal(ids(a["notFound"]), []string{"fnope"}) {
		t.Fatalf("%v", a)
	}

	for name, call := range map[string]string{
		"unknownProperty": `["Mailbox/get",{"accountId":"` + id + `","properties":["colour"]},"g"]`,
		"unknownArgument": `["Mailbox/get",{"accountId":"` + id + `","colour":1},"g"]`,
		"noAccount":       `["Mailbox/get",{"ids":null},"g"]`,
		"badType":         `["Mailbox/get",{"accountId":"` + id + `","ids":"x"},"g"]`,
	} {
		if got := errType(t, ts.mail(t, call), 0); got != "invalidArguments" {
			t.Fatalf("%s: %s", name, got)
		}
	}
	if got := errType(t, ts.mail(t, `["Mailbox/get",{"accountId":"`+acct(mbTwo)+`"},"g"]`), 0); got != "accountNotFound" {
		t.Fatal(got)
	}
	// Without the mail capability in using, the method is not there.
	_, v := ts.api(t, `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["Mailbox/get",{"accountId":"`+id+`"},"g"]]}`)
	if r := responses(t, v); r[0][0] != "error" || r[0][1].(map[string]any)["type"] != "unknownMethod" {
		t.Fatalf("%v", r)
	}
}

// One account never sees another's mailboxes: its account id is not found and its Mailbox ids are unknown.
func TestMailboxIsolation(t *testing.T) {
	ts := newTestServer(t, nil)
	one := ts.handle(t, mbOne)
	two := ts.handle(t, mbTwo)
	oneInbox := mailboxID(one.Inbox())
	rs := ts.mailAs(t, userTwo, passTwo, `["Mailbox/get",{"accountId":"`+acct(mbOne)+`"},"a"],`+
		`["Mailbox/get",{"accountId":"`+acct(mbTwo)+`","ids":["`+oneInbox+`"]},"b"],`+
		`["Mailbox/set",{"accountId":"`+acct(mbTwo)+`","update":{"`+oneInbox+`":{"isSubscribed":false}},"destroy":["`+oneInbox+`"]},"c"]`)
	if errType(t, rs, 0) != "accountNotFound" {
		t.Fatal(rs)
	}
	if !slices.Equal(ids(args(t, rs, 1, "Mailbox/get")["notFound"]), []string{oneInbox}) {
		t.Fatal(rs)
	}
	set := args(t, rs, 2, "Mailbox/set")
	if set["notUpdated"].(map[string]any)[oneInbox].(map[string]any)["type"] != "notFound" ||
		set["notDestroyed"].(map[string]any)[oneInbox].(map[string]any)["type"] != "notFound" {
		t.Fatal(set)
	}
	if two.Inbox() == one.Inbox() {
		t.Fatal("same folder ids")
	}
}

// Mailbox/set creates (in the order parents need), updates and destroys, and says why when it does not.
func TestMailboxSet(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	id := acct(mbOne)
	inbox := mailboxID(h.Inbox())
	before := h.State()

	// "a" names "b" as its parent, so b is made first; the response's createdIds holds both.
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"createdIds":{},"methodCalls":[`+
		`["Mailbox/set",{"accountId":"`+id+`","create":{"a":{"name":"Child","parentId":"#b"},"b":{"name":"Projects","isSubscribed":false},`+
		`"c":{"name":"x/y"},"d":{"name":"Sent"},"e":{"name":"R","role":"junk"},"f":{"name":"T","totalEmails":3},"g":{"name":"N","parentId":"#nope"},`+
		`"h":{"name":"L1","parentId":"#i"},"i":{"name":"L2","parentId":"#h"},"j":{"parentId":null},"k":{"name":"S","sortOrder":5}}},"s"],`+
		`["Mailbox/get",{"accountId":"`+id+`","ids":["#a","#b"]},"g"]]}`, userOne, passOne, nil)
	v := r.json(t)
	rs := responses(t, v)
	set := args(t, rs, 0, "Mailbox/set")
	created := set["created"].(map[string]any)
	if len(created) != 2 || set["oldState"] != before || set["newState"] != h.State() {
		t.Fatalf("%v", set)
	}
	b := created["b"].(map[string]any)
	if b["totalEmails"] != 0.0 || b["parentId"] != nil || b["role"] != nil || b["myRights"] == nil {
		t.Fatalf("%v", b)
	}
	if _, echoed := b["isSubscribed"]; echoed {
		t.Fatalf("a given property is not echoed: %v", b)
	}
	cids := v["createdIds"].(map[string]any)
	if cids["a"] != created["a"].(map[string]any)["id"] || cids["b"] != b["id"] {
		t.Fatalf("%v", cids)
	}
	notCreated := set["notCreated"].(map[string]any)
	for cid, want := range map[string]string{"c": "name", "d": "name", "e": "role", "f": "totalEmails", "g": "parentId", "h": "parentId", "i": "parentId", "j": "name", "k": "sortOrder"} {
		e, ok := notCreated[cid].(map[string]any)
		if !ok || e["type"] != "invalidProperties" || !slices.Contains(ids(e["properties"]), want) {
			t.Fatalf("%s: %v", cid, notCreated[cid])
		}
	}
	got := args(t, rs, 1, "Mailbox/get")["list"].([]any)
	if len(got) != 2 || byName(t, got, "Child")["parentId"] != b["id"] || byName(t, got, "Projects")["isSubscribed"] != false {
		t.Fatalf("%v", got)
	}
	if fi, ok := h.FolderByName("Projects/Child"); !ok || mailboxID(fi.ID) != cids["a"] {
		t.Fatal("not in the store")
	}
	projects, child := b["id"].(string), cids["a"].(string)

	// Updates: rename, move, subscribe; server-set values only as they are.
	sent := mailboxID(must(h.FolderByName("Sent")).ID)
	rs = ts.mail(t, `["Mailbox/set",{"accountId":"`+id+`","update":{`+
		`"`+child+`":{"name":"Kid","parentId":null,"isSubscribed":false},`+
		`"`+projects+`":{"totalEmails":0,"myRights":{"mayReadItems":true,"mayAddItems":true,"mayRemoveItems":true,"maySetSeen":true,"maySetKeywords":true,"mayCreateChild":true,"mayRename":true,"mayDelete":true,"maySubmit":true}},`+
		`"`+inbox+`":{"name":"Post"},`+
		`"`+sent+`":{"role":"trash"},`+
		`"fnope":{"name":"z"}}},"u"]`)
	set = args(t, rs, 0, "Mailbox/set")
	if _, ok := set["updated"].(map[string]any)[child]; !ok {
		t.Fatalf("%v", set)
	}
	if _, ok := set["updated"].(map[string]any)[projects]; !ok {
		t.Fatalf("%v", set)
	}
	nu := set["notUpdated"].(map[string]any)
	if nu[inbox].(map[string]any)["type"] != "forbidden" || nu[sent].(map[string]any)["type"] != "invalidProperties" || nu["fnope"].(map[string]any)["type"] != "notFound" {
		t.Fatalf("%v", nu)
	}
	if fi, ok := h.FolderByName("Kid"); !ok || fi.Subscribed {
		t.Fatalf("%+v", fi)
	}

	// A move below itself, a patch path, a change of a count, a name taken.
	rs = ts.mail(t, `["Mailbox/set",{"accountId":"`+id+`","create":{"in":{"name":"Inner","parentId":"`+projects+`"}}},"c"],`+
		`["Mailbox/set",{"accountId":"`+id+`","update":{"`+projects+`":{"parentId":"#in"},"`+child+`":{"myRights/mayRename":true},"`+sent+`":{"unreadEmails":9}}},"u"],`+
		`["Mailbox/set",{"accountId":"`+id+`","update":{"`+child+`":{"name":"Trash"}}},"u2"]`)
	nu = args(t, rs, 1, "Mailbox/set")["notUpdated"].(map[string]any)
	if nu[projects].(map[string]any)["properties"].([]any)[0] != "parentId" || nu[child].(map[string]any)["type"] != "invalidPatch" ||
		nu[sent].(map[string]any)["properties"].([]any)[0] != "unreadEmails" {
		t.Fatalf("%v", nu)
	}
	if e := args(t, rs, 2, "Mailbox/set")["notUpdated"].(map[string]any)[child].(map[string]any); e["properties"].([]any)[0] != "name" {
		t.Fatalf("%v", e)
	}

	// Destroys: not INBOX, not with children, not with mail unless asked.
	kid := child
	appendMsg(t, h, must(h.FolderByName("Kid")).ID, 0)
	rs = ts.mail(t, `["Mailbox/set",{"accountId":"`+id+`","destroy":["`+inbox+`","`+projects+`","`+kid+`","fnope"]},"d"]`)
	set = args(t, rs, 0, "Mailbox/set")
	nd := set["notDestroyed"].(map[string]any)
	for k, want := range map[string]string{inbox: "forbidden", projects: "mailboxHasChild", kid: "mailboxHasEmail", "fnope": "notFound"} {
		if nd[k].(map[string]any)["type"] != want {
			t.Fatalf("%s: %v", k, nd)
		}
	}
	if set["destroyed"] != nil || set["created"] != nil {
		t.Fatalf("%v", set)
	}
	rs = ts.mail(t, `["Mailbox/set",{"accountId":"`+id+`","destroy":["`+kid+`"],"onDestroyRemoveEmails":true},"d"]`)
	if d := ids(args(t, rs, 0, "Mailbox/set")["destroyed"]); !slices.Equal(d, []string{kid}) {
		t.Fatal(rs)
	}
	if _, ok := h.FolderByName("Kid"); ok {
		t.Fatal("still there")
	}

	// ifInState, and the limit on changes in one call.
	if got := errType(t, ts.mail(t, `["Mailbox/set",{"accountId":"`+id+`","ifInState":"old","destroy":[]},"d"]`), 0); got != "stateMismatch" {
		t.Fatal(got)
	}
	rs = ts.mail(t, `["Mailbox/set",{"accountId":"`+id+`","ifInState":"`+h.State()+`","update":{"`+projects+`":{"isSubscribed":true}}},"d"]`)
	if _, ok := args(t, rs, 0, "Mailbox/set")["updated"].(map[string]any)[projects]; !ok {
		t.Fatal(rs)
	}
	if got := errType(t, ts.mail(t, `["Mailbox/set",{"accountId":"`+id+`","create":{"bad id!":{"name":"x"}}},"d"]`), 0); got != "invalidArguments" {
		t.Fatal(got)
	}
}

func must(fi store.FolderInfo, ok bool) store.FolderInfo {
	if !ok {
		panic("no such folder")
	}
	return fi
}

func TestMailboxSetLimit(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxObjectsInSet = 2 })
	id := acct(mbOne)
	if got := errType(t, ts.mail(t, `["Mailbox/set",{"accountId":"`+id+`","destroy":["a","b","c"]},"d"]`), 0); got != "requestTooLarge" {
		t.Fatal(got)
	}
	ts = newTestServer(t, func(c *Config) { c.MaxObjectsInGet = 3 })
	if got := errType(t, ts.mail(t, `["Mailbox/get",{"accountId":"`+id+`"},"g"]`), 0); got != "requestTooLarge" {
		t.Fatal(got)
	}
}

// Mailbox/changes tells what changed since a state, only the counts when only messages changed, in steps when
// asked, and cannotCalculateChanges for a state it does not know.
func TestMailboxChanges(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	id := acct(mbOne)
	s0 := h.State()
	appendMsg(t, h, h.Inbox(), 0)
	rs := ts.mail(t, `["Mailbox/changes",{"accountId":"`+id+`","sinceState":"`+s0+`"},"c"]`)
	a := args(t, rs, 0, "Mailbox/changes")
	if !slices.Equal(ids(a["updated"]), []string{mailboxID(h.Inbox())}) || len(ids(a["created"])) != 0 || a["newState"] != h.State() ||
		a["hasMoreChanges"] != false || !slices.Equal(ids(a["updatedProperties"]), countProperties) || a["oldState"] != s0 {
		t.Fatalf("%v", a)
	}
	s1 := h.State()
	for i := range 3 {
		if _, err := h.CreateFolder(fmt.Sprintf("F%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	work := must(h.FolderByName("F0"))
	if err := h.DeleteFolder(work.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.Subscribe(h.Inbox(), false); err != nil {
		t.Fatal(err)
	}
	var created, updated []string
	state := s1
	for range 5 {
		rs = ts.mail(t, `["Mailbox/changes",{"accountId":"`+id+`","sinceState":"`+state+`","maxChanges":1},"c"]`)
		a = args(t, rs, 0, "Mailbox/changes")
		created = append(created, ids(a["created"])...)
		updated = append(updated, ids(a["updated"])...)
		// F0 was made and removed since s1: left out, or (after an intermediate state) told as destroyed, which
		// RFC 8620, 5.2 allows.
		if d := ids(a["destroyed"]); len(d) > 1 || len(d) == 1 && d[0] != mailboxID(work.ID) || a["updatedProperties"] != nil {
			t.Fatalf("%v", a)
		}
		state = a["newState"].(string)
		if a["hasMoreChanges"] == false {
			break
		}
	}
	want := []string{mailboxID(must(h.FolderByName("F1")).ID), mailboxID(must(h.FolderByName("F2")).ID)}
	if !slices.Equal(created, want) || !slices.Equal(updated, []string{mailboxID(h.Inbox())}) || state != h.State() {
		t.Fatalf("%v %v", created, updated)
	}
	for _, c := range []string{
		`{"accountId":"` + id + `","sinceState":"nope"}`,
		`{"accountId":"` + id + `","sinceState":"` + strings.Repeat("9", 300) + `"}`,
	} {
		if got := errType(t, ts.mail(t, `["Mailbox/changes",`+c+`,"c"]`), 0); got != "cannotCalculateChanges" {
			t.Fatal(got)
		}
	}
	for _, c := range []string{
		`{"accountId":"` + id + `"}`,
		`{"accountId":"` + id + `","sinceState":"` + s1 + `","maxChanges":0}`,
	} {
		if got := errType(t, ts.mail(t, `["Mailbox/changes",`+c+`,"c"]`), 0); got != "invalidArguments" {
			t.Fatal(got)
		}
	}
	// A state taken from a Mailbox/set response is one /changes knows.
	rs = ts.mail(t, `["Mailbox/set",{"accountId":"`+id+`","create":{"n":{"name":"New"}}},"s"],`+
		`["Mailbox/changes",{"accountId":"`+id+`","#sinceState":{"resultOf":"s","name":"Mailbox/set","path":"/oldState"}},"c"]`)
	if c := ids(args(t, rs, 1, "Mailbox/changes")["created"]); len(c) != 1 || c[0] != args(t, rs, 0, "Mailbox/set")["created"].(map[string]any)["n"].(map[string]any)["id"] {
		t.Fatal(rs)
	}
}

// Mailbox/query filters, sorts (flat or as a tree), pages, and refuses what it does not support.
func TestMailboxQuery(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	id := acct(mbOne)
	for _, n := range []string{"Work/b", "Work/a", "zeta"} {
		if _, err := h.CreateFolder(n); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.Subscribe(must(h.FolderByName("zeta")).ID, false); err != nil {
		t.Fatal(err)
	}
	mid := func(name string) string { return mailboxID(must(h.FolderByName(name)).ID) }
	q := func(body string) map[string]any {
		t.Helper()
		return args(t, ts.mail(t, `["Mailbox/query",{"accountId":"`+id+`"`+body+`},"q"]`), 0, "Mailbox/query")
	}
	all := q(`,"calculateTotal":true`)
	if all["total"] != 10.0 || ids(all["ids"])[0] != mid("INBOX") || all["queryState"] != h.State() || all["canCalculateChanges"] != false {
		t.Fatalf("%v", all)
	}
	for name, c := range map[string]struct {
		body string
		want []string
	}{
		"role":         {`,"filter":{"role":"sent"}`, []string{mid("Sent")}},
		"no role":      {`,"filter":{"role":null,"parentId":null},"sort":[{"property":"name"}]`, []string{mid("Work"), mid("zeta")}},
		"parent":       {`,"filter":{"parentId":"` + mid("Work") + `"},"sort":[{"property":"name","isAscending":false}]`, []string{mid("Work/b"), mid("Work/a")}},
		"name":         {`,"filter":{"name":"ZE"}`, []string{mid("zeta")}},
		"unsubscribed": {`,"filter":{"isSubscribed":false}`, []string{mid("zeta")}},
		"hasAnyRole":   {`,"filter":{"operator":"AND","conditions":[{"hasAnyRole":true},{"operator":"NOT","conditions":[{"role":"inbox"},{"role":"trash"}]}]},"sort":[{"property":"name"}]`, []string{mid("Archive"), mid("Drafts"), mid("Junk"), mid("Sent")}},
		"or":           {`,"filter":{"operator":"OR","conditions":[{"role":"junk"},{"name":"zeta"}]},"sort":[{"property":"name"}]`, []string{mid("Junk"), mid("zeta")}},
		"tree":         {`,"filter":{"hasAnyRole":false},"sortAsTree":true,"sort":[{"property":"name","isAscending":false}]`, []string{mid("zeta"), mid("Work"), mid("Work/b"), mid("Work/a")}},
		"filterAsTree": {`,"filter":{"name":"a"},"filterAsTree":true,"sortAsTree":true`, []string{mid("Archive"), mid("Drafts"), mid("Trash"), mid("zeta")}},
		"page":         {`,"filter":{"hasAnyRole":false},"sort":[{"property":"name"}],"position":1,"limit":2`, []string{mid("Work/b"), mid("Work")}},
		"from the end": {`,"filter":{"hasAnyRole":false},"sort":[{"property":"name"}],"position":-1`, []string{mid("zeta")}},
		"anchor":       {`,"filter":{"hasAnyRole":false},"sort":[{"property":"name"}],"anchor":"` + mid("Work") + `","anchorOffset":-1,"limit":2`, []string{mid("Work/b"), mid("Work")}},
		"beyond":       {`,"position":99`, nil},
	} {
		got := q(c.body)
		if !slices.Equal(ids(got["ids"]), c.want) {
			t.Fatalf("%s: %v, want %v", name, ids(got["ids"]), c.want)
		}
	}
	for want, body := range map[string]string{
		"unsupportedFilter": `,"filter":{"colour":"red"}`,
		"unsupportedSort":   `,"sort":[{"property":"name","collation":"i;ascii-casemap"}]`,
		"anchorNotFound":    `,"anchor":"fnope"`,
		"invalidArguments":  `,"limit":-1`,
	} {
		if got := errType(t, ts.mail(t, `["Mailbox/query",{"accountId":"`+id+`"`+body+`},"q"]`), 0); got != want {
			t.Fatalf("%s: %s", want, got)
		}
	}
	if got := errType(t, ts.mail(t, `["Mailbox/query",{"accountId":"`+id+`","filter":{"operator":"XOR","conditions":[]}},"q"]`), 0); got != "unsupportedFilter" {
		t.Fatal(got)
	}
	if got := errType(t, ts.mail(t, `["Mailbox/queryChanges",{"accountId":"`+id+`","sinceQueryState":"`+h.State()+`"},"q"]`), 0); got != "cannotCalculateChanges" {
		t.Fatal(got)
	}
}

// Without a store the mail methods answer serverFail.
func TestMailboxWithoutAStore(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.store = nil
	if got := errType(t, ts.mail(t, `["Mailbox/get",{"accountId":"`+acct(mbOne)+`"},"g"]`), 0); got != "serverFail" {
		t.Fatal(got)
	}
}
