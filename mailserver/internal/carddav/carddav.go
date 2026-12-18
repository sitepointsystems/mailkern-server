// Package carddav is the CardDAV server core (RFC 6352 on WebDAV, RFC 4918), M7.6 of docs/MAILSERVER.md section 7
// (work item #461). It stands on the vCard parser of M7.2 (package vcard) and the Go standard library only, and
// follows the design of the CalDAV server (package caldav, M7.3): the same XML reader, the same kind of storage
// and the same limits on every request.
//
// What it serves, for the account a login opened (and nothing of any other account: another account's URL is
// answered 404, as one that does not exist):
//
//	/.well-known/carddav                       a redirect to /dav/ (RFC 6764)
//	/dav/addressbooks/<mailbox id>/            the address book home: the account's address books
//	/dav/addressbooks/<mailbox id>/<name>/     an address book: extended MKCOL, PROPPATCH, DELETE, REPORT
//	/dav/addressbooks/<mailbox id>/<name>/<resource>   an address object resource: GET, HEAD, PUT, DELETE
//
// The root (/dav/) and the principal (/dav/principals/<mailbox id>/) are the CalDAV server's: one principal for
// both, whose CARDDAV:addressbook-home-set names the home above (caldav.Server.SetAddressBookHome). Owns tells the
// daemon which paths are this server's; the rest of /dav goes to CalDAV.
//
// Methods: OPTIONS (DAV: 1, 3, addressbook); PROPFIND with depth 0 and 1; PROPPATCH of an address book's display
// name and CARDDAV:addressbook-description; extended MKCOL (RFC 5689) to make an address book; DELETE; GET, HEAD
// and PUT of a card with If-Match and If-None-Match; and the REPORTs addressbook-query (RFC 6352 section 8.6) and
// addressbook-multiget (section 8.7). A PUT is checked by the rules of section 5.1 and the preconditions of
// section 6.3.2.1: one vCard that vcard.Parse and vcard.Validate accept, with a UID no other card of the address
// book has, within the sizes below.
//
// Limits: each is a setting with a hard ceiling (Config, Ceilings): the size of a card, the address books of an
// account, the cards of an address book, the bytes of an account, the hrefs of one multiget and the requests at
// once per account; and constants for the XML of a request (xml.go) and a query's filter (report.go).
//
// mk-mail serves it (M7.6b, #683): its own listener behind the proxy (MK_MAIL_CARDDAV_ADDR), with CalDAV's logins
// (protocol "caldav", package davauth) and next to CalDAV, whose principal names the address book home.
//
// JMAP for contacts (M7.8, #463) uses the same storage through Direct (direct.go). Cards have stable ids in the
// index, and an in-memory change log per account (changes.go) gives both servers their states and changes.
//
// Not here yet: conversion between vCard 3.0 and 4.0 (a card is returned as it was stored), sync-collection
// (RFC 6578), COPY and MOVE, dead properties, sharing and a directory gateway. The address books are in the
// tenant's backup since #1146 (internal/store, backupdav.go; the restore's check is CheckAccount, backupcheck.go).
package carddav

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// Account is the mailbox a login opened.
type Account struct {
	Address string
	Mailbox store.Mailbox
}

// Authenticator checks a request's credentials. When they do not open an account it answers the request itself
// (401, 403, 429 or 503) and returns false. The daemon adapts the mailbox file or the control plane to it, as it
// does for CalDAV.
type Authenticator interface {
	Authenticate(w http.ResponseWriter, r *http.Request) (Account, bool)
}

// Config holds the server's settings. Validate refuses a value of zero, a negative value or one above its ceiling.
type Config struct {
	// InsecureHTTP lets requests come without TLS. Only tests set it. Otherwise a request must come over TLS, or
	// from the proxy with "X-Forwarded-Proto: https".
	InsecureHTTP bool

	MaxResourceSize       int   // bytes of one card (CARDDAV:max-resource-size)
	MaxAddressBooks       int   // address books of one account
	MaxCards              int   // cards of one address book
	MaxAccountBytes       int64 // bytes of every card of one account
	MaxMultigetHrefs      int   // hrefs of one addressbook-multiget
	MaxConcurrentRequests int   // requests at once per account
}

