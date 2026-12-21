package jmapd

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Sending mail (RFC 8621, 6 and 7; M4.4): Identity and EmailSubmission.
//
//   - An account has an Identity for its own address ("i1") and one for each of its aliases (M5.2b): the senders a
//     mailbox may use (docs/MAILSERVER.md, section 5). Identities follow the mailbox's aliases in the control plane;
//     they cannot be made or destroyed over JMAP. Their display name and signatures can be changed (identity.go).
//   - EmailSubmission/set create sends at once (maxDelayedSend is 0, undoStatus is always "final") through the
//     Submitter: in mk-mail, the SMTP submission path (smtpd.Server.Submit), so a JMAP message goes out exactly
//     as one submitted on 587 does, through the control plane's sending path and with the same limits.
//   - Every From and Sender address of the message must be one of the account's own addresses, or for an Identity of
//     a mailbox it may send as the forms of sendas.go (M8.2d), and the envelope's MAIL FROM must be the chosen
//     identity's (its default). Without an envelope the recipients are the
//     To, Cc and Bcc addresses. Bcc is removed from the message sent.
//   - onSuccessUpdateEmail and onSuccessDestroyEmail run as an implicit Email/set, answered after the
//     EmailSubmission/set response.
//   - Submissions are kept in memory, the last maxSubmissionsKept per account, for /get, /query and /changes; a
//     restart forgets them (the sent message is in the Sent folder when the client saved it there).

// CapSubmission is the JMAP submission capability (RFC 8621).
const CapSubmission = "urn:ietf:params:jmap:submission"

// identityID is the id of the Identity of an account's own address.
const identityID = "i1"

// identityState is the Identity state of an account without aliases, as it was before them.
const identityState = "1"

// accountIdentity is one sender an account may use: its own address or one of its aliases.
type accountIdentity struct {
	id, email string
	delegated bool   // a mailbox the account may send as (M8.2d, sendas.go)
	linked    string // the id of the linked account it is (#1033, linkedsend.go)
	name      string // a linked account's display name, until the person sets one
}

// identities are the account's Identities: its own address ("i1") first, then one per alias, sorted. An alias's id
// comes from its address, so it stays the same while the alias exists, whatever else changes.
func (a Account) identities() []accountIdentity {
	out := []accountIdentity{{id: identityID, email: a.Address}}
	aliases := slices.Clone(a.Aliases)
	slices.Sort(aliases)
	for _, alias := range slices.Compact(aliases) {
		if alias == "" || strings.EqualFold(alias, a.Address) {
			continue
		}
		sum := sha256.Sum256([]byte(strings.ToLower(alias)))
		out = append(out, accountIdentity{id: "a" + hex.EncodeToString(sum[:8]), email: alias})
	}
	return out
}

// identity is the account's Identity with that id.
func (a Account) identity(id string) (accountIdentity, bool) {
	for _, i := range a.identities() {
		if i.id == id {
			return i, true
		}
	}
	return accountIdentity{}, false
}

// identityStateOf is the Identity state: "1" without aliases, else drawn from the alias list, so it changes when
// the list does and comes back when the list does.
func identityStateOf(a Account) string {
	ids := a.identities()
	if len(ids) == 1 {
		return identityState
	}
	h := sha256.New()
	for _, i := range ids[1:] {
		h.Write([]byte(strings.ToLower(i.email) + "\n"))
	}
	return "2-" + hex.EncodeToString(h.Sum(nil)[:8])
}

// unknownIdentity is the invalidProperties description for an EmailSubmission whose identityId is not in the
// account's Identity list.
const unknownIdentity = "identityId must be one of the account's identities."

// owns reports whether address is one of the account's identities' addresses, in any case.
func (a Account) owns(address string) bool {
	for _, i := range a.identities() {
		if strings.EqualFold(i.email, address) {
			return true
		}
	}
	return false
}

