package depspolicy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const emptyTable = "# Dependencies\n\n" + TableHeading + "\n\n| Module | Version | Licence | Why | Approved |\n|---|---|---|---|---|\n"

func tableWith(rows ...string) []byte {
	return []byte(emptyTable + strings.Join(rows, "\n") + "\n")
}

// The guard itself: the repository's own go.mod, go.sum and DEPENDENCIES.md agree.
func TestTheModuleRequiresNothingDependenciesMdDoesNotList(t *testing.T) {
	root := filepath.Join("..", "..")
	goMod := read(t, filepath.Join(root, "go.mod"), true)
	goSum := read(t, filepath.Join(root, "go.sum"), false)
	deps := read(t, filepath.Join(root, "DEPENDENCIES.md"), true)
	if err := Check(goMod, goSum, deps); err != nil {
		t.Fatalf("go.mod, go.sum and DEPENDENCIES.md disagree:\n%v", err)
	}
}

func TestAModuleWithoutARowIsRefused(t *testing.T) {
	goMod := []byte("module example.com/m\n\ngo 1.27.4\n\nrequire example.org/lib v1.2.3\n")
	err := Check(goMod, nil, []byte(emptyTable))
	wantError(t, err, "go.mod requires example.org/lib v1.2.3, which has no row in DEPENDENCIES.md")
}

func TestAnIndirectModuleInABlockCountsToo(t *testing.T) {
	goMod := []byte("module example.com/m\n\nrequire (\n\texample.org/a v1.0.0\n\texample.org/b v0.3.0 // indirect\n)\n")
	err := Check(goMod, nil, tableWith("| `example.org/a` | v1.0.0 | MIT | x | 2026-12-05 |"))
	wantError(t, err, "example.org/b v0.3.0, which has no row")
}

func TestAListedModuleAtTheApprovedVersionPasses(t *testing.T) {
	goMod := []byte("module example.com/m\n\nrequire example.org/a v1.0.0\n")
	goSum := []byte("example.org/a v1.0.0 h1:abc=\nexample.org/a v1.0.0/go.mod h1:def=\n")
	if err := Check(goMod, goSum, tableWith("| `example.org/a` | `v1.0.0` | MIT | x | 2026-12-05 |")); err != nil {
		t.Fatalf("expected no problem, got %v", err)
	}
}

func TestAnotherVersionThanTheApprovedOneIsRefused(t *testing.T) {
	goMod := []byte("module example.com/m\n\nrequire example.org/a v1.1.0\n")
	err := Check(goMod, nil, tableWith("| `example.org/a` | v1.0.0 | MIT | x | 2026-12-05 |"))
	wantError(t, err, "but DEPENDENCIES.md approved v1.0.0")
}

func TestARowForAModuleNoLongerRequiredIsRefused(t *testing.T) {
	err := Check([]byte("module example.com/m\n"), nil, tableWith("| `example.org/a` | v1.0.0 | MIT | x | 2026-12-05 |"))
	wantError(t, err, "DEPENDENCIES.md lists example.org/a, which go.mod does not require")
}

func TestAModuleOnlyInGoSumIsRefused(t *testing.T) {
	err := Check([]byte("module example.com/m\n"), []byte("example.org/hidden v1.0.0 h1:abc=\n"), []byte(emptyTable))
	wantError(t, err, "go.sum names example.org/hidden")
}

