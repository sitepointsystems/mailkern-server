// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// Ping ([MS-ASCMD] 2.2.1.13, work item #782) is ActiveSync's push: the device names folders and a heartbeat, and the
// request is held until one of the folders has something for the device (status 2, with those folders) or the
// heartbeat runs out (status 1). The device then syncs the folders and pings again.
//
//   - What wakes it: the same change notifications that wake JMAP's event source and IMAP IDLE: the mail store's
//     (store.Store.OnChange, which notes are part of, being messages in the Notes folders), the address books' and the
//     calendars' (carddav and caldav Storage.OnChange, which also tells of a to-do written). A wake is looked at after
//     pingSettle, so a burst of changes is one look. A folder counts as changed when the next Sync would send the
//     device something there, the same count GetItemEstimate gives, so the device's own changes do not wake it.
//   - Changes waiting when the Ping comes (mail that arrived between the device's last Sync and its Ping) answer it at
//     once.
//   - The heartbeat is from minHeartbeat to maxHeartbeat seconds; outside, status 5 with the nearest one allowed. At
//     most maxPingFolders folders (status 6 with the limit). A Ping without a heartbeat or folders takes them from the
//     device's last Ping, kept in its state; with none kept, status 3. A folder the device's hierarchy does not know is
//     status 7 (FolderSync again).
//   - Limits on open requests: one Ping per device (a new one ends the old with status 1), Config.MaxPingsPerMailbox
//     devices of a mailbox and Config.MaxPings in all; past them, HTTP 503 with Retry-After, and the device tries
//     again later.
//   - The listener's read and write deadlines (a minute) are moved to the heartbeat and pingSlack for a held Ping;
//     the proxy in front needs a read timeout above maxHeartbeat (docs/OPERATIONS.md: an hour, as for the event
//     source). When mk-mail shuts down a Ping ends with HTTP 503 and Retry-After (#2624): status 1 made every phone
//     ask again at once, while there was nothing to answer.
//   - Removing the device (devices.go) ends its Ping with status 144: it has to be set up again.

// Ping's Status values ([MS-ASCMD] 2.2.3.177, Ping).
const (
	pingExpired   = "1"
	pingChanges   = "2"
	pingMissing   = "3"
	pingProtocol  = "4"
	pingBadBeat   = "5"
	pingTooMany   = "6"
	pingHierarchy = "7"
	pingServer    = "8"
)

// Ping's bounds (Exchange's defaults for the heartbeat).
const (
	minHeartbeat   = 60
	maxHeartbeat   = 3540
	maxPingFolders = 200
	pingSettle     = 200 * time.Millisecond
	pingSlack      = 30 * time.Second
	pingRetryAfter = "60"
)

// The default limits on open Pings (Config).
const (
	DefaultMaxPings           = 20000
	DefaultMaxPingsPerMailbox = 10
)

// pingClasses are the folder classes a Ping may name.
var pingClasses = map[string]bool{"Email": true, "Calendar": true, "Contacts": true, "Tasks": true, "Notes": true}

// pingState is a device's last Ping with a heartbeat and folders.
type pingState struct {
	Heartbeat int          `json:"hb"`
	Folders   []pingFolder `json:"f"`
}

type pingFolder struct {
	ID    string `json:"id"`
	Class string `json:"c"`
}

func (p *pingState) check() error {
	if p.Heartbeat < minHeartbeat || p.Heartbeat > maxHeartbeat || len(p.Folders) == 0 || len(p.Folders) > maxPingFolders {
		return errors.New("eas: the device state: a bad ping")
	}
	for _, f := range p.Folders {
		if f.ID == "" || len(f.ID) > maxServerID || !pingClasses[f.Class] {
			return errors.New("eas: the device state: a bad ping folder")
		}
	}
	return nil
}

var errDeviceGone = errors.New("eas: the device was removed")

