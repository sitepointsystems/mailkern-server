// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imap

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/imapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// These tests import from our own IMAP server (internal/imapd) over TLS, through the real engine, into a second
// store.

const (
	srcHost     = "imap.example.com"
	srcUser     = "person@example.com"
	srcPass     = "mailkern-test-import-password"
	tenantStore = "11111111-1111-4111-8111-111111111111"
	srcMailbox  = "22222222-2222-4222-8222-222222222222"
	dstMailbox  = "33333333-3333-4333-8333-333333333333"
)

var (
	srcMB = store.Mailbox{Tenant: tenantStore, ID: srcMailbox}
	dstMB = store.Mailbox{Tenant: tenantStore, ID: dstMailbox}
)

type auth struct{}

func (auth) Authenticate(_ context.Context, user, pass string, _ netip.Addr) (imapd.Account, error) {
	if strings.EqualFold(user, srcUser) && pass == srcPass {
		return imapd.Account{Address: srcUser, Tenant: "tnt_test", Mailbox: srcMB}, nil
	}
	return imapd.Account{}, imapd.ErrBadLogin
}

// certFor makes a self-signed certificate for name, and the pool that trusts it.
func certFor(t *testing.T, name string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// server is our IMAP server over TLS on a loopback port, with the source mailbox in its store.
type server struct {
	st   *store.Store
	addr string
	pool *x509.CertPool
}

func newServer(t *testing.T, certName string) *server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	cert, pool := certFor(t, certName)
	cfg := imapd.DefaultConfig(srcHost)
	cfg.TLS, cfg.ImplicitTLS, cfg.AuthFailureDelay = &tls.Config{Certificates: []tls.Certificate{cert}}, true, 0
	srv, err := imapd.New(cfg, auth{}, st, log)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0") // imapd makes the TLS handshake itself (ImplicitTLS)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, ln); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &server{st: st, addr: ln.Addr().String(), pool: pool}
}

func (s *server) handle(t *testing.T) *store.Handle {
	t.Helper()
	h, err := s.st.Open(srcMB)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// add puts a message into a folder of the source mailbox, making the folder when it is missing.
func (s *server) add(t *testing.T, folder, subject string, flags store.Flag, date time.Time) store.Message {
	t.Helper()
	h := s.handle(t)
	f, ok := h.FolderByName(folder)
	if !ok {
		var err error
		if f, err = h.CreateFolder(folder); err != nil {
			t.Fatal(err)
		}
	}
	m, err := h.Append(f.ID, strings.NewReader("From: sender@example.org\r\nTo: person@example.com\r\nSubject: "+subject+"\r\n\r\nThe text of "+subject+".\r\n"), date, flags, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// options reach the test server under srcHost, trusting its certificate.
func (s *server) options() Options {
	return Options{RootCAs: s.pool, AllowPrivate: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, s.addr)
	}}
}

func account() Account {
	return Account{Host: srcHost, Port: DefaultPort, Username: srcUser, Password: srcPass}
}

// reporter keeps the last report and always says go on.
type reporter struct {
	mu   sync.Mutex
	last migrate.Progress
}

func (r *reporter) Report(_ context.Context, _ string, p migrate.Progress) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = p
	return true, nil
}

// target is the store imported into.
type target struct {
	st  *store.Store
	eng *migrate.Engine
	rep *reporter
}

func newTarget(t *testing.T) *target {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	rep := &reporter{}
	eng, err := migrate.New(st, rep, log)
	if err != nil {
		t.Fatal(err)
	}
	return &target{st: st, eng: eng, rep: rep}
}

// run imports once with a new source, as the Runner does.
func (tg *target) run(t *testing.T, a Account, o Options) (migrate.Progress, error) {
	t.Helper()
	src, err := New(a, o)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	return tg.eng.Run(context.Background(), migrate.Job{ID: "mim_01HZZZZZZZZZZZZZZZZZZZZZZZ", Mailbox: dstMB, Origin: "imap:" + a.Name(), Source: src, CatchUp: true})
}

