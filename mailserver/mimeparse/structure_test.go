// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mimeparse

import (
	"bytes"
	"strings"
	"testing"
)

// countingReader counts the bytes read through it.
type countingReader struct {
	r *bytes.Reader
	n int64
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

// ParseStructure reads a message once and decodes none of it: a broken attachment costs no second pass and is not
// named, while the parts are found as Parse finds them (parseBytes compares the two for every test message).
func TestParseStructureLeavesBodiesAlone(t *testing.T) {
	msg := []byte("MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\ntext\r\n--b\r\n" +
		"Content-Type: application/octet-stream\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		strings.Repeat("QUJD!"+strings.Repeat("QUJD", 17)+"\r\n", 20_000) + "--b--\r\n")
	size := int64(len(msg))
	if m := mustParse(t, string(msg)); len(m.Defects) != 1 || m.Defects[0].Name != DefectBadBase64 {
		t.Fatalf("Parse names %+v", m.Defects)
	}
	r := &countingReader{r: bytes.NewReader(msg)}
	m, err := ParseStructure(r, size, DefaultLimits())
	if err != nil || len(m.Defects) != 0 || len(m.Parts) != 3 {
		t.Fatalf("%+v, %v", m, err)
	}
	if r.n > size {
		t.Fatalf("read %d bytes of a message of %d", r.n, size)
	}
}

func BenchmarkParse(b *testing.B) {
	msg := []byte("MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\ntext\r\n--b\r\n" +
		"Content-Type: application/octet-stream\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		strings.Repeat(strings.Repeat("QUJD", 19)+"\r\n", 1300) + "--b--\r\n") // 100 KB
	for name, f := range map[string]func() error{
		"whole": func() error {
			_, err := Parse(bytes.NewReader(msg), int64(len(msg)), DefaultLimits())
			return err
		},
		"structure": func() error {
			_, err := ParseStructure(bytes.NewReader(msg), int64(len(msg)), DefaultLimits())
			return err
		},
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(msg)))
			for b.Loop() {
				if err := f(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
