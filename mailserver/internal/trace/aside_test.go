// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package trace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An event set aside is kept whole in a file of its own, outside the segments, for AsideAge and at most MaxAside.
func TestAnEventSetAsideIsKeptAndThenGoes(t *testing.T) {
	dir := t.TempDir()
	j, err := Open(DefaultConfig(dir), quiet())
	if err != nil {
		t.Fatal(err)
	}
	e := Entry{TraceID: msg1, Seq: 7, At: at, Name: Rcpt, Address: "one@example.com", Data: json.RawMessage(`{"code":250}`)}
	for range 2 {
		if err := j.SetAside(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.SetAside(Entry{TraceID: "../escape", Seq: 1, At: at, Name: Rcpt, Data: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("a name that is not a trace id")
	}
	name := filepath.Join(dir, asideDir, fmt.Sprintf("%s-7.json", msg1))
	body, err := os.ReadFile(name)
	var got Entry
	if err != nil || json.Unmarshal(body, &got) != nil || got.Address != e.Address || got.Seq != 7 || string(got.Data) != `{"code":250}` {
		t.Fatalf("%s %v", body, err)
	}
	if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	if files, _ := os.ReadDir(filepath.Join(dir, asideDir)); len(files) != 1 {
		t.Fatalf("%d files", len(files))
	}
	if names, err := j.Segments(); err != nil || len(names) != 0 || j.Status().Bytes != 0 {
		t.Fatalf("%v %v", names, err)
	}

	old := time.Now().Add(-AsideAge - time.Hour)
	if err := os.Chtimes(name, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(DefaultConfig(dir), quiet()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatalf("still there after its time: %v", err)
	}

	for i := range MaxAside + 2 {
		p := filepath.Join(dir, asideDir, fmt.Sprintf("%s-%d.json", msg1, i+1))
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-time.Hour + time.Duration(i)*time.Second)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	j.pruneAside()
	files, err := os.ReadDir(filepath.Join(dir, asideDir))
	if err != nil || len(files) != MaxAside {
		t.Fatalf("%d %v", len(files), err)
	}
	if _, err := os.Stat(filepath.Join(dir, asideDir, msg1+"-1.json")); !os.IsNotExist(err) {
		t.Fatal("the oldest is still there")
	}
}
