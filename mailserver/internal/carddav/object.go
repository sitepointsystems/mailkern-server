package carddav

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// contentType is the type of every card the server gives back.
const contentType = "text/vcard; charset=utf-8"

// acceptedType reports whether a PUT's Content-Type is a vCard in UTF-8: text/vcard (RFC 6350 section 10.1), or
// text/x-vcard, which older clients still send. A charset other than UTF-8 is refused.
func acceptedType(header string) bool {
	mt, params, err := mime.ParseMediaType(header)
	if err != nil || mt != "text/vcard" && mt != "text/x-vcard" {
		return false
	}
	return params["charset"] == "" || strings.EqualFold(params["charset"], "utf-8")
}

// MaxUIDBytes is the longest UID a card may have. The UID is kept in the address book's index, whose file is
// bounded at 4 KiB a card (Storage.index): a resource name and a UID of 255 bytes each, even with every byte
// escaped by JSON (six bytes for one), fit that bound, so no card can make the index unreadable.
const MaxUIDBytes = 255

// checkCard applies the rules of RFC 6352 section 5.1 to a stored card: exactly one vCard (vcard.Parse refuses a
// second), valid by vcard.Validate, with a UID of at most MaxUIDBytes. It returns the UID and the version.
func checkCard(data []byte) (uid, version string, err error) {
	c, err := vcard.Parse(data)
	if err == nil {
		err = vcard.Validate(c)
	}
	if err != nil {
		return "", "", err
	}
	p := c.Prop("UID")
	if p == nil || strings.TrimSpace(p.Value) == "" {
		return "", "", errors.New("carddav: the card has no UID")
	}
	if len(p.Value) > MaxUIDBytes {
		return "", "", errors.New("carddav: the card's UID is too long")
	}
	return p.Value, c.Version(), nil
}

// get answers GET and HEAD with the card as it was stored.
func (s *Server) get(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	unlock := s.st.lock(acc.Mailbox)
	book, idx, ok := s.openBook(w, acc, t.book)
	if !ok {
		unlock()
		return
	}
	c := idx.Cards[t.card]
	if c == nil {
		unlock()
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	// The file is opened under the lock; a PUT that replaces it later removes the name, not the open file.
	var f *os.File
	var size int64
	p, err := s.st.blobPath(acc.Mailbox, book.ID, c.Blob)
	if err == nil {
		f, size, err = s.st.openFile(p)
	}
	unlock()
	if err != nil {
		s.internalError(w, acc, "opening a card", err)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("ETag", `"`+c.ETag+`"`)
	h.Set("Last-Modified", time.Unix(c.Modified, 0).UTC().Format(http.TimeFormat))
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, c.ETag, true) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if im := r.Header.Get("If-Match"); im != "" && !etagMatches(im, c.ETag, true) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, io.LimitReader(f, size))
}

// etagMatches reads an If-Match or If-None-Match list: "*" matches any existing resource, and an entity tag
// matches by the strong comparison (a weak tag never matches, as ours are strong).
func etagMatches(header, etag string, exists bool) bool {
	if strings.TrimSpace(header) == "*" {
		return exists
	}
	if !exists {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		if strings.TrimSpace(part) == `"`+etag+`"` {
			return true
		}
	}
	return false
}

// put stores an address object resource after the checks of RFC 6352 section 6.3.2.1. The card is kept byte for
// byte as the client sent it.
func (s *Server) put(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	if !acceptedType(r.Header.Get("Content-Type")) {
		davError(w, http.StatusForbidden, carddav("supported-address-data"), "")
		return
	}
	max := int64(s.cfg.MaxResourceSize)
	if r.ContentLength > max {
		davError(w, http.StatusForbidden, carddav("max-resource-size"), "")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			davError(w, http.StatusForbidden, carddav("max-resource-size"), "")
		} else {
			http.Error(w, "The request body could not be read.", http.StatusBadRequest)
		}
		return
	}
	uid, version, err := checkCard(data)
	if err != nil {
		davError(w, http.StatusForbidden, carddav("valid-address-data"), "")
		return
	}

	defer s.st.lock(acc.Mailbox)()
	books, err := s.st.books(acc.Mailbox)
	if err != nil {
		s.internalError(w, acc, "reading the address books", err)
		return
	}
	book := books.byName(t.book)
	if book == nil {
		http.Error(w, "The address book does not exist.", http.StatusConflict)
		return
	}
	idx, err := s.st.index(acc.Mailbox, book.ID, s.cfg.MaxCards)
	if err != nil {
		s.internalError(w, acc, "reading an address book's index", err)
		return
	}
	old := idx.Cards[t.card]
	if im := r.Header.Get("If-Match"); im != "" && (old == nil || !etagMatches(im, old.ETag, true)) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && old != nil && etagMatches(inm, old.ETag, true) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	for name, c := range idx.Cards {
		if c.UID == uid && name != t.card {
			davError(w, http.StatusForbidden, carddav("no-uid-conflict"), cardHref(acc, book.Name, name))
			return
		}
	}
	if old == nil && len(idx.Cards) >= s.cfg.MaxCards {
		http.Error(w, "The address book has as many cards as it may.", http.StatusInsufficientStorage)
		return
	}
	used, err := s.st.usage(acc.Mailbox, books, s.cfg.MaxCards)
	if err != nil {
		s.internalError(w, acc, "reading the address books' sizes", err)
		return
	}
	if old != nil {
		used -= old.Size
	}
	if used+int64(len(data)) > s.cfg.MaxAccountBytes {
		davError(w, http.StatusInsufficientStorage, dav("quota-not-exceeded"), "")
		return
	}
	c, err := s.st.storeCard(acc.Mailbox, book.ID, idx, t.card, data, uid, version, "")
	if err != nil {
		s.internalError(w, acc, "writing a card", err)
		return
	}
	if id := CardID(book.ID, t.card, c); old == nil {
		s.st.changed(acc.Mailbox, change{cardsCreated: []string{id}})
	} else {
		s.st.changed(acc.Mailbox, change{cardsUpdated: []string{id}})
	}
	w.Header().Set("ETag", `"`+c.ETag+`"`)
	if old == nil {
		w.Header().Set("Location", cardHref(acc, book.Name, t.card))
		w.WriteHeader(http.StatusCreated)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteCard removes a card: from the index first, then its file.
func (s *Server) deleteCard(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	defer s.st.lock(acc.Mailbox)()
	book, idx, ok := s.openBook(w, acc, t.book)
	if !ok {
		return
	}
	c := idx.Cards[t.card]
	if c == nil {
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	if im := r.Header.Get("If-Match"); im != "" && !etagMatches(im, c.ETag, true) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	id := CardID(book.ID, t.card, c)
	if err := s.st.removeCard(acc.Mailbox, book.ID, idx, t.card); err != nil {
		s.internalError(w, acc, "writing an address book's index", err)
		return
	}
	s.st.changed(acc.Mailbox, change{cardsDestroyed: []string{id}})
	w.WriteHeader(http.StatusNoContent)
}
