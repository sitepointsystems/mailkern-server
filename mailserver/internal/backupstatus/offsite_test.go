// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backupstatus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The clock of these tests: the copies below ended before it.
var offsiteNow = time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)

const (
	goodCopy   = `{"finished_at":"2026-12-07T06:25:10Z","ok":true,"backup_finished_at":"2026-12-07T05:46:30Z"}`
	emptyCopy  = `{"finished_at":"2026-12-07T06:25:10Z","ok":true,"backup_finished_at":null}`
	failedCopy = `{"finished_at":"2026-12-07T12:25:10Z","ok":false,"backup_finished_at":null}`
)

func offsiteFile(last, good string) string {
	return `{"version":1,"last_copy":` + last + `,"last_good_copy":` + good + `}`
}

// offsiteStore is a store with this offsite.json.
func offsiteStore(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, Dir, OffsiteFile), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestTheOffsiteCopyIsReported(t *testing.T) {
	const good = goodCopy
	for name, c := range map[string]struct{ file, want string }{
		"good":                     {offsiteFile(goodCopy, goodCopy), `{"state":"recorded","last_copy":` + good + `,"last_good_copy":` + good + `}`},
		"failed after a good one":  {offsiteFile(failedCopy, goodCopy), `{"state":"recorded","last_copy":` + failedCopy + `,"last_good_copy":` + good + `}`},
		"failed, never a good one": {offsiteFile(failedCopy, `null`), `{"state":"recorded","last_copy":` + failedCopy + `}`},
		"a copy without a backup":  {offsiteFile(emptyCopy, emptyCopy), `{"state":"recorded","last_copy":` + emptyCopy + `,"last_good_copy":` + emptyCopy + `}`},
		"an old backup in a fresh copy": {
			strings.ReplaceAll(offsiteFile(goodCopy, goodCopy), "2026-12-07T05:46:30Z", "2026-12-01T05:46:30Z"),
			strings.ReplaceAll(`{"state":"recorded","last_copy":`+good+`,"last_good_copy":`+good+`}`, "2026-12-07T05:46:30Z", "2026-12-01T05:46:30Z"),
		},
		"spread over lines, with a field of a later version": {
			"{\n  \"version\": 1,\n  \"note\": \"x\",\n  \"last_copy\": " + goodCopy + ",\n  \"last_good_copy\": " + goodCopy + "\n}\n",
			`{"state":"recorded","last_copy":` + good + `,"last_good_copy":` + good + `}`,
		},
		"at the size limit": {offsiteFile(goodCopy, goodCopy) + strings.Repeat(" ", maxOffsiteFile-len(offsiteFile(goodCopy, goodCopy))), `{"state":"recorded","last_copy":` + good + `,"last_good_copy":` + good + `}`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(OffsiteOf(offsiteStore(t, c.file), offsiteNow))
			if err != nil || string(got) != c.want {
				t.Fatalf("%v\ngot  %s\nwant %s", err, got, c.want)
			}
		})
	}
}

func TestWithoutTheFileTheCopyIsNotReported(t *testing.T) {
	root := t.TempDir()
	if o := OffsiteOf(root, offsiteNow); o != (Offsite{State: StateNone}) {
		t.Fatalf("no backups/: %+v", o)
	}
	if err := RecordBackup(root, run(at, true, 1), nil); err != nil {
		t.Fatal(err)
	}
	if r := ReportOf(root); r.State != StateRecorded || r.Offsite != (Offsite{State: StateNone}) {
		t.Fatalf("%+v", r)
	}
}

