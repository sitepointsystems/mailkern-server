package jmapd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// The capabilities this server knows: core, and mail (RFC 8621) from M4.2 (CapMail, mailbox.go).
const (
	CapCore = "urn:ietf:params:jmap:core"
)

// knownCapabilities are those a request may name; contacts only when the server has the address books (api).
var knownCapabilities = map[string]bool{CapCore: true, CapMail: true, CapSubmission: true, CapContacts: true, CapCalendars: true, CapNotes: true, CapSieve: true, CapVacationResponse: true, CapPrincipals: true, CapLinkedAccounts: true, CapTodos: true, CapSubscriptions: true, CapLabels: true, CapDomainIcons: true, CapAI: true, CapCalendarCopyRules: true, CapMailboxSettings: true}

// The request-level errors (RFC 8620, 3.6.1), sent as RFC 7807 problem details.
const (
	errUnknownCapability = "urn:ietf:params:jmap:error:unknownCapability"
	errNotJSON           = "urn:ietf:params:jmap:error:notJSON"
	errNotRequest        = "urn:ietf:params:jmap:error:notRequest"
	errLimit             = "urn:ietf:params:jmap:error:limit"
)

const (
	maxUsing  = 32  // capabilities named in one request
	maxCallID = 256 // bytes of a method call id or name
	maxIDLen  = 255 // an Id (RFC 8620, 1.2)
)

// methodError is a method-level error (RFC 8620, 3.6.2). Properties and RetryAfter are the linked accounts' errors
// (linkedaccounts.go): the fields an invalidArguments names, and the seconds a rateLimit asks to wait.
type methodError struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Properties  []string `json:"properties,omitempty"`
	RetryAfter  int      `json:"retryAfter,omitempty"`
}

// call is the context of one method call.
type call struct {
	ctx     context.Context // the request's; nil in tests means context.Background
	srv     *Server
	account Account
	using   map[string]bool
	// created maps the creation ids of this request to the ids made (RFC 8620, 3.3 and 5.3), from the request's
	// createdIds and every create since
	created map[string]string
	tr      *trace.Trace // the request's trace for the Junk actions (junk.go), made on first use
}

// method is one JMAP method: the capability it needs and its body. It answers its response arguments, or an
// error.
type method struct {
	capability string
	run        func(c *call, args map[string]json.RawMessage) (any, *methodError)
}