const (
	maxSubmissionsKept    = 200
	maxSubmissionAccounts = 10000
	submitTimeout         = 2 * time.Minute
)

// Submitter sends a message for an account, from the envelope sender from (the account's address or one of its
// aliases), to the envelope recipients. A *SubmitRefusal says why it was not sent;
// any other error means it may be tried again.
type Submitter interface {
	Submit(ctx context.Context, acc Account, from string, rcpts []string, msg []byte) (SubmitOutcome, error)
}

// SubmitOutcome is where a sent message went.
type SubmitOutcome struct {
	TraceID         string
	Local, Outbound []string
	// Spooled: the outside recipients' part waits in the outbound spool until the sending path answers (#1553).
	Spooled bool
}

// SubmitRefusal is a message not sent: Recipients names the recipients refused, with the SMTP reply each had;
// otherwise Reply is the SMTP reply to the whole message. Temporary is set for a 4xx reply.
type SubmitRefusal struct {
	Recipients map[string]string
	Reply      string
	Code       int
	Temporary  bool
}

func (r *SubmitRefusal) Error() string { return "jmapd: submission refused: " + r.Reply }

// SetSubmitter lets EmailSubmission/set send through sub. Call it before the server serves. Without it, a create
// is refused with forbiddenToSend.
func (s *Server) SetSubmitter(sub Submitter) { s.submitter = sub }

func (s *Server) submissionCapability() map[string]any {
	return map[string]any{"maxDelayedSend": 0, "submissionExtensions": map[string][]string{}}
}

// ---- Identity: identity.go ----

// pickProperties reads a properties argument against the known ones; id always comes.
func pickProperties(given *[]string, known []string, typ string) ([]string, *methodError) {
	if given == nil {
		return known, nil
	}
	props := []string{"id"}
	for _, p := range *given {
		if !slices.Contains(known, p) {
			return nil, invalidArguments(typ + " has no property " + printable(p, 100) + ".")
		}
		if !slices.Contains(props, p) {
			props = append(props, p)
		}
	}
	return props, nil
}

func only(obj map[string]any, props []string) map[string]any {
	out := make(map[string]any, len(props))
	for _, p := range props {
		out[p] = obj[p]
	}
	return out
}

// ---- The submissions kept ----

type envelopeAddress struct {
	Email      string          `json:"email"`
	Parameters json.RawMessage `json:"parameters"`
}

type submissionEnvelope struct {
	MailFrom envelopeAddress   `json:"mailFrom"`
	RcptTo   []envelopeAddress `json:"rcptTo"`
}

type deliveryStatus struct {
	SMTPReply string `json:"smtpReply"`
	Delivered string `json:"delivered"`
	Displayed string `json:"displayed"`
}

type submission struct {
	seq        uint64
	id         string
	identityID string
	emailID    string
	threadID   string
	envelope   submissionEnvelope
	sendAt     time.Time
	status     map[string]deliveryStatus
	uncopied   bool // sent as a linked account whose Sent folder did not take it: the draft is kept
}

func (s submission) object() map[string]any {
	return map[string]any{
		"id": s.id, "identityId": s.identityID, "emailId": s.emailID, "threadId": s.threadID,
		"envelope": s.envelope, "sendAt": s.sendAt.UTC().Format(time.RFC3339), "undoStatus": "final",
		"deliveryStatus": s.status, "dsnBlobIds": []string{}, "mdnBlobIds": []string{},
	}
}

var submissionProperties = []string{"id", "identityId", "emailId", "threadId", "envelope", "sendAt", "undoStatus", "deliveryStatus", "dsnBlobIds", "mdnBlobIds"}

// submissionLog is one account's submissions: a sequence number per change, and the changes a state can be
// brought forward over.
type submissionLog struct {
	epoch     string
	seq       uint64
	floor     uint64 // a state below this cannot be brought forward: what changed then is forgotten
	items     []submission
	destroyed []struct {
		seq uint64
		id  string
		was uint64 // the seq it was created at
	}
}

