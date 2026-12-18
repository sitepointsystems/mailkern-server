package jmapd

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A message with a text and an HTML alternative, an inline image and an attachment.
const richMessage = "From: \"Ann Example\" <ann@example.com>\r\n" +
	"To: Team: bo@example.net, cy@example.org;, dee@example.com\r\n" +
	"Cc: =?UTF-8?Q?J=C3=B6rg?= <jo@example.org>\r\n" +
	"Subject: Re: [list] =?UTF-8?Q?Gr=C3=BC=C3=9Fe?= and plans\r\n" +
	"Date: Tue, 01 Dec 2026 10:00:00 +0100\r\n" +
	"Message-ID: <one@example.com>\r\n" +
	"In-Reply-To: <zero@example.com>\r\n" +
	"References: <a@example.com> (a comment) <zero@example.com>\r\n" +
	"List-Unsubscribe: <mailto:leave@example.com>, <https://example.com/leave>\r\n" +
	"X-Note: first\r\n" +
	"X-Note: second\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=\"outer\"\r\n" +
	"\r\n" +
	"--outer\r\n" +
	"Content-Type: multipart/alternative; boundary=\"alt\"\r\n" +
	"\r\n" +
	"--alt\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Hello =C3=BCber the plans, see the zebrafish notes.\r\n" +
	"--alt\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"\r\n" +
	"<p>Hello &uuml;ber the plans</p><script>var hidden=1</script>\r\n" +
	"--alt--\r\n" +
	"--outer\r\n" +
	"Content-Type: image/png\r\n" +
	"Content-ID: <logo@example.com>\r\n" +
	"Content-Disposition: inline\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"iVBORw0KGgo=\r\n" +
	"--outer\r\n" +
	"Content-Type: application/pdf; name=\"plan.pdf\"\r\n" +
	"Content-Disposition: attachment; filename=\"plan.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"JVBERi0xLjQK\r\n" +
	"--outer--\r\n"

func put(t *testing.T, h *store.Handle, folder, msg string, at time.Time, flags store.Flag, kws ...string) string {
	t.Helper()
	m, err := h.Append(folder, strings.NewReader(msg), at, flags, kws)
	if err != nil {
		t.Fatal(err)
	}
	return emailID(m.Blob)
}

func simple(from, to, subject, date, body string) string {
	return "From: " + from + "\r\nTo: " + to + "\r\nSubject: " + subject + "\r\nDate: " + date + "\r\n\r\n" + body + "\r\n"
}

func emailGetOne(t *testing.T, ts *testServer, id, extra string) map[string]any {
	t.Helper()
	rs := ts.mail(t, `["Email/get",{"accountId":"`+acct(mbOne)+`","ids":["`+id+`"]`+extra+`},"g"]`)
	list := args(t, rs, 0, "Email/get")["list"].([]any)
	if len(list) != 1 {
		t.Fatalf("%v", rs)
	}
	return list[0].(map[string]any)
}