// folder is what a folder of the target mailbox holds: subject -> flags.
func (tg *target) folder(t *testing.T, name string) map[string]store.Flag {
	t.Helper()
	h, err := tg.st.Open(dstMB)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := h.FolderByName(name)
	if !ok {
		return nil
	}
	msgs, err := h.Messages(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.Flag{}
	for _, m := range msgs {
		r, err := h.OpenMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(r)
		_ = r.Close()
		subject := ""
		for _, line := range strings.Split(string(data), "\r\n") {
			if s, ok := strings.CutPrefix(line, "Subject: "); ok {
				subject = s
				break
			}
		}
		if _, dup := out[subject]; dup {
			t.Errorf("folder %s holds %q twice", name, subject)
		}
		out[subject] = m.Flags
	}
	return out
}

func TestImportFromOurIMAPServer(t *testing.T) {
	srv := newServer(t, srcHost)
	day := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	srv.add(t, "Inbox", "read one", store.FlagSeen, day)
	srv.add(t, "Inbox", "flagged one", store.FlagFlagged|store.FlagAnswered, day.Add(time.Hour))
	srv.add(t, "Inbox", "deleted one", store.FlagDeleted, day.Add(2*time.Hour))
	srv.add(t, "Sent", "sent one", store.FlagSeen, day)
	srv.add(t, "Drafts", "draft one", store.FlagDraft, day)
	srv.add(t, "Projects/Alpha", "alpha one", 0, day)
	srv.add(t, "Kunden & Partner", "partner one", 0, day) // a name that goes over the wire in modified UTF-7
	srv.add(t, "Ærø", "island one", 0, day)
	for i := range PageSize + 5 {
		srv.add(t, "Lists", "list "+strconv.Itoa(i), store.FlagSeen, day.Add(time.Duration(i)*time.Minute))
	}

	tg := newTarget(t)
	p, err := tg.run(t, account(), srv.options())
	if err != nil {
		t.Fatalf("the run: %v (%+v)", err, p)
	}
	if p.State != migrate.StateFinished {
		t.Fatalf("state %q, want finished (%+v)", p.State, p)
	}
	inbox := tg.folder(t, "Inbox")
	if want := (map[string]store.Flag{"read one": store.FlagSeen, "flagged one": store.FlagFlagged | store.FlagAnswered}); !mapsEqual(inbox, want) {
		t.Errorf("Inbox %v, want %v (a message marked deleted at the source stays behind)", inbox, want)
	}
	for name, want := range map[string]map[string]store.Flag{
		"Sent":             {"sent one": store.FlagSeen},
		"Drafts":           {"draft one": store.FlagDraft},
		"Projects/Alpha":   {"alpha one": 0},
		"Kunden & Partner": {"partner one": 0},
		"Ærø":              {"island one": 0},
	} {
		if got := tg.folder(t, name); !mapsEqual(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	if got := len(tg.folder(t, "Lists")); got != PageSize+5 {
		t.Errorf("Lists has %d messages, want %d (more than one page)", got, PageSize+5)
	}
	if p.Messages != int64(PageSize+5+7) {
		t.Errorf("%d messages imported, want %d", p.Messages, PageSize+5+7)
	}

	// Nothing changed at the source: the \Seen flags are as they were (EXAMINE, BODY.PEEK[]).
	h := srv.handle(t)
	inboxMsgs, _ := h.Messages(h.Inbox())
	for _, m := range inboxMsgs {
		if m.Flags&store.FlagFlagged != 0 && m.Flags&store.FlagSeen != 0 {
			t.Errorf("the import set \\Seen at the source: %v", m.Flags)
		}
	}

	// The internal date is the source's.
	dh, _ := tg.st.Open(dstMB)
	sent, _ := dh.FolderByName("Sent")
	msgs, _ := dh.Messages(sent.ID)
	if len(msgs) != 1 || !msgs[0].InternalDate.Equal(day) {
		t.Errorf("the sent message's date %v, want %v", msgs, day)
	}

	// Again: nothing twice. Then a catch-up brings only what is new.
	if _, err := tg.run(t, account(), srv.options()); err != nil {
		t.Fatal(err)
	}
	srv.add(t, "Inbox", "new one", 0, day.Add(24*time.Hour))
	p, err = tg.run(t, account(), srv.options())
	if err != nil {
		t.Fatal(err)
	}
	inbox = tg.folder(t, "Inbox")
	if _, ok := inbox["new one"]; !ok || len(inbox) != 3 {
		t.Errorf("after the catch-up the Inbox holds %v", inbox)
	}
	if p.Messages != int64(PageSize+5+8) {
		t.Errorf("%d messages after the catch-up, want %d", p.Messages, PageSize+5+8)
	}
}

func mapsEqual(a, b map[string]store.Flag) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestAWrongPasswordEndsTheImport(t *testing.T) {
	srv := newServer(t, srcHost)
	a := account()
	a.Password = "not-the-password"
	err := Check(context.Background(), a, srv.options())
	if Reason(err) != ReasonSignInRefused {
		t.Fatalf("Check: %v, want %s", err, ReasonSignInRefused)
	}
	if strings.Contains(err.Error(), a.Password) || strings.Contains(err.Error(), srcUser) {
		t.Errorf("the error names the password or the user: %v", err)
	}
	tg := newTarget(t)
	_, err = tg.run(t, a, srv.options())
	var f migrate.Fatal
	if !errors.As(err, &f) || f.FatalReason() != ReasonSignInRefused {
		t.Fatalf("the run: %v, want a Fatal %s", err, ReasonSignInRefused)
	}
	if err := Check(context.Background(), account(), srv.options()); err != nil {
		t.Fatalf("Check with the right password: %v", err)
	}
}

func TestOnlyAValidCertificateIsTaken(t *testing.T) {
	srv := newServer(t, "other.example.net") // a certificate for another name
	err := Check(context.Background(), account(), srv.options())
	if Reason(err) != ReasonCertificateRefused {
		t.Fatalf("a certificate for another name: %v, want %s", err, ReasonCertificateRefused)
	}
	srv = newServer(t, srcHost)
	o := srv.options()
	o.RootCAs = x509.NewCertPool() // not trusted
	if err := Check(context.Background(), account(), o); Reason(err) != ReasonCertificateRefused {
		t.Fatalf("an untrusted certificate: %v, want %s", err, ReasonCertificateRefused)
	}
}

func TestNoTLSNoImport(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "* OK IMAP4rev1 ready in clear text\r\n")
			time.Sleep(100 * time.Millisecond)
			_ = c.Close()
		}
	}()
	o := Options{AllowPrivate: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, ln.Addr().String())
	}}
	if err := Check(context.Background(), account(), o); Reason(err) != ReasonTLSUnavailable {
		t.Fatalf("a server in clear text: %v, want %s", err, ReasonTLSUnavailable)
	}
}

