// Package depspolicy keeps go.mod, go.sum and DEPENDENCIES.md in step: no module enters the mail server
// without a row in DEPENDENCIES.md, the record of the owner's yes (docs/MAILSERVER.md, section 0, principle 1).
//
// The parsers read only what the check needs, and they are strict: a line they do not understand is an
// error, never a silent skip, because a skipped require line would let a module in unseen.
package depspolicy

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Limits on what the parsers accept. These files are small; anything larger is refused, not read.
const (
	MaxFileBytes  = 1 << 20 // 1 MiB
	MaxLines      = 20000
	MaxPathBytes  = 500
	MaxTokenBytes = 200
)

// TableHeading is the heading in DEPENDENCIES.md under which the approved modules are listed.
const TableHeading = "## Approved modules"

// Requirement is a module path with its version.
type Requirement struct {
	Path    string
	Version string
}

// Check returns every way go.mod, go.sum and DEPENDENCIES.md disagree, joined into one error, or nil.
func Check(goMod, goSum, dependencies []byte) error {
	required, err := ParseGoMod(goMod)
	if err != nil {
		return fmt.Errorf("go.mod: %w", err)
	}
	summed, err := ParseGoSum(goSum)
	if err != nil {
		return fmt.Errorf("go.sum: %w", err)
	}
	approved, err := ParseDependencies(dependencies)
	if err != nil {
		return fmt.Errorf("DEPENDENCIES.md: %w", err)
	}

	listed := make(map[string]string, len(approved))
	for _, a := range approved {
		listed[a.Path] = a.Version
	}
	inGoMod := make(map[string]bool, len(required))
	var problems []error
	for _, r := range required {
		inGoMod[r.Path] = true
		version, ok := listed[r.Path]
		switch {
		case !ok:
			problems = append(problems, fmt.Errorf("go.mod requires %s %s, which has no row in DEPENDENCIES.md: ask with nx ask first", r.Path, r.Version))
		case version != r.Version:
			problems = append(problems, fmt.Errorf("go.mod requires %s %s, but DEPENDENCIES.md approved %s", r.Path, r.Version, version))
		}
	}
	for _, a := range approved {
		if !inGoMod[a.Path] {
			problems = append(problems, fmt.Errorf("DEPENDENCIES.md lists %s, which go.mod does not require: remove the row", a.Path))
		}
	}
	for _, path := range summed {
		if _, ok := listed[path]; !ok {
			problems = append(problems, fmt.Errorf("go.sum names %s, which has no row in DEPENDENCIES.md", path))
		}
	}
	return errors.Join(problems...)
}

// ParseGoMod returns the modules a go.mod file requires, direct and indirect alike.
func ParseGoMod(data []byte) ([]Requirement, error) {
	lines, err := splitLines(data)
	if err != nil {
		return nil, err
	}
	var requirements []Requirement
	block := "" // the directive of the open "(" block, if any
	for i, raw := range lines {
		line := strings.TrimSpace(stripComment(raw))
		if line == "" {
			continue
		}
		if block != "" {
			if line == ")" {
				block = ""
				continue
			}
			if block == "require" {
				r, err := parseRequirement(strings.Fields(line))
				if err != nil {
					return nil, fmt.Errorf("line %d: %w", i+1, err)
				}
				requirements = append(requirements, r)
			}
			continue
		}
		fields := strings.Fields(line)
		directive := fields[0]
		if len(fields) == 2 && fields[1] == "(" {
			if !knownDirective(directive) {
				return nil, fmt.Errorf("line %d: unknown directive %q", i+1, clip(directive))
			}
			block = directive
			continue
		}
		if !knownDirective(directive) {
			return nil, fmt.Errorf("line %d: unknown directive %q", i+1, clip(directive))
		}
		if directive == "require" {
			r, err := parseRequirement(fields[1:])
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", i+1, err)
			}
			requirements = append(requirements, r)
		}
	}
	if block != "" {
		return nil, fmt.Errorf("the %s block is never closed", block)
	}
	return requirements, nil
}

