// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"strconv"
	"time"
)

// The mail window (#2623): how far back the mail on a phone goes. A phone set to "No limit", and one that names no
// FilterType, asks for the whole mailbox ([MS-ASCMD] 2.2.3.68.2), tens of thousands of messages, which made Mail on the
// iPhone slow and hang. So the server sends at most Config.MailWindow, a month by default, and a device that asks for
// less gets less. What falls out of the window leaves the phone as a SoftDelete: the message stays in the mailbox, in
// the webmail, in the other programs and in the phone's search on the server.
//
// The Drafts are not capped: a draft on the phone that is older than the window is still to be written. Calendars are
// not either: their filter leaves out past events, and "everything" there is what a calendar should show.

// The FilterType values of mail with a time in them, and their days.
var filterDays = map[int]int{1: 1, 2: 3, 3: 7, 4: 14, 5: 31, 6: 92, 7: 183}

// DefaultMailWindow is the FilterType of one month.
const DefaultMailWindow = 5

// envMailWindow is the setting MK_EXT_ACTIVESYNC_MAIL_WINDOW: the most days of mail a phone gets, one of those Apple's
// profile and the FilterType both have (1, 3, 7, 14, 31), or 0 for no cap. Empty: a month.
const envMailWindow = "MAIL_WINDOW"

// parseMailWindow reads the setting as a FilterType; false for a value that is none of them.
func parseMailWindow(s string) (int, bool) {
	switch s {
	case "":
		return DefaultMailWindow, true
	case "0":
		return 0, true
	}
	for f := 1; f <= DefaultMailWindow; f++ {
		if s == strconv.Itoa(filterDays[f]) {
			return f, true
		}
	}
	return DefaultMailWindow, false
}

// mailFilter is the FilterType a mail folder is synced with: the device's, or the cap when the device asks for more.
func (h *Handler) mailFilter(coll mailColl, filter int) int {
	window := h.cfg.MailWindow
	if window == 0 || coll.folder.Role == "drafts" || filter >= 1 && filter <= window {
		return filter
	}
	return window
}

// mailCutoff is the oldest date a mail folder is synced from; zero for all of it.
func (h *Handler) mailCutoff(coll mailColl, filter int) time.Time {
	return filterCutoff(h.mailFilter(coll, filter), h.now())
}

// profileDays is MailNumberOfPastDaysToSync of the Apple profile: the cap, or a month when there is none.
func (h *Handler) profileDays() int {
	if d := filterDays[h.cfg.MailWindow]; d != 0 {
		return d
	}
	return filterDays[DefaultMailWindow]
}
