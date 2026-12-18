// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The pull of an account that signs in with Google (#1036): our own IMAP server behind a front that takes XOAUTH2
// only, as Gmail does, and ends every connection when the access token runs out.

// oauthFront stands before our IMAP server: it offers XOAUTH2 in place of PLAIN, takes the one token that is good now,
// and logs in behind itself with the password.
type oauthFront struct {
	back imap.Options
	addr string

	mu     sync.Mutex
	token  string
	logins []string // "good" or "refused", one a login
	conns  []net.Conn
}

func newOAuthFront(t *testing.T, gc gmailCert, back imap.Options, good string) *oauthFront {
	t.Helper()
	f := &oauthFront{back: back, token: good}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{gc.cert}})
	if err != nil {
		t.Fatal(err)
	}
	f.addr = ln.Addr().String()
	t.Cleanup(func() { _ = ln.Close(); f.renew("") })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

// renew makes token the good one and ends every connection, as Gmail does when the old one runs out.
func (f *oauthFront) renew(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = token
	for _, c := range f.conns {
		_ = c.Close()
	}
	f.conns = nil
}

func (f *oauthFront) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.logins)
}

// login is whether the initial response holds the good token.
func (f *oauthFront) login(ir string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.token != "" && ir == imap.XOAuth2(user, f.token) {
		f.logins = append(f.logins, "good")
		return true
	}
	f.logins = append(f.logins, "refused")
	return false
}

func (f *oauthFront) serve(client net.Conn) {
	defer client.Close()
	raw, err := f.back.Dial(context.Background(), "tcp", net.JoinHostPort(host, "993"))
	if err != nil {
		return
	}
	server := tls.Client(raw, &tls.Config{RootCAs: f.back.RootCAs, ServerName: host})
	defer server.Close()
	f.mu.Lock()
	f.conns = append(f.conns, client, server)
	f.mu.Unlock()
	go func() {
		defer client.Close()
		r := bufio.NewReader(server)
		for {
			line, err := r.ReadString('\n')
			if strings.Contains(line, "CAPABILITY ") {
				line = strings.ReplaceAll(line, "AUTH=PLAIN", "AUTH=XOAUTH2")
			}
			if _, werr := client.Write([]byte(line)); err != nil || werr != nil {
				return
			}
		}
	}()
	r := bufio.NewReader(client)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tag, cmd, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		if ir, ok := strings.CutPrefix(cmd, "AUTHENTICATE XOAUTH2"); ok {
			if ir = strings.TrimSpace(ir); ir == "" {
				_, _ = client.Write([]byte("+ \r\n"))
				if ir, err = r.ReadString('\n'); err != nil {
					return
				}
				ir = strings.TrimRight(ir, "\r\n")
			}
			if !f.login(ir) {
				_, _ = client.Write([]byte("+ " + googleChallenge + "\r\n"))
				if empty, err := r.ReadString('\n'); err != nil || strings.TrimRight(empty, "\r\n") != "" {
					return
				}
				_, _ = client.Write([]byte(tag + " NO [AUTHENTICATIONFAILED] Invalid credentials (Failure)\r\n"))
				continue
			}
			line = tag + ` LOGIN "` + user + `" "` + pass + "\"\r\n"
		}
		if _, err := server.Write([]byte(line)); err != nil {
			return
		}
	}
}

func (f *fakeControl) giveToken(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = token
}

func TestAGoogleAccountIsPulledWithItsAccessTokenAndGoesOnWithTheNextOne(t *testing.T) {
	t.Parallel()
	const first, second = "ya29.mailkern-test-first-token", "ya29.mailkern-test-second-token"
	other := newOtherServer(t)
	other.add(t, "INBOX", "first mail", "first@example.org", time.Now().UTC().Add(-time.Hour))
	gc := newGmailCert(t)
	front := newOAuthFront(t, gc, other.opts, first)
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	a := linkedAccount()
	a.Auth = AuthOAuth
	ctl := &fakeControl{accounts: []Account{a}, token: first}
	logs := &syncBuffer{}
	p, err := NewPuller(ctl, target, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	p.IMAP, p.IdleFor, p.PollEvery, p.BaseDelay = to(front.addr, gc.pool), 2*time.Second, time.Second, time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.Tick(ctx)
	eventually(t, "the first pull", func() bool { return subjects(t, target, linkedMB, "Inbox")["first mail"] == 1 })

	// the hour is over: Gmail ends the connection, and the pull goes on with a new token, the account not paused
	ctl.giveToken(second)
	front.renew(second)
	other.add(t, "INBOX", "second mail", "second@example.org", time.Now().UTC())
	eventually(t, "the mail after the token ran out", func() bool { return subjects(t, target, linkedMB, "Inbox")["second mail"] == 1 })
	if r := ctl.reported(); len(r) != 0 {
		t.Errorf("a token that ran out paused the account: %v", r)
	}
	if got := front.seen(); slices.Contains(got, "refused") {
		t.Errorf("an old token was used again: %v", got)
	}

	// Gmail refuses the token it is given: the control plane is told, never a silent stop
	front.renew("ya29.mailkern-test-another-token")
	eventually(t, "the report", func() bool { return len(ctl.reported()) > 0 })
	if r := ctl.reported(); !slices.Equal(r, []string{imap.ReasonSignInRefused}) {
		t.Errorf("reported %v, want sign_in_refused once", r)
	}
	cancel()
	p.Wait()
	if s := logs.String(); strings.Contains(s, first) || strings.Contains(s, second) {
		t.Errorf("a token is in the log: %s", s)
	}
}

func TestAnAccountWhoseSignInEndedHasNoWorker(t *testing.T) {
	t.Parallel()
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	a := linkedAccount()
	a.Auth = AuthOAuth
	ctl := &fakeControl{accounts: []Account{a}} // the control plane paused it (sign_in_again) and hands out nothing
	p := newPuller(t, ctl, target, imap.Options{})
	p.Tick(context.Background())
	p.Wait()
	if r := ctl.reported(); len(r) != 0 || ctl.asked != 1 {
		t.Errorf("reported %v after asking %d times", r, ctl.asked)
	}
}

func TestASecretIsNeverPrinted(t *testing.T) {
	t.Parallel()
	s := Secret{Password: pass, AccessToken: accessToken}
	logs := &syncBuffer{}
	slog.New(slog.NewJSONHandler(logs, nil)).Info("x", "secret", s)
	for _, text := range []string{fmt.Sprint(s), fmt.Sprintf("%+v %#v %s", s, s, s), logs.String()} {
		if strings.Contains(text, pass) || strings.Contains(text, accessToken) {
			t.Errorf("a secret is in %q", text)
		}
	}
}
