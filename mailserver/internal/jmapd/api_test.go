package jmapd

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// Core/echo answers its arguments; calls run in order; an unknown method, or a method whose capability the
// request did not name, is a method error and the next call still runs.
func TestAPIEcho(t *testing.T) {
	ts := newTestServer(t, nil)
	status, v := ts.api(t, `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[
		["Core/echo",{"hello":true,"high":5},"c1"],
		["Mailbox/get",{},"c2"],
		["Core/echo",{"n":[1,2]},"c3"]]}`)
	if status != 200 {
		t.Fatalf("%d %v", status, v)
	}
	r := responses(t, v)
	if len(r) != 3 || r[0][0] != "Core/echo" || !reflect.DeepEqual(r[0][1], map[string]any{"hello": true, "high": 5.0}) || r[0][2] != "c1" {
		t.Fatalf("%v", r)
	}
	if r[1][0] != "error" || r[1][1].(map[string]any)["type"] != "unknownMethod" || r[1][2] != "c2" || r[2][2] != "c3" {
		t.Fatalf("%v", r)
	}
	if _, ok := v["createdIds"]; ok || len(v["sessionState"].(string)) != 16 {
		t.Fatalf("%v", v)
	}
	// The method's capability is not in using.
	_, v = ts.api(t, `{"using":[],"methodCalls":[["Core/echo",{},"c1"]]}`)
	if r := responses(t, v); r[0][1].(map[string]any)["type"] != "unknownMethod" {
		t.Fatalf("%v", r)
	}
	// createdIds come back when they were sent, even empty.
	_, v = ts.api(t, `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[],"createdIds":{}}`)
	if ids, ok := v["createdIds"].(map[string]any); !ok || len(ids) != 0 || len(responses(t, v)) != 0 {
		t.Fatalf("%v", v)
	}
	// The session state matches the session resource's.
	s := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	if s["state"] != v["sessionState"] {
		t.Fatalf("%v %v", s["state"], v["sessionState"])
	}
}

