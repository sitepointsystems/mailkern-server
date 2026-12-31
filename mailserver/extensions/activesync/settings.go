// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"html"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// Settings statuses ([MS-ASCMD] 2.2.3.177.15).
const (
	settingsOK            = "1"
	settingsProtocolError = "2"
	settingsServerError   = "4"
	settingsBadArguments  = "5"
)

// settings answers the Settings command ([MS-ASCMD] 2.2.1.18) for a provisioned device: a device information Set is
// stored in the mailbox's device state (state.go), a user information Get gives the mailbox's address, Oof reads and
// sets the mailbox's vacation response (#782), and the settings not served (DevicePassword,
// RightsManagementInformation) answer a protocol error each.
func (h *Handler) settings(acc Account, req request, in *Node) (*Node, int) {
	if ok, status := h.provisioned(acc, req); !ok {
		return E("Settings:Settings", T("Settings:Status", status)), http.StatusOK
	}
	if in == nil || in.Name != "Settings:Settings" || len(in.Children) == 0 {
		return E("Settings:Settings", T("Settings:Status", settingsProtocolError)), http.StatusOK
	}
	out := E("Settings:Settings", T("Settings:Status", settingsOK))
	for _, c := range in.Children {
		switch c.Name {
		case "Settings:DeviceInformation":
			status := settingsOK
			if set := c.Child("Settings:Set"); set == nil {
				status = settingsProtocolError
			} else {
				h.noteDevice(acc, req, set)
			}
			out.Children = append(out.Children, E(c.Name, T("Settings:Status", status)))
		case "Settings:UserInformation":
			if c.Child("Settings:Get") == nil {
				out.Children = append(out.Children, E(c.Name, T("Settings:Status", settingsProtocolError)))
				continue
			}
			// 14.0 lists the addresses directly; 14.1 and later in Accounts.
			get := E("Settings:Get", E("Settings:EmailAddresses", T("Settings:SmtpAddress", acc.Address)))
			if req.Version != "14.0" {
				get = E("Settings:Get", E("Settings:Accounts", E("Settings:Account",
					T("Settings:UserDisplayName", acc.Address),
					E("Settings:EmailAddresses", T("Settings:PrimarySmtpAddress", acc.Address)))))
			}
			out.Children = append(out.Children, E(c.Name, T("Settings:Status", settingsOK), get))
		case "Settings:Oof":
			out.Children = append(out.Children, h.oof(acc, c))
		default:
			out.Children = append(out.Children, E(c.Name, T("Settings:Status", settingsProtocolError)))
		}
	}
	return out, http.StatusOK
}

// The out-of-office states ([MS-ASCMD] 2.2.3.122).
const (
	oofOff   = "0"
	oofOn    = "1"
	oofTimed = "2"
)

// The bounds an open-ended vacation response is shown with as a timed one: ActiveSync's timed state needs both.
var (
	oofOpenStart = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	oofOpenEnd   = time.Date(2099, 12, 31, 23, 59, 59, 0, time.UTC)
)

