// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"crypto/rand"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// The device list (work item #782): the devices a mailbox's state holds (state.go), for the mailbox page and the API
// through mk-mail's internal API (package pim), and "remove device", which forgets a device and ends its policy key so
// it has to be set up again. No database table is involved: the list is the state document in the mailbox store.

// Device is one device of a mailbox as the list shows it. The IMEI, the phone number and the mobile operator a device
// sends are kept in its state but never listed.
type Device struct {
	ID           string    // the device id, lower case
	Type         string    // the DeviceType of its requests ("iPhone")
	Model        string    // from its device information, "" when it sent none
	FriendlyName string    //
	OS           string    //
	UserAgent    string    //
	FirstSeen    time.Time // its first request
	LastSeen     time.Time // its last request, to the hour
	LastSync     time.Time // its last Sync, to the minute; zero when it never synced
	Provisioned  bool      // it holds a policy key: false once it has to be set up again
}

// syncGranularity: Synced is written at most this often for a device.
const syncGranularity = time.Minute

// Devices lists the mailbox's devices, the one seen last first. A mailbox that never used ActiveSync has none.
func (h *Handler) Devices(mb ext.Mailbox) ([]Device, error) {
	s, err := h.readStateLocked(Account{Mailbox: mb})
	if err != nil {
		return nil, err
	}
	out := make([]Device, 0, len(s.Devices))
	for id, d := range s.Devices {
		out = append(out, Device{ID: id, Type: d.Type, Model: d.Info["Model"], FriendlyName: d.Info["FriendlyName"],
			OS: d.Info["OS"], UserAgent: d.Info["UserAgent"], FirstSeen: d.FirstSeen, LastSeen: d.LastSeen,
			LastSync: d.Synced, Provisioned: d.Epoch != ""})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// RemoveDevice forgets a device of the mailbox: its information, its folder and Sync state and its epoch, so its
// policy key stops working at once. Its next request is told to provision again (status 144), and the phone sets
// the account up again and syncs everything from the start. A Ping it holds ends with that status too. It reports
// false when the mailbox has no such device. Nothing on the device is wiped: remote wipe is not offered.
func (h *Handler) RemoveDevice(mb ext.Mailbox, id string) (bool, error) {
	id = strings.ToLower(id)
	if !token(id, 32) {
		return false, nil
	}
	found := false
	err := h.withState(Account{Mailbox: mb}, func(s *easState) (bool, error) {
		if _, found = s.Devices[id]; found {
			delete(s.Devices, id)
		}
		return found, nil
	})
	if err != nil || !found {
		return false, err
	}
	h.pings.end(mb, id, endRemoved)
	h.log.Info("activesync device removed", "tenant", mb.Tenant, "mailbox", mb.ID)
	return true, nil
}

// provisionDevice records the request's device and its device information for Provision, draws a new epoch when
// draw is set (step 1 of the handshake), and returns the device's epoch.
func (h *Handler) provisionDevice(acc Account, req request, set *Node, draw bool) (string, error) {
	var epoch string
	err := h.withState(acc, func(s *easState) (bool, error) {
		d, changed := s.device(req, h.now())
		if set != nil && d.setInfo(set) {
			changed = true
		}
		if draw {
			var b [16]byte
			_, _ = rand.Read(b[:])
			d.Epoch, changed = hex.EncodeToString(b[:]), true
		}
		epoch = d.Epoch
		return changed, nil
	})
	return epoch, err
}

// epochOf is the device's epoch, "" when the mailbox's state does not hold the device or it has none.
func (h *Handler) epochOf(acc Account, deviceID string) (string, error) {
	id := strings.ToLower(deviceID)
	if e, ok := h.epochs.get(acc.Mailbox, id); ok {
		return e, nil
	}
	var epoch string
	err := h.withState(acc, func(s *easState) (bool, error) {
		if d := s.Devices[id]; d != nil {
			epoch = d.Epoch
		}
		return false, nil
	})
	return epoch, err
}

// touchSync notes a Sync of the device; it reports whether the state needs writing for it.
func (d *deviceState) touchSync(now time.Time) bool {
	if now.Sub(d.Synced) < syncGranularity {
		return false
	}
	d.Synced = now.UTC().Truncate(time.Second)
	return true
}

// epochCache keeps, per mailbox, the epochs of its devices as the state was last read or written in this process,
// so a command does not read the state document only to check its policy key. withState refreshes a mailbox's entry
// whenever it reads or writes the state, under the state's lock, so the cache never says more than the document.
type epochCache struct {
	mu sync.Mutex
	m  map[ext.Mailbox]map[string]string
}

const maxEpochMailboxes = 50000

func (c *epochCache) get(mb ext.Mailbox, id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	devs, ok := c.m[mb]
	if !ok {
		return "", false
	}
	return devs[id], true
}

// put sets the mailbox's entry from its state.
func (c *epochCache) put(mb ext.Mailbox, s *easState) {
	devs := map[string]string{}
	for id, d := range s.Devices {
		if d.Epoch != "" {
			devs[id] = d.Epoch
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= maxEpochMailboxes {
		c.m = map[ext.Mailbox]map[string]string{}
	}
	c.m[mb] = devs
}
