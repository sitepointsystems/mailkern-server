// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newAIFake serves the /internal/v1/ai calls with one answer, and keeps the last path and body received.
func newAIFake(t *testing.T, status int, answer string) (*Client, *string, *[]byte) {
	t.Helper()
	path, got := new(string), new([]byte)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		*path = r.URL.Path
		*got, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return c, path, got
}

const aiCapAnswer = `{"model":"mistralai/mistral-small-2603","provider":"mistralai","statement":"When you use AI assist…","maxChars":{"translate":20000,"rewrite":20000,"summarize":60000,"draftReply":60000,"suggestSubject":20000},"maxInstructionChars":1000,"styles":["shorter","friendlier","formal","fix"],"languages":["en","da"],"settings":{"enabled":true,"noticeSeenAt":null,"language":null}}`

// The capability names the mailbox that signed in, is passed on as it is, is nil without the tenant's key, and
// anything not in the contract's form is ErrUnavailable.
func TestAICapability(t *testing.T) {
	c, path, got := newAIFake(t, 200, `{"capability":`+aiCapAnswer+`}`)
	v, err := c.AICapability(context.Background(), "one@example.com", linkedMailbox)
	if err != nil || string(v) != aiCapAnswer {
		t.Fatalf("%v %s", err, v)
	}
	if *path != "/internal/v1/ai/capability" {
		t.Fatalf("path %s", *path)
	}
	var sent map[string]any
	if json.Unmarshal(*got, &sent) != nil {
		t.Fatalf("%s", *got)
	}
	want := `{"mailbox":{"address":"one@example.com","store":{"mailbox":"` + linkedMailbox.ID + `","tenant":"` + linkedMailbox.Tenant + `"}}}`
	if b, _ := json.Marshal(sent); string(b) != want {
		t.Fatalf("sent %s", b)
	}

	// #1671: translate with segments, and its limit, are passed on as they are
	withSegments := strings.Replace(aiCapAnswer, `"maxInstructionChars":1000`, `"maxInstructionChars":1000,"translateSegments":true,"maxSegments":500`, 1)
	c, _, _ = newAIFake(t, 200, `{"capability":`+withSegments+`}`)
	if v, err := c.AICapability(context.Background(), "one@example.com", linkedMailbox); err != nil || string(v) != withSegments {
		t.Fatalf("segments: %v %s", err, v)
	}

	c, _, _ = newAIFake(t, 200, `{"capability":null}`)
	if v, err := c.AICapability(context.Background(), "one@example.com", linkedMailbox); err != nil || v != nil {
		t.Fatalf("no key: %v %s", err, v)
	}
	c, _, _ = newAIFake(t, 403, `{"type":"about:blank","title":"Forbidden","status":403,"code":"may_not_use_ai"}`)
	var refused *Refused
	if _, err := c.AICapability(context.Background(), "one@example.com", linkedMailbox); !errors.As(err, &refused) || refused.Code != "may_not_use_ai" {
		t.Fatalf("%v", err)
	}
	for _, bad := range []string{`{}`, `{"capability":[]}`, `{"capability":{}}`, `{"capability":` + aiCapAnswer + `,"extra":1}`,
		`{"capability":` + strings.Replace(aiCapAnswer, `"model":"mistralai/mistral-small-2603"`, `"model":""`, 1) + `}`,
		`{"capability":` + strings.Replace(aiCapAnswer, `"translate":20000`, `"translate":0`, 1) + `}`,
		`{"capability":` + strings.Replace(aiCapAnswer, `"styles"`, `"colours"`, 1) + `}`,
		`{"capability":` + strings.Replace(aiCapAnswer, `"maxInstructionChars":1000`, `"maxInstructionChars":1000,"translateSegments":true`, 1) + `}`,
		`{"capability":` + strings.Replace(aiCapAnswer, `"maxInstructionChars":1000`, `"maxInstructionChars":1000,"translateSegments":true,"maxSegments":0`, 1) + `}`} {
		c, _, _ = newAIFake(t, 200, bad)
		if _, err := c.AICapability(context.Background(), "one@example.com", linkedMailbox); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	c, _, _ = newAIFake(t, 500, `{}`)
	if _, err := c.AICapability(context.Background(), "one@example.com", linkedMailbox); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("%v", err)
	}
}

