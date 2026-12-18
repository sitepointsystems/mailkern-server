// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package ext

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func validManifest() Manifest {
	return Manifest{Name: "sample", Version: "1.0.0", API: API,
		Protocols: []Protocol{{Name: "sampleproto", Label: "Sample", Statement: "Use at your own risk."}},
		Paths:     []string{"/sample/", "/sample-other"}, Internal: []string{"list", "remove-item"}}
}

// The API's version is 1.2 (the stores came in S3, the set-up parts and Legacy in S5); an extension built for another
// major is refused, any minor of this one is taken.
func TestCompatible(t *testing.T) {
	if API != (APIVersion{1, 2}) {
		t.Fatalf("the API is %s; a change of it is a release decision", API)
	}
	for _, v := range []APIVersion{{1, 0}, {1, 3}} {
		if err := Compatible(v); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}
	for _, v := range []APIVersion{{2, 0}, {0, 9}, {2, 1}} {
		err := Compatible(v)
		if !errors.Is(err, ErrAPIMajor) || !strings.Contains(err.Error(), "built for API "+v.String()+", this core serves API 1.2") {
			t.Errorf("%s: %v", v, err)
		}
	}
	data, _ := json.Marshal(Manifest{API: APIVersion{1, 4}})
	if !strings.Contains(string(data), `"api":"1.4"`) {
		t.Errorf("%s", data)
	}
}

// A manifest's name, protocols, paths and calls are held to their forms; the core's own protocols are not an
// extension's. The core reserves no extension name: a protocol the core once served is an extension's to declare.
func TestCheckManifest(t *testing.T) {
	if err := CheckManifest(validManifest()); err != nil {
		t.Fatal(err)
	}
	as := validManifest()
	as.Name, as.Protocols[0].Name = "oldsync", "oldsync"
	if err := CheckManifest(as); err != nil {
		t.Errorf("a manifest that takes the name of its protocol: %v", err)
	}
	bad := map[string]func(*Manifest){
		"no name":             func(m *Manifest) { m.Name = "" },
		"an upper-case name":  func(m *Manifest) { m.Name = "Sample" },
		"a hyphen in a name":  func(m *Manifest) { m.Name = "sam-ple" },
		"a core protocol":     func(m *Manifest) { m.Protocols[0].Name = "imap" },
		"a protocol twice":    func(m *Manifest) { m.Protocols = append(m.Protocols, m.Protocols[0]) },
		"no label":            func(m *Manifest) { m.Protocols[0].Label = "" },
		"a control character": func(m *Manifest) { m.Protocols[0].Statement = "a\x1bb" },
		"the root path":       func(m *Manifest) { m.Paths = []string{"/"} },
		"a relative path":     func(m *Manifest) { m.Paths = []string{"sample/"} },
		"a dot segment":       func(m *Manifest) { m.Paths = []string{"/sample/../jmap/"} },
		"a pattern":           func(m *Manifest) { m.Paths = []string{"/sample/{id}"} },
		"overlapping paths":   func(m *Manifest) { m.Paths = []string{"/sample/", "/Sample/x"} },
		"a bad call":          func(m *Manifest) { m.Internal = []string{"a/b"} },
		"a call twice":        func(m *Manifest) { m.Internal = []string{"list", "list"} },
	}
	for name, change := range bad {
		m := validManifest()
		change(&m)
		if err := CheckManifest(m); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestPathsAndNames(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"/a/", "/a/b", true}, {"/a", "/a/", true}, {"/a/", "/A/", true}, {"/a", "/ab", false}, {"/a/", "/ab/", false}, {"/a/b", "/a/c", false}} {
		if Overlap(c.a, c.b) != c.want || Overlap(c.b, c.a) != c.want {
			t.Errorf("%s %s: want %v", c.a, c.b, c.want)
		}
	}
	if n, ok := EnvName("sample", "GREETING_2"); !ok || n != "MK_EXT_SAMPLE_GREETING_2" {
		t.Errorf("%q %v", n, ok)
	}
	for _, key := range []string{"", "greeting", "_X", "A-B", "A.B", strings.Repeat("A", 65)} {
		if n, ok := EnvName("sample", key); ok {
			t.Errorf("%q: %q", key, n)
		}
	}
}

type nop struct{ name string }

func (n nop) Manifest() Manifest              { return Manifest{Name: n.name, API: API} }
func (nop) Start(context.Context, Host) error { return nil }
func (nop) Stop(context.Context) error        { return nil }

// Register keeps the extensions in the order they registered; a copy is returned.
func TestRegister(t *testing.T) {
	registryMu.Lock()
	saved := registry
	registry = nil
	registryMu.Unlock()
	t.Cleanup(func() { registryMu.Lock(); registry = saved; registryMu.Unlock() })
	Register(nop{"one"})
	Register(nop{"two"})
	got := Registered()
	if len(got) != 2 || got[0].Manifest().Name != "one" || got[1].Manifest().Name != "two" {
		t.Fatalf("%v", got)
	}
	got[0] = nop{"changed"}
	if Registered()[0].Manifest().Name != "one" {
		t.Fatal("the registry was changed through its copy")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a nil extension was registered")
		}
	}()
	Register(nil)
}
