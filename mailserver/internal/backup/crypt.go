// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Encryption of what leaves the machine (plan decision 7): a file of a set is encrypted with the installation's
// backup key before it is uploaded. Without the key a set cannot be opened; there is no other way in.
//
// The key is 32 random bytes, written as "mkbackup1-" and 43 characters of unpadded base64url. Its id is the first
// 8 bytes of HMAC-SHA256(key, "mailkern backup key id"), in hex: set.json and each file's header carry it, so a
// wrong key is named as such instead of failing as damage.
//
// An encrypted file:
//
//	header  "MKBKENC1" | key id (8 bytes) | salt (32 random bytes)
//	chunks  flag (1 byte: 0 more follow, 1 the last) | AES-256-GCM of up to 64 KiB, with its 16-byte tag
//
// Each file has its own key, HKDF-SHA256 of the backup key with the file's salt. A chunk's nonce is its number
// (8 bytes, big-endian, after 4 zero bytes), and its additional data is the header and its flag, so chunks cannot
// be reordered, dropped or moved to another file, and a file cut at a chunk's end is refused because its last
// chunk is missing. Every chunk but the last holds 64 KiB exactly.

const (
	keyPrefix   = "mkbackup1-"
	encMagic    = "MKBKENC1"
	headerSize  = len(encMagic) + 8 + 32
	chunkSize   = 64 << 10
	flagMore    = 0
	flagLast    = 1
	fileKeyInfo = "mailkern backup file v1"
)

var (
	// ErrNeedKey is an encrypted file read without a key.
	ErrNeedKey = errors.New("backup: the set is encrypted; its backup key is needed to read it")
	// ErrWrongKey is an encrypted file read with another key than its own.
	ErrWrongKey = errors.New("backup: the set was encrypted with another backup key")
	// ErrDamaged is an encrypted file that does not decrypt: changed, cut, or not ours.
	ErrDamaged = errors.New("backup: the encrypted file is damaged or cut")
)

// Key is an installation's backup key.
type Key struct {
	b [32]byte
}

// NewKey makes a new random key.
func NewKey() Key {
	var k Key
	_, _ = rand.Read(k.b[:]) // crypto/rand.Read does not fail (Go 1.24 and later)
	return k
}

// ParseKey reads a key as String writes it; spaces and line ends around it are ignored.
func ParseKey(s string) (Key, error) {
	var k Key
	s = strings.TrimSpace(s)
	body, ok := strings.CutPrefix(s, keyPrefix)
	if !ok {
		return k, errors.New("backup: not a backup key (it starts with " + keyPrefix + ")")
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(raw) != len(k.b) {
		return k, errors.New("backup: not a backup key (43 characters of base64url follow " + keyPrefix + ")")
	}
	copy(k.b[:], raw)
	return k, nil
}

// String is the key in its written form. It is shown to the operator once and never logged.
func (k Key) String() string { return keyPrefix + base64.RawURLEncoding.EncodeToString(k.b[:]) }

// ID is the key's id: it names the key and tells nothing of it.
func (k Key) ID() string {
	m := hmac.New(sha256.New, k.b[:])
	m.Write([]byte("mailkern backup key id"))
	return hex.EncodeToString(m.Sum(nil)[:8])
}

func (k Key) aead(salt []byte) (cipher.AEAD, error) {
	fk, err := hkdf.Key(sha256.New, k.b[:], salt, fileKeyInfo, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(fk)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonce(n uint64) []byte {
	var b [12]byte
	binary.BigEndian.PutUint64(b[4:], n)
	return b[:]
}

// encWriter encrypts what is written to it into w; Close writes the last chunk (and does not close w).
type encWriter struct {
	w      io.Writer
	aead   cipher.AEAD
	header []byte
	buf    []byte
	n      uint64
	out    []byte
	closed bool
}

// Encrypt returns a writer that writes the encrypted form of what it is given to w. Its Close must be called.
func Encrypt(w io.Writer, k Key) (io.WriteCloser, error) {
	header := make([]byte, 0, headerSize)
	header = append(header, encMagic...)
	id, _ := hex.DecodeString(k.ID())
	header = append(header, id...)
	salt := make([]byte, 32)
	_, _ = rand.Read(salt)
	header = append(header, salt...)
	aead, err := k.aead(salt)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(header); err != nil {
		return nil, err
	}
	return &encWriter{w: w, aead: aead, header: header, buf: make([]byte, 0, chunkSize)}, nil
}

func (e *encWriter) seal(flag byte, plain []byte) error {
	ad := append(append([]byte{}, e.header...), flag)
	e.out = append(e.out[:0], flag)
	e.out = e.aead.Seal(e.out, nonce(e.n), plain, ad)
	e.n++
	_, err := e.w.Write(e.out)
	return err
}

func (e *encWriter) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errors.New("backup: write after close")
	}
	n := len(p)
	for len(p) > 0 {
		if len(e.buf) == chunkSize {
			// a full chunk is written once more follows, so the last chunk is never a full one followed by nothing
			if err := e.seal(flagMore, e.buf); err != nil {
				return n - len(p), err
			}
			e.buf = e.buf[:0]
		}
		take := min(chunkSize-len(e.buf), len(p))
		e.buf = append(e.buf, p[:take]...)
		p = p[take:]
	}
	return n, nil
}

func (e *encWriter) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.seal(flagLast, e.buf)
}