// norm is a JSON text with its object keys in the order asJSON gives them for a decoded value.
func norm(s string) string {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return "bad JSON: " + s
	}
	return asJSON(v)
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Email/get gives the metadata, the header convenience properties and the body lists of RFC 8621.
func TestEmailGet(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	at := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	id := put(t, h, h.Inbox(), richMessage, at, store.FlagSeen|store.FlagFlagged|store.FlagDeleted, "Project")
	e := emailGetOne(t, ts, id, "")

	blob := strings.TrimPrefix(id, "e")
	checks := map[string]string{
		"id":            `"` + id + `"`,
		"blobId":        `"B` + blob + `"`,
		"threadId":      `"t` + blob + `"`,
		"mailboxIds":    `{"` + mailboxID(h.Inbox()) + `":true}`,
		"keywords":      `{"$flagged":true,"$seen":true,"project":true}`,
		"size":          fmt.Sprint(len(richMessage)),
		"receivedAt":    `"2026-12-01T09:30:00Z"`,
		"messageId":     `["one@example.com"]`,
		"inReplyTo":     `["zero@example.com"]`,
		"references":    `["a@example.com","zero@example.com"]`,
		"from":          `[{"name":"Ann Example","email":"ann@example.com"}]`,
		"to":            `[{"name":null,"email":"bo@example.net"},{"name":null,"email":"cy@example.org"},{"name":null,"email":"dee@example.com"}]`,
		"cc":            `[{"name":"Jörg","email":"jo@example.org"}]`,
		"bcc":           `null`,
		"sender":        `null`,
		"subject":       `"Re: [list] Grüße and plans"`,
		"sentAt":        `"2026-12-01T10:00:00+01:00"`,
		"hasAttachment": `true`,
		"preview":       `"Hello über the plans, see the zebrafish notes."`,
		"bodyValues":    `{}`,
	}
	for p, want := range checks {
		if got := asJSON(e[p]); got != norm(want) {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
	}
	types := func(p string) []string {
		var out []string
		for _, x := range e[p].([]any) {
			out = append(out, x.(map[string]any)["type"].(string))
		}
		return out
	}
	if got := types("textBody"); !slices.Equal(got, []string{"text/plain", "image/png"}) {
		t.Errorf("textBody %v", got)
	}
	if got := types("htmlBody"); !slices.Equal(got, []string{"text/html", "image/png"}) {
		t.Errorf("htmlBody %v", got)
	}
	if got := types("attachments"); !slices.Equal(got, []string{"application/pdf"}) {
		t.Errorf("attachments %v", got)
	}
	pdf := e["attachments"].([]any)[0].(map[string]any)
	if pdf["name"] != "plan.pdf" || pdf["disposition"] != "attachment" || pdf["size"] != 9.0 || pdf["charset"] != nil ||
		!strings.HasPrefix(pdf["blobId"].(string), "B"+blob+"p") {
		t.Errorf("%v", pdf)
	}
	png := e["textBody"].([]any)[1].(map[string]any)
	if png["cid"] != "logo@example.com" || png["size"] != 8.0 {
		t.Errorf("%v", png)
	}
	if _, ok := e["bodyStructure"]; ok {
		t.Error("bodyStructure is not a default property")
	}
}

// The header forms, :all, a part's own headers and the structure.
func TestEmailGetHeaderFormsAndStructure(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	id := put(t, h, h.Inbox(), richMessage, time.Now(), 0)
	e := emailGetOne(t, ts, id, `,"properties":["header:X-Note","header:x-note:all","header:To:asGroupedAddresses","header:Subject:asText",`+
		`"header:List-Unsubscribe:asURLs","header:Date:asDate","header:X-Missing:all","header:X-Note:asRaw:all","bodyStructure"],`+
		`"bodyProperties":["partId","type","header:Content-Type"]`)
	checks := map[string]string{
		"header:X-Note":                  `" second"`,
		"header:x-note:all":              `[" first"," second"]`,
		"header:X-Note:asRaw:all":        `[" first"," second"]`,
		"header:To:asGroupedAddresses":   `[{"name":"Team","addresses":[{"name":null,"email":"bo@example.net"},{"name":null,"email":"cy@example.org"}]},{"name":null,"addresses":[{"name":null,"email":"dee@example.com"}]}]`,
		"header:Subject:asText":          `"Re: [list] Grüße and plans"`,
		"header:List-Unsubscribe:asURLs": `["mailto:leave@example.com","https://example.com/leave"]`,
		"header:Date:asDate":             `"2026-12-01T10:00:00+01:00"`,
		"header:X-Missing:all":           `[]`,
	}
	for p, want := range checks {
		if got := asJSON(e[p]); got != norm(want) {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
	}
	bs := e["bodyStructure"].(map[string]any)
	if bs["type"] != "multipart/mixed" || bs["partId"] != nil || len(bs["subParts"].([]any)) != 3 {
		t.Fatalf("%v", bs)
	}
	alt := bs["subParts"].([]any)[0].(map[string]any)
	plain := alt["subParts"].([]any)[0].(map[string]any)
	if alt["type"] != "multipart/alternative" || plain["type"] != "text/plain" || plain["header:Content-Type"] != " text/plain; charset=utf-8" || plain["subParts"] != nil {
		t.Fatalf("%v", alt)
	}

	// Forms a known field does not allow are invalid properties.
	for _, p := range []string{"header:Subject:asAddresses", "header:From:asDate", "header:X-A:asNothing", "header:", "header:X-A:asRaw:all:more", "colour"} {
		rs := ts.mail(t, `["Email/get",{"accountId":"`+acct(mbOne)+`","ids":["`+id+`"],"properties":["`+p+`"]},"g"]`)
		if errType(t, rs, 0) != "invalidArguments" {
			t.Errorf("%s: %v", p, rs)
		}
	}
}

// Body values: which parts, the byte limit and truncation.
func TestEmailGetBodyValues(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	id := put(t, h, h.Inbox(), richMessage, time.Now(), 0)
	e := emailGetOne(t, ts, id, `,"properties":["bodyValues","textBody"],"fetchTextBodyValues":true,"maxBodyValueBytes":5`)
	part := e["textBody"].([]any)[0].(map[string]any)["partId"].(string)
	bv := e["bodyValues"].(map[string]any)
	if len(bv) != 1 || asJSON(bv[part]) != norm(`{"value":"Hello","isEncodingProblem":false,"isTruncated":true}`) {
		t.Fatalf("%v", bv)
	}
	e = emailGetOne(t, ts, id, `,"properties":["bodyValues"],"fetchAllBodyValues":true`)
	bv = e["bodyValues"].(map[string]any)
	if len(bv) != 2 {
		t.Fatalf("%v", bv)
	}
	for _, v := range bv {
		if v.(map[string]any)["isTruncated"] != false {
			t.Fatalf("%v", bv)
		}
	}
	if errType(t, ts.mail(t, `["Email/get",{"accountId":"`+acct(mbOne)+`","maxBodyValueBytes":-1},"g"]`), 0) != "invalidArguments" {
		t.Fatal("negative maxBodyValueBytes")
	}
}

// Ids: null means all, unknown and foreign ids are not found, a creation reference resolves, the get limit holds.
func TestEmailGetIDs(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxObjectsInGet = 3 })
	h := ts.handle(t, mbOne)
	a := put(t, h, h.Inbox(), simple("a@example.com", "b@example.com", "one", "Tue, 01 Dec 2026 10:00:00 +0000", "x"), time.Now(), 0)
	b := put(t, h, h.Inbox(), simple("a@example.com", "b@example.com", "two", "Tue, 01 Dec 2026 10:00:00 +0000", "x"), time.Now(), 0)
	two := ts.handle(t, mbTwo)
	foreign := put(t, two, two.Inbox(), simple("a@example.com", "b@example.com", "three", "Tue, 01 Dec 2026 10:00:00 +0000", "x"), time.Now(), 0)

	rs := ts.mail(t, `["Email/get",{"accountId":"`+acct(mbOne)+`","ids":null,"properties":["subject"]},"g"]`)
	g := args(t, rs, 0, "Email/get")
	if len(g["list"].([]any)) != 2 || g["state"] != h.State() {
		t.Fatalf("%v", g)
	}
	rs = ts.mail(t, `["Email/get",{"accountId":"`+acct(mbOne)+`","ids":["`+a+`","`+foreign+`","enope"],"properties":["receivedAt"]},"g"]`)
	g = args(t, rs, 0, "Email/get")
	if len(g["list"].([]any)) != 1 || !slices.Equal(ids(g["notFound"]), []string{foreign, "enope"}) {
		t.Fatalf("%v", g)
	}
	if got := g["list"].([]any)[0].(map[string]any); len(got) != 2 || got["id"] != a {
		t.Fatalf("%v", got)
	}
	rs = ts.mail(t, `["Email/get",{"accountId":"`+acct(mbOne)+`","ids":["a","b","c","d"]},"g"]`)
	if errType(t, rs, 0) != "requestTooLarge" {
		t.Fatal(rs)
	}
	// A back-reference to a query's ids.
	rs = ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","sort":[{"property":"subject"}]},"q"],`+
		`["Email/get",{"accountId":"`+acct(mbOne)+`","#ids":{"resultOf":"q","name":"Email/query","path":"/ids"},"properties":["subject"]},"g"]`)
	list := args(t, rs, 1, "Email/get")["list"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["id"] != a || list[1].(map[string]any)["id"] != b {
		t.Fatalf("%v", rs)
	}
}

