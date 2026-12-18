// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Folder mapping: the well-known folders of the source become the mailbox's folders of the same role (Inbox to
// INBOX, Sent Items to Sent, Drafts, Deleted Items to Trash, Junk Email to Junk, Archive), whatever the mailbox calls
// them now. Every other folder keeps its name and its place: a folder below Inbox lands below INBOX, a top folder at
// the top, merged with a folder of the mailbox of the same name. Names are made fit for the store: "/" (the
// delimiter), control characters and the IMAP wildcards * and % are replaced, a part is cut to 255 bytes, a folder
// deeper than 16 levels becomes a sibling of its parent, and two source folders that come out with one name get
// " (2)", " (3)" and so on, so no two source folders share a target.

// Target is where a source folder's messages go.
type Target struct {
	// Role, when set, is the store role (inbox, sent, drafts, trash, junk, archive) of the folder the target is in or
	// below; Path is then the names below it. Without a role, Path is the full name's parts.
	Role string
	Path []string
}

// defaultName is the name a role's folder has in a new mailbox (store.defaultFolders).
var defaultName = map[string]string{"inbox": "INBOX", "sent": "Sent", "drafts": "Drafts", "trash": "Trash", "junk": "Junk", "archive": "Archive"}

func roleOf(k Kind) string {
	switch k {
	case KindInbox, KindSent, KindDrafts, KindTrash, KindJunk, KindArchive:
		return string(k)
	}
	return ""
}

// Name is the target's full name with each role at its default name: its key among the targets, and the name used
// when the mailbox's own folder of the role cannot hold the path.
func (t Target) Name() string {
	parts := t.Path
	if t.Role != "" {
		parts = append([]string{defaultName[t.Role]}, t.Path...)
	}
	return strings.Join(parts, store.FolderDelimiter)
}

func (t Target) levels() int {
	if t.Role != "" {
		return len(t.Path) + 1
	}
	return len(t.Path)
}

// Limits of the source folders and ids the engine takes.
const (
	// MaxSourceFolders is the most source folders mapped: the store's limit of folders a mailbox has.
	MaxSourceFolders = store.MaxFolders
	// MaxSourceID is the longest source id of a folder or a message.
	MaxSourceID = 1024
	// MaxCursor is the longest cursor of a folder's listing.
	MaxCursor = 8192
	maxName   = 1024 // a full name (store.maxFolderName)
	minPart   = 16   // the room a part keeps when a long name is cut
)

// ErrTooManyFolders is a source with more folders than a mailbox can hold.
var ErrTooManyFolders = errors.New("migrate: the source has more folders than a mailbox can hold")

// Mapped is one source folder and its target, in the order the engine imports them: parents before their children.
type Mapped struct {
	Folder Folder
	Target Target
}

// MapFolders maps the source's folders to the mailbox's. A folder without an id, or with an id longer than
// MaxSourceID or seen before, is left out; a folder whose parent is unknown, or that is its own ancestor, is taken as a
// top folder. The answer is the same for the same folders (by distinct ids) in any order.
//
// Each part of the source (Folder.Part) is mapped by itself, the mailbox itself first: a part's folders can have the
// targets of the mailbox's, so they merge, but never one another's. A part's parent is in the part. Each part is held
// to MaxSourceFolders.
func MapFolders(folders []Folder) ([]Mapped, error) {
	seen := map[string]bool{}
	parts := map[string][]Folder{}
	var names []string
	for _, f := range folders {
		if f.ID == "" || len(f.ID) > MaxSourceID || seen[f.ID] {
			continue
		}
		seen[f.ID] = true
		if _, ok := parts[f.Part]; !ok {
			names = append(names, f.Part)
		}
		parts[f.Part] = append(parts[f.Part], f)
	}
	slices.Sort(names) // "" first
	var out []Mapped
	for _, p := range names {
		m, err := mapPart(parts[p])
		if err != nil {
			return nil, err
		}
		out = append(out, m...)
	}
	return out, nil
}

// mapPart maps one part's folders.
func mapPart(folders []Folder) ([]Mapped, error) {
	byID := map[string]Folder{}
	var ids []string
	for _, f := range folders {
		if f.ID == "" || len(f.ID) > MaxSourceID {
			continue
		}
		if _, dup := byID[f.ID]; dup {
			continue
		}
		byID[f.ID] = f
		ids = append(ids, f.ID)
	}
	if len(ids) > MaxSourceFolders {
		return nil, fmt.Errorf("%w: %d folders, at most %d", ErrTooManyFolders, len(ids), MaxSourceFolders)
	}
	children := map[string][]string{}
	var roots []string
	for _, id := range ids {
		p := byID[id].ParentID
		if _, ok := byID[p]; ok && p != id {
			children[p] = append(children[p], id)
		} else {
			roots = append(roots, id)
		}
	}
	order := func(a, b string) int {
		fa, fb := byID[a], byID[b]
		// the well-known folders first, so each takes its role before any other folder takes its name
		ka, kb := roleOf(fa.Kind) == "", roleOf(fb.Kind) == ""
		if ka != kb {
			if !ka {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(fa.Kind, fb.Kind), cmp.Compare(fa.Name, fb.Name), cmp.Compare(a, b))
	}
	for _, c := range children {
		slices.SortFunc(c, order)
	}
	slices.SortFunc(roots, order)

	// breadth first from the top folders, then from the folders a cycle left unreached, one at a time
	seen := map[string]bool{}
	parent := map[string]string{}
	var walk []string
	visit := func(root string) {
		queue := []string{root}
		seen[root] = true
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			walk = append(walk, id)
			for _, c := range children[id] {
				if !seen[c] {
					seen[c], parent[c] = true, id
					queue = append(queue, c)
				}
			}
		}
	}
	for _, r := range roots {
		visit(r)
	}
	if len(walk) < len(ids) {
		rest := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return seen[id] })
		slices.SortFunc(rest, order)
		for _, id := range rest {
			if !seen[id] {
				visit(id)
			}
		}
	}

	// the roles: the first folder of each kind in the walk, top folders first
	roleFolder := map[string]string{}
	for _, id := range walk {
		if r := roleOf(byID[id].Kind); r != "" {
			if _, taken := roleFolder[r]; !taken {
				roleFolder[r] = id
			}
		}
	}
	taken := map[string]bool{}
	for r := range roleFolder {
		taken[key(Target{Role: r})] = true
	}
	targets := map[string]Target{}
	out := make([]Mapped, 0, len(walk))
	for _, id := range walk {
		f := byID[id]
		r := roleOf(f.Kind)
		var t Target
		if r != "" && roleFolder[r] == id {
			t = Target{Role: r}
		} else {
			var base Target
			if p, ok := parent[id]; ok {
				base = targets[p]
			}
			t = child(base, cleanPart(f.Name), taken)
			taken[key(t)] = true
		}
		targets[id] = t
		out = append(out, Mapped{Folder: f, Target: t})
	}
	return out, nil
}

