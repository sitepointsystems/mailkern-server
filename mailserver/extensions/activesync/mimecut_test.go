// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// A MIME message that is cut (#2625).

func mimePart(t *testing.T, c *mailClient, key string, cut int) *Node {
	t.Helper()
	pref := []*Node{T("AirSyncBase:Type", "4")}
	if cut > 0 {
		pref = append(pref, T("AirSyncBase:TruncationSize", strconv.Itoa(cut)))
	}
	got := c.syncOne(collection(c.ids["INBOX"], key, E("AirSync:Options", T("AirSync:MIMESupport", "2"), E("AirSyncBase:BodyPreference", pref...))))
	return got.Child("AirSync:Commands").Child("AirSync:Add").Child("AirSync:ApplicationData").Child("AirSyncBase:Body")
}

// Wherever the cut falls in a UTF-8 message, it is on a character's boundary: the form does not change from one
// size to the next, nothing but the cut character is missing, and the body says it was cut.
func TestMIMEIsCutBetweenCharacters(t *testing.T) {
	c := newMailClient(t)
	head := "Subject: One\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n"
	text := "aé€😀b"
	msg := head + text + strings.Repeat(" more", 10) + "\r\n"
	c.add("INBOX", msg, time.Now(), 0)
	for cut := len(head); cut <= len(head)+len(text); cut++ {
		b := mimePart(t, c, c.prime("INBOX", nil), cut)
		d := b.Child("AirSyncBase:Data")
		if len(d.Opaque) != 0 || !strings.HasPrefix(msg, d.Text) || len(d.Text) > cut || len(d.Text) <= cut-utf8.UTFMax {
			t.Errorf("cut at %d: text %d, opaque %d", cut, len(d.Text), len(d.Opaque))
		}
		if next, _ := utf8.DecodeRuneInString(msg[len(d.Text):]); len(d.Text)+utf8.RuneLen(next) <= cut {
			t.Errorf("cut at %d: %q would have fitted", cut, next)
		}
		if b.ChildText("AirSyncBase:Truncated") != "1" || b.ChildText("AirSyncBase:EstimatedDataSize") != strconv.Itoa(len(msg)) {
			t.Errorf("cut at %d: %+v", cut, b)
		}
	}
	if b := mimePart(t, c, c.prime("INBOX", nil), 0); b.Child("AirSyncBase:Truncated") != nil || b.ChildText("AirSyncBase:Data") != msg {
		t.Errorf("a whole message: %+v", b)
	}
}

// A message in another charset stays opaque and keeps everything but, at most, what looks like a character's start.
func TestMIMEInAnotherCharsetIsCut(t *testing.T) {
	c := newMailClient(t)
	head := "Subject: One\r\nContent-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: 8bit\r\n\r\n"
	msg := head + "caf\xe9 caf\xe9 end of it\r\n"
	c.add("INBOX", msg, time.Now(), 0)
	for cut := len(head) + 5; cut < len(msg); cut++ {
		d := mimePart(t, c, c.prime("INBOX", nil), cut).Child("AirSyncBase:Data")
		if !strings.HasPrefix(msg, string(d.Opaque)) || len(d.Opaque) < cut-1 || len(d.Opaque) > cut {
			t.Errorf("cut at %d: opaque %d, text %d", cut, len(d.Opaque), len(d.Text))
		}
	}
}

func TestCutRune(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "a": "a", "aé": "aé", "a\xc3": "a", "a\xe2\x82": "a", "a€": "a€", "a\xf0\x9f\x98": "a", "a😀": "a😀",
		"\xf0": "", "a\x80\x80\x80\x80": "a\x80\x80\x80\x80", "a\xff": "a\xff",
	} {
		if got := cutRune([]byte(in)); string(got) != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A message above what is read as MIME is cut there whatever the phone asked, and the body says so.
func TestMIMEAboveTheReadLimitSaysItIsCut(t *testing.T) {
	raw := append([]byte("Subject: Big\r\n\r\n"), bytes.Repeat([]byte("x"), maxMIMERead)...)
	mm := &mailMsg{m: ext.Message{Size: int64(len(raw))}, ra: bytes.NewReader(raw), textIdx: -1, htmlIdx: -1}
	for _, p := range []bodyPref{{Type: bodyMIME}, {Type: bodyMIME, Truncation: maxMIMERead + 5}} {
		if b := mm.bodyNode(p, "16.1"); b.ChildText("AirSyncBase:Truncated") != "1" || len(b.ChildText("AirSyncBase:Data")) != maxMIMERead {
			t.Errorf("%+v: truncated %q, %d bytes", p, b.ChildText("AirSyncBase:Truncated"), len(b.ChildText("AirSyncBase:Data")))
		}
	}
}
