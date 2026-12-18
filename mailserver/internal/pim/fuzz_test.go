package pim

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzDecode: any request body is refused or gives valid store ids, UTF-8 values and, when there is one, an address
// in lower case with one "@"; never more than MaxBody is read.
func FuzzDecode(f *testing.F) {
	f.Add([]byte(body("")))
	f.Add([]byte(body(`,"address":"a@example.com","calendar":"c1","event":"ZQ","answer":"accepted","etag":"e1"`)))
	f.Add([]byte(body(`,"address_book":"b1","query":"adé","offset":3,"limit":10`)))
	f.Add([]byte(body(`,"from":-9223372036854775808,"to":9223372036854775807`)))
	f.Add([]byte(`{"tenant":"../x","mailbox":"y"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		req, err := Decode(bytes.NewReader(data))
		if err != nil {
			return
		}
		if len(data) > MaxBody {
			t.Fatalf("%d bytes taken", len(data))
		}
		if !req.mailbox().Valid() {
			t.Fatalf("ids %q %q", req.Tenant, req.Mailbox)
		}
		for _, s := range []string{req.Address, req.Calendar, req.Event, req.Answer, req.ETag, req.AddressBook, req.Contact, req.Query} {
			if !utf8.ValidString(s) {
				t.Fatalf("not UTF-8: %q", s)
			}
		}
		if req.Address != "" && (strings.Count(req.Address, "@") != 1 || req.Address != strings.ToLower(req.Address)) {
			t.Fatalf("address %q", req.Address)
		}
	})
}
