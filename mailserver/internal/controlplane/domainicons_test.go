// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/domainicons"
)

const iconTenant = "tnt_01HZY3T5N6K8M9P0Q1R2S3T4V5"

const iconTenantsAnswer = `{"tenants":[{"tenant":"` + iconTenant + `","tenant_store_id":"11111111-1111-4111-8111-111111111111","source":"cdn_test","monthly_cap":5000,"spent_this_month":12,"paused_until":"2027-01-01T00:00:00Z","paused_reason":"cap","own_domains":["example.com"]}]}`

func TestDomainIconTenants(t *testing.T) {
	c, _ := newLinkedFake(t, 200, iconTenantsAnswer)
	got, err := NewDomainIconControl(c).Tenants(context.Background())
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	g := got[0]
	if g.ID != iconTenant || g.Store != "11111111-1111-4111-8111-111111111111" || g.Source != domainicons.SourceCDN || g.Cap == nil || *g.Cap != 5000 ||
		g.Spent != 12 || !g.PausedUntil.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) || g.PausedReason != "cap" || len(g.Own) != 1 || g.Own[0] != "example.com" {
		t.Fatalf("%+v", g)
	}
	c, _ = newLinkedFake(t, 404, `{"type":"about:blank","title":"Not found","status":404,"code":"not_found"}`)
	if got, err := NewDomainIconControl(c).Tenants(context.Background()); err != nil || got != nil {
		t.Fatalf("a control plane from before the lookups: %v %v", got, err)
	}
	for _, bad := range []string{
		`{}`, `[]`, `{"tenants":[],"extra":1}`,
		strings.Replace(iconTenantsAnswer, `"cdn_test"`, `"cdn"`, 1),
		strings.Replace(iconTenantsAnswer, iconTenant, "tnt_short", 1),
		strings.Replace(iconTenantsAnswer, `"11111111-1111-4111-8111-111111111111"`, `"../x"`, 1),
		strings.Replace(iconTenantsAnswer, `5000`, `0`, 1),
		strings.Replace(iconTenantsAnswer, `"spent_this_month":12`, `"spent_this_month":-1`, 1),
		strings.Replace(iconTenantsAnswer, `"2027-01-01T00:00:00Z"`, `"soon"`, 1),
		strings.Replace(iconTenantsAnswer, `"example.com"`, `"exa mple.com"`, 1),
		strings.Replace(iconTenantsAnswer, `"own_domains"`, `"key":"sk_x","own_domains"`, 1),
	} {
		c, _ = newLinkedFake(t, 200, bad)
		if _, err := NewDomainIconControl(c).Tenants(context.Background()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

func TestDomainIconKey(t *testing.T) {
	const secret = "sk_canary_key_0123456789abcdef"
	c, sent := newLinkedFake(t, 200, `{"key":"`+secret+`"}`)
	k, err := NewDomainIconControl(c).Key(context.Background(), iconTenant)
	if err != nil || k.Empty() || string(*sent) != "{}" {
		t.Fatalf("%v %s", err, *sent)
	}
	// the key never shows in formatted text or JSON
	j, _ := json.Marshal(struct{ K domainicons.Key }{k})
	for _, s := range []string{fmt.Sprint(k), fmt.Sprintf("%v %+v %#v %s %q", k, k, k, k, k), string(j)} {
		if strings.Contains(s, secret) {
			t.Fatalf("the key is printed: %s", s)
		}
	}
	c, _ = newLinkedFake(t, 404, `{"type":"about:blank","title":"No key","status":404,"code":"no_key"}`)
	if _, err := NewDomainIconControl(c).Key(context.Background(), iconTenant); !errors.Is(err, domainicons.ErrNoKey) {
		t.Fatalf("%v", err)
	}
	for _, bad := range []string{`{}`, `{"key":""}`, `{"key":"sk_a b"}`, `{"key":"sk_x","extra":1}`, `{"key":"` + strings.Repeat("k", 301) + `"}`} {
		c, _ = newLinkedFake(t, 200, bad)
		_, err := NewDomainIconControl(c).Key(context.Background(), iconTenant)
		if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "sk_") {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	if _, err := NewDomainIconControl(c).Key(context.Background(), "../tenants"); err == nil {
		t.Fatal("a bad tenant id is sent")
	}
}

func TestDomainIconReport(t *testing.T) {
	c, sent := newLinkedFake(t, 204, ``)
	remaining, allowance := 498, 500
	err := NewDomainIconControl(c).Report(context.Background(), iconTenant, domainicons.Report{
		IconsFound: 3, WithoutLogo: 1, Spent: 8, PausedUntil: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), PausedReason: domainicons.PauseCredits,
		Account: &domainicons.Account{Remaining: &remaining, Allowance: &allowance, RenewsAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
	})
	want := `{"icons_found":3,"domains_without_logo":1,"spent":8,"key_refused":false,"paused_until":"2027-01-01T00:00:00Z","paused_reason":"credits","account":{"credits_remaining":498,"monthly_allowance":500,"renews_at":"2027-01-01T00:00:00Z"}}`
	if err != nil || string(*sent) != want {
		t.Fatalf("%v\n%s\n%s", err, *sent, want)
	}
	c, sent = newLinkedFake(t, 204, ``)
	if err := NewDomainIconControl(c).Report(context.Background(), iconTenant, domainicons.Report{KeyRefused: true}); err != nil ||
		string(*sent) != `{"icons_found":0,"domains_without_logo":0,"spent":0,"key_refused":true,"paused_until":null,"paused_reason":null,"account":null}` {
		t.Fatalf("%v %s", err, *sent)
	}
	c, _ = newLinkedFake(t, 404, `{"type":"about:blank","title":"Not found","status":404,"code":"not_found"}`)
	if err := NewDomainIconControl(c).Report(context.Background(), iconTenant, domainicons.Report{}); !errors.Is(err, ErrUnknownTenant) {
		t.Fatalf("%v", err)
	}
}
