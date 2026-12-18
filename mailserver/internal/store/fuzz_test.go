package store

import (
	"bytes"
	"slices"
	"testing"
)

// Fuzzing (docs/MAILSERVER.md, section 0: every parser has a fuzz test): the index journal and folders.json.

func frames(recs ...record) []byte {
	var out []byte
	for _, r := range recs {
		f, _ := encodeFrame(r)
		out = append(out, f...)
	}
	return out
}

const seedBlob = "0123456789abcdef0123456789abcdef"

// FuzzReplay feeds a log. Whatever loads is a consistent folder, and its snapshot loads back to the same state.
func FuzzReplay(f *testing.F) {
	f.Add(frames(
		record{T: recHeader, UIDValidity: 7, UIDNext: 1},
		record{T: recAppend, UID: 1, Blob: seedBlob, Size: 10, Date: 1, ModSeq: 1, SpoolRef: "ABC"},
		record{T: recAppend, UID: 2, Blob: seedBlob, Size: 10, Date: 1, ModSeq: 2, Keywords: []string{"$Junk"}},
		record{T: recFlags, UID: 1, Flags: FlagSeen, ModSeq: 3},
		record{T: recExpunge, UID: 2, ModSeq: 4},
	))
	f.Add(append(frames(record{T: recHeader, UIDValidity: 7, UIDNext: 1}), 0, 0, 0, 9, 1, 2))
	f.Fuzz(func(t *testing.T, data []byte) {
		fo := newFolder(mbA.ID)
		_, _, err := readFrames(bytes.NewReader(data), true, func(r record) error { return fo.apply(r, false) })
		if err != nil || !fo.header {
			return
		}
		checkFolder(t, fo)
		var snap bytes.Buffer
		if err := fo.snapshot(func(r record) error {
			b, err := encodeFrame(r)
			snap.Write(b)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		back := newFolder(mbA.ID)
		if _, _, err := readFrames(bytes.NewReader(snap.Bytes()), false, func(r record) error { return back.apply(r, true) }); err != nil {
			t.Fatalf("the snapshot does not load: %v", err)
		}
		checkFolder(t, back)
		if back.uidNext != fo.uidNext || back.highest != fo.highest || len(back.msgs) != len(fo.msgs) || !slices.Equal(back.expunged, fo.expunged) {
			t.Fatalf("the snapshot differs: %+v / %+v", back, fo)
		}
		// replaying the log over its own snapshot (a crash before the log was cut) changes nothing
		if _, _, err := readFrames(bytes.NewReader(data), true, func(r record) error { return back.apply(r, false) }); err != nil {
			t.Fatalf("the log over its snapshot: %v", err)
		}
		if back.uidNext != fo.uidNext || back.highest != fo.highest || len(back.msgs) != len(fo.msgs) {
			t.Fatal("the log was applied twice")
		}
	})
}

// FuzzApplyRecords frames each line of its input as a record itself, so the fuzzer reaches the rules behind the
// checksum: whatever loads is consistent, its snapshot loads back, and the log over it changes nothing.
func FuzzApplyRecords(f *testing.F) {
	f.Add([]byte(`{"t":"header","uidvalidity":7,"uidnext":1}
{"t":"append","uid":1,"blob":"` + seedBlob + `","size":3,"date":1,"ms":1,"spool":"S1"}
{"t":"append","uid":5,"blob":"` + seedBlob + `","size":3,"date":1,"ms":2,"kw":["$Junk","a"]}
{"t":"flags","uid":5,"flags":3,"kw":["b"],"ms":3}
{"t":"expunge","uid":1,"ms":4}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var log []byte
		for _, line := range bytes.Split(data, []byte("\n")) {
			if len(line) == 0 || len(line) > maxRecord {
				continue
			}
			var head [frameHeader]byte
			putFrameHeader(head[:], line)
			log = append(append(log, head[:]...), line...)
		}
		fo := newFolder(mbA.ID)
		if _, _, err := readFrames(bytes.NewReader(log), true, func(r record) error { return fo.apply(r, false) }); err != nil || !fo.header {
			return
		}
		checkFolder(t, fo)
		var snap bytes.Buffer
		if err := fo.snapshot(func(r record) error {
			b, err := encodeFrame(r)
			snap.Write(b)
			return err
		}); err != nil {
			return // a record too large to frame is refused at write time
		}
		back := newFolder(mbA.ID)
		if _, _, err := readFrames(bytes.NewReader(snap.Bytes()), false, func(r record) error { return back.apply(r, true) }); err != nil {
			t.Fatalf("the snapshot does not load: %v", err)
		}
		if _, _, err := readFrames(bytes.NewReader(log), true, func(r record) error { return back.apply(r, false) }); err != nil {
			t.Fatalf("the log over its snapshot: %v", err)
		}
		checkFolder(t, back)
		if back.uidNext != fo.uidNext || back.highest != fo.highest || len(back.msgs) != len(fo.msgs) || !slices.Equal(back.expunged, fo.expunged) {
			t.Fatalf("the snapshot differs")
		}
	})
}

func checkFolder(t *testing.T, fo *folder) {
	t.Helper()
	kw := map[string]int{}
	for i, m := range fo.msgs {
		if i > 0 && m.UID <= fo.msgs[i-1].UID || m.UID >= fo.uidNext || m.ModSeq > fo.highest || m.ModSeq == 0 {
			t.Fatalf("message %+v in a folder with uidnext %d and modseq %d", m, fo.uidNext, fo.highest)
		}
		for _, k := range m.Keywords {
			kw[k]++
		}
	}
	if len(kw) != len(fo.keywords) || len(fo.keywords) > MaxKeywordsPerFolder {
		t.Fatalf("keyword counts %v, %v", kw, fo.keywords)
	}
	for i, r := range fo.expunged {
		if r[0] > r[1] || r[1] >= fo.uidNext || i > 0 && r[0] <= fo.expunged[i-1][1]+1 {
			t.Fatalf("expunged ranges %v", fo.expunged)
		}
	}
}

// FuzzFolderList feeds folders.json: what parses keeps every rule.
func FuzzFolderList(f *testing.F) {
	f.Add([]byte(`{"version":1,"last_uidvalidity":10,"folders":[{"id":"` + mbA.ID + `","name":"INBOX","role":"inbox","uidvalidity":10,"subscribed":true}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		l, err := parseFolderList(data)
		if err != nil {
			return
		}
		inbox := 0
		for _, fi := range l.Folders {
			if n, err := CheckFolderName(fi.Name); err != nil || n != fi.Name || !ValidStoreID(fi.ID) {
				t.Fatalf("%+v", fi)
			}
			if fi.Name == inboxName {
				inbox++
			}
		}
		if inbox != 1 {
			t.Fatalf("%d INBOX", inbox)
		}
	})
}
