// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package server is Mailkern's mail server daemon, mk-mail (docs/MAILSERVER.md, section 1), as a library: the
// command in cmd/mk-mail only calls Main (#1427, S1), so another main package can build the same daemon.
//
// It serves its internal HTTP port with /healthz and SMTP receive (package smtpd). An accepted message is
// written to the inbound spool (package spool) and fsynced before the 250. With a mailbox file (package
// directory), a worker (package delivery) then copies it into each recipient's mailbox in the store (package
// store) and removes it from the spool. When the spool directory cannot be used, SMTP answers 451 4.3.0 and
// /healthz says the spool is unavailable; when the store cannot be used, mail waits in the spool.
//
// IMAP (package imapd) serves the same store: login, the folders, and reading, flagging and searching messages;
// copying, moving, expunging, appending and IDLE follow. Its listeners are off unless set, and they need SMTP on, the
// mailbox file or the control plane for the logins, and a certificate: a password is only taken over TLS.
// POP3 (package pop3d) serves each mailbox's INBOX from the same store, under the same conditions. JMAP (package
// jmapd) serves its session and API behind the proxy; its listener is off unless set and needs the logins too.
// CalDAV (package caldav) serves the calendars behind the proxy in the same way; an invitation in delivered mail is
// placed in the recipient's calendar, and one for another server goes out by mail. CardDAV (package carddav) serves
// the address books next to it, on a listener of its own.
//
//	mk-mail [serve]      run the daemon until SIGTERM or SIGINT
//	mk-mail healthcheck   exit 0 when the daemon's /healthz answers ok (the container's health check)
//	mk-mail version       print the version
//
// On port 25, SPF (package spf) is checked at MAIL FROM, DKIM signatures (package dkim) as the message arrives
// and DMARC (package dmarc) at the end of DATA, all with the system's resolver; the results are written into
// Authentication-Results (and SPF's into Received-SPF). A DMARC fail under the From domain's reject policy is
// refused with 550 5.7.1, and a message without one readable From field with 554 5.6.0; nothing else is refused
// on these checks yet.
//
// Settings, a flag first and then the environment:
//
//	-internal-addr, MK_MAIL_INTERNAL_ADDR  the internal HTTP address, default ":8025"; for the container
//	                                       network only, never published
//	-smtp-addr, MK_MAIL_SMTP_ADDR          the SMTP address, default ":25"; "off" turns SMTP off. No host
//	                                       port is published for it yet.
//	MK_MAIL_HOSTNAME                       our name in SMTP, default the host's name
//	MK_MAIL_MAILBOXES                      the mailbox file (package directory): addresses, store ids and
//	                                       password hashes. Its domains are the local ones, its addresses are
//	                                       accepted, others in its domains get 550 5.1.1, and mail is delivered
//	                                       into the store. Until the control plane's lookup (work item #417).
//	MK_MAIL_CONTROL_PLANE_URL              instead of a mailbox file: the PHP control plane's internal API
//	                                       (package controlplane), such as http://web:8081, with the service
//	                                       token in MAILSERVER_SERVICE_TOKEN. Its mail domains are the local ones
//	                                       and its mailboxes are delivered to. Not both.
//	MK_MAIL_M365_CLIENT_ID                 with the control plane: the application (client) id of the app registered
//	                                       in Microsoft Entra for imports from Microsoft 365 (M8.5), a public client
//	                                       with the delegated permissions Mail.Read and offline_access, and
//	                                       Contacts.Read for an import that brings the contacts,
//	                                       Calendars.Read for one that brings the calendars and
//	                                       ShortNotes.Read for one that brings the notes; used for a
//	                                       sign-in or an import that names no app of its own (#1094); default none
//	MK_MAIL_M365_TENANT                    the Entra tenant's id or domain that app is registered in; required for
//	                                       a single-tenant app, which Microsoft refuses at organizations; default
//	                                       organizations (any work or school account), for a multitenant app only
//	MK_MAIL_LINKED_MAX_SYNCED              with the control plane: the linked accounts synced at once, all mailboxes
//	                                       together (#2240), one IMAP connection each; default 500, 1 to 10000. The
//	                                       active ones past it wait for a place, which is logged and shown on the
//	                                       platform's Linked accounts page
//	MK_MAIL_STORE_DIR                     the mail store's root, default /var/lib/mailkern-mail
//	MK_MAIL_SEARCH_MEMORY                  the memory for the open word indexes of the mailboxes, in bytes, default
//	                                       256 MiB, 16 MiB to 64 GiB; those used longest ago are dropped from
//	                                       memory and read again when needed (docs/SEARCH-INDEX.md, 4.9)
//	MK_MAIL_SMTP_DOMAINS                   without a mailbox file: the domains we take mail for, separated by
//	                                       commas, any local part accepted and kept in the spool; with neither,
//	                                       every recipient gets 451 4.3.0
//	MK_MAIL_SPOOL_DIR                      the inbound spool, default /var/lib/mailkern-mail/spool/inbound
//	MK_MAIL_SPOOL_MAX_BYTES                the spool's cap in bytes, default 1 GiB, at most 64 GiB
//	MK_MAIL_SPOOL_MAX_FILES                the spool's cap in messages, default 10000, at most 1000000
//	MK_MAIL_SPOOL_AGE_ALARM                the age above which entries are reported, default 15m, at most 24h
//	MK_MAIL_OUTBOUND_SPOOL_DIR             with the control plane: where a mailbox's mail for other domains waits
//	                                       while the control plane does not answer (#1553), default "outbound" next
//	                                       to the inbound spool; "off" keeps none (a 451 then, as before).
//	                                       /healthz shows it under spool.outbound
//	MK_MAIL_SCAN_ADDR                      the virus scanner, ClamAV's clamd (package scan, docs/VIRUS-SCANNING.md):
//	                                       tcp://host:port or unix:///path; default none, nothing is scanned. Mail
//	                                       received on port 25 is scanned when a recipient's tenant has scanning on.
//	                                       /healthz shows the scanner's state under virus_scanning
//	MK_MAIL_SCAN_TIMEOUT                   one scan, the wait for a free slot included, default 60s, 5s to 300s
//	MK_MAIL_SCAN_MAX_BYTES                 the largest message scanned, default 25 MiB (the message size limit), at
//	                                       most 50 MiB
//	MK_MAIL_SCAN_CONCURRENCY               scans at once, default 4, at most 32
//	MK_MAIL_LOG_DIR                        the log's files (package logfile), default <store>/spool/log: the lines of
//	                                       standard error, kept over a redeploy for 14 days and at most 256 MiB;
//	                                       "off" keeps none. A directory that cannot be used does not stop the daemon
//	MK_MAIL_TRACE_DIR                      the mail trace's journal, default /var/lib/mailkern-mail/spool/trace;
//	                                       "off" records no trace. A directory that cannot be used does not
//	                                       stop the daemon: it runs without a trace and /healthz says so.
//	                                       With the control plane, closed segments are posted to it and removed
//	                                       (package traceship); /healthz shows that under trace.shipping
//	MK_MAIL_REPORTS_IN_DIR                 DMARC and TLS reports read from delivered mail (package reportin, M6.5),
//	                                       waiting for the control plane; default <store>/spool/reports-in, "off"
//	                                       reads none. /healthz shows them under delivery.reports_in
//	MK_MAIL_IMAP_ADDR                      IMAP with STARTTLS (port 143), such as ":143"; default off. LOGIN
//	                                       and AUTHENTICATE PLAIN only after STARTTLS (LOGINDISABLED before).
//	MK_MAIL_IMAPS_ADDR                     IMAP over implicit TLS (port 993), such as ":993"; default off
//	MK_MAIL_POP3_ADDR                      POP3 with STLS (port 110), such as ":110"; default off. USER and PASS
//	                                       only after STLS.
//	MK_MAIL_POP3S_ADDR                     POP3 over implicit TLS (port 995), such as ":995"; default off
//	MK_MAIL_JMAP_ADDR                      JMAP over plain HTTP for the proxy, which ends TLS on 443 and routes
//	                                       /.well-known/jmap and /jmap/ here, such as ":8443"; default off.
//	                                       Credentials only with X-Forwarded-Proto: https.
//	MK_MAIL_JMAP_URL                       optional: the https origin JMAP clients use, for the session's URLs
//	MK_MAIL_PUSH_VAPID_PRIVATE_KEY         optional: the VAPID private key (base64url, from mk-admin vapid-keys)
//	                                       that turns on JMAP push subscriptions with web push for browsers
//	                                       (#689); without it clients use the event source. A secret: keep it
//	                                       with the other secrets of the deployment. Changing it ends every
//	                                       browser's subscription (the browsers subscribe again).
//	MK_MAIL_PUSH_VAPID_SUBJECT             with the key: a mailto: address or https: URL the push services can
//	                                       reach the operator at
//	MK_MAIL_CALDAV_ADDR                    CalDAV over plain HTTP for the proxy, which ends TLS on 443 and routes
//	                                       /.well-known/caldav and /dav/ here, such as ":8444"; default off. Needs
//	                                       SMTP on and the logins; invitations go out by the submission path and
//	                                       come in from the delivery (M7.5c). Credentials only with
//	                                       X-Forwarded-Proto: https.
//	MK_MAIL_CALDAV_DIR                     the calendars, default <store>/calendars
//	MK_MAIL_CARDDAV_ADDR                   CardDAV over plain HTTP for the proxy, which routes /.well-known/carddav
//	                                       and /dav/addressbooks/ here (the rest of /dav/ to CalDAV), such as
//	                                       ":8445"; default off. Needs CalDAV on: one principal for both, whose
//	                                       addressbook-home-set names the address books, and CalDAV's logins
//	                                       (protocol "caldav"). Credentials only with X-Forwarded-Proto: https.
//	MK_MAIL_CARDDAV_DIR                    the address books, default <store>/contacts; with CalDAV on, the
//	                                       control plane reads them (and the calendars) on the internal port
//	MK_MAIL_SUBMISSION_ADDR                submission with STARTTLS (port 587), such as ":587"; default off.
//	                                       AUTH PLAIN and LOGIN only after STARTTLS, and before MAIL.
//	MK_MAIL_SUBMISSIONS_ADDR               submission over implicit TLS (port 465), such as ":465"; default off.
//	                                       With the control plane, mail for other domains is signed and handed
//	                                       to its sending path (package relay); with a mailbox file it is refused.
//	MK_MAIL_TLS_CERT_FILE, MK_MAIL_TLS_KEY_FILE
//	                                       the certificate chain and its key, PEM, for STARTTLS on port 25 (offered,
//	                                       never required), IMAP, POP3 and submission; required when one of the
//	                                       last three is on and ACME is off. TLS 1.2 at least. The start line's
//	                                       smtp_starttls says whether port 25 offers STARTTLS.
//	MK_MAIL_TLS_CERT_PEM, MK_MAIL_TLS_KEY_PEM
//	                                       instead of the files (#663): the chain and its key as PEM text, with
//	                                       real newlines or \n between lines, at most 64 KiB each; the files win
//	                                       when both are set. The start line's tls_source says which is used.
//	MK_MAIL_ACME_DIRECTORY_URL             the ACME CA's directory (https), default off. With it, the daemon gets
//	                                       its own certificate (package acme) for SMTP STARTTLS, IMAP, POP3 and
//	                                       submission, renews it, and answers HTTP-01 on the internal port; not
//	                                       with the TLS files above
//	MK_MAIL_ACME_NAMES                     the mail host names, commas between; required with ACME
//	MK_MAIL_ACME_AGREE_TERMS               yes: the account agrees to the CA's terms of service; required with ACME
//	MK_MAIL_ACME_CONTACT                   optional, up to two mailto: addresses, commas between
//	MK_MAIL_ACME_DIR                       the account key and certificate, default /var/lib/mailkern-mail/acme
package server

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/backupstatus"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/davauth"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/delivery"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/directory"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsbl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/domainicons"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/erasure"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/health"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/imapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/linked"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/logfile"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/pop3d"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/quarantine"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/rdns"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/relay"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/reportin"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/reports"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/retention"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spf"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceship"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/training"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/version"
)