// A message beyond the parser's limits has its metadata; what needs the parse is null or empty.
func TestEmailGetRefusedMessage(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	var b strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&b, "X-F%d: v\r\n", i)
	}
	b.WriteString("\r\nbody\r\n")
	id := put(t, h, h.Inbox(), b.String(), time.Now(), 0)
	e := emailGetOne(t, ts, id, `,"properties":["size","subject","bodyStructure","textBody","preview","hasAttachment","bodyValues"],"fetchAllBodyValues":true`)
	if e["size"] != float64(b.Len()) || e["subject"] != nil || e["bodyStructure"] != nil || len(e["textBody"].([]any)) != 0 ||
		e["preview"] != "" || e["hasAttachment"] != false {
		t.Fatalf("%v", e)
	}
}

// Email/query: the filters.
func TestEmailQueryFilters(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	arch, err := h.CreateFolder("Archive/2026")
	if err != nil {
		t.Fatal(err)
	}
	day := func(d int) time.Time { return time.Date(2026, 12, d, 12, 0, 0, 0, time.UTC) }
	rich := put(t, h, h.Inbox(), richMessage, day(1), store.FlagSeen)
	plain := put(t, h, h.Inbox(), simple("Bo <bo@example.net>", "ann@example.com", "Lunch", "Wed, 02 Dec 2026 10:00:00 +0000", "Soup or salad?"), day(2), 0, "todo")
	old := put(t, h, arch.ID, simple("cy@example.org", "ann@example.com", "Old news", "Mon, 30 Nov 2026 10:00:00 +0000", "Archived zebrafish."), day(3), store.FlagSeen|store.FlagAnswered)
	inbox, archive := mailboxID(h.Inbox()), mailboxID(arch.ID)

	for name, c := range map[string]struct {
		filter string
		want   []string
	}{
		"none":           {`null`, []string{old, plain, rich}},
		"inMailbox":      {`{"inMailbox":"` + inbox + `"}`, []string{plain, rich}},
		"unknownMailbox": {`{"inMailbox":"fnope"}`, nil},
		"otherThan":      {`{"inMailboxOtherThan":["` + inbox + `"]}`, []string{old}},
		"before":         {`{"before":"2026-12-02T12:00:00Z"}`, []string{rich}},
		"after":          {`{"after":"2026-12-02T12:00:00Z"}`, []string{old, plain}},
		"minSize":        {`{"minSize":1000}`, []string{rich}},
		"maxSize":        {`{"maxSize":1000}`, []string{old, plain}},
		"hasKeyword":     {`{"hasKeyword":"$seen"}`, []string{old, rich}},
		"hasKeywordCase": {`{"hasKeyword":"TODO"}`, []string{plain}},
		"notKeyword":     {`{"notKeyword":"$seen"}`, []string{plain}},
		"threadKeyword":  {`{"someInThreadHaveKeyword":"$answered"}`, []string{old}},
		"noneInThread":   {`{"noneInThreadHaveKeyword":"$answered"}`, []string{plain, rich}},
		"hasAttachment":  {`{"hasAttachment":true}`, []string{rich}},
		"noAttachment":   {`{"hasAttachment":false}`, []string{old, plain}},
		"from":           {`{"from":"BO@example"}`, []string{plain}},
		"fromName":       {`{"from":"ann example"}`, []string{rich}},
		"to":             {`{"to":"ann@"}`, []string{old, plain}},
		"cc":             {`{"cc":"jörg"}`, []string{rich}},
		"bcc":            {`{"bcc":"x"}`, nil},
		"subject":        {`{"subject":"grüße"}`, []string{rich}},
		"body":           {`{"body":"zebrafish"}`, []string{old, rich}},
		"bodyNotScript":  {`{"body":"hidden"}`, nil},
		"bodyNotHeader":  {`{"body":"lunch"}`, nil},
		"text":           {`{"text":"lunch"}`, []string{plain}},
		"textBody":       {`{"text":"salad"}`, []string{plain}},
		"headerPresent":  {`{"header":["X-Note"]}`, []string{rich}},
		"headerValue":    {`{"header":["x-note","SECOND"]}`, []string{rich}},
		"headerNoValue":  {`{"header":["X-Note","third"]}`, nil},
		"and":            {`{"operator":"AND","conditions":[{"inMailbox":"` + inbox + `"},{"hasKeyword":"$seen"}]}`, []string{rich}},
		"or":             {`{"operator":"OR","conditions":[{"inMailbox":"` + archive + `"},{"from":"bo@"}]}`, []string{old, plain}},
		"not":            {`{"operator":"NOT","conditions":[{"inMailbox":"` + archive + `"},{"from":"bo@"}]}`, []string{rich}},
		"emptyCondition": {`{}`, []string{old, plain, rich}},
		"twoInCondition": {`{"inMailbox":"` + inbox + `","notKeyword":"$seen"}`, []string{plain}},
	} {
		rs := ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","filter":`+c.filter+`,"calculateTotal":true},"q"]`)
		q := args(t, rs, 0, "Email/query")
		if got := ids(q["ids"]); !slices.Equal(got, c.want) || q["total"] != float64(len(c.want)) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
		if q["queryState"] != h.State() || q["canCalculateChanges"] != false || q["position"] != 0.0 {
			t.Errorf("%s: %v", name, q)
		}
	}

	for name, c := range map[string]struct{ filter, err string }{
		"unknownCondition": {`{"colour":"red"}`, "unsupportedFilter"},
		"unknownOperator":  {`{"operator":"XOR","conditions":[]}`, "unsupportedFilter"},
		"noConditions":     {`{"operator":"AND"}`, "invalidArguments"},
		"badKeyword":       {`{"hasKeyword":"a b"}`, "invalidArguments"},
		"badDate":          {`{"before":"2026-12-02T12:00:00+01:00"}`, "invalidArguments"},
		"lowerDate":        {`{"before":"2026-12-02t12:00:00Z"}`, "invalidArguments"},
		"negativeSize":     {`{"minSize":-1}`, "invalidArguments"},
		"badHeader":        {`{"header":[]}`, "invalidArguments"},
		"emptyText":        {`{"text":""}`, "invalidArguments"},
		"notAnObject":      {`[1]`, "invalidArguments"},
		"tooMany":          {`{"operator":"AND","conditions":[` + strings.Repeat(`{},`, 300) + `{}]}`, "invalidArguments"},
	} {
		rs := ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","filter":`+c.filter+`},"q"]`)
		if rs[0][0] != "error" || errType(t, rs, 0) != c.err {
			t.Errorf("%s: %v", name, rs)
		}
	}
}

