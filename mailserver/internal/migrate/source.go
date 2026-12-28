// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package migrate imports a mailbox from another provider into a Mailkern mailbox (M8.5, docs/MAILSERVER.md
// section 7): the engine every source shares. A Source lists its folders and their messages and hands each message
// over as MIME; the engine maps the folders, writes each message straight into its folder through the store, and
// keeps a ledger, so a message is stored once however often the import runs, stops or restarts.
//
// Imported mail never goes through the delivery: no spam filter, rule, automatic reply, forward or notification
// sees it, and nothing is sent. The engine never deletes anything, in the mailbox or at the source. A full mailbox
// pauses the import (quota_full); the control plane hears its progress through a Reporter.
package migrate

import (
	"context"
	"errors"
	"io"
	"time"
)

// Kind is what a source folder is for: a well-known folder, mapped to the mailbox's folder of the same role, or any
// other folder, mapped by its name.
type Kind string

// The kinds of folder a source names.
const (
	KindOther   Kind = ""
	KindInbox   Kind = "inbox"
	KindSent    Kind = "sent"
	KindDrafts  Kind = "drafts"
	KindTrash   Kind = "trash"
	KindJunk    Kind = "junk"
	KindArchive Kind = "archive"
)

// Folder is one folder at the source.
type Folder struct {
	// ID is the source's id of the folder, opaque here; ParentID its parent's, "" at the top.
	ID, ParentID string
	// Name is the folder's own name, one level, as the source shows it.
	Name string
	Kind Kind
	// Part is the part of the source the folder is in: "" the mailbox itself, another name a part of its own (the
	// Microsoft 365 Online Archive, "archive"). Each part is mapped by itself, so a part's Inbox goes into the
	// mailbox's Inbox and its other folders into the folders of the same names, merged with the mailbox's own; and an
	// error that ends the part (PartEnded) leaves only the part's folders for this run.
	Part string
}

// Message is one message at the source, as a folder's listing gives it.
type Message struct {
	// ID is the source's id of the message, which must not change while the message lives there (Microsoft Graph's
	// immutable id): the ledger knows a message by it.
	ID string
	// Received is when the source received the message: it becomes the internal date. Zero is the time of import.
	Received time.Time
	// MessageID is the message's Message-ID header, "" when the listing does not say it: a job of a family (Job.Family)
	// knows the message by it without a download.
	MessageID string
	// Size is the size the source gives, 0 when it gives none; it lets a full mailbox pause before the download.
	Size int64
	// The message's state at the source.
	Read, Flagged, Answered, Draft bool
	// Keys are the source's own ids of the message that stay the same in every folder it is in (Gmail's X-GM-MSGID,
	// "gmail:<id>"), at most MaxKeys: a job that dedupes (Job.Dedupe) stores a message with a key it holds already
	// once, without downloading it again. Empty when the source has none.
	Keys []string
}

// MaxKeys is the most dedupe keys a message has: the source's, and its Message-ID.
const MaxKeys = 4

// Page is one part of a folder's listing, oldest first.
type Page struct {
	Messages []Message
	// Next is where the listing goes on: the cursor of the next call, and what a catch-up starts from once the
	// folder is done. Opaque here, at most MaxCursor bytes.
	Next string
	// Done is true on the last page of the listing.
	Done bool
}

// Source is a mailbox at another provider, read only: the engine never asks a source to change or delete anything.
// Its errors are counted and described without content (an error's text must not quote a message).
type Source interface {
	// Folders lists every folder of the source mailbox. A PartEnded error with folders is a part that could not be
	// listed: the run goes on with the folders it has.
	Folders(ctx context.Context) ([]Folder, error)
	// Messages lists a folder's messages from cursor on ("" from the start).
	Messages(ctx context.Context, folder Folder, cursor string) (Page, error)
	// Open hands over one message as MIME (RFC 5322), as the source keeps it.
	Open(ctx context.Context, folder Folder, m Message) (io.ReadCloser, error)
}

// Permanent marks a source error about one message that a retry cannot mend (the message is gone at the source):
// the message is counted as an error and not asked for again by this import's later runs.
type Permanent interface {
	Permanent() bool
}

// Refused marks a source error about one message that the source answered with a failure of its own (Graph's 5xx), as
// opposed to a source that cannot be reached, throttles or refuses the login. A later run tries it again, but a message
// refused in MaxRefusals runs, each time while the source gave another message, is left out like a Permanent one, so
// it does not hold its folder open for ever (#1133).
type Refused interface {
	Refused() bool
}

// Fatal marks a source error that ends the import: no run can go on with it (the sign-in at the source was revoked
// or expired, and a person has to sign in again). The run stops at once, and the Runner ends the import as failed
// with the error's FatalReason, a short code (^[a-z][a-z_]{0,63}$).
type Fatal interface {
	FatalReason() string
}

// PartEnded marks a source error that ends one part of the source (Folder.Part, never ""), not the run: the source
// answered that part as it should not. The run leaves the part's other folders, keeps what it imported, and goes on
// with the rest; a later run tries the part again from where its folders' listings stopped. PartWhy says it in words
// for the import's report, without any content, folder name or address.
type PartEnded interface {
	EndedPart() string
	PartWhy() string
}

// endedPart is the part a PartEnded error in err's chain ends, "" when there is none.
func endedPart(err error) (part, why string) {
	var p PartEnded
	if !errors.As(err, &p) || p.EndedPart() == "" {
		return "", ""
	}
	return p.EndedPart(), p.PartWhy()
}
