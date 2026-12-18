// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package push is the interface between the JMAP server's push subscriptions (RFC 8620, section 7.2) and the
// services that carry a push message to a device (work item #689).
//
//   - A Transport carries a message to one subscription: web push (package webpush, RFC 8030 with RFC 8291
//     encryption and RFC 8292 VAPID) for browsers now; APNs and FCM later, each a Transport of its own with the
//     Apple and Google push keys the owner supplies. Nothing in the JMAP server names a transport.
//   - Mux picks the transport of a subscription by asking each in turn whether it takes it (Transport.Check).
//   - Send answers nil, ErrGone (the subscription no longer exists at the service: delete it), a *RetryLater
//     (the service asked us to wait), ErrRefused (the service refused this message for good) or another error
//     (a temporary failure: the network, a 5xx).
package push

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Subscription is where a push message goes: the URL the client gave, and the keys of the client to encrypt
// the message for (RFC 8620's "keys" object, base64url-decoded). Keys are nil when the client gave none. Owner is
// the JMAP account id the subscription belongs to; a transport whose addresses belong to accounts of this server
// (the APNs relay) checks it, web push does not need it.
type Subscription struct {
	URL    string
	P256DH []byte // the client's P-256 public key, uncompressed (65 bytes)
	Auth   []byte // the client's authentication secret (16 bytes)
	Owner  string // the account id
}

// Urgency of a message (RFC 8030, 5.3).
const (
	UrgencyVeryLow = "very-low"
	UrgencyLow     = "low"
	UrgencyNormal  = "normal"
	UrgencyHigh    = "high"
)

// Message is one push message.
type Message struct {
	Body    []byte        // the JSON object (a StateChange or a PushVerification)
	TTL     time.Duration // how long the service keeps it for a device that is offline
	Urgency string        // one of the Urgency names, or "" for normal
	Topic   string        // a message with the same topic replaces one the service still holds; "" for none
}

// Transport carries messages to the subscriptions it takes.
type Transport interface {
	// Name names the transport in logs ("webpush").
	Name() string
	// Check answers nil when the transport takes the subscription, or why not. It must not reach the network.
	Check(sub Subscription) error
	// Send sends one message.
	Send(ctx context.Context, sub Subscription, msg Message) error
}

// ErrGone: the service says the subscription no longer exists (HTTP 404 or 410 for web push).
var ErrGone = errors.New("push: the subscription is gone")

// ErrRefused: the service refused the message and sending it again will not help (a 4xx other than 404, 410
// and 429).
var ErrRefused = errors.New("push: the service refused the message")

// ErrNoTransport: no transport takes the subscription.
var ErrNoTransport = errors.New("push: no transport takes this subscription")

// ErrNotMine: a transport's Check answers an error that wraps it when the address is not one the transport serves
// at all, so Mux asks the next. Any other error from Check means the address is the transport's but cannot be
// used, and Mux asks no other transport (an APNs relay address of another account must not become web push).
var ErrNotMine = errors.New("push: not an address of this transport")

// RetryLater: the service asked for a pause (HTTP 429), of After when it said how long.
type RetryLater struct{ After time.Duration }

func (r *RetryLater) Error() string {
	return fmt.Sprintf("push: the service asks to retry after %s", r.After)
}

// Mux is a Transport over several: a subscription goes to the first that takes it.
type Mux []Transport

// Name names the transport that takes nothing in particular.
func (m Mux) Name() string { return "mux" }

// Pick returns the transport that takes sub. A transport that answers ErrNotMine is passed over; one that
// answers another error claims the address and refuses it, and Pick stops there.
func (m Mux) Pick(sub Subscription) (Transport, error) {
	var first error
	for _, t := range m {
		err := t.Check(sub)
		if err == nil {
			return t, nil
		}
		if !errors.Is(err, ErrNotMine) {
			return nil, err
		}
		if first == nil {
			first = err
		}
	}
	if first != nil {
		return nil, first
	}
	return nil, ErrNoTransport
}

// Check answers nil when a transport takes sub, otherwise the first transport's reason.
func (m Mux) Check(sub Subscription) error {
	_, err := m.Pick(sub)
	return err
}

// Send sends through the transport that takes sub.
func (m Mux) Send(ctx context.Context, sub Subscription, msg Message) error {
	t, err := m.Pick(sub)
	if err != nil {
		return err
	}
	return t.Send(ctx, sub, msg)
}
