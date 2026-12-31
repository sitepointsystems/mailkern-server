// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// The per-device state (work item #809) is one document in the mailbox store, the extension's settings key "state",
// which the core keeps where the endpoint kept it before it was an extension (#1427 S3): the mailbox's "activesync"
// setting (settings/activesync.json), so it is backed up, restored and removed with the mailbox's mail, and a phone
// keeps its sync keys across the change. It holds, for each
// device id: the device type, when it was first and last seen, the device information Provision and Settings send,
// and the folder hierarchy: the FolderSync sync keys, the folders each key's answer told the device about, and the
// device's folder id map (a short server id for every folder it was told about), and since #779 the mail Sync state of
// each collection it synced (mailstate.go); since #782 its policy key epoch, its last Sync and its last Ping
// (devices.go, ping.go). Only a mailbox with ActiveSync
// turned on ever gets the document: every request of any other mailbox is answered 404 before it is read.

const (
	stateKey        = "state"
	stateVersion    = 1
	maxDevices      = 100                // a mailbox's devices; the one seen longest ago goes first
	maxInfoValue    = 1024               // a device information value; longer ones are not stored
	seenGranularity = time.Hour          // LastSeen is written at most this often for a device
	maxIDs          = 4 * ext.MaxFolders // a device's folder id map; ids of folders gone long ago are dropped
)

// deviceInfoFields are the device information elements stored ([MS-ASCMD] 2.2.3.53 DeviceInformation Set).
var deviceInfoFields = []string{"Model", "IMEI", "FriendlyName", "OS", "OSLanguage", "PhoneNumber", "UserAgent",
	"EnableOutboundSMS", "MobileOperator"}

type easState struct {
	Version int                     `json:"version"`
	Devices map[string]*deviceState `json:"devices"`
	size    int                     // the document's, as it was read or written last
	shedded int                     // the parts dropped to make it fit (writeState)
}

// bytes is the size of the document, 0 for none.
func (s *easState) bytes() int {
	if s == nil {
		return 0
	}
	return s.size
}

type deviceState struct {
	Type      string            `json:"type"`
	FirstSeen time.Time         `json:"first_seen"`
	LastSeen  time.Time         `json:"last_seen"`
	Info      map[string]string `json:"info,omitempty"`
	Hierarchy *hierarchy        `json:"hierarchy,omitempty"`
	// Mail is the Sync state of each collection the device synced, by folder key (mailstate.go, #779), and LastSync
	// the collections of its last full Sync request, for an empty or partial one.
	Mail     map[string]*collState `json:"mail,omitempty"`
	LastSync *lastSync             `json:"last_sync,omitempty"`
	// Epoch is drawn at random when the device starts Provision and goes into its policy keys (provision.go, #782):
	// a device removed from the list loses it, so its key stops working and it has to be set up again.
	Epoch string `json:"epoch,omitempty"`
	// Synced is when the device last ran Sync, to the minute (#782), for the device list.
	Synced time.Time `json:"synced,omitzero"`
	// Ping is the device's last Ping with folders, which an empty Ping repeats (ping.go, #782).
	Ping *pingState `json:"ping,omitempty"`
}

// hierarchy is a device's FolderSync state. Key is the last sync key given and Sent what the device knows at it;
// PrevKey and PrevSent are the key before, kept so a device whose answer was lost and that asks again with its old
// key gets the same changes again. Counter only grows, so a key is never given twice to a device. IDs is the folder
// id map: a folder's key (a store folder id, or "v:" and the name of a folder that is not an IMAP folder) to the
// server id the device knows it by; NextID is the next server id.
type hierarchy struct {
	Key      uint64                 `json:"key"`
	Sent     map[string]folderEntry `json:"sent"`
	PrevKey  uint64                 `json:"prev_key,omitempty"`
	PrevSent map[string]folderEntry `json:"prev_sent,omitempty"`
	Counter  uint64                 `json:"counter"`
	IDs      map[string]string      `json:"ids"`
	NextID   uint64                 `json:"next_id"`
}