// ping answers the Ping command.
func (h *Handler) ping(acc Account, req request, in *Node) (*Node, int) {
	answer := func(status string, rest ...*Node) (*Node, int) {
		return E("Ping:Ping", append([]*Node{T("Ping:Status", status)}, rest...)...), http.StatusOK
	}
	req.pinged(pingEndRefused) // until it is held
	if ok, status := h.provisioned(acc, req); !ok {
		return answer(status)
	}
	if in != nil && in.Name != "Ping:Ping" {
		return answer(pingProtocol)
	}
	beat := 0
	if t := in.ChildText("Ping:HeartbeatInterval"); t != "" || in.Child("Ping:HeartbeatInterval") != nil {
		n, err := strconv.Atoi(t)
		switch {
		case err != nil:
			return answer(pingProtocol)
		case n < minHeartbeat:
			return answer(pingBadBeat, T("Ping:HeartbeatInterval", strconv.Itoa(minHeartbeat)))
		case n > maxHeartbeat:
			return answer(pingBadBeat, T("Ping:HeartbeatInterval", strconv.Itoa(maxHeartbeat)))
		}
		beat = n
	}
	var folders []pingFolder
	if fs := in.Child("Ping:Folders"); fs != nil {
		if len(fs.Children) > maxPingFolders {
			return answer(pingTooMany, T("Ping:MaxFolders", strconv.Itoa(maxPingFolders)))
		}
		for _, f := range fs.Children {
			pf := pingFolder{ID: f.ChildText("Ping:Id"), Class: f.ChildText("Ping:Class")}
			if f.Name != "Ping:Folder" || pf.ID == "" || len(pf.ID) > maxServerID || !pingClasses[pf.Class] {
				return answer(pingProtocol)
			}
			if !slices.Contains(folders, pf) {
				folders = append(folders, pf)
			}
		}
		if len(folders) == 0 {
			return answer(pingProtocol)
		}
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		h.log.Error("activesync mailbox could not be opened", "account", acc.Address, "error", err.Error())
		return answer(pingServer)
	}
	// Joined before anything is looked at, so a change from here on wakes it.
	key := strings.ToLower(req.DeviceID)
	w, ok := h.pings.join(acc.Mailbox, key)
	if !ok {
		h.log.Warn("activesync ping refused: too many open", "account", acc.Address, "tenant", acc.Tenant)
		req.header().Set("Retry-After", pingRetryAfter)
		return nil, http.StatusServiceUnavailable
	}
	defer h.pings.leave(acc.Mailbox, key, w)

	var colls []mailColl
	var prints []string
	var status string
	var ready []string
	var state *easState
	err = h.withState(acc, func(s *easState) (bool, error) {
		state = s
		d, changed := s.device(req, h.now())
		p := pingState{Heartbeat: beat, Folders: folders}
		if d.Ping != nil {
			if p.Heartbeat == 0 {
				p.Heartbeat = d.Ping.Heartbeat
			}
			if p.Folders == nil {
				p.Folders = d.Ping.Folders
			}
		}
		if p.Heartbeat == 0 || len(p.Folders) == 0 {
			status = pingMissing
			return changed, nil
		}
		if d.Ping == nil || d.Ping.Heartbeat != p.Heartbeat || !slices.Equal(d.Ping.Folders, p.Folders) {
			d.Ping, changed = &p, true
		}
		beat = p.Heartbeat
		if d.Hierarchy == nil {
			status = pingHierarchy
			return changed, nil
		}
		for _, f := range p.Folders {
			c, ok := resolveColl(mh, d.Hierarchy, f.ID)
			if !ok {
				status = pingHierarchy
				return changed, nil
			}
			colls = append(colls, c)
		}
		// the summaries are taken before the counts, so a change in between is counted or wakes the hold
		for _, c := range colls {
			prints = append(prints, h.collsPrint(acc, mh, []mailColl{c}))
		}
		for _, c := range colls {
			if n, _ := h.pending(acc, d, mh, c); n > 0 {
				ready = append(ready, c.id)
			}
		}
		return changed, nil
	})
	req.stateSize(state.bytes())
	if req.sync != nil {
		req.sync.heartbeat = beat
	}
	switch {
	case err != nil:
		h.log.Error("activesync device state could not be used", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		return answer(pingServer)
	case status != "":
		return answer(status)
	case len(ready) > 0:
		req.pinged(pingEndWaiting)
		return answer(pingChanges, pingFolders(ready))
	}

	hold := time.Duration(beat) * h.pingUnit
	req.extend(hold + pingSlack)
	timer := time.NewTimer(hold)
	defer timer.Stop()
	ctx := req.context()
	for {
		select {
		case <-h.stopped():
			req.pinged(pingEndStopping)
			return h.comeBack(req)
		case <-ctx.Done(): // the device went away; mk-mail's end ends the request's context too
			if h.stopping() {
				req.pinged(pingEndStopping)
				return h.comeBack(req)
			}
			req.pinged(pingEndGone)
			return answer(pingExpired)
		case <-timer.C:
			req.pinged(pingEndHeartbeat)
			return answer(pingExpired)
		case why := <-w.end:
			if why == endRemoved {
				req.pinged(pingEndRemoved)
				return answer(statusInvalidPolicyKey)
			}
			req.pinged(pingEndNewer)
			return answer(pingExpired)
		case <-w.wake:
		}
		h.sleep(ctx, pingSettle)
		select {
		case <-w.wake: // the wakes of the settle time are looked at together
		default:
		}
		ready, err := h.pingReady(acc, req, mh, colls, prints)
		switch {
		case errors.Is(err, errDeviceGone):
			req.pinged(pingEndRemoved)
			return answer(statusInvalidPolicyKey)
		case err != nil:
			h.log.Error("activesync device state could not be read", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
			return answer(pingServer)
		case len(ready) > 0:
			req.pinged(pingEndChanges)
			return answer(pingChanges, pingFolders(ready))
		}
	}
}

func pingFolders(ids []string) *Node {
	n := E("Ping:Folders")
	for _, id := range ids {
		n.Children = append(n.Children, T("Ping:Folder", id))
	}
	return n
}

// pingReady looks at the collections whose summary changed since prints (which it updates) and returns those that
// have something for the device, or that it never synced.
func (h *Handler) pingReady(acc Account, req request, mh ext.Mail, colls []mailColl, prints []string) ([]string, error) {
	var moved []int
	for i, c := range colls {
		if p := h.collsPrint(acc, mh, []mailColl{c}); p != prints[i] {
			prints[i] = p
			moved = append(moved, i)
		}
	}
	if len(moved) == 0 {
		return nil, nil
	}
	s, err := h.readStateLocked(acc)
	if err != nil {
		return nil, err
	}
	d := s.Devices[strings.ToLower(req.DeviceID)]
	if d == nil || d.Epoch == "" {
		return nil, errDeviceGone
	}
	var ready []string
	for _, i := range moved {
		if n, primed := h.pending(acc, d, mh, colls[i]); n > 0 || !primed {
			ready = append(ready, colls[i].id)
		}
	}
	return ready, nil
}

// pending counts what the next Sync of a collection would send the device at its current sync key, as
// GetItemEstimate does; primed is false when the device never synced it (or its state cannot be used).
func (h *Handler) pending(acc Account, d *deviceState, mh ext.Mail, coll mailColl) (n int, primed bool) {
	cs := d.Mail[coll.key]
	if cs == nil || cs.Key == 0 {
		return 0, false
	}
	base, ok := cs.base(cs.Key)
	if !ok {
		return 0, false
	}
	if kind := h.collKind(coll); kind != "" {
		return h.pimEstimate(acc, kind, coll, base, cs.Opts)
	}
	if !coll.mail {
		return 0, true
	}
	known, err := parseUIDSet(base.Known)
	if err != nil {
		return 0, false
	}
	msgs, err := mh.Messages(coll.key)
	if err != nil {
		return 0, false
	}
	return diff(msgs, known, base.ModSeq, base.Echo, h.mailCutoff(coll, cs.Opts.Filter)).total(), true
}

// Why a held request ends early.
type endReason int

const (
	endSuperseded endReason = iota + 1 // the device sent a new one
	endRemoved                         // the device was removed from the list
)

// pingWaiter is one held request: a Ping, or a Sync with Wait.
type pingWaiter struct {
	wake chan struct{}
	end  chan endReason
}

// pingHub wakes the held requests of a mailbox when it changes, and keeps their limits. A device holds at most one
// Ping (its id is the key) and one Sync (its id and "/sync").
type pingHub struct {
	mu            sync.Mutex
	waiters       map[ext.Mailbox]map[string]*pingWaiter
	total         int
	max, perMailb int
}

func newPingHub(max, perMailbox int) *pingHub {
	return &pingHub{waiters: map[ext.Mailbox]map[string]*pingWaiter{}, max: max, perMailb: perMailbox}
}

// signal wakes the mailbox's held requests. It never blocks: the stores call it with their locks held.
func (p *pingHub) signal(mb ext.Mailbox) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, w := range p.waiters[mb] {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

// join adds a held request, ending the one the same key held; false past a limit.
func (p *pingHub) join(mb ext.Mailbox, key string) (*pingWaiter, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w := &pingWaiter{wake: make(chan struct{}, 1), end: make(chan endReason, 1)}
	devs := p.waiters[mb]
	if old := devs[key]; old != nil {
		select {
		case old.end <- endSuperseded:
		default:
		}
		devs[key] = w
		return w, true
	}
	if p.total >= p.max || len(devs) >= p.perMailb {
		return nil, false
	}
	if devs == nil {
		devs = map[string]*pingWaiter{}
		p.waiters[mb] = devs
	}
	devs[key] = w
	p.total++
	return w, true
}

func (p *pingHub) leave(mb ext.Mailbox, key string, w *pingWaiter) {
	p.mu.Lock()
	defer p.mu.Unlock()
	devs := p.waiters[mb]
	if devs[key] != w {
		return
	}
	delete(devs, key)
	p.total--
	if len(devs) == 0 {
		delete(p.waiters, mb)
	}
}

// end ends the device's held requests.
func (p *pingHub) end(mb ext.Mailbox, device string, why endReason) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, key := range []string{device, device + "/sync"} {
		if w := p.waiters[mb][key]; w != nil {
			select {
			case w.end <- why:
			default:
			}
		}
	}
}

// open is the number of held requests.
func (p *pingHub) open() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.total
}
