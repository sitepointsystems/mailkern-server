// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// GetItemEstimate, MoveItems and ItemOperations for the Email class (work item #779).

// GetItemEstimate statuses ([MS-ASCMD] 2.2.3.177.6).
const (
	gieOK         = "1"
	gieBadColl    = "2"
	gieNotPrimed  = "3"
	gieBadSyncKey = "4"
)

// getItemEstimate answers GetItemEstimate ([MS-ASCMD] 2.2.1.9): for each collection, how many items the next Sync
// would send with its key and options, without a window.
func (h *Handler) getItemEstimate(acc Account, req request, in *Node) (*Node, int) {
	root := func(rest ...*Node) (*Node, int) { return E("GetItemEstimate:GetItemEstimate", rest...), http.StatusOK }
	fail := func(status string) (*Node, int) {
		return root(E("GetItemEstimate:Response", T("GetItemEstimate:Status", status)))
	}
	if ok, status := h.provisioned(acc, req); !ok {
		return fail(status)
	}
	if in == nil || in.Name != "GetItemEstimate:GetItemEstimate" {
		return fail(gieBadColl)
	}
	colls := in.Child("GetItemEstimate:Collections")
	if colls == nil || len(colls.Children) == 0 || len(colls.Children) > maxSyncCollections {
		return fail(gieBadColl)
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		return fail(syncServerError)
	}
	var out []*Node
	err = h.withState(acc, func(s *easState) (bool, error) {
		d, changed := s.device(req, h.now())
		for _, c := range colls.Children {
			id := c.ChildText("GetItemEstimate:CollectionId")
			resp := func(status string, est int) *Node {
				n := E("GetItemEstimate:Response", T("GetItemEstimate:Status", status))
				if status == gieOK {
					n.Children = append(n.Children, E("GetItemEstimate:Collection", T("GetItemEstimate:CollectionId", id),
						T("GetItemEstimate:Estimate", strconv.Itoa(est))))
				}
				return n
			}
			coll, ok := resolveColl(mh, d.Hierarchy, id)
			if !ok {
				out = append(out, resp(gieBadColl, 0))
				continue
			}
			key, ok := parseSyncKey(c.ChildText("AirSync:SyncKey"))
			cs := d.Mail[coll.key]
			switch {
			case !ok:
				out = append(out, resp(gieBadSyncKey, 0))
				continue
			case key == 0 || cs == nil:
				out = append(out, resp(gieNotPrimed, 0))
				continue
			}
			base, ok := cs.base(key)
			if !ok {
				out = append(out, resp(gieBadSyncKey, 0))
				continue
			}
			opts := cs.Opts
			if o := parseOptions(c); o != nil {
				opts = *o
			}
			if kind := h.collKind(coll); kind != "" {
				n, ok := h.pimEstimate(acc, kind, coll, base, opts)
				if !ok {
					out = append(out, resp(gieBadColl, 0))
					continue
				}
				out = append(out, resp(gieOK, n))
				continue
			}
			if !coll.mail {
				out = append(out, resp(gieOK, 0))
				continue
			}
			known, err := parseUIDSet(base.Known)
			msgs, err2 := mh.Messages(coll.key)
			if err != nil || err2 != nil {
				out = append(out, resp(gieBadSyncKey, 0))
				continue
			}
			out = append(out, resp(gieOK, diff(msgs, known, base.ModSeq, base.Echo, h.mailCutoff(coll, opts.Filter)).total()))
		}
		return changed, nil
	})
	if err != nil {
		h.log.Error("activesync device state could not be used", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		return fail(syncServerError)
	}
	return root(out...)
}

// MoveItems statuses ([MS-ASCMD] 2.2.3.177.9).
const (
	moveBadSource = "1"
	moveBadDest   = "2"
	moveOK        = "3"
	moveSame      = "4"
	moveFailed    = "5"
)

const maxMoves = 500

// moveItems answers MoveItems ([MS-ASCMD] 2.2.1.12) between IMAP mail folders, and of an event between calendars. The device's Sync state follows the
// move: the message leaves what it knows of the source and joins what it knows of the destination under its new id,
// so the next Sync sends neither a Delete nor an Add for it.
func (h *Handler) moveItems(acc Account, req request, in *Node) (*Node, int) {
	root := func(rest ...*Node) (*Node, int) { return E("Move:MoveItems", rest...), http.StatusOK }
	if ok, status := h.provisioned(acc, req); !ok {
		return root(T("Move:Status", status))
	}
	if in == nil || in.Name != "Move:MoveItems" || len(in.Children) == 0 || len(in.Children) > maxMoves {
		return root(T("Move:Status", moveFailed))
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		return root(T("Move:Status", moveFailed))
	}
	var out []*Node
	err = h.withState(acc, func(s *easState) (bool, error) {
		d, changed := s.device(req, h.now())
		for _, mv := range in.Children {
			if mv.Name != "Move:Move" {
				continue
			}
			src := mv.ChildText("Move:SrcMsgId")
			resp := func(status string, rest ...*Node) {
				out = append(out, E("Move:Response", append([]*Node{T("Move:SrcMsgId", src), T("Move:Status", status)}, rest...)...))
			}
			from, okFrom := resolveColl(mh, d.Hierarchy, mv.ChildText("Move:SrcFldId"))
			to, okTo := resolveColl(mh, d.Hierarchy, mv.ChildText("Move:DstFldId"))
			if okFrom && h.collKind(from) == pimCalendar {
				if !okTo || h.collKind(to) != pimCalendar {
					resp(moveBadDest)
					continue
				}
				status, id := h.moveCalendarItem(acc, d, from, to, src)
				if status != moveOK {
					resp(status)
					continue
				}
				changed = true
				resp(moveOK, T("Move:DstMsgId", to.id+":"+id))
				continue
			}
			col, uid, okID := parseItemID(src)
			switch {
			case !okFrom || !from.mail || !okID || col != from.id:
				resp(moveBadSource)
				continue
			case !okTo || !to.mail:
				resp(moveBadDest)
				continue
			case from.key == to.key:
				resp(moveSame)
				continue
			}
			moved, err := mh.Move(from.key, uid, to.key)
			switch {
			case errors.Is(err, ext.ErrNoMessage):
				resp(moveBadSource)
				continue
			case err != nil:
				h.log.Warn("activesync move failed", "account", acc.Address, "error", err.Error())
				resp(moveFailed)
				continue
			}
			if cs := d.Mail[from.key]; cs != nil {
				if k, err := parseUIDSet(cs.Known); err == nil && k.has(uid) {
					cs.Known, changed = k.without(map[uint32]bool{uid: true}).String(), true
				}
			}
			if cs := d.Mail[to.key]; cs != nil && cs.Key != 0 {
				if k, err := parseUIDSet(cs.Known); err == nil {
					cs.Known, changed = k.with([]uint32{moved.UID}).String(), true
					if cs.Echo == nil {
						cs.Echo = map[string]uint64{}
					}
					if len(cs.Echo) < maxEcho {
						cs.Echo[strconv.FormatUint(uint64(moved.UID), 10)] = moved.ModSeq
					}
				}
			}
			resp(moveOK, T("Move:DstMsgId", itemID(to.id, moved.UID)))
		}
		return changed, nil
	})
	if err != nil {
		h.log.Error("activesync device state could not be used", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		return root(T("Move:Status", moveFailed))
	}
	return root(out...)
}

// moveCalendarItem moves the event src between two calendars (#2486); the device's Sync state follows as for a mail.
func (h *Handler) moveCalendarItem(acc Account, d *deviceState, from, to mailColl, src string) (status, id string) {
	id, ok := pimID(src, from.id)
	if !ok {
		return moveBadSource, ""
	}
	if from.key == to.key {
		return moveSame, ""
	}
	l, err := h.pimList(acc, pimCalendar, from.key)
	if err != nil || l.items[id] == nil {
		return moveBadSource, ""
	}
	dst, err := h.pimList(acc, pimCalendar, to.key)
	if err != nil {
		return moveBadDest, ""
	}
	etag, err := h.moveEvent(acc, dst.store, id, "move", nil)
	switch {
	case errors.Is(err, ext.ErrNotFound):
		return moveBadSource, ""
	case err != nil:
		h.log.Warn("activesync move failed", "account", acc.Address, "error", err.Error())
		return moveFailed, ""
	}
	if cs := d.Mail[from.key]; cs != nil {
		delete(cs.Items, id)
	}
	if cs := d.Mail[to.key]; cs != nil && cs.Key != 0 {
		if cs.Items == nil {
			cs.Items = map[string]string{}
		}
		cs.Items[id] = etagKey(etag)
	}
	return moveOK, id
}

// ItemOperations statuses ([MS-ASCMD] 2.2.3.177.8).
const (
	ioOK          = "1"
	ioProtocol    = "2"
	ioServerError = "3"
	ioNotFound    = "6"
	ioBadRange    = "8"
	ioBadStore    = "9"
	ioTooLarge    = "11"
	ioBadAttach   = "15"
)

// Limits of ItemOperations.
const (
	maxOperations    = 50
	maxAttachmentGet = 32 << 20 // decoded bytes of one attachment fetch; a device asks for a Range of a larger one
)

// itemOperations answers ItemOperations ([MS-ASCMD] 2.2.1.10): Fetch of a whole message (by collection and server
// id, or a search result's LongId) or of an attachment (by FileReference), and EmptyFolderContents. Attachments are
// given inline, base64 encoded; multipart responses are not offered.
func (h *Handler) itemOperations(acc Account, req request, in *Node) (*Node, int) {
	root := func(status string, rest ...*Node) (*Node, int) {
		return E("ItemOperations:ItemOperations", append([]*Node{T("ItemOperations:Status", status)}, rest...)...), http.StatusOK
	}
	if ok, status := h.provisioned(acc, req); !ok {
		return root(status)
	}
	if in == nil || in.Name != "ItemOperations:ItemOperations" || len(in.Children) == 0 || len(in.Children) > maxOperations {
		return root(ioProtocol)
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		return root(ioServerError)
	}
	s, err := h.readStateLocked(acc)
	if err != nil {
		return root(ioServerError)
	}
	d := s.Devices[strings.ToLower(req.DeviceID)]
	var hs *hierarchy
	if d != nil {
		hs = d.Hierarchy
	}
	resp := E("ItemOperations:Response")
	for _, op := range in.Children {
		switch op.Name {
		case "ItemOperations:Fetch":
			resp.Children = append(resp.Children, h.fetch(acc, req, mh, hs, op))
		case "ItemOperations:EmptyFolderContents":
			resp.Children = append(resp.Children, h.emptyFolder(acc, mh, hs, op))
		default:
			return root(ioProtocol)
		}
	}
	return root(ioOK, resp)
}

// readStateLocked reads the mailbox's device state under its lock, for a command that only reads it.
func (h *Handler) readStateLocked(acc Account) (*easState, error) {
	mu := h.locks.of(acc.Mailbox)
	mu.Lock()
	defer mu.Unlock()
	return readState(h.host, acc.Mailbox)
}

// findItem finds a message by collection id and UID among the device's IMAP mail folders.
func findItem(mh ext.Mail, hs *hierarchy, colID string, uid uint32) (mailColl, ext.Message, bool) {
	coll, ok := resolveColl(mh, hs, colID)
	if !ok || !coll.mail {
		return mailColl{}, ext.Message{}, false
	}
	msgs, err := mh.Messages(coll.key)
	if err != nil {
		return mailColl{}, ext.Message{}, false
	}
	for _, m := range msgs {
		if m.UID == uid {
			return coll, m, m.Flags&ext.FlagDeleted == 0
		}
	}
	return mailColl{}, ext.Message{}, false
}

func (h *Handler) fetch(acc Account, req request, mh ext.Mail, hs *hierarchy, op *Node) *Node {
	out := E("ItemOperations:Fetch")
	status := func(s string) *Node {
		out.Children = append([]*Node{T("ItemOperations:Status", s)}, out.Children...)
		return out
	}
	if !strings.EqualFold(op.ChildText("ItemOperations:Store"), "Mailbox") {
		return status(ioBadStore)
	}
	var opts *syncOptions
	if o := op.Child("ItemOperations:Options"); o != nil {
		opts = parseOptions(&Node{Children: []*Node{{Name: "AirSync:Options", Children: o.Children}}})
	}
	if ref := op.ChildText("AirSyncBase:FileReference"); ref != "" {
		out.Children = append(out.Children, T("AirSyncBase:FileReference", ref))
		col, uid, idx, ok := parseFileRef(ref)
		if !ok {
			return status(ioBadAttach)
		}
		_, m, found := findItem(mh, hs, col, uid)
		if !found {
			return status(ioBadAttach)
		}
		mm, err := openMail(mh, m)
		if err != nil {
			return status(ioServerError)
		}
		defer mm.close()
		mm.walk()
		isAtt := false
		for _, a := range mm.atts {
			isAtt = isAtt || a == idx
		}
		if !isAtt {
			return status(ioBadAttach)
		}
		pt := mm.msg.Parts[idx]
		var data []byte
		if pt.Kind == mimeparse.KindMessage {
			data = make([]byte, pt.Body.End-pt.Body.Start)
			if int64(len(data)) > maxAttachmentGet {
				data = data[:maxAttachmentGet]
			}
			n, _ := mm.ra.ReadAt(data, pt.Body.Start)
			data = data[:n]
		} else {
			b, err := mimeparse.DecodeBody(mm.ra, pt, maxAttachmentGet)
			if err != nil {
				return status(ioServerError)
			}
			data = b.Data
		}
		total := len(data)
		props := E("ItemOperations:Properties", T("AirSyncBase:ContentType", partType(pt)))
		if r := op.Child("ItemOperations:Options").ChildText("ItemOperations:Range"); r != "" {
			lo, hi, ok := parseRange(r)
			if !ok || lo >= total {
				return status(ioBadRange)
			}
			hi = min(hi, total-1)
			data = data[lo : hi+1]
			props.Children = append(props.Children, T("ItemOperations:Range", strconv.Itoa(lo)+"-"+strconv.Itoa(hi)))
		} else if total >= maxAttachmentGet {
			return status(ioTooLarge)
		}
		props.Children = append(props.Children, T("ItemOperations:Total", strconv.Itoa(total)))
		if len(data) > 0 {
			props.Children = append(props.Children, T("ItemOperations:Data", base64.StdEncoding.EncodeToString(data)))
		}
		out.Children = append(out.Children, props)
		return status(ioOK)
	}
	sid := op.ChildText("AirSync:ServerId")
	colID := op.ChildText("AirSync:CollectionId")
	if long := op.ChildText("Search:LongId"); long != "" {
		out.Children = append(out.Children, T("Search:LongId", long))
		sid = long
	} else {
		out.Children = append(out.Children, T("AirSync:CollectionId", colID), T("AirSync:ServerId", sid))
	}
	col, uid, ok := parseItemID(sid)
	if !ok || colID != "" && colID != col {
		return status(ioNotFound)
	}
	coll, m, found := findItem(mh, hs, col, uid)
	if !found {
		return status(ioNotFound)
	}
	mm, err := openMail(mh, m)
	if err != nil {
		return status(ioServerError)
	}
	defer mm.close()
	o := syncOptions{Body: []bodyPref{{Type: bodyPlain}}}
	if opts != nil {
		o = *opts
	}
	data, ok := h.renderEmail(acc, m.UID, mm, coll.id, o, req.Version, coll.folder.Role == "drafts")
	if !ok {
		return status(ioServerError)
	}
	out.Children = append(out.Children, T("AirSync:Class", "Email"), &Node{Name: "ItemOperations:Properties", Children: data.Children})
	return status(ioOK)
}

// parseRange reads "lo-hi", inclusive.
func parseRange(s string) (int, int, bool) {
	a, b, ok := strings.Cut(s, "-")
	lo, err1 := strconv.Atoi(a)
	hi, err2 := strconv.Atoi(b)
	if !ok || err1 != nil || err2 != nil || lo < 0 || hi < lo {
		return 0, 0, false
	}
	return lo, hi, true
}

// emptyFolder empties an IMAP mail folder, and with DeleteSubFolders removes the folders below it that are not
// standard ones.
func (h *Handler) emptyFolder(acc Account, mh ext.Mail, hs *hierarchy, op *Node) *Node {
	id := op.ChildText("AirSync:CollectionId")
	out := func(status string) *Node {
		return E("ItemOperations:EmptyFolderContents", T("ItemOperations:Status", status), T("AirSync:CollectionId", id))
	}
	coll, ok := resolveColl(mh, hs, id)
	if !ok || !coll.mail {
		return out(ioNotFound)
	}
	msgs, err := mh.Messages(coll.key)
	if err != nil {
		return out(ioServerError)
	}
	for i := 0; i < len(msgs); i += 1000 {
		uids := make([]uint32, 0, 1000)
		for _, m := range msgs[i:min(i+1000, len(msgs))] {
			uids = append(uids, m.UID)
		}
		if _, err := mh.Expunge(coll.key, uids); err != nil {
			h.log.Warn("activesync folder could not be emptied", "account", acc.Address, "error", err.Error())
			return out(ioServerError)
		}
	}
	if op.Child("ItemOperations:Options").Child("ItemOperations:DeleteSubFolders") != nil {
		var below []ext.FolderInfo
		for _, f := range mh.Folders() {
			if strings.HasPrefix(f.Name, coll.folder.Name+ext.FolderDelimiter) && !standard(f) {
				below = append(below, f)
			}
		}
		// the deepest first: the store deletes only a folder with none below it
		slices.SortFunc(below, func(a, b ext.FolderInfo) int {
			return strings.Count(b.Name, ext.FolderDelimiter) - strings.Count(a.Name, ext.FolderDelimiter)
		})
		for i := range below {
			if err := mh.DeleteFolder(below[i].ID); err != nil && !errors.Is(err, ext.ErrNoFolder) && !errors.Is(err, ext.ErrNotAllowed) {
				return out(ioServerError)
			}
		}
	}
	h.log.Info("activesync folder emptied", "account", acc.Address, "tenant", acc.Tenant, "messages", len(msgs))
	return out(ioOK)
}
