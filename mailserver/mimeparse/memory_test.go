package mimeparse

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// allocBudget is what one parse may allocate in total, whatever the message: the read buffer, one line, the
// part list and the fields. It does not grow with the size of the message. Measured at the time of writing:
// about 0.4 MiB for the 25 MiB message of 500 parts, 0.12 MiB for 1,000 huge header lines.
const allocBudget = 1 << 20

// allocated returns the bytes f allocates. The tests in this package do not run in parallel, so nothing else
// allocates meanwhile.
func allocated(f func()) uint64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func writeMessage(t *testing.T, write func(w *bufio.Writer)) (string, int64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mailkern-memory.eml")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	write(w)
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path, st.Size()
}

// A 25 MiB message of 500 parts, 499 of them tiny and one large attachment, parses from the file within the
// budget: the message is never in memory.
func TestMemory25MiBWith500Parts(t *testing.T) {
	const target = 25 << 20
	path, size := writeMessage(t, func(w *bufio.Writer) {
		w.WriteString("From: a@example.com\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"mailkern-memory\"\r\n\r\n")
		for i := 0; i < 499; i++ {
			fmt.Fprintf(w, "--mailkern-memory\r\nContent-Type: text/plain; charset=us-ascii\r\n\r\ntiny %d\r\n", i)
		}
		w.WriteString("--mailkern-memory\r\nContent-Type: application/octet-stream\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=\"large.bin\"\r\n\r\n")
		line := strings.Repeat("QUJD", 19) + "\r\n"
		for n := 0; n < target; n += len(line) {
			w.WriteString(line)
		}
		w.WriteString("--mailkern-memory--\r\n")
	})
	if size < target {
		t.Fatalf("the message is only %d bytes", size)
	}
	var m *Message
	var err error
	used := allocated(func() { m, err = ParseFile(path, DefaultLimits()) })
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Parts) != 501 || m.Parts[500].Body.End-m.Parts[500].Body.Start < target-(1<<20) || !m.Parts[0].Terminated {
		t.Fatalf("%d parts, last %+v", len(m.Parts), m.Parts[500].Body)
	}
	if used > allocBudget {
		t.Fatalf("parsing %d bytes allocated %d bytes, budget %d", size, used, allocBudget)
	}
	t.Logf("%d bytes, %d parts: %d bytes allocated", size, len(m.Parts), used)
}

// 1,000 header lines of over 1,000 bytes each, as much as the header section allows.
func TestMemory1000HugeHeaderLines(t *testing.T) {
	path, size := writeMessage(t, func(w *bufio.Writer) {
		for i := 0; i < 1000; i++ {
			w.WriteString(field(fmt.Sprintf("X-Huge-%03d", i), 1046))
		}
		w.WriteString("\r\nbody\r\n")
	})
	var m *Message
	var err error
	used := allocated(func() { m, err = ParseFile(path, DefaultLimits()) })
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Fields) != 1000 || findDefect(m, DefectHeaderTooLong, 0).Count != 1000 {
		t.Fatalf("%d fields, defects %+v", len(m.Fields), m.Defects)
	}
	if used > allocBudget {
		t.Fatalf("parsing %d bytes allocated %d bytes, budget %d", size, used, allocBudget)
	}
	t.Logf("%d bytes: %d bytes allocated", size, used)
}

// periodic is a file of n copies of pattern and then tail, made up on read, so a test can offer 64 MiB.
type periodic struct {
	pattern []byte
	n       int64
	tail    []byte
}

func (p *periodic) size() int64 { return p.n*int64(len(p.pattern)) + int64(len(p.tail)) }

func (p *periodic) ReadAt(b []byte, off int64) (int, error) {
	head := p.n * int64(len(p.pattern))
	for i := range b {
		o := off + int64(i)
		switch {
		case o < head:
			b[i] = p.pattern[o%int64(len(p.pattern))]
		case o-head < int64(len(p.tail)):
			b[i] = p.tail[o-head]
		default:
			return i, io.EOF
		}
	}
	return len(b), nil
}

// 1,000 header lines of 64 KiB: refused once the section passes 1 MiB, having read little more than that.
func TestMemory1000HeaderLinesOf64KiB(t *testing.T) {
	r := &periodic{pattern: []byte(field("X-Flood", 64<<10)), n: 1000, tail: []byte("\r\nbody\r\n")}
	var err error
	used := allocated(func() { _, err = Parse(r, r.size(), DefaultLimits()) })
	if ref, ok := err.(*Refusal); !ok || ref.Name != RefuseHeaderSectionTooLarge {
		t.Fatalf("%v", err)
	}
	if used > allocBudget {
		t.Fatalf("allocated %d bytes, budget %d", used, allocBudget)
	}
}

// One line of 25 MiB in a body costs one line buffer, not the line.
func TestMemoryOneHugeBodyLine(t *testing.T) {
	r := &periodic{pattern: []byte("x"), n: 25 << 20}
	head := []byte("Content-Type: multipart/mixed; boundary=b\r\nMIME-Version: 1.0\r\n\r\n--b\r\n\r\n")
	data := &prefixed{head: head, rest: r}
	var m *Message
	var err error
	used := allocated(func() { m, err = Parse(data, data.size(), DefaultLimits()) })
	if err != nil {
		t.Fatal(err)
	}
	if m.Parts[1].Body.End != data.size() || used > allocBudget {
		t.Fatalf("body %+v, allocated %d", m.Parts[1].Body, used)
	}
}

type prefixed struct {
	head []byte
	rest *periodic
}

func (p *prefixed) size() int64 { return int64(len(p.head)) + p.rest.size() }

func (p *prefixed) ReadAt(b []byte, off int64) (int, error) {
	n := 0
	for n < len(b) && off+int64(n) < int64(len(p.head)) {
		b[n] = p.head[off+int64(n)]
		n++
	}
	if n == len(b) {
		return n, nil
	}
	m, err := p.rest.ReadAt(b[n:], off+int64(n)-int64(len(p.head)))
	return n + m, err
}