// DefaultConfig returns the M7.6 values.
func DefaultConfig() Config {
	return Config{
		MaxResourceSize:       1 << 20,
		MaxAddressBooks:       50,
		MaxCards:              20_000,
		MaxAccountBytes:       256 << 20,
		MaxMultigetHrefs:      1000,
		MaxConcurrentRequests: 4,
	}
}

// Ceilings are the hard upper limits of the settings.
var Ceilings = Config{
	MaxResourceSize:       vcard.MaxCardBytes,
	MaxAddressBooks:       1000,
	MaxCards:              100_000,
	MaxAccountBytes:       16 << 30,
	MaxMultigetHrefs:      10_000,
	MaxConcurrentRequests: 32,
}

// Validate checks every setting against its ceiling.
func (c Config) Validate() error {
	ints := []struct {
		name       string
		value, max int64
	}{
		{"MaxResourceSize", int64(c.MaxResourceSize), int64(Ceilings.MaxResourceSize)},
		{"MaxAddressBooks", int64(c.MaxAddressBooks), int64(Ceilings.MaxAddressBooks)},
		{"MaxCards", int64(c.MaxCards), int64(Ceilings.MaxCards)},
		{"MaxAccountBytes", c.MaxAccountBytes, Ceilings.MaxAccountBytes},
		{"MaxMultigetHrefs", int64(c.MaxMultigetHrefs), int64(Ceilings.MaxMultigetHrefs)},
		{"MaxConcurrentRequests", int64(c.MaxConcurrentRequests), int64(Ceilings.MaxConcurrentRequests)},
	}
	for _, s := range ints {
		if s.value < 1 || s.value > s.max {
			return fmt.Errorf("carddav: %s is %d; it must be 1 to %d", s.name, s.value, s.max)
		}
	}
	return nil
}

// Server is the CardDAV server.
type Server struct {
	cfg  Config
	auth Authenticator
	st   *Storage
	log  *slog.Logger
	now  func() time.Time

	busyMu sync.Mutex
	busy   map[store.Mailbox]int
}

// New returns a server, or an error when the config is not valid.
func New(cfg Config, auth Authenticator, st *Storage, log *slog.Logger) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if auth == nil || st == nil || log == nil {
		return nil, errors.New("carddav: an authenticator, the storage and a log are required")
	}
	return &Server{cfg: cfg, auth: auth, st: st, log: log, now: time.Now, busy: map[store.Mailbox]int{}}, nil
}

// Prefix is the path the DAV resources are served under, shared with CalDAV; Home the part of it that is
// CardDAV's.
const (
	Prefix = "/dav"
	Home   = Prefix + "/addressbooks"
)

// Owns reports whether an escaped request path is this server's: /.well-known/carddav and everything under
// /dav/addressbooks. The daemon sends the rest of /dav to the CalDAV server.
func Owns(p string) bool {
	return p == "/.well-known/carddav" || p == "/.well-known/carddav/" || p == Home || strings.HasPrefix(p, Home+"/")
}

// HomeHref is the address book home of a mailbox, for the principal's CARDDAV:addressbook-home-set.
func HomeHref(mailboxID string) string { return Home + "/" + mailboxID + "/" }

const allowHome = "OPTIONS, PROPFIND, PROPPATCH"
const allowBook = "OPTIONS, PROPFIND, PROPPATCH, REPORT, MKCOL, DELETE"
const allowCard = "OPTIONS, GET, HEAD, PUT, DELETE, PROPFIND, PROPPATCH, REPORT"

// davHeader is the DAV header of OPTIONS: WebDAV classes 1 and 3, and CardDAV (RFC 6352 section 6.1).
const davHeader = "1, 3, addressbook"

