package jmapd

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Threads and the changes of Email and Thread (M4.5; RFC 8621, 3 and 4.3; RFC 8620, 5.2).
//
//   - The store gives each message its thread when it comes in and keeps it (store/threads.go): a message joins
//     the thread of one it shares a Message-ID with, by its own id, In-Reply-To or References, when both have
//     the same base subject. A threadId is "t" and the blob id of the thread's first message, and never changes.
//   - Thread/get lists a thread's Email ids oldest first (by receivedAt, then id).
//   - Email/changes and Thread/changes come from the store's change log (store/objchanges.go): each change of a
//     message or a thread under its own counter of the mailbox-wide state. The log lives in memory, so a state
//     from before a restart, or older than the log keeps, answers cannotCalculateChanges, as Mailbox/changes does.

func threadID(m store.Message) string { return "t" + m.Thread }

// threadOf is the thread of a Thread id, or "" for an id that is not one.
func threadOf(id string) string {
	t, ok := strings.CutPrefix(id, "t")
	if !ok || !store.ValidBlobID(t) {
		return ""
	}
	return t
}

// threadsOf groups the index by thread, each thread's messages oldest first.
func (ix *emailIndex) threadsOf() map[string][]emailLoc {
	if ix.byThread != nil {
		return ix.byThread
	}
	ix.byThread = map[string][]emailLoc{}
	for _, loc := range ix.all {
		ix.byThread[loc.msg.Thread] = append(ix.byThread[loc.msg.Thread], loc)
	}
	for _, locs := range ix.byThread {
		slices.SortFunc(locs, func(a, b emailLoc) int {
			if r := a.msg.InternalDate.Compare(b.msg.InternalDate); r != 0 {
				return r
			}
			return strings.Compare(a.msg.Blob, b.msg.Blob)
		})
	}
	return ix.byThread
}

// --- Thread/get (RFC 8621, 3.1) ---

func threadGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	props := []string{"id", "emailIds"}
	if a.Properties != nil {
		props = []string{"id"}
		for _, p := range *a.Properties {
			if p != "id" && p != "emailIds" {
				return nil, invalidArguments("Thread has no property " + printable(p, 100) + ".")
			}
			if !slices.Contains(props, p) {
				props = append(props, p)
			}
		}
	}
	ix, err := m.index()
	if err != nil {
		return nil, c.storeFailed(err)
	}
	threads := ix.threadsOf()
	var ids []string
	if a.IDs == nil {
		for t := range threads {
			ids = append(ids, "t"+t)
		}
		slices.Sort(ids)
	} else {
		ids = *a.IDs
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet threads."}
	}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		real, ok := c.resolveID(id)
		locs := threads[threadOf(real)]
		if !ok || len(locs) == 0 {
			notFound = append(notFound, id)
			continue
		}
		obj := map[string]any{"id": real}
		if slices.Contains(props, "emailIds") {
			emails := make([]string, len(locs))
			for i, loc := range locs {
				emails[i] = emailID(loc.msg.Blob)
			}
			obj["emailIds"] = emails
		}
		list = append(list, obj)
	}
	return map[string]any{"accountId": *a.AccountID, "state": ix.state, "list": list, "notFound": notFound}, nil
}

// --- Email/changes and Thread/changes (RFC 8620, 5.2) ---

func emailChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return objChanges(c, args, (*store.Handle).EmailChangesIn, emailID, func(ix *emailIndex, blob string) bool {
		_, ok := ix.byBlob[blob]
		return ok
	})
}

func threadChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return objChanges(c, args, (*store.Handle).ThreadChangesIn, func(t string) string { return "t" + t }, func(ix *emailIndex, t string) bool {
		return len(ix.threadsOf()[t]) > 0
	})
}

// objChanges is Email/changes and Thread/changes. In a shared account the store leaves out the changes in the
// folders the session may not see; of the rest, an object the session cannot see now was created and is gone
// again (left out) or is destroyed for it.
func objChanges(c *call, args map[string]json.RawMessage, changes func(*store.Handle, string, int, store.View) (store.Changes, error), id func(string) string, there func(*emailIndex, string) bool) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.SinceState == nil {
		return nil, invalidArguments("sinceState is required.")
	}
	limit := c.srv.cfg.MaxObjectsInGet
	if a.MaxChanges != nil {
		if *a.MaxChanges < 1 {
			return nil, invalidArguments("maxChanges must be above 0.")
		}
		limit = int(min(*a.MaxChanges, int64(limit)))
	}
	since, ok := m.since(*a.SinceState)
	if !ok {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	}
	ch, err := changes(m.h, since, limit, m.view())
	if errors.Is(err, store.ErrStateUnknown) {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	} else if err != nil {
		return nil, c.storeFailed(err)
	}
	ch.NewState = m.wrap(ch.NewState)
	if m.shared {
		ix, err := m.index()
		if err != nil {
			return nil, c.storeFailed(err)
		}
		var created, updated []string
		for _, o := range ch.Created {
			if there(&ix, o) {
				created = append(created, o)
			}
		}
		for _, o := range ch.Updated {
			if there(&ix, o) {
				updated = append(updated, o)
			} else {
				ch.Destroyed = append(ch.Destroyed, o)
			}
		}
		ch.Created, ch.Updated = created, updated
	}
	ids := func(in []string) []string {
		out := make([]string, len(in))
		for i, s := range in {
			out[i] = id(s)
		}
		return out
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": *a.SinceState, "newState": ch.NewState, "hasMoreChanges": ch.HasMore,
		"created": ids(ch.Created), "updated": ids(ch.Updated), "destroyed": ids(ch.Destroyed),
	}, nil
}