// methods are the methods served: Core/echo (RFC 8620, 4) the Mailbox methods (RFC 8621, 2) and the Email reads (RFC 8621, 4).
var methods = map[string]method{
	"Core/echo":                              {capability: CapCore, run: func(_ *call, args map[string]json.RawMessage) (any, *methodError) { return args, nil }},
	"Mailbox/get":                            {capability: CapMail, run: mailboxGet},
	"Mailbox/changes":                        {capability: CapMail, run: mailboxChanges},
	"Mailbox/query":                          {capability: CapMail, run: mailboxQuery},
	"Mailbox/queryChanges":                   {capability: CapMail, run: mailboxQueryChanges},
	"Mailbox/set":                            {capability: CapMail, run: mailboxSet},
	"Principal/get":                          {capability: CapPrincipals, run: principalGet},
	"Principal/changes":                      {capability: CapPrincipals, run: principalChanges},
	"Principal/query":                        {capability: CapPrincipals, run: principalQuery},
	"Principal/queryChanges":                 {capability: CapPrincipals, run: principalQueryChanges},
	"Blob/copy":                              {capability: CapCore, run: blobCopy},
	"Email/get":                              {capability: CapMail, run: emailGet},
	"Email/changes":                          {capability: CapMail, run: emailChanges},
	"Thread/get":                             {capability: CapMail, run: threadGet},
	"Thread/changes":                         {capability: CapMail, run: threadChanges},
	"Email/query":                            {capability: CapMail, run: emailQuery},
	"Email/queryChanges":                     {capability: CapMail, run: emailQueryChanges},
	"Email/set":                              {capability: CapMail, run: emailSet},
	"Email/import":                           {capability: CapMail, run: emailImport},
	"Email/copy":                             {capability: CapMail, run: emailCopy},
	"Identity/get":                           {capability: CapSubmission, run: identityGet},
	"Identity/changes":                       {capability: CapSubmission, run: identityChanges},
	"Identity/set":                           {capability: CapSubmission, run: identitySet},
	"EmailSubmission/get":                    {capability: CapSubmission, run: submissionGet},
	"EmailSubmission/changes":                {capability: CapSubmission, run: submissionChanges},
	"EmailSubmission/query":                  {capability: CapSubmission, run: submissionQuery},
	"EmailSubmission/queryChanges":           {capability: CapSubmission, run: submissionQueryChanges},
	"EmailSubmission/set":                    {capability: CapSubmission, run: submissionSet},
	"AddressBook/get":                        {capability: CapContacts, run: addressBookGet},
	"AddressBook/changes":                    {capability: CapContacts, run: addressBookChanges},
	"AddressBook/set":                        {capability: CapContacts, run: addressBookSet},
	"ContactCard/get":                        {capability: CapContacts, run: contactCardGet},
	"ContactCard/changes":                    {capability: CapContacts, run: contactCardChanges},
	"ContactCard/query":                      {capability: CapContacts, run: contactCardQuery},
	"ContactCard/queryChanges":               {capability: CapContacts, run: contactCardQueryChanges},
	"ContactCard/set":                        {capability: CapContacts, run: contactCardSet},
	"ContactCard/copy":                       {capability: CapContacts, run: contactCardCopy},
	"Calendar/get":                           {capability: CapCalendars, run: calendarGet},
	"Calendar/changes":                       {capability: CapCalendars, run: calendarChanges},
	"Calendar/set":                           {capability: CapCalendars, run: calendarSet},
	"CalendarEvent/get":                      {capability: CapCalendars, run: calendarEventGet},
	"CalendarEvent/changes":                  {capability: CapCalendars, run: calendarEventChanges},
	"CalendarEvent/query":                    {capability: CapCalendars, run: calendarEventQuery},
	"CalendarEvent/queryChanges":             {capability: CapCalendars, run: calendarEventQueryChanges},
	"CalendarEvent/set":                      {capability: CapCalendars, run: calendarEventSet},
	"CalendarEvent/copy":                     {capability: CapCalendars, run: calendarEventCopy},
	"ParticipantIdentity/get":                {capability: CapCalendars, run: participantIdentityGet},
	"ParticipantIdentity/changes":            {capability: CapCalendars, run: participantIdentityChanges},
	"ParticipantIdentity/set":                {capability: CapCalendars, run: participantIdentitySet},
	"CalendarEventNotification/get":          {capability: CapCalendars, run: notificationGet},
	"CalendarEventNotification/changes":      {capability: CapCalendars, run: notificationChanges},
	"CalendarEventNotification/set":          {capability: CapCalendars, run: notificationSet},
	"CalendarEventNotification/query":        {capability: CapCalendars, run: notificationQuery},
	"CalendarEventNotification/queryChanges": {capability: CapCalendars, run: notificationQueryChanges},
	"Note/get":                               {capability: CapNotes, run: noteGet},
	"Note/changes":                           {capability: CapNotes, run: noteChanges},
	"Note/query":                             {capability: CapNotes, run: noteQuery},
	"Note/queryChanges":                      {capability: CapNotes, run: noteQueryChanges},
	"Note/set":                               {capability: CapNotes, run: noteSet},
	"Todo/get":                               {capability: CapTodos, run: todoGet},
	"Todo/changes":                           {capability: CapTodos, run: todoChanges},
	"Todo/query":                             {capability: CapTodos, run: todoQuery},
	"Todo/queryChanges":                      {capability: CapTodos, run: todoQueryChanges},
	"Todo/set":                               {capability: CapTodos, run: todoSet},
	"Todo/tags":                              {capability: CapTodos, run: todoTags},
	"TodoComment/get":                        {capability: CapTodos, run: todoCommentGet},
	"TodoComment/changes":                    {capability: CapTodos, run: todoCommentChanges},
	"TodoComment/query":                      {capability: CapTodos, run: todoCommentQuery},
	"TodoComment/queryChanges":               {capability: CapTodos, run: todoQueryChanges},
	"TodoComment/set":                        {capability: CapTodos, run: todoCommentSet},
	"SieveScript/get":                        {capability: CapSieve, run: sieveGet},
	"SieveScript/changes":                    {capability: CapSieve, run: sieveChanges},
	"SieveScript/query":                      {capability: CapSieve, run: sieveQuery},
	"SieveScript/queryChanges":               {capability: CapSieve, run: sieveQueryChanges},
	"SieveScript/set":                        {capability: CapSieve, run: sieveSet},
	"SieveScript/validate":                   {capability: CapSieve, run: sieveValidate},
	"VacationResponse/get":                   {capability: CapVacationResponse, run: vacationGet},
	"VacationResponse/set":                   {capability: CapVacationResponse, run: vacationSet},
	"Label/get":                              {capability: CapLabels, run: labelGet},
	"DomainIcon/get":                         {capability: CapDomainIcons, run: domainIconGet},
	"Label/set":                              {capability: CapLabels, run: labelSet},
	"Label/applyToSender":                    {capability: CapLabels, run: labelApplyToSender},
	"Label/applyToSenderStatus":              {capability: CapLabels, run: labelApplyToSenderStatus},
	"PushSubscription/get":                   {capability: CapCore, run: pushSubscriptionGet},
	"PushSubscription/set":                   {capability: CapCore, run: pushSubscriptionSet},
	"LinkedAccount/get":                      {capability: CapLinkedAccounts, run: linkedMethod("LinkedAccount/get")},
	"LinkedAccount/set":                      {capability: CapLinkedAccounts, run: linkedMethod("LinkedAccount/set")},
	"LinkedAccount/check":                    {capability: CapLinkedAccounts, run: linkedMethod("LinkedAccount/check")},
	"LinkedAccount/lookup":                   {capability: CapLinkedAccounts, run: linkedMethod("LinkedAccount/lookup")},
	"LinkedAccount/signIn":                   {capability: CapLinkedAccounts, run: linkedMethod("LinkedAccount/signIn")},
	"LinkedAccount/signInStatus":             {capability: CapLinkedAccounts, run: linkedMethod("LinkedAccount/signInStatus")},
	"Ai/translate":                           {capability: CapAI, run: aiTextMethod("Ai/translate")},
	"Ai/rewrite":                             {capability: CapAI, run: aiTextMethod("Ai/rewrite")},
	"Ai/summarize":                           {capability: CapAI, run: aiSummarize},
	"Ai/draftReply":                          {capability: CapAI, run: aiDraftReply},
	"Ai/suggestSubject":                      {capability: CapAI, run: aiTextMethod("Ai/suggestSubject")},
	"AiSettings/get":                         {capability: CapAI, run: aiTextMethod("AiSettings/get")},
	"AiSettings/set":                         {capability: CapAI, run: aiTextMethod("AiSettings/set")},
	"CalendarCopyRule/get":                   {capability: CapCalendarCopyRules, run: copyRuleMethod("CalendarCopyRule/get")},
	"CalendarCopyRule/set":                   {capability: CapCalendarCopyRules, run: copyRuleMethod("CalendarCopyRule/set")},
	"MailboxSettings/get":                    {capability: CapMailboxSettings, run: settingsMethod("MailboxSettings/get")},
	"MailboxSettings/set":                    {capability: CapMailboxSettings, run: settingsMethod("MailboxSettings/set")},
	"Subscription/query":                     {capability: CapSubscriptions, run: subscriptionQuery},
	"Subscription/unsubscribe":               {capability: CapSubscriptions, run: subscriptionUnsubscribe},
	"Subscription/archive":                   {capability: CapSubscriptions, run: subscriptionArchive},
}

