// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Mail rules at delivery (work item #835): a mailbox's active Sieve script (package sieve), which its owner sets
// over JMAP, decides where its copy of a message goes before it is filed.
//
//   - The rules run on mail headed for the Inbox. Mail the spam filter puts in Junk stays there, and mail held in
//     quarantine is not a copy yet.
//   - They read the message as it will be stored, our Return-Path, Authentication-Results and Received fields
//     included, so a rule can test X-Mailkern-Spam too.
//   - fileinto puts the copy in a folder: by its JMAP id when the script gives one that exists (:mailboxid), else by
//     its name, made when the script says :create. A folder that is not there is the Inbox. Each folder gets one
//     copy: the first under the delivery's blob id, any other under a blob id derived from it and the folder, so a
//     delivery repeated after a crash finds each copy it made and makes none twice.
//   - redirect forwards a copy only to a mailbox of the same tenant, never outside: only a mailbox's own setting
//     does that (outside.go), and not for a copy that a rule forwarded to it. A forwarded copy goes through its
//     receiver's rules, but its redirects are not followed, so rules cannot loop. A redirect that cannot be done (another tenant, an address
//     without a mailbox, a mailbox without room, the copy's own mailbox, or a copy that was itself forwarded) keeps
//     the message in the Inbox instead, and a mailbox the message is addressed to anyway gets its own copy only.
//   - A script that cannot be read, does not compile or fails as it runs (its limits: package sieve) files the copy
//     into the Inbox: a rule never loses a message. discard is the one way to drop it, and it is logged.

// maxRuleMessage bounds the copy of a message read into memory for the rules when the spool's file cannot be read
// at an offset.
const maxRuleMessage = 64 << 20

// runScript runs a mailbox's script; tests replace it to make a rule panic.
var runScript = (*sieve.Script).Run

// maxCompiled bounds the cache of compiled scripts.
const maxCompiled = 512

// placement is one copy to write: the folder, its flags and keywords.
type placement struct {
	folder   string
	flags    store.Flag
	keywords []string
}

// forward is a copy for another mailbox of the tenant.
type forward struct {
	address string
	mb      store.Mailbox
}

// plan is where one mailbox's copy goes.
type plan struct {
	places   []placement
	forwards []forward
	actions  []string
}

// prefixedReader reads a prefix and then a body as one message.
type prefixedReader struct {
	prefix []byte
	body   io.ReaderAt
}

func (p prefixedReader) ReadAt(b []byte, off int64) (int, error) {
	n := 0
	if off < int64(len(p.prefix)) {
		n = copy(b, p.prefix[off:])
		if n == len(b) {
			return n, nil
		}
		off = int64(len(p.prefix))
	}
	m, err := p.body.ReadAt(b[n:], off-int64(len(p.prefix)))
	return n + m, err
}

// compiled is a mailbox's active script compiled, from the cache when its content was compiled before.
func (a *Agent) compiled(content string) (*sieve.Script, error) {
	sum := sha256.Sum256([]byte(content))
	key := hex.EncodeToString(sum[:])
	a.mu.Lock()
	s, ok := a.scripts[key]
	a.mu.Unlock()
	if ok {
		return s, nil
	}
	s, err := sieve.Compile(content)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	if len(a.scripts) >= maxCompiled {
		clear(a.scripts)
	}
	a.scripts[key] = s
	a.mu.Unlock()
	return s, nil
}

// rules decides where a mailbox's copy goes. inbox is where it goes without rules (the Inbox, or Junk for a tag
// verdict). targets are the mailboxes the message is addressed to; forwarding is false for a forwarded copy.
//
// A rule never loses a message and never ends the process: a panic in the rules (a bug in package sieve, reached by
// a crafted message) is logged with the script's id, never its text, and the copy goes where it goes without rules.
// The spool entry is then delivered and removed as usual, so the message cannot crash mk-mail again on restart.
func (a *Agent) rules(env spool.Envelope, msg io.ReadSeeker, rcpt string, mb store.Mailbox, h *store.Handle, inbox, verdict string, prefix []byte, targets map[store.Mailbox]bool, forwarding bool) (out plan) {
	plain := plan{places: []placement{{folder: inbox}}}
	if verdict == spool.VerdictTag {
		return plain
	}
	scriptID := ""
	defer func() {
		if r := recover(); r != nil {
			a.log.Error("mail rules panicked; the message goes to the Inbox", "trace_id", env.TraceID, "tenant", mb.Tenant, "mailbox", mb.ID, "script", scriptID, "panic", fmt.Sprint(r))
			out = plain
		}
	}()
	scripts, err := sieve.Load(a.store, mb)
	if err != nil {
		a.log.Warn("mail rules unreadable; the message goes to the Inbox", "trace_id", env.TraceID, "tenant", mb.Tenant, "mailbox", mb.ID, "error", err.Error())
		return plain
	}
	active, ok := scripts.ActiveScript()
	if !ok {
		return plain
	}
	scriptID = active.ID
	fail := func(what string, err error) plan {
		a.log.Warn("mail rules "+what+"; the message goes to the Inbox", "trace_id", env.TraceID, "tenant", mb.Tenant, "mailbox", mb.ID, "script", active.ID, "error", err.Error())
		return plain
	}
	script, err := a.compiled(active.Content)
	if err != nil {
		return fail("do not compile", err)
	}
	body := readerAt(msg, env, maxRuleMessage)
	if body == nil {
		return fail("cannot read the message", errors.New("the message is too large to read for the rules"))
	}
	mail, err := sieve.NewMail(prefixedReader{prefix: prefix, body: body}, int64(len(prefix))+env.Size)
	if err != nil {
		return fail("cannot read the message", err)
	}
	res, err := runScript(script, mail, sieve.Context{
		EnvelopeFrom: env.MailFrom,
		EnvelopeTo:   strings.ToLower(rcpt),
		FolderExists: func(name string) bool { _, ok := h.FolderByName(name); return ok },
		Now:          a.now,
	})
	if err != nil {
		return fail("failed", err)
	}
	p := plan{actions: res.Actions}
	keep := false
	for _, f := range res.Filings {
		folder := inbox
		if !f.Keep {
			folder = a.ruleFolder(env, mb, h, f, inbox)
		}
		keep = keep || folder == inbox
		p.add(folder, f.Flags)
	}
	for _, addr := range res.Redirects {
		why := ""
		target, ok := a.resolver.Resolve(addr)
		switch {
		case !forwarding:
			why = "a forwarded copy is not forwarded again"
		case !ok:
			why = "no mailbox has the address"
		case target.Tenant != mb.Tenant:
			why = "the address is not of the same tenant"
		case target == mb:
			why = "the address is the mailbox's own"
		case targets[target]:
			continue // it has its own copy of the message
		default:
			th, err := a.store.Open(target)
			if err != nil || !th.Fits(int64(len(prefix))+env.Size) {
				why = "the mailbox has no room"
			}
		}
		if why != "" {
			a.log.Info("a mail rule's redirect was not done; the message stays in the Inbox", "trace_id", env.TraceID, "tenant", mb.Tenant, "mailbox", mb.ID, "reason", why)
			if !keep {
				keep = true
				p.add(inbox, nil)
			}
			continue
		}
		if !slices.ContainsFunc(p.forwards, func(f forward) bool { return f.mb == target }) {
			p.forwards = append(p.forwards, forward{address: addr, mb: target})
		}
	}
	return p
}