func TestADamagedOffsiteFileIsUnreadable(t *testing.T) {
	swap := func(from, to string) string { return strings.ReplaceAll(offsiteFile(goodCopy, goodCopy), from, to) }
	for name, content := range map[string]string{
		"empty":                       "",
		"cut off":                     offsiteFile(goodCopy, goodCopy)[:120],
		"not json":                    "copy ok",
		"another shape":               `[]`,
		"two values":                  offsiteFile(goodCopy, goodCopy) + `{}`,
		"no version":                  `{"last_copy":` + goodCopy + `,"last_good_copy":` + goodCopy + `}`,
		"newer":                       swap(`"version":1`, `"version":2`),
		"no copy":                     `{"version":1}`,
		"only a good one":             `{"version":1,"last_good_copy":` + goodCopy + `}`,
		"no result":                   swap(`"ok":true,`, ``),
		"a result in words":           swap(`"ok":true`, `"ok":"yes"`),
		"no time":                     swap(`"finished_at":"2026-12-07T06:25:10Z",`, ``),
		"a time in words":             swap("2026-12-07T06:25:10Z", "Mon Dec  7 06:25:10 UTC 2026"),
		"a time with an offset":       swap("2026-12-07T06:25:10Z", "2026-12-07T06:25:10+00:00"),
		"a time with a fraction":      swap("2026-12-07T06:25:10Z", "2026-12-07T06:25:10.5Z"),
		"a time as a number":          swap(`"2026-12-07T06:25:10Z"`, `1796624710`),
		"a time of no clock":          swap("2026-12-07T05:46:30Z", "0001-01-01T00:00:00Z"),
		"an empty backup time":        swap("2026-12-07T05:46:30Z", ""),
		"a copy in the future":        swap("2026-12-07T06:25:10Z", "2026-12-07T12:35:01Z"),
		"a backup newer than it":      swap("2026-12-07T05:46:30Z", "2026-12-07T06:25:11Z"),
		"good, without the last good": offsiteFile(goodCopy, `null`),
		"good is not":                 offsiteFile(failedCopy, failedCopy),
		"good is another":             offsiteFile(goodCopy, strings.Replace(goodCopy, "06:25:10", "06:25:09", 1)),
		"good has another backup":     offsiteFile(goodCopy, emptyCopy),
		"good is newer":               offsiteFile(failedCopy, strings.Replace(goodCopy, "06:25:10", "12:25:11", 1)),
		"failed, with a backup":       offsiteFile(strings.Replace(goodCopy, "true", "false", 1), `null`),
		"too large":                   offsiteFile(goodCopy, goodCopy) + strings.Repeat(" ", maxOffsiteFile),
	} {
		t.Run(name, func(t *testing.T) {
			root := offsiteStore(t, content)
			if o := OffsiteOf(root, offsiteNow); o != (Offsite{State: StateUnreadable}) {
				t.Fatalf("%+v", o)
			}
			// the backups' own status is told all the same
			if err := RecordBackup(root, run(at, true, 1), nil); err != nil {
				t.Fatal(err)
			}
			if r := ReportOf(root); r.State != StateRecorded || !r.LastGood.OK || (r.Offsite.State != StateUnreadable && name != "a copy in the future") { // ReportOf has the real clock
				t.Fatalf("%+v", r)
			}
		})
	}
	// a copy a few minutes ahead of this clock is taken
	if o := OffsiteOf(offsiteStore(t, strings.ReplaceAll(offsiteFile(goodCopy, goodCopy), "2026-12-07T06:25:10Z", "2026-12-07T12:35:00Z")), offsiteNow); o.State != StateRecorded {
		t.Fatalf("%+v", o)
	}
}

// Only a file is read: never what a link points at, and nothing that is no file.
func TestTheOffsiteFileIsNeverFollowed(t *testing.T) {
	root := offsiteStore(t, offsiteFile(goodCopy, goodCopy))
	p := filepath.Join(root, Dir, OffsiteFile)
	elsewhere := filepath.Join(root, "elsewhere.json")
	if err := os.Rename(p, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, p); err != nil {
		t.Fatal(err)
	}
	if o := OffsiteOf(root, offsiteNow); o != (Offsite{State: StateUnreadable}) {
		t.Fatalf("%+v", o)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if o := OffsiteOf(root, offsiteNow); o != (Offsite{State: StateUnreadable}) {
		t.Fatalf("%+v", o)
	}
}

func FuzzParseOffsite(f *testing.F) {
	f.Add([]byte(offsiteFile(goodCopy, goodCopy)))
	f.Add([]byte(offsiteFile(failedCopy, `null`)))
	f.Add([]byte(`{"version":1,"last_copy":{}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		o, err := parseOffsite(data, offsiteNow)
		if err != nil {
			return
		}
		if o.State != StateRecorded || o.LastCopy == nil || o.LastCopy.OK && o.LastGood == nil || o.LastGood != nil && !o.LastGood.OK {
			t.Fatalf("%q: %+v", data, o)
		}
		for _, c := range []*Copy{o.LastCopy, o.LastGood} {
			if c != nil && (c.Finished.After(offsiteNow.Add(offsiteSkew)) || c.BackupFinished != nil && c.BackupFinished.After(c.Finished)) {
				t.Fatalf("%q: %+v", data, c)
			}
		}
	})
}
