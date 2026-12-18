// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/searchindex"
)

// The files of a mailbox's word index (docs/SEARCH-INDEX.md, 4.1), read without changing anything: the index itself
// (search.go) and its check (searchadmin.go) both start here.

const (
	// searchVersion is the manifest's. Raise it when the words or rows package mailtext gives for a message change:
	// an index of another version is made anew. 2: the row holds the subscription flag and sender (#1156).
	searchVersion     = 2
	maxSearchManifest = 64 << 10
	maxSearchSegments = 1024
	// maxSearchRecord is above the largest record: mailtext.MaxWords words of the longest length in all six fields.
	maxSearchRecord = 16 << 20
)

// searchManifest is manifest.json: the segments the index is made of. A segment it does not name is no part of it.
// ID is another random one each time the file is written, so a process sees that another one wrote it since: the
// file's own inode and time can come back within one tick of the clock.
type searchManifest struct {
	Version  int      `json:"version"`
	ID       string   `json:"id,omitempty"`
	Segments []string `json:"segments"`
}

// errSearchOutdated is a manifest of an earlier version: an index this program made before, which it makes anew.
var errSearchOutdated = errors.New("an index of an earlier version")

func parseSearchManifest(data []byte) (searchManifest, error) {
	var m searchManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return m, errors.New("text after the manifest")
	}
	if m.Version >= 1 && m.Version < searchVersion {
		return m, fmt.Errorf("%w: version %d, not %d", errSearchOutdated, m.Version, searchVersion)
	}
	if m.Version != searchVersion {
		return m, fmt.Errorf("version %d, not %d", m.Version, searchVersion)
	}
	if len(m.Segments) > maxSearchSegments {
		return m, errors.New("too many segments")
	}
	seen := map[string]bool{}
	for _, id := range m.Segments {
		if !validSegmentID(id) || seen[id] {
			return m, errors.New("a segment's name is not in its form, or there twice")
		}
		seen[id] = true
	}
	return m, nil
}

// validSegmentID reports whether s is a segment's id: 16 lower-case hex characters.
func validSegmentID(s string) bool { return len(s) == 16 && ValidBlobID(s+s) }

func newSegmentID() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// searchID is a blob id as the index holds it.
func searchID(blob string) (id searchindex.ID, ok bool) {
	if !ValidBlobID(blob) {
		return id, false
	}
	_, err := hex.Decode(id[:], []byte(blob))
	return id, err == nil
}

// searchRecord is one message in fresh.log: a frame as in a folder's journal (journal.go) around this JSON.
type searchRecord struct {
	Blob string          `json:"blob"`
	Row  searchindex.Row `json:"row"`
	Keys []string        `json:"keys"`
}

func encodeSearchRecord(r searchRecord) ([]byte, error) {
	payload, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if len(payload) > maxSearchRecord {
		return nil, errors.New("store: a message's record is too large for the search index")
	}
	out := make([]byte, frameHeader, frameHeader+len(payload))
	putFrameHeader(out, payload)
	return append(out, payload...), nil
}

func decodeSearchRecord(payload []byte) (r searchRecord, ok bool) {
	if json.Unmarshal(payload, &r) != nil || !ValidBlobID(r.Blob) {
		return r, false
	}
	return r, !slices.ContainsFunc(r.Keys, func(k string) bool { return k == "" || len(k) > searchindex.MaxKeyBytes })
}

// readSearchRecords reads records up to the end or the first bad one; good is the length of those before it. The
// journal is not fsynced, so a crash can lose or garble any part of its end: what follows a bad record is dropped,
// and the reconcile finds its messages again. An error is the disk's.
func readSearchRecords(r io.Reader) (records []searchRecord, good int64, err error) {
	br := bufio.NewReaderSize(r, 64<<10)
	head := make([]byte, frameHeader)
	for {
		if _, err := io.ReadFull(br, head); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return records, good, nil
		} else if err != nil {
			return nil, 0, err
		}
		size := int64(binary.BigEndian.Uint32(head[0:4]))
		if size == 0 || size > maxSearchRecord {
			return records, good, nil
		}
		payload, err := io.ReadAll(io.LimitReader(br, size)) // grows with what is there, not with what the length says
		if err != nil {
			return nil, 0, err
		}
		if int64(len(payload)) != size || crc32.Checksum(payload, castagnoli) != binary.BigEndian.Uint32(head[4:8]) {
			return records, good, nil
		}
		rec, ok := decodeSearchRecord(payload)
		if !ok {
			return records, good, nil
		}
		records = append(records, rec)
		good += frameHeader + size
	}
}

