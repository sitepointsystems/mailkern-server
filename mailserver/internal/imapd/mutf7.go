package imapd

import (
	"errors"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Modified UTF-7 (RFC 3501, 5.1.3): how IMAP4rev1 clients write folder names outside printable ASCII. The store
// keeps names in UTF-8; names go out encoded and come in decoded.

const mutf7Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+,"

var errMUTF7 = errors.New("imapd: not a valid modified UTF-7 name")

var mutf7Values = func() (v [256]int8) {
	for i := range v {
		v[i] = -1
	}
	for i := 0; i < len(mutf7Alphabet); i++ {
		v[mutf7Alphabet[i]] = int8(i)
	}
	return v
}()

// encodeMUTF7 writes a UTF-8 name in modified UTF-7.
func encodeMUTF7(name string) string {
	var b strings.Builder
	var run []rune
	flush := func() {
		if len(run) == 0 {
			return
		}
		units := utf16.Encode(run)
		buf := make([]byte, 0, 2*len(units))
		for _, u := range units {
			buf = append(buf, byte(u>>8), byte(u))
		}
		b.WriteByte('&')
		var acc uint32
		bits := 0
		for _, c := range buf {
			acc = acc<<8 | uint32(c)
			bits += 8
			for bits >= 6 {
				bits -= 6
				b.WriteByte(mutf7Alphabet[acc>>uint(bits)&0x3f])
			}
		}
		if bits > 0 {
			b.WriteByte(mutf7Alphabet[acc<<uint(6-bits)&0x3f])
		}
		b.WriteByte('-')
		run = run[:0]
	}
	for _, r := range name {
		if r >= 0x20 && r <= 0x7e {
			flush()
			if r == '&' {
				b.WriteString("&-")
			} else {
				b.WriteRune(r)
			}
			continue
		}
		run = append(run, r)
	}
	flush()
	return b.String()
}

// decodeMUTF7 reads a modified UTF-7 name into UTF-8. It is strict: only printable ASCII outside the encoded
// runs; each run non-empty, closed by '-', its padding bits zero, valid UTF-16 that does not encode a printable
// ASCII character; no two runs side by side.
func decodeMUTF7(s string) (string, error) {
	var b strings.Builder
	lastWasRun := false
	for i := 0; i < len(s); {
		c := s[i]
		if c < 0x20 || c > 0x7e {
			return "", errMUTF7
		}
		if c != '&' {
			b.WriteByte(c)
			i++
			lastWasRun = false
			continue
		}
		end := strings.IndexByte(s[i+1:], '-')
		if end < 0 {
			return "", errMUTF7
		}
		run := s[i+1 : i+1+end]
		i += end + 2
		if run == "" {
			b.WriteByte('&')
			lastWasRun = false
			continue
		}
		if lastWasRun {
			return "", errMUTF7
		}
		var acc uint32
		bits := 0
		var units []uint16
		var pending []byte
		for j := 0; j < len(run); j++ {
			v := mutf7Values[run[j]]
			if v < 0 {
				return "", errMUTF7
			}
			acc = acc<<6 | uint32(v)
			bits += 6
			if bits >= 8 {
				bits -= 8
				pending = append(pending, byte(acc>>uint(bits)))
				acc &= 1<<uint(bits) - 1
				if len(pending) == 2 {
					units = append(units, uint16(pending[0])<<8|uint16(pending[1]))
					pending = pending[:0]
				}
			}
		}
		if len(pending) != 0 || bits >= 6 || acc != 0 || len(units) == 0 {
			return "", errMUTF7
		}
		for k := 0; k < len(units); k++ {
			u := units[k]
			switch {
			case u >= 0xd800 && u < 0xdc00:
				if k+1 >= len(units) || units[k+1] < 0xdc00 || units[k+1] >= 0xe000 {
					return "", errMUTF7
				}
				b.WriteRune(utf16.DecodeRune(rune(u), rune(units[k+1])))
				k++
			case u >= 0xdc00 && u < 0xe000:
				return "", errMUTF7
			case u >= 0x20 && u <= 0x7e:
				return "", errMUTF7
			default:
				b.WriteRune(rune(u))
			}
		}
		lastWasRun = true
	}
	out := b.String()
	if !utf8.ValidString(out) {
		return "", errMUTF7
	}
	return out, nil
}