func TestLinesTheParserDoesNotUnderstandAreErrorsNotSkipped(t *testing.T) {
	cases := map[string]string{
		"unknown directive":   "module example.com/m\nrequires example.org/a v1.0.0\n",
		"no version":          "module example.com/m\nrequire example.org/a\n",
		"not a version":       "module example.com/m\nrequire example.org/a 1.0.0\n",
		"extra token":         "module example.com/m\nrequire example.org/a v1.0.0 extra\n",
		"unclosed block":      "module example.com/m\nrequire (\n\texample.org/a v1.0.0\n",
		"bad line in a block": "module example.com/m\nrequire (\n\texample.org/a\n)\n",
		"NUL byte":            "module example.com/m\x00\n",
		"too large":           strings.Repeat("// padding\n", MaxFileBytes/10),
	}
	for name, goMod := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseGoMod([]byte(goMod)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestTheTableMustBeThereAndWellFormed(t *testing.T) {
	cases := map[string]string{
		"no heading":        "# Dependencies\n",
		"no separator":      TableHeading + "\n\n| Module | Version |\n",
		"path not quoted":   emptyTable + "| example.org/a | v1.0.0 | MIT | x | y |\n",
		"listed twice":      emptyTable + "| `example.org/a` | v1.0.0 | | | |\n| `example.org/a` | v1.0.0 | | | |\n",
		"text in the table": emptyTable + "some text\n",
		"heading twice":     emptyTable + "\n" + TableHeading + "\n",
	}
	for name, deps := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseDependencies([]byte(deps)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestTheTableEndsAtTheNextHeading(t *testing.T) {
	rows, err := ParseDependencies([]byte(emptyTable + "\n## Refused modules\n\n| `example.org/no` | v1.0.0 |\n"))
	if err != nil || len(rows) != 0 {
		t.Fatalf("expected no rows and no error, got %v, %v", rows, err)
	}
}

// FuzzParseGoMod: whatever the input, the parser never panics, stays within its limits, and anything it
// accepts as a requirement is a clean path and version; and a go.mod it accepts with requirements never
// passes the check against an empty table.
func FuzzParseGoMod(f *testing.F) {
	f.Add([]byte("module example.com/m\n\ngo 1.27.4\n"))
	f.Add([]byte("module example.com/m\nrequire example.org/a v1.0.0 // indirect\n"))
	f.Add([]byte("module example.com/m\nrequire (\n\t\"example.org/a\" v1.0.0\n\texample.org/b v0.0.0-20261205000000-abcdef123456\n)\n"))
	f.Add([]byte("module example.com/m\nreplace example.org/a => ../a\nexclude (\n\texample.org/c v1.0.0\n)\n"))
	f.Add([]byte("require (\r\n)\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		reqs, err := ParseGoMod(data)
		if err != nil {
			return
		}
		for _, r := range reqs {
			if checkPath(r.Path) != nil || checkVersion(r.Version) != nil {
				t.Fatalf("accepted an unclean requirement %q %q", r.Path, r.Version)
			}
		}
		checkErr := Check(data, nil, []byte(emptyTable))
		if len(reqs) > 0 && checkErr == nil {
			t.Fatalf("%d requirement(s) passed against an empty table", len(reqs))
		}
		if len(reqs) == 0 && checkErr != nil {
			t.Fatalf("no requirement, yet the check failed: %v", checkErr)
		}
	})
}

// FuzzParseDependencies: the table parser never panics and returns only clean, distinct rows.
func FuzzParseDependencies(f *testing.F) {
	f.Add([]byte(emptyTable))
	f.Add(tableWith("| `example.org/a` | v1.0.0 | MIT | x | 2026-12-05 |"))
	f.Add([]byte(TableHeading + "\n|a|b|\n|-|-|\n|`x`|v1|\n## Next\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		rows, err := ParseDependencies(data)
		if err != nil {
			return
		}
		seen := map[string]bool{}
		for _, r := range rows {
			if checkPath(r.Path) != nil || checkVersion(r.Version) != nil || seen[r.Path] {
				t.Fatalf("accepted an unclean or repeated row %q %q", r.Path, r.Version)
			}
			seen[r.Path] = true
		}
	})
}

func read(t *testing.T, path string, required bool) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && !required {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func wantError(t *testing.T, err error, fragment string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error containing %q, got none", fragment)
	}
	if !strings.Contains(err.Error(), fragment) {
		t.Fatalf("expected an error containing %q, got:\n%v", fragment, err)
	}
}
