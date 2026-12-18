// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// checkOnly is a transport that takes https URLs with keys and never sends.
type checkOnly struct{}

func (checkOnly) Name() string { return "check" }
func (checkOnly) Check(s push.Subscription) error {
	if len(s.URL) < 9 || s.URL[:8] != "https://" || len(s.P256DH) == 0 || len(s.Auth) == 0 {
		return errors.New("no")
	}
	return nil
}
func (checkOnly) Send(context.Context, push.Subscription, push.Message) error { return nil }

// FuzzPushSubscription: any create and update either is refused with invalidProperties or gives a subscription
// within the limits: an id, a code, an expiry within maxPushExpiry, at most maxPushTypes types; and an update never
// verifies without the code.
func FuzzPushSubscription(f *testing.F) {
	for _, s := range [][2]string{
		{`{"deviceClientId":"d","url":"https://push.example.com/x","keys":{"p256dh":"BAAA","auth":"AAAA"},"types":["Email"],"expires":"2027-01-01T00:00:00Z"}`, `{"verificationCode":"x","types":null,"expires":null}`},
		{`{"deviceClientId":"d","url":"https://push.example.com/x","keys":{"p256dh":"BAAA==","auth":"AAAA"},"verificationCode":null}`, `{"url":"https://other.example.com"}`},
		{`{"url":1,"keys":[],"types":"x"}`, `{"expires":"2020-01-01T00:00:00Z","types":[""]}`},
	} {
		f.Add([]byte(s[0]), []byte(s[1]))
	}
	p := &pusher{t: checkOnly{}}
	now := time.Unix(1_800_000_000, 0)
	f.Fuzz(func(t *testing.T, create, update []byte) {
		if len(create) > 1<<16 || len(update) > 1<<16 || !checkDepth(create, 32) || !checkDepth(update, 32) {
			return
		}
		var obj, patch map[string]json.RawMessage
		if json.Unmarshal(create, &obj) != nil || json.Unmarshal(update, &patch) != nil {
			return
		}
		sub, se := p.newSubscription(store.Mailbox{Tenant: "t", ID: "m"}, obj, now)
		if se != nil {
			if se.Type != "invalidProperties" || len(se.Properties) == 0 {
				t.Fatalf("create refused with %+v", se)
			}
			return
		}
		check := func(s pushSub) {
			if s.ID == "" || s.Code == "" || s.DeviceClientID == "" || s.URL == "" || !s.Expires.After(now) || s.Expires.After(now.Add(maxPushExpiry)) || len(s.Types) > maxPushTypes {
				t.Fatalf("subscription out of its limits: %+v", s)
			}
		}
		check(sub)
		if sub.Verified {
			t.Fatal("verified at create")
		}
		next, _, se := patchPushSubscription(sub, patch, now)
		if se != nil {
			if se.Type != "invalidProperties" {
				t.Fatalf("update refused with %+v", se)
			}
			return
		}
		check(next)
		if next.Verified {
			var code string
			if json.Unmarshal(patch["verificationCode"], &code) != nil || code != sub.Code {
				t.Fatal("verified without the code")
			}
		}
		if next.URL != sub.URL || next.P256DH != sub.P256DH || next.DeviceClientID != sub.DeviceClientID || next.ID != sub.ID {
			t.Fatal("a fixed property changed")
		}
	})
}
