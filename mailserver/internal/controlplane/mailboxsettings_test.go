// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// A settings call names the method and the mailbox that signed in, and answers the response or the method error; what
// trying again cannot help is a method error, the rest ErrUnavailable; the document is never in an error (#2236).
func TestSettingsCall(t *testing.T) {
	const canary = "canary-7f3a91@example.com"
	ctx := context.Background()
	args := json.RawMessage(`{"version":1,"settings":{"imageSenders":["` + canary + `"]}}`)
	c, path, got := newAIFake(t, 200, `{"response":{"version":2,"updatedAt":"2026-12-27T12:00:00.000Z"}}`)
	a, err := c.SettingsCall(ctx, "one@example.com", linkedMailbox, "MailboxSettings/set", args)
	if err != nil || a.Error != nil || !strings.Contains(string(a.Response), `"version":2`) {
		t.Fatalf("%v %+v", err, a)
	}
	var sent struct {
		Mailbox struct {
			Address string            `json:"address"`
			Store   map[string]string `json:"store"`
		} `json:"mailbox"`
		Method    string          `json:"method"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(*got, &sent); err != nil {
		t.Fatal(err)
	}
	if *path != "/internal/v1/mailbox-settings/jmap" || sent.Mailbox.Address != "one@example.com" || sent.Mailbox.Store["tenant"] != linkedMailbox.Tenant ||
		sent.Mailbox.Store["mailbox"] != linkedMailbox.ID || sent.Method != "MailboxSettings/set" || string(sent.Arguments) != string(args) {
		t.Fatalf("%s %+v", *path, sent)
	}

	// a method error comes back as it is, and JSON the control plane cannot read is one too
	c, _, _ = newAIFake(t, 200, `{"error":{"type":"stateMismatch","description":"Read them again first."}}`)
	if a, err = c.SettingsCall(ctx, "one@example.com", linkedMailbox, "MailboxSettings/set", args); err != nil || a.Error == nil || a.Error.Type != "stateMismatch" {
		t.Fatalf("%v %+v", err, a)
	}
	c, _, _ = newAIFake(t, 400, `{"status":400,"code":"invalid_json"}`)
	if a, err = c.SettingsCall(ctx, "one@example.com", linkedMailbox, "MailboxSettings/set", args); err != nil || a.Error == nil || a.Error.Type != "invalidArguments" {
		t.Fatalf("%v %+v", err, a)
	}
	c, _, _ = newAIFake(t, 403, `{"status":403,"code":"may_not_keep_settings"}`)
	var refused *Refused
	if _, err := c.SettingsCall(ctx, "one@example.com", linkedMailbox, "MailboxSettings/get", json.RawMessage(`{}`)); !errors.As(err, &refused) {
		t.Fatalf("%v", err)
	}
	for _, status := range []int{404, 422, 500} {
		c, _, _ = newAIFake(t, status, `{"status":1,"code":"x"}`)
		if _, err := c.SettingsCall(ctx, "one@example.com", linkedMailbox, "MailboxSettings/set", args); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), canary) {
			t.Fatalf("%d: %v", status, err)
		}
	}

	// nothing is sent for another method, no mailbox, arguments that are not JSON, or a document too large to send
	c, path, _ = newAIFake(t, 200, `{"response":{}}`)
	*path = ""
	if _, err := c.SettingsCall(ctx, "one@example.com", linkedMailbox, "AiSettings/get", json.RawMessage(`{}`)); err == nil {
		t.Fatal("another method")
	}
	if _, err := c.SettingsCall(ctx, "", linkedMailbox, "MailboxSettings/get", json.RawMessage(`{}`)); err == nil {
		t.Fatal("no address")
	}
	if _, err := c.SettingsCall(ctx, "one@example.com", linkedMailbox, "MailboxSettings/set", json.RawMessage(`{"version":`)); err == nil {
		t.Fatal("not JSON")
	}
	// "<" is one byte here and six as sent
	for _, big := range []string{strings.Repeat("a", MaxSettingsCall), strings.Repeat("<", MaxSettingsCall/6)} {
		a, err = c.SettingsCall(ctx, "one@example.com", linkedMailbox, "MailboxSettings/set", json.RawMessage(`{"version":0,"settings":{"labelsTitle":"`+big+`"}}`))
		if err != nil || a.Error == nil || a.Error.Type != "tooLarge" {
			t.Fatalf("%v %+v", err, a)
		}
	}
	if *path != "" {
		t.Fatalf("sent to %s", *path)
	}

	// a document of the full size goes both ways, over the other calls' answer size
	full := strings.Repeat("a", 65_500)
	c, _, got = newAIFake(t, 200, `{"response":{"version":1,"settings":{"x":"`+full+`"},"updatedAt":null}}`)
	a, err = c.SettingsCall(ctx, "one@example.com", linkedMailbox, "MailboxSettings/set", json.RawMessage(`{"version":0,"settings":{"x":"`+full+`"}}`))
	if err != nil || a.Error != nil || len(a.Response) <= 65_500 || !strings.Contains(string(*got), full) {
		t.Fatalf("%v %d", err, len(a.Response))
	}
}
