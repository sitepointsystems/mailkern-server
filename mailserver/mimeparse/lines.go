package mimeparse

import (
	"bufio"
	"io"
)

// line is one line of the file as the lineReader saw it.
type line struct {
	start  int64  // offset of its first byte
	n      int64  // length without the line ending
	text   []byte // the content, cut to the reader's max; valid until the next read
	cut    bool   // text is shorter than the content
	ending int    // 0 (end of file), 1 (LF) or 2 (CRLF)
	prev   int    // the ending of the line before; 0 before the first line
	nul    bool   // a NUL byte
	ctl    bool   // a control character other than TAB, CR and LF, or DEL
	high   bool   // a byte over 127
	bareCR bool   // a CR that is not the CR of the CRLF ending
}

// end is the offset just after the line and its ending.
func (l *line) end() int64 { return l.start + l.n + int64(l.ending) }

// lineReader reads a file line by line, a line being everything up to and including LF. It keeps at most max
// bytes of a line and a fixed read buffer, so a line of any length costs the same memory.
type lineReader struct {
	br   *bufio.Reader
	pos  int64
	max  int
	buf  []byte
	cur  line
	prev int
	back bool

	// consumed counts the lines read and not given back; lastEmpty says whether the last of them was empty,
	// and prevEmpty the same for the one before, so unread can restore it.
	consumed  int64
	lastEmpty bool
	prevEmpty bool
}

const readBuffer = 32 << 10

// newLineReader reads r from start to end; offsets stay those of r.
func newLineReader(r io.ReaderAt, start, end int64, max int) *lineReader {
	return &lineReader{br: bufio.NewReaderSize(io.NewSectionReader(r, start, end-start), readBuffer), pos: start, max: max}
}

// mark is the count of consumed lines, for lines().
func (r *lineReader) mark() int64 { return r.consumed }

// lines counts the lines consumed since mark m. When the body they belong to ends at a delimiter, the line
// break of its last line belongs to the delimiter, so an empty last line is no line of the body.
func (r *lineReader) lines(m int64, atDelimiter bool) int64 {
	n := r.consumed - m
	if atDelimiter && n > 0 && r.lastEmpty {
		n--
	}
	return n
}

func (r *lineReader) consume(l *line) {
	r.consumed++
	r.prevEmpty, r.lastEmpty = r.lastEmpty, l.n == 0
}

// offset is where the next line starts.
func (r *lineReader) offset() int64 {
	if r.back {
		return r.cur.start
	}
	return r.pos
}

// unread makes the next call return the line just read again.
func (r *lineReader) unread() {
	r.back = true
	r.consumed--
	r.lastEmpty = r.prevEmpty
}

// next returns the next line, or io.EOF at the end of the file.
func (r *lineReader) next() (*line, error) {
	if r.back {
		r.back = false
		r.consume(&r.cur)
		return &r.cur, nil
	}
	r.buf = r.buf[:0]
	l := line{start: r.pos, prev: r.prev}
	var total int64
	var crs int
	var last byte // the last byte of the previous chunk of this line
	for {
		chunk, err := r.br.ReadSlice('\n')
		total += int64(len(chunk))
		r.pos += int64(len(chunk))
		for _, c := range chunk {
			switch {
			case c == 0:
				l.nul = true
			case c == '\r':
				crs++
			case c == '\t' || c == '\n':
			case c < 0x20 || c == 0x7f:
				l.ctl = true
			case c >= 0x80:
				l.high = true
			}
		}
		if room := r.max - len(r.buf); room > 0 {
			r.buf = append(r.buf, chunk[:min(room, len(chunk))]...)
		}
		switch {
		case err == bufio.ErrBufferFull:
			last = chunk[len(chunk)-1]
			continue
		case err == nil:
			l.ending = 1
			if len(chunk) >= 2 && chunk[len(chunk)-2] == '\r' || len(chunk) == 1 && last == '\r' {
				l.ending = 2
				crs--
			}
		case err == io.EOF:
			if total == 0 {
				return nil, io.EOF
			}
		default:
			return nil, err
		}
		break
	}
	l.n = total - int64(l.ending)
	l.bareCR = crs > 0
	if int64(len(r.buf)) > l.n {
		r.buf = r.buf[:l.n]
	}
	l.text = r.buf
	l.cut = int64(len(l.text)) < l.n
	r.prev = l.ending
	r.cur = l
	r.consume(&r.cur)
	return &r.cur, nil
}
