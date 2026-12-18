package jscontact

import (
	"encoding/json"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// FuzzFromVCard: any card the parser and the rules accept converts, writes back in its own version as a card
// they accept, and after one round converts the same each time (nothing is lost twice).
func FuzzFromVCard(f *testing.F) {
	for _, s := range []string{card4, card3} {
		f.Add([]byte(crlf(s)))
	}
	f.Add([]byte("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:x\r\nUID:u\r\nJSPROP;JSPTR=a:[1]\r\nEND:VCARD\r\n"))
	f.Add([]byte("BEGIN:VCARD\r\nVERSION:3.0\r\nN:a;b\r\nFN:x\r\nitem1.TEL:1\r\nitem1.X-ABLabel:a\r\nitem1.EMAIL:b\r\nEND:VCARD\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := vcard.Parse(data)
		if err != nil || vcard.Validate(c) != nil || c.Prop("UID") == nil {
			return
		}
		version := c.Version()
		round := func(js map[string]any) map[string]any {
			// through JSON, as JMAP sends it
			b, err := json.Marshal(js)
			if err != nil {
				t.Fatalf("not JSON: %v", err)
			}
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			vc, err := ToVCard(m, version)
			if err != nil {
				t.Fatalf("ToVCard of what FromVCard gave: %v\n%s", err, b)
			}
			out, err := vc.Encode()
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			back, err := vcard.Parse(out)
			if err == nil {
				err = vcard.Validate(back)
			}
			if err != nil {
				t.Fatalf("the card written is not valid: %v\n%s", err, out)
			}
			return FromVCard(back)
		}
		second := round(FromVCard(c))
		third := round(second)
		a, _ := json.Marshal(second)
		b, _ := json.Marshal(third)
		if string(a) != string(b) {
			t.Fatalf("not stable after a round:\n%s\n%s", a, b)
		}
	})
}

// FuzzToVCard: any JSON object is written or refused with an *Invalid, never a panic, and a card written is one
// the parser reads.
func FuzzToVCard(f *testing.F) {
	f.Add(`{"uid":"u","emails":{"e":{"address":"a@example.com","label":"x"}}}`, true)
	f.Add(`{"uid":"u","name":{"components":[{"kind":"given","value":"a"}]},"anniversaries":{"a":{"kind":"birth","date":{"month":2,"day":29}}}}`, false)
	f.Add(`{"uid":"u","vCardProps":[["x-a",{"group":"g"},"text","a,b"]],"other":{"x":[1,2]}}`, true)
	f.Add(`{"uid":"u","media":{"m":{"kind":"photo","uri":"data:image/png;base64,aGk="}},"kind":"group","members":{"x:y":true}}`, false)
	f.Fuzz(func(t *testing.T, s string, v4 bool) {
		var m map[string]any
		if json.Unmarshal([]byte(s), &m) != nil || m == nil {
			return
		}
		version := "3.0"
		if v4 {
			version = "4.0"
		}
		c, err := ToVCard(m, version)
		if err != nil {
			if _, ok := err.(*Invalid); !ok {
				t.Fatalf("refused without an *Invalid: %v", err)
			}
			return
		}
		out, err := c.Encode()
		if err != nil {
			return // a vCardProps name or group Encode refuses; the store refuses the card then
		}
		back, err := vcard.Parse(out)
		if err != nil {
			t.Fatalf("the card written does not parse: %v\n%s", err, out)
		}
		if vcard.Validate(back) == nil {
			_ = FromVCard(back)
		}
	})
}
