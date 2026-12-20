// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package acl

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Limits of the grants a mailbox holds.
const (
	MaxGrantsPerFolder  = 100
	MaxGrantsPerMailbox = 2000
	maxAddress          = 254
)

// RescanEvery is how often a tenant's list of mailboxes is looked through again for mailboxes whose grants are not
// read yet (loadTenant).
const RescanEvery = 30 * time.Second

// The grants are kept by the grantee's mailbox (#1325): SettingName, version 2, maps a folder's store id to the
// grantee's store id and its rights. A store id is never given to another mailbox, and a restored mailbox keeps its
// own, so a new mailbox made at a deleted one's address gets nothing of what was shared with the deleted one, and a
// restored mailbox gets back exactly its own grants. The grantee is always of the owner's tenant, so its tenant is not
// written down.
//
// LegacySettingName is the format before it, version 1, by the grantee's address. It is only read: a mailbox without
// SettingName has its grants read from it, each address turned into the store id of the mailbox that has the address
// at that moment (the tenant's principals), and an address with no mailbox dropped (it gave nothing, and would give
// everything to whoever gets that address next). They are written as SettingName at the next change; the old file is
// never written, so the image before this one still reads the grants as they were at the switch.
const (
	SettingName       = "acl2"
	LegacySettingName = "acl"
)

// docVersion and legacyVersion are the formats of SettingName and LegacySettingName.
const (
	docVersion    = 2
	legacyVersion = 1
)

// Principal is a mailbox as sharing sees it: its address, where it is stored, and, for a shared mailbox, its
// members' addresses.
type Principal struct {
	Address string
	Mailbox store.Mailbox
	// Shared: a shared mailbox, which cannot log in; Members are the addresses with full access to it.
	Shared  bool
	Members []string
}

// Directory is where the principals come from: the mailbox file (package directory) or the control plane
// (controlplane.PrincipalDirectory, M8.2b), whose answers change while mk-mail runs. Addresses are lower case.
type Directory interface {
	// Principal finds a mailbox by its address, in any case.
	Principal(address string) (Principal, bool)
	// PrincipalIn is Principal among one tenant's mailboxes: an address of another tenant is answered as one that
	// does not exist.
	PrincipalIn(tenant, address string) (Principal, bool)
	// PrincipalOf finds a mailbox by where it is stored.
	PrincipalOf(mb store.Mailbox) (Principal, bool)
	// Principals are a tenant's mailboxes, by address; none when the directory cannot answer now.
	Principals(tenant string) []Principal
}

// Errors of Grant and GrantAll. An address of another tenant is ErrNoPrincipal, as one that does not exist.
var (
	ErrNoPrincipal = errors.New("acl: no such mailbox")
	ErrNotGrantee  = errors.New("acl: rights go only to another mailbox of the same tenant that can log in")
	ErrTooMany     = errors.New("acl: the most grants a folder or a mailbox may hold")
	ErrDamaged     = errors.New("acl: the mailbox's rights cannot be read; they are not changed")
	// ErrUnavailable: the mailbox's grants are in the old format and the directory cannot say now who has each
	// address; they grant nothing and are not changed until it can.
	ErrUnavailable = errors.New("acl: the mailbox's rights cannot be read now; try again")
)

// grants are one mailbox's grants: folder store id, then the grantee's store id (of the owner's tenant).
type grants map[string]map[string]Rights

type document struct {
	Version int                          `json:"version"`
	Folders map[string]map[string]string `json:"folders"`
}

// Service answers who may do what on which folder. It reads a mailbox's grants on the first question about it, and
// keeps them; every change goes through GrantAll or Inherit. It is safe for concurrent use.
type Service struct {
	st  *store.Store
	dir Directory
	log *slog.Logger

	now     func() time.Time
	setting func(mb store.Mailbox, name string) ([]byte, error) // reads one of a mailbox's settings
	retry   time.Duration                                       // ReportFormats' wait before it asks again

	mu      sync.Mutex
	loaded  map[string]time.Time     // tenants read, and when
	loading map[string]chan struct{} // tenants being read; closed when done
	docs    map[store.Mailbox]grants
	damaged map[store.Mailbox]bool
	// granted: a grantee, then the mailboxes that grant it something
	granted map[store.Mailbox]map[store.Mailbox]bool
}