// Handler is the CardDAV HTTP handler: /.well-known/carddav and everything under /dav/addressbooks.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		p := r.URL.EscapedPath()
		if p == "/.well-known/carddav" || p == "/.well-known/carddav/" {
			w.Header().Set("Location", Prefix+"/")
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		if !Owns(p) {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		if !s.secure(r) {
			http.Error(w, "CardDAV is served over https only.", http.StatusForbidden)
			return
		}
		acc, ok := s.auth.Authenticate(w, r)
		if !ok {
			return
		}
		if !acc.Mailbox.Valid() {
			s.log.Error("carddav: the authenticator gave an account without valid store ids")
			http.Error(w, "The account cannot be opened.", http.StatusInternalServerError)
			return
		}
		if !s.take(acc.Mailbox) {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "Too many requests at once for this account.", http.StatusTooManyRequests)
			return
		}
		defer s.release(acc.Mailbox)
		t, ok := parseTarget(p)
		if !ok || t.account != acc.Mailbox.ID {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		s.serve(w, r, acc, t)
	})
}

func (s *Server) secure(r *http.Request) bool {
	return r.TLS != nil || s.cfg.InsecureHTTP || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) take(mb store.Mailbox) bool {
	s.busyMu.Lock()
	defer s.busyMu.Unlock()
	if s.busy[mb] >= s.cfg.MaxConcurrentRequests {
		return false
	}
	s.busy[mb]++
	return true
}

func (s *Server) release(mb store.Mailbox) {
	s.busyMu.Lock()
	defer s.busyMu.Unlock()
	if s.busy[mb] <= 1 {
		delete(s.busy, mb)
		return
	}
	s.busy[mb]--
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	allow := allowHome
	switch t.kind {
	case kindBook:
		allow = allowBook
	case kindCard:
		allow = allowCard
	}
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("DAV", davHeader)
		w.Header().Set("Allow", allow)
		w.WriteHeader(http.StatusOK)
		return
	case "PROPFIND":
		s.propfind(w, r, acc, t)
		return
	case "PROPPATCH":
		s.proppatch(w, r, acc, t)
		return
	}
	switch {
	case t.kind == kindBook && r.Method == "REPORT", t.kind == kindCard && r.Method == "REPORT":
		s.report(w, r, acc, t)
	case t.kind == kindBook && r.Method == "MKCOL":
		s.mkcol(w, r, acc, t)
	case t.kind == kindBook && r.Method == http.MethodDelete:
		s.deleteBook(w, acc, t)
	case t.kind == kindCard && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		s.get(w, r, acc, t)
	case t.kind == kindCard && r.Method == http.MethodPut:
		s.put(w, r, acc, t)
	case t.kind == kindCard && r.Method == http.MethodDelete:
		s.deleteCard(w, r, acc, t)
	default:
		w.Header().Set("Allow", allow)
		http.Error(w, "The method is not allowed here.", http.StatusMethodNotAllowed)
	}
}

// The kinds of resource a path names.
type kind int

const (
	kindHome kind = iota + 1
	kindBook
	kindCard
)

// target is a parsed request path. Segments are decoded.
type target struct {
	kind    kind
	account string // the mailbox's store id
	book    string
	card    string
}

