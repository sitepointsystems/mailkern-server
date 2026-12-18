package store

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

// The folder index's journal (docs/MAILSERVER.md, section 2, "The index"). Each record is a frame:
//
//	4 bytes  payload length, big-endian, 1 to maxRecord
//	4 bytes  CRC-32C (Castagnoli) of the payload
//	payload  one JSON object, a record
//
// index.log is a sequence of frames appended since the last snapshot; index.snap is a complete sequence written
// at once (a header, the live messages, the expunged ranges) and renamed into place.

const (
	frameHeader = 8
	maxRecord   = 64 << 10
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Record kinds.
const (
	recHeader   = "header"
	recAppend   = "append"
	recFlags    = "flags"
	recExpunge  = "expunge"
	recExpunged = "expunged" // snapshot only: the expunged UIDs as ranges
)

// record is one journal entry. Which fields a kind uses is checked by the folder when it applies the record.
type record struct {
	T    string `json:"t"`
	UID  uint32 `json:"uid,omitempty"`
	Blob string `json:"blob,omitempty"`
	Size int64  `json:"size,omitempty"`
	Date int64  `json:"date,omitempty"` // the internal date, Unix seconds
	// Added, on append records: when the message came into this folder, Unix seconds (M8.3: a Trash or Junk
	// folder's retention counts from it). Records from before it have none.
	Added       int64       `json:"added,omitempty"`
	Flags       Flag        `json:"flags,omitempty"`
	Keywords    []string    `json:"kw,omitempty"`
	ModSeq      uint64      `json:"ms,omitempty"`
	SpoolRef    string      `json:"spool,omitempty"`
	UIDValidity uint32      `json:"uidvalidity,omitempty"`
	UIDNext     uint32      `json:"uidnext,omitempty"`
	Ranges      [][2]uint32 `json:"ranges,omitempty"`
	// threads (threads.go), on append records: the thread's id, and the keys of the Message-ID, the references
	// and the base subject
	Thread     string   `json:"th,omitempty"`
	ThreadID   string   `json:"tid,omitempty"`
	ThreadRefs []string `json:"trefs,omitempty"`
	ThreadSubj string   `json:"tsubj,omitempty"`
}

// encodeFrame makes the frame of one record.
func encodeFrame(r record) ([]byte, error) {
	payload, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if len(payload) > maxRecord {
		return nil, errors.New("store: a journal record is larger than 64 KiB")
	}
	out := make([]byte, frameHeader, frameHeader+len(payload))
	putFrameHeader(out, payload)
	return append(out, payload...), nil
}

func putFrameHeader(head, payload []byte) {
	binary.BigEndian.PutUint32(head[0:4], uint32(len(payload)))
	binary.BigEndian.PutUint32(head[4:8], crc32.Checksum(payload, castagnoli))
}

// errCorrupt is a journal that cannot be trusted: a bad record that is not the last one, or a record that does
// not apply. The folder stops; mk-admin check (a later slice) decides what to do.
var errCorrupt = errors.New("store: the folder index is damaged")

// readFrames reads frames from r and calls apply for each record. A torn last frame (incomplete, or with a bad
// checksum and nothing after it) ends the reading cleanly: good is the length of the frames before it, so the
// log can be cut there. With torn false (a snapshot), any bad frame is corruption.
func readFrames(r io.Reader, tornAllowed bool, apply func(record) error) (good int64, torn bool, err error) {
	br := bufio.NewReaderSize(r, 64<<10)
	head := make([]byte, frameHeader)
	payload := make([]byte, maxRecord)
	for {
		n, err := io.ReadFull(br, head)
		if errors.Is(err, io.EOF) {
			return good, false, nil
		}
		if err != nil { // a partial header
			if tornAllowed && n > 0 {
				return good, true, nil
			}
			return good, false, fmt.Errorf("%w: a partial record at byte %d", errCorrupt, good)
		}
		size := binary.BigEndian.Uint32(head[0:4])
		sum := binary.BigEndian.Uint32(head[4:8])
		bad := size == 0 || size > maxRecord
		var body []byte
		if !bad {
			body = payload[:size]
			if _, err := io.ReadFull(br, body); err != nil {
				if tornAllowed {
					return good, true, nil
				}
				return good, false, fmt.Errorf("%w: a partial record at byte %d", errCorrupt, good)
			}
			bad = crc32.Checksum(body, castagnoli) != sum
		}
		if bad {
			// the last record, torn by a crash, is dropped; anything after it means damage in the middle
			if _, err := br.Peek(1); tornAllowed && errors.Is(err, io.EOF) {
				return good, true, nil
			}
			return good, false, fmt.Errorf("%w: a bad record at byte %d", errCorrupt, good)
		}
		var rec record
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rec); err != nil || dec.More() {
			return good, false, fmt.Errorf("%w: an unreadable record at byte %d", errCorrupt, good)
		}
		if err := apply(rec); err != nil {
			return good, false, fmt.Errorf("%w: at byte %d: %v", errCorrupt, good, err)
		}
		good += frameHeader + int64(size)
	}
}
