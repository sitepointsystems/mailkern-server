// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/linked"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
)

type checkAnswer struct{ IMAP, SMTP linked.Result }

func checkBody(host string) string {
	return `{"imap":{"host":"` + host + `","port":993,"username":"one@example.com","password":"mailkern-test-pw"},` +
		`"smtp":{"host":"` + host + `","port":465,"security":"tls","username":"one@example.com","password":"mailkern-test-pw"}}`
}

func reasonOf(r linked.Result) string {
	if r.Reason == nil {
		return ""
	}
	return *r.Reason
}

// A linked account on this installation is tested, and sent through, on its own listeners when its public address
// cannot be dialled (#1875); any other host still goes out, and the certificate has to be the public name's.
func TestTheOwnHostIsReachedOnItsListeners(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	certFile, keyFile, clientTLS := certFiles(t)
	env := map[string]string{
		envHostname: imapHost, envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCert: certFile, envTLSKey: keyFile,
		envSubmissionAddr: "127.0.0.1:0", envSubmissionsAddr: "127.0.0.1:0",
	}
	addrs := startIMAP(t, env)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	own := &ownHost{}
	for name, at := range map[string]string{"imaps": addrs.IMAPS, "submissions": addrs.Submissions, "submission": addrs.Submission} {
		a, err := net.ResolveTCPAddr("tcp", at)
		if err != nil {
			t.Fatal(err)
		}
		own.add(func(k string) string { return env[k] }, name, a, log)
	}
	// The guard stays on, and nothing outside can be dialled.
	o := imap.Options{RootCAs: clientTLS.RootCAs, Local: own.local, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no route")
	}}
	h := linked.Handler(testServiceToken, o, log)
	check := func(host string) (a checkAnswer) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, linked.CheckPath, strings.NewReader(checkBody(host)))
		req.Header.Set("Authorization", "Bearer "+testServiceToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return a
	}
	for _, host := range []string{imapHost, strings.ToUpper(imapHost)} {
		if a := check(host); a.IMAP.State != linked.StateOK || a.SMTP.State != linked.StateOK {
			t.Errorf("%s: imap %+v, smtp %+v", host, a.IMAP, a.SMTP)
		}
	}
	if a := check("mail.example.org"); a.IMAP.State != linked.StateUnreachable || a.SMTP.State != linked.StateUnreachable {
		t.Errorf("another host: imap %+v, smtp %+v", a.IMAP, a.SMTP)
	}
	starttls := linked.SMTPAccount{Host: imapHost, Port: 587, Security: linked.SecurityStartTLS, Username: "one@example.com", Password: "mailkern-test-pw"}
	if err := linked.SendSMTP(t.Context(), starttls, "one@example.com", []string{"two@example.com"}, []byte("Subject: own host\r\n\r\nHello.\r\n"), o); err != nil {
		t.Errorf("sending on 587: %v", err)
	}
}

// The daemon itself gives the check its listeners: with a certificate no public CA signed, the answer for its own host
// is certificate_refused, which only its own listener can cause (the name does not resolve).
func TestTheDaemonChecksItsOwnHostLocally(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	certFile, keyFile, _ := certFiles(t)
	addrs := startDaemon(t, map[string]string{
		envHostname: imapHost, envControlPlane: fakeControlPlane(t).URL, envServiceToken: testServiceToken, envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCert: certFile, envTLSKey: keyFile,
		envIMAPSAddr: "127.0.0.1:0", envSubmissionsAddr: "127.0.0.1:0",
	})
	c, err := textproto.Dial("tcp", addrs.SMTP) // startDaemon expects a session
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	req, _ := http.NewRequest(http.MethodPost, "http://"+addrs.Internal+linked.CheckPath, strings.NewReader(checkBody(imapHost)))
	req.Header.Set("Authorization", "Bearer "+testServiceToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var a checkAnswer
	if err := json.NewDecoder(resp.Body).Decode(&a); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %v", resp.StatusCode, err)
	}
	if reasonOf(a.IMAP) != linked.ReasonCertificateRefused || reasonOf(a.SMTP) != linked.ReasonCertificateRefused {
		t.Errorf("imap %+v %s, smtp %+v %s", a.IMAP, reasonOf(a.IMAP), a.SMTP, reasonOf(a.SMTP))
	}
}

// Only the exact public host and port of a listener is this server's own.
func TestOwnHostAddresses(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	env := map[string]string{envHostname: "Mail.example.com", envClientIMAPSPort: "1993", envClientSubmissionPort: "not a port"}
	getenv := func(k string) string { return env[k] }
	own := &ownHost{}
	own.add(getenv, "imap", &net.TCPAddr{IP: net.IPv6unspecified, Port: 143}, log)
	own.add(getenv, "imaps", &net.TCPAddr{IP: net.IPv6unspecified, Port: 993}, log)
	own.add(getenv, "submissions", &net.TCPAddr{IP: net.IPv4(192, 0, 2, 7), Port: 465}, log)
	own.add(getenv, "submission", &net.TCPAddr{IP: net.IPv6unspecified, Port: 587}, log)
	for addr, want := range map[string]string{
		"mail.example.com:1993": "127.0.0.1:993",
		"MAIL.example.com:465":  "192.0.2.7:465",
		"mail.example.com:993":  "", // published on 1993: 993 may be another mail server's
		"mail.example.com:143":  "",
		"mail.example.com:587":  "",
		"mail.example.com:8025": "",
		"mail.example.org:465":  "",
	} {
		if got := own.local(addr); got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
	delete(env, envHostname)
	none := &ownHost{}
	none.add(getenv, "imaps", &net.TCPAddr{Port: 993}, log)
	if len(none.listeners) != 0 {
		t.Errorf("without a host name: %v", none.listeners)
	}
}
