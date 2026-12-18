package bayes

import (
	"bytes"
	"slices"
	"testing"
)

// FuzzDecode: no file panics the reader, and a file it takes is written back byte for byte.
func FuzzDecode(f *testing.F) {
	d := NewDB()
	d.Learn([]Token{1, 2, 3}, true)
	d.Learn([]Token{2, 4}, false)
	good, _ := d.MarshalBinary()
	empty, _ := NewDB().MarshalBinary()
	f.Add(good)
	f.Add(empty)
	d.Teach(8, []Token{1, 5}, true)
	d.Teach(9, []Token{6}, false)
	taught, _ := d.MarshalBinary()
	f.Add(taught)
	f.Add([]byte("MKBAYES1"))
	f.Add([]byte("MKBAYES2"))
	f.Fuzz(func(t *testing.T, b []byte) {
		d, err := Decode(b)
		if err != nil {
			return
		}
		again, err := d.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		if string(b[:8]) == magic && !bytes.Equal(again, b) {
			t.Fatal("a file read does not write back the same")
		}
		if d2, err := Decode(again); err != nil || !bytes.Equal(must(d2.MarshalBinary()), again) {
			t.Fatal("a file written back does not read back the same")
		}
		d.Classify([]Token{1, 2, 3, 4}, Floor{Spam: 1, Ham: 1})
		d.Unlearn([]Token{1, 2}, true)
		d.Learn([]Token{5}, false)
		d.Teach(8, []Token{1, 5}, false)
		d.Teach(12, []Token{7}, true)
		if _, err := Decode(must(d.MarshalBinary())); err != nil {
			t.Fatalf("a trained database is not in its form: %v", err)
		}
	})
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// FuzzTokenize: any text gives distinct tokens within the limit, and the same tokens every time.
func FuzzTokenize(f *testing.F) {
	f.Add("Win a prize", "a@example.com", "Claim at https://www.example.net/x now $100", "x.exe")
	f.Add("", "", "\xff\xfe http:// www. @ @@ a@ @b", "")
	f.Add("ø", "@", "https://[::1]:80/ user@host:1 "+string(make([]byte, 30)), ".")
	f.Fuzz(func(t *testing.T, subject, from, body, name string) {
		in := Text{Subject: subject, From: []string{from}, Bodies: []string{body, body}, Attachments: []Attachment{{Name: name, Type: name}}}
		got := Tokenize(in)
		if len(got) > MaxMessageTokens {
			t.Fatalf("%d tokens", len(got))
		}
		sorted := slices.Clone(got)
		slices.Sort(sorted)
		if len(slices.Compact(sorted)) != len(got) {
			t.Fatal("a token given twice")
		}
		if !slices.Equal(Tokenize(in), got) {
			t.Fatal("the tokens differ between two runs")
		}
	})
}