const (
	defaultInternalAddr = ":8025"
	envInternalAddr     = "MK_MAIL_INTERNAL_ADDR"
	defaultSMTPAddr     = ":25"
	envSMTPAddr         = "MK_MAIL_SMTP_ADDR"
	envHostname         = "MK_MAIL_HOSTNAME"
	envSMTPDomains      = "MK_MAIL_SMTP_DOMAINS"
	envSpoolDir         = "MK_MAIL_SPOOL_DIR"
	envSpoolMaxBytes    = "MK_MAIL_SPOOL_MAX_BYTES"
	envSpoolMaxFiles    = "MK_MAIL_SPOOL_MAX_FILES"
	envSpoolAgeAlarm    = "MK_MAIL_SPOOL_AGE_ALARM"
	envTraceDir         = "MK_MAIL_TRACE_DIR"
	envLogDir           = "MK_MAIL_LOG_DIR"
	envMailboxes        = "MK_MAIL_MAILBOXES"
	envStoreDir         = "MK_MAIL_STORE_DIR"
	envControlPlane     = "MK_MAIL_CONTROL_PLANE_URL"
	envServiceToken     = "MAILSERVER_SERVICE_TOKEN"
	envReportsInDir     = "MK_MAIL_REPORTS_IN_DIR"
	envSearchMemory     = "MK_MAIL_SEARCH_MEMORY"
	envRDNSPolicy       = "MK_MAIL_RDNS_POLICY"
	envDNSBL            = "MK_MAIL_DNSBL"
	envDNSBLResolver    = "MK_MAIL_DNSBL_RESOLVER"
	off                 = "off"
)

// receivingDNS answers the checks on port 25, SPF (package spf), the DKIM key lookups (package dkim) and the
// DMARC tree walk (package dmarc): the
// system's resolver, through the Go resolver and /etc/resolv.conf. The tests set a fixed zone, so they never ask
// the internet.
var receivingDNS dnsq.Resolver = dnsq.NewSystem(0)

// maxConnectLookups is the most connect-time lookups (reverse DNS, #1554) in flight at once; past it a connection's
// checks are temperror and counted in /healthz dnscheck.skipped.
const maxConnectLookups = 200

// spoolConfig reads the spool's settings from the environment; Validate holds them to their ceilings.
func spoolConfig(getenv func(string) string, maxMessageSize int64) (spool.Config, error) {
	cfg := spool.DefaultConfig(setting("", getenv(envSpoolDir), spool.DefaultDir), maxMessageSize)
	if v := getenv(envSpoolMaxBytes); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return cfg, fmt.Errorf("%s: %w", envSpoolMaxBytes, err)
		}
		cfg.MaxBytes = n
	}
	if v := getenv(envSpoolMaxFiles); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return cfg, fmt.Errorf("%s: %w", envSpoolMaxFiles, err)
		}
		cfg.MaxFiles = n
	}
	if v := getenv(envSpoolAgeAlarm); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return cfg, fmt.Errorf("%s: %w", envSpoolAgeAlarm, err)
		}
		cfg.AgeAlarm = d
	}
	return cfg, cfg.Validate()
}

// searchIndexer makes the indexer of the mailboxes' word indexes, with its memory budget from the environment.
func searchIndexer(getenv func(string) string, st *store.Store, log *slog.Logger) (*store.Indexer, error) {
	memory := store.DefaultSearchMemory
	if v := getenv(envSearchMemory); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", envSearchMemory, err)
		}
		memory = n
	}
	ix, err := store.NewIndexer(st, memory, log)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", envSearchMemory, err)
	}
	return ix, nil
}

