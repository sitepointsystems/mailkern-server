// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

// The forward to an outside address (work item #1755, slice S3 of the plan #1718): a mailbox whose setting names one
// has its mail queued for it here, and package forward sends it.
//
//   - Only mail the filters accept: a copy that goes into Junk or quarantine is not forwarded, nor is one the domain's
//     catch-all took, nor one that a mail rule forwarded to the mailbox. Mail to an alias is.
//   - The mailbox always keeps its copy, and its own rules do not affect the forward.
//   - The forward is queued first and the copy filed after it. Both can be repeated: the forward's reference comes from
//     the spool entry and the mailbox, so a delivery repeated after a crash gives one forward and one copy. While the
//     forward spool cannot take it (full, or the disk), the whole copy waits in the inbound spool.
//   - It is the message as received, byte for byte, behind our X-Original-To, Delivered-To and Received fields.
//   - Loops: nothing is forwarded when its From is the mailbox itself or one of its aliases, when it has already been
//     delivered to the mailbox (its Delivered-To says so), or when it has passed maxForwardHops servers.
//
// The outside address goes into the trace's protected address field and nowhere else: the queue is given its domain.

// OutsideForwards is a Resolver that also tells where a recipient's mailbox forwards its mail: to is the outside
// address or "", own the mailbox's own address and then its aliases. ok is false when that cannot be told now.
type OutsideForwards interface {
	ForwardOf(recipient string) (to string, own []string, ok bool)
}

// ForwardQueue takes the forwards. Queue reports true for one that waits or was already sent, and false for one that
// can never be sent, which it has told; after an error the delivery is tried again.
type ForwardQueue interface {
	Queue(e spool.ForwardEntry, fields, msg []byte) (bool, error)
}

// SetForwards makes the agent queue the forwards of the mailboxes that have an outside address. Without it, or with a
// Resolver that is no OutsideForwards, there are none. Call it before Run.
func (a *Agent) SetForwards(q ForwardQueue) { a.outside = q }

// maxForwardHops is how many servers a message may have passed (its Received fields) and still be forwarded.
const maxForwardHops = 25

// Why a forward is skipped at the delivery.
const (
	skippedOwnAddress = "own_address"
	skippedDelivered  = "already_delivered"
	skippedHops       = "too_many_hops"
)

var errForwardUnknown = errors.New(errPrefix + "whether the mailbox forwards its mail cannot be looked up now")

// forwardOutside queues the forward of the copy for rcpt, the recipient at index, when its mailbox has one.
func (a *Agent) forwardOutside(env spool.Envelope, msg io.ReadSeeker, spoolID, rcpt string, index int, mb store.Mailbox) error {
	r, is := a.resolver.(OutsideForwards)
	if a.outside == nil || !is {
		return nil
	}
	to, own, ok := r.ForwardOf(rcpt)
	switch {
	case !ok || to != "" && len(own) == 0:
		return errForwardUnknown
	case to == "":
		return nil
	}
	_, domain, _ := strings.Cut(to, "@")
	domain = strings.ToLower(domain)
	if _, err := msg.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf(errPrefix+"%w", err)
	}
	data, err := io.ReadAll(&checked{r: msg, h: sha256.New(), size: env.Size, want: env.SHA256})
	if err != nil {
		return err
	}
	event := func(name string, data map[string]any) {
		if a.tracer != nil {
			data["domain"] = domain
			a.tracer.Record(trace.Event{TraceID: env.TraceID, Seq: trace.ForwardSeq(index, 0), At: a.now().UTC(), Name: name, Tenant: mb.Tenant, Address: to, Data: data})
		}
	}
	if why := loops(data, own); why != "" {
		a.log.Info("forward skipped", "trace_id", env.TraceID, "spool_id", spoolID, "tenant", mb.Tenant, "mailbox", mb.ID, "domain", domain, "reason", why)
		event(trace.ForwardSkipped, map[string]any{"reason": why})
		return nil
	}
	var fields strings.Builder
	writeAddressed(&fields, rcpt, Addressed{Original: strings.ToLower(rcpt), Mailbox: own[0]})
	writeReceived(&fields, env, rcpt, a.hostname)
	queued, err := a.outside.Queue(spool.ForwardEntry{
		Ref: outsideRef(spoolID, mb), TraceID: env.TraceID, Rcpt: index, Mailbox: own[0], StoreTenant: mb.Tenant, StoreMailbox: mb.ID,
		Domain: domain, From: env.MailFrom, QueuedAt: a.now(),
	}, []byte(fields.String()), data)
	if err != nil {
		return err
	}
	if queued {
		a.log.Info("forward queued", "trace_id", env.TraceID, "spool_id", spoolID, "tenant", mb.Tenant, "mailbox", mb.ID, "domain", domain)
		event(trace.ForwardQueued, map[string]any{"size": int64(fields.Len()) + env.Size})
	}
	return nil
}

// outsideRef is the reference of a mailbox's outside forward of a spool entry, the same on every attempt.
func outsideRef(spoolID string, mb store.Mailbox) string {
	sum := sha256.Sum256([]byte("mailkern outside forward v1\x00" + mb.Tenant + "\x00" + mb.ID))
	return spoolID + "-o" + hex.EncodeToString(sum[:8])
}

// loops says why a message may not be forwarded for the mailbox with these addresses, its own first; "" when it may.
// It reads the header's lines itself, so a header the strict parser refuses is checked too.
func loops(msg []byte, own []string) string {
	is := func(addresses []string, addr string) bool {
		return slices.ContainsFunc(addresses, func(a string) bool { return strings.EqualFold(a, strings.TrimSpace(addr)) })
	}
	hops, why := 0, ""
	field := func(line []byte) {
		name, value, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			return
		}
		switch strings.ToLower(string(bytes.TrimRight(name, " \t"))) {
		case "received":
			hops++
		case "delivered-to":
			if is(own[:1], strings.Trim(strings.TrimSpace(string(value)), "<>")) {
				why = skippedDelivered
			}
		case "from":
			for _, a := range mailtext.AsAddresses(string(value)) {
				if why == "" && is(own, a.Email) {
					why = skippedOwnAddress
				}
			}
		}
	}
	var line []byte
	for rest := msg; len(rest) > 0; {
		next, after, _ := bytes.Cut(rest, []byte("\n"))
		next = bytes.TrimSuffix(next, []byte("\r"))
		rest = after
		if len(next) > 0 && (next[0] == ' ' || next[0] == '\t') {
			line = append(append(line, "\r\n"...), next...)
			continue
		}
		field(line)
		if len(next) == 0 {
			line = nil
			break
		}
		line = append([]byte(nil), next...)
	}
	field(line)
	if why == "" && hops >= maxForwardHops {
		why = skippedHops
	}
	return why
}
