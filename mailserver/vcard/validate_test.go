package vcard

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateAccepts(t *testing.T) {
	for name, in := range map[string]string{
		"minimal 4.0":        minimal(""),
		"minimal 3.0":        wrap("FN:x\r\nN:x\r\nVERSION:3.0\r\n"),
		"3.0 short N":        wrap("VERSION:3.0\r\nFN:x\r\nN:Person;Other\r\nADR:;;Street\r\n"),
		"group with members": minimal("KIND:group\r\nMEMBER:urn:uuid:03a0e51f-d1aa-4385-8a53-e29025acd8af\r\nMEMBER:mailto:a@example.com\r\n"),
		"other kinds":        minimal("KIND:x-team\r\n"),
		"gender only sex":    minimal("GENDER:M\r\n"),
		"gender only text":   minimal("GENDER:;it's complicated\r\n"),
		"birthday as text":   minimal("BDAY;VALUE=text:circa 1800\r\n"),
		"birthday time":      minimal("BDAY:T1022\r\n"),
		"unpadded base64":    minimal("PHOTO;ENCODING=B:R0lGODlhAQABAIAAAP\r\n"),
		"long base64":        minimal("KEY;ENCODING=b:" + strings.Repeat("QUJD", 5000) + "\r\n"),
		"pid list":           minimal("EMAIL;PID=1.1,2:a@example.com\r\n"),
		"preference edges":   minimal("TEL;PREF=1:1\r\nEMAIL;PREF=100:a@example.com\r\n"),
		"unknown properties": minimal("X-ANYTHING;X-P=1:whatever\r\nIMPP:xmpp:a@example.com\r\n"),
	} {
		if err := Validate(mustParse(t, in)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestValidateRefuses(t *testing.T) {
	for _, c := range []struct{ name, in, path, reason string }{
		{"no version", wrap("FN:x\r\n"), "VCARD/VERSION", "0 VERSION"},
		{"two versions", minimal("VERSION:4.0\r\n"), "VCARD/VERSION", "2 VERSION"},
		{"version 2.1", wrap("VERSION:2.1\r\nFN:x\r\n"), "VCARD/VERSION", "other than 4.0 or 3.0"},
		{"version not first in 4.0", wrap("FN:x\r\nVERSION:4.0\r\n"), "VCARD/VERSION", "not the first"},
		{"no FN", wrap("VERSION:4.0\r\n"), "VCARD/FN", "no FN"},
		{"no N in 3.0", wrap("VERSION:3.0\r\nFN:x\r\n"), "VCARD/N", "no N"},
		{"two N", minimal("N:;;;;\r\nN:;;;;\r\n"), "VCARD/N", "2 N"},
		{"two UID", minimal("UID:a\r\nUID:b\r\n"), "VCARD/UID", "2 UID"},
		{"two BDAY", minimal("BDAY:1985\r\nBDAY:1986\r\n"), "VCARD/BDAY", "2 BDAY"},
		{"short N in 4.0", minimal("N:Person;Example\r\n"), "VCARD/N", "2 components, not 5"},
		{"long N", minimal("N:;;;;;\r\n"), "VCARD/N", "6 components"},
		{"long N in 3.0", wrap("VERSION:3.0\r\nFN:x\r\nN:;;;;;\r\n"), "VCARD/N", "6 components, not 1 to 5"},
		{"short ADR in 4.0", minimal("ADR:;;Street\r\n"), "VCARD/ADR", "3 components, not 7"},
		{"long ADR", minimal("ADR:;;;;;;;\r\n"), "VCARD/ADR", "8 components"},
		{"a huge structure", minimal("ADR:" + strings.Repeat(";", MaxListValues) + "\r\n"), "VCARD/ADR", "too many values"},
		{"bad sex", minimal("GENDER:X\r\n"), "VCARD/GENDER", "a sex other than"},
		{"sex as a list", minimal("GENDER:M,F\r\n"), "VCARD/GENDER", "a list"},
		{"long gender", minimal("GENDER:M;a;b\r\n"), "VCARD/GENDER", "3 components"},
		{"bad kind", minimal("KIND:a b\r\n"), "VCARD/KIND", "not a kind"},
		{"member without group", minimal("MEMBER:mailto:a@example.com\r\n"), "VCARD/MEMBER", "not of KIND group"},
		{"member in an individual", minimal("KIND:individual\r\nMEMBER:mailto:a@example.com\r\n"), "VCARD/MEMBER", "not of KIND group"},
		{"bad birthday", minimal("BDAY:19850231\r\n"), "VCARD/BDAY", "not a date"},
		{"bad anniversary", minimal("ANNIVERSARY:yesterday\r\n"), "VCARD/ANNIVERSARY", "not a date"},
		{"bad REV", minimal("REV:20261208\r\n"), "VCARD/REV", "not a timestamp"},
		{"empty UID", minimal("UID:\r\n"), "VCARD/UID", "empty or longer"},
		{"long UID", minimal("UID:" + strings.Repeat("u", MaxUIDBytes+1) + "\r\n"), "VCARD/UID", "empty or longer"},
		{"two VALUE", minimal("BDAY;VALUE=text,date:x\r\n"), "VCARD/BDAY", "VALUE is not one"},
		{"bad VALUE", minimal("NOTE;VALUE=a b:x\r\n"), "VCARD/NOTE", "VALUE is not one"},
		{"PREF 0", minimal("TEL;PREF=0:1\r\n"), "VCARD/TEL", "PREF"},
		{"PREF 101", minimal("TEL;PREF=101:1\r\n"), "VCARD/TEL", "PREF"},
		{"PREF a list", minimal("TEL;PREF=1,2:1\r\n"), "VCARD/TEL", "PREF"},
		{"PREF a word", minimal("TEL;PREF=pref:1\r\n"), "VCARD/TEL", "PREF"},
		{"bad PID", minimal("EMAIL;PID=a:x\r\n"), "VCARD/EMAIL", "PID"},
		{"bad PID part", minimal("EMAIL;PID=1.:x\r\n"), "VCARD/EMAIL", "PID"},
		{"quoted-printable", minimal("NOTE;ENCODING=QUOTED-PRINTABLE:a=3Db\r\n"), "VCARD/NOTE", "ENCODING other than b"},
		{"bad base64", minimal("PHOTO;ENCODING=b:not base64!\r\n"), "VCARD/PHOTO", "not base64"},
		{"bad base64 late", minimal("PHOTO;ENCODING=b:" + strings.Repeat("QUJD", 2000) + "=QUJD\r\n"), "VCARD/PHOTO", "not base64"},
		{"bad CLIENTPIDMAP", minimal("CLIENTPIDMAP:x;urn:a\r\n"), "VCARD/CLIENTPIDMAP", "source identifier"},
		{"CLIENTPIDMAP without a URI", minimal("CLIENTPIDMAP:1;\r\n"), "VCARD/CLIENTPIDMAP", "source identifier"},
		{"CLIENTPIDMAP zero", minimal("CLIENTPIDMAP:0;urn:a\r\n"), "VCARD/CLIENTPIDMAP", "source identifier"},
	} {
		err := Validate(mustParse(t, c.in))
		var p *Problem
		if !errors.As(err, &p) {
			t.Errorf("%s: got %v", c.name, err)
			continue
		}
		if p.Path != c.path || !strings.Contains(p.Reason, c.reason) {
			t.Errorf("%s: %s: %s", c.name, p.Path, p.Reason)
		}
	}
}

func TestValidateHandBuilt(t *testing.T) {
	// A card built by hand, not parsed, never makes Validate panic.
	for _, c := range []*Card{
		nil,
		{},
		{Props: []Property{{Name: "VERSION", Value: "4.0"}, {Name: "FN"}, {Name: "TEL", Params: []Param{{Name: "PREF"}, {Name: "VALUE"}, {Name: "ENCODING"}, {Name: "PID"}}}}},
	} {
		if err := Validate(c); err == nil {
			t.Errorf("%+v: valid", c)
		}
	}
}
