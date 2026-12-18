// Package passhash hashes and checks mailbox passwords (docs/MAILSERVER.md, section 0: no plaintext
// credentials).
//
// The design names Argon2id. It is not in the Go standard library: golang.org/x/crypto/argon2 is a module, so a
// dependency, asked through Nexus first (default no). Until that is answered the hash is a salted PBKDF2 with
// HMAC-SHA-256 from the standard library (crypto/pbkdf2), 600,000 iterations as OWASP's password storage
// guidance gives for it. Callers use only Hasher and Verify, and every stored value names its scheme, so a
// second scheme can be added and old hashes still verify, without touching a caller.
//
// The encoded form, in the style of the PHC string format:
//
//	$pbkdf2-sha256$i=600000$<salt, base64 without padding>$<key, base64 without padding>
package passhash

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

// Hasher makes a new encoded hash for a password. The daemon and mk-admin use Default.
type Hasher interface {
	Hash(password string) (string, error)
}

// Limits. A stored hash outside them is refused, so a hand-edited value cannot make a login cost minutes or
// accept a short key.
const (
	// MaxPassword is the longest password taken, in bytes.
	MaxPassword = 1024
	// DefaultIterations is what Default uses.
	DefaultIterations = 600_000
	minIterations     = 100_000
	maxIterations     = 5_000_000
	saltBytes         = 16
	minSalt, maxSalt  = 16, 64
	keyBytes          = 32
	maxEncoded        = 256
	schemePBKDF2      = "pbkdf2-sha256"
)

// Errors.
var (
	ErrFormat   = errors.New("passhash: not a password hash in a known form")
	ErrPassword = errors.New("passhash: the password is empty or longer than 1024 bytes")
)

// PBKDF2 is the PBKDF2-HMAC-SHA-256 Hasher.
type PBKDF2 struct {
	Iterations int
}

// Default is the hasher for new passwords.
var Default Hasher = PBKDF2{Iterations: DefaultIterations}

// Hash returns the encoded hash of password with a new random salt.
func (p PBKDF2) Hash(password string) (string, error) {
	if password == "" || len(password) > MaxPassword {
		return "", ErrPassword
	}
	if p.Iterations < minIterations || p.Iterations > maxIterations {
		return "", errors.New("passhash: iterations out of range")
	}
	salt := make([]byte, saltBytes)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, p.Iterations, keyBytes)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return "$" + schemePBKDF2 + "$i=" + strconv.Itoa(p.Iterations) + "$" + enc.EncodeToString(salt) + "$" + enc.EncodeToString(key), nil
}

type parsed struct {
	iterations int
	salt, key  []byte
}

// parse reads an encoded hash of a known scheme, within the limits.
func parse(encoded string) (parsed, error) {
	// the base64 decoder skips CR and LF even when strict; a stored value has neither
	if len(encoded) > maxEncoded || strings.ContainsAny(encoded, "\r\n") {
		return parsed{}, ErrFormat
	}
	f := strings.Split(encoded, "$")
	if len(f) != 5 || f[0] != "" || f[1] != schemePBKDF2 || !strings.HasPrefix(f[2], "i=") {
		return parsed{}, ErrFormat
	}
	digits := f[2][2:]
	if digits == "" || digits[0] == '0' || len(digits) > 7 {
		return parsed{}, ErrFormat
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < minIterations || n > maxIterations {
		return parsed{}, ErrFormat
	}
	enc := base64.RawStdEncoding.Strict()
	salt, err := enc.DecodeString(f[3])
	if err != nil || len(salt) < minSalt || len(salt) > maxSalt {
		return parsed{}, ErrFormat
	}
	key, err := enc.DecodeString(f[4])
	if err != nil || len(key) != keyBytes {
		return parsed{}, ErrFormat
	}
	return parsed{iterations: n, salt: salt, key: key}, nil
}

// Check reports whether encoded is a hash in a known form; a configuration loader uses it so a plaintext
// password, or anything else, is refused before it is ever compared.
func Check(encoded string) error {
	_, err := parse(encoded)
	return err
}

// Verify reports whether password matches encoded. The comparison takes constant time; an error means the
// stored value is not a hash in a known form, never that the password is wrong.
func Verify(password, encoded string) (bool, error) {
	p, err := parse(encoded)
	if err != nil {
		return false, err
	}
	if password == "" || len(password) > MaxPassword {
		return false, nil
	}
	key, err := pbkdf2.Key(sha256.New, password, p.salt, p.iterations, keyBytes)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(key, p.key) == 1, nil
}