// parseTarget reads an escaped path under Home. A segment that is empty (but a final slash), not valid
// percent-encoding or UTF-8, "." or "..", or holds a control character, names nothing.
func parseTarget(p string) (target, bool) {
	rest, ok := strings.CutPrefix(p, Home+"/")
	if !ok || len(p) > 2048 {
		return target{}, false
	}
	slash := strings.HasSuffix(rest, "/")
	rest = strings.TrimSuffix(rest, "/")
	raw := strings.Split(rest, "/")
	segs := make([]string, len(raw))
	for i, r := range raw {
		seg, err := url.PathUnescape(r)
		if err != nil || seg == "" || seg == "." || seg == ".." || !utf8.ValidString(seg) || strings.ContainsAny(seg, "/\\") || hasControl(seg) {
			return target{}, false
		}
		segs[i] = seg
	}
	if !store.ValidStoreID(segs[0]) {
		return target{}, false
	}
	switch {
	case len(segs) == 1:
		return target{kind: kindHome, account: segs[0]}, true
	case len(segs) == 2 && checkBookName(segs[1]) == nil:
		return target{kind: kindBook, account: segs[0], book: segs[1]}, true
	case len(segs) == 3 && !slash && checkBookName(segs[1]) == nil && checkCardName(segs[2]) == nil:
		return target{kind: kindCard, account: segs[0], book: segs[1], card: segs[2]}, true
	}
	return target{}, false
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return true
		}
	}
	return false
}

// checkBookName: an address book's URL segment is 1 to 128 bytes of letters, digits and "._~@+=-", not starting
// with a dot (clients choose UUIDs or short names).
func checkBookName(name string) error {
	if name == "" || len(name) > 128 || name[0] == '.' {
		return errors.New("carddav: not an address book name")
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("._~@+=-", c) >= 0) {
			return errors.New("carddav: not an address book name")
		}
	}
	return nil
}

// checkCardName: a resource's name is 1 to 255 bytes of UTF-8 without control characters or a slash, and not "."
// or "..". Clients often make it from the UID, so it is liberal; it never reaches the file system.
func checkCardName(name string) error {
	if name == "" || len(name) > 255 || name == "." || name == ".." || !utf8.ValidString(name) || hasControl(name) || strings.ContainsAny(name, "/\\") {
		return errors.New("carddav: not a resource name")
	}
	return nil
}

// The hrefs of the resources. The principal is the CalDAV server's (one principal for both).
func principalHref(acc Account) string { return Prefix + "/principals/" + acc.Mailbox.ID + "/" }
func homeHref(acc Account) string      { return HomeHref(acc.Mailbox.ID) }
func bookHref(acc Account, book string) string {
	return homeHref(acc) + url.PathEscape(book) + "/"
}
func cardHref(acc Account, book, card string) string {
	return bookHref(acc, book) + url.PathEscape(card)
}

// davError answers status with a DAV:error body naming the precondition that failed (RFC 4918 section 16).
// inner, when not empty, is written inside the precondition element as an href (no-uid-conflict).
func davError(w http.ResponseWriter, status int, cond xml.Name, inner string) {
	x := newXMLWriter()
	x.open(dav("error"), true)
	if inner == "" {
		x.empty(cond)
	} else {
		x.open(cond, false)
		x.text(dav("href"), inner)
		x.close(cond)
	}
	x.close(dav("error"))
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(x.b.Bytes())
}

// internalError logs err and answers 500 without saying why.
func (s *Server) internalError(w http.ResponseWriter, acc Account, what string, err error) {
	s.log.Error("carddav: "+what, "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
	http.Error(w, "The address book store failed.", http.StatusInternalServerError)
}

// readBody reads at most max bytes of the request body. ok is false when it is longer (413 has been answered).
func readBody(w http.ResponseWriter, r *http.Request, max int64) ([]byte, bool) {
	if r.ContentLength > max {
		http.Error(w, "The request body is too large.", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "The request body is too large.", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "The request body could not be read.", http.StatusBadRequest)
		}
		return nil, false
	}
	return data, true
}

// readXML reads an XML request body; an empty body gives nil. ok is false when it has been answered.
func readXML(w http.ResponseWriter, r *http.Request) (*node, bool) {
	data, ok := readBody(w, r, MaxXMLBytes)
	if !ok {
		return nil, false
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, true
	}
	n, err := parseXML(data)
	if err != nil {
		http.Error(w, "The request body is not XML we read.", http.StatusBadRequest)
		return nil, false
	}
	return n, true
}
