package jmapd

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// FuzzContactCalls: any arguments to the AddressBook and ContactCard methods, over one account's address books
// kept across inputs, give an answer or a method error that encodes, never serverFail or a panic; every card
// stored stays one the vCard parser and its rules accept, and reads back as a ContactCard.
func FuzzContactCalls(f *testing.F) {
	for _, s := range []string{
		`{"accountId":"ACCT","create":{"a":{"addressBookIds":{"BOOK":true},"name":{"full":"A","components":[{"kind":"given","value":"a"}]},"emails":{"e":{"address":"a@example.com","label":"x","vCardParams":{"group":"g1","x-a":["1","2"]}}},"anniversaries":{"b":{"kind":"birth","date":{"month":2,"day":29}}},"other":{"x":1}}},"update":{"#a":{"emails/e/address":"b@example.com","addressBookIds":{"BOOK":true}}},"destroy":["#a"]}`,
		`{"accountId":"ACCT","create":{"g":{"addressBookIds":{"BOOK":true},"kind":"group","members":{"urn:uuid:x":true},"media":{"m":{"kind":"photo","uri":"data:image/png;base64,aGk="}},"vCardProps":[["x-a",{},"unknown","v"]]}}}`,
		`{"accountId":"ACCT","filter":{"operator":"OR","conditions":[{"text":"a"},{"inAddressBook":"BOOK","kind":"group"},{"createdAfter":"2020-01-01T00:00:00Z"}]},"sort":[{"property":"name/surname","isAscending":false,"collation":"i;octet"}],"position":-1,"calculateTotal":true}`,
		`{"accountId":"ACCT","ids":null,"properties":["uid","emails"]}`,
		`{"accountId":"ACCT","sinceState":"STATE","maxChanges":1}`,
		`{"accountId":"ACCT","create":{"b":{"name":"B","sortOrder":1}},"update":{"BOOK":{"description":null}},"destroy":["#b"],"onDestroyRemoveContents":true,"onSuccessSetIsDefault":"BOOK"}`,
	} {
		for m := range len(contactMethods) {
			f.Add(uint8(m), []byte(s))
		}
	}
	srv, err := New(DefaultConfig(), &fakeAuth{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	st, err := carddav.OpenStorage(f.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	cfg := carddav.DefaultConfig()
	cfg.MaxCards, cfg.MaxAddressBooks = 200, 8
	d, err := carddav.NewDirect(st, cfg)
	if err != nil {
		f.Fatal(err)
	}
	srv.SetContacts(d)
	snap, err := d.Snapshot(mbOne)
	if err != nil {
		f.Fatal(err)
	}
	if _, err := d.CreateCard(mbOne, snap.Books[0].ID, []byte("BEGIN:VCARD\r\nVERSION:3.0\r\nN:A;B;;;\r\nFN:B A\r\nitem1.TEL;type=CELL:1\r\nitem1.X-ABLabel:x\r\nUID:u3\r\nEND:VCARD\r\n")); err != nil {
		f.Fatal(err)
	}
	book := addressBookID(snap.Books[0].ID)
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		if len(raw) > 64<<10 || !checkDepth(raw, DefaultConfig().MaxDepth) {
			return
		}
		raw = bytes.ReplaceAll(raw, []byte("ACCT"), []byte(accountID(mbOne)))
		raw = bytes.ReplaceAll(raw, []byte("BOOK"), []byte(book))
		_, state := st.States(mbOne)
		raw = bytes.ReplaceAll(raw, []byte("STATE"), []byte(state))
		var args map[string]json.RawMessage
		if json.Unmarshal(raw, &args) != nil || args == nil {
			return
		}
		c := &call{srv: srv, account: Account{Address: userOne, Mailbox: mbOne}, using: map[string]bool{CapCore: true, CapContacts: true}, created: map[string]string{}}
		res, merr := methods[contactMethods[int(which)%len(contactMethods)]].run(c, args)
		if merr != nil {
			if merr.Type == "" || merr.Type == "serverFail" {
				t.Fatalf("%+v", merr)
			}
			return
		}
		if b, err := json.Marshal(res); err != nil || bytes.Contains(b, []byte(`"serverFail"`)) {
			t.Fatalf("%v %s", err, b)
		}
		snap, err := d.Snapshot(mbOne)
		if err != nil {
			t.Fatal(err)
		}
		for i := range snap.Cards {
			data, err := d.Read(mbOne, &snap.Cards[i])
			if err != nil {
				t.Fatal(err)
			}
			vc, err := vcard.Parse(data)
			if err == nil {
				err = vcard.Validate(vc)
			}
			if err != nil {
				t.Fatalf("a stored card is not valid: %v\n%s", err, data)
			}
			if _, err := c.readCard(d, &snap.Cards[i]); err != nil {
				t.Fatal(err)
			}
		}
	})
}

var contactMethods = []string{"ContactCard/set", "ContactCard/query", "ContactCard/get", "ContactCard/changes", "AddressBook/set", "AddressBook/get", "AddressBook/changes"}