// add files the copy into a folder, once: a second filing into the same folder adds its flags.
func (p *plan) add(folder string, flags []string) {
	var sys store.Flag
	var kw []string
	for _, f := range flags {
		switch f {
		case `\Seen`:
			sys |= store.FlagSeen
		case `\Answered`:
			sys |= store.FlagAnswered
		case `\Flagged`:
			sys |= store.FlagFlagged
		case `\Deleted`:
			sys |= store.FlagDeleted
		case `\Draft`:
			sys |= store.FlagDraft
		default:
			if !slices.Contains(kw, f) && len(kw) < store.MaxKeywordsPerMessage {
				kw = append(kw, f)
			}
		}
	}
	for i := range p.places {
		if p.places[i].folder == folder {
			p.places[i].flags |= sys
			for _, k := range kw {
				if !slices.Contains(p.places[i].keywords, k) && len(p.places[i].keywords) < store.MaxKeywordsPerMessage {
					p.places[i].keywords = append(p.places[i].keywords, k)
				}
			}
			return
		}
	}
	p.places = append(p.places, placement{folder: folder, flags: sys, keywords: kw})
}

// ruleFolder is the folder a fileinto names: by its JMAP id, else by its name, made when the rule says so; the
// Inbox when there is none.
func (a *Agent) ruleFolder(env spool.Envelope, mb store.Mailbox, h *store.Handle, f sieve.Filing, inbox string) string {
	if f.MailboxID != "" {
		for _, fi := range h.Folders() {
			if store.JMAPMailboxID(fi.ID) == f.MailboxID {
				return fi.ID
			}
		}
	}
	if fi, ok := h.FolderByName(f.Folder); ok {
		return fi.ID
	}
	if f.Create {
		fi, err := h.CreateFolder(f.Folder)
		if err == nil {
			a.log.Info("a mail rule made a folder", "trace_id", env.TraceID, "tenant", mb.Tenant, "mailbox", mb.ID, "folder", fi.ID)
			return fi.ID
		}
		if errors.Is(err, store.ErrFolderExists) {
			if fi, ok := h.FolderByName(f.Folder); ok {
				return fi.ID
			}
		}
		a.log.Info("a mail rule's folder could not be made; the message goes to the Inbox", "trace_id", env.TraceID, "tenant", mb.Tenant, "mailbox", mb.ID, "error", err.Error())
		return inbox
	}
	a.log.Info("a mail rule's folder is not there; the message goes to the Inbox", "trace_id", env.TraceID, "tenant", mb.Tenant, "mailbox", mb.ID)
	return inbox
}

// placementBlob is the blob id of a copy's placement: the copy's own for its first folder, one derived from it and
// the folder for any other.
func placementBlob(ref string, mb store.Mailbox, i int, folder string) string {
	if i == 0 {
		return store.DeliveryBlobID(ref, mb)
	}
	return store.DeliveryBlobID(ref+"\x00folder\x00"+folder, mb)
}

// forwardRef is the spool reference of a copy forwarded by a rule of mailbox from: the reference of the copy the
// rule ran on (the entry's id, or a catch-all copy's own) and a digest of the forwarding mailbox, so each forwarder's
// copy is its own and a repeated delivery finds it.
func forwardRef(ref string, from store.Mailbox) string {
	sum := sha256.Sum256([]byte("mailkern forward v1\x00" + from.Tenant + "\x00" + from.ID))
	return ref + "-f" + hex.EncodeToString(sum[:8])
}