// folderEntry is one folder as a FolderSync answer gave it, by server id.
type folderEntry struct {
	Key    string `json:"k"`
	Parent string `json:"p"`
	Name   string `json:"n"`
	Type   int    `json:"t"`
}

// stateLocks serialise the read, change and write of a mailbox's state document. mk-mail is one process; the
// stripes keep the memory fixed.
type stateLocks [64]sync.Mutex

func (l *stateLocks) of(mb ext.Mailbox) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(mb.Tenant))
	h.Write([]byte{0})
	h.Write([]byte(mb.ID))
	return &l[h.Sum32()%uint32(len(l))]
}

// readState reads the mailbox's state; a mailbox without one has an empty state.
func readState(host ext.Host, mb ext.Mailbox) (*easState, error) {
	st, err := host.Settings(mb, stateKey)
	if err != nil {
		return nil, err
	}
	data, err := st.Read()
	if errors.Is(err, ext.ErrNoSetting) {
		return &easState{Version: stateVersion, Devices: map[string]*deviceState{}}, nil
	}
	if err != nil {
		return nil, err
	}
	s, err := parseState(data)
	if err == nil {
		s.size = len(data)
	}
	return s, err
}

// parseState reads the document strictly.
func parseState(data []byte) (*easState, error) {
	var s easState
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("eas: the device state: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("eas: the device state: data after the object")
	}
	if s.Version != stateVersion {
		return nil, fmt.Errorf("eas: the device state: version %d", s.Version)
	}
	if s.Devices == nil {
		s.Devices = map[string]*deviceState{}
	}
	if len(s.Devices) > maxDevices {
		return nil, errors.New("eas: the device state: too many devices")
	}
	for id, d := range s.Devices {
		if d == nil || !token(id, 32) || id != strings.ToLower(id) {
			return nil, errors.New("eas: the device state: a bad device")
		}
		if hs := d.Hierarchy; hs != nil {
			if hs.Sent == nil {
				hs.Sent = map[string]folderEntry{}
			}
			if hs.IDs == nil {
				hs.IDs = map[string]string{}
			}
		}
		if d.Epoch != "" && (len(d.Epoch) != 32 || strings.Trim(d.Epoch, "0123456789abcdef") != "") {
			return nil, errors.New("eas: the device state: a bad epoch")
		}
		if d.Ping != nil {
			if err := d.Ping.check(); err != nil {
				return nil, err
			}
		}
		if len(d.Mail) > maxCollections {
			return nil, errors.New("eas: the device state: too many collections")
		}
		for k, cs := range d.Mail {
			if cs == nil || k == "" {
				return nil, errors.New("eas: the device state: a bad collection")
			}
			if err := cs.check(); err != nil {
				return nil, err
			}
		}
	}
	return &s, nil
}

