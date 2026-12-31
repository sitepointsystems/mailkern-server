// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

// The Provision request of [MS-ASPROV] 4.1.1 as WBXML, written out by hand from the code page tables: page 14,
// Provision (0x45) > Policies (0x46) > Policy (0x47) > PolicyType (0x48) "MS-EAS-Provisioning-WBXML".
var provisionStep1 = append(append([]byte{0x03, 0x01, 0x6A, 0x00, 0x00, 0x0E, 0x45, 0x46, 0x47, 0x48, 0x03},
	[]byte("MS-EAS-Provisioning-WBXML")...), 0x00, 0x01, 0x01, 0x01, 0x01)

func TestDecodeKnownBytes(t *testing.T) {
	n, err := Decode(provisionStep1)
	if err != nil {
		t.Fatal(err)
	}
	want := E("Provision:Provision", E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", policyType))))
	if !reflect.DeepEqual(n, want) {
		t.Fatalf("got %+v", n)
	}
	b, err := Encode(want)
	if err != nil || !bytes.Equal(b, provisionStep1) {
		t.Fatalf("encode: % x, %v", b, err)
	}
}

func TestRoundTrip(t *testing.T) {
	trees := []*Node{
		E("Provision:Provision",
			E("Settings:DeviceInformation", E("Settings:Set", T("Settings:Model", "iPhone"), T("Settings:OS", "iOS 16.1"), T("Settings:FriendlyName", "Ærø's phone ✓"))),
			E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", policyType), T("Provision:PolicyKey", "1234")))),
		E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", "0")),
		E("AirSync:Sync", E("AirSync:Collections", E("AirSync:Collection", T("AirSync:SyncKey", "1"), &Node{Name: "AirSync:ApplicationData", Opaque: []byte{0, 1, 2, 0xff}}))),
		E("Settings:Settings", E("Settings:Oof", E("Settings:Get"))),
		E("Provision:Provision", provisionDoc()),
	}
	for _, tree := range trees {
		b, err := Encode(tree)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decode(b)
		if err != nil {
			t.Fatalf("%s: %v", tree.Name, err)
		}
		if !reflect.DeepEqual(got, tree) {
			t.Fatalf("%s: round trip changed the tree", tree.Name)
		}
	}
}

func TestDecodeRefuses(t *testing.T) {
	h := []byte{0x03, 0x01, 0x6A, 0x00}
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	deep := cat(h, []byte{0x00, 0x00})
	for i := 0; i < maxDepth+1; i++ {
		deep = append(deep, 0x56) // AirSync:Commands with content
	}
	for name, b := range map[string][]byte{
		"empty":            {},
		"version 1.2":      {0x02, 0x01, 0x6A, 0x00, 0x05},
		"latin-1":          {0x03, 0x01, 0x04, 0x00, 0x05},
		"string table":     {0x03, 0x01, 0x6A, 0x01, 'a', 0x05},
		"no root":          h,
		"unknown page":     cat(h, []byte{0x00, 0x03, 0x05}), // AirNotify: not served
		"unknown token":    cat(h, []byte{0x11}),
		"attributes":       cat(h, []byte{0x85}),
		"unclosed":         cat(h, []byte{0x45}),
		"unterminated str": cat(h, []byte{0x4B, 0x03, 'a'}),
		"not utf-8":        cat(h, []byte{0x4B, 0x03, 0xff, 0x00, 0x01}),
		"entity":           cat(h, []byte{0x4B, 0x02, 0x41, 0x01}),
		"literal":          cat(h, []byte{0x4B, 0x04, 0x00, 0x01}),
		"str_t":            cat(h, []byte{0x4B, 0x83, 0x00, 0x01}),
		"opaque too long":  cat(h, []byte{0x5D, 0xC3, 0x10, 0x01, 0x01}),
		"opaque twice":     cat(h, []byte{0x5D, 0xC3, 0x01, 0x00, 0xC3, 0x01, 0x00, 0x01}),
		"opaque and text":  cat(h, []byte{0x5D, 0xC3, 0x01, 0x00, 0x03, 'a', 0x00, 0x01}),
		"long integer":     {0x03, 0x81, 0x81, 0x81, 0x81, 0x81, 0x01, 0x6A, 0x00, 0x05},
		"integer overflow": {0x03, 0x9F, 0xFF, 0xFF, 0xFF, 0x7F, 0x6A, 0x00, 0x05},
		"trailing bytes":   cat(h, []byte{0x05, 0x05}),
		"too deep":         deep,
		"truncated switch": cat(h, []byte{0x00}),
	} {
		if _, err := Decode(b); !errors.Is(err, ErrWBXML) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestDecodeTooManyNodes(t *testing.T) {
	b := []byte{0x03, 0x01, 0x6A, 0x00, 0x56}
	b = append(b, bytes.Repeat([]byte{0x0B}, maxNodes)...)
	b = append(b, 0x01)
	if _, err := Decode(b); !errors.Is(err, ErrWBXML) {
		t.Fatalf("got %v", err)
	}
}

func TestEncodeRefuses(t *testing.T) {
	for _, n := range []*Node{{Name: "Nope:Nope"}, T("AirSync:SyncKey", "a\x00b"), T("AirSync:SyncKey", "\xff")} {
		if _, err := Encode(n); err == nil {
			t.Errorf("%q encoded", n.Name)
		}
	}
}

func TestMbUint(t *testing.T) {
	for _, v := range []uint32{0, 1, 0x7F, 0x80, 0x3FFF, 0x4000, 0xFFFFFFFF} {
		var b bytes.Buffer
		writeMbUint(&b, v)
		d := &decoder{b: b.Bytes()}
		got, err := d.mbUint()
		if err != nil || got != v || d.i != b.Len() {
			t.Fatalf("%d: got %d, %v", v, got, err)
		}
	}
}

// FuzzDecode: no input panics or loops, and whatever decodes encodes and decodes to the same tree.
func FuzzDecode(f *testing.F) {
	f.Add(provisionStep1)
	for _, n := range []*Node{
		E("Settings:Settings", E("Settings:UserInformation", E("Settings:Get"))),
		E("AirSync:Sync", &Node{Name: "AirSync:ApplicationData", Opaque: []byte("x")}),
		E("Provision:Provision", provisionDoc()),
	} {
		b, _ := Encode(n)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		n, err := Decode(b)
		if err != nil {
			return
		}
		out, err := Encode(n)
		if err != nil {
			t.Fatalf("decoded but does not encode: %v", err)
		}
		again, err := Decode(out)
		if err != nil || !reflect.DeepEqual(again, n) {
			t.Fatalf("re-encoding changed the tree: %v", err)
		}
	})
}
