// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backupstatus

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var at = time.Date(2026, 12, 7, 5, 45, 0, 0, time.UTC)

func ids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%08x-1111-4111-8111-111111111111", i)
	}
	return out
}

func run(start time.Time, ok bool, tenants int) Backup {
	return Backup{Started: start, Finished: start.Add(90 * time.Second), OK: ok, Tenants: tenants, Bytes: 1234}
}

func TestAFailedRunKeepsTheLastGoodOne(t *testing.T) {
	root := t.TempDir()
	if r := ReportOf(root); r.State != StateNone || r.LastBackup != nil {
		t.Fatalf("%+v", r)
	}
	if err := RecordBackup(root, run(at, true, 2), nil); err != nil {
		t.Fatal(err)
	}
	if err := RecordCheck(root, Check{Started: at, Finished: at.Add(time.Second), OK: true, Missing: 1}); err != nil {
		t.Fatal(err)
	}
	later := at.Add(6 * time.Hour)
	if err := RecordBackup(root, run(later, false, 2), ids(1)); err != nil {
		t.Fatal(err)
	}
	if err := RecordCheck(root, Check{Started: later, Finished: later, Damaged: 3}); err != nil {
		t.Fatal(err)
	}
	r := ReportOf(root)
	if r.State != StateRecorded || r.LastBackup.OK || r.LastBackup.Failed != 1 || r.LastBackup.FailedIDs[0] != ids(1)[0] || !r.LastBackup.Started.Equal(later) {
		t.Fatalf("%+v", r.LastBackup)
	}
	if !r.LastGood.OK || !r.LastGood.Finished.Equal(at.Add(90*time.Second)) || r.LastGood.Tenants != 2 || r.LastGood.Bytes != 1234 {
		t.Fatalf("%+v", r.LastGood)
	}
	if r.LastCheck.OK || r.LastCheck.Damaged != 3 || !r.LastGoodCheck.OK || r.LastGoodCheck.Missing != 1 || !r.LastGoodCheck.Started.Equal(at) {
		t.Fatalf("%+v %+v", r.LastCheck, r.LastGoodCheck)
	}
	info, err := os.Stat(filepath.Join(root, Dir, File))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(root, Dir)); len(entries) != 1 {
		t.Fatalf("a temporary file is left: %v", entries)
	}
}

// /healthz is read to 16 KiB: with every one of 1,000 tenants failed, or more, the report stays far below it.
func TestTheReportStaysSmall(t *testing.T) {
	root := t.TempDir()
	if err := RecordBackup(root, run(at, true, 1000), nil); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1000, 2500} {
		if err := RecordBackup(root, run(at, false, n), ids(n)); err != nil {
			t.Fatal(err)
		}
		s, err := Read(root)
		if err != nil || len(s.LastBackup.FailedIDs) != MaxStoredIDs || s.LastBackup.Failed != n {
			t.Fatalf("%d: %v", n, err)
		}
		r := ReportOf(root)
		body, err := json.Marshal(r)
		if err != nil || len(body) > 2048 {
			t.Fatalf("%d bytes, %v", len(body), err)
		}
		if len(r.LastBackup.FailedIDs) != MaxReportedIDs || r.LastBackup.Failed != n || r.LastGood == nil {
			t.Fatalf("%s", body)
		}
	}
}

func TestAnUnreadableStatusIsSaidAndReplaced(t *testing.T) {
	times := `"started_at":"2026-12-07T05:45:00Z","finished_at":"2026-12-07T05:46:00Z"`
	for name, content := range map[string]string{
		"empty":         "",
		"not json":      "backup ok",
		"another shape": `[]`,
		"no version":    `{"last_backup":{` + times + `}}`,
		"newer":         `{"version":2}`,
		"no times":      `{"version":1,"last_backup":{"ok":true}}`,
		"not an id":     `{"version":1,"last_backup":{` + times + `,"failed":1,"failed_ids":["someone@example.com"]}}`,
		"good is not":   `{"version":1,"last_good_backup":{` + times + `,"ok":false}}`,
		"negative":      `{"version":1,"last_check":{` + times + `,"missing":-1}}`,
		"too large":     `{"version":1}` + strings.Repeat(" ", maxFile),
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, Dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, Dir, File), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if r := ReportOf(root); r != (Report{State: StateUnreadable, Offsite: Offsite{State: StateNone}}) {
				t.Fatalf("%+v", r)
			}
			if err := RecordBackup(root, run(at, true, 1), nil); err != nil {
				t.Fatal(err)
			}
			if r := ReportOf(root); r.State != StateRecorded || !r.LastGood.OK {
				t.Fatalf("%+v", r)
			}
		})
	}
	// a directory in its place cannot be replaced: the write fails and says so
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, Dir, File), 0o700); err != nil {
		t.Fatal(err)
	}
	if r := ReportOf(root); r.State != StateUnreadable {
		t.Fatalf("%+v", r)
	}
	if err := RecordBackup(root, run(at, true, 1), nil); err == nil {
		t.Fatal("no error")
	}
}

func TestNoStoreIsMade(t *testing.T) {
	root := filepath.Join(t.TempDir(), "none")
	if err := RecordCheck(root, Check{Started: at, Finished: at}); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); err == nil {
		t.Fatal("the store was made")
	}
}