// Result references (RFC 8620, 3.7), with the "*" path and the flattening of arrays, and their errors.
func TestResultReferences(t *testing.T) {
	ts := newTestServer(t, nil)
	_, v := ts.api(t, `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[
		["Core/echo",{"list":[{"id":"a","tags":["x","y"]},{"id":"b","tags":["z"]}],"n":7},"c1"],
		["Core/echo",{"#ids":{"resultOf":"c1","name":"Core/echo","path":"/list/*/id"},
		              "#tags":{"resultOf":"c1","name":"Core/echo","path":"/list/*/tags"},
		              "#n":{"resultOf":"c1","name":"Core/echo","path":"/n"},
		              "#all":{"resultOf":"c1","name":"Core/echo","path":""},
		              "#first":{"resultOf":"c1","name":"Core/echo","path":"/list/0/id"}},"c2"],
		["Core/echo",{"#x":{"resultOf":"c9","name":"Core/echo","path":"/n"}},"c3"],
		["Core/echo",{"#x":{"resultOf":"c1","name":"Mailbox/get","path":"/n"}},"c4"],
		["Core/echo",{"#x":{"resultOf":"c1","name":"Core/echo","path":"/missing"}},"c5"],
		["Core/echo",{"#x":{"resultOf":"c1","name":"Core/echo","path":"/list/01/id"}},"c6"],
		["Core/echo",{"x":1,"#x":{"resultOf":"c1","name":"Core/echo","path":"/n"}},"c7"],
		["Core/echo",{"#x":{"resultOf":"c1","name":"Core/echo"}},"c8"],
		["Core/echo",{"#x":{"resultOf":"c1","name":"Core/echo","path":"/n","more":1}},"c9"],
		["Core/echo",{"#x":{"resultOf":"c3","name":"error","path":"/type"}},"c10"]]}`)
	r := responses(t, v)
	got := r[1][1].(map[string]any)
	want := map[string]any{"ids": []any{"a", "b"}, "tags": []any{"x", "y", "z"}, "n": 7.0, "first": "a",
		"all": map[string]any{"list": []any{map[string]any{"id": "a", "tags": []any{"x", "y"}}, map[string]any{"id": "b", "tags": []any{"z"}}}, "n": 7.0}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	for i, typ := range []string{"invalidResultReference", "invalidResultReference", "invalidResultReference", "invalidResultReference", "invalidArguments", "invalidResultReference", "invalidResultReference"} {
		if e := r[2+i]; e[0] != "error" || e[1].(map[string]any)["type"] != typ {
			t.Errorf("c%d: %v", 3+i, e)
		}
	}
	// An error response is a response like any other: its arguments can be referred to.
	if r[9][0] != "Core/echo" || r[9][1].(map[string]any)["x"] != "invalidResultReference" {
		t.Fatalf("%v", r[9])
	}
}

// Requests that are not JMAP requests, or over the limits, are refused as a whole with a problem document.
func TestAPIRequestErrors(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxSizeRequest = 4096 })
	calls := strings.Repeat(`["Core/echo",{},"c"],`, 16)
	for name, c := range map[string]struct {
		body, ctype, typ, limit string
	}{
		"not JSON":             {`{"using":`, "", errNotJSON, ""},
		"not UTF-8":            {"{\"using\":[\"\xff\"],\"methodCalls\":[]}", "", errNotJSON, ""},
		"text/plain":           {`{"using":[],"methodCalls":[]}`, "text/plain", errNotJSON, ""},
		"no using":             {`{"methodCalls":[]}`, "", errNotRequest, ""},
		"no methodCalls":       {`{"using":[]}`, "", errNotRequest, ""},
		"an unknown property":  {`{"using":[],"methodCalls":[],"x":1}`, "", errNotRequest, ""},
		"an array":             {`[]`, "", errNotRequest, ""},
		"a call of two":        {`{"using":[],"methodCalls":[["Core/echo",{}]]}`, "", errNotRequest, ""},
		"arguments not object": {`{"using":[],"methodCalls":[["Core/echo",[],"c"]]}`, "", errNotRequest, ""},
		"a number for a name":  {`{"using":[],"methodCalls":[[1,{},"c"]]}`, "", errNotRequest, ""},
		"a bad created id":     {`{"using":[],"methodCalls":[],"createdIds":{"a b":"x"}}`, "", errNotRequest, ""},
		"unknown capability":   {`{"using":["urn:example:not-a-capability"],"methodCalls":[]}`, "", errUnknownCapability, ""},
		"too deep":             {`{"using":[],"methodCalls":[["Core/echo",{"a":` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `},"c"]]}`, "", errNotRequest, ""},
		"17 calls":             {`{"using":[],"methodCalls":[` + calls + `["Core/echo",{},"c"]]}`, "", errLimit, "maxCallsInRequest"},
		"too large":            {`{"using":[],"methodCalls":[],"x":"` + strings.Repeat("a", 5000) + `"}`, "", errLimit, "maxSizeRequest"},
	} {
		h := map[string]string{}
		if c.ctype != "" {
			h["Content-Type"] = c.ctype
		}
		r := ts.call(t, http.MethodPost, "/jmap/api", c.body, userOne, passOne, h)
		v := r.json(t)
		if r.status != 400 || r.header.Get("Content-Type") != "application/problem+json" || v["type"] != c.typ || c.limit != "" && v["limit"] != c.limit {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// application/json with a charset is application/json.
	if r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":[],"methodCalls":[]}`, userOne, passOne, map[string]string{"Content-Type": "application/json; charset=utf-8"}); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
}

// Past MaxConcurrentRequests for one account, a request is refused with the limit; another account is not held
// up.
func TestConcurrentRequests(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxConcurrentRequests = 1 })
	if !ts.requests.take(mbOne) {
		t.Fatal("take")
	}
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":[],"methodCalls":[]}`, userOne, passOne, nil)
	if v := r.json(t); r.status != 400 || v["limit"] != "maxConcurrentRequests" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":[],"methodCalls":[]}`, userTwo, passTwo, nil); r.status != 200 {
		t.Fatalf("%d", r.status)
	}
	ts.requests.release(mbOne)
	if r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":[],"methodCalls":[]}`, userOne, passOne, nil); r.status != 200 {
		t.Fatalf("%d", r.status)
	}
	if len(ts.requests.n) != 0 {
		t.Fatalf("%v", ts.requests.n)
	}
}

func TestCheckDepth(t *testing.T) {
	for s, want := range map[string]bool{
		`{}`:                     true,
		`[[[]]]`:                 true,
		`[[[[]]]]`:               false,
		`"[[[[[[["`:              true,
		`["\"[[[["]`:             true,
		`{"a":{"b":{"c":{}}}}`:   false,
		`{"a":"\\","b":[[[1]]]}`: false,
	} {
		if got := checkDepth([]byte(s), 3); got != want {
			t.Errorf("%s: %v", s, got)
		}
	}
}

func TestEvalPointer(t *testing.T) {
	var v any
	_ = json.Unmarshal([]byte(`{"a/b":1,"m~n":2,"list":[{"x":[1,2]},{"x":3}],"e":[]}`), &v)
	for path, want := range map[string]string{
		"":            `{"a/b":1,"e":[],"list":[{"x":[1,2]},{"x":3}],"m~n":2}`,
		"/a~1b":       `1`,
		"/m~0n":       `2`,
		"/list/*/x":   `[1,2,3]`,
		"/list/1/x":   `3`,
		"/e/*/x":      `[]`,
		"/list/*":     `[{"x":[1,2]},{"x":3}]`,
		"/list/0/x/*": `[1,2]`,
	} {
		got, ok := evalPointer(v, path)
		if b, _ := json.Marshal(got); !ok || string(b) != want {
			t.Errorf("%q: %s %v", path, b, ok)
		}
	}
	for _, path := range []string{"a", "/nope", "/list/2/x", "/list/-1", "/list/01", "/list/x", "/a~2b", "/a~", "/list/*/y", "/m~n/x", "/" + strings.Repeat("a", maxPointer)} {
		if got, ok := evalPointer(v, path); ok {
			t.Errorf("%q: %v", path, got)
		}
	}
}
