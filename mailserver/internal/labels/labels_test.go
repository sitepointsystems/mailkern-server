// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package labels

import (
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var box = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "mailkern-mail"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A name is any text with a "/" between non-empty parts; control characters, empty parts, spaces at the ends of a
// part and names over MaxName characters are refused.
func TestCheckName(t *testing.T) {
	for _, ok := range []string{"Customers", "Customers/Æble Co", "Kunder/Ørsted & Søn", "a", "日本語", "x y/z w", strings.Repeat("é", MaxName)} {
		if why := CheckName(ok); why != "" {
			t.Errorf("%q refused: %s", ok, why)
		}
	}
	for _, bad := range []string{"", "/Customers", "Customers/", "a//b", " a", "a ", "a/ b", "a\nb", "a\tb", "a\x00b", "a b", "\xff", strings.Repeat("é", MaxName+1)} {
		if CheckName(bad) == "" {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A new id is a valid store keyword with the prefix, lower case and unique in the list; a list is checked whole.
func TestIDsKeywordsAndCheck(t *testing.T) {
	var l List
	for range 50 {
		id, err := l.NewID()
		if err != nil {
			t.Fatal(err)
		}
		if _, taken := l.ByID(id); taken || !validID(id) {
			t.Fatalf("%q", id)
		}
		x := Label{ID: id, Name: "L" + id, Color: DefaultColor}
		if kw := x.Keyword(); len(kw) > 64 || strings.ToLower(kw) != kw || !strings.HasPrefix(kw, KeywordPrefix) || strings.ContainsAny(kw, " (){%*\"\\]") {
			t.Fatalf("keyword %q", kw)
		}
		l.Labels = append(l.Labels, x)
	}
	if err := l.Check(); err != nil {
		t.Fatal(err)
	}
	if len(Palette) != 12 || !ValidColor(DefaultColor) || ValidColor("Gray") || ValidColor("#ff0000") {
		t.Fatal("palette")
	}
	for name, bad := range map[string]List{
		"same name without case": {Labels: []Label{{ID: "aaaaaaaa", Name: "Customers", Color: "red"}, {ID: "bbbbbbbb", Name: "CUSTOMERS", Color: "red"}}},
		"same id":                {Labels: []Label{{ID: "aaaaaaaa", Name: "A", Color: "red"}, {ID: "aaaaaaaa", Name: "B", Color: "red"}}},
		"bad id":                 {Labels: []Label{{ID: "AAAAAAAA", Name: "A", Color: "red"}}},
		"bad colour":             {Labels: []Label{{ID: "aaaaaaaa", Name: "A", Color: "magenta"}}},
		"bad name":               {Labels: []Label{{ID: "aaaaaaaa", Name: "a//b", Color: "red"}}},
	} {
		if bad.Check() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	over := List{}
	for i := range MaxLabels + 1 {
		over.Labels = append(over.Labels, Label{ID: strings.Repeat(string(rune('a'+i%26)), 4) + strings.Repeat(string(rune('a'+i/26)), 4), Name: "L" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Color: "red"})
	}
	if over.Check() == nil {
		t.Fatal("more than MaxLabels accepted")
	}
}

// Sorted is by sortOrder, then name without case, then id.
func TestSorted(t *testing.T) {
	l := List{Labels: []Label{
		{ID: "cccccccc", Name: "beta", SortOrder: 1}, {ID: "aaaaaaaa", Name: "Alpha", SortOrder: 1},
		{ID: "bbbbbbbb", Name: "Zeta", SortOrder: 0}, {ID: "dddddddd", Name: "gamma", SortOrder: 2},
	}}
	var got []string
	for _, x := range l.Sorted() {
		got = append(got, x.Name)
	}
	if strings.Join(got, ",") != "Zeta,Alpha,beta,gamma" {
		t.Fatal(got)
	}
}

// A mailbox without a list has none; a saved list is read back; a damaged or unknown version is an error, and a
// list over the limits is not written.
func TestLoadSave(t *testing.T) {
	st := newStore(t)
	l, err := Load(st, box)
	if err != nil || l.Seq != 0 || len(l.Labels) != 0 {
		t.Fatalf("%+v %v", l, err)
	}
	l.Seq = 3
	l.Labels = []Label{{ID: "a1b2c3d4", Name: "Customers/Æble Co", Color: "teal", SortOrder: 5}}
	if err := Save(st, box, l); err != nil {
		t.Fatal(err)
	}
	got, err := Load(st, box)
	if err != nil || got.Seq != 3 || len(got.Labels) != 1 || got.Labels[0] != l.Labels[0] {
		t.Fatalf("%+v %v", got, err)
	}
	if raw, _ := st.ReadSetting(box, SettingName); !strings.Contains(string(raw), "Æble") {
		t.Fatalf("the name is escaped: %s", raw)
	}
	if err := Save(st, box, List{Labels: []Label{{ID: "a1b2c3d4", Name: "", Color: "teal"}}}); err == nil {
		t.Fatal("a bad list saved")
	}
	big := List{}
	for i := range MaxLabels {
		big.Labels = append(big.Labels, Label{ID: strings.Repeat(string(rune('a'+i%26)), 4) + strings.Repeat(string(rune('a'+i/26)), 4),
			Name: strings.Repeat("😀", MaxName-2) + string(rune('a'+i%26)) + string(rune('a'+i/26)), Color: "red"})
	}
	if _, err := Encode(big); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a list over %d bytes: %v", MaxDocument, err)
	}
	for _, doc := range []string{"{", `{"version":2,"labels":[]}`} {
		if err := st.WriteSetting(box, SettingName, []byte(doc)); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(st, box); err == nil {
			t.Fatalf("%s loaded", doc)
		}
	}
}