// key is a target's name as the store compares names: INBOX in any case is INBOX.
func key(t Target) string {
	n := t.Name()
	if parts := strings.SplitN(n, store.FolderDelimiter, 2); strings.EqualFold(parts[0], "INBOX") {
		parts[0] = "INBOX"
		n = strings.Join(parts, store.FolderDelimiter)
	}
	return n
}

// child is a folder named part below base, within the store's limits and under a name no other target has.
func child(base Target, part string, taken map[string]bool) Target {
	t := Target{Role: base.Role, Path: slices.Clone(base.Path)}
	// a folder deeper than the store allows becomes a sibling of its parent; a name too long, one of a shorter path
	for len(t.Path) > 0 && (t.levels() >= store.MaxFolderDepth || maxName-len(t.Name())-1 < minPart) {
		t.Path = t.Path[:len(t.Path)-1]
	}
	room := min(store.MaxNamePart, maxName-len(t.Name())-1)
	for n := 1; ; n++ {
		name := part
		if n > 1 {
			suffix := fmt.Sprintf(" (%d)", n)
			name = cut(part, room-len(suffix)) + suffix
		} else {
			name = cut(part, room)
		}
		c := Target{Role: t.Role, Path: append(slices.Clone(t.Path), name)}
		if !taken[key(c)] {
			return c
		}
	}
}

// cleanPart makes one level of a source folder's name fit for the store.
func cleanPart(name string) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(name, "") {
		switch {
		case r == '/' || r == '*' || r == '%':
			b.WriteRune('-')
		case r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r == utf8.RuneError:
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.TrimSpace(b.String())
	if s == "" {
		s = "Folder"
	}
	return s
}

// cut shortens s to at most n bytes on a character's boundary, without a space at its end.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	s = strings.TrimRight(s[:n], " ")
	if s == "" {
		s = "F"
	}
	return s
}

// Flags maps a source message's state to the store's system flags.
func Flags(m Message) store.Flag {
	var f store.Flag
	if m.Read {
		f |= store.FlagSeen
	}
	if m.Flagged {
		f |= store.FlagFlagged
	}
	if m.Answered {
		f |= store.FlagAnswered
	}
	if m.Draft {
		f |= store.FlagDraft
	}
	return f
}

// placeName is the name a target's folder has in the mailbox: below the mailbox's own folder of its role, whatever
// that is called, or its full name.
func placeName(h *store.Handle, t Target) string {
	name := t.Name()
	if t.Role != "" && len(t.Path) > 0 {
		for _, fi := range h.Folders() {
			if fi.Role != t.Role {
				continue
			}
			if n, err := store.CheckFolderName(fi.Name + store.FolderDelimiter + strings.Join(t.Path, store.FolderDelimiter)); err == nil {
				name = n
			}
			break
		}
	}
	return name
}

// PlaceName is the name in the mailbox a run places the source's folder id at, among the source's folders as listed:
// what a linked account's sync renames a folder here to when its label was renamed there (#1155, S3a). ok is false
// for a folder the run does not place by a name: one it does not know, or the mailbox's own folder of a role.
func PlaceName(h *store.Handle, folders []Folder, id string) (name string, ok bool) {
	mapped, err := MapFolders(folders)
	if err != nil {
		return "", false
	}
	for _, m := range mapped {
		if m.Folder.ID == id {
			if m.Target.Role != "" && len(m.Target.Path) == 0 {
				return "", false
			}
			return placeName(h, m.Target), true
		}
	}
	return "", false
}

// resolve finds or makes a target's folder in the mailbox and returns its store id.
func resolve(h *store.Handle, t Target) (string, error) {
	if t.Role != "" && len(t.Path) == 0 {
		for _, fi := range h.Folders() {
			if fi.Role == t.Role {
				return fi.ID, nil
			}
		}
	}
	name := placeName(h, t)
	if fi, ok := h.FolderByName(name); ok {
		return fi.ID, nil
	}
	fi, err := h.CreateFolder(name)
	if errors.Is(err, store.ErrFolderExists) {
		if fi, ok := h.FolderByName(name); ok {
			return fi.ID, nil
		}
	}
	if err != nil {
		return "", err
	}
	return fi.ID, nil
}