// openLog makes the daemon's log: JSON lines on standard error, and the same lines in files on the mail volume, which
// a redeploy leaves alone (package logfile, #2621). A path in the setting that is not valid is an error; a directory
// that cannot be used is not: the log is then on standard error alone, and says so.
func openLog(getenv func(string) string, stderr io.Writer) (*slog.Logger, func(), error) {
	plain := slog.New(slog.NewJSONHandler(stderr, nil))
	dir := setting("", getenv(envLogDir), filepath.Join(setting("", getenv(envStoreDir), store.DefaultRoot), "spool", "log"))
	if dir == off {
		return plain, func() {}, nil
	}
	cfg := logfile.DefaultConfig(dir)
	if err := cfg.Validate(); err != nil && getenv(envLogDir) != "" {
		return plain, nil, fmt.Errorf("%s: %w", envLogDir, err)
	}
	cfg.Failed = func(err error) {
		plain.Error("the log file cannot be written; it is tried again every minute", "dir", dir, "error", err.Error())
	}
	files, err := logfile.Open(cfg)
	if err != nil {
		plain.Error("the log directory is unavailable; the log is on standard error alone", "dir", dir, "error", err.Error())
		return plain, func() {}, nil
	}
	return slog.New(slog.NewJSONHandler(logTo{stderr, files}, nil)), func() { _ = files.Close() }, nil
}

// logTo writes a line to standard error and to the files; what standard error answers does not keep it from them.
type logTo struct {
	stderr io.Writer
	files  *logfile.Writer
}

func (l logTo) Write(p []byte) (int, error) {
	_, _ = l.files.Write(p)
	return l.stderr.Write(p)
}

// openTrace opens the trace journal (M1.12). A path that is not valid stops the daemon; a directory that cannot
// be used does not: there is then no journal, and the status says why.
func openTrace(getenv func(string) string, log *slog.Logger) (*trace.Journal, func() any, error) {
	dir := setting("", getenv(envTraceDir), trace.DefaultDir)
	if dir == off {
		return nil, nil, nil
	}
	cfg := trace.DefaultConfig(dir)
	if err := cfg.Validate(); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", envTraceDir, err)
	}
	j, err := trace.Open(cfg, log)
	if err != nil {
		log.Error("the trace journal is unavailable; mail goes on without a trace", "dir", dir, "error", err.Error())
		status := unavailable{State: "unavailable", Error: err.Error()}
		return nil, func() any { return status }, nil
	}
	return j, func() any { return j.Status() }, nil
}

// Main is the whole mk-mail command: it runs Run on the process's arguments and environment, with the extensions
// registered in the binary (ext.Register), until SIGTERM or SIGINT, and exits with its code. A distribution's main
// package imports its extensions and calls only this.
func Main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	code := Run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr, ext.Registered()...)
	stop()
	os.Exit(code)
}

// Run is the mk-mail command without the process (#1427, S1): args are the command line after the program's
// name ("serve", "healthcheck" or "version", then the flags), getenv reads the settings, and the daemon runs until
// ctx ends. It returns the exit code: 0, 1 when the daemon failed, 2 for a command line that is not valid. The
// daemon starts the extensions given (#1427, S2; package ext), and no others.
func Run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, extensions ...ext.Extension) int {
	return run(ctx, args, getenv, stdout, stderr, nil, extensions...)
}

// listening is what serve reports once its listeners are open; a mail listener that is off is empty.
type listening struct {
	Internal, SMTP, IMAP, IMAPS, POP3, POP3S, Submission, Submissions, JMAP, CalDAV, CardDAV string
}