// A call names the method and the mailbox, carries the text, and answers the response or the method error; the text
// is never in an error, and only the AI methods go.
func TestAICall(t *testing.T) {
	const canary = "Canary-text-7f3a91 never in an error"
	args := json.RawMessage(`{"text":"` + canary + `","toLanguage":"en"}`)
	c, path, got := newAIFake(t, 200, `{"response":{"model":"mistralai/mistral-small-2603","text":"Hello","detectedLanguage":"de","charsIn":5,"charsOut":5}}`)
	a, err := c.AICall(context.Background(), "one@example.com", linkedMailbox, "Ai/translate", args)
	if err != nil || a.Error != nil || !strings.Contains(string(a.Response), `"text":"Hello"`) {
		t.Fatalf("%v %+v", err, a)
	}
	if *path != "/internal/v1/ai/jmap" || !strings.Contains(string(*got), `"method":"Ai/translate"`) || !strings.Contains(string(*got), canary) || !strings.Contains(string(*got), `"address":"one@example.com"`) {
		t.Fatalf("%s %s", *path, *got)
	}

	c, _, _ = newAIFake(t, 200, `{"error":{"type":"rateLimit","description":"Try again later.","retryAfter":120}}`)
	a, err = c.AICall(context.Background(), "one@example.com", linkedMailbox, "Ai/rewrite", args)
	if err != nil || a.Error == nil || a.Error.Type != "rateLimit" || a.Error.RetryAfter != 120 {
		t.Fatalf("%v %+v", err, a)
	}
	c, _, _ = newAIFake(t, 403, `{"type":"about:blank","title":"Forbidden","status":403,"code":"may_not_use_ai"}`)
	var refused *Refused
	if _, err := c.AICall(context.Background(), "one@example.com", linkedMailbox, "Ai/summarize", args); !errors.As(err, &refused) {
		t.Fatalf("%v", err)
	}
	for _, status := range []int{404, 413, 500} {
		c, _, _ = newAIFake(t, status, `{"type":"about:blank","title":"x","status":1,"code":"x"}`)
		_, err := c.AICall(context.Background(), "one@example.com", linkedMailbox, "Ai/summarize", args)
		if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), canary) {
			t.Fatalf("%d: %v", status, err)
		}
	}
	for _, bad := range []string{`{}`, `{"response":"text"}`, `{"response":{},"error":{"type":"x"}}`, `{"error":{"type":"not a type"}}`} {
		c, _, _ = newAIFake(t, 200, bad)
		if _, err := c.AICall(context.Background(), "one@example.com", linkedMailbox, "AiSettings/get", json.RawMessage(`{}`)); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}

	// not an AI method, a bad mailbox, arguments that are not JSON or too large: nothing is sent
	c, path, _ = newAIFake(t, 200, `{"response":{}}`)
	*path = ""
	for _, tc := range []struct {
		method string
		args   json.RawMessage
	}{
		{"LinkedAccount/get", json.RawMessage(`{}`)},
		{"Ai/translate", json.RawMessage(`{"text":`)},
		{"Ai/summarize", json.RawMessage(`{"text":"` + strings.Repeat("a", MaxAIArguments) + `"}`)},
	} {
		if _, err := c.AICall(context.Background(), "one@example.com", linkedMailbox, tc.method, tc.args); err == nil || strings.Contains(err.Error(), canary) {
			t.Fatalf("%s: %v", tc.method, err)
		}
	}
	if _, err := c.AICall(context.Background(), "", linkedMailbox, "Ai/translate", args); err == nil {
		t.Fatal("no address")
	}
	if *path != "" {
		t.Fatalf("sent to %s", *path)
	}

	// a whole thread's text goes, far over the other calls' size, and so does an answer of 4,000 tokens
	long := strings.Repeat("ü", 60_000)
	answer := `{"response":{"model":"m","text":"` + strings.Repeat("ß", 40_000) + `","charsIn":60000,"charsOut":40000}}`
	c, _, got = newAIFake(t, 200, answer)
	a, err = c.AICall(context.Background(), "one@example.com", linkedMailbox, "Ai/summarize", json.RawMessage(`{"text":"`+long+`"}`))
	if err != nil || a.Error != nil || len(a.Response) <= MaxAnswerBytes || !strings.Contains(string(*got), long) {
		t.Fatalf("%v %d", err, len(a.Response))
	}
}