// Email/query: the sorts, ties by id, and the errors.
func TestEmailQuerySorts(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	day := func(d int) time.Time { return time.Date(2026, 12, d, 12, 0, 0, 0, time.UTC) }
	a := put(t, h, h.Inbox(), simple("Zed <a@example.com>", "c@example.com", "Re: Fwd: banana", "Thu, 03 Dec 2026 10:00:00 +0000", "xx"), day(1), 0, "work")
	b := put(t, h, h.Inbox(), simple("b@example.com", "a@example.com", "apple", "Tue, 01 Dec 2026 10:00:00 +0000", "xxxxxxxx"), day(3), store.FlagFlagged)
	c := put(t, h, h.Inbox(), simple("Amy <c@example.com>", "b@example.com", "[list] cherry", "Wed, 02 Dec 2026 10:00:00 +0000", "x"), day(2), 0)

	for name, s := range map[string]struct {
		sort string
		want []string
	}{
		"default":       {`null`, []string{b, c, a}},
		"receivedAsc":   {`[{"property":"receivedAt"}]`, []string{a, c, b}},
		"size":          {`[{"property":"size","isAscending":false}]`, []string{a, c, b}},
		"from":          {`[{"property":"from"}]`, []string{c, b, a}},
		"to":            {`[{"property":"to"}]`, []string{b, c, a}},
		"subject":       {`[{"property":"subject"}]`, []string{b, a, c}},
		"sentAt":        {`[{"property":"sentAt"}]`, []string{b, c, a}},
		"keyword":       {`[{"property":"hasKeyword","keyword":"$flagged","isAscending":false},{"property":"receivedAt"}]`, []string{b, a, c}},
		"keywordThread": {`[{"property":"someInThreadHaveKeyword","keyword":"WORK","isAscending":false},{"property":"size"}]`, []string{a, b, c}},
	} {
		rs := ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","sort":`+s.sort+`},"q"]`)
		if got := ids(args(t, rs, 0, "Email/query")["ids"]); !slices.Equal(got, s.want) {
			t.Errorf("%s: %v, want %v", name, got, s.want)
		}
	}
	for name, s := range map[string]struct{ sort, err string }{
		"unknown":       {`[{"property":"colour"}]`, "unsupportedSort"},
		"collation":     {`[{"property":"subject","collation":"i;unicode-casemap"}]`, "unsupportedSort"},
		"noKeyword":     {`[{"property":"hasKeyword"}]`, "invalidArguments"},
		"keywordOnSize": {`[{"property":"size","keyword":"x"}]`, "invalidArguments"},
		"badKeyword":    {`[{"property":"hasKeyword","keyword":"a(b"}]`, "invalidArguments"},
		"notAList":      {`{"property":"size"}`, "invalidArguments"},
	} {
		rs := ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","sort":`+s.sort+`},"q"]`)
		if rs[0][0] != "error" || errType(t, rs, 0) != s.err {
			t.Errorf("%s: %v", name, rs)
		}
	}
	_ = c
}

