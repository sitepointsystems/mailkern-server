// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package carddav

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// The first bytes of each type, with some more after them.
var (
	jpegBytes = []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00 a jpeg \xfb\xff\xfe")
	pngBytes  = []byte("\x89PNG\r\n\x1a\n a png")
	webpBytes = []byte("RIFF\x10\x00\x00\x00WEBPVP8 a webp")
	gifBytes  = []byte("GIF89a a gif")
)

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// photoIn stores the card and gives what the three reads say of it: the photo call, the contact and the list.
func photoIn(t *testing.T, card string) (ContactPhoto, error) {
	t.Helper()
	ts := newTestServer(t, nil)
	expect(t, ts.put(defBook+"x.vcf", card), http.StatusCreated)
	c := newContacts(t, ts)
	books, err := c.AddressBooks(accA.Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	photo, photoErr := c.Photo(accA.Mailbox, books[0].ID, ContactID("x.vcf"))
	one, err := c.Contact(accA.Mailbox, books[0].ID, ContactID("x.vcf"))
	if err != nil {
		t.Fatal(err)
	}
	list, err := c.List(accA.Mailbox, books[0].ID, "", 0, 10)
	if err != nil || len(list.Contacts) != 1 {
		t.Fatalf("list %+v, %v", list, err)
	}
	if one.PhotoVersion != photo.Version || list.Contacts[0].PhotoVersion != photo.Version || one.Photo != (photoErr == nil) {
		t.Fatalf("the photo has version %q (%v), the contact says %q and %v, the list %q", photo.Version, photoErr, one.PhotoVersion, one.Photo, list.Contacts[0].PhotoVersion)
	}
	return photo, photoErr
}

func TestPhotoEmbedded(t *testing.T) {
	folded := b64(jpegBytes)
	for name, c := range map[string]struct {
		card  string
		bytes []byte
		typ   string
	}{
		"3.0":                    {card3("x", "X", "X;;;;", "PHOTO;ENCODING=b;TYPE=JPEG:"+folded[:12]+"\n "+folded[12:]), jpegBytes, "image/jpeg"},
		"3.0 without padding":    {card3("x", "X", "X;;;;", "PHOTO;ENCODING=B;TYPE=GIF:"+strings.TrimRight(b64(gifBytes[:10]), "=")), gifBytes[:10], "image/gif"},
		"3.0 with a data addr":   {card3("x", "X", "X;;;;", "PHOTO;VALUE=uri:data:image/png;base64,"+b64(pngBytes)), pngBytes, "image/png"},
		"4.0":                    {card4("x", "X", "PHOTO:data:image/png;base64,"+b64(pngBytes)), pngBytes, "image/png"},
		"4.0 in capitals":        {card4("x", "X", "PHOTO:DATA:image/jpeg;BASE64,"+b64(jpegBytes)), jpegBytes, "image/jpeg"},
		"4.0 escaped":            {card4("x", "X", `PHOTO:data:image/webp\;base64\,`+b64(webpBytes)), webpBytes, "image/webp"},
		"4.0 percent-encoded":    {card4("x", "X", "PHOTO:data:image/jpeg;base64,"+url.QueryEscape(b64(jpegBytes))), jpegBytes, "image/jpeg"},
		"4.0 not base64":         {card4("x", "X", "PHOTO:data:image/gif,"+url.PathEscape(string(gifBytes))), gifBytes, "image/gif"},
		"the type is the bytes'": {card4("x", "X", "PHOTO:data:text/html;base64,"+b64(webpBytes)), webpBytes, "image/webp"},
		"an address first":       {card4("x", "X", "PHOTO:https://photos.example.com/x.jpg", "PHOTO:data:image/gif;base64,"+b64(gifBytes)), gifBytes, "image/gif"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := photoIn(t, c.card)
			if err != nil || !bytes.Equal(got.Data, c.bytes) || got.ContentType != c.typ || len(got.Version) != 32 {
				t.Fatalf("got %q as %q, version %q, %v", got.Data, got.ContentType, got.Version, err)
			}
		})
	}
}

