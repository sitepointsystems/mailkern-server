// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// A message the source refuses in every run (#1133: Microsoft Graph answering 500 for the same message for ever). Such
// a message is left out after MaxRefusals runs, but only when the message is the trouble and not the source: right
// after a refusal the engine asks the source for a message it gave before, and the refusal counts only when that one
// is given. Whether another message was imported in the same run would not do: once only the refused ones are left,
// no run imports anything. So while the source fails for every message, however long and in however many runs, nothing
// is left out.

const (
	// maxWitnesses is how many messages the source gave are kept to ask for again.
	maxWitnesses = 3
	// maxWitnessFolders bounds the listings read to find such a message when the run met none.
	maxWitnessFolders = 20
)

// witness is a message the source gave, in this run or an earlier one.
type witness struct {
	folder Folder
	msg    Message
}

// isRefused reports whether err is the source's own failure about one message (Refused).
func isRefused(err error) bool {
	var r Refused
	return errors.As(err, &r) && r.Refused()
}

// saw keeps a message the source gave, the latest first.
func (r *run) saw(f Folder, m Message) {
	r.witnesses = append([]witness{{f, m}}, r.witnesses...)
	r.witnesses = r.witnesses[:min(len(r.witnesses), maxWitnesses)]
}

// refuse takes a refusal of blob: true when it is the last one the message gets, and the message is left out. A
// message counts once a run.
func (r *run) refuse(ctx context.Context, msg Message, blob string) (leftOut bool, err error) {
	if r.refused[blob] {
		return false, nil
	}
	gives, err := r.sourceGives(ctx)
	if err != nil || !gives {
		return false, err
	}
	if r.refused == nil {
		r.refused = map[string]bool{}
	}
	r.refused[blob] = true
	n, err := r.led.refuse(blob)
	if err != nil || n < MaxRefusals {
		return false, err
	}
	// the date lets the person find the message at the source; nothing else of it is said
	r.e.log.Warn("import: a message is left out, the source refused it in every run", "import", r.job.ID, "runs", n, "received", msg.Received)
	return true, r.skip(blob, "the source could not give a message")
}

// sourceGives asks the source for a message it gave before and reports whether it gives it now. An answer of no holds
// until a message is imported again, so a source that is down is not asked once more for every message it refuses.
// The error is a Fatal one or ctx's.
func (r *run) sourceGives(ctx context.Context) (bool, error) {
	if r.down {
		return false, nil
	}
	gives, err := r.askWitnesses(ctx, r.witnesses)
	if err != nil || gives {
		return gives, err
	}
	if !r.down && !r.searched {
		r.searched = true
		found, err := r.findWitnesses(ctx)
		if err != nil {
			return false, err
		}
		if gives, err = r.askWitnesses(ctx, found); err != nil || gives {
			return gives, err
		}
	}
	r.down = true
	return false, nil
}

// askWitnesses opens the messages until one is given. A message gone at the source since (Permanent) says nothing; one
// refused may be another such message, so the next is asked for, but when none is given then the source is down; any
// other error (it cannot be reached, it throttles) says so at once.
func (r *run) askWitnesses(ctx context.Context, ws []witness) (bool, error) {
	refused := false
	for _, w := range slices.Clone(ws) {
		body, err := r.job.Source.Open(ctx, w.folder, w.msg)
		if err == nil {
			_ = body.Close()
			if len(r.witnesses) == 0 {
				r.saw(w.folder, w.msg)
			}
			return true, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if fatalReason(err) != "" {
			return false, err
		}
		if p, ok := err.(Permanent); ok && p.Permanent() {
			continue
		}
		if !isRefused(err) {
			r.down = true
			return false, nil
		}
		refused = true
	}
	r.down = refused
	return false, nil
}

// findWitnesses looks for messages the source gave in the first page of the folders, from their start: a run that only
// asks for what is left meets none on its way.
func (r *run) findWitnesses(ctx context.Context) ([]witness, error) {
	var found []witness
	for _, m := range r.mapped[:min(len(r.mapped), maxWitnessFolders)] {
		page, err := r.job.Source.Messages(ctx, m.Folder, "")
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if fatalReason(err) != "" {
				return nil, err
			}
			r.down = true
			return nil, nil
		}
		for _, msg := range page.Messages {
			if msg.ID != "" && len(msg.ID) <= MaxSourceID && r.led.gave(blobID(r.job.Mailbox, r.job.Origin, msg.ID)) {
				if found = append(found, witness{m.Folder, msg}); len(found) == maxWitnesses {
					return found, nil
				}
			}
		}
	}
	return found, nil
}

// refusedWhy says how many messages were left out because the source refused them, "" for none.
func refusedWhy(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("the source would not give 1 message, asked for in %d runs; it was left out", MaxRefusals)
	}
	return fmt.Sprintf("the source would not give %d messages, asked for in %d runs; they were left out", n, MaxRefusals)
}
