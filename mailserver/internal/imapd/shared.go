// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imapd

import (
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Shared mailboxes and delegation (M8.2): IMAP ACL (RFC 4314) and the other users' and shared namespaces of
// NAMESPACE (RFC 2342). Who may do what is package acl's; this file maps it onto folder names and commands.
//
//   - A folder another mailbox shares with the session is "Other Users/<address>/<folder>"; one of a shared
//     mailbox is "Shared Folders/<address>/<folder>". The address is the owner's, so a client shows whose it is.
//     The two names and the owner levels below them are \Noselect.
//   - A mailbox that shares nothing with the session, a folder without "l" or "r", and an owner of another tenant
//     all answer as a folder that does not exist: the names do not tell what exists.
//   - With sharing on, the session's own folders named like the two namespaces cannot be reached or made; the
//     names are the namespaces'.
//   - The rights a command needs are RFC 4314's, section 4: "r" to select, read and copy from, "s", "w" and "t"
//     for the flags they cover, "i" to append and copy into, "k" to make a folder below, "x" to delete or rename,
//     "e" to expunge, "t" and "e" on the source of a MOVE, and "a" for GETACL, SETACL, DELETEACL and LISTRIGHTS.
//     Flags an APPEND or COPY brings that the target does not allow are dropped, as RFC 4314 says. The rights are
//     read again at each command, so a right taken away counts at once.
//   - The identifiers of the ACL commands are addresses of the same tenant. "anyone", negative rights and other
//     tenants are refused; the owner's rights are always every right and cannot be changed.

// The namespaces of other mailboxes.
const (
	nsOther  = "Other Users"
	nsShared = "Shared Folders"
)

// place is where a folder name points: the session's own mailbox, or one shared with it.
type place struct {
	h     *store.Handle
	owner store.Mailbox
	own   bool
	// prefix is put in front of the owner's folder names: "" for the session's own, else
	// "<namespace>/<address>/"
	prefix string
	// rest is the folder's name in the owner's store; root says the name is a namespace or an owner level,
	// never a folder
	rest string
	root bool
}

// errNoPerm is a command on a folder of another mailbox without the right it needs.
var errNoPerm = errors.New("imapd: the folder does not allow this")

// SetSharing turns shared mailboxes and delegation on (package acl). Call it before the server serves. Without
// it, the session has its own mailbox only, as before M8.2.
func (s *Server) SetSharing(svc *acl.Service) { s.sharing = svc }

// isNamespaceName reports whether a folder name of the session's own is one of the namespaces or below one.
func isNamespaceName(name string) bool {
	for _, ns := range []string{nsOther, nsShared} {
		if name == ns || strings.HasPrefix(name, ns+store.FolderDelimiter) {
			return true
		}
	}
	return false
}

// locate maps a folder name to its place; false when it names nothing the session may know of.
func (s *session) locate(name string) (place, bool) {
	own := place{h: s.handle, owner: s.account.Mailbox, own: true, rest: name}
	if s.srv.sharing == nil || !isNamespaceName(name) {
		return own, true
	}
	for _, ns := range []string{nsOther, nsShared} {
		if name == ns {
			return place{root: true}, true
		}
		after, ok := strings.CutPrefix(name, ns+store.FolderDelimiter)
		if !ok {
			continue
		}
		// The address runs to the first "/" after its "@": a domain holds no "/", a local part may.
		at := strings.IndexByte(after, '@')
		if at < 0 {
			return place{}, false
		}
		addr, rest := after, ""
		if i := strings.IndexByte(after[at:], '/'); i >= 0 {
			addr, rest = after[:at+i], after[at+i+1:]
		}
		p, ok := s.srv.sharing.Principal(addr)
		if !ok || p.Mailbox == s.account.Mailbox || p.Shared != (ns == nsShared) || !s.sharesWithMe(p.Mailbox) {
			return place{}, false
		}
		h, err := s.srv.store.Open(p.Mailbox)
		if err != nil {
			s.srv.log.Error("imap shared mailbox cannot be opened", s.logAttrs("account", s.account.Address, "error", err.Error())...)
			return place{}, false
		}
		return place{h: h, owner: p.Mailbox, prefix: ns + store.FolderDelimiter + p.Address + store.FolderDelimiter, rest: rest, root: rest == ""}, true
	}
	return place{}, false
}

// sharesWithMe reports whether a mailbox gives the session any right.
func (s *session) sharesWithMe(mb store.Mailbox) bool {
	return slices.ContainsFunc(s.srv.sharing.Owners(s.account.Mailbox), func(p acl.Principal) bool { return p.Mailbox == mb })
}

// rights are the session's rights on a folder of a place.
func (s *session) rights(pl place, folder string) acl.Rights {
	if pl.own {
		return acl.All
	}
	if s.srv.sharing == nil {
		return 0
	}
	return s.srv.sharing.Rights(s.account.Mailbox, pl.owner, folder)
}

// selRights are the session's rights on the selected folder, now.
func (s *session) selRights() acl.Rights {
	return s.rights(place{own: s.sel.own, owner: s.sel.owner}, s.sel.id)
}

// outcome is what resolve found.
type outcome int

const (
	found   outcome = iota
	missing         // no such folder, or one the session may not know of
	denied          // the folder is there, without the right the command needs
)

// resolve finds a folder by name and checks that the session holds need on it.
func (s *session) resolve(name string, need acl.Rights) (place, store.FolderInfo, acl.Rights, outcome) {
	pl, ok := s.locate(name)
	if !ok || pl.root {
		return pl, store.FolderInfo{}, 0, missing
	}
	f, ok := pl.h.FolderByName(pl.rest)
	if !ok {
		return pl, store.FolderInfo{}, 0, missing
	}
	r := s.rights(pl, f.ID)
	switch {
	case r&(acl.Lookup|acl.Read) == 0:
		return pl, store.FolderInfo{}, 0, missing
	case !r.Has(need):
		return pl, f, r, denied
	}
	return pl, f, r, found
}

// answerResolve answers a resolve that did not find; it returns true when it did.
func (s *session) answerResolve(tag string, o outcome) bool {
	switch o {
	case missing:
		s.tagged(tag, "NO", "[NONEXISTENT] No such folder")
		return false
	case denied:
		s.tagged(tag, "NO", "[NOPERM] The folder does not allow this")
		return false
	}
	return true
}

// allowedFlags drops the flags and keywords a folder's rights do not let the session set (APPEND, COPY).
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

// flagRights is what a change of a message's flags from one value to another needs.
func flagRights(oldF store.Flag, oldK []string, newF store.Flag, newK []string) acl.Rights {
	var need acl.Rights
	diff := oldF ^ newF
	if diff&store.FlagSeen != 0 {
		need |= acl.Seen
	}
	if diff&store.FlagDeleted != 0 {
		need |= acl.DeleteMsg
	}
	if diff&^(store.FlagSeen|store.FlagDeleted) != 0 || !slices.Equal(oldK, newK) {
		need |= acl.Write
	}
	return need
}

// permanentFlags are the flags the session may change in a folder with rights r, for PERMANENTFLAGS.
func permanentFlags(r acl.Rights, keywords []string) string {
	var out []string
	if r.Has(acl.Write) {
		out = append(out, `\Answered`, `\Flagged`)
	}
	if r.Has(acl.DeleteMsg) {
		out = append(out, `\Deleted`)
	}
	if r.Has(acl.Seen) {
		out = append(out, `\Seen`)
	}
	if r.Has(acl.Write) {
		out = append(out, `\Draft`)
		out = append(out, keywords...)
		out = append(out, `\*`)
	}
	return strings.Join(out, " ")
}

// readWrite reports whether rights let a SELECT open a folder for changes (RFC 4314, section 4).
func readWrite(r acl.Rights) bool {
	return r&(acl.Seen|acl.Write|acl.Insert|acl.DeleteMsg|acl.Expunge) != 0
}

// listShared writes the LIST or LSUB lines of the folders other mailboxes share with the session that match
// pattern: the namespaces and owner levels as \Noselect (LIST only), then each folder with "l".
func (s *session) listShared(cmd, pattern string) {
	if s.srv.sharing == nil {
		return
	}
	owners := s.srv.sharing.Owners(s.account.Mailbox)
	type level struct {
		name    string
		folders []store.FolderInfo
	}
	byNS := map[string][]level{}
	for _, p := range owners {
		h, err := s.srv.store.Open(p.Mailbox)
		if err != nil {
			s.srv.log.Error("imap shared mailbox cannot be opened", s.logAttrs("account", s.account.Address, "error", err.Error())...)
			continue
		}
		pl := place{owner: p.Mailbox}
		var visible []store.FolderInfo
		for _, f := range h.Folders() {
			if s.rights(pl, f.ID).Has(acl.Lookup) {
				visible = append(visible, f)
			}
		}
		if len(visible) == 0 {
			continue
		}
		ns := nsOther
		if p.Shared {
			ns = nsShared
		}
		byNS[ns] = append(byNS[ns], level{name: ns + store.FolderDelimiter + p.Address, folders: visible})
	}
	noselect := func(name string) {
		if cmd == "LIST" && matchList(pattern, name) {
			s.untagged(`LIST (\Noselect \HasChildren) "/" ` + quote(encodeMUTF7(name)))
		}
	}
	for _, ns := range []string{nsOther, nsShared} {
		if len(byNS[ns]) == 0 {
			continue
		}
		noselect(ns)
		for _, l := range byNS[ns] {
			noselect(l.name)
			for _, f := range l.folders {
				full := l.name + store.FolderDelimiter + f.Name
				if !matchList(pattern, full) {
					continue
				}
				// No special-use attribute: another mailbox's Sent is not the session's Sent.
				attrs := ""
				if cmd == "LIST" {
					attrs = `\HasNoChildren`
					if hasChildren(l.folders, f.Name) {
						attrs = `\HasChildren`
					}
				}
				s.untagged(cmd + " (" + attrs + `) "/" ` + quote(encodeMUTF7(full)))
			}
		}
	}
}

// namespaceLine is the NAMESPACE response.
func (s *session) namespaceLine() string {
	if s.srv.sharing == nil {
		return `NAMESPACE (("" "/")) NIL NIL`
	}
	return `NAMESPACE (("" "/")) ((` + quote(nsOther+"/") + ` "/")) ((` + quote(nsShared+"/") + ` "/"))`
}

// aclCommand answers GETACL, SETACL, DELETEACL, LISTRIGHTS and MYRIGHTS (RFC 4314, section 3).
func (s *session) aclCommand(tag, cmd string, p *parser) {
	name, err := mailboxArg(p)
	var id, letters string
	if err == nil && cmd != "GETACL" && cmd != "MYRIGHTS" {
		if err = p.sp(); err == nil {
			id, err = p.astring()
		}
	}
	if err == nil && cmd == "SETACL" {
		if err = p.sp(); err == nil {
			letters, err = p.astring()
		}
	}
	if err == nil {
		err = p.end()
	}
	if err != nil || len(id) > 254 {
		s.bad(tag, cmd+" takes a folder"+map[string]string{"SETACL": ", an identifier and rights", "DELETEACL": " and an identifier", "LISTRIGHTS": " and an identifier"}[cmd])
		return
	}
	need := acl.Admin
	if cmd == "MYRIGHTS" {
		need = 0
	}
	pl, f, mine, o := s.resolve(name, need)
	if !s.answerResolve(tag, o) {
		return
	}
	shown := quote(encodeMUTF7(pl.prefix + f.Name))
	if cmd == "MYRIGHTS" {
		s.untagged("MYRIGHTS " + shown + " " + quote(mine.String()))
		s.tagged(tag, "OK", "MYRIGHTS completed")
		return
	}
	owner, ok := s.srv.sharing.PrincipalOf(pl.owner)
	if !ok {
		s.tagged(tag, "NO", "[CANNOT] This mailbox's rights are not kept here")
		return
	}
	id = strings.ToLower(id)
	switch cmd {
	case "GETACL":
		line := "ACL " + shown + " " + quote(owner.Address) + " " + quote(acl.All.String())
		grants := s.srv.sharing.Grants(pl.owner, f.ID)
		for _, m := range owner.Members {
			grants[m] |= acl.Member
		}
		ids := make([]string, 0, len(grants))
		for a := range grants {
			ids = append(ids, a)
		}
		slices.Sort(ids)
		for _, a := range ids {
			line += " " + quote(a) + " " + quote(grants[a].String())
		}
		s.untagged(line)
	case "LISTRIGHTS":
		if id == owner.Address {
			s.untagged("LISTRIGHTS " + shown + " " + quote(id) + " " + quote(acl.All.String()))
		} else {
			s.untagged("LISTRIGHTS " + shown + " " + quote(id) + ` "" ` + strings.Join(acl.Letters(), " "))
		}
	case "SETACL", "DELETEACL":
		if id == owner.Address {
			s.tagged(tag, "NO", "[CANNOT] The owner always has every right")
			return
		}
		var r acl.Rights
		if cmd == "SETACL" {
			mode := byte(0)
			if letters != "" && (letters[0] == '+' || letters[0] == '-') {
				mode, letters = letters[0], letters[1:]
			}
			given, err := acl.Parse(letters)
			if err != nil {
				s.bad(tag, "Unknown right")
				return
			}
			cur := s.srv.sharing.Grants(pl.owner, f.ID)[id]
			switch mode {
			case '+':
				r = cur | given
			case '-':
				r = cur &^ given
			default:
				r = given
			}
		}
		if err := s.srv.sharing.Grant(pl.owner, f.ID, id, r); err != nil {
			s.grantFailed(tag, err)
			return
		}
		s.srv.log.Info("imap rights changed", s.logAttrs("account", s.account.Address, "folder_owner", owner.Address, "grantee", id, "rights", r.String())...)
	}
	s.tagged(tag, "OK", cmd+" completed")
}

func (s *session) grantFailed(tag string, err error) {
	switch {
	case errors.Is(err, acl.ErrNoPrincipal):
		s.tagged(tag, "NO", "[NONEXISTENT] No mailbox with that address")
	case errors.Is(err, acl.ErrNotGrantee):
		s.tagged(tag, "NO", "[CANNOT] Rights go only to another mailbox of this organisation that can log in")
	case errors.Is(err, acl.ErrTooMany):
		s.tagged(tag, "NO", "[LIMIT] The folder holds the most rights it can")
	case errors.Is(err, store.ErrNoFolder):
		s.tagged(tag, "NO", "[NONEXISTENT] No such folder")
	default:
		s.srv.log.Error("imap rights could not be changed", s.logAttrs("account", s.account.Address, "error", err.Error())...)
		s.tagged(tag, "NO", "[SERVERBUG] The rights cannot be changed now")
	}
}

// createShared answers CREATE of a folder in another mailbox: "k" on the nearest folder above it that exists.
func (s *session) createShared(tag string, pl place) {
	if pl.root {
		s.tagged(tag, "NO", "[CANNOT] That name is not a folder")
		return
	}
	name, err := store.CheckFolderName(pl.rest)
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	if f, ok := pl.h.FolderByName(name); ok && s.rights(pl, f.ID)&(acl.Lookup|acl.Read) != 0 {
		s.tagged(tag, "NO", "[ALREADYEXISTS] The folder exists")
		return
	}
	parent, ok := s.mayMakeBelow(pl, name)
	if !ok {
		s.tagged(tag, "NO", "[NOPERM] The folder does not allow this")
		return
	}
	fi, err := pl.h.CreateFolder(name)
	if err != nil {
		s.storeFailed(tag, err)
		return
	}
	// The new folder has its parent's grants (RFC 4314, section 5.1.1), so whoever made it may see it, as over JMAP.
	if err := s.srv.sharing.Inherit(pl.owner, parent, fi.ID); err != nil && !errors.Is(err, acl.ErrTooMany) {
		s.srv.log.Error("imap new shared folder kept no rights", s.logAttrs("account", s.account.Address, "error", err.Error())...)
	}
	s.tagged(tag, "OK", "CREATE completed")
}

// mayMakeBelow reports whether the session holds "k" on the nearest existing folder above name in pl, and names
// that folder. A name at the top of another mailbox has none and may not be made.
func (s *session) mayMakeBelow(pl place, name string) (string, bool) {
	parts := strings.Split(name, store.FolderDelimiter)
	for i := len(parts) - 1; i >= 1; i-- {
		if f, ok := pl.h.FolderByName(strings.Join(parts[:i], store.FolderDelimiter)); ok {
			return f.ID, s.rights(pl, f.ID).Has(acl.CreateSub)
		}
	}
	return "", false
}