// decReader decrypts an encrypted file.
type decReader struct {
	r      *bufio.Reader
	aead   cipher.AEAD
	header []byte
	n      uint64
	plain  []byte
	done   bool
	err    error
	buf    []byte
}

// IsEncrypted reports whether the start of a file is an encrypted file's header.
func IsEncrypted(start []byte) bool { return bytes.HasPrefix(start, []byte(encMagic)) }

// Decrypt reads an encrypted file. The key's id is checked first: another key is ErrWrongKey. Any change to the
// file, or a file cut short, is ErrDamaged, at the latest when its end is read.
func Decrypt(r io.Reader, k Key) (io.Reader, error) {
	header := make([]byte, headerSize)
	if _, err := io.ReadFull(r, header); err != nil || !IsEncrypted(header) {
		return nil, fmt.Errorf("%w: no header", ErrDamaged)
	}
	if hex.EncodeToString(header[len(encMagic):len(encMagic)+8]) != k.ID() {
		return nil, fmt.Errorf("%w: the set's key is %s, this key is %s", ErrWrongKey, hex.EncodeToString(header[len(encMagic):len(encMagic)+8]), k.ID())
	}
	aead, err := k.aead(header[len(encMagic)+8:])
	if err != nil {
		return nil, err
	}
	return &decReader{r: bufio.NewReaderSize(r, chunkSize+64), aead: aead, header: header, buf: make([]byte, chunkSize+aead.Overhead()+1)}, nil
}

func (d *decReader) next() error {
	flag, err := d.r.ReadByte()
	if err != nil {
		return fmt.Errorf("%w: its last chunk is missing", ErrDamaged)
	}
	var sealed []byte
	switch flag {
	case flagMore:
		sealed = d.buf[:chunkSize+d.aead.Overhead()]
		if _, err := io.ReadFull(d.r, sealed); err != nil {
			return fmt.Errorf("%w: a chunk is cut", ErrDamaged)
		}
	case flagLast:
		n, err := io.ReadFull(d.r, d.buf)
		if err == nil {
			return fmt.Errorf("%w: data after the last chunk", ErrDamaged)
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			return err
		}
		sealed = d.buf[:n]
	default:
		return fmt.Errorf("%w: a chunk's flag", ErrDamaged)
	}
	ad := append(append([]byte{}, d.header...), flag)
	plain, err := d.aead.Open(d.plain[:0], nonce(d.n), sealed, ad)
	if err != nil {
		return fmt.Errorf("%w: chunk %d does not decrypt", ErrDamaged, d.n)
	}
	d.n++
	d.plain = plain
	d.done = flag == flagLast
	return nil
}

func (d *decReader) Read(p []byte) (int, error) {
	for len(d.plain) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		if d.done {
			return 0, io.EOF
		}
		if err := d.next(); err != nil {
			d.err = err
			return 0, err
		}
	}
	n := copy(p, d.plain)
	d.plain = d.plain[n:]
	return n, nil
}
