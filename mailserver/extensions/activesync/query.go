// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Versions are the protocol versions served, in the order OPTIONS announces them.
var Versions = []string{"14.0", "14.1", "16.0", "16.1"}

// The command codes of the base64 query ([MS-ASHTTP] 2.2.1.1.1.1.2).
var commandCodes = map[byte]string{
	0: "Sync", 1: "SendMail", 2: "SmartForward", 3: "SmartReply", 4: "GetAttachment", 9: "FolderSync",
	10: "FolderCreate", 11: "FolderDelete", 12: "FolderUpdate", 13: "MoveItems", 14: "GetItemEstimate",
	15: "MeetingResponse", 16: "Search", 17: "Settings", 18: "Ping", 19: "ItemOperations", 20: "Provision",
	21: "ResolveRecipients", 22: "ValidateCert", 23: "Find",
}

// knownCommands is every command name a query may carry.
var knownCommands = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range commandCodes {
		m[c] = true
	}
	return m
}()

// request is what a request's query and headers say.
type request struct {
	Cmd        string
	User       string // the plain query's User; empty in the base64 form
	DeviceID   string
	DeviceType string
	Version    string // "14.1"
	PolicyKey  uint32 // 0 when none was sent
	HasKey     bool
	ctx        context.Context // the HTTP request's; nil in tests that build a request by hand
	// hold moves the connection's read and write deadlines to that long from now, for a request held longer than
	// the listener's timeouts (Ping, #782); hdr is the answer's header. Both are nil in tests that build a request
	// by hand.
	hold func(time.Duration)
	hdr  http.Header
	// sync collects what a Sync was about, for the request log (#2551); nil in tests that build a request by hand.
	sync *syncFacts
}

// context is the request's context, or the background one.
func (r request) context() context.Context {
	if r.ctx == nil {
		return context.Background()
	}
	return r.ctx
}

// extend moves the connection's deadlines (hold).
func (r request) extend(d time.Duration) {
	if r.hold != nil {
		r.hold(d)
	}
}

// header is the answer's header, or a throwaway one.
func (r request) header() http.Header {
	if r.hdr == nil {
		return http.Header{}
	}
	return r.hdr
}

var errQuery = errors.New("eas: the query is not an ActiveSync request")

const maxQuery = 2048

// parseQuery reads the request line's query: the plain form (Cmd=…&User=…&DeviceId=…&DeviceType=…, with the
// version and policy key in the MS-ASProtocolVersion and X-MS-PolicyKey headers), or the base64 form whose bytes
// carry them all ([MS-ASHTTP] 2.2.1.1.1).
func parseQuery(rawQuery, versionHeader, policyHeader string) (request, error) {
	if rawQuery == "" || len(rawQuery) > maxQuery {
		return request{}, errQuery
	}
	if !strings.HasPrefix(rawQuery, "Cmd=") && !strings.Contains(rawQuery, "&Cmd=") {
		return parseBase64Query(rawQuery) // base64 has no '&', and '=' only as padding at the end
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return request{}, errQuery
	}
	one := func(k string) string {
		if v := q[k]; len(v) == 1 {
			return v[0]
		}
		return ""
	}
	r := request{Cmd: one("Cmd"), User: one("User"), DeviceID: one("DeviceId"), DeviceType: one("DeviceType"), Version: versionHeader}
	if policyHeader != "" {
		k, err := strconv.ParseUint(policyHeader, 10, 32)
		if err != nil {
			return request{}, errQuery
		}
		r.PolicyKey, r.HasKey = uint32(k), k != 0
	}
	return r, r.check()
}

func parseBase64Query(raw string) (request, error) {
	// PathUnescape, not QueryUnescape: base64 holds no spaces, so a '+' a client did not escape is a '+' (#782)
	s, err := url.PathUnescape(raw)
	if err != nil {
		return request{}, errQuery
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		if b, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err != nil {
			return request{}, errQuery
		}
	}
	take := func(n int) ([]byte, bool) {
		if n > len(b) {
			return nil, false
		}
		out := b[:n]
		b = b[n:]
		return out, true
	}
	head, ok := take(4) // version, command, locale
	if !ok {
		return request{}, errQuery
	}
	r := request{Version: strconv.Itoa(int(head[0])/10) + "." + strconv.Itoa(int(head[0])%10), Cmd: commandCodes[head[1]]}
	if r.Cmd == "" {
		return request{}, errQuery
	}
	l, ok := take(1)
	if !ok {
		return request{}, errQuery
	}
	id, ok := take(int(l[0]))
	if !ok {
		return request{}, errQuery
	}
	r.DeviceID = string(id)
	if l, ok = take(1); !ok || (l[0] != 0 && l[0] != 4) {
		return request{}, errQuery
	}
	if l[0] == 4 {
		key, ok := take(4)
		if !ok {
			return request{}, errQuery
		}
		r.PolicyKey = binary.LittleEndian.Uint32(key)
		r.HasKey = r.PolicyKey != 0
	}
	if l, ok = take(1); !ok {
		return request{}, errQuery
	}
	typ, ok := take(int(l[0]))
	if !ok {
		return request{}, errQuery
	}
	r.DeviceType = string(typ)
	// The command parameters that follow (attachment names, item ids, flags) are for commands later slices serve;
	// they are length-prefixed and only checked for being well formed.
	for len(b) > 0 {
		if len(b) < 2 || int(b[1]) > len(b)-2 {
			return request{}, errQuery
		}
		b = b[2+int(b[1]):]
	}
	return r, r.check()
}

// check: a known command, a device id and type of letters and digits (at most 32 and 64), a user name without
// controls.
func (r request) check() error {
	if !knownCommands[r.Cmd] || !token(r.DeviceID, 32) || !token(r.DeviceType, 64) || len(r.User) > 254 {
		return errQuery
	}
	for _, c := range r.User {
		if c < ' ' || c == 0x7f {
			return errQuery
		}
	}
	return nil
}

func token(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// served reports whether v is a version this server speaks.
func served(v string) bool {
	for _, s := range Versions {
		if s == v {
			return true
		}
	}
	return false
}
