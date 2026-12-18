// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Shared accounts (M8.2c): another mailbox's mail over JMAP, limited to the folders the session may read.
//
//   - Each mailbox of the session's tenant that gives the session a right (acl.Service.Owners: a shared mailbox
//     the session is a member of, a mailbox with a folder granted to it) and lets it see at least one folder ("l")
//     is an account of the session: its id is the mailbox's accountId (its Principal id), its name the mailbox's
//     address, isPersonal false. isReadOnly is true when no folder gives a right beyond reading. The account has
//     the mail capability (mayCreateTopLevelMailbox false), the submission capability when some folder gives
//     maySubmit ("p"), and RFC 9670's principals:owner, which names the session's own account and the owner.
//   - Every Mailbox, Email and Thread method, upload, download, Blob/copy and Email/copy take such an accountId.
//     The rights are acl.Service.Rights, as IMAP's, read again at every method call, so a right taken away counts
//     at the next call. A Mailbox is there when the session has "l" on its folder; an Email when it has "l" and
//     "r" on the folder the Email is in; a Thread lists only those Emails and is there when it has one.
//   - A folder whose parent the session may not see has the nearest folder above it that it may see as its
//     parentId (null at the top), and the path from there as its name, so no folder name it may not see is shown.
//   - An account, a Mailbox, an Email, a Thread or a blob the session may not know of answers exactly as one that
//     does not exist: accountNotFound, notFound, notFound in a /set, 404. A change the folder's rights do not allow
//     is forbidden: it names an object the session may know of.
//   - The writes need RFC 4314's rights, as IMAP's commands do: "k" on the parent to make a Mailbox (never at the
//     top), "x" to rename or destroy one (and "k" on the new parent), "a" to change shareWith; "i" to put an Email
//     in a Mailbox (create, import, a move in, a copy in), "t" and "e" to take one out (destroy, a move out),
//     "s", "w" and "t" for the keywords they cover. Keywords a create or import gives that the Mailbox does not
//     allow are dropped, as IMAP's APPEND drops the flags. isSubscribed is the owner's to set: it reads true.
//   - EmailSubmission sends an Email of the shared account that is in a Mailbox with maySubmit, as the session's
//     own address or one of its aliases: the shared account's Identities are the session's own, read-only.
//     Sending as the other mailbox's address is not offered: the submission path allows only the logged-in
//     mailbox's own addresses (smtpd.Submit).
//   - The states are the account's own (store.Handle.ViewState): they change only when a Mailbox, Email or Thread
//     the session may see does, or the session's rights do, so neither a state nor a push tells when something
//     happened in a folder it may not see. A state from before a change of the rights answers
//     cannotCalculateChanges, and the client fetches again. /changes leaves out what the session may not see, and
//     an Email or Thread it may no longer see is destroyed.
//   - Push: the event source and push subscriptions send StateChanges for the shared accounts too; a change of
//     another mailbox wakes the streams and the dispatcher of the mailboxes it shares with (acl.Service.Viewers).

// mailAcct is the account a mail method works on: the session's own mailbox, or another one shared with it.
type mailAcct struct {
	id     string
	h      *store.Handle
	shared bool
	// owner and rights, for a shared account: the mailbox, and the session's rights on each of its folders that
	// gives any, read when the account was resolved
	owner  acl.Principal
	rights map[string]acl.Rights
	// base: the rights the session has on every folder, as a member of a shared mailbox (acl.Member), or none
	base acl.Rights
	// linked is the linked account's id (lnk_...) when this is a linked account's mail (linkedmail.go): the session's
	// own mail, with every right
	linked string
}

// The rights an Email needs to be there, and a Mailbox.
const (
	readRights = acl.Lookup | acl.Read
	takeRights = acl.DeleteMsg | acl.Expunge
)

// on are the session's rights on a folder of the account.
func (m *mailAcct) on(folder string) acl.Rights {
	if !m.shared {
		return acl.All
	}
	return m.rights[folder]
}

func (m *mailAcct) visible(folder string) bool  { return m.on(folder).Has(acl.Lookup) }
func (m *mailAcct) readable(folder string) bool { return m.on(folder).Has(readRights) }

// view is the store's view of the account's folders: nil for the session's own, which sees every one.
func (m *mailAcct) view() store.View {
	if !m.shared {
		return nil
	}
	return m.visible
}