func TestPhotoNone(t *testing.T) {
	for name, lines := range map[string][]string{
		"no photo":           nil,
		"an empty one":       {"PHOTO:"},
		"an SVG":             {"PHOTO:data:image/svg+xml;base64," + b64([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))},
		"a page as a JPEG":   {"PHOTO:data:image/jpeg;base64," + b64([]byte("<html><script>1</script></html>"))},
		"a BMP":              {"PHOTO:data:image/bmp;base64," + b64([]byte("BM a bitmap"))},
		"not base64":         {"PHOTO:data:image/jpeg;base64,/9j/4!!!"},
		"no comma":           {"PHOTO:data:image/jpeg;base64"},
		"a bad escape":       {"PHOTO:data:image/gif,GIF89a%zz"},
		"nothing in it":      {"PHOTO:data:image/jpeg;base64,"},
		"a file address":     {"PHOTO:file:///etc/hostname"},
		"a logo, no photo":   {"LOGO:data:image/gif;base64," + b64(gifBytes)},
		"a 4.0 plain string": {"PHOTO;VALUE=text:" + b64(gifBytes)},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := photoIn(t, card4("x", "X", lines...)); !errors.Is(err, ErrNotFound) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

// A photo at an outside address is no photo, and the address is never asked.
func TestPhotoOutsideAddressIsNeverFetched(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = w.Write(jpegBytes)
	}))
	defer srv.Close()
	for _, card := range []string{
		card4("x", "X", "PHOTO:"+srv.URL+"/x.jpg"),
		card4("x", "X", "PHOTO;VALUE=uri;MEDIATYPE=image/jpeg:"+srv.URL+"/x.jpg"),
		card3("x", "X", "X;;;;", "PHOTO;VALUE=uri;TYPE=JPEG:"+srv.URL+"/x.jpg"),
		card4("x", "X", "PHOTO:"+srv.URL+"/x,GIF89a"), // the end of an address is not a photo either
	} {
		if got, err := photoIn(t, card); !errors.Is(err, ErrNotFound) {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the address was asked %d times", n)
	}
}

// The version follows the photo and nothing else: a changed name keeps it, another photo changes it, no photo ends it.
func TestPhotoVersionFollowsThePhoto(t *testing.T) {
	ts := newTestServer(t, nil)
	c := newContacts(t, ts)
	version := func(card string) string {
		t.Helper()
		if w := ts.put(defBook+"x.vcf", card); w.Code != http.StatusCreated && w.Code != http.StatusNoContent {
			t.Fatalf("put: %d %s", w.Code, w.Body.String())
		}
		books, err := c.AddressBooks(accA.Mailbox)
		if err != nil {
			t.Fatal(err)
		}
		list, err := c.List(accA.Mailbox, books[0].ID, "", 0, 10)
		if err != nil || len(list.Contacts) != 1 {
			t.Fatalf("list %+v, %v", list, err)
		}
		return list.Contacts[0].PhotoVersion
	}
	first := version(card4("x", "X", "PHOTO:data:image/png;base64,"+b64(pngBytes)))
	if first == "" {
		t.Fatal("no version for a photo")
	}
	if v := version(card3("x", "Renamed", "R;;;;", "PHOTO;ENCODING=b;TYPE=PNG:"+b64(pngBytes))); v != first {
		t.Fatalf("the same photo in a changed card: %q, was %q", v, first)
	}
	if v := version(card4("x", "X", "PHOTO:data:image/png;base64,"+b64(append(bytes.Clone(pngBytes), '!')))); v == "" || v == first {
		t.Fatalf("another photo: %q, was %q", v, first)
	}
	if v := version(card4("x", "X")); v != "" {
		t.Fatalf("no photo any more: %q", v)
	}
}

// Another mailbox, another address book and an id that is not one answer the same as a contact without a photo.
func TestPhotoOfAnotherAccount(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defBook+"x.vcf", card4("x", "X", "PHOTO:data:image/gif;base64,"+b64(gifBytes))), http.StatusCreated)
	c := newContacts(t, ts)
	mine, err := c.AddressBooks(accA.Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := c.AddressBooks(accB.Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	id := ContactID("x.vcf")
	if _, err := c.Photo(accA.Mailbox, mine[0].ID, id); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Photo(accB.Mailbox, mine[0].ID, id); err != ErrNotFound {
		t.Fatalf("another account read the photo: %+v, %v", got, err)
	}
	if got, err := c.Photo(accB.Mailbox, theirs[0].ID, id); err != ErrNotFound {
		t.Fatalf("another address book gave the photo: %+v, %v", got, err)
	}
	for _, bad := range []string{"", "%%", ContactID("missing.vcf"), ContactID("../x")} {
		if _, err := c.Photo(accA.Mailbox, mine[0].ID, bad); err != ErrNotFound {
			t.Fatalf("contact id %q: %v", bad, err)
		}
	}
}

// The largest photo a card may hold is given whole.
func TestPhotoAsLargeAsACardMayBe(t *testing.T) {
	big := append(bytes.Clone(jpegBytes), bytes.Repeat([]byte{0xa5}, 700<<10)...)
	got, err := photoIn(t, card4("x", "X", "PHOTO:data:image/jpeg;base64,"+b64(big)))
	if err != nil || !bytes.Equal(got.Data, big) {
		t.Fatalf("%d bytes of %d, %v", len(got.Data), len(big), err)
	}
}