func TestPrivateAddressesAreRefused(t *testing.T) {
	srv := newServer(t, srcHost)
	_, port, _ := net.SplitHostPort(srv.addr)
	a := account()
	a.Host = "localhost"
	a.Port, _ = strconv.Atoi(port)
	err := Check(context.Background(), a, Options{RootCAs: srv.pool})
	if Reason(err) != ReasonAddressRefused {
		t.Fatalf("localhost: %v, want %s", err, ReasonAddressRefused)
	}
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "::1", "fc00::1", "fe80::1", "::ffff:10.0.0.1", "224.0.0.1"} {
		if public(netip.MustParseAddr(s)) {
			t.Errorf("%s counts as public", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "2a00:1450:4001:80b::200e", "93.184.216.34"} {
		if !public(netip.MustParseAddr(s)) {
			t.Errorf("%s counts as not public", s)
		}
	}
}

func TestAccountNames(t *testing.T) {
	for _, tc := range []struct {
		a    Account
		name string
	}{
		{Account{Host: "IMAP.Example.com", Port: 993, Username: "person@example.com"}, "imap.example.com/person@example.com"},
		{Account{Host: "mail.example.com", Port: 1993, Username: "a/b:c"}, "mail.example.com:1993/a/b:c"},
	} {
		if got := tc.a.Name(); got != tc.name {
			t.Errorf("Name %q, want %q", got, tc.name)
		}
		back, err := ParseName(tc.name)
		if err != nil || !strings.EqualFold(back.Host, tc.a.Host) || back.Port != tc.a.Port || back.Username != tc.a.Username || back.Password != "" {
			t.Errorf("ParseName(%q) = %+v, %v", tc.name, back, err)
		}
	}
	for _, bad := range []string{"", "no-user", "/user", "host:0/user", "host:x/user", "host:+1/user", "1.2.3.4/user", "host/"} {
		if _, err := ParseName(bad); err == nil {
			t.Errorf("ParseName(%q) took it", bad)
		}
	}
}

func TestMaxMessageIsTheStores(t *testing.T) {
	if MaxMessage != store.MaxImportedMessage {
		t.Fatalf("MaxMessage %d, store.MaxImportedMessage %d", MaxMessage, store.MaxImportedMessage)
	}
}

func TestUIDSets(t *testing.T) {
	for _, tc := range []struct {
		uids []uint32
		want string
	}{
		{[]uint32{1}, "1"},
		{[]uint32{1, 2, 3, 7, 9, 10, 11, 12}, "1:3,7,9:12"},
		{[]uint32{4, 6, 8}, "4,6,8"},
	} {
		if got := uidSet(tc.uids); got != tc.want {
			t.Errorf("uidSet(%v) = %q, want %q", tc.uids, got, tc.want)
		}
	}
}

func TestMessageIDsAndCursors(t *testing.T) {
	id := messageID("INBOX", 7, 42)
	if v, u, ok := parseMessageID("INBOX", id); !ok || v != 7 || u != 42 {
		t.Errorf("parseMessageID(%q) = %d %d %v", id, v, u, ok)
	}
	if _, _, ok := parseMessageID("Sent", id); ok {
		t.Error("an id of another folder was taken")
	}
	if id == messageID("Sent", 7, 42) {
		t.Error("two folders give one id")
	}
	for _, bad := range []string{"", "x", "0:5", "5", "5:-1", "5:x"} {
		if _, _, ok := parseCursor(bad); ok {
			t.Errorf("parseCursor(%q) took it", bad)
		}
	}
}

// scripted is an IMAP server over TLS that answers as a script says: for the ways other servers speak.
func scripted(t *testing.T, answer func(tag, cmd string, w io.Writer, r *bytes.Buffer) bool) Options {
	t.Helper()
	cert, pool := certFor(t, srcHost)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.WriteString(c, "* OK [CAPABILITY IMAP4rev1 NAMESPACE] ready\r\n")
				buf := make([]byte, 0, 4096)
				one := make([]byte, 1)
				for {
					buf = buf[:0]
					for {
						if _, err := c.Read(one); err != nil {
							return
						}
						buf = append(buf, one[0])
						if bytes.HasSuffix(buf, []byte("\r\n")) {
							break
						}
					}
					line := strings.TrimSuffix(string(buf), "\r\n")
					// A literal at the end: ask for it, read it and the rest of the line.
					for strings.HasSuffix(line, "}") {
						i := strings.LastIndexByte(line, '{')
						n, _ := strconv.Atoi(line[i+1 : len(line)-1])
						_, _ = io.WriteString(c, "+ go ahead\r\n")
						lit := make([]byte, n)
						if _, err := io.ReadFull(c, lit); err != nil {
							return
						}
						rest := []byte{}
						for !bytes.HasSuffix(rest, []byte("\r\n")) {
							if _, err := c.Read(one); err != nil {
								return
							}
							rest = append(rest, one[0])
						}
						line = line[:i] + "<" + string(lit) + ">" + strings.TrimSuffix(string(rest), "\r\n")
					}
					tag, cmd, _ := strings.Cut(line, " ")
					if !answer(tag, cmd, c, nil) {
						return
					}
				}
			}()
		}
	}()
	return Options{RootCAs: pool, AllowPrivate: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, ln.Addr().String())
	}}
}