// writeState writes the document. One over the store's limit for a setting first loses the mail Sync state of the
// devices seen longest ago, then the snapshots kept for a repeated sync key: such a device is told its sync key is no
// longer valid and syncs its mail again, which is better than no device being able to sync.
func writeState(host ext.Host, mb ext.Mailbox, s *easState) error {
	st, err := host.Settings(mb, stateKey)
	if err != nil {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	for len(data) > ext.MaxSetting {
		if !s.shed() {
			return errors.New("eas: the device state is over the setting limit")
		}
		s.shedded++
		if data, err = json.Marshal(s); err != nil {
			return err
		}
	}
	if err := st.Write(data); err != nil {
		return err
	}
	s.size = len(data)
	return nil
}

// shed drops one part of the mail Sync state to make the document smaller: the snapshots kept for repeated sync
// keys first, then the whole mail state of the device seen longest ago. It reports false when nothing is left to drop.
func (s *easState) shed() bool {
	for _, d := range s.Devices {
		for _, cs := range d.Mail {
			if cs.Prev != nil {
				for _, d := range s.Devices {
					for _, cs := range d.Mail {
						cs.Prev = nil
					}
				}
				return true
			}
		}
	}
	oldest := ""
	for id, d := range s.Devices {
		if len(d.Mail) > 0 && (oldest == "" || d.LastSeen.Before(s.Devices[oldest].LastSeen)) {
			oldest = id
		}
	}
	if oldest == "" {
		return false
	}
	s.Devices[oldest].Mail, s.Devices[oldest].LastSync = nil, nil
	return true
}

// device returns the request's device in the state, adding it when it is new (and dropping the device seen
// longest ago when the mailbox has maxDevices). changed reports whether the state needs writing for it.
func (s *easState) device(req request, now time.Time) (d *deviceState, changed bool) {
	id := strings.ToLower(req.DeviceID)
	if d = s.Devices[id]; d != nil {
		if d.Type != req.DeviceType {
			d.Type, changed = req.DeviceType, true
		}
		if now.Sub(d.LastSeen) >= seenGranularity {
			d.LastSeen, changed = now.UTC(), true
		}
		return d, changed
	}
	for len(s.Devices) >= maxDevices {
		oldest := ""
		for k, v := range s.Devices {
			if oldest == "" || v.LastSeen.Before(s.Devices[oldest].LastSeen) {
				oldest = k
			}
		}
		delete(s.Devices, oldest)
	}
	d = &deviceState{Type: req.DeviceType, FirstSeen: now.UTC(), LastSeen: now.UTC()}
	s.Devices[id] = d
	return d, true
}

// setInfo stores a DeviceInformation Set's values. It reports whether anything changed.
func (d *deviceState) setInfo(set *Node) bool {
	info := map[string]string{}
	for _, f := range deviceInfoFields {
		v := set.ChildText("Settings:" + f)
		if v != "" && len(v) <= maxInfoValue && utf8.ValidString(v) {
			info[f] = v
		}
	}
	if len(info) == len(d.Info) {
		same := true
		for k, v := range info {
			if d.Info[k] != v {
				same = false
				break
			}
		}
		if same {
			return false
		}
	}
	if len(info) == 0 {
		info = nil
	}
	d.Info = info
	return true
}

// withState runs fn on the mailbox's state under its lock, and writes the state when fn says it changed it.
func (h *Handler) withState(acc Account, fn func(*easState) (bool, error)) error {
	mu := h.locks.of(acc.Mailbox)
	mu.Lock()
	defer mu.Unlock()
	s, err := readState(h.host, acc.Mailbox)
	if err != nil {
		return err
	}
	changed, err := fn(s)
	if err != nil {
		return err
	}
	if changed {
		if err := writeState(h.host, acc.Mailbox, s); err != nil {
			return err
		}
		if s.shedded > 0 { // the devices concerned sync their mail again from the start (#2620)
			h.log.Warn("activesync device state was over its limit; sync state was dropped", "tenant", acc.Tenant, "mailbox", acc.Mailbox.ID, "parts", s.shedded, "state_bytes", s.size)
		}
	}
	h.epochs.put(acc.Mailbox, s) // what the document says now (devices.go)
	return nil
}

// noteDevice records the request's device and, when set is a DeviceInformation Set, its information (Settings; Provision
// uses provisionDevice, devices.go). A failure is
// logged, not answered: the command's own answer does not depend on it.
func (h *Handler) noteDevice(acc Account, req request, set *Node) {
	err := h.withState(acc, func(s *easState) (bool, error) {
		d, changed := s.device(req, h.now())
		if set != nil && d.setInfo(set) {
			changed = true
		}
		return changed, nil
	})
	if err != nil {
		h.log.Error("activesync device state could not be stored", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
	}
}

// pruneIDs drops from the id map the folders that are in neither snapshot nor among the current folders, once the
// map is over its limit.
func (hs *hierarchy) pruneIDs(current map[string]bool) {
	if len(hs.IDs) <= maxIDs {
		return
	}
	keep := map[string]bool{}
	for _, m := range []map[string]folderEntry{hs.Sent, hs.PrevSent} {
		for _, e := range m {
			keep[e.Key] = true
		}
	}
	keys := make([]string, 0, len(hs.IDs))
	for k := range hs.IDs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !keep[k] && !current[k] {
			delete(hs.IDs, k)
		}
	}
}
