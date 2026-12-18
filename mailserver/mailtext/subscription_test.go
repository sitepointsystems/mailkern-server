// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"strings"
	"testing"
)

// The subscriptions view (#1156, S1): a List-Unsubscribe with a URI and the first From mailbox.
func TestSummaryOfASubscription(t *testing.T) {
	long := strings.Repeat("a", MaxSenderBytes-len("@example.com")+1) + "@example.com"
	for _, c := range []struct {
		name, header        string
		unsubscribe         bool
		sender, senderName string
	}{
		{"both ways", "From: =?UTF-8?Q?J=C3=B6rg?= News <News@Example.COM>, other@example.com\r\nList-Unsubscribe: <mailto:leave@example.com>,\r\n <https://example.com/u?a=1>\r\n", true, "news@example.com", "Jörg News"},
		{"https only", "From: shop@example.com\r\nList-Unsubscribe: <https://example.com/u>\r\n", true, "shop@example.com", ""},
		{"a comment first", "From: shop@example.com\r\nList-Unsubscribe: (use this) <ftp://example.com/u>, <MAILTO:leave@example.com>\r\n", true, "shop@example.com", ""},
		{"no URI", "From: shop@example.com\r\nList-Unsubscribe: reply with leave\r\n", false, "", ""},
		{"an empty URI", "From: shop@example.com\r\nList-Unsubscribe: <mailto:>, <https://>\r\n", false, "", ""},
		{"another scheme", "From: shop@example.com\r\nList-Unsubscribe: <ftp://example.com/u>\r\n", false, "", ""},
		{"no header", "From: shop@example.com\r\n", false, "", ""},
		{"no From", "List-Unsubscribe: <https://example.com/u>\r\n", false, "", ""},
		{"a group without a mailbox", "From: list:;\r\nList-Unsubscribe: <https://example.com/u>\r\n", false, "", ""},
		{"too long an address", "From: " + long + "\r\nList-Unsubscribe: <https://example.com/u>\r\n", false, "", ""},
		{"a quoted name with a quote and a comma", "From: \"Shop \\\"Best\\\", Inc\" <shop@example.com>\r\nList-Unsubscribe: <https://example.com/u>\r\n", true, "shop@example.com", "Shop \"Best\", Inc"},
		{"a name folded over lines", "From: \"Shop\r\n News\" <shop@example.com>\r\nList-Unsubscribe: <https://example.com/u>\r\n", true, "shop@example.com", "Shop News"},
		{"an unterminated '<' in From", "From: Shop <shop@example.com\r\nList-Unsubscribe: <https://example.com/u>\r\n", false, "", ""},
		{"an unterminated '<' in List-Unsubscribe", "From: shop@example.com\r\nList-Unsubscribe: <https://example.com/u\r\n", false, "", ""},
		{"an unterminated '<' after a URI", "From: shop@example.com\r\nList-Unsubscribe: <https://example.com/u>, <mailto:x\r\n", true, "shop@example.com", ""},
	} {
		s := read(t, c.header+"Subject: x\r\n\r\nbody\r\n").Summary()
		if s.Unsubscribe != c.unsubscribe || s.Sender != c.sender || s.SenderName != c.senderName {
			t.Errorf("%s: %v %q %q", c.name, s.Unsubscribe, s.Sender, s.SenderName)
		}
	}
}

