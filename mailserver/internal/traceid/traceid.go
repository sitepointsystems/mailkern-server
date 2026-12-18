// Package traceid makes the mail trace's ids (docs/MAILSERVER.md, section 3).
//
// A connection's id is made the moment the connection is accepted, before its first byte is read: "tr_"
// followed by 26 base32 characters, 128 random bits from crypto/rand. Each message in the connection gets the
// connection's id plus ".1", ".2" and so on.
package traceid

import (
	"crypto/rand"
	"strconv"
	"strings"
)

// Prefix starts every trace id.
const Prefix = "tr_"

// idLength is the length of a connection's id: the prefix and 26 base32 characters.
const idLength = len(Prefix) + 26

// New returns a new connection trace id.
func New() string {
	// rand.Text returns 26 characters of the RFC 4648 base32 alphabet, 128 bits of randomness.
	return Prefix + rand.Text()
}

// Message returns the trace id of the n-th message (from 1) of the connection whose id is conn.
func Message(conn string, n int) string {
	return conn + "." + strconv.Itoa(n)
}

// Valid reports whether s is a connection id or a message id in the form New and Message make.
func Valid(s string) bool {
	id, n, hasMessage := strings.Cut(s, ".")
	if len(id) != idLength || !strings.HasPrefix(id, Prefix) {
		return false
	}
	for _, c := range id[len(Prefix):] {
		if !(c >= 'A' && c <= 'Z' || c >= '2' && c <= '7') {
			return false
		}
	}
	if !hasMessage {
		return true
	}
	if n == "" || len(n) > 9 || n[0] == '0' {
		return false
	}
	for _, c := range n {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
