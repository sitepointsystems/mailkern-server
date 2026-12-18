package reportin

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"sort"
)

var (
	gzipMagic = []byte{0x1f, 0x8b}
	zipMagic  = []byte("PK\x03\x04")
	utf8BOM   = []byte{0xef, 0xbb, 0xbf}
)

// unpack opens a report attachment: gunzipped, the one entry of a zip, or as it is. What it gives can be read
// for at most the unpacked limit; beyond it the reader fails with a *Refusal.
func unpack(data []byte) (io.ReadCloser, error) {
	limit := unpackLimit(len(data))
	switch {
	case bytes.HasPrefix(data, gzipMagic):
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, refuse("the gzip header is not valid")
		}
		return &bounded{r: zr, c: zr, left: limit}, nil
	case bytes.HasPrefix(data, zipMagic):
		return unzip(data, limit)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// unpackLimit is MaxUnpackedBytes or MaxRatio times the packed size, whichever is less.
func unpackLimit(packed int) int64 {
	return min(int64(MaxUnpackedBytes), int64(MaxRatio)*int64(packed))
}

// unzip opens the one file of a zip archive. The end of the central directory is read first, by us, so an archive
// of many entries is refused before archive/zip allocates one for each.
func unzip(data []byte, limit int64) (io.ReadCloser, error) {
	if n, ok := zipEntries(data); !ok {
		return nil, refuse("the zip archive's directory is not valid")
	} else if n != 1 {
		return nil, refuse("the zip archive has %d entries, not one", n)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(zr.File) != 1 {
		return nil, refuse("the zip archive is not valid")
	}
	f := zr.File[0]
	switch {
	case f.FileInfo().IsDir():
		return nil, refuse("the zip archive holds a folder")
	case f.Method != zip.Store && f.Method != zip.Deflate:
		return nil, refuse("the zip entry is compressed with method %d", f.Method)
	case f.UncompressedSize64 > uint64(limit):
		return nil, refuse("the zip entry says it unpacks to more than %d bytes", limit)
	case f.Flags&0x1 != 0:
		return nil, refuse("the zip entry is encrypted")
	}
	// archive/zip checks the CRC-32 at the end; the bound holds whatever the header claims
	rc, err := f.Open()
	if err != nil {
		return nil, refuse("the zip entry cannot be opened")
	}
	return &bounded{r: rc, c: rc, left: limit}, nil
}

// zipEntries reads the end of central directory record (APPNOTE 4.3.16): the entries it counts. A ZIP64 archive,
// a split archive or one whose record is missing is not valid here.
func zipEntries(data []byte) (int, bool) {
	const eocd = 22
	if len(data) < eocd {
		return 0, false
	}
	// the record is at most 22 bytes plus a 65,535-byte comment from the end
	from := max(0, len(data)-eocd-0xffff)
	for i := len(data) - eocd; i >= from; i-- {
		if binary.LittleEndian.Uint32(data[i:]) != 0x06054b50 {
			continue
		}
		disk, cdDisk := binary.LittleEndian.Uint16(data[i+4:]), binary.LittleEndian.Uint16(data[i+6:])
		onDisk, total := binary.LittleEndian.Uint16(data[i+8:]), binary.LittleEndian.Uint16(data[i+10:])
		comment := int(binary.LittleEndian.Uint16(data[i+20:]))
		if disk != 0 || cdDisk != 0 || onDisk != total || total == 0xffff || i+eocd+comment != len(data) {
			return 0, false
		}
		return int(total), true
	}
	return 0, false
}

// bounded reads at most left bytes of r and fails with a *Refusal past them; decompression errors are refusals too.
type bounded struct {
	r    io.Reader
	c    io.Closer
	left int64
}

func (b *bounded) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// one byte more decides whether it ends here or goes on
		var one [1]byte
		n, err := b.r.Read(one[:])
		if n > 0 {
			return 0, refuse("the report unpacks to more than its limit")
		}
		return 0, packErr(err)
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, packErr(err)
}

func (b *bounded) Close() error { return b.c.Close() }

func packErr(err error) error {
	switch {
	case err == nil || errors.Is(err, io.EOF):
		return err
	case errors.Is(err, gzip.ErrChecksum), errors.Is(err, gzip.ErrHeader), errors.Is(err, zip.ErrChecksum),
		errors.Is(err, io.ErrUnexpectedEOF):
		return refuse("the packed report is damaged")
	}
	var ce flate.CorruptInputError
	if errors.As(err, &ce) {
		return refuse("the packed report is damaged")
	}
	var r *Refusal
	if errors.As(err, &r) {
		return err
	}
	return refuse("the packed report cannot be read")
}

// peeker is the unpacked content, its UTF-8 byte order mark skipped.
type peeker struct{ *bufio.Reader }

func newPeeker(r io.Reader) *peeker { return &peeker{bufio.NewReaderSize(r, 64<<10)} }

// firstNonSpace is the first byte that is not white space, without consuming it.
func (p *peeker) firstNonSpace() (byte, error) {
	if b, err := p.Peek(3); err == nil && bytes.Equal(b, utf8BOM) {
		_, _ = p.Discard(3)
	}
	for {
		b, err := p.Peek(1)
		if err != nil {
			return 0, err
		}
		switch b[0] {
		case ' ', '\t', '\r', '\n':
			_, _ = p.Discard(1)
		default:
			return b[0], nil
		}
	}
}

// sortRows puts the largest count first, keeping the order of equal ones.
func sortRows(r []Row) {
	sort.SliceStable(r, func(i, j int) bool { return r[i].Count > r[j].Count })
}