// Email/query: position, anchor, limit and its clamp.
func TestEmailQueryPaging(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	var all []string // oldest first: the query's ascending order
	for i := range 6 {
		all = append(all, put(t, h, h.Inbox(), simple("a@example.com", "b@example.com", "m", "Tue, 01 Dec 2026 10:00:00 +0000", "x"), time.Date(2026, 12, 1, i, 0, 0, 0, time.UTC), 0))
	}
	q := func(extra string) map[string]any {
		t.Helper()
		rs := ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","sort":[{"property":"receivedAt"}]`+extra+`},"q"]`)
		return args(t, rs, 0, "Email/query")
	}
	for name, c := range map[string]struct {
		extra string
		want  []string
		pos   float64
	}{
		"position":          {`,"position":2,"limit":2`, all[2:4], 2},
		"negativePosition":  {`,"position":-2`, all[4:], 4},
		"veryNegative":      {`,"position":-100,"limit":1`, all[:1], 0},
		"pastTheEnd":        {`,"position":10`, nil, 6},
		"anchor":            {`,"anchor":"` + all[3] + `","limit":2`, all[3:5], 3},
		"anchorOffset":      {`,"anchor":"` + all[3] + `","anchorOffset":-2,"limit":2`, all[1:3], 1},
		"anchorBeforeStart": {`,"anchor":"` + all[1] + `","anchorOffset":-5,"limit":1`, all[:1], 0},
		"zeroLimit":         {`,"limit":0`, nil, 0},
	} {
		got := q(c.extra)
		if !slices.Equal(ids(got["ids"]), c.want) || got["position"] != c.pos {
			t.Errorf("%s: %v", name, got)
		}
		if _, ok := got["limit"]; ok && strings.Contains(c.extra, "limit") {
			t.Errorf("%s: limit given back without a clamp", name)
		}
	}
	if got := q(`,"limit":5000`); got["limit"] != float64(maxQueryLimit) || len(ids(got["ids"])) != 6 {
		t.Fatalf("%v", got)
	}
	if got := q(``); got["limit"] != float64(maxQueryLimit) {
		t.Fatalf("no limit: %v", got)
	}
	rs := ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","anchor":"enope"},"q"]`)
	if errType(t, rs, 0) != "anchorNotFound" {
		t.Fatal(rs)
	}
	rs = ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","limit":-1},"q"]`)
	if errType(t, rs, 0) != "invalidArguments" {
		t.Fatal(rs)
	}
	rs = ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","collapseThreads":true,"sort":[{"property":"receivedAt"}],"limit":3},"q"]`)
	if got := ids(args(t, rs, 0, "Email/query")["ids"]); !slices.Equal(got, all[:3]) {
		t.Fatal(got)
	}
	rs = ts.mail(t, `["Email/queryChanges",{"accountId":"`+acct(mbOne)+`","sinceQueryState":"`+h.State()+`"},"c"]`)
	if errType(t, rs, 0) != "cannotCalculateChanges" {
		t.Fatal(rs)
	}
	rs = ts.mailAs(t, userTwo, passTwo, `["Email/query",{"accountId":"`+acct(mbOne)+`"},"q"],["Email/queryChanges",{"accountId":"`+acct(mbOne)+`"},"c"]`)
	if errType(t, rs, 0) != "accountNotFound" || errType(t, rs, 1) != "accountNotFound" {
		t.Fatal(rs)
	}
}

func TestBaseSubject(t *testing.T) {
	for in, want := range map[string]string{
		"Re: Fwd: Banana":        "banana",
		"RE:   re: x":            "x",
		"[list] Re: hello (fwd)": "hello",
		"[only]":                 "[only]",
		"  plain  words ":        "plain words",
		"":                       "",
	} {
		if got := mailtext.BaseSubject(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