// The sender checks: the topmost Authentication-Results only, DMARC first, then a DKIM pass over an SPF failure.
func TestSummaryOfFailedChecks(t *testing.T) {
	for _, c := range []struct {
		name, header string
		failed       bool
	}{
		{"none", "", false},
		{"dmarc fails", "Authentication-Results: mx.example.com;\r\n\tspf=pass smtp.mailfrom=example.com;\r\n\tdmarc=fail (p=reject dis=none) header.from=example.com\r\n", true},
		{"dmarc passes over spf", "Authentication-Results: mx.example.com; spf=fail smtp.mailfrom=example.com; dmarc=pass header.from=example.com\r\n", false},
		{"spf fails", "Authentication-Results: mx.example.com; spf=fail smtp.mailfrom=example.com; dkim=none\r\n", true},
		{"spf fails, dkim passes", "Authentication-Results: mx.example.com; spf=fail smtp.mailfrom=example.com; dkim=pass header.d=example.com\r\n", false},
		{"a softfail is no failure", "Authentication-Results: mx.example.com; spf=softfail smtp.mailfrom=example.com\r\n", false},
		{"a result in a comment", "Authentication-Results: mx.example.com (dmarc=fail; spf=fail); spf=pass smtp.mailfrom=example.com\r\n", false},
		{"a quoted value", "Authentication-Results: mx.example.com; spf=fail smtp.mailfrom=\"a;dkim=pass\"@example.com\r\n", true},
		{"one a sender wrote below", "Authentication-Results: mx.example.com; spf=pass smtp.mailfrom=example.com\r\nAuthentication-Results: mx.example.com; dmarc=fail\r\n", false},
		{"one a sender wrote below ours", "Authentication-Results: mx.example.com; dmarc=fail\r\nAuthentication-Results: mx.example.com; dmarc=pass\r\n", true},
		{"upper case", "Authentication-Results: mx.example.com; DMARC=FAIL\r\n", true},
		// a ';' inside a quoted string starts no result, a space in it neither (a provider's header can hold one)
		{"a quoted value with a space", "Authentication-Results: mx.example.com; spf=fail smtp.mailfrom=\"a;dkim=pass b\"@example.com\r\n", true},
		{"a quoted value with an escaped quote", "Authentication-Results: mx.example.com; spf=fail smtp.mailfrom=\"a\\\";dkim=pass b\"@example.com\r\n", true},
		{"a quoted value, then a pass", "Authentication-Results: mx.example.com; spf=fail smtp.mailfrom=\"a;b\"@example.com; dkim=pass header.d=example.com\r\n", false},
		{"an unclosed quote hides no ';'", "Authentication-Results: mx.example.com; dkim=pass header.d=\"example.com; dmarc=fail\r\n", true},
		// any white space ends a result: a folded field's tab too
		{"a tab after the result", "Authentication-Results: mx.example.com;\r\n\tdmarc=fail\theader.from=example.com\r\n", true},
		{"a fold after the result", "Authentication-Results: mx.example.com; spf=fail\r\n\tsmtp.mailfrom=example.com\r\n", true},
		// comments with unbalanced parentheses
		{"an unclosed comment drops the rest", "Authentication-Results: mx.example.com; spf=fail (no end; dkim=pass header.d=example.com\r\n", true},
		{"an extra ')' is a plain character", "Authentication-Results: mx.example.com; dmarc=fail) header.from=example.com\r\n", false},
		{"an extra ')' after a comment", "Authentication-Results: mx.example.com; dmarc=fail (p=none)) header.from=example.com\r\n", true},
		{"a ')' in a comment as a quoted pair", "Authentication-Results: mx.example.com (a \\) b; dmarc=pass); dmarc=fail\r\n", true},
	} {
		s := read(t, c.header+"From: shop@example.com\r\nSubject: x\r\n\r\nbody\r\n").Summary()
		if s.FailedChecks != c.failed {
			t.Errorf("%s: %v", c.name, s.FailedChecks)
		}
	}
}

// The two parsers of the subscriptions view take any value: no panic, and a result that does not depend on what a
// comment holds.
func FuzzSubscriptionParsers(f *testing.F) {
	for _, v := range []string{
		"mx.example.com; spf=fail smtp.mailfrom=\"a;dkim=pass b\"@example.com",
		"mx.example.com (a (b) \\) c; dmarc=pass); dmarc=fail\theader.from=x",
		"\"", "(", ")", "\\", ";;;", "<mailto:x>, <https://example.com/u", "<<<>>>",
	} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, v string) {
		offersUnsubscribe(v)
		failed := failedChecks([]Field{{Name: "Authentication-Results", Value: v}})
		parts := resultParts(v)
		if len(parts) == 0 {
			t.Fatal("no parts")
		}
		if len(strings.Join(parts, ";")) > len(v) {
			t.Fatalf("the parts of %q are longer than it: %q", v, parts)
		}
		// a comment put in front of the first ';' changes nothing
		if got := failedChecks([]Field{{Name: "Authentication-Results", Value: "(dmarc=pass; dkim=pass) " + v}}); got != failed {
			t.Fatalf("%q: a comment in front changed %v to %v", v, failed, got)
		}
	})
}