// ParseGoSum returns the module paths go.sum names, each once, sorted. An empty or missing file is no modules.
func ParseGoSum(data []byte) ([]string, error) {
	lines, err := splitLines(data)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, fmt.Errorf("line %d: expected module, version and hash", i+1)
		}
		if err := checkPath(fields[0]); err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		seen[fields[0]] = true
	}
	paths := make([]string, 0, len(seen))
	for p := range seen {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths, nil
}

// ParseDependencies returns the rows of the table under TableHeading in DEPENDENCIES.md.
//
// The table's first row is its header and the second its separator; every further row names a module in
// backquotes in its first cell and its version in the second. The table ends at the next heading.
func ParseDependencies(data []byte) ([]Requirement, error) {
	lines, err := splitLines(data)
	if err != nil {
		return nil, err
	}
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == TableHeading {
			if start >= 0 {
				return nil, fmt.Errorf("the heading %q appears twice", TableHeading)
			}
			start = i
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("no heading %q", TableHeading)
	}
	var rows []Requirement
	seen := map[string]bool{}
	tableLine := 0
	for i := start + 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "#") {
			break
		}
		if line == "" {
			if tableLine > 0 {
				break
			}
			continue
		}
		if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") {
			return nil, fmt.Errorf("line %d: not a table row", i+1)
		}
		tableLine++
		if tableLine <= 2 {
			continue // the header and the separator
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) < 2 {
			return nil, fmt.Errorf("line %d: a row needs the module and its version", i+1)
		}
		path := strings.TrimSpace(cells[0])
		if len(path) < 3 || path[0] != '`' || path[len(path)-1] != '`' {
			return nil, fmt.Errorf("line %d: the module must be in backquotes", i+1)
		}
		path = path[1 : len(path)-1]
		version := strings.Trim(strings.TrimSpace(cells[1]), "`")
		if err := checkPath(path); err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		if err := checkVersion(version); err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		if seen[path] {
			return nil, fmt.Errorf("line %d: %s is listed twice", i+1, path)
		}
		seen[path] = true
		rows = append(rows, Requirement{Path: path, Version: version})
	}
	if tableLine < 2 {
		return nil, errors.New("the table under the heading has no header and separator")
	}
	return rows, nil
}

func parseRequirement(fields []string) (Requirement, error) {
	if len(fields) != 2 {
		return Requirement{}, errors.New("a require line needs exactly a module and a version")
	}
	path := unquote(fields[0])
	if err := checkPath(path); err != nil {
		return Requirement{}, err
	}
	if err := checkVersion(fields[1]); err != nil {
		return Requirement{}, err
	}
	return Requirement{Path: path, Version: fields[1]}, nil
}

func knownDirective(d string) bool {
	switch d {
	case "module", "go", "toolchain", "godebug", "require", "exclude", "replace", "retract", "tool", "ignore":
		return true
	}
	return false
}

func splitLines(data []byte) ([]string, error) {
	if len(data) > MaxFileBytes {
		return nil, fmt.Errorf("larger than %d bytes", MaxFileBytes)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("contains a NUL byte")
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > MaxLines {
		return nil, fmt.Errorf("more than %d lines", MaxLines)
	}
	return lines, nil
}

// stripComment removes a // comment. Module paths and versions never contain "//", so no quoting rule applies.
func stripComment(line string) string {
	if i := strings.Index(line, "//"); i >= 0 {
		return line[:i]
	}
	return line
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '`' && s[len(s)-1] == '`') {
		return s[1 : len(s)-1]
	}
	return s
}

func checkPath(p string) error {
	if p == "" {
		return errors.New("an empty module path")
	}
	if len(p) > MaxPathBytes {
		return fmt.Errorf("a module path longer than %d bytes", MaxPathBytes)
	}
	for _, c := range p {
		if c <= ' ' || c == 0x7f || c == '`' || c == '"' || c == '|' || c > 0x7e {
			return fmt.Errorf("a module path with a character not allowed: %q", clip(p))
		}
	}
	return nil
}

func checkVersion(v string) error {
	if len(v) < 2 || v[0] != 'v' || len(v) > MaxTokenBytes {
		return fmt.Errorf("not a module version: %q", clip(v))
	}
	for _, c := range v[1:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '-' || c == '+') {
			return fmt.Errorf("not a module version: %q", clip(v))
		}
	}
	return nil
}

// clip keeps error messages short whatever the input.
func clip(s string) string {
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}