// New returns the service over a store and a directory.
func New(st *store.Store, dir Directory, log *slog.Logger) (*Service, error) {
	if st == nil || dir == nil || log == nil {
		return nil, errors.New("acl: a store, a directory and a log are required")
	}
	setting := func(mb store.Mailbox, name string) ([]byte, error) { return st.ReadSetting(mb, name) }
	return &Service{st: st, dir: dir, log: log, now: time.Now, setting: setting, retry: RescanEvery, loaded: map[string]time.Time{},
		loading: map[string]chan struct{}{}, docs: map[store.Mailbox]grants{}, damaged: map[store.Mailbox]bool{},
		granted: map[store.Mailbox]map[store.Mailbox]bool{}}, nil
}

// Principal finds a mailbox by its address.
func (s *Service) Principal(address string) (Principal, bool) {
	if len(address) > maxAddress {
		return Principal{}, false
	}
	return s.dir.Principal(strings.ToLower(address))
}

// PrincipalOf finds a mailbox by where it is stored.
func (s *Service) PrincipalOf(mb store.Mailbox) (Principal, bool) { return s.dir.PrincipalOf(mb) }

// Principals are a tenant's mailboxes, by address.
func (s *Service) Principals(tenant string) []Principal { return s.dir.Principals(tenant) }

// loadTenant reads the grants of the tenant's mailboxes that are not read yet, at most once every RescanEvery: with
// the control plane, mailboxes are added and restored while mk-mail runs (M8.2b), and a mailbox that grants a right
// must be known before Owners can list it. The directory is asked and the mailboxes are read without s.mu held: the
// control plane's answer may take a network call, and a large tenant has thousands of mailboxes to read, while every
// other question of every tenant needs s.mu. Whoever asks about the tenant meanwhile waits for this reading instead of
// doing it again. s.mu is not held.
func (s *Service) loadTenant(tenant string) {
	now := s.now()
	s.mu.Lock()
	if at, ok := s.loaded[tenant]; ok && now.Sub(at) < RescanEvery && !now.Before(at) {
		s.mu.Unlock()
		return
	}
	if done, ok := s.loading[tenant]; ok {
		s.mu.Unlock()
		<-done
		return
	}
	done := make(chan struct{})
	s.loading[tenant] = done
	s.mu.Unlock()
	finished := false
	defer func() {
		s.mu.Lock()
		if finished {
			s.loaded[tenant] = now
		}
		delete(s.loading, tenant)
		s.mu.Unlock()
		close(done)
	}()

	principals := s.dir.Principals(tenant)
	var unread []store.Mailbox
	s.mu.Lock()
	for _, p := range principals {
		if !s.known(p.Mailbox) {
			unread = append(unread, p.Mailbox)
		}
	}
	s.mu.Unlock()
	for _, mb := range unread {
		g, err := s.read(mb, principals)
		s.mu.Lock()
		// Read by someone else since, and perhaps changed: what was read here may be older.
		if !s.known(mb) {
			s.keep(mb, g, err)
		}
		s.mu.Unlock()
	}
	finished = true
}

// known reports whether a mailbox's grants are read already or cannot be. s.mu is held.
func (s *Service) known(mb store.Mailbox) bool {
	_, ok := s.docs[mb]
	return ok || s.damaged[mb] || !mb.Valid()
}