func (l *submissionLog) state() string { return l.epoch + "-" + strconv.FormatUint(l.seq, 10) }

type submissions struct {
	mu   sync.Mutex
	logs map[store.Mailbox]*submissionLog
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// log returns an account's log; call with mu held.
func (s *submissions) log(mb store.Mailbox) *submissionLog {
	if s.logs == nil {
		s.logs = map[store.Mailbox]*submissionLog{}
	}
	l := s.logs[mb]
	if l == nil {
		if len(s.logs) >= maxSubmissionAccounts {
			for k := range s.logs {
				delete(s.logs, k) // one account's history goes; its clients start over
				break
			}
		}
		l = &submissionLog{epoch: randomHex(4)}
		s.logs[mb] = l
	}
	return l
}

func (s *submissions) add(mb store.Mailbox, sub submission) submission {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.log(mb)
	l.seq++
	sub.seq = l.seq
	l.items = append(l.items, sub)
	if len(l.items) > maxSubmissionsKept {
		l.floor = l.items[0].seq
		l.items = l.items[1:]
	}
	return sub
}

func (s *submissions) snapshot(mb store.Mailbox) ([]submission, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.log(mb)
	return slices.Clone(l.items), l.state()
}

func (s *submissions) state(mb store.Mailbox) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.log(mb).state()
}

func (s *submissions) destroy(mb store.Mailbox, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.log(mb)
	i := slices.IndexFunc(l.items, func(x submission) bool { return x.id == id })
	if i < 0 {
		return false
	}
	l.seq++
	l.destroyed = append(l.destroyed, struct {
		seq uint64
		id  string
		was uint64
	}{l.seq, id, l.items[i].seq})
	l.items = slices.Delete(l.items, i, i+1)
	if len(l.destroyed) > maxSubmissionsKept {
		l.floor = max(l.floor, l.destroyed[0].seq)
		l.destroyed = l.destroyed[1:]
	}
	return true
}

// changes since a state: ok is false when the state cannot be brought forward.
func (s *submissions) changes(mb store.Mailbox, since string) (created, destroyed []string, now string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.log(mb)
	epoch, n, cut := strings.Cut(since, "-")
	seq, err := strconv.ParseUint(n, 10, 64)
	if !cut || err != nil || epoch != l.epoch || seq > l.seq || seq < l.floor {
		return nil, nil, l.state(), false
	}
	created, destroyed = []string{}, []string{}
	for _, it := range l.items {
		if it.seq > seq {
			created = append(created, it.id)
		}
	}
	for _, d := range l.destroyed {
		if d.seq > seq && d.was <= seq {
			destroyed = append(destroyed, d.id)
		}
	}
	return created, destroyed, l.state(), true
}

// ---- EmailSubmission/get, /changes, /query, /queryChanges ----

// submissionAccount checks the accountId of an EmailSubmission or Identity method: the session's own account, or a
// shared one with a Mailbox that gives maySubmit (shared.go). A shared account without one has no submission
// capability: accountNotSupportedByMethod.
func (c *call) submissionAccount(acct *string) (*mailAcct, *methodError) {
	m, e := c.mailAccount(acct)
	if e != nil {
		return nil, e
	}
	if !m.mayAny(acl.Post) || m.linked != "" { // a linked account is sent from through its Identity in the own account
		return nil, &methodError{Type: "accountNotSupportedByMethod"}
	}
	return m, nil
}

// subKey is the key of the session's submissions in an account: its own mailbox, or for a shared account one of
// its own, apart from those of its own account and of every other session in that account.
func (c *call) subKey(m *mailAcct) store.Mailbox {
	if !m.shared {
		return c.account.Mailbox
	}
	return sharedSubKey(c.account.Mailbox, m.owner.Mailbox)
}

