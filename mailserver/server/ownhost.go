// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"log/slog"
	"net"
	"strconv"
	"strings"
)

// The ports mail apps reach the listeners on from outside, the settings the control plane names them from. Empty: the
// standard port.
const (
	envClientIMAPSPort       = "MAILSERVER_CLIENT_IMAPS_PORT"
	envClientSubmissionsPort = "MAILSERVER_CLIENT_SUBMISSIONS_PORT"
	envClientSubmissionPort  = "MAILSERVER_CLIENT_SUBMISSION_PORT"
)

// ownHost is where this mail server's own public servers listen in here (#1875): "<MK_MAIL_HOSTNAME>:<public port>" to
// the listener's address. A linked account on this installation connects there, because a container often cannot reach
// its own host's public address. Only the exact host and port of a listener that is on is in it, so every other
// address keeps the guard of package migrate/imap. It is filled before anything dials and only read after that.
type ownHost struct{ listeners map[string]string }

// add notes a listener by its name (imaps, submissions, submission); any other one is not for linked accounts.
func (o *ownHost) add(getenv func(string) string, name string, addr net.Addr, log *slog.Logger) {
	var env string
	var port int
	switch name {
	case "imaps":
		env, port = envClientIMAPSPort, 993
	case "submissions":
		env, port = envClientSubmissionsPort, 465
	case "submission":
		env, port = envClientSubmissionPort, 587
	default:
		return
	}
	host := strings.ToLower(getenv(envHostname))
	tcp, ok := addr.(*net.TCPAddr)
	if host == "" || !ok {
		return
	}
	if v := strings.TrimSpace(getenv(env)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			log.Warn("not a port: linked accounts on this installation go out through its public address", "setting", env)
			return
		}
		port = n
	}
	ip := tcp.IP
	if len(ip) == 0 || ip.IsUnspecified() {
		ip = net.IPv4(127, 0, 0, 1)
	}
	if o.listeners == nil {
		o.listeners = map[string]string{}
	}
	o.listeners[net.JoinHostPort(host, strconv.Itoa(port))] = net.JoinHostPort(ip.String(), strconv.Itoa(tcp.Port))
}

// local is the listener behind a public "host:port" of this installation, "" for any other address.
func (o *ownHost) local(addr string) string { return o.listeners[strings.ToLower(addr)] }