// run is main without the process: it returns the exit code. ready, when not nil, receives the addresses the
// daemon listens on (tests use port 0). exts are the extensions serve starts.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, ready chan<- listening, exts ...ext.Extension) int {
	command := "serve"
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		command, args = args[0], args[1:]
	}

	flags := flag.NewFlagSet("mk-mail "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	addr := flags.String("internal-addr", "", "internal HTTP address (default "+defaultInternalAddr+", or "+envInternalAddr+")")
	smtpAddr := flags.String("smtp-addr", "", "SMTP address, or off (default "+defaultSMTPAddr+", or "+envSMTPAddr+")")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "mk-mail %s: unexpected argument %q\n", command, flags.Arg(0))
		return 2
	}
	internal := setting(*addr, getenv(envInternalAddr), defaultInternalAddr)
	host, port, err := net.SplitHostPort(internal)
	if err != nil {
		fmt.Fprintf(stderr, "mk-mail: the internal address %q is not host:port: %v\n", internal, err)
		return 2
	}

	switch command {
	case "serve":
		smtp := setting(*smtpAddr, getenv(envSMTPAddr), defaultSMTPAddr)
		if smtp != off {
			if _, _, err := net.SplitHostPort(smtp); err != nil {
				fmt.Fprintf(stderr, "mk-mail: the SMTP address %q is not host:port or off: %v\n", smtp, err)
				return 2
			}
		}
		return serve(ctx, internal, smtp, getenv, stderr, ready, exts)
	case "healthcheck":
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		if err := health.Probe(ctx, net.JoinHostPort(host, port)); err != nil {
			fmt.Fprintf(stderr, "mk-mail healthcheck: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, "ok")
		return 0
	case "version":
		fmt.Fprintln(stdout, "mk-mail", version.String())
		return 0
	default:
		fmt.Fprintf(stderr, "mk-mail: unknown command %q (serve, healthcheck, version)\n", command)
		return 2
	}
}

// setting is the first of flag, env and fallback that is not empty.
func setting(flag, env, fallback string) string {
	if flag != "" {
		return flag
	}
	if env != "" {
		return env
	}
	return fallback
}

// unavailable is the delivery's status when the store cannot be opened.
type unavailable struct {
	State string `json:"state"`
	Error string `json:"error"`
}

// shippedTrace is /healthz's trace with the control plane: the journal's counters and, under shipping, the
// shipper's.
type shippedTrace struct {
	trace.Status
	Shipping traceship.Status `json:"shipping"`
}

// mailSetup is what the mailbox settings give: SMTP's recipients, the delivery and its status, the store (nil
// when it cannot be opened) and the logins for IMAP.
type mailSetup struct {
	recipients smtpd.Recipients
	status     func() any
	agent      *delivery.Agent
	store      *store.Store
	indexer    *store.Indexer // the mailboxes' word indexes; nil without a store
	logins     imapd.Authenticator
	submit     smtpd.Authenticator   // the same accounts, for submission (protocol "smtp")
	pop3       pop3d.Authenticator   // the same accounts, for POP3 (protocol "pop3")
	jmap       jmapd.Authenticator   // the same accounts, for JMAP (protocol "jmap")
	web        jmapd.WebSessions     // the browser sign-in on the JMAP host (#687); only with the control plane
	linked     jmapd.LinkedAccounts  // the linked accounts over the mailbox's session (#1060); only with the control plane
	ai         jmapd.AI              // AI assist over the mailbox's session (#1467); only with the control plane
	copyRules  jmapd.CopyRules       // the calendar copy rules over the mailbox's session (#1144 S2); only with the control plane
	settings   jmapd.MailboxSettings // the settings document over the mailbox's session (#2236); only with the control plane
	dav        davauth.Checker       // the same accounts, for CalDAV
	calDir     caldav.Directory      // the calendar users: the same map of mailboxes as SMTP's
	outbound   smtpd.Outbound        // submission's recipients on other domains; only with the control plane (M2.3)
	reports    *reports.Poller       // delivery reports for mailbox senders; only with the control plane (M2.5)
	traceSink  traceship.Sink        // where the trace journal's segments go; only with the control plane (M1.13)
	held       http.Handler          // the quarantine API on the internal port; only with the control plane (M1.11 part 3)
	reportsIn  *reportin.Shipper     // DMARC and TLS reports read from delivered mail (M6.5); nil when off
	resolver   delivery.Resolver     // the mailbox of an address: JMAP checks a mail rule's redirects with it (#835)
	principals acl.Directory         // shared mailboxes and delegation (M8.2): the mailbox file, or the control plane (M8.2b)
	retention  *retention.Service    // retention policies and litigation hold (M8.3); only with the control plane
	signIn     http.Handler          // the import calls on the internal port (M8.5: Microsoft 365 sign-in, IMAP check); only with the control plane
	imports    *migrate.Runner       // the imports from Microsoft 365 and over IMAP (M8.5); nil without a store
	pull       *linked.Puller        // the linked accounts' pull (#1032); only with the control plane and a store
	own        *ownHost              // the own listeners linked accounts on this installation use (#1875); only with the control plane
	icons      *domainicons.Runner   // the domain icon lookups at logo.dev (#1480); only with the control plane and a store
	client     *controlplane.Client  // the control plane, for the extensions' logins and directory (#1427 S2); nil without it
	// ownAddresses are the addresses of the mailbox a recipient delivers into, its own first (#2509)
	ownAddresses func(recipient string) ([]string, bool)
}

// withReportsIn is the delivery's status with the reports read from it.
type withReportsIn struct {
	delivery.Status
	ReportsIn reportin.Status `json:"reports_in"`
}

// mailboxes loads the mailbox file and opens the store. A bad mailbox file or store path stops the daemon; a
// store that cannot be opened does not: mail is then still accepted into the spool, waits there, and /healthz
// says why. With a store, RCPT also checks the quota (452 4.2.2 for a full mailbox).
func mailboxes(path string, getenv func(string) string, inbound *spool.Spool, hostname string, log *slog.Logger) (mailSetup, error) {
	if getenv(envSMTPDomains) != "" || getenv(envControlPlane) != "" {
		return mailSetup{}, fmt.Errorf("set one of %s, %s and %s: with a mailbox file its domains are the local ones", envMailboxes, envControlPlane, envSMTPDomains)
	}
	dir, err := directory.Load(path)
	if err != nil {
		return mailSetup{}, err
	}
	log.Info("mailbox file loaded", "mailboxes", dir.Len(), "domains", len(dir.Domains()))
	ms, err := deliverTo(dir, dir, fileLogins{dir}, nil, getenv, inbound, hostname, log)
	ms.submit = fileSubmitLogins{dir}
	ms.pop3 = filePOP3Logins{dir}
	ms.jmap = fileJMAPLogins{dir}
	ms.dav = fileDAVLogins{dir}
	ms.calDir = calDirectory{dir}
	ms.ownAddresses = dir.OwnAddresses
	ms.principals = dir
	return ms, err
}

// controlPlane makes the control plane's client the map of mailboxes. The token is read from the environment and
// never logged.
func controlPlane(baseURL string, getenv func(string) string, inbound *spool.Spool, hostname string, log *slog.Logger) (mailSetup, error) {
	if getenv(envSMTPDomains) != "" {
		return mailSetup{}, fmt.Errorf("set %s or %s, not both: with the control plane its domains are the local ones", envControlPlane, envSMTPDomains)
	}
	client, err := controlplane.New(controlplane.Config{BaseURL: baseURL, Token: getenv(envServiceToken)})
	if err != nil {
		return mailSetup{}, fmt.Errorf("%s, %s: %w", envControlPlane, envServiceToken, err)
	}
	log.Info("mailboxes from the control plane", "url", baseURL)
	dir := controlplane.NewDirectory(client)
	ms, err := deliverTo(dir, dir, controlPlaneLogins{client}, client, getenv, inbound, hostname, log)
	ms.submit = controlPlaneSubmitLogins{client}
	ms.pop3 = controlPlanePOP3Logins{client}
	ms.jmap = controlPlaneJMAPLogins{client}
	ms.web = controlPlaneWebSessions{client}
	linkedAccounts := controlPlaneLinkedAccounts{client: client}
	ms.linked = linkedAccounts
	ms.ai = controlPlaneAI{client}
	ms.copyRules = controlPlaneCopyRules{client}
	ms.settings = controlPlaneSettings{client}
	ms.dav = controlPlaneDAVLogins{client}
	ms.calDir = calDirectory{dir}
	ms.ownAddresses = dir.OwnAddresses
	ms.client = client
	ms.traceSink = client
	ms.principals = controlplane.NewPrincipalDirectory(client)
	var held quarantine.Store // a nil *store.Store would be a non-nil interface
	if ms.store != nil {
		held = ms.store
	}
	ms.held = quarantine.Handler(held, getenv(envServiceToken), log)
	// Retention policies and litigation hold (M8.3): the store asks the service whether a mailbox is on hold before
	// anything is removed from it, so it is set before the store is used.
	if ms.store != nil {
		svc, rerr := retention.New(ms.store, controlplane.RetentionSource{Client: client}, log)
		if rerr != nil {
			return ms, rerr
		}
		ms.store.SetHolds(svc)
		ms.retention = svc
	}
	if err != nil {
		return ms, err
	}
	// Imports (M8.5): the sign-in and check calls for the control plane, and the runner that writes into the store.
	// The linked accounts connect to this installation's own listeners for its own host (#1875); serve fills them in.
	ms.own = &ownHost{}
	linkedOpts := imap.Options{Local: ms.own.local}
	if ms.signIn, ms.imports, err = openImports(getenv, client, ms.store, linkedOpts, log); err != nil {
		return ms, err
	}
	// The linked accounts' pull (#1032): their mail into their own store mailboxes, served over the owner's JMAP.
	if ms.pull, err = openLinkedPull(getenv, client, ms.store, dir, linkedOpts, log); err != nil {
		return ms, err
	}
	if ms.pull != nil {
		linkedAccounts.changed = ms.pull.Refresh
		ms.linked = linkedAccounts
		ms.retention.BeforeRemoval(ms.pull.BeforeRemoval)                    // what retention removes from a copy stays at the other server
		ms.store.SetHolds(linked.Holds{Pull: ms.pull, Others: ms.retention}) // a copy is on hold with the mailbox it belongs to
		ms.signIn = linked.RemovalHandler(ms.signIn, ms.pull, getenv(envServiceToken), log)
		ms.signIn = linked.ProgressHandler(ms.signIn, ms.pull, getenv(envServiceToken), log) // how far each copy has got (#1155, S4)
		ms.signIn = linked.StatusHandler(ms.signIn, ms.pull, getenv(envServiceToken), log)   // how many are synced and how many wait (#2240)
	}
	// The domain icon lookups (#1480): only for the tenants that turned them on with their own logo.dev key.
	if ms.store != nil {
		if ms.icons, err = domainicons.NewRunner(controlplane.NewDomainIconControl(client), ms.store, nil, domainicons.NewClient(), log); err != nil {
			return ms, err
		}
	}
	// Submitted mail for other domains goes to the control plane's sending path, signed with the domain's keys.
	if ms.outbound, err = relay.New(hostname, client, log); err != nil {
		return ms, err
	}
	// Delivery reports for what the mailboxes sent come back into their Inboxes through the inbound spool.
	ms.reports, err = reports.New(client, inbound, hostname, log)
	return ms, err
}

// deliverTo opens the store and starts the delivery for a map of mailboxes. reports is where the reports read from
// delivered mail go (the control plane); nil keeps them in their queue.
func deliverTo(dir delivery.Directory, quotas store.QuotaSource, logins imapd.Authenticator, reports reportin.Sink, getenv func(string) string, inbound *spool.Spool, hostname string, log *slog.Logger) (mailSetup, error) {
	root := setting("", getenv(envStoreDir), store.DefaultRoot)
	if _, err := store.Path(root, store.Loc{Kind: store.KindTmpDir}); err != nil {
		return mailSetup{}, fmt.Errorf("%s: %w", envStoreDir, err)
	}
	st, err := store.New(root, log)
	if err != nil {
		log.Error("mail store unavailable; accepted mail stays in the spool", "root", root, "error", err.Error())
		status := unavailable{State: "unavailable", Error: err.Error()}
		return mailSetup{recipients: dir, status: func() any { return status }, logins: logins}, nil
	}
	st.SetQuotas(quotas)
	// #1550: each tenant's storage counter, counted in the background; until a tenant is counted its cap is not
	// enforced (mailbox quotas still are)
	go func() {
		started := time.Now()
		if err := st.CountTenants(); err != nil {
			log.Warn("the tenants' mail storage was not counted; their caps are not enforced until a restart", "error", err.Error())
			return
		}
		log.Info("the tenants' mail storage is counted", "seconds", time.Since(started).Seconds())
	}()
	indexer, err := searchIndexer(getenv, st, log)
	if err != nil {
		return mailSetup{}, err
	}
	agent, err := delivery.New(inbound, st, dir, hostname, log)
	if err != nil {
		return mailSetup{}, err
	}
	ms := mailSetup{recipients: delivery.NewRecipients(dir, st), status: func() any { return agent.Status() }, agent: agent, store: st, indexer: indexer, logins: logins, resolver: dir}
	// DMARC and TLS reports in delivered mail (M6.5): a queue that cannot be used reads none, and the mail goes on
	if qdir := setting("", getenv(envReportsInDir), filepath.Join(root, "spool", "reports-in")); qdir != off {
		q, err := reportin.OpenQueue(qdir)
		if err != nil {
			log.Error("the reports queue is unavailable; reports are not read", "dir", qdir, "error", err.Error())
			return ms, nil
		}
		if ms.reportsIn, err = reportin.NewShipper(q, reports, log); err != nil {
			return mailSetup{}, err
		}
		agent.SetReports(ms.reportsIn)
		ms.status = func() any { return withReportsIn{Status: agent.Status(), ReportsIn: ms.reportsIn.Status()} }
	}
	return ms, nil
}

func serve(ctx context.Context, internalAddr, smtpAddr string, getenv func(string) string, stderr io.Writer, ready chan<- listening, exts []ext.Extension) int {
	log, closeLog, err := openLog(getenv, stderr)
	if err != nil {
		log.Error("the log directory is not valid", "error", err.Error())
		return 1
	}
	defer closeLog()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	knowProtocols(exts)
	knowLegacy(exts, log)

	var smtpServer *smtpd.Server
	var smtpLn net.Listener
	var spoolStatus, deliveryStatus, dnscheckStatus, dnsblStatus func() any
	var agent *delivery.Agent
	var mail mailSetup
	var smtpRecipients smtpd.Recipients // SMTP's, for submission too
	var smtpSpool smtpd.Deliverer
	var outSpool *spool.Outbound
	var outSpooler *relay.Spooler
	var fwd *forwards
	listeners := []string{}
	hostname := getenv(envHostname)
	if hostname == "" {
		hostname, _ = os.Hostname()
	}
	certs, responder, err := openCertificates(getenv, log)
	if err != nil {
		log.Error("the ACME settings are not valid", "error", err.Error())
		return 1
	}
	journal, traceStatus, err := openTrace(getenv, log)
	if err != nil {
		log.Error("the trace settings are not valid", "error", err.Error())
		return 1
	}
	scanner, err := openScanner(getenv)
	if err != nil {
		log.Error("the virus scanner's settings are not valid", "error", err.Error())
		return 1
	}
	if smtpAddr != off {
		smtpCfg := smtpd.DefaultConfig(hostname)
		switch {
		case certs != nil:
			// STARTTLS on port 25 with the ACME certificate, offered only once there is one.
			smtpCfg.TLS, smtpCfg.TLSReady = certs.TLSConfig(), certs.Ready
		case tlsSource(getenv, false) != tlsSourceNone:
			// STARTTLS on port 25 with the certificate from the files or the PEM text (#682), the one IMAP, POP3
			// and submission use. TLS is offered, never required: a sender without it still delivers.
			tlsCfg, err := loadTLS(getenv, "SMTP", nil)
			if err != nil {
				log.Error("the SMTP TLS settings are not valid", "error", err.Error())
				return 1
			}
			smtpCfg.TLS = tlsCfg
		}
		if err := smtpCfg.Validate(); err != nil {
			log.Error("the SMTP settings are not valid", "error", err.Error())
			return 1
		}
		spoolCfg, err := spoolConfig(getenv, smtpCfg.MaxMessageSize)
		if err != nil {
			log.Error("the spool settings are not valid", "error", err.Error())
			return 1
		}
		// A spool directory that cannot be used does not stop the daemon: SMTP then answers 451 4.3.0, never
		// 250, and /healthz says so.
		inbound, err := spool.New(spoolCfg, log)
		if err != nil {
			log.Error("the spool settings are not valid", "error", err.Error())
			return 1
		}
		spoolStatus = func() any { return inbound.Status() }
		var recipients smtpd.Recipients = smtpd.NewLocalDomains(strings.Split(getenv(envSMTPDomains), ","))
		var ms mailSetup
		switch path, cp := getenv(envMailboxes), getenv(envControlPlane); {
		case path != "":
			ms, err = mailboxes(path, getenv, inbound, hostname, log)
		case cp != "":
			ms, err = controlPlane(cp, getenv, inbound, hostname, log)
		}
		if err != nil {
			log.Error("the mailbox settings are not valid", "error", err.Error())
			return 1
		}
		if ms.recipients != nil {
			recipients, deliveryStatus, agent = ms.recipients, ms.status, ms.agent
		}
		mail = ms
		srv, err := smtpd.New(smtpCfg, recipients, inbound, log)
		if err != nil {
			log.Error("the SMTP settings are not valid", "error", err.Error())
			return 1
		}
		srv.SetSPF(spf.Checker{DNS: receivingDNS})
		srv.SetDKIM(smtpd.DKIMWithDNS{DNS: receivingDNS})
		srv.SetDMARC(dmarc.Checker{DNS: receivingDNS})
		// The connect-time checks (#1554): reverse DNS at accept, beside the session, with at most
		// maxConnectLookups lookups in flight.
		rdnsPolicy, err := smtpd.ParseRDNSPolicy(getenv(envRDNSPolicy))
		if err != nil {
			log.Error("the reverse DNS policy is not valid", "error", err.Error())
			return 1
		}
		connectDNS := dnsq.Limit(receivingDNS, maxConnectLookups)
		rdnsChecker := rdns.New(connectDNS)
		srv.SetRDNS(rdnsChecker, rdnsPolicy)
		dnscheckStatus = func() any {
			return map[string]any{"rdns_policy": string(rdnsPolicy), "skipped": connectDNS.Skipped(), "rdns_cached": rdnsChecker.Len()}
		}
		// The platform's blocklists (MK_MAIL_DNSBL, none by default), asked through their own resolver when
		// MK_MAIL_DNSBL_RESOLVER names one (a list's terms may ask for a resolver of the operator's own), under the
		// same cap on lookups in flight.
		lists, err := dnsbl.Parse(getenv(envDNSBL))
		if err != nil {
			log.Error("the blocklist setting is not valid", "setting", envDNSBL, "error", err.Error())
			return 1
		}
		if len(lists) > 0 {
			listDNS := connectDNS
			if at := strings.TrimSpace(getenv(envDNSBLResolver)); at != "" {
				own, err := dnsq.NewSystemAt(at, dnsbl.ZoneBudget)
				if err != nil {
					log.Error("the blocklist resolver is not valid", "setting", envDNSBLResolver, "error", err.Error())
					return 1
				}
				listDNS = connectDNS.Also(own)
			}
			blChecker := dnsbl.New(lists, listDNS)
			srv.SetDNSBL(blChecker)
			dnsblStatus = func() any { return blChecker.Status() }
			log.Info("blocklists on", "zones", len(lists))
		}
		if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
			log.Error("the spam thresholds are not valid", "error", err.Error())
			return 1
		}
		setScan(srv, scanner)
		if journal != nil {
			srv.SetTrace(journal)
			if ms.agent != nil {
				ms.agent.SetTrace(journal)
			}
		}
		if ms.agent != nil {
			// the bounce after three days (#1547): into a mailbox here through the spool, else through the control plane
			var client outboundBouncer
			if ms.client != nil {
				client = ms.client
			}
			ms.agent.SetBounces(newBounceMailer(inbound, client, hostname, log))
		}
		if r, ok := ms.outbound.(*relay.Relay); ok && ms.client != nil {
			// The outbound spool (#1553): a mailbox's mail for other domains waits here while the control plane does
			// not answer, and the spooler hands it over once it does.
			if outSpool, outSpooler, err = openOutboundSpool(getenv, spoolCfg.Dir, r, ms.client, newBounceMailer(inbound, nil, hostname, log), journal, hostname, log); err != nil {
				log.Error("the outbound spool settings are not valid", "error", err.Error())
				return 1
			}
		}
		if ms.client != nil {
			// The forwards to outside addresses (#1755): the delivery queues them in a spool of their own, and the worker
			// sends them.
			if fwd, err = openForwards(spoolCfg.Dir, ms.client, newBounceMailer(inbound, nil, hostname, log), receivingDNS, journal, hostname, log); err != nil {
				log.Error("the forward spool's settings are not valid", "error", err.Error())
				return 1
			}
			if ms.agent != nil {
				ms.agent.SetForwards(fwd)
			}
			spoolStatus = func() any {
				st := withSpools{Status: inbound.Status(), Forward: fwd.Status()}
				if outSpool != nil {
					o := outSpool.Status()
					st.Outbound = &o
				}
				return st
			}
		}
		if smtpLn, err = net.Listen("tcp", smtpAddr); err != nil {
			log.Error("cannot listen on the SMTP address", "addr", smtpAddr, "error", err.Error())
			return 1
		}
		smtpServer = srv
		smtpRecipients, smtpSpool = recipients, inbound
		listeners = append(listeners, "smtp")
	}

	imaps, err := imapListeners(getenv, hostname, mail.logins, mail.store, certs, log)
	var submits []submissionListener
	var pops []pop3Listener
	var jmap *jmapListener
	var cal *calDAVListener
	var card *cardDAVListener
	closeMail := func() {
		if smtpLn != nil {
			_ = smtpLn.Close()
		}
		if jmap != nil {
			_ = jmap.ln.Close()
		}
		if cal != nil {
			_ = cal.ln.Close()
		}
		if card != nil {
			_ = card.ln.Close()
		}
		for _, l := range imaps {
			_ = l.ln.Close()
		}
		for _, l := range pops {
			_ = l.ln.Close()
		}
		for _, l := range submits {
			_ = l.ln.Close()
		}
	}
	if err != nil {
		log.Error("the IMAP settings are not valid", "error", err.Error())
		closeMail()
		return 1
	}
	for _, l := range imaps {
		listeners = append(listeners, l.name)
	}
	// Shared mailboxes and delegation (M8.2): IMAP ACL and JMAP sharing, with the mailbox file's mailboxes or the
	// control plane's (M8.2b).
	var sharing *acl.Service
	if mail.store != nil && mail.principals != nil {
		if sharing, err = acl.New(mail.store, mail.principals, log); err != nil {
			log.Error("sharing cannot start", "error", err.Error())
			closeMail()
			return 1
		}
		for _, l := range imaps {
			l.server.SetSharing(sharing)
		}
		// How far the stored grants have moved to the format by mailbox (#1325): counts per tenant, in the log.
		go sharing.ReportFormats(ctx)
	}
	// The learning filter (M6.2): each tenant's database scores its recipients' mail, and the users' Junk and
	// Not-junk actions over IMAP and JMAP teach it, through one worker.
	var trainer *training.Trainer
	var traceRec trace.Recorder // a nil *trace.Journal must not become a non-nil Recorder
	if journal != nil {
		traceRec = journal
	}
	if mail.store != nil {
		tenants, err := bayes.NewTenants(mail.store, bayes.DefaultSettings)
		if err != nil {
			log.Error("the learning filter's settings are not valid", "error", err.Error())
			closeMail()
			return 1
		}
		if r, ok := mail.recipients.(*delivery.Recipients); ok {
			r.SetLearning(tenants)
		}
		trainer = training.New(mail.store, tenants, traceRec, log)
		go trainer.Run(ctx)
		for _, l := range imaps {
			l.server.SetTraining(trainer, traceRec)
		}
	}
	if pops, err = pop3Listeners(getenv, hostname, mail.pop3, mail.store, certs, log); err != nil {
		log.Error("the POP3 settings are not valid", "error", err.Error())
		closeMail()
		return 1
	}
	for _, l := range pops {
		listeners = append(listeners, l.name)
	}
	if submits, err = submissionListeners(getenv, hostname, mail.submit, smtpRecipients, smtpSpool, mail.outbound, certs, log); err != nil {
		log.Error("the submission settings are not valid", "error", err.Error())
		closeMail()
		return 1
	}
	if mail.own != nil {
		for _, l := range imaps {
			mail.own.add(getenv, l.name, l.ln.Addr(), log)
		}
		for _, l := range submits {
			mail.own.add(getenv, l.name, l.ln.Addr(), log)
		}
	}
	// sending as or on behalf of another mailbox (M8.2d): the submission path asks the sharing service
	var delegation *sendAsDelegation
	if sharing != nil {
		delegation = newSendAsDelegation(sharing, mail.store, log)
	}
	for _, l := range submits {
		listeners = append(listeners, l.name)
		if journal != nil {
			l.server.SetTrace(journal)
		}
		setScan(l.server, scanner) // sent mail is scanned before it is handed over (V4)
		if delegation != nil {
			l.server.SetDelegation(delegation)
		}
	}
	if jmap, err = openJMAP(getenv, mail.jmap, mail.store, log); err != nil {
		log.Error("the JMAP settings are not valid", "error", err.Error())
		closeMail()
		return 1
	}
	if jmap != nil {
		listeners = append(listeners, "jmap")
		sub, subSrv, err := newJMAPSubmitter(hostname, smtpRecipients, smtpSpool, mail.outbound, log)
		if err != nil {
			log.Error("the JMAP sending settings are not valid", "error", err.Error())
			closeMail()
			return 1
		}
		if journal != nil {
			subSrv.SetTrace(journal)
		}
		setScan(subSrv, scanner)
		if delegation != nil {
			subSrv.SetDelegation(delegation) // JMAP's and the extensions' sends as another mailbox
		}
		jmap.server.SetSubmitter(sub)
		if sharing != nil {
			jmap.server.SetSharing(sharing)
		}
		if trainer != nil {
			jmap.server.SetTraining(trainer, traceRec)
		}
		if app, ok := mail.jmap.(jmapd.AppPasswords); ok {
			jmap.server.SetAppPasswords(app) // the mailbox over MCP (#2268); a mailbox file has no app passwords
		}
		if mail.web != nil {
			jmap.server.SetWebSessions(mail.web)
		}
		if mail.linked != nil {
			jmap.server.SetLinkedAccounts(mail.linked)
		}
		if mail.ai != nil {
			jmap.server.SetAI(mail.ai)
		}
		if mail.settings != nil {
			jmap.server.SetMailboxSettings(mail.settings)
		}
		if mail.copyRules != nil {
			jmap.server.SetCopyRules(mail.copyRules)
		}
		if mail.pull != nil {
			jmap.server.SetLinkedMail(linkedMail{mail.pull})
			jmap.server.SetLinkedSender(linkedMail{mail.pull})
			mail.pull.Changed = jmap.server.LinkedAccountsChanged
		}
		if mail.resolver != nil {
			jmap.server.SetRecipients(mail.resolver) // a mail rule forwards only within its tenant (#835)
		}
	}
	// the vacation replies (#836) go out as mail the mailbox sends, down the submission path
	if agent != nil && smtpRecipients != nil && smtpSpool != nil {
		subSrv, err := newSubmitPath(hostname, smtpRecipients, smtpSpool, mail.outbound, log)
		if err != nil {
			log.Error("the vacation reply settings are not valid", "error", err.Error())
			closeMail()
			return 1
		}
		if journal != nil {
			subSrv.SetTrace(journal)
		}
		setScan(subSrv, scanner)
		agent.SetVacation(newVacationMailer(subSrv, log))
	}
	var calDir caldav.Directory
	if mail.calDir != nil && smtpRecipients != nil {
		calDir = mail.calDir
	}
	if cal, err = openCalDAV(getenv, mail.dav, calDir, log); err != nil {
		log.Error("the CalDAV settings are not valid", "error", err.Error())
		closeMail()
		return 1
	}
	if cal != nil {
		listeners = append(listeners, "caldav")
		if cal.cal != nil {
			// invitations for other servers and tenants go out as mail the account sends (iMIP out)
			subSrv, err := newSubmitPath(hostname, smtpRecipients, smtpSpool, mail.outbound, log)
			if err != nil {
				log.Error("the CalDAV sending settings are not valid", "error", err.Error())
				closeMail()
				return 1
			}
			if journal != nil {
				subSrv.SetTrace(journal)
			}
			setScan(subSrv, scanner)
			cal.cal.SetMailer(calMailer{subSrv})
			// and invitations in delivered Inbox mail go into the recipient's calendar (iMIP in)
			if agent != nil {
				agent.SetInvitations(calInvitations{srv: cal.cal, own: mail.ownAddresses, log: log})
			}
		}
	}
	if card, err = openCardDAV(getenv, cal, mail.dav, log); err != nil {
		log.Error("the CardDAV settings are not valid", "error", err.Error())
		closeMail()
		return 1
	}
	if card != nil {
		listeners = append(listeners, "carddav")
	}
	if err := setJMAPContacts(jmap, cal); err != nil {
		log.Error("the JMAP contacts settings are not valid", "error", err.Error())
		closeMail()
		return 1
	}
	if err := setImportContacts(mail.imports, cal); err != nil {
		log.Error("the imports' contacts settings are not valid", "error", err.Error())
		closeMail()
		return 1
	}
	setImportCalendars(mail.imports, cal)
	if err := setIconContacts(mail.icons, cal); err != nil {
		log.Error("the domain icons' contacts settings are not valid", "error", err.Error())
		closeMail()
		return 1
	}
	setJMAPCalendars(jmap, cal)
	// The extensions (#1427, S2) start last, with what the core lends them; one that is refused or does not start is
	// logged and left out, and the daemon goes on without it.
	var started *extensions
	if len(exts) > 0 {
		parts := extParts{getenv: getenv, log: log, internal: mail.held != nil, store: mail.store, client: mail.client, sharing: sharing}
		if jmap != nil {
			parts.jmap = jmap.server
		}
		if mail.client != nil {
			parts.secret = getenv(envServiceToken) // the extensions' keys (API 1.1); only with the control plane
		}
		if cal != nil && cal.cal != nil {
			parts.cal = cal.cal
		}
		if cal != nil && cal.cards != nil {
			// the address books, with CardDAV's limits, so a contact an extension changes is the one CardDAV serves
			d, err := carddav.NewDirect(cal.cards, carddav.DefaultConfig())
			if err != nil {
				log.Error("the extensions' contacts settings are not valid", "error", err.Error())
				closeMail()
				return 1
			}
			parts.cards = d
		}
		if smtpRecipients != nil && smtpSpool != nil {
			// mail an extension sends goes down a submission path of its own, as JMAP's and CalDAV's do
			subSrv, err := newSubmitPath(hostname, smtpRecipients, smtpSpool, mail.outbound, log)
			if err != nil {
				log.Error("the extensions' sending settings are not valid", "error", err.Error())
				closeMail()
				return 1
			}
			if journal != nil {
				subSrv.SetTrace(journal)
			}
			setScan(subSrv, scanner)
			if delegation != nil {
				subSrv.SetDelegation(delegation)
			}
			parts.submit = subSrv
		}
		started = startExtensions(ctx, exts, parts)
	}

	ln, err := net.Listen("tcp", internalAddr)
	if err != nil {
		log.Error("cannot listen on the internal address", "addr", internalAddr, "error", err.Error())
		started.stop()
		closeMail()
		return 1
	}
	// The open sessions (#1548 S5): with the control plane, its change feed ends the ones whose login it revoked.
	var openSessions *sessions.Registry
	if mail.client != nil {
		openSessions = sessions.New()
		for _, l := range imaps {
			l.server.SetSessions(openSessions)
		}
		for _, l := range pops {
			l.server.SetSessions(openSessions)
		}
		if jmap != nil {
			jmap.server.SetSessions(openSessions)
		}
	}
	v := version.String()
	addrs := listening{Internal: ln.Addr().String()}
	if smtpLn != nil {
		addrs.SMTP = smtpLn.Addr().String()
	}
	for _, l := range imaps {
		if l.name == "imaps" {
			addrs.IMAPS = l.ln.Addr().String()
		} else {
			addrs.IMAP = l.ln.Addr().String()
		}
	}
	for _, l := range pops {
		if l.name == "pop3s" {
			addrs.POP3S = l.ln.Addr().String()
		} else {
			addrs.POP3 = l.ln.Addr().String()
		}
	}
	for _, l := range submits {
		if l.name == "submissions" {
			addrs.Submissions = l.ln.Addr().String()
		} else {
			addrs.Submission = l.ln.Addr().String()
		}
	}
	if jmap != nil {
		addrs.JMAP = jmap.ln.Addr().String()
	}
	if cal != nil {
		addrs.CalDAV = cal.ln.Addr().String()
	}
	if card != nil {
		addrs.CardDAV = card.ln.Addr().String()
	}
	log.Info("mk-mail started", "version", v, "internal_addr", addrs.Internal, "smtp_addr", addrs.SMTP, "imap_addr", addrs.IMAP,
		"imaps_addr", addrs.IMAPS, "pop3_addr", addrs.POP3, "pop3s_addr", addrs.POP3S, "submission_addr", addrs.Submission,
		"submissions_addr", addrs.Submissions, "jmap_addr", addrs.JMAP, "caldav_addr", addrs.CalDAV, "carddav_addr", addrs.CardDAV, "mail_listeners", len(listeners),
		"tls_source", tlsSource(getenv, certs != nil), "smtp_starttls", smtpServer != nil && tlsSource(getenv, certs != nil) != tlsSourceNone,
		"extensions", started.count())

	code := 0
	// The journal stops last, after everything that records into it, so the last events are written too.
	journalCtx, stopJournal := context.WithCancel(context.Background())
	defer stopJournal()
	journalDone := make(chan struct{})
	if journal != nil {
		go func() {
			defer close(journalDone)
			journal.Run(journalCtx)
		}()
	} else {
		close(journalDone)
	}
	// The trace's closed segments go to the control plane (M1.13); what is not shipped at shutdown goes next start.
	// The certificate is renewed in the background; the listeners take a new one at their next handshake.
	certsDone := make(chan struct{})
	if certs != nil {
		go func() {
			defer close(certsDone)
			certs.Run(ctx)
		}()
	} else {
		close(certsDone)
	}
	shipDone := make(chan struct{})
	if journal != nil && mail.traceSink != nil {
		shipper, err := traceship.New(journal, mail.traceSink, log)
		if err != nil {
			log.Error("the trace shipper cannot start", "error", err.Error())
			started.stop()
			return 1
		}
		traceStatus = func() any { return shippedTrace{Status: journal.Status(), Shipping: shipper.Status()} }
		go func() {
			defer close(shipDone)
			shipper.Run(ctx)
		}()
	} else {
		close(shipDone)
	}
	smtpFailed := false // written by the SMTP goroutine, read after smtpDone
	smtpDone := make(chan struct{})
	if smtpServer != nil {
		go func() {
			defer close(smtpDone)
			if err := smtpServer.Serve(ctx, smtpLn); err != nil {
				log.Error("the SMTP server stopped", "error", err.Error())
				smtpFailed = true
				cancel()
			}
		}()
	} else {
		close(smtpDone)
	}
	imapDone := make(chan struct{}, len(imaps)+len(pops)+len(submits)+3)
	var imapFailed atomic.Bool
	if card != nil {
		go func() {
			defer func() { imapDone <- struct{}{} }()
			if err := card.serve(ctx); err != nil {
				log.Error("the CardDAV server stopped", "error", err.Error())
				imapFailed.Store(true)
				cancel()
			}
		}()
	} else {
		imapDone <- struct{}{}
	}
	if cal != nil {
		go func() {
			defer func() { imapDone <- struct{}{} }()
			if err := cal.serve(ctx); err != nil {
				log.Error("the CalDAV server stopped", "error", err.Error())
				imapFailed.Store(true)
				cancel()
			}
		}()
	} else {
		imapDone <- struct{}{}
	}
	if jmap != nil {
		go func() {
			defer func() { imapDone <- struct{}{} }()
			if err := jmap.server.Serve(ctx, jmap.ln); err != nil {
				log.Error("the JMAP server stopped", "error", err.Error())
				imapFailed.Store(true)
				cancel()
			}
		}()
	} else {
		imapDone <- struct{}{}
	}
	for _, l := range imaps {
		go func() {
			defer func() { imapDone <- struct{}{} }()
			if err := l.server.Serve(ctx, l.ln); err != nil {
				log.Error("the IMAP server stopped", "listener", l.name, "error", err.Error())
				imapFailed.Store(true)
				cancel()
			}
		}()
	}
	for _, l := range pops {
		go func() {
			defer func() { imapDone <- struct{}{} }()
			if err := l.server.Serve(ctx, l.ln); err != nil {
				log.Error("the POP3 server stopped", "listener", l.name, "error", err.Error())
				imapFailed.Store(true)
				cancel()
			}
		}()
	}
	for _, l := range submits {
		go func() {
			defer func() { imapDone <- struct{}{} }()
			if err := l.server.Serve(ctx, l.ln); err != nil {
				log.Error("the submission server stopped", "listener", l.name, "error", err.Error())
				imapFailed.Store(true)
				cancel()
			}
		}()
	}
	agentDone := make(chan struct{})
	if agent != nil {
		go func() {
			defer close(agentDone)
			agent.Run(ctx)
		}()
	} else {
		close(agentDone)
	}
	reportsDone := make(chan struct{})
	if mail.reports != nil {
		go func() {
			defer close(reportsDone)
			mail.reports.Run(ctx)
		}()
	} else {
		close(reportsDone)
	}
	reportsInDone := make(chan struct{})
	if mail.reportsIn != nil && agent != nil {
		go func() {
			defer close(reportsInDone)
			mail.reportsIn.Run(ctx)
		}()
	} else {
		close(reportsInDone)
	}
	retentionDone := make(chan struct{})
	if mail.retention != nil {
		go func() {
			defer close(retentionDone)
			mail.retention.Run(ctx)
		}()
	} else {
		close(retentionDone)
	}
	importsDone := make(chan struct{})
	if mail.imports != nil {
		go func() {
			defer close(importsDone)
			mail.imports.Run(ctx)
		}()
	} else {
		close(importsDone)
	}
	pullDone := make(chan struct{})
	if mail.pull != nil {
		go func() {
			defer close(pullDone)
			mail.pull.Run(ctx)
		}()
	} else {
		close(pullDone)
	}
	iconsDone := make(chan struct{})
	if mail.icons != nil {
		go func() {
			defer close(iconsDone)
			mail.icons.Run(ctx)
		}()
	} else {
		close(iconsDone)
	}
	outSpoolDone := make(chan struct{})
	if outSpooler != nil {
		go func() {
			defer close(outSpoolDone)
			outSpooler.Run(ctx)
		}()
	} else {
		close(outSpoolDone)
	}
	fwdDone := make(chan struct{})
	if fwd != nil {
		go func() {
			defer close(fwdDone)
			fwd.Run(ctx)
		}()
	} else {
		close(fwdDone)
	}
	indexerDone := make(chan struct{})
	var searchStatus func() any
	if mail.indexer != nil {
		searchStatus = func() any { return mail.indexer.Status() }
		go func() {
			defer close(indexerDone)
			mail.indexer.Run(ctx)
		}()
	} else {
		close(indexerDone)
	}
	scannerDone := make(chan struct{})
	var scanStatus func() any
	if scanner != nil {
		scanStatus = func() any { return scanner.Report() }
		go func() {
			defer close(scannerDone)
			scanner.Run(ctx)
		}()
	} else {
		close(scannerDone)
	}
	// The control plane's change feed (#1548): every 5 s, the cached answers a change names are dropped, in the
	// client and in the JMAP and DAV login caches, and the open sessions whose login it revoked end (S5).
	feedDone := make(chan struct{})
	var feedStatus func() any
	if mail.client != nil {
		hooks := &feedListeners{}
		if jmap != nil {
			hooks.add(jmap.server)
		}
		if cal != nil {
			hooks.add(cal.guard)
		}
		if card != nil {
			hooks.add(card.guard)
		}
		revoke := newRevoker(openSessions, mail.client, log)
		feed := controlplane.NewPoller(mail.client, log, hooks, revoke)
		feedStatus = func() any { return feed.Status() }
		go func() {
			defer close(feedDone)
			revoked := make(chan struct{})
			go func() { revoke.run(ctx); close(revoked) }()
			defer func() { <-revoked }()
			feed.Run(ctx)
		}()
	} else {
		close(feedDone)
	}
	if ready != nil {
		ready <- addrs
	}
	info := health.Info{Version: v, Listeners: listeners, Spool: spoolStatus, Delivery: deliveryStatus, Trace: traceStatus, SearchIndexing: searchStatus, VirusScanning: scanStatus, Changes: feedStatus, DNSCheck: dnscheckStatus, DNSBL: dnsblStatus}
	if mail.store != nil {
		root := setting("", getenv(envStoreDir), store.DefaultRoot)
		info.Backups = func() any { return backupstatus.ReportOf(root) }
	}
	// The erasure of an erased mailbox's or tenant's mail (#1546): asked by the control plane, and the sweep of what
	// is left of erasures from before it (#1573); both go on after a restart.
	eraseDone := make(chan struct{})
	var eraser *erasure.Eraser
	if mail.store != nil && mail.client != nil {
		mail.store.SetAccountStorages(cal.accountStorages())
		eraser = erasure.New(mail.store, mail.client, log)
		eraser.SetWaiting(removeWaiting(outSpool, fwd))
		eraser.Start(ctx)
		sweep := erasure.NewSweep(eraser, mail.client, log)
		info.ErasureSweep = func() any { return sweep.Status() }
		go func() {
			defer close(eraseDone)
			sweep.Run(ctx)
			eraser.Wait()
		}()
	} else {
		close(eraseDone)
	}
	info.Internal = internalAPI(mail.held, cal, mail.store, mail.icons, eraser, profileSigning(getenv, certs, log), mail.signIn, started.handler(getenv(envServiceToken)), getenv(envServiceToken), log)
	if certs != nil {
		// The CA fetches HTTP-01 key authorizations here; the proxy routes the path on the mail host names to this port.
		info.Challenges = responder
		info.Certificates = func() any { return certs.Status() }
	}
	if err := health.Serve(ctx, health.NewServerFor(info), ln); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("internal server stopped", "error", err.Error())
		code = 1
	}
	cancel()
	started.stop()
	<-smtpDone
	for range len(imaps) + len(pops) + len(submits) + 3 {
		<-imapDone
	}
	<-agentDone
	<-reportsDone
	<-reportsInDone
	<-retentionDone
	<-importsDone
	<-pullDone
	<-iconsDone
	<-outSpoolDone
	<-fwdDone
	<-feedDone
	<-eraseDone
	<-indexerDone
	<-scannerDone
	<-shipDone
	<-certsDone
	stopJournal()
	<-journalDone
	if smtpFailed || imapFailed.Load() {
		code = 1
	}
	log.Info("mk-mail stopped")
	return code
}