func sharedSubKey(viewer, owner store.Mailbox) store.Mailbox {
	return store.Mailbox{Tenant: viewer.Tenant, ID: viewer.ID + "/" + owner.ID}
}

func submissionGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.submissionAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, submissionProperties, "EmailSubmission")
	if e != nil {
		return nil, e
	}
	items, state := c.srv.submissions.snapshot(c.subKey(m))
	byID := map[string]submission{}
	var ids []string
	for _, it := range items {
		byID[it.id] = it
		ids = append(ids, it.id)
	}
	if a.IDs != nil {
		ids = *a.IDs
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge"}
	}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, given := range ids {
		if seen[given] {
			continue
		}
		seen[given] = true
		id, _ := c.resolveID(given)
		it, ok := byID[id]
		if !ok {
			notFound = append(notFound, given)
			continue
		}
		list = append(list, only(it.object(), props))
	}
	return map[string]any{"accountId": *a.AccountID, "state": state, "list": list, "notFound": notFound}, nil
}

func submissionChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.submissionAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.SinceState == nil {
		return nil, invalidArguments("sinceState is required.")
	}
	if a.MaxChanges != nil && *a.MaxChanges < 1 {
		return nil, invalidArguments("maxChanges is a positive number.")
	}
	created, destroyed, now, ok := c.srv.submissions.changes(c.subKey(m), *a.SinceState)
	if !ok || a.MaxChanges != nil && int64(len(created)+len(destroyed)) > *a.MaxChanges {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	}
	return map[string]any{"accountId": *a.AccountID, "oldState": *a.SinceState, "newState": now, "hasMoreChanges": false,
		"created": created, "updated": []string{}, "destroyed": destroyed}, nil
}

func submissionQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string `json:"accountId"`
		Filter    *struct {
			IdentityIDs *[]string `json:"identityIds"`
			EmailIDs    *[]string `json:"emailIds"`
			ThreadIDs   *[]string `json:"threadIds"`
			UndoStatus  *string   `json:"undoStatus"`
			Before      *string   `json:"before"`
			After       *string   `json:"after"`
		} `json:"filter"`
		Sort *[]struct {
			Property    string  `json:"property"`
			IsAscending *bool   `json:"isAscending"`
			Collation   *string `json:"collation"`
		} `json:"sort"`
		Position       int64   `json:"position"`
		Anchor         *string `json:"anchor"`
		AnchorOffset   int64   `json:"anchorOffset"`
		Limit          *int64  `json:"limit"`
		CalculateTotal bool    `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.submissionAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	items, state := c.srv.submissions.snapshot(c.subKey(m))
	var before, after *time.Time
	if f := a.Filter; f != nil {
		for _, d := range []struct {
			s    *string
			into **time.Time
		}{{f.Before, &before}, {f.After, &after}} {
			if d.s != nil {
				t, ok := utcDate(*d.s)
				if !ok {
					return nil, invalidArguments("before and after are UTCDates.")
				}
				*d.into = &t
			}
		}
	}
	var out []submission
	for _, it := range items {
		if f := a.Filter; f != nil {
			obj := it.object()
			switch {
			case f.IdentityIDs != nil && !slices.Contains(*f.IdentityIDs, it.identityID),
				f.EmailIDs != nil && !slices.Contains(*f.EmailIDs, it.emailID),
				f.ThreadIDs != nil && !slices.Contains(*f.ThreadIDs, obj["threadId"].(string)),
				f.UndoStatus != nil && *f.UndoStatus != "final",
				before != nil && !it.sendAt.Before(*before),
				after != nil && it.sendAt.Before(*after):
				continue
			}
		}
		out = append(out, it)
	}
	if a.Sort != nil {
		for _, s := range *a.Sort {
			if s.Collation != nil || s.Property != "emailId" && s.Property != "threadId" && s.Property != "sentAt" {
				return nil, &methodError{Type: "unsupportedSort", Description: "EmailSubmission sorts by emailId, threadId and sentAt."}
			}
		}
		sorts := *a.Sort
		slices.SortStableFunc(out, func(x, y submission) int {
			for _, s := range sorts {
				r := 0
				switch s.Property {
				case "emailId", "threadId":
					r = strings.Compare(x.emailID, y.emailID)
				default:
					r = x.sendAt.Compare(y.sendAt)
				}
				if s.IsAscending != nil && !*s.IsAscending {
					r = -r
				}
				if r != 0 {
					return r
				}
			}
			return cmpInt(int64(x.seq), int64(y.seq))
		})
	}
	if a.Limit != nil && *a.Limit < 0 {
		return nil, invalidArguments("limit must not be negative.")
	}
	total := int64(len(out))
	start := a.Position
	if a.Anchor != nil {
		i := slices.IndexFunc(out, func(x submission) bool { return x.id == *a.Anchor })
		if i < 0 {
			return nil, &methodError{Type: "anchorNotFound"}
		}
		start = int64(i) + a.AnchorOffset
	} else if start < 0 {
		start += total
	}
	start = min(max(start, 0), total)
	limit, clamped := int64(maxQueryLimit), true
	if a.Limit != nil && *a.Limit <= maxQueryLimit {
		limit, clamped = *a.Limit, false
	}
	ids := []string{}
	for _, it := range out[start:min(total, start+limit)] {
		ids = append(ids, it.id)
	}
	res := map[string]any{"accountId": *a.AccountID, "queryState": state, "canCalculateChanges": false, "position": start, "ids": ids}
	if clamped {
		res["limit"] = limit
	}
	if a.CalculateTotal {
		res["total"] = total
	}
	return res, nil
}

func submissionQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID       *string          `json:"accountId"`
		Filter          *json.RawMessage `json:"filter"`
		Sort            *json.RawMessage `json:"sort"`
		SinceQueryState *string          `json:"sinceQueryState"`
		MaxChanges      *int64           `json:"maxChanges"`
		UpToID          *string          `json:"upToId"`
		CalculateTotal  bool             `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.submissionAccount(a.AccountID); e != nil {
		return nil, e
	}
	return nil, &methodError{Type: "cannotCalculateChanges", Description: "Query the submissions again."}
}

// ---- EmailSubmission/set ----

func submissionSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID             *string                               `json:"accountId"`
		IfInState             *string                               `json:"ifInState"`
		Create                map[string]map[string]json.RawMessage `json:"create"`
		Update                map[string]map[string]json.RawMessage `json:"update"`
		Destroy               []string                              `json:"destroy"`
		OnSuccessUpdateEmail  map[string]map[string]json.RawMessage `json:"onSuccessUpdateEmail"`
		OnSuccessDestroyEmail []string                              `json:"onSuccessDestroyEmail"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.submissionAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	mb := c.subKey(m)
	old := c.srv.submissions.state(mb)
	if a.IfInState != nil && *a.IfInState != old {
		return nil, &methodError{Type: "stateMismatch"}
	}
	created, notCreated := map[string]any{}, map[string]setError{}
	notUpdated, notDestroyed := map[string]setError{}, map[string]setError{}
	var destroyed []string
	emailOf := map[string]string{}  // submission id to its email id, for the onSuccess changes
	uncopied := map[string]string{} // the Emails whose draft is kept (linkedsend.go)

	cids := make([]string, 0, len(a.Create))
	for cid, obj := range a.Create {
		if !validID(cid) || obj == nil {
			return nil, invalidArguments("A creation id is not an Id, or its object is null.")
		}
		cids = append(cids, cid)
	}
	slices.Sort(cids)
	for _, cid := range cids {
		sub, se, err := c.createSubmission(m, a.Create[cid])
		switch {
		case err != nil:
			return nil, c.storeFailed(err)
		case se != nil:
			notCreated[cid] = *se
		default:
			sub = c.srv.submissions.add(mb, sub)
			c.srv.hub.signal(c.account.Mailbox)
			created[cid] = map[string]any{"id": sub.id, "threadId": sub.object()["threadId"], "sendAt": sub.object()["sendAt"], "undoStatus": "final"}
			c.created[cid] = sub.id
			emailOf[sub.id] = sub.emailID
			if sub.uncopied {
				uncopied[sub.emailID] = "The message was sent, but it could not be put into the linked account's Sent folder; this copy is kept."
			}
		}
	}
	items, _ := c.srv.submissions.snapshot(mb)
	for _, it := range items {
		if _, ok := emailOf[it.id]; !ok {
			emailOf[it.id] = it.emailID
		}
	}
	for given, patch := range a.Update {
		id, _ := c.resolveID(given)
		if _, ok := emailOf[id]; !ok {
			notUpdated[given] = setError{Type: "notFound"}
			continue
		}
		if raw, ok := patch["undoStatus"]; ok && len(patch) == 1 && sameJSON(raw, "canceled") {
			notUpdated[given] = setError{Type: "cannotUnsend", Description: "The message was sent at once."}
			continue
		}
		notUpdated[given] = *badProps("Only undoStatus may be set, to canceled.", "undoStatus")
	}
	for _, given := range a.Destroy {
		id, _ := c.resolveID(given)
		if c.srv.submissions.destroy(mb, id) {
			destroyed = append(destroyed, id)
			c.srv.hub.signal(c.account.Mailbox)
		} else {
			notDestroyed[given] = setError{Type: "notFound"}
		}
	}

	res := map[string]any{"accountId": *a.AccountID, "oldState": old, "newState": c.srv.submissions.state(mb),
		"created": orNil(created), "updated": nil, "destroyed": nil,
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed)}
	if len(destroyed) > 0 {
		res["destroyed"] = destroyed
	}

	// The implicit Email/set for the submissions that succeeded (RFC 8621, 7.5).
	succeeded := func(ref string) (string, bool) {
		if cid, ok := strings.CutPrefix(ref, "#"); ok {
			if _, made := created[cid]; !made {
				return "", false
			}
		}
		id, ok := c.resolveID(ref)
		e, known := emailOf[id]
		return e, ok && known
	}
	es := emailSetArgs{AccountID: a.AccountID, Update: map[string]map[string]json.RawMessage{}, kept: uncopied}
	for ref, patch := range a.OnSuccessUpdateEmail {
		if e, ok := succeeded(ref); ok && patch != nil {
			es.Update[e] = patch
		}
	}
	for _, ref := range a.OnSuccessDestroyEmail {
		if e, ok := succeeded(ref); ok && !slices.Contains(es.Destroy, e) {
			es.Destroy = append(es.Destroy, e)
		}
	}
	if len(es.Update) == 0 && len(es.Destroy) == 0 {
		return res, nil
	}
	setRes, merr := c.runEmailSet(m, es)
	if merr != nil {
		return withFollowUps{main: res, then: []followUp{{name: "error", args: merr}}}, nil
	}
	return withFollowUps{main: res, then: []followUp{{name: "Email/set", args: setRes}}}, nil
}

// createSubmission checks one EmailSubmission and sends its message.
func (c *call) createSubmission(m *mailAcct, obj map[string]json.RawMessage) (submission, *setError, error) {
	var bad []string
	for k := range obj {
		if k != "identityId" && k != "emailId" && k != "envelope" {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return submission{}, badProps("An EmailSubmission to create has identityId, emailId and envelope.", bad...), nil
	}
	var identityRef, emailRef string
	// One answer for an identityId that is missing, never was, or was a mailbox the account may no longer send as
	// (a revoke counts at once), so it never tells whether a mailbox exists.
	if json.Unmarshal(obj["identityId"], &identityRef) != nil {
		return submission{}, badProps(unknownIdentity, "identityId"), nil
	}
	identity, known := c.srv.sendIdentity(c.account, identityRef)
	if !known {
		return submission{}, badProps(unknownIdentity, "identityId"), nil
	}
	if json.Unmarshal(obj["emailId"], &emailRef) != nil {
		return submission{}, badProps("emailId is required.", "emailId"), nil
	}
	if c.srv.submitter == nil && identity.linked == "" {
		return submission{}, &setError{Type: "forbiddenToSend", Description: "Sending is not set up on this server."}, nil
	}
	emailRealID, ok := c.resolveID(emailRef)
	ix, err := m.index()
	if err != nil {
		return submission{}, nil, err
	}
	loc, there := ix.byBlob[blobOf(emailRealID)]
	if !ok || !there {
		return submission{}, badProps("emailId names no Email here.", "emailId"), nil
	}
	if !m.on(loc.folder).Has(acl.Post) {
		return submission{}, &setError{Type: "forbiddenToSend", Description: "The mailbox the Email is in does not allow sending it (maySubmit)."}, nil
	}
	if loc.msg.Size > maxCreatedEmail {
		return submission{}, &setError{Type: "tooLarge", Description: "The message is over " + strconv.Itoa(maxCreatedEmail) + " bytes."}, nil
	}
	om, err := openMessage(m.h, loc.msg)
	if err != nil {
		return submission{}, badProps("emailId names no Email here.", "emailId"), nil
	}
	defer om.close()
	if om.Parsed == nil {
		return submission{}, &setError{Type: "invalidEmail", Description: "The message is beyond the parser's limits."}, nil
	}
	froms, _ := lastField(om.Fields, "From", formAddresses).([]mailtext.Address)
	if len(froms) == 0 {
		return submission{}, &setError{Type: "invalidEmail", Description: "The message has no From address.", Properties: []string{"from"}}, nil
	}
	senders, _ := lastField(om.Fields, "Sender", formAddresses).([]mailtext.Address)
	if !checkSenders(c.account, identity, emailsOf(froms), emailsOf(senders)) || fieldCount(om, "From") > 1 || fieldCount(om, "Sender") > 1 {
		return submission{}, &setError{Type: "forbiddenFrom", Description: "This account sends only as its own address and its aliases, and as the mailboxes it may send as (From that mailbox, Sender absent or its own)."}, nil
	}

	env := submissionEnvelope{MailFrom: envelopeAddress{Email: identity.email}}
	if raw, ok := obj["envelope"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &env) != nil {
			return submission{}, badProps("envelope is mailFrom and rcptTo.", "envelope"), nil
		}
		if !strings.EqualFold(env.MailFrom.Email, identity.email) {
			return submission{}, &setError{Type: "forbiddenMailFrom", Description: "MAIL FROM is the identity's address, " + identity.email + "."}, nil
		}
		for _, p := range append([]envelopeAddress{env.MailFrom}, env.RcptTo...) {
			if len(p.Parameters) > 0 && string(p.Parameters) != "null" {
				return submission{}, badProps("SMTP parameters are not supported.", "envelope"), nil
			}
		}
	} else {
		seen := map[string]bool{}
		for _, field := range []string{"To", "Cc", "Bcc"} {
			list, _ := lastField(om.Fields, field, formAddresses).([]mailtext.Address)
			for _, a := range list {
				if k := strings.ToLower(a.Email); !seen[k] {
					seen[k] = true
					env.RcptTo = append(env.RcptTo, envelopeAddress{Email: a.Email})
				}
			}
		}
	}
	if len(env.RcptTo) == 0 {
		return submission{}, &setError{Type: "noRecipients", Description: "The message has no recipients."}, nil
	}
	rcpts := make([]string, len(env.RcptTo))
	for i, r := range env.RcptTo {
		rcpts[i] = r.Email
	}

	data := make([]byte, loc.msg.Size)
	if n, err := om.ra.ReadAt(data, 0); n != len(data) {
		return submission{}, nil, err
	}
	data = withoutFields(data, om, "Bcc")

	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, linkedSendTimeout)
	defer cancel()
	var out SubmitOutcome
	var kept bool
	var taken map[string]deliveryStatus
	if identity.linked != "" { // through the linked account's own SMTP, never this installation's (linkedsend.go)
		var se *setError
		if kept, taken, se = c.sendLinked(ctx, identity, rcpts, data); se != nil {
			return submission{}, se, nil
		}
	} else {
		out, err = c.srv.submitter.Submit(ctx, c.account, identity.email, rcpts, data)
	}
	var refused *SubmitRefusal
	switch {
	case errors.As(err, &refused):
		return submission{}, refusalError(refused), nil
	case err != nil:
		c.srv.log.Warn("jmap submission failed", "account", accountID(c.account.Mailbox), "error", err.Error())
		return submission{}, &setError{Type: "serverUnavailable", Description: "The message cannot be sent now; try again later."}, nil
	}
	sub := submission{id: "S" + randomHex(12), identityID: identity.id, emailID: emailID(loc.msg.Blob), threadID: threadID(loc.msg), envelope: env, sendAt: time.Now(), status: map[string]deliveryStatus{}}
	if taken != nil {
		sub.status, sub.uncopied = taken, !kept
	}
	reply := "250 2.0.0 Ok: queued as " + out.TraceID
	for _, r := range out.Local {
		sub.status[r] = deliveryStatus{SMTPReply: reply, Delivered: "queued", Displayed: "unknown"}
	}
	if out.Spooled {
		// the sending path did not answer: the outside part waits in mk-mail's outbound spool (#1553), still pending
		reply = "250 2.0.0 Queued; it is sent when the sending service answers; queued as " + out.TraceID
	}
	for _, r := range out.Outbound {
		sub.status[r] = deliveryStatus{SMTPReply: reply, Delivered: "queued", Displayed: "unknown"}
	}
	for i := range env.RcptTo {
		if env.RcptTo[i].Parameters == nil {
			env.RcptTo[i].Parameters = json.RawMessage("null")
		}
	}
	if env.MailFrom.Parameters == nil {
		env.MailFrom.Parameters = json.RawMessage("null")
	}
	sub.envelope = env
	return sub, nil, nil
}

// refusalError is the SetError for a message the submission path did not send.
func refusalError(r *SubmitRefusal) *setError {
	if len(r.Recipients) > 0 {
		var addrs []string
		for a := range r.Recipients {
			addrs = append(addrs, a)
		}
		slices.Sort(addrs)
		desc := "Recipients refused: "
		for i, a := range addrs {
			if i > 0 {
				desc += "; "
			}
			desc += printable(a, 100) + ": " + printable(r.Recipients[a], 200)
		}
		return &setError{Type: "invalidRecipients", Description: desc, Properties: nil, InvalidRecipients: addrs}
	}
	se := &setError{Type: "forbiddenToSend", Description: printable(r.Reply, 300)}
	switch {
	case r.Code == 552:
		se.Type = "tooLarge"
	case r.Code == 452 && strings.Contains(r.Reply, "recipients"):
		se.Type = "tooManyRecipients"
	case r.Temporary:
		se.Type = "serverUnavailable"
	}
	return se
}

// withoutFields is the message with every field of that name removed from its top header.
func withoutFields(data []byte, om *openedMessage, name string) []byte {
	var out bytes.Buffer
	last := int64(0)
	for _, f := range om.Parsed.Fields {
		if !strings.EqualFold(f.Name, name) || f.Range.Start < last || f.Range.End > int64(len(data)) {
			continue
		}
		out.Write(data[last:f.Range.Start])
		last = f.Range.End
	}
	if last == 0 {
		return data
	}
	out.Write(data[last:])
	return out.Bytes()
}
