// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package labels is a mailbox's label list (work item #1197, slice S0 of the labels plan, #1157): the names, colours
// and order of the labels its owner puts on mail. The owner changes it over JMAP (package jmapd, Label/get and
// /set); the labels themselves are keywords on the messages.
//
//   - The list is kept in the mailbox's "labels" setting (store.ReadSetting), so it is backed up and restored with
//     the mailbox and every device sees the same labels. Seq counts its changes: it is the JMAP state.
//   - A label has a fixed id the server gives it, and the message carries the keyword "label/<id>" (Keyword), not
//     the name: a keyword is 1 to 64 plain ASCII characters, lower case, and a name is any text. So renaming a
//     label changes only the list, never a message or a rule. A mail program that shows keywords shows the id.
//   - A name is CheckName's: 1 to MaxName characters of valid text without control characters; a "/" nests it
//     under a parent ("Customers/Acme"), and no part is empty or begins or ends with a space. Two labels never have
//     the same name, compared without case. The parent need not be a label of its own.
//   - A colour is one of Palette, a fixed list of names the webmail maps to its own shades.
//   - At most MaxLabels labels, and a document of at most MaxDocument bytes. No database: the setting is a file.
package labels

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// SettingName is the setting the list is kept in.
const SettingName = "labels"

// KeywordPrefix starts the keyword of every label: KeywordPrefix and the label's id.
const KeywordPrefix = "label/"

// Limits on the list. MaxLabels stays below store.MaxKeywordsPerFolder, so a folder can hold every label and the
// other keywords too.
const (
	MaxLabels   = 200
	MaxName     = 128      // characters
	MaxDocument = 64 << 10 // bytes, as written
	idLen       = 8
)

// DefaultColor is the colour of a label made without one.
const DefaultColor = "gray"

// Palette is the fixed list of colours, in the order the webmail offers them.
var Palette = []string{"gray", "red", "orange", "yellow", "lime", "green", "teal", "cyan", "blue", "indigo", "purple", "pink"}

// ValidColor reports whether c is one of Palette.
func ValidColor(c string) bool { return slices.Contains(Palette, c) }

// Label is one label of the list.
type Label struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Color     string `json:"color"`
	SortOrder uint32 `json:"sortOrder"`
}

// Keyword is the keyword the label's messages carry.
func (l Label) Keyword() string { return KeywordPrefix + l.ID }

// List is a mailbox's label list.
type List struct {
	Version int     `json:"version"`
	Seq     uint64  `json:"seq"`
	Labels  []Label `json:"labels"`
}

// Sorted are the labels in the order they are shown: by sortOrder, then by name without case, then by id.
func (l List) Sorted() []Label {
	out := slices.Clone(l.Labels)
	slices.SortStableFunc(out, func(a, b Label) int {
		if a.SortOrder != b.SortOrder {
			if a.SortOrder < b.SortOrder {
				return -1
			}
			return 1
		}
		if c := strings.Compare(fold(a.Name), fold(b.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// ByID is the label with id, or false.
func (l List) ByID(id string) (Label, bool) {
	i := slices.IndexFunc(l.Labels, func(x Label) bool { return x.ID == id })
	if i < 0 {
		return Label{}, false
	}
	return l.Labels[i], true
}

// NameTaken is the id of a label other than except named name, compared without case, or "".
func (l List) NameTaken(name, except string) string {
	f := fold(name)
	for _, x := range l.Labels {
		if x.ID != except && fold(x.Name) == f {
			return x.ID
		}
	}
	return ""
}

// NewID is an id no label of the list has: idLen lower-case letters and digits, so the keyword is a valid one.
func (l List) NewID() (string, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	for range 16 {
		b := make([]byte, idLen)
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		for i := range b {
			b[i] = alphabet[int(b[i])%len(alphabet)]
		}
		if _, taken := l.ByID(string(b)); !taken {
			return string(b), nil
		}
	}
	return "", errors.New("labels: no free id")
}

func fold(s string) string { return strings.ToLower(s) }

// CheckName says what is wrong with a label name, or "".
func CheckName(name string) string {
	switch {
	case name == "":
		return "A label name is not empty."
	case !utf8.ValidString(name):
		return "A label name is valid text."
	case utf8.RuneCountInString(name) > MaxName:
		return fmt.Sprintf("A label name is at most %d characters.", MaxName)
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return "A label name has no control characters or line breaks."
		}
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" {
			return "Each part of a label name between \"/\" is not empty."
		}
		if strings.TrimSpace(part) != part {
			return "No part of a label name begins or ends with a space."
		}
	}
	return ""
}

// Check checks a whole list against the limits: the ids, names and colours, no name twice and the size.
func (l List) Check() error {
	if len(l.Labels) > MaxLabels {
		return fmt.Errorf("labels: more than %d labels", MaxLabels)
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for _, x := range l.Labels {
		if !validID(x.ID) || ids[x.ID] {
			return errors.New("labels: a label id is not valid or not unique")
		}
		if CheckName(x.Name) != "" || names[fold(x.Name)] {
			return errors.New("labels: a label name is not valid or not unique")
		}
		if !ValidColor(x.Color) {
			return errors.New("labels: a label colour is not in the palette")
		}
		ids[x.ID], names[fold(x.Name)] = true, true
	}
	return nil
}

func validID(id string) bool {
	if len(id) != idLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// Encode is the list as it is written; an error when it is over MaxDocument.
func Encode(l List) ([]byte, error) {
	l.Version = 1
	if l.Labels == nil {
		l.Labels = []Label{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(l); err != nil {
		return nil, err
	}
	if buf.Len() > MaxDocument {
		return nil, ErrTooLarge
	}
	return buf.Bytes(), nil
}

// ErrTooLarge is a list over MaxDocument bytes.
var ErrTooLarge = fmt.Errorf("labels: the list is over %d bytes", MaxDocument)

// Load reads a mailbox's label list; a mailbox without one has none. A setting that cannot be read is an error.
func Load(st *store.Store, mb store.Mailbox) (List, error) {
	data, err := st.ReadSetting(mb, SettingName)
	if errors.Is(err, fs.ErrNotExist) {
		return List{Version: 1}, nil
	}
	if err != nil {
		return List{}, err
	}
	var l List
	if err := json.Unmarshal(data, &l); err != nil {
		return List{}, fmt.Errorf("labels: the list setting: %w", err)
	}
	if l.Version != 1 {
		return List{}, fmt.Errorf("labels: the list setting has version %d", l.Version)
	}
	return l, nil
}

// Save checks and writes a mailbox's label list.
func Save(st *store.Store, mb store.Mailbox, l List) error {
	if err := l.Check(); err != nil {
		return err
	}
	data, err := Encode(l)
	if err != nil {
		return err
	}
	return st.WriteSetting(mb, SettingName, data)
}
