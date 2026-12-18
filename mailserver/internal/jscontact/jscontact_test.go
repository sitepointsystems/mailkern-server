package jscontact

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

func crlf(s string) string { return strings.ReplaceAll(strings.TrimLeft(s, "\n"), "\n", "\r\n") }

func parse(t testing.TB, s string) *vcard.Card {
	t.Helper()
	c, err := vcard.Parse([]byte(s))
	if err == nil {
		err = vcard.Validate(c)
	}
	if err != nil {
		t.Fatalf("the vCard is not valid: %v", err)
	}
	return c
}

func canon(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var x any
	if err := json.Unmarshal(b, &x); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(x)
	return string(b)
}

// decode makes a JSContact object as a JMAP request gives it: numbers as json.Number.
func decode(t testing.TB, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

// roundTrip writes js as a vCard of version, checks it reads back valid, and gives what it reads back as.
func roundTrip(t testing.TB, js map[string]any, version string) (map[string]any, string) {
	t.Helper()
	c, err := ToVCard(js, version)
	if err != nil {
		t.Fatalf("ToVCard: %v", err)
	}
	data, err := c.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return FromVCard(parse(t, string(data))), string(data)
}

func get(m map[string]any, path string) any {
	var v any = m
	for _, k := range strings.Split(path, "/") {
		mm, ok := v.(map[string]any)
		if !ok {
			if l, ok := v.([]any); ok {
				i := 0
				for _, c := range k {
					i = i*10 + int(c-'0')
				}
				if i < len(l) {
					v = l[i]
					continue
				}
			}
			return nil
		}
		v = mm[k]
	}
	return v
}

const card4 = `
BEGIN:VCARD
VERSION:4.0
UID:urn:uuid:4fbe8971-0bc3-424c-9c26-36c3e1eff6b1
KIND:individual
PRODID:-//Example//Contacts 1.0//EN
REV:20240102T030405Z
FN;PROP-ID=x:Jane Q. Doe
N;SORT-AS="Doe,Jane":Doe;Jane;Quinn;Dr.;PhD,MD
NICKNAME:JQ,Janie
ORG;SORT-AS="Example":Example Corp;Research;Lab
TITLE:Director
ROLE:Lead
EMAIL;TYPE=work;PREF=1;PROP-ID=work:jane@example.com
EMAIL;TYPE=home:jane.doe@example.net
item1.EMAIL;X-FOO=bar:jq@example.org
item1.X-ABLabel:Old
TEL;VALUE=uri;TYPE=cell,voice;PREF=2:tel:+1-555-0100
TEL;TYPE=fax,work:+1 555 0101
ADR;TYPE=work;LABEL="1 Main St\nSpringfield";CC=US:;Suite 2;1 Main St;Springfield;IL;62701;USA
IMPP;PREF=1:xmpp:jane@example.com
SOCIALPROFILE;SERVICE-TYPE=Mastodon:https://social.example/@jane
URL:https://example.com/jane
PHOTO;MEDIATYPE=image/png:https://example.com/jane.png
BDAY:19850412
ANNIVERSARY:--0601
CATEGORIES:friends,work
NOTE:Met at a conference\, 2023.\nLikes tea.
LANG;PREF=1:en
RELATED;TYPE=spouse:urn:uuid:7f1a2b6c-1c3e-4d41-9a3c-2b1f5d1e0a01
CALURI:https://cal.example.com/jane
FBURL:https://cal.example.com/jane/fb
CALADRURI:mailto:jane@example.com
KEY:https://example.com/jane.asc
SOURCE:https://example.com/jane.vcf
EXPERTISE;LEVEL=expert:chemistry
HOBBY;LEVEL=high:sailing
GENDER:F
X-CUSTOM;X-P=1:something\, else
END:VCARD
`

func TestFromVCard4(t *testing.T) {
	js := FromVCard(parse(t, crlf(card4)))
	want := map[string]any{
		"@type":                          "Card",
		"uid":                            "urn:uuid:4fbe8971-0bc3-424c-9c26-36c3e1eff6b1",
		"kind":                           "individual",
		"prodId":                         "-//Example//Contacts 1.0//EN",
		"updated":                        "2024-01-02T03:04:05Z",
		"name/full":                      "Jane Q. Doe",
		"name/components/0/kind":         "title",
		"name/components/0/value":        "Dr.",
		"name/components/1/kind":         "given",
		"name/components/3/value":        "Doe",
		"name/components/5/value":        "MD",
		"name/sortAs/surname":            "Doe",
		"name/sortAs/given":              "Jane",
		"nicknames/k2/name":              "Janie",
		"organizations/o1/name":          "Example Corp",
		"organizations/o1/units/1/name":  "Lab",
		"organizations/o1/sortAs":        "Example",
		"titles/t2/kind":                 "role",
		"emails/work/address":            "jane@example.com",
		"emails/work/pref":               1,
		"emails/work/contexts/work":      true,
		"emails/e1/contexts/private":     true,
		"emails/e2/label":                "Old",
		"emails/e2/vCardParams/group":    "item1",
		"emails/e2/vCardParams/x-foo":    "bar",
		"phones/p1/number":               "tel:+1-555-0100",
		"phones/p1/features/mobile":      true,
		"phones/p1/features/voice":       true,
		"phones/p2/features/fax":         true,
		"phones/p2/contexts/work":        true,
		"addresses/a1/full":              "1 Main St\nSpringfield",
		"addresses/a1/countryCode":       "US",
		"addresses/a1/components/0/kind": "apartment",
		"addresses/a1/components/1/kind": "name",
		"addresses/a1/components/4/kind": "postcode",
		"onlineServices/s1/vCardName":    "impp",
		"onlineServices/s2/service":      "Mastodon",
		"links/l1/uri":                   "https://example.com/jane",
		"media/m1/kind":                  "photo",
		"media/m1/mediaType":             "image/png",
		"anniversaries/d1/date/year":     1985,
		"anniversaries/d2/kind":          "wedding",
		"anniversaries/d2/date/month":    6,
		"keywords/friends":               true,
		"notes/n1/note":                  "Met at a conference, 2023.\nLikes tea.",
		"preferredLanguages/g1/language": "en",
		"relatedTo/urn:uuid:7f1a2b6c-1c3e-4d41-9a3c-2b1f5d1e0a01/relation/spouse": true,
		"calendars/c2/kind":          "freeBusy",
		"schedulingAddresses/h1/uri": "mailto:jane@example.com",
		"cryptoKeys/y1/uri":          "https://example.com/jane.asc",
		"directories/r1/kind":        "entry",
		"personalInfo/i1/level":      "high",
		"personalInfo/i2/kind":       "hobby",
	}
	for path, v := range want {
		if got := get(js, path); canon(t, got) != canon(t, v) {
			t.Errorf("%s = %v, want %v", path, got, v)
		}
	}
	props, _ := js["vCardProps"].([]any)
	if len(props) != 2 || canon(t, props[1]) != `["x-custom",{"x-p":"1"},"unknown","something\\, else"]` {
		t.Errorf("vCardProps = %s", canon(t, props))
	}
	back, data := roundTrip(t, js, "4.0")
	if canon(t, back) != canon(t, js) {
		t.Errorf("read back differently:\n%s\n%s\nfrom\n%s", canon(t, back), canon(t, js), data)
	}
}

const card3 = `
BEGIN:VCARD
VERSION:3.0
PRODID:-//Example Inc.//Contacts 1.0//EN
N:Smith;John;;;
FN:John Smith
item1.EMAIL;type=INTERNET;type=HOME;type=pref:john@example.com
item1.X-ABLabel:_$!<Other>!$_
TEL;type=CELL;type=VOICE:(555) 555-0102
item2.URL;type=pref:http\://example.com
item2.X-ABLabel:_$!<HomePage>!$_
BDAY;X-APPLE-OMIT-YEAR=1604:1604-03-15
PHOTO;ENCODING=b;TYPE=JPEG:aGVsbG8=
X-SOCIALPROFILE;type=twitter;x-user=jsmith:http://twitter.com/jsmith
UID:3B1F1A0E-9C1D-4D2B-8A5A-1F0E2D3C4B5A
REV:2024-05-06T07:08:09Z
END:VCARD
`

func TestFromVCard3(t *testing.T) {
	js := FromVCard(parse(t, crlf(card3)))
	want := map[string]any{
		"emails/e1/address":          "john@example.com",
		"emails/e1/pref":             1,
		"emails/e1/contexts/private": true,
		"emails/e1/label":            "_$!<Other>!$_",
		"emails/e1/vCardParams/type": "INTERNET",
		"phones/p1/features/mobile":  true,
		"links/l1/uri":               "http://example.com",
		"links/l1/label":             "_$!<HomePage>!$_",
		"anniversaries/d1/date":      map[string]any{"@type": "PartialDate", "month": 3, "day": 15},
		"media/m1/uri":               "data:image/jpeg;base64,aGVsbG8=",
		"onlineServices/s1/service":  "twitter",
		"onlineServices/s1/user":     "jsmith",
		"updated":                    "2024-05-06T07:08:09Z",
		"name/components/1/value":    "Smith",
	}
	for path, v := range want {
		if got := get(js, path); canon(t, got) != canon(t, v) {
			t.Errorf("%s = %v, want %v", path, got, v)
		}
	}
	if js["vCardProps"] != nil {
		t.Errorf("vCardProps = %s, want none (the labels are taken)", canon(t, js["vCardProps"]))
	}
	back, data := roundTrip(t, js, "3.0")
	if canon(t, back) != canon(t, js) {
		t.Errorf("read back differently:\n%s\n%s\nfrom\n%s", canon(t, back), canon(t, js), data)
	}
	for _, line := range []string{"BDAY;X-APPLE-OMIT-YEAR=1604;PROP-ID=d1:1604-03-15", "PHOTO;ENCODING=b;TYPE=JPEG;PROP-ID=m1:aGVsbG8=", "N:Smith;John;;;", "VERSION:3.0"} {
		if !strings.Contains(data, line+"\r\n") {
			t.Errorf("the 3.0 card has no line %q:\n%s", line, data)
		}
	}
}

func TestToVCardFromClient(t *testing.T) {
	js := decode(t, `{
		"@type": "Card", "version": "1.0", "uid": "urn:uuid:0d6e5b0a-6c43-4a5c-8b0a-3f1d2a6b7c8d",
		"kind": "group", "members": {"urn:uuid:a": true, "urn:uuid:b": true},
		"name": {"components": [{"kind": "given", "value": "Book"}, {"kind": "surname", "value": "Club"}]},
		"emails": {"x1": {"address": "club@example.com", "label": "Club"}},
		"anniversaries": {"b": {"kind": "birth", "date": {"@type": "Timestamp", "utc": "2001-02-03T04:05:06Z"}}},
		"speakToAs": {"grammaticalGender": "neuter", "pronouns": {"p": {"pronouns": "they/them"}}},
		"localizations": {"de": {"name/full": "Buchklub"}}
	}`)
	back, data := roundTrip(t, js, "4.0")
	for _, line := range []string{
		"VERSION:4.0", "KIND:group", "FN;DERIVED=TRUE:Book Club", "N:Club;Book;;;", "MEMBER:urn:uuid:a",
		"item1.EMAIL;PROP-ID=x1:club@example.com", "item1.X-ABLabel:Club", "BDAY;PROP-ID=b:20010203T040506Z",
	} {
		if !strings.Contains(data, line+"\r\n") {
			t.Errorf("no line %q in\n%s", line, data)
		}
	}
	if !strings.Contains(data, "JSPROP;JSPTR=speakToAs:") {
		t.Errorf("speakToAs is not kept as JSPROP:\n%s", data)
	}
	for _, key := range []string{"speakToAs", "localizations", "members", "kind", "uid"} {
		if canon(t, back[key]) != canon(t, js[key]) {
			t.Errorf("%s read back as %s, want %s", key, canon(t, back[key]), canon(t, js[key]))
		}
	}
	if get(back, "name/full") != nil {
		t.Errorf("a derived FN came back as the full name")
	}
	if get(back, "emails/x1/label") != "Club" || get(back, "anniversaries/b/date/utc") != "2001-02-03T04:05:06Z" {
		t.Errorf("read back: %s", canon(t, back))
	}
}

func TestToVCardRefuses(t *testing.T) {
	base := `"uid": "u1"`
	cases := []struct{ body, path string }{
		{`{"@type": "Contact", ` + base + `}`, "@type"},
		{`{}`, "uid"},
		{`{"uid": 5}`, "uid"},
		{`{"uid": "a\u000db"}`, "uid"},
		{`{` + base + `, "kind": "a b"}`, "kind"},
		{`{` + base + `, "emails": []}`, "emails"},
		{`{` + base + `, "emails": {"bad id": {"address": "a@example.com"}}}`, "emails/bad id"},
		{`{` + base + `, "emails": {"e": {}}}`, "emails/e/address"},
		{`{` + base + `, "emails": {"e": {"address": "a@example.com", "pref": 0}}}`, "emails/e/pref"},
		{`{` + base + `, "emails": {"e": {"address": "a@example.com", "pref": 1.5}}}`, "emails/e/pref"},
		{`{` + base + `, "emails": {"e": {"address": "a@example.com", "contexts": {"work": false}}}}`, "emails/e/contexts/work"},
		{`{` + base + `, "emails": {"e": {"address": "a@example.com", "vCardParams": {"x y": "1"}}}}`, "emails/e/vCardParams/x y"},
		{`{` + base + `, "members": {"urn:uuid:a": true}}`, "members"},
		{`{` + base + `, "media": {"m": {"kind": "photo", "blobId": "B1"}}}`, "media/m/blobId"},
		{`{` + base + `, "media": {"m": {"kind": "video", "uri": "https://example.com"}}}`, "media/m/kind"},
		{`{` + base + `, "anniversaries": {"a": {"kind": "birth", "date": {"month": 2, "day": 30}}}}`, "anniversaries/a/date/day"},
		{`{` + base + `, "anniversaries": {"a": {"kind": "birth", "date": {"year": 2000, "day": 3}}}}`, "anniversaries/a/date"},
		{`{` + base + `, "anniversaries": {"a": {"kind": "birth", "date": {"month": 1}}, "b": {"kind": "birth", "date": {"month": 2}}}}`, "anniversaries/b/kind"},
		{`{` + base + `, "name": {"components": [{"kind": "nickname", "value": "x"}]}}`, "name/components/0/kind"},
		{`{` + base + `, "vCardProps": [["version", {}, "text", "4.0"]]}`, "vCardProps/0"},
		{`{` + base + `, "updated": "yesterday"}`, "updated"},
		{`{` + base + `, "deep": ` + strings.Repeat("[", 20) + strings.Repeat("]", 20) + `}`, "deep"},
	}
	for _, c := range cases {
		_, err := ToVCard(decode(t, c.body), "4.0")
		var inv *Invalid
		if !errors.As(err, &inv) || inv.Path != c.path {
			t.Errorf("%s: %v, want a refusal of %s", c.body, err, c.path)
		}
	}
}

// Lossy writes keep the value somewhere a reader finds it, and come back as JSContact says it.
func TestToVCardLossy(t *testing.T) {
	js := decode(t, `{"uid": "u1", "name": {"full": "A B", "components": [{"kind": "surname", "value": "B"}, {"kind": "surname2", "value": "C"}, {"kind": "separator", "value": " "}]},
		"addresses": {"a": {"components": [{"kind": "number", "value": "12"}, {"kind": "name", "value": "Main St"}, {"kind": "locality", "value": "Town"}]}},
		"emails": {"e": {"address": "a@example.com", "unknownMember": 1}}}`)
	back, data := roundTrip(t, js, "4.0")
	if !strings.Contains(data, "N:B,C;;;;\r\n") || !strings.Contains(data, "ADR;PROP-ID=a:;;12,Main St;Town;;;\r\n") {
		t.Errorf("written:\n%s", data)
	}
	if get(back, "emails/e/unknownMember") != nil || get(back, "emails/e/address") != "a@example.com" {
		t.Errorf("read back: %s", canon(t, back))
	}
}

func TestToVCardVersions(t *testing.T) {
	if _, err := ToVCard(map[string]any{"uid": "u"}, "2.1"); err == nil {
		t.Error("version 2.1 was written")
	}
	_, data := roundTrip(t, decode(t, `{"uid": "u", "phones": {"p": {"number": "tel:+1-555-0100", "pref": 1}}, "kind": "org"}`), "3.0")
	for _, line := range []string{"TEL;TYPE=pref;PROP-ID=p:+1-555-0100", "X-ADDRESSBOOKSERVER-KIND:org", "N:;;;;", "FN;DERIVED=TRUE:+1-555-0100"} {
		if !strings.Contains(data, line+"\r\n") {
			t.Errorf("no line %q in\n%s", line, data)
		}
	}
}

// The ids are the same each time a card is read, and a PROP-ID given twice is taken once.
func TestIDsStable(t *testing.T) {
	src := crlf(`
BEGIN:VCARD
VERSION:4.0
FN:x
UID:u
EMAIL;PROP-ID=e1:a@example.com
EMAIL:b@example.com
EMAIL;PROP-ID=e1:c@example.com
END:VCARD
`)
	first := canon(t, FromVCard(parse(t, src)))
	for range 5 {
		if got := canon(t, FromVCard(parse(t, src))); got != first {
			t.Fatalf("ids changed: %s, then %s", first, got)
		}
	}
	js := FromVCard(parse(t, src))
	emails := js["emails"].(map[string]any)
	if len(emails) != 3 || get(js, "emails/e1/address") != "a@example.com" {
		t.Errorf("emails = %s", canon(t, emails))
	}
}

func TestJSPropNotTrusted(t *testing.T) {
	js := FromVCard(parse(t, crlf(`
BEGIN:VCARD
VERSION:4.0
FN:x
UID:u
EMAIL:a@example.com
JSPROP;JSPTR=emails:{"e9":{"address":"forged@example.com"}}
JSPROP;JSPTR=deep:`+strings.Repeat("[", 30)+strings.Repeat("]", 30)+`
JSPROP;JSPTR=ok:{"a":1}
END:VCARD
`)))
	if get(js, "emails/e9") != nil || get(js, "deep") != nil || canon(t, js["ok"]) != `{"a":1}` {
		t.Errorf("JSPROP: %s", canon(t, js))
	}
	if props, _ := js["vCardProps"].([]any); len(props) != 2 {
		t.Errorf("the JSPROP properties not taken are not kept: %s", canon(t, js["vCardProps"]))
	}
}