// searchSegment is an open segment file.
type searchSegment struct {
	*searchindex.Segment
	id   string
	size int64
	file io.Closer
}

// openSearchFile opens a file of the index and gives its size. Anything there that is not a regular file is
// ErrCorrupt.
func (s *Store) openSearchFile(l Loc) (io.ReadCloser, int64, error) {
	p, err := Path(s.root, l)
	if err != nil {
		return nil, 0, err
	}
	info, err := s.fs.Lstat(p)
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%w: not a regular file", searchindex.ErrCorrupt)
	}
	f, err := s.fs.Open(p)
	return f, info.Size(), err
}

func (s *Store) openSegment(mb Mailbox, id string) (*searchSegment, error) {
	f, size, err := s.openSearchFile(Loc{Kind: KindSearchSegment, Mailbox: mb, Segment: id})
	if err != nil {
		return nil, err
	}
	r, ok := f.(io.ReaderAt)
	if !ok {
		f.Close()
		return nil, errors.New("store: a segment cannot be read at an offset")
	}
	seg, err := searchindex.Open(r, size)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &searchSegment{Segment: seg, id: id, size: size, file: f}, nil
}

// searchFiles is what is on disk of a mailbox's index.
type searchFiles struct {
	manifest []byte // as it is in the file; nil without one
	valid    bool   // the manifest can be read; without one there is no index
	outdated bool   // the manifest is of an earlier version: not damage, the index is made anew
	segments []*searchSegment
	records  []searchRecord // of fresh.log, up to the first bad one
	logGood  int64          // their length
	logSize  int64          // the length of fresh.log; -1 without one
	extra    []string       // the segment files that are no part of the index: not named, or damaged
	unknown  int            // what is in search/ and not the store's; left there
	damaged  []string       // what is wrong, for people
}

func (f *searchFiles) close() {
	for _, sg := range f.segments {
		sg.file.Close()
	}
}

// readSearch reads a mailbox's index. Damage is in the answer; an error is the disk's, or a link in the place of the
// directory or the journal. The caller closes the segments.
func (s *Store) readSearch(mb Mailbox) (_ *searchFiles, err error) {
	dir, err := Path(s.root, Loc{Kind: KindSearch, Mailbox: mb})
	if err != nil {
		return nil, err
	}
	if err := s.realDirs(dir); err != nil {
		return nil, err
	}
	out := &searchFiles{logSize: -1}
	defer func() {
		if err != nil {
			out.close()
			err = fmt.Errorf("store: the search index: %w", err)
		}
	}()

	var m searchManifest
	f, _, err := s.openSearchFile(Loc{Kind: KindSearchManifest, Mailbox: mb})
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case errors.Is(err, searchindex.ErrCorrupt):
		out.damaged = append(out.damaged, "manifest.json: not a regular file")
	case err != nil:
		return nil, err
	default:
		out.manifest, err = io.ReadAll(io.LimitReader(f, maxSearchManifest+1))
		f.Close()
		if err != nil {
			return nil, err
		}
		perr := errors.New("too large")
		if len(out.manifest) <= maxSearchManifest {
			m, perr = parseSearchManifest(out.manifest)
		}
		switch {
		case errors.Is(perr, errSearchOutdated):
			m, out.outdated = searchManifest{}, true
		case perr != nil:
			m = searchManifest{}
			out.damaged = append(out.damaged, "manifest.json: "+perr.Error())
		}
		out.valid = perr == nil
	}

	for _, id := range m.Segments {
		sg, err := s.openSegment(mb, id)
		switch {
		case err == nil:
			out.segments = append(out.segments, sg)
		case errors.Is(err, fs.ErrNotExist):
			out.damaged = append(out.damaged, "segment "+id+": missing")
		case errors.Is(err, searchindex.ErrCorrupt):
			out.damaged = append(out.damaged, "segment "+id+": "+err.Error())
		default:
			return nil, err
		}
	}

	f, size, err := s.openSearchFile(Loc{Kind: KindSearchLog, Mailbox: mb})
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		out.logSize = size
		out.records, out.logGood, err = readSearchRecords(f)
		f.Close()
		if err != nil {
			return nil, err
		}
	}

	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		id, isSeg := strings.CutPrefix(e.Name(), "seg-")
		id, isSix := strings.CutSuffix(id, ".six")
		switch {
		case isSeg && isSix && validSegmentID(id):
			if !slices.ContainsFunc(out.segments, func(sg *searchSegment) bool { return sg.id == id }) {
				out.extra = append(out.extra, id)
			}
		case e.Name() != "manifest.json" && e.Name() != "fresh.log":
			out.unknown++
		}
	}
	return out, nil
}