func TestAnotherServersWays(t *testing.T) {
	// No AUTH=PLAIN: LOGIN, with the password as a literal (it holds 8-bit text); every folder under "INBOX.", no
	// special use, so the kinds come from the names; a message marked \Deleted; untagged responses of its own accord;
	// the UIDVALIDITY of a folder changes between two runs.
	const pass = "pässword"
	var mu sync.Mutex
	validity := 5
	var logins []string
	o := scripted(t, func(tag, cmd string, w io.Writer, _ *bytes.Buffer) bool {
		mu.Lock()
		defer mu.Unlock()
		up := strings.ToUpper(cmd)
		say := func(lines ...string) {
			for _, l := range lines {
				_, _ = io.WriteString(w, l+"\r\n")
			}
		}
		switch {
		case up == "CAPABILITY":
			say("* CAPABILITY IMAP4rev1 NAMESPACE", tag+" OK done")
		case strings.HasPrefix(up, "LOGIN "):
			logins = append(logins, cmd)
			if cmd == `LOGIN "person@example.com" <`+pass+`>` {
				say(tag + " OK [CAPABILITY IMAP4rev1 NAMESPACE] in")
			} else {
				say(tag + " NO [AUTHENTICATIONFAILED] no")
			}
		case up == "NAMESPACE":
			say(`* NAMESPACE (("INBOX." ".")) NIL NIL`, tag+" OK done")
		case up == `LIST "" "*"`:
			say(`* LIST (\HasChildren) "." INBOX`, `* LIST (\HasNoChildren) "." INBOX.Sent`, `* LIST (\HasNoChildren) "." "INBOX.Spam"`,
				`* LIST (\HasChildren \Noselect) "." INBOX.Empty`, `* LIST () "." {17}`, `INBOX.Kunden&AOQ-`, tag+" OK done")
		case strings.HasPrefix(up, "EXAMINE "):
			say("* 3 EXISTS", "* OK [UIDVALIDITY "+strconv.Itoa(validity)+"] ok", "* FLAGS (\\Seen \\Deleted)", tag+" OK [READ-ONLY] done")
		case strings.HasPrefix(up, "UID SEARCH UID "):
			say("* 4 EXISTS", "* SEARCH 3 1 2", tag+" OK done")
		case strings.HasPrefix(up, "UID FETCH ") && strings.Contains(up, "BODY.PEEK[]"):
			uid := strings.Fields(cmd)[2]
			body := "Subject: m" + uid + "\r\n\r\nx\r\n"
			say("* 1 FETCH (FLAGS (\\Seen))", "* 2 FETCH (UID "+uid+" BODY[] {"+strconv.Itoa(len(body))+"}")
			_, _ = io.WriteString(w, body)
			say(")", tag+" OK done")
		case strings.HasPrefix(up, "UID FETCH "):
			say(`* 1 FETCH (UID 1 FLAGS (\Seen) INTERNALDATE " 7-Feb-2024 10:11:12 +0100" RFC822.SIZE 20)`,
				`* 2 FETCH (UID 2 FLAGS (\Deleted) INTERNALDATE "08-Feb-2024 10:11:12 +0000" RFC822.SIZE 20)`,
				`* 3 FETCH (RFC822.SIZE 20 UID 3 FLAGS () INTERNALDATE "09-Feb-2024 10:11:12 +0000")`, tag+" OK done")
		case up == "LOGOUT":
			say("* BYE bye", tag+" OK done")
			return false
		default:
			say(tag + " BAD what")
		}
		return true
	})
	a := account()
	a.Password = pass
	src, err := New(a, o)
	if err != nil {
		t.Fatal(err)
	}
	folders, err := src.Folders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]migrate.Folder{}
	for _, f := range folders {
		got[f.ID] = f
	}
	if f := got["INBOX.Sent"]; f.Kind != migrate.KindSent || f.ParentID != "" || f.Name != "Sent" {
		t.Errorf("INBOX.Sent: %+v", f)
	}
	if f := got["INBOX.Spam"]; f.Kind != migrate.KindJunk {
		t.Errorf("INBOX.Spam: %+v", f)
	}
	if f := got["INBOX.Kunden&AOQ-"]; f.Name != "Kundenä" || f.ParentID != "" {
		t.Errorf("a name in modified UTF-7, sent as a literal: %+v", f)
	}
	if _, ok := got["INBOX.Empty"]; ok {
		t.Error("a folder that holds no messages and has none under it was kept")
	}
	page, err := src.Messages(context.Background(), got["INBOX"], "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 2 || !page.Done || page.Next != "5:3" {
		t.Fatalf("the page: %+v", page)
	}
	if m := page.Messages[0]; !m.Read || m.Size != 20 || !m.Received.Equal(time.Date(2024, 2, 7, 9, 11, 12, 0, time.UTC)) {
		t.Errorf("message 1: %+v", m)
	}
	rc, err := src.Open(context.Background(), got["INBOX"], page.Messages[1])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	if string(body) != "Subject: m3\r\n\r\nx\r\n" {
		t.Errorf("the body %q", body)
	}
	_ = src.Close()

	// The folder's UIDVALIDITY changed: the cursor of the old one lists it from the start.
	mu.Lock()
	validity = 6
	mu.Unlock()
	src, _ = New(a, o)
	defer src.Close()
	if _, err := src.Folders(context.Background()); err != nil {
		t.Fatal(err)
	}
	page, err = src.Messages(context.Background(), got["INBOX"], "5:3")
	if err != nil || len(page.Messages) != 2 || page.Next != "6:3" {
		t.Fatalf("after a new UIDVALIDITY: %+v, %v", page, err)
	}
	if _, err := src.Open(context.Background(), got["INBOX"], migrate.Message{ID: messageID("INBOX", 5, 3)}); err == nil {
		t.Error("a message of the old UIDVALIDITY was given")
	} else if p, ok := err.(migrate.Permanent); !ok || !p.Permanent() {
		t.Errorf("a message of the old UIDVALIDITY: %v, want a permanent error", err)
	}

	a.Password = "wrong"
	if err := Check(context.Background(), a, o); Reason(err) != ReasonSignInRefused {
		t.Errorf("a wrong password: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{`LOGIN "person@example.com" <` + pass + `>`, `LOGIN "person@example.com" <` + pass + `>`, `LOGIN "person@example.com" "wrong"`}
	if !slices.Equal(logins, want) {
		t.Errorf("the logins: %q, want %q (8-bit text as a literal, the rest quoted)", logins, want)
	}
}