// keep keeps what read answered for a mailbox that is not known. s.mu is held. Grants of the old format the directory
// could not resolve now are not kept: the mailbox grants nothing, and the next question reads them again.
func (s *Service) keep(mb store.Mailbox, g grants, err error) {
	if errors.Is(err, ErrUnavailable) {
		return
	}
	if err != nil {
		s.damaged[mb] = true
		s.log.Error("a mailbox's rights cannot be read; it grants nothing until they are fixed", "tenant", mb.Tenant, "mailbox", mb.ID, "error", err.Error())
		return
	}
	s.docs[mb] = g
	s.index(mb, nil, g)
}

// loadOne reads one mailbox's grants unless they are known. s.mu is held.
func (s *Service) loadOne(mb store.Mailbox) {
	if !s.known(mb) {
		g, err := s.read(mb, nil)
		s.keep(mb, g, err)
	}
}

// ready reports why a mailbox's grants cannot be changed now, after loadOne: nil when they are read. s.mu is held.
func (s *Service) ready(mb store.Mailbox) error {
	if s.damaged[mb] {
		return ErrDamaged
	}
	if _, ok := s.docs[mb]; !ok {
		return ErrUnavailable
	}
	return nil
}

// read reads a mailbox's grants; a mailbox without either setting has none. principals, when not nil, are the
// tenant's as just asked; otherwise the old format asks the directory for them.
func (s *Service) read(mb store.Mailbox, principals []Principal) (grants, error) {
	data, err := s.setting(mb, SettingName)
	if err == nil {
		return parseDocument(data)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	data, err = s.setting(mb, LegacySettingName)
	if errors.Is(err, fs.ErrNotExist) {
		return grants{}, nil
	}
	if err != nil {
		return nil, err
	}
	old, err := parseLegacy(data)
	if err != nil {
		return nil, err
	}
	if len(old) == 0 {
		return grants{}, nil
	}
	if principals == nil {
		principals = s.dir.Principals(mb.Tenant)
	}
	return s.fromAddresses(mb, old, principals)
}

// fromAddresses turns grants of the old format into grants by mailbox: each address to the store id of the mailbox
// of the tenant that has it now. A list without the owner itself is no answer (the control plane cannot be reached):
// ErrUnavailable, and nothing is dropped. An address with no mailbox, or with a shared one, is dropped and counted.
func (s *Service) fromAddresses(owner store.Mailbox, old map[string]map[string]Rights, principals []Principal) (grants, error) {
	if !slices.ContainsFunc(principals, func(p Principal) bool { return p.Mailbox == owner }) {
		return nil, ErrUnavailable
	}
	g, dropped := byMailbox(owner, old, grantees(owner.Tenant, principals))
	if dropped > 0 {
		s.log.Info("a mailbox's rights of the old format to addresses with no mailbox are dropped", "tenant", owner.Tenant, "mailbox", owner.ID, "dropped", dropped)
	}
	return g, nil
}

// grantees are the mailboxes of a tenant that may be given rights, by address: every listed mailbox that can log in.
// The owner itself is among them; byMailbox leaves it out.
func grantees(tenant string, principals []Principal) map[string]store.Mailbox {
	byAddress := map[string]store.Mailbox{}
	for _, p := range principals {
		if p.Mailbox.Tenant == tenant && !p.Shared {
			byAddress[strings.ToLower(p.Address)] = p.Mailbox
		}
	}
	return byAddress
}

// byMailbox turns an owner's grants of the old format into grants by mailbox through byAddress (grantees), and
// counts the grants dropped: to an address with no mailbox that can log in, or to the owner itself.
func byMailbox(owner store.Mailbox, old map[string]map[string]Rights, byAddress map[string]store.Mailbox) (grants, int) {
	g, dropped := grants{}, 0
	for folder, m := range old {
		for addr, r := range m {
			mb, ok := byAddress[addr]
			if !ok || mb == owner {
				dropped++
				continue
			}
			if g[folder] == nil {
				g[folder] = map[string]Rights{}
			}
			g[folder][mb.ID] = r
		}
	}
	return g, dropped
}

// decode reads one grants document of the given version: its folder ids, grantees, rights and limits. grantee checks
// a grantee's key.
func decode(data []byte, version int, grantee func(string) bool) (map[string]map[string]Rights, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var d document
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("acl: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("acl: data after the object")
	}
	if d.Version != version {
		return nil, fmt.Errorf("acl: version %d, want %d", d.Version, version)
	}
	g, total := map[string]map[string]Rights{}, 0
	for folder, m := range d.Folders {
		if !store.ValidStoreID(folder) {
			return nil, errors.New("acl: a folder id is not a store id")
		}
		if len(m) > MaxGrantsPerFolder {
			return nil, ErrTooMany
		}
		total += len(m)
		if total > MaxGrantsPerMailbox {
			return nil, ErrTooMany
		}
		for key, letters := range m {
			r, err := Parse(letters)
			if err != nil || r == 0 || !grantee(key) {
				return nil, errors.New("acl: a grant is not a grantee with rights")
			}
			if g[folder] == nil {
				g[folder] = map[string]Rights{}
			}
			g[folder][key] = r
		}
	}
	return g, nil
}

// parseDocument checks a stored grants document (SettingName): its version, folder ids, grantees' store ids, rights
// and limits.
func parseDocument(data []byte) (grants, error) {
	g, err := decode(data, docVersion, store.ValidStoreID)
	return grants(g), err
}

// parseLegacy checks a grants document of the old format (LegacySettingName), by address.
func parseLegacy(data []byte) (map[string]map[string]Rights, error) {
	return decode(data, legacyVersion, func(addr string) bool {
		return addr != "" && len(addr) <= maxAddress && addr == strings.ToLower(addr) && strings.Contains(addr, "@")
	})
}

func (g grants) document() document {
	d := document{Version: docVersion, Folders: map[string]map[string]string{}}
	for folder, m := range g {
		if len(m) == 0 {
			continue
		}
		d.Folders[folder] = map[string]string{}
		for id, r := range m {
			d.Folders[folder][id] = r.String()
		}
	}
	return d
}

func (g grants) clone() grants {
	out := make(grants, len(g))
	for f, m := range g {
		out[f] = make(map[string]Rights, len(m))
		for a, r := range m {
			out[f][a] = r
		}
	}
	return out
}

// grantee is the mailbox of a grantee's store id in owner's grants.
func grantee(owner store.Mailbox, id string) store.Mailbox {
	return store.Mailbox{Tenant: owner.Tenant, ID: id}
}

// index moves the reverse index of one mailbox from its old grants to its new ones. s.mu is held.
func (s *Service) index(mb store.Mailbox, before, after grants) {
	for _, m := range before {
		for id := range m {
			g := grantee(mb, id)
			delete(s.granted[g], mb)
			if len(s.granted[g]) == 0 {
				delete(s.granted, g)
			}
		}
	}
	for _, m := range after {
		for id := range m {
			g := grantee(mb, id)
			if s.granted[g] == nil {
				s.granted[g] = map[store.Mailbox]bool{}
			}
			s.granted[g][mb] = true
		}
	}
}

// Rights are what viewer may do on a folder of owner: everything for the owner, a member's rights on a shared
// mailbox, and the folder's grants to viewer's own mailbox. Mailboxes of different tenants, and one the directory
// does not know, have none.
func (s *Service) Rights(viewer, owner store.Mailbox, folder string) Rights {
	if viewer == owner && viewer.Valid() {
		return All
	}
	if viewer.Tenant != owner.Tenant {
		return 0
	}
	vp, ok := s.dir.PrincipalOf(viewer)
	if !ok || vp.Shared {
		return 0
	}
	op, ok := s.dir.PrincipalOf(owner)
	if !ok {
		return 0
	}
	var r Rights
	if op.Shared && slices.Contains(op.Members, vp.Address) {
		r = Member
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadOne(owner)
	return r | s.docs[owner][folder][viewer.ID]
}

// Owners are the other mailboxes of viewer's tenant that give viewer any right, by address: the shared
// mailboxes viewer is a member of and the mailboxes with a folder granted to viewer's mailbox.
func (s *Service) Owners(viewer store.Mailbox) []Principal {
	vp, ok := s.dir.PrincipalOf(viewer)
	if !ok || vp.Shared {
		return nil
	}
	s.loadTenant(viewer.Tenant)
	s.mu.Lock()
	from := make(map[store.Mailbox]bool, len(s.granted[viewer]))
	for mb := range s.granted[viewer] {
		from[mb] = true
	}
	s.mu.Unlock()
	var out []Principal
	for _, p := range s.dir.Principals(viewer.Tenant) {
		if p.Mailbox == viewer || p.Mailbox.Tenant != viewer.Tenant {
			continue
		}
		if from[p.Mailbox] || p.Shared && slices.Contains(p.Members, vp.Address) {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Principal) int { return strings.Compare(a.Address, b.Address) })
	return out
}

// Inherit gives a folder that another mailbox than owner made below parent the grants parent has (RFC 4314,
// section 5.1.1), so whoever made it through a grant may see it. A folder of owner's own keeps none: the owner
// shares what it makes itself. Who may call Inherit is the caller's check: it needs "k" on parent.
func (s *Service) Inherit(owner store.Mailbox, parent, child string) error {
	if _, ok := s.dir.PrincipalOf(owner); !ok {
		return ErrNoPrincipal
	}
	h, err := s.st.Open(owner)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for _, f := range h.Folders() {
		live[f.ID] = true
	}
	if !live[child] || !live[parent] {
		return store.ErrNoFolder
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadOne(owner)
	if err := s.ready(owner); err != nil {
		return err
	}
	before := s.docs[owner]
	if len(before[parent]) == 0 {
		return nil
	}
	after := before.clone()
	for f := range after {
		if !live[f] {
			delete(after, f)
		}
	}
	after[child] = map[string]Rights{}
	for id, r := range after[parent] {
		after[child][id] = r
	}
	total := 0
	for _, m := range after {
		total += len(m)
	}
	if total > MaxGrantsPerMailbox {
		return ErrTooMany
	}
	if err := s.write(owner, after); err != nil {
		return err
	}
	s.docs[owner] = after
	s.index(owner, before, after)
	h.TouchFolder(child)
	return nil
}

// write stores a mailbox's grants (SettingName). The old format's file is left as it is.
func (s *Service) write(owner store.Mailbox, g grants) error {
	data, err := json.MarshalIndent(g.document(), "", "  ")
	if err != nil {
		return err
	}
	return s.st.WriteSetting(owner, SettingName, data)
}

// Viewers are the mailboxes that hold some right on a folder of owner, other than owner itself: a shared
// mailbox's members and the grantees of its folders, each a mailbox of owner's tenant that can log in. JMAP's push
// (M8.2c) wakes them when owner changes; what each of them may see is Rights' answer, asked again then.
func (s *Service) Viewers(owner store.Mailbox) []store.Mailbox {
	op, ok := s.dir.PrincipalOf(owner)
	if !ok {
		return nil
	}
	set := map[store.Mailbox]bool{}
	if op.Shared {
		for _, m := range op.Members {
			if p, ok := s.Principal(m); ok {
				set[p.Mailbox] = true
			}
		}
	}
	s.mu.Lock()
	s.loadOne(owner)
	for _, m := range s.docs[owner] {
		for id := range m {
			set[grantee(owner, id)] = true
		}
	}
	s.mu.Unlock()
	var out []store.Mailbox
	for mb := range set {
		p, ok := s.dir.PrincipalOf(mb)
		if !ok || p.Shared || mb == owner || mb.Tenant != owner.Tenant {
			continue
		}
		out = append(out, mb)
	}
	slices.SortFunc(out, func(a, b store.Mailbox) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Grants are a folder's grants: each grantee's address and rights. The owner and a shared mailbox's members are
// not in it; their rights come from what they are. A grant to a mailbox the directory does not know (deleted) is
// not in it either: it gives nothing, and it is there again if that mailbox is restored.
func (s *Service) Grants(owner store.Mailbox, folder string) map[string]Rights {
	s.mu.Lock()
	s.loadOne(owner)
	byID := map[string]Rights{}
	for id, r := range s.docs[owner][folder] {
		byID[id] = r
	}
	s.mu.Unlock()
	out := map[string]Rights{}
	for id, r := range byID {
		if p, ok := s.dir.PrincipalOf(grantee(owner, id)); ok && !p.Shared {
			out[strings.ToLower(p.Address)] = r
		}
	}
	return out
}

// Grant sets grantee's rights on a folder of owner: GrantAll for one grantee.
func (s *Service) Grant(owner store.Mailbox, folder, grantee string, r Rights) error {
	return s.GrantAll(owner, folder, map[string]Rights{grantee: r})
}

// GrantAll sets the rights of each address in rights on a folder of owner; no rights removes the grant. All of them
// are set, in one write, or none: every grantee must be another mailbox of owner's tenant that can log in, and the
// limits hold for the outcome. The grant is kept by the grantee's mailbox, never by the address (#1325): what was
// granted to a mailbox deleted since is not in Grants, gives nothing, and cannot be named by its address, which may
// belong to another mailbox by now; it is the deleted mailbox's again if that mailbox is restored. The grants of
// folders that no longer exist are dropped in the same write, and the folder counts as changed for JMAP. Who may call
// GrantAll is the caller's check: it needs Admin.
func (s *Service) GrantAll(owner store.Mailbox, folder string, rights map[string]Rights) error {
	if len(rights) == 0 {
		return nil
	}
	addrs := make([]string, 0, len(rights))
	for a, r := range rights {
		if r&^All != 0 {
			return ErrBadRights
		}
		addrs = append(addrs, a)
	}
	slices.Sort(addrs) // the same error every time
	next := make(map[string]Rights, len(rights))
	for _, a := range addrs {
		if len(a) > maxAddress {
			return ErrNoPrincipal
		}
		gp, ok := s.dir.PrincipalIn(owner.Tenant, strings.ToLower(a))
		switch {
		case !ok || gp.Mailbox.Tenant != owner.Tenant:
			return ErrNoPrincipal
		case gp.Mailbox == owner || gp.Shared:
			return ErrNotGrantee
		}
		if r, twice := next[gp.Mailbox.ID]; twice && r != rights[a] {
			return ErrBadRights // an address and its alias with different rights
		}
		next[gp.Mailbox.ID] = rights[a]
	}
	if _, ok := s.dir.PrincipalOf(owner); !ok {
		return ErrNoPrincipal
	}
	h, err := s.st.Open(owner)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for _, f := range h.Folders() {
		live[f.ID] = true
	}
	if !live[folder] {
		return store.ErrNoFolder
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadOne(owner)
	if err := s.ready(owner); err != nil {
		return err
	}
	before := s.docs[owner]
	after := before.clone()
	for f := range after {
		if !live[f] {
			delete(after, f)
		}
	}
	if after[folder] == nil {
		after[folder] = map[string]Rights{}
	}
	for id, r := range next {
		if r == 0 {
			delete(after[folder], id)
		} else {
			after[folder][id] = r
		}
	}
	total := 0
	for _, m := range after {
		total += len(m)
	}
	if len(after[folder]) > MaxGrantsPerFolder || total > MaxGrantsPerMailbox {
		return ErrTooMany
	}
	if err := s.write(owner, after); err != nil {
		return err
	}
	s.docs[owner] = after
	s.index(owner, before, after)
	h.TouchFolder(folder)
	return nil
}
