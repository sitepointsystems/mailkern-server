// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package push

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// prefixTransport takes the addresses under its prefix; refuse, when set, claims them and refuses them.
type prefixTransport struct {
	name, prefix string
	refuse       bool
}

func (p prefixTransport) Name() string { return p.name }

func (p prefixTransport) Check(sub Subscription) error {
	switch {
	case !strings.HasPrefix(sub.URL, p.prefix):
		return fmt.Errorf("%w: %s", ErrNotMine, p.name)
	case p.refuse:
		return errors.New(p.name + " refuses it")
	}
	return nil
}

func (p prefixTransport) Send(context.Context, Subscription, Message) error { return nil }

func TestMuxPick(t *testing.T) {
	relay := prefixTransport{name: "relay", prefix: "https://mail.example.com/push/apns/d/"}
	web := prefixTransport{name: "web", prefix: "https://"}
	m := Mux{relay, Mux{web}}
	if got, err := m.Pick(Subscription{URL: "https://mail.example.com/push/apns/d/x"}); err != nil || got.Name() != "relay" {
		t.Fatalf("a relay address: %v %v", got, err)
	}
	if got, err := m.Pick(Subscription{URL: "https://push.example.com/x"}); err != nil || got.Name() != "mux" {
		t.Fatalf("a web push address: %v %v", got, err)
	}
	// A transport that claims an address and refuses it ends the search: the next one does not get it.
	m = Mux{prefixTransport{name: "relay", prefix: relay.prefix, refuse: true}, web}
	if _, err := m.Pick(Subscription{URL: "https://mail.example.com/push/apns/d/x"}); err == nil || err.Error() != "relay refuses it" {
		t.Fatalf("a refused relay address went on: %v", err)
	}
	if _, err := (Mux{relay}).Pick(Subscription{URL: "http://x"}); !errors.Is(err, ErrNotMine) {
		t.Fatalf("no transport: %v", err)
	}
	if _, err := (Mux{}).Pick(Subscription{URL: "https://x"}); !errors.Is(err, ErrNoTransport) {
		t.Fatalf("an empty mux: %v", err)
	}
}
