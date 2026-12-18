// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sendas

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func own(a string) bool {
	return strings.EqualFold(a, "two@example.com") || strings.EqualFold(a, "alias@example.com")
}

func may(a string) bool { return strings.EqualFold(a, "team@example.com") }

func TestDecide(t *testing.T) {
	for _, c := range []struct {
		name         string
		from, sender []string
		want         Decision
		ok           bool
	}{
		{"its own address", []string{"two@example.com"}, nil, Decision{Mode: Own}, true},
		{"its alias with itself as Sender", []string{"alias@example.com"}, []string{"two@example.com"}, Decision{Mode: Own}, true},
		{"two of its own", []string{"two@example.com", "alias@example.com"}, nil, Decision{Mode: Own}, true},
		{"send as", []string{"Team@Example.com"}, nil, Decision{Mode: SendAs, Address: "team@example.com"}, true},
		{"send as, Sender the same", []string{"team@example.com"}, []string{"TEAM@example.com"}, Decision{Mode: SendAs, Address: "team@example.com"}, true},
		{"on behalf of", []string{"team@example.com"}, []string{"two@example.com"}, Decision{Mode: OnBehalf, Address: "team@example.com"}, true},
		{"on behalf of, as its alias", []string{"team@example.com"}, []string{"alias@example.com"}, Decision{Mode: OnBehalf, Address: "team@example.com"}, true},
		{"no From", nil, nil, Decision{}, false},
		{"a mailbox it may not send as", []string{"one@example.com"}, nil, Decision{}, false},
		{"on behalf of one it may not", []string{"one@example.com"}, []string{"two@example.com"}, Decision{}, false},
		{"the shared address with another", []string{"team@example.com", "two@example.com"}, nil, Decision{}, false},
		{"its own From, the shared Sender", []string{"two@example.com"}, []string{"team@example.com"}, Decision{}, false},
		{"a stranger as Sender", []string{"team@example.com"}, []string{"one@example.com"}, Decision{}, false},
		{"two Senders", []string{"team@example.com"}, []string{"two@example.com", "alias@example.com"}, Decision{}, false},
		{"two own Senders", []string{"two@example.com"}, []string{"two@example.com", "alias@example.com"}, Decision{}, false},
		{"not an address", []string{"team@example.com@x"}, nil, Decision{}, false},
		{"a space", []string{"team @example.com"}, nil, Decision{}, false},
	} {
		got, ok := Decide(c.from, c.sender, own, may)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: %+v %v", c.name, got, ok)
		}
	}
	asked := 0
	if _, ok := Decide([]string{"two@example.com"}, nil, own, func(string) bool { asked++; return true }); !ok || asked != 0 {
		t.Fatalf("the right is asked for the account's own address: %v %d", ok, asked)
	}
}

func TestSenders(t *testing.T) {
	for _, c := range []struct {
		name         string
		header       string
		from, sender []string
		err          bool
	}{
		{"From and Sender", "From: Team <team@example.com>\r\nSender: two@example.com\r\nTo: x@example.net\r\n\r\n", []string{"team@example.com"}, []string{"two@example.com"}, false},
		{"no blank line", "From: two@example.com\r\n", []string{"two@example.com"}, nil, false},
		{"no From", "To: x@example.net\r\n\r\n", nil, nil, false},
		{"two From fields", "From: two@example.com\r\nFrom: team@example.com\r\n\r\n", nil, nil, true},
		{"two Sender fields", "From: team@example.com\r\nSender: two@example.com\r\nSender: one@example.com\r\n\r\n", nil, nil, true},
		{"an empty From", "From: \r\n\r\n", nil, nil, true},
		{"a group in From", "From: Team: team@example.com;\r\n\r\n", nil, nil, true},
		{"two Sender addresses", "From: team@example.com\r\nSender: two@example.com, one@example.com\r\n\r\n", nil, nil, true},
		{"an encoded name", "From: =?utf-8?q?T=C3=A9am?= <team@example.com>\r\n\r\n", []string{"team@example.com"}, nil, false},
	} {
		from, sender, err := Senders([]byte(c.header))
		if (err != nil) != c.err || !slices.Equal(from, c.from) || !slices.Equal(sender, c.sender) {
			t.Errorf("%s: %v %v %v", c.name, from, sender, err)
		}
		if err != nil && !errors.Is(err, ErrHeader) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// FuzzSenders reads any header section and holds the rule to its promises: a message passes only as the account's
// own, or with one From address that may be sent as and a Sender that is absent, that address or the account's own.
func FuzzSenders(f *testing.F) {
	for _, s := range []string{
		"From: team@example.com\r\nSender: two@example.com\r\n\r\n",
		"From: two@example.com\r\n\r\n",
		"From: \"Team, the\" <team@example.com>\r\nSender: <team@example.com>\r\n\r\n",
		"From: team@example.com, two@example.com\r\n\r\n",
		"From: =?utf-8?b?w6k=?= <team@example.com>\r\nFrom: x@y\r\n\r\n",
		"Sender: two@example.com\r\n\r\n",
		"From: Team: team@example.com;\r\n\r\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, header []byte) {
		from, sender, err := Senders(header)
		if err != nil {
			if !errors.Is(err, ErrHeader) || from != nil || sender != nil {
				t.Fatalf("%v %v %v", from, sender, err)
			}
			return
		}
		if len(sender) > 1 {
			t.Fatalf("more than one Sender read: %v", sender)
		}
		d, ok := Decide(from, sender, own, may)
		if !ok {
			return
		}
		switch d.Mode {
		case Own:
			for _, a := range append(slices.Clone(from), sender...) {
				if !own(a) {
					t.Fatalf("passed as its own with %q", a)
				}
			}
		case SendAs, OnBehalf:
			if len(from) != 1 || !may(from[0]) || d.Address != strings.ToLower(from[0]) || own(from[0]) {
				t.Fatalf("delegated with From %v: %+v", from, d)
			}
			if d.Mode == SendAs && len(sender) == 1 && !strings.EqualFold(sender[0], from[0]) {
				t.Fatalf("send as with Sender %v", sender)
			}
			if d.Mode == OnBehalf && (len(sender) != 1 || !own(sender[0])) {
				t.Fatalf("on behalf of with Sender %v", sender)
			}
		default:
			t.Fatalf("mode %q", d.Mode)
		}
	})
}
