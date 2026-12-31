// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"encoding/xml"
	"net/http"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// What the control plane shows and answers for ActiveSync (ext API 1.2, #1427 S5): the device list, the Autodiscover
// answers that point a client at Path, and the Apple profile with one Exchange account. The control plane knows none
// of it by name: it reads this from the manifest and asks through the internal calls.

// The Autodiscover the extension answers: the mobilesync response schema of XML Autodiscover ([MS-ASCMD] and
// [MS-OXDSCLI]) and the ActiveSync protocol of JSON Autodiscover.
const (
	autodiscoverResponse   = "http://schemas.microsoft.com/exchange/autodiscover/responseschema/2006"
	autodiscoverMobileSync = "http://schemas.microsoft.com/exchange/autodiscover/mobilesync/responseschema/2006"
	autodiscoverProtocol   = "ActiveSync"
)

// The profile kind: one com.apple.eas.account payload (work item #1420), which iOS shows as one account with Mail,
// Contacts, Calendars, Reminders and Notes. Apple's reference gives the payload for iOS, iPadOS and visionOS only.
const (
	profileKind     = "exchange"
	profileSentence = "one Exchange account with mail, calendars, contacts, reminders and notes"
)

func setup() *ext.Setup {
	return &ext.Setup{
		Devices: &ext.Devices{
			Title:   "ActiveSync devices",
			Help:    "The phones and tablets that set this mailbox up as an Exchange account. Removing one makes it set the account up again; nothing is wiped on the device.",
			Removed: "The device was removed. It has to set the account up again.",
			Fields: []ext.DeviceField{
				{Key: "friendly_name", Label: "Name", Kind: "text"},
				{Key: "model", Label: "Model", Kind: "text"},
				{Key: "type", Label: "Type", Kind: "text"},
				{Key: "os", Label: "System", Kind: "text"},
				{Key: "user_agent", Label: "Client", Kind: "text"},
				{Key: "first_seen", Label: "First seen", Kind: "time"},
				{Key: "last_seen", Label: "Last seen", Kind: "time"},
				{Key: "last_sync", Label: "Last sync", Kind: "time"},
				{Key: "provisioned", Label: "Set up", Kind: "flag"},
			},
		},
		Autodiscover: &ext.Autodiscover{Schemas: []string{autodiscoverMobileSync}, Protocols: []string{autodiscoverProtocol}},
		Profiles: []ext.ProfileKind{{Kind: profileKind, Label: "One Exchange account", Sentence: profileSentence,
			Protocol: Protocol, PasswordKey: "Password", Platforms: []string{"ios", "ipados", "visionos"}}},
	}
}

var _ ext.Legacy = (*Extension)(nil)

// LegacySettings: each device's state, the key "state", stays in the mailbox setting the core kept it in before
// ActiveSync was an extension, so the phones keep their sync keys.
func (e *Extension) LegacySettings() map[string]string { return map[string]string{"state": Name} }

// LegacyKey: the policy keys stay keyed by the service token, as before, so no phone has to be set up again.
func (e *Extension) LegacyKey() bool { return true }

// autodiscover answers the control plane's "autodiscover" call: where the client finds Path on the client host.
func (c deviceCalls) autodiscover(w http.ResponseWriter, req deviceCall) {
	if !validHost(req.Host) || req.Address == "" || len(req.Address) > 320 {
		answerJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	url := "https://" + req.Host + Path
	switch {
	case req.Schema == autodiscoverMobileSync && req.Protocol == "":
		answerJSON(w, http.StatusOK, map[string]string{"content_type": "application/xml", "body": mobileSyncXML(req.Address, url)})
	case req.Protocol == autodiscoverProtocol && req.Schema == "":
		answerJSON(w, http.StatusOK, map[string]string{"content_type": "application/json", "body": `{"Protocol":"` + autodiscoverProtocol + `","Url":"` + url + `"}`})
	default:
		answerJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
	}
}

// mobileSyncXML is the mobilesync Autodiscover answer for address: the one server, the endpoint at url.
func mobileSyncXML(address, url string) string {
	esc := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	a, u := esc(address), esc(url)
	return `<?xml version="1.0" encoding="utf-8"?>
<Autodiscover xmlns="` + autodiscoverResponse + `">
  <Response xmlns="` + autodiscoverMobileSync + `">
    <Culture>en:en</Culture>
    <User>
      <DisplayName>` + a + `</DisplayName>
      <EMailAddress>` + a + `</EMailAddress>
    </User>
    <Action>
      <Settings>
        <Server>
          <Type>MobileSync</Type>
          <Url>` + u + `</Url>
          <Name>` + u + `</Name>
        </Server>
      </Settings>
    </Action>
  </Response>
</Autodiscover>
`
}

// profile answers the control plane's "profile" call: the com.apple.eas.account payload, without the password and
// the identifiers, which the control plane sets.
func (c deviceCalls) profile(w http.ResponseWriter, req deviceCall) {
	if req.Kind != profileKind || !validHost(req.Host) || req.Address == "" || len(req.Address) > 320 || req.Username == "" || len(req.Username) > 320 {
		answerJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	answerJSON(w, http.StatusOK, map[string]any{"payload": map[string]any{
		"EmailAddress": req.Address,
		"Host":         req.Host,
		// the phone's "Mail Days to Sync" from the start, not the whole mailbox (#2623); the owner can change it there
		"MailNumberOfPastDaysToSync": c.h.profileDays(),
		"PayloadDescription":         "Mail, calendars, contacts, reminders and notes for " + req.Address + " (Exchange ActiveSync)",
		"PayloadDisplayName":         req.Address,
		"PayloadType":                "com.apple.eas.account",
		"SSL":                        true,
		"UserName":                   req.Username,
	}})
}

// validHost: a DNS host name of letters, digits, hyphens and dots, at most 253 bytes.
func validHost(h string) bool {
	if h == "" || len(h) > 253 || h[0] == '.' || h[0] == '-' {
		return false
	}
	for i := 0; i < len(h); i++ {
		if c := h[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}