// rightsDigest names the session's rights on the account's folders, so a change of them changes the states: the
// rights every folder has (a member's) and each folder's that has others. A folder made or removed changes it only
// when it was given rights of its own, so a member's states go on across new folders.
func (m *mailAcct) rightsDigest() string {
	folders := make([]string, 0, len(m.rights))
	for f, r := range m.rights {
		if r != m.base {
			folders = append(folders, f)
		}
	}
	slices.Sort(folders)
	h := sha256.New()
	h.Write([]byte(m.base.String() + "\x00"))
	for _, f := range folders {
		h.Write([]byte(f + "\x00" + m.rights[f].String() + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

// state is the account's Mailbox, Email and Thread state.
func (m *mailAcct) state() string {
	if !m.shared {
		return m.h.State()
	}
	return m.h.ViewState(m.visible) + "~" + m.rightsDigest()
}

// since turns a state the client gives into the store's, and wrap a state of the store into the account's. A
// state of a shared account from before a change of the rights is not one of now.
func (m *mailAcct) since(state string) (string, bool) {
	if !m.shared {
		return state, true
	}
	s, digest, ok := strings.Cut(state, "~")
	return s, ok && digest == m.rightsDigest()
}

func (m *mailAcct) wrap(state string) string {
	if !m.shared {
		return state
	}
	return state + "~" + m.rightsDigest()
}

// summaries and names are the account's mailbox views (mailbox.go), with the folders it may see only.
func (m *mailAcct) summaries() mailboxView {
	sums, _ := m.h.Summaries()
	return m.newView(sums)
}

func (m *mailAcct) names() mailboxView {
	folders := m.h.Folders()
	sums := make([]store.FolderSummary, len(folders))
	for i, f := range folders {
		sums[i] = store.FolderSummary{FolderInfo: f}
	}
	return m.newView(sums)
}

func (m *mailAcct) newView(sums []store.FolderSummary) mailboxView {
	if m.shared {
		sums = slices.DeleteFunc(sums, func(s store.FolderSummary) bool { return !m.visible(s.ID) })
	}
	v := newView(sums, m.state())
	if m.shared {
		v.rights, v.mayShare = m.rights, true
	}
	v.linked = m.linked != ""
	return v
}

// index is every Email of the account the session may read.
func (m *mailAcct) index() (emailIndex, error) {
	if !m.shared {
		return indexEmails(m.h)
	}
	return indexEmailsIn(m.h, m.readable, m.state()), nil
}

// mayAny reports whether some folder gives every right of want.
func (m *mailAcct) mayAny(want acl.Rights) bool {
	if !m.shared {
		return true
	}
	for _, r := range m.rights {
		if r.Has(want | acl.Lookup) {
			return true
		}
	}
	return false
}

// readOnly: no folder gives a right beyond seeing and reading it.
func (m *mailAcct) readOnly() bool {
	if !m.shared {
		return false
	}
	for _, r := range m.rights {
		if r.Has(acl.Lookup) && r&^readRights != 0 {
			return false
		}
	}
	return true
}

// mailAccount checks a mail method's accountId: the session's own mailbox, or one shared with it.
func (c *call) mailAccount(acct *string) (*mailAcct, *methodError) {
	if acct == nil || *acct == accountID(c.account.Mailbox) {
		h, e := c.mailbox(acct)
		if e != nil {
			return nil, e
		}
		return &mailAcct{id: *acct, h: h}, nil
	}
	m := c.srv.sharedAccount(c.account, *acct)
	if m == nil {
		return nil, &methodError{Type: "accountNotFound"}
	}
	return m, nil
}

// sharedAccount resolves another mailbox's accountId for the session: nil when it is not a mailbox of the
// session's tenant that lets the session see a folder, which is the same as not existing.
func (s *Server) sharedAccount(acc Account, id string) *mailAcct {
	if s.store == nil || !validID(id) || id == accountID(acc.Mailbox) {
		return nil
	}
	if m := s.linkedAccount(acc, id); m != nil {
		return m // a linked account's mail (linkedmail.go)
	}
	if s.sharing == nil {
		return nil
	}
	for _, p := range s.sharing.Principals(acc.Mailbox.Tenant) {
		if accountID(p.Mailbox) == id && p.Mailbox != acc.Mailbox && p.Mailbox.Tenant == acc.Mailbox.Tenant {
			return s.openShared(acc, p)
		}
	}
	return nil
}

// openShared opens a mailbox shared with the session and reads the session's rights on its folders; nil when it
// lets the session see none.
func (s *Server) openShared(acc Account, p acl.Principal) *mailAcct {
	h, err := s.store.Open(p.Mailbox)
	if err != nil {
		s.log.Error("jmap shared mailbox cannot be opened", "account", acc.Address, "error", err.Error())
		return nil
	}
	m := &mailAcct{id: accountID(p.Mailbox), h: h, shared: true, owner: p, rights: map[string]acl.Rights{}}
	if me, ok := s.sharing.PrincipalOf(acc.Mailbox); ok && p.Shared && slices.Contains(p.Members, me.Address) {
		m.base = acl.Member
	}
	seen := false
	for _, f := range h.Folders() {
		r := s.sharing.Rights(acc.Mailbox, p.Mailbox, f.ID)
		if r != 0 {
			m.rights[f.ID] = r
		}
		seen = seen || r.Has(acl.Lookup)
	}
	if !seen {
		return nil
	}
	return m
}

// sharedAccounts are the session's shared accounts, by address of their mailbox.
func (s *Server) sharedAccounts(acc Account) []*mailAcct {
	if s.sharing == nil || s.store == nil {
		return nil
	}
	var out []*mailAcct
	for _, p := range s.sharing.Owners(acc.Mailbox) {
		if p.Mailbox == acc.Mailbox || p.Mailbox.Tenant != acc.Mailbox.Tenant {
			continue
		}
		if m := s.openShared(acc, p); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// CapPrincipalsOwner is RFC 9670's account capability that names a shared account's owner.
const CapPrincipalsOwner = "urn:ietf:params:jmap:principals:owner"

// sharedInfo is a shared account as the session resource lists it.
func (s *Server) sharedInfo(acc Account, m *mailAcct) accountInfo {
	mail := s.mailCapability()
	mail["mayCreateTopLevelMailbox"] = false
	caps := map[string]any{CapMail: mail, CapPrincipalsOwner: map[string]any{"accountIdForPrincipal": accountID(acc.Mailbox), "principalId": m.id}}
	caps[CapLabels] = labelsCapability(m.mayAny(acl.Write)) // its own label list (labels.go)
	if m.mayAny(acl.Post) {
		caps[CapSubmission] = s.submissionCapability()
	}
	return accountInfo{Name: m.owner.Address, IsPersonal: false, IsReadOnly: m.readOnly(), AccountCapabilities: caps}
}

// sharedRights are the session's rights on a folder of a shared account as MailboxRights (RFC 8621, 2): INBOX is
// never renamed or deleted, and a folder it may see without "r" has none of the rights on its Emails.
func sharedRights(s store.FolderSummary, r acl.Rights) map[string]bool {
	out := mailboxRights(r)
	if s.Role == "inbox" {
		out["mayRename"], out["mayDelete"] = false, false
	}
	return out
}

// mayChangeKeywords is the check of a change of an Email's keywords in a folder with rights r, as IMAP's STORE.
func mayChangeKeywords(r acl.Rights, before store.Message, flags store.Flag, kws []string) bool {
	var need acl.Rights
	diff := before.Flags ^ flags
	if diff&store.FlagSeen != 0 {
		need |= acl.Seen
	}
	if diff&store.FlagDeleted != 0 {
		need |= acl.DeleteMsg
	}
	if diff&^(store.FlagSeen|store.FlagDeleted) != 0 || !slices.Equal(before.Keywords, kws) {
		need |= acl.Write
	}
	return r.Has(need)
}

// allowedFlags drops the keywords a folder's rights do not let the session set, as IMAP's APPEND does.
func allowedFlags(r acl.Rights, flags store.Flag, kws []string) (store.Flag, []string) {
	if !r.Has(acl.Seen) {
		flags &^= store.FlagSeen
	}
	if !r.Has(acl.DeleteMsg) {
		flags &^= store.FlagDeleted
	}
	if !r.Has(acl.Write) {
		flags &= store.FlagSeen | store.FlagDeleted
		kws = nil
	}
	return flags, kws
}

// forbidden is the SetError of a change the folder's rights do not allow.
func forbidden(desc string) *setError { return &setError{Type: "forbidden", Description: desc} }