// oof answers Oof ([MS-ASCMD] 2.2.3.119) over the mailbox's vacation response (package vacation, work item #836), the
// one JMAP's VacationResponse and the delivery read; there is no second copy.
//
//   - Get: OofState 0 when the response is off, 2 (timed) when it has a start or an end (an open one shown as
//     2000-01-01 or 2099-12-31), else 1; the same reply as the three messages (internal, known external, unknown
//     external), in the body type the device asks for (an HTML-only reply made text for Text, a text one escaped for
//     HTML).
//   - Set: 0 turns it off (its text and dates stay), 1 on with no dates, 2 on from StartTime to EndTime (EndTime after
//     StartTime). Mailkern sends one reply to everyone: the reply is the first enabled message in the order internal,
//     known external, unknown external, kept as text (an HTML one made text, so no device can put active content in
//     a reply); with none enabled the text stays. The subject stays (ActiveSync has none).
func (h *Handler) oof(acc Account, c *Node) *Node {
	status := func(s string, rest ...*Node) *Node {
		return E("Settings:Oof", append([]*Node{T("Settings:Status", s)}, rest...)...)
	}
	mu := h.locks.of(acc.Mailbox)
	mu.Lock()
	defer mu.Unlock()
	v, err := h.host.Vacation(acc.Mailbox)
	var r ext.VacationReply
	if err == nil {
		r, err = v.Read()
	}
	if err != nil {
		h.log.Error("activesync out-of-office could not be read", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		return status(settingsServerError)
	}
	if get := c.Child("Settings:Get"); get != nil {
		asHTML := strings.EqualFold(get.ChildText("Settings:BodyType"), "HTML")
		state := oofOff
		var times []*Node
		switch {
		case !r.IsEnabled:
		case r.FromDate != nil || r.ToDate != nil:
			state = oofTimed
			from, to := oofOpenStart, oofOpenEnd
			if r.FromDate != nil {
				from = *r.FromDate
			}
			if r.ToDate != nil {
				to = *r.ToDate
			}
			times = []*Node{T("Settings:StartTime", easTime(from)), T("Settings:EndTime", easTime(to))}
		default:
			state = oofOn
		}
		body, bodyType := oofReply(v, r, asHTML)
		enabled := "0"
		if r.IsEnabled {
			enabled = "1"
		}
		g := E("Settings:Get", append([]*Node{T("Settings:OofState", state)}, times...)...)
		for _, aud := range []string{"Settings:AppliesToInternal", "Settings:AppliesToExternalKnown", "Settings:AppliesToExternalUnknown"} {
			g.Children = append(g.Children, E("Settings:OofMessage", E(aud), T("Settings:Enabled", enabled),
				T("Settings:ReplyMessage", body), T("Settings:BodyType", bodyType)))
		}
		return status(settingsOK, g)
	}
	set := c.Child("Settings:Set")
	if set == nil {
		return status(settingsProtocolError)
	}
	next := r
	switch set.ChildText("Settings:OofState") {
	case oofOff:
		next.IsEnabled = false
	case oofOn:
		next.IsEnabled, next.FromDate, next.ToDate = true, nil, nil
	case oofTimed:
		from, ok1 := parseEASTime(set.ChildText("Settings:StartTime"))
		to, ok2 := parseEASTime(set.ChildText("Settings:EndTime"))
		if !ok1 || !ok2 || !to.After(from) {
			return status(settingsBadArguments)
		}
		from, to = from.UTC(), to.UTC()
		next.IsEnabled, next.FromDate, next.ToDate = true, &from, &to
	default:
		return status(settingsProtocolError)
	}
	text, found := "", false
	for _, aud := range []string{"Settings:AppliesToInternal", "Settings:AppliesToExternalKnown", "Settings:AppliesToExternalUnknown"} {
		for _, m := range set.Children {
			if found || m.Name != "Settings:OofMessage" || m.Child(aud) == nil || m.ChildText("Settings:Enabled") != "1" {
				continue
			}
			text, found = m.ChildText("Settings:ReplyMessage"), true
			if strings.EqualFold(m.ChildText("Settings:BodyType"), "HTML") {
				text = strings.TrimSpace(v.Text(text))
			}
		}
	}
	if found {
		if len(text) > ext.MaxVacationText || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			return status(settingsBadArguments)
		}
		next.TextBody, next.HTMLBody = &text, nil
	}
	if sameVacation(r, next) {
		return status(settingsOK)
	}
	if err := v.Write(next); err != nil {
		h.log.Error("activesync out-of-office could not be stored", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		return status(settingsServerError)
	}
	h.log.Info("activesync out-of-office updated", "account", acc.Address, "tenant", acc.Tenant, "enabled", next.IsEnabled)
	return status(settingsOK)
}

// oofReply is the reply in the body type asked for, and that type's name.
func oofReply(v ext.Vacation, r ext.VacationReply, asHTML bool) (string, string) {
	text, htm := "", ""
	if r.TextBody != nil {
		text = *r.TextBody
	}
	if r.HTMLBody != nil {
		htm = *r.HTMLBody
	}
	if asHTML {
		if htm == "" && text != "" {
			htm = strings.ReplaceAll(html.EscapeString(text), "\n", "<br>\n")
		}
		return htm, "HTML"
	}
	if text == "" && htm != "" {
		text = strings.TrimSpace(v.Text(htm))
	}
	return text, "Text"
}

func sameVacation(a, b ext.VacationReply) bool {
	eqT := func(x, y *time.Time) bool { return x == nil && y == nil || x != nil && y != nil && x.Equal(*y) }
	eqS := func(x, y *string) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	return a.IsEnabled == b.IsEnabled && eqT(a.FromDate, b.FromDate) && eqT(a.ToDate, b.ToDate) &&
		eqS(a.TextBody, b.TextBody) && eqS(a.HTMLBody, b.HTMLBody)
}
