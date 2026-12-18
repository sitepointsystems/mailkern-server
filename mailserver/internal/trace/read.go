package trace

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// ReadSegment reads a segment: one event a line. A line that is not a valid event (too long, not JSON, an
// unknown field, a bad trace id, address or name, data that is not an object) is skipped and counted, and so is
// a last line without its line end, which a crash in the middle of a write leaves. It returns an error only
// when r fails.
func ReadSegment(r io.Reader) ([]Entry, int, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var out []Entry
	skipped := 0
	for {
		line, complete, err := readLine(br)
		if len(line) > 0 || !complete {
			if !complete {
				skipped++
			} else if e, ok := parseLine(line); ok {
				out = append(out, e)
			} else {
				skipped++
			}
		}
		if errors.Is(err, io.EOF) {
			return out, skipped, nil
		}
		if err != nil {
			return out, skipped, err
		}
	}
}

// readLine returns the next line without its "\n". complete is false for a line longer than MaxEventBytes
// (read past to its end) and for a last line without "\n".
func readLine(br *bufio.Reader) ([]byte, bool, error) {
	var buf []byte
	tooLong := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(chunk) > MaxEventBytes {
				tooLong, buf = true, nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err != nil: // the end, or a failure: what came last had no line end
			if len(buf) == 0 && !tooLong {
				return nil, true, err
			}
			return nil, false, err
		}
		if tooLong {
			return nil, false, nil
		}
		return buf[:len(buf)-1], true, nil
	}
}

// parseLine decodes one event strictly and holds it to the writer's rules.
func parseLine(line []byte) (Entry, bool) {
	var e Entry
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return Entry{}, false
	}
	var rest json.RawMessage
	if err := dec.Decode(&rest); !errors.Is(err, io.EOF) {
		return Entry{}, false // a second value, or anything else after the first
	}
	if checkFields(e.TraceID, e.Seq, e.At, e.Name, e.Tenant, e.Address) != nil {
		return Entry{}, false
	}
	var obj map[string]json.RawMessage
	d := bytes.TrimSpace(e.Data)
	if len(d) == 0 || d[0] != '{' || json.Unmarshal(d, &obj) != nil {
		return Entry{}, false
	}
	e.Data = d
	return e, true
}