// withFollowUps is a method's answer followed by more responses under the same call id, as EmailSubmission/set
// is followed by an implicit Email/set (RFC 8621, 7.5).
type withFollowUps struct {
	main any
	then []followUp
}

type followUp struct {
	name string
	args any
}

type invocation struct {
	name   string
	args   json.RawMessage
	callID string
}

func (i invocation) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{i.name, i.args, i.callID})
}

type apiRequest struct {
	using      []string
	calls      []invocation
	createdIDs map[string]string
	hasCreated bool
}

type problem struct {
	status int
	typ    string
	detail string
	limit  string
}

// parseRequest reads and checks a Request object (RFC 8620, 3.3) from a body already within MaxSizeRequest.
func parseRequest(body []byte, maxDepth, maxCalls int) (apiRequest, *problem) {
	if !utf8.Valid(body) || !json.Valid(body) {
		return apiRequest{}, &problem{status: 400, typ: errNotJSON, detail: "The request is not I-JSON."}
	}
	if !checkDepth(body, maxDepth) {
		return apiRequest{}, &problem{status: 400, typ: errNotRequest, detail: "The request nests deeper than " + strconv.Itoa(maxDepth) + "."}
	}
	var raw struct {
		Using       *[]string          `json:"using"`
		MethodCalls *[]json.RawMessage `json:"methodCalls"`
		CreatedIDs  *map[string]string `json:"createdIds"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil || raw.Using == nil || raw.MethodCalls == nil {
		return apiRequest{}, &problem{status: 400, typ: errNotRequest, detail: "The request is not a JMAP Request object."}
	}
	if len(*raw.Using) > maxUsing {
		return apiRequest{}, &problem{status: 400, typ: errNotRequest, detail: "The request names too many capabilities."}
	}
	for _, c := range *raw.Using {
		if !knownCapabilities[c] {
			return apiRequest{}, &problem{status: 400, typ: errUnknownCapability, detail: "The capability " + strconv.Quote(printable(c, 100)) + " is not supported."}
		}
	}
	if len(*raw.MethodCalls) > maxCalls {
		return apiRequest{}, &problem{status: 400, typ: errLimit, limit: "maxCallsInRequest", detail: "The request has more than " + strconv.Itoa(maxCalls) + " method calls."}
	}
	req := apiRequest{using: *raw.Using}
	if raw.CreatedIDs != nil {
		req.createdIDs, req.hasCreated = *raw.CreatedIDs, true
		for k, v := range req.createdIDs {
			if !validID(k) || !validID(v) {
				return apiRequest{}, &problem{status: 400, typ: errNotRequest, detail: "createdIds holds an id that is not an Id."}
			}
		}
	}
	for _, rc := range *raw.MethodCalls {
		var parts []json.RawMessage
		var inv invocation
		if json.Unmarshal(rc, &parts) != nil || len(parts) != 3 ||
			json.Unmarshal(parts[0], &inv.name) != nil || json.Unmarshal(parts[2], &inv.callID) != nil ||
			len(inv.name) > maxCallID || len(inv.callID) > maxCallID || !isObject(parts[1]) {
			return apiRequest{}, &problem{status: 400, typ: errNotRequest, detail: "A method call is not [name, arguments, call id]."}
		}
		inv.args = parts[1]
		req.calls = append(req.calls, inv)
	}
	return req, nil
}

func isObject(raw json.RawMessage) bool {
	b := bytes.TrimLeft(raw, " \t\r\n")
	return len(b) > 0 && b[0] == '{'
}

// validID: 1 to 255 characters of the base64url alphabet (RFC 8620, 1.2).
func validID(s string) bool {
	if s == "" || len(s) > maxIDLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// printable cuts s to n bytes and replaces what is not printable ASCII, for error texts.
func printable(s string, n int) string {
	b := []byte(s)
	if len(b) > n {
		b = b[:n]
	}
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}

// run processes the method calls in order (RFC 8620, 3.3 and 3.7) and returns the responses.
func (r apiRequest) run(c *call) []invocation {
	var out []invocation
	decoded := map[int]any{} // responses decoded for result references, by index in out
	for _, inv := range r.calls {
		args, merr := r.resolve(inv, out, decoded)
		if merr == nil {
			m, ok := methods[inv.name]
			switch {
			case !ok || !c.using[m.capability]:
				merr = &methodError{Type: "unknownMethod"}
			default:
				var res any
				res, merr = m.run(c, args)
				if merr == nil {
					var then []followUp
					if w, ok := res.(withFollowUps); ok {
						res, then = w.main, w.then
					}
					enc, err := json.Marshal(res)
					if err != nil {
						merr = &methodError{Type: "serverFail"}
					} else {
						out = append(out, invocation{name: inv.name, args: enc, callID: inv.callID})
						for _, f := range then {
							if fe, err := json.Marshal(f.args); err == nil {
								out = append(out, invocation{name: f.name, args: fe, callID: inv.callID})
							}
						}
						continue
					}
				}
			}
		}
		enc, _ := json.Marshal(merr)
		out = append(out, invocation{name: "error", args: enc, callID: inv.callID})
	}
	return out
}

// resolve decodes a call's arguments and replaces each "#name" result reference with its value.
func (r apiRequest) resolve(inv invocation, done []invocation, decoded map[int]any) (map[string]json.RawMessage, *methodError) {
	var args map[string]json.RawMessage
	if json.Unmarshal(inv.args, &args) != nil {
		return nil, &methodError{Type: "invalidArguments", Description: "The arguments are not an object."}
	}
	for key, raw := range args {
		if len(key) == 0 || key[0] != '#' {
			continue
		}
		name := key[1:]
		if _, both := args[name]; both {
			return nil, &methodError{Type: "invalidArguments", Description: "Both " + strconv.Quote(printable(name, 100)) + " and its result reference are given."}
		}
		var ref struct {
			ResultOf *string `json:"resultOf"`
			Name     *string `json:"name"`
			Path     *string `json:"path"`
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&ref) != nil || ref.ResultOf == nil || ref.Name == nil || ref.Path == nil {
			return nil, &methodError{Type: "invalidResultReference", Description: "Not a ResultReference."}
		}
		value, ok := lookupResult(done, decoded, *ref.ResultOf, *ref.Name, *ref.Path)
		if !ok {
			return nil, &methodError{Type: "invalidResultReference", Description: "The reference does not resolve."}
		}
		enc, err := json.Marshal(value)
		if err != nil {
			return nil, &methodError{Type: "invalidResultReference"}
		}
		delete(args, key)
		args[name] = enc
	}
	return args, nil
}

// lookupResult finds the first earlier response with the call id and name and applies the path to it.
func lookupResult(done []invocation, decoded map[int]any, callID, name, path string) (any, bool) {
	for i, d := range done {
		if d.callID != callID || d.name != name {
			continue
		}
		v, ok := decoded[i]
		if !ok {
			dec := json.NewDecoder(bytes.NewReader(d.args))
			dec.UseNumber()
			if dec.Decode(&v) != nil {
				return nil, false
			}
			decoded[i] = v
		}
		return evalPointer(v, path)
	}
	return nil, false
}

// api serves POST to the API URL.
func (s *Server) api(w http.ResponseWriter, r *http.Request, acc Account) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		s.problem(w, &problem{status: 400, typ: errNotJSON, detail: "The content type must be application/json."})
		return
	}
	if !s.requests.take(acc.Mailbox) {
		s.counts.add(CountTooManyRequests)
		s.problem(w, &problem{status: 400, typ: errLimit, limit: "maxConcurrentRequests", detail: "Too many requests at once for this account."})
		return
	}
	defer s.requests.release(acc.Mailbox)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(s.cfg.MaxSizeRequest)))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		s.counts.add(CountTooLarge)
		s.problem(w, &problem{status: 400, typ: errLimit, limit: "maxSizeRequest", detail: "The request is larger than " + strconv.Itoa(s.cfg.MaxSizeRequest) + " bytes."})
		return
	case err != nil:
		return
	}
	req, p := parseRequest(body, s.cfg.MaxDepth, s.cfg.MaxCallsInRequest)
	if p == nil && s.contacts == nil && slices.Contains(req.using, CapContacts) {
		p = &problem{status: 400, typ: errUnknownCapability, detail: "The capability " + strconv.Quote(CapContacts) + " is not supported."}
	}
	if p == nil && s.sharing == nil && slices.Contains(req.using, CapPrincipals) {
		p = &problem{status: 400, typ: errUnknownCapability, detail: "The capability " + strconv.Quote(CapPrincipals) + " is not supported."}
	}
	for _, u := range []string{CapCalendars, CapTodos} { // the todos are the calendars' to-dos
		if p == nil && s.calendars == nil && slices.Contains(req.using, u) {
			p = &problem{status: 400, typ: errUnknownCapability, detail: "The capability " + strconv.Quote(u) + " is not supported."}
		}
	}
	if p == nil && slices.Contains(req.using, CapLinkedAccounts) {
		if _, offered := s.linkedCapability(r.Context()); !offered {
			p = &problem{status: 400, typ: errUnknownCapability, detail: "The capability " + strconv.Quote(CapLinkedAccounts) + " is not supported."}
		}
	}
	if p == nil && !s.copyRulesOffered() && slices.Contains(req.using, CapCalendarCopyRules) {
		p = &problem{status: 400, typ: errUnknownCapability, detail: "The capability " + strconv.Quote(CapCalendarCopyRules) + " is not supported."}
	}
	if p == nil && s.mailboxSettings == nil && slices.Contains(req.using, CapMailboxSettings) {
		p = &problem{status: 400, typ: errUnknownCapability, detail: "The capability " + strconv.Quote(CapMailboxSettings) + " is not supported."}
	}
	if p == nil && slices.Contains(req.using, CapAI) {
		if _, offered := s.aiCapability(r.Context(), acc); !offered {
			p = &problem{status: 400, typ: errUnknownCapability, detail: "The capability " + strconv.Quote(CapAI) + " is not supported."}
		}
	}
	if p != nil {
		s.counts.add(CountBadRequests)
		s.problem(w, p)
		return
	}
	s.counts.add(CountAPIRequests)
	if s.push != nil {
		s.push.seen(acc)
	}
	c := &call{ctx: r.Context(), srv: s, account: acc, using: map[string]bool{}, created: req.createdIDs}
	if c.created == nil {
		c.created = map[string]string{}
	}
	for _, u := range req.using {
		c.using[u] = true
	}
	resp := struct {
		MethodResponses []invocation       `json:"methodResponses"`
		CreatedIDs      *map[string]string `json:"createdIds,omitempty"`
		SessionState    string             `json:"sessionState"`
	}{MethodResponses: req.run(c), SessionState: s.sessionState(acc)}
	if resp.MethodResponses == nil {
		resp.MethodResponses = []invocation{}
	}
	if req.hasCreated {
		// The ids sent, with those made by this request (RFC 8620, 3.4).
		resp.CreatedIDs = &c.created
	}
	s.writeJSON(w, http.StatusOK, resp)
}
