// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package vacation is a mailbox's vacation response (RFC 8621, section 8; work item #836): the automatic reply its
// owner switches on over JMAP (package jmapd, VacationResponse/get and /set), which the delivery sends (package
// delivery) to the senders of the mail it files while the response is on.
//
//   - The response is kept in the mailbox's "vacation" setting (store.ReadSetting), so it is backed up and restored
//     with the mailbox. Seq counts its changes: it is the JMAP state, and it starts a new period of replies.
//   - Which senders were answered is kept apart, in the "vacation-replies" setting, which only the delivery writes:
//     each sender gets at most one reply per Interval while the response is unchanged, and any change to the
//     response starts afresh. At most MaxReplies senders are remembered; the oldest go first.
//   - Reason decides whether a message gets a reply (RFC 3834 and the advice of RFC 5230, section 4): never to the
//     null sender, a list, bulk or automatic mail, a report, mail the recipient was not named in, mail whose envelope
//     sender is not authenticated (a login on this server or an SPF pass for MAIL FROM; a DMARC pass does not
//     count, as it says nothing about MAIL FROM), or the mailbox itself. Message builds the reply.
//   - The reply goes out through the mailbox's own sending path, as any mail it sends: its send limits, its pause,
//     the suppressions and the tenant's sending connection apply (mk-mail, the delivery's VacationSender). Nothing
//     here sends.
package vacation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The settings the response and its replies are kept in.
const (
	SettingName    = "vacation"
	RepliesSetting = "vacation-replies"
)

// Limits on what an owner sets.
const (
	MaxSubject  = 998      // bytes: one header line (RFC 5322, 2.1.1)
	MaxTextBody = 64 << 10 // bytes
	MaxHTMLBody = 64 << 10 // bytes
)

// Interval is how long a sender who got a reply waits before getting another one while the response is unchanged:
// RFC 5230's default of seven days.
const Interval = 7 * 24 * time.Hour

// MaxReplies bounds the senders remembered in one period.
const MaxReplies = 2000

// maxReplies is MaxReplies; tests lower it.
var maxReplies = MaxReplies

// Response is a mailbox's vacation response.
type Response struct {
	Version   int        `json:"version"`
	Seq       uint64     `json:"seq"`
	IsEnabled bool       `json:"isEnabled"`
	FromDate  *time.Time `json:"fromDate,omitempty"`
	ToDate    *time.Time `json:"toDate,omitempty"`
	Subject   *string    `json:"subject,omitempty"`
	TextBody  *string    `json:"textBody,omitempty"`
	HTMLBody  *string    `json:"htmlBody,omitempty"`
}

// Active reports whether the response answers mail received at now: it is on, and now is from FromDate (included)
// to ToDate (excluded), either of which may be open.
func (r Response) Active(now time.Time) bool {
	return r.IsEnabled && (r.FromDate == nil || !now.Before(*r.FromDate)) && (r.ToDate == nil || now.Before(*r.ToDate))
}

// Load reads a mailbox's vacation response; a mailbox without one has it off. A setting that cannot be read is an
// error.
func Load(st *store.Store, mb store.Mailbox) (Response, error) {
	data, err := st.ReadSetting(mb, SettingName)
	if errors.Is(err, fs.ErrNotExist) {
		return Response{Version: 1}, nil
	}
	if err != nil {
		return Response{}, err
	}
	var r Response
	if err := json.Unmarshal(data, &r); err != nil {
		return Response{}, fmt.Errorf("vacation: the response setting: %w", err)
	}
	if r.Version != 1 {
		return Response{}, fmt.Errorf("vacation: the response setting has version %d", r.Version)
	}
	return r, nil
}

// Save writes a mailbox's vacation response.
func Save(st *store.Store, mb store.Mailbox, r Response) error {
	r.Version = 1
	data, err := encode(r)
	if err != nil {
		return err
	}
	return st.WriteSetting(mb, SettingName, data)
}

func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// replies are the senders answered in one period: the response's Seq, and each sender (lower case) with the Unix
// time of its last reply.
type replies struct {
	Version int              `json:"version"`
	Seq     uint64           `json:"seq"`
	Sent    map[string]int64 `json:"sent"`
}

// claimMu makes Claim one read and write at a time per process: the delivery has one worker, and this keeps it so.
var claimMu sync.Mutex

// Claim records a reply to sender under the response r at now, and reports whether one may be sent: false when the
// sender got one less than Interval ago under the same response. It records before the reply is sent, so a
// delivery repeated after a crash never answers twice. A replies setting that cannot be read starts afresh.
func Claim(st *store.Store, mb store.Mailbox, r Response, sender string, now time.Time) (bool, error) {
	claimMu.Lock()
	defer claimMu.Unlock()
	var rp replies
	data, err := st.ReadSetting(mb, RepliesSetting)
	if err == nil && json.Unmarshal(data, &rp) != nil {
		rp = replies{}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		rp = replies{}
	}
	if rp.Version != 1 || rp.Seq != r.Seq || rp.Sent == nil {
		rp = replies{Version: 1, Seq: r.Seq, Sent: map[string]int64{}}
	}
	if last, ok := rp.Sent[sender]; ok && now.Sub(time.Unix(last, 0)) < Interval {
		return false, nil
	}
	for k, t := range rp.Sent {
		if now.Sub(time.Unix(t, 0)) >= Interval {
			delete(rp.Sent, k) // nothing to remember once its interval has passed
		}
	}
	for len(rp.Sent) >= maxReplies {
		oldest, at := "", int64(0)
		for k, t := range rp.Sent {
			if oldest == "" || t < at || t == at && k < oldest {
				oldest, at = k, t
			}
		}
		delete(rp.Sent, oldest)
	}
	rp.Sent[sender] = now.Unix()
	out, err := encode(rp)
	if err != nil {
		return false, err
	}
	if err := st.WriteSetting(mb, RepliesSetting, out); err != nil {
		return false, err
	}
	return true, nil
}
