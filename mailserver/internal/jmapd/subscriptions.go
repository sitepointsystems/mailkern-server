// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Manage subscriptions (work item #1156, slice S1 of the plan; docs/MAILSERVER.md, "Subscriptions"): the capability
// urn:mailkern:params:jmap:subscriptions and the method Subscription/query, which lists the senders of the mail in an
// account that can be unsubscribed from. So:
//
//   - Mail that can be unsubscribed from is mail with a List-Unsubscribe field that holds a mailto: or http(s) URI
//     (RFC 2369). The word index flags it when it indexes the message, with the first From address, so the list is
//     made from the index alone and opens no message. A message the index does not hold yet is not counted; how many
//     there are is notIndexed.
//   - The unit is the sender, by address: the mails received since a time (90 days ago unless since is given), the
//     newest of them, and the newest name. A sender without such mail in the period is not listed. Most mail first,
//     a page of them (position, limit: 100 unless given, at most maxQueryLimit; total with calculateTotal). Mail in
//     Sent, Drafts and Trash is not looked at.
//   - Spam care (decision 5): a sender with listed mail in the Junk mailbox or with the $junk keyword, or whose listed
//     mail failed the sender checks (the topmost Authentication-Results), is left out and counted in hidden. With
//     includeSuspect it is listed, with the reasons in suspect.
//   - The account that is open (decision 7): the mailbox's own and each of its linked accounts'. A shared account is
//     accountNotSupportedByMethod: its subscriptions are its own person's.
//   - Each sender has a state (slice S2, subscriptionunsub.go): "subscribed"; "unsubscribed" since unsubscribedAt,
//     after Subscription/unsubscribe; "stillSending" when its newest mail in the period came more than
//     stillSendingAfter later than that.

// CapSubscriptions is the capability of the subscriptions view, on the mailbox's own account and its linked ones.
const CapSubscriptions = "urn:mailkern:params:jmap:subscriptions"

// subscriptionPeriod is the period counted when the call names none.
const subscriptionPeriod = 90 * 24 * time.Hour

// The senders one answer holds: defaultSubscriptionLimit without a limit, never more than maxSubscriptionLimit.
const (
	defaultSubscriptionLimit = 100
	maxSubscriptionLimit     = maxQueryLimit
)

// The reasons a sender is suspect.
const (
	suspectJunk         = "junk"
	suspectFailedChecks = "failedChecks"
)

// subscriptionSender is one sender as it is gathered.
type subscriptionSender struct {
	email, name string
	nameAt      time.Time // of the message the name is from
	count       int
	last        time.Time
	lastBlob    string
	junk        bool
	failed      bool
}

func subscriptionQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID      *string `json:"accountId"`
		Since          *string `json:"since"`
		IncludeSuspect bool    `json:"includeSuspect"`
		Position       int64   `json:"position"`
		Limit          *int64  `json:"limit"`
		CalculateTotal bool    `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.Limit != nil && *a.Limit < 0 {
		return nil, invalidArguments("limit is an UnsignedInt.")
	}
	since := c.srv.now().Add(-subscriptionPeriod)
	if a.Since != nil {
		t, ok := utcDate(*a.Since)
		if !ok {
			return nil, invalidArguments("since is a UTCDate.")
		}
		since = t
	}
	m, e := c.subscriptionAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	senders, notIndexed, e := c.subscriptionSenders(m, since)
	if e != nil {
		return nil, e
	}
	states, err := c.srv.readSenderStates(m.h.Mailbox())
	if err != nil {
		return nil, c.storeFailed(err)
	}
	list := []*subscriptionSender{}
	hidden := 0
	for _, s := range senders {
		switch {
		case s.count == 0:
		case (s.junk || s.failed) && !a.IncludeSuspect:
			hidden++
		default:
			list = append(list, s)
		}
	}
	slices.SortFunc(list, func(x, y *subscriptionSender) int {
		return cmp.Or(cmp.Compare(y.count, x.count), y.last.Compare(x.last), strings.Compare(x.email, y.email))
	})
	total := int64(len(list))
	start := a.Position
	if start < 0 {
		start += total
	}
	start = min(max(start, 0), total)
	limit, clamped := int64(defaultSubscriptionLimit), a.Limit == nil
	if a.Limit != nil {
		limit = *a.Limit
		if limit > maxSubscriptionLimit {
			limit, clamped = maxSubscriptionLimit, true
		}
	}
	end := min(total, start+limit)
	out := make([]map[string]any, 0, end-start)
	for _, s := range list[start:end] {
		obj := map[string]any{
			"email": s.email, "name": nil, "count": s.count,
			"lastReceivedAt": utcDateString(s.last),
			"lastEmailId":    emailID(s.lastBlob),
		}
		if s.name != "" {
			obj["name"] = s.name
		}
		st := states.Senders[s.email]
		obj["state"], obj["unsubscribedAt"] = st.state(s.last), nil
		if !st.At.IsZero() {
			obj["unsubscribedAt"] = utcDateString(st.At)
		}
		if a.IncludeSuspect {
			reasons := []string{}
			if s.junk {
				reasons = append(reasons, suspectJunk)
			}
			if s.failed {
				reasons = append(reasons, suspectFailedChecks)
			}
			obj["suspect"] = reasons
		}
		out = append(out, obj)
	}
	answer := map[string]any{
		"accountId": m.id, "since": utcDateString(since),
		"senders": out, "hidden": hidden, "notIndexed": notIndexed, "position": start,
	}
	if clamped {
		answer["limit"] = limit
	}
	if a.CalculateTotal {
		answer["total"] = total
	}
	return answer, nil
}

// utcDateString is a time as a JMAP UTCDate, to the second.
func utcDateString(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z")
}

// subscriptionAccount is the account a Subscription method works on: the mailbox's own or a linked one's.
func (c *call) subscriptionAccount(id *string) (*mailAcct, *methodError) {
	m, e := c.mailAccount(id)
	if e != nil {
		return nil, e
	}
	if m.shared {
		return nil, &methodError{Type: "accountNotSupportedByMethod", Description: "Subscriptions are the signed-in mailbox's own and its linked accounts': use one of those."}
	}
	return m, nil
}

// subscriptionSenders gathers the senders of the account's listed mail from the word index, by address, with what
// was received since; and how many messages the index does not hold yet.
func (c *call) subscriptionSenders(m *mailAcct, since time.Time) (map[string]*subscriptionSender, int, *methodError) {
	ix, err := m.index()
	if err != nil {
		return nil, 0, c.storeFailed(err)
	}
	junkFolders, leftOut := map[string]bool{}, map[string]bool{}
	for _, f := range m.h.Folders() {
		switch f.Role {
		case "junk":
			junkFolders[f.ID] = true
		case "sent", "drafts", "trash":
			leftOut[f.ID] = true
		}
	}
	// A message in two folders (a move a crash cut short) counts once, and as junk when either is Junk. A copy in Sent,
	// Drafts or Trash is not looked at: the mailbox's own mass mail is no subscription, and lastEmailId is never a
	// message in the Trash. The working memory is a blob id, a time and a flag a message, and a sender a listed one.
	type message struct {
		at   time.Time
		junk bool
	}
	blobs := make([]string, 0, len(ix.all))
	msgs := make([]message, 0, len(ix.all))
	seen := make(map[string]int, len(ix.all))
	for _, loc := range ix.all {
		if leftOut[loc.folder] {
			continue
		}
		blob := loc.msg.Blob
		i, ok := seen[blob]
		if !ok {
			i = len(blobs)
			seen[blob] = i
			blobs = append(blobs, blob)
			msgs = append(msgs, message{at: loc.msg.InternalDate})
		}
		if junkFolders[loc.folder] || slices.ContainsFunc(loc.msg.Keywords, func(k string) bool { return strings.EqualFold(k, "$junk") }) {
			msgs[i].junk = true
		}
	}
	seen = nil
	found, err := m.h.Find(nil, blobs)
	if err != nil && found == nil {
		return nil, 0, c.storeFailed(err)
	}
	if err != nil { // what could not be read counts as not indexed
		c.srv.log.Error("jmap subscriptions: part of the word index could not be read", "account", c.account.Address, "error", err.Error())
	}
	senders := map[string]*subscriptionSender{}
	notIndexed := 0
	for i, blob := range blobs {
		if !found.Held(i) {
			notIndexed++
			continue
		}
		row := found.Row(i)
		if !row.Unsubscribe || row.Sender == "" {
			continue
		}
		s := senders[row.Sender]
		if s == nil {
			s = &subscriptionSender{email: row.Sender}
			senders[row.Sender] = s
		}
		received := msgs[i].at
		if row.SenderName != "" && (s.name == "" || received.After(s.nameAt)) {
			s.name, s.nameAt = row.SenderName, received
		}
		s.junk = s.junk || msgs[i].junk
		s.failed = s.failed || row.FailedChecks
		if received.Before(since) {
			continue
		}
		s.count++
		if s.lastBlob == "" || received.After(s.last) || received.Equal(s.last) && blob > s.lastBlob {
			s.last, s.lastBlob = received, blob
		}
	}
	return senders, notIndexed, nil
}
