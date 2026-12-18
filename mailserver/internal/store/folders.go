package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// folders.json (docs/MAILSERVER.md, section 2): a mailbox's folders, their names, special-use roles and
// UIDVALIDITY, written to tmp and renamed into place. A folder's name is data here, never a path: on disk a
// folder is folders/<its store id>.

// FolderListVersion is folders.json's format version.
const FolderListVersion = 1

// JMAPMailboxID is a folder's JMAP Mailbox id: "f" and its store id without hyphens. JMAP (package jmapd) gives
// it out, and the delivery finds a rule's folder by it (fileinto :mailboxid, package sieve).
func JMAPMailboxID(folder string) string { return "f" + strings.ReplaceAll(folder, "-", "") }

// Limits of a mailbox's folders.
const (
	MaxFolders      = 1000
	maxFolderName   = 1024 // a full name, with its parents
	maxNamePart     = 255
	maxFolderDepth  = 16
	maxFolderList   = 1 << 20
	FolderDelimiter = "/"
	inboxName       = "INBOX"
	roleInbox       = "inbox"
	// MaxFolderDepth and MaxNamePart are the levels of a folder name and the bytes of each part, for JMAP's
	// maxMailboxDepth and maxSizeMailboxName.
	MaxFolderDepth = maxFolderDepth
	MaxNamePart    = maxNamePart
)

func jsonIndent(v any) ([]byte, error) { return json.MarshalIndent(v, "", "  ") }

// The special-use roles (RFC 6154), and the folders every new mailbox gets.
var (
	roles          = map[string]bool{roleInbox: true, "sent": true, "drafts": true, "trash": true, "junk": true, "archive": true}
	defaultFolders = []struct{ name, role string }{
		{inboxName, roleInbox}, {"Sent", "sent"}, {"Drafts", "drafts"}, {"Trash", "trash"}, {"Junk", "junk"}, {"Archive", "archive"},
	}
)

// FolderInfo is one folder of a mailbox.
type FolderInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Role        string `json:"role,omitempty"`
	UIDValidity uint32 `json:"uidvalidity"`
	Subscribed  bool   `json:"subscribed"`
}

type folderList struct {
	Version int `json:"version"`
	// LastUIDValidity is the highest UIDVALIDITY ever given in this mailbox, so a folder deleted and made again
	// never repeats one.
	LastUIDValidity uint32       `json:"last_uidvalidity"`
	Folders         []FolderInfo `json:"folders"`
}

// ErrFolderName is a folder name outside the rules.
var ErrFolderName = errors.New("store: not a valid folder name")

// CheckFolderName checks a full folder name: UTF-8 without control characters or the IMAP wildcards * and %,
// parts separated by "/", none empty, at most 255 bytes a part, 16 levels and 1024 bytes in all. Any case of
// "inbox" is INBOX.
func CheckFolderName(name string) (string, error) {
	if name == "" || len(name) > maxFolderName || !utf8.ValidString(name) {
		return "", ErrFolderName
	}
	parts := strings.Split(name, FolderDelimiter)
	if len(parts) > maxFolderDepth {
		return "", ErrFolderName
	}
	for _, p := range parts {
		if p == "" || len(p) > maxNamePart {
			return "", ErrFolderName
		}
		for _, r := range p {
			if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r == '*' || r == '%' || r == utf8.RuneError {
				return "", ErrFolderName
			}
		}
	}
	if strings.EqualFold(parts[0], inboxName) {
		parts[0] = inboxName
	}
	return strings.Join(parts, FolderDelimiter), nil
}

// parseFolderList reads folders.json strictly.
func parseFolderList(data []byte) (folderList, error) {
	var l folderList
	if len(data) > maxFolderList {
		return l, errors.New("store: folders.json is larger than 1 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return l, fmt.Errorf("store: folders.json: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return l, errors.New("store: folders.json: data after the object")
	}
	return l, l.check()
}

func (l folderList) check() error {
	if l.Version != FolderListVersion {
		return fmt.Errorf("store: folders.json: version %d", l.Version)
	}
	if len(l.Folders) == 0 || len(l.Folders) > MaxFolders {
		return errors.New("store: folders.json: no folders, or too many")
	}
	names, ids, rolesSeen := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, f := range l.Folders {
		name, err := CheckFolderName(f.Name)
		switch {
		case err != nil || name != f.Name:
			return errors.New("store: folders.json: a bad folder name")
		case !ValidStoreID(f.ID) || ids[f.ID]:
			return errors.New("store: folders.json: a bad or repeated folder id")
		case names[f.Name]:
			return errors.New("store: folders.json: a repeated folder name")
		case f.Role != "" && (!roles[f.Role] || rolesSeen[f.Role]):
			return errors.New("store: folders.json: a bad or repeated role")
		case (f.Role == roleInbox) != (f.Name == inboxName):
			return errors.New("store: folders.json: INBOX and its role do not match")
		case f.UIDValidity == 0 || f.UIDValidity > l.LastUIDValidity:
			return errors.New("store: folders.json: a bad uidvalidity")
		}
		names[f.Name], ids[f.ID] = true, true
		if f.Role != "" {
			rolesSeen[f.Role] = true
		}
	}
	if !names[inboxName] {
		return errors.New("store: folders.json: no INBOX")
	}
	return nil
}
