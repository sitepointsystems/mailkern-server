// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/vacation"
)

// The vacation response (RFC 8621, section 8; work item #836): VacationResponse/get and /set under
// urn:ietf:params:jmap:vacationresponse.
//
//   - One object per account, id "singleton". /set only updates it: a create or a destroy is the "singleton"
//     SetError. isEnabled, fromDate, toDate (UTCDate or null), subject, textBody and htmlBody (string or null).
//   - Kept in the mailbox's "vacation" setting (package vacation), so it is backed up and restored with it. The
//     delivery reads it and sends the replies (package delivery, vacation.go), through the mailbox's own sending
//     path; nothing here sends.
//   - Limits: subject vacation.MaxSubject bytes on one line; textBody vacation.MaxTextBody and htmlBody
//     vacation.MaxHTMLBody bytes (tooLarge). An htmlBody with active content is refused as an htmlSignature is
//     (identity.go). A toDate that is not after fromDate is refused: the response would never answer.
//   - The state is the setting's change counter. Each change is logged ("jmap vacation response updated", with the
//     account, the tenant, whether it is on and the names of the properties changed; never their text): the mail
//     server's audit trail of a mailbox's own changes, as with identities. Push: "VacationResponse".

// CapVacationResponse is the JMAP vacation response capability (RFC 8621).
const CapVacationResponse = "urn:ietf:params:jmap:vacationresponse"

const vacationID = "singleton"

var vacationProperties = []string{"id", "isEnabled", "fromDate", "toDate", "subject", "textBody", "htmlBody"}

func (s *Server) loadVacation(mb store.Mailbox) (vacation.Response, error) {
	if s.store == nil {
		return vacation.Response{Version: 1}, nil
	}
	return vacation.Load(s.store, mb)
}

func vacationState(r vacation.Response) string { return strconv.FormatUint(r.Seq, 10) }

// vacationStateOf is the account's VacationResponse state now, for push; "" when the setting cannot be read.
func (s *Server) vacationStateOf(acc Account) string {
	r, err := s.loadVacation(acc.Mailbox)
	if err != nil {
		return ""
	}
	return vacationState(r)
}

func jmapDate(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

func vacationObject(r vacation.Response) map[string]any {
	return map[string]any{"id": vacationID, "isEnabled": r.IsEnabled, "fromDate": jmapDate(r.FromDate), "toDate": jmapDate(r.ToDate),
		"subject": r.Subject, "textBody": r.TextBody, "htmlBody": r.HTMLBody}
}

func vacationGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailbox(a.AccountID); e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, vacationProperties, "VacationResponse")
	if e != nil {
		return nil, e
	}
	r, err := c.srv.loadVacation(c.account.Mailbox)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	list, notFound := []map[string]any{}, []string{}
	if a.IDs == nil {
		list = append(list, only(vacationObject(r), props))
	} else {
		if len(*a.IDs) > c.srv.cfg.MaxObjectsInGet {
			return nil, &methodError{Type: "requestTooLarge"}
		}
		seen := map[string]bool{}
		for _, id := range *a.IDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			if id == vacationID {
				list = append(list, only(vacationObject(r), props))
			} else {
				notFound = append(notFound, id)
			}
		}
	}
	return map[string]any{"accountId": *a.AccountID, "state": vacationState(r), "list": list, "notFound": notFound}, nil
}

func vacationSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string                               `json:"accountId"`
		IfInState *string                               `json:"ifInState"`
		Create    map[string]map[string]json.RawMessage `json:"create"`
		Update    map[string]map[string]json.RawMessage `json:"update"`
		Destroy   []string                              `json:"destroy"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailbox(a.AccountID); e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	c.srv.vacationMu.Lock()
	defer c.srv.vacationMu.Unlock()
	r, err := c.srv.loadVacation(c.account.Mailbox)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	oldState := vacationState(r)
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	singleton := setError{Type: "singleton", Description: "The account has one VacationResponse, \"singleton\": update it."}
	notCreated, notUpdated, notDestroyed := map[string]setError{}, map[string]setError{}, map[string]setError{}
	updated := map[string]any{}
	for cid := range a.Create {
		notCreated[cid] = singleton
	}
	for _, id := range a.Destroy {
		if id == vacationID {
			notDestroyed[id] = singleton
		} else {
			notDestroyed[id] = setError{Type: "notFound"}
		}
	}
	newState := oldState
	for id, patch := range a.Update {
		if id != vacationID {
			notUpdated[id] = setError{Type: "notFound"}
			continue
		}
		next, fields, se := patchVacation(r, patch)
		if se != nil {
			notUpdated[id] = *se
			continue
		}
		updated[id] = nil
		if len(fields) == 0 {
			continue
		}
		next.Seq = r.Seq + 1
		if c.srv.store != nil {
			if err := vacation.Save(c.srv.store, c.account.Mailbox, next); err != nil {
				return nil, c.storeFailed(err)
			}
		}
		r = next
		newState = vacationState(r)
		c.srv.log.Info("jmap vacation response updated", "account", c.account.Address, "tenant", c.account.Tenant,
			"enabled", r.IsEnabled, "properties", strings.Join(fields, ","))
		c.srv.hub.signal(c.account.Mailbox)
	}
	return map[string]any{"accountId": *a.AccountID, "oldState": oldState, "newState": newState,
		"created": nil, "updated": orNil(updated), "destroyed": nil,
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed)}, nil
}

// patchVacation applies a VacationResponse/set update: the response after it and the properties whose value
// changed. One refused property refuses the whole update.
func patchVacation(cur vacation.Response, patch map[string]json.RawMessage) (vacation.Response, []string, *setError) {
	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	next := cur
	var fields, bad []string
	for _, k := range keys {
		raw := patch[k]
		switch k {
		case "id":
			if !sameJSON(raw, vacationID) {
				bad = append(bad, k)
			}
		case "isEnabled":
			var v bool
			if json.Unmarshal(raw, &v) != nil || strings.TrimSpace(string(raw)) == "null" {
				return cur, nil, badProps("isEnabled is true or false.", k)
			}
			if v != next.IsEnabled {
				next.IsEnabled = v
				fields = append(fields, k)
			}
		case "fromDate", "toDate":
			var s *string
			if json.Unmarshal(raw, &s) != nil {
				return cur, nil, badProps(k+" is a UTCDate or null.", k)
			}
			var t *time.Time
			if s != nil {
				d, ok := utcDate(*s)
				if !ok {
					return cur, nil, badProps(k+" is a UTCDate or null.", k)
				}
				d = d.UTC()
				t = &d
			}
			field := &next.FromDate
			if k == "toDate" {
				field = &next.ToDate
			}
			if !sameTime(*field, t) {
				*field = t
				fields = append(fields, k)
			}
		case "subject", "textBody", "htmlBody":
			var v *string
			if json.Unmarshal(raw, &v) != nil {
				return cur, nil, badProps(k+" is a string or null.", k)
			}
			if v != nil {
				if se := checkVacationText(k, *v); se != nil {
					return cur, nil, se
				}
			}
			field := map[string]**string{"subject": &next.Subject, "textBody": &next.TextBody, "htmlBody": &next.HTMLBody}[k]
			if !sameString(*field, v) {
				*field = v
				fields = append(fields, k)
			}
		default:
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		return cur, nil, badProps("A VacationResponse has isEnabled, fromDate, toDate, subject, textBody and htmlBody.", bad...)
	}
	if next.FromDate != nil && next.ToDate != nil && !next.ToDate.After(*next.FromDate) {
		return cur, nil, badProps("toDate is after fromDate.", "fromDate", "toDate")
	}
	return next, fields, nil
}

func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func sameString(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// checkVacationText checks a subject or body against its limits.
func checkVacationText(prop, v string) *setError {
	limit := map[string]int{"subject": vacation.MaxSubject, "textBody": vacation.MaxTextBody, "htmlBody": vacation.MaxHTMLBody}[prop]
	if len(v) > limit {
		return &setError{Type: "tooLarge", Description: prop + " is over " + strconv.Itoa(limit) + " bytes.", Properties: []string{prop}}
	}
	if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
		return badProps(prop+" is not valid text.", prop)
	}
	switch prop {
	case "subject":
		if strings.ContainsAny(v, "\r\n") {
			return badProps("subject is one line.", prop)
		}
	case "htmlBody":
		if why := activeHTML(v); why != "" {
			return badProps("htmlBody has active content ("+why+"); a reply is formatted text, links and images.", prop)
		}
	}
	return nil
}
