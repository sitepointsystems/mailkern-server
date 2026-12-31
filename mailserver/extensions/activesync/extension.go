// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// The extension (#1427 S3): ActiveSync is an extension of the mail server, which reaches the mail store, the
// calendars, the address books, the out-of-office reply, the logins, the submission path and the tenant directory only
// through what the core lends it (ext.Host). A distribution that imports this package has it: it registers itself.
//
// What stays as it was before it was an extension, so no phone has to be set up again:
//   - the path /Microsoft-Server-ActiveSync on the JMAP listener, behind the proxy;
//   - the login protocol "activesync", off for every mailbox until a tenant member turns it on;
//   - each device's state: the settings key "state", which the core keeps in the mailbox setting "activesync";
//   - the policy keys: keyed by the extension's key, which for this extension is the service token, as before.
//
// The device list and its removal, the Autodiscover answers and the Apple profile payload are its internal calls,
// /internal/v1/ext/activesync/devices, /remove, /autodiscover and /profile, which the control plane learns from the
// manifest's Setup (ext API 1.2, setup.go). The state and the key are claimed through ext.Legacy.

// Name is the extension's name and Protocol its login protocol.
const (
	Name     = "activesync"
	Protocol = "activesync"
)

// Version is the extension's own version.
const Version = "1.0.0"

// Statement is what the control plane shows next to the protocol's switch.
const Statement = "Using ActiveSync is at your own risk: Microsoft holds patents on the ActiveSync protocol, and you should obtain a licence from Microsoft before you use it. Mailkern holds no such licence, and Mailkern's own licence (the AGPL) gives you none."

func init() { ext.Register(NewExtension()) }

// Extension is the ActiveSync extension.
type Extension struct {
	h *Handler
	// configure, when not nil, changes the endpoint's settings before it is made (tests).
	configure func(*Config)
}

// NewExtension is the extension, not started.
func NewExtension() *Extension { return &Extension{} }

var _ ext.Extension = (*Extension)(nil)

// Manifest describes the extension.
func (e *Extension) Manifest() ext.Manifest {
	return ext.Manifest{Name: Name, Version: Version, API: ext.API,
		Protocols: []ext.Protocol{{Name: Protocol, Label: "Exchange ActiveSync", Statement: Statement}},
		Paths:     []string{Path}, Internal: []string{ext.CallDevices, ext.CallRemove, ext.CallAutodiscover, ext.CallProfile},
		Setup: setup()}
}

// Start makes the endpoint with what the host lends and mounts it. Without the core's secret (there is no control
// plane, so no mailbox can have ActiveSync on) or the JMAP listener it does not start, and nothing is served.
func (e *Extension) Start(ctx context.Context, host ext.Host) error {
	key, err := host.Key()
	if err != nil {
		return err
	}
	logins, err := host.Logins(Protocol)
	if err != nil {
		return err
	}
	cfg := DefaultConfig()
	cfg.Secret = string(key)
	window, ok := parseMailWindow(host.Env(envMailWindow))
	if !ok { // the phones go on with the default, rather than without ActiveSync
		host.Logger().Warn("activesync mail window setting is not one of 0, 1, 3, 7, 14 and 31 days; a month is used", "setting", "MK_EXT_ACTIVESYNC_"+envMailWindow)
	}
	cfg.MailWindow = window
	if e.configure != nil {
		e.configure(&cfg)
	}
	h, err := New(cfg, hostLogins{logins}, host, host.Logger())
	if err != nil {
		return err
	}
	h.stop = ctx
	h.SetSubmitter(hostSubmitter{host})
	h.SetSendAs(host) // the Host answers MaySendAs
	h.SetDirectory(hostDirectory{host})
	switch cals, err := host.Calendars(); {
	case err == nil:
		h.SetCalendars(cals)
	case !errors.Is(err, ext.ErrUnavailable):
		return err
	}
	switch cards, err := host.Contacts(); {
	case err == nil:
		h.SetContacts(cards)
	case !errors.Is(err, ext.ErrUnavailable):
		return err
	}
	if err := host.MountHTTP(Path, h); err != nil {
		return err
	}
	if err := host.MountInternal(deviceCalls{h}); err != nil && !errors.Is(err, ext.ErrUnavailable) {
		return err
	}
	e.h = h
	return nil
}

// Stop has nothing to end: Start's context has ended by then, and with it every held Ping and Sync (Handler.stop).
func (e *Extension) Stop(context.Context) error { return nil }

// Handler is the started endpoint, nil before Start (tests).
func (e *Extension) Handler() *Handler { return e.h }

// hostLogins checks logins with the control plane through the Host.
type hostLogins struct{ l ext.Logins }

func (l hostLogins) Authenticate(ctx context.Context, username, password string, remote netip.Addr) (Account, error) {
	a, err := l.l.Check(ctx, username, password, remote)
	switch {
	case err == nil:
		return Account{Address: a.Address, Aliases: a.Aliases, Tenant: a.Tenant, Mailbox: a.Mailbox}, nil
	case errors.Is(err, ext.ErrBadLogin):
		return Account{}, ErrBadLogin
	case errors.Is(err, ext.ErrNotOn):
		return Account{}, ErrNotOn
	case errors.Is(err, ext.ErrRefused):
		return Account{}, ErrRefused
	default:
		return Account{}, ErrUnavailable
	}
}

// hostSubmitter sends down the core's submission path: the same recipient checks, limits, DKIM signing and outbound
// path as port 587 and JMAP's EmailSubmission.
type hostSubmitter struct{ host ext.Host }

func (s hostSubmitter) Submit(ctx context.Context, acc Account, from string, rcpts []string, msg []byte) error {
	err := s.host.Submit(ctx, ext.Submission{Account: ext.Account{Address: acc.Address, Aliases: acc.Aliases, Tenant: acc.Tenant, Mailbox: acc.Mailbox},
		From: from, To: rcpts, Message: msg})
	var refused *ext.SubmitRefusal
	if errors.As(err, &refused) {
		return &SubmitRefusal{Recipients: refused.Recipients, Reply: refused.Reply, Code: refused.Code, Temporary: refused.Temporary}
	}
	return err
}

// hostDirectory is the tenant directory through the Host: one tenant's mailboxes, never another's.
type hostDirectory struct{ host ext.Host }

func (d hostDirectory) Search(ctx context.Context, tenant, query string, max int) ([]DirEntry, error) {
	entries, err := d.host.Directory(tenant).Search(ctx, query, max)
	if err != nil {
		return nil, err
	}
	out := make([]DirEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, DirEntry{Address: e.Address, Aliases: e.Aliases})
	}
	return out, nil
}

// The device calls (#782), for the control plane's mailbox page and API: POST with one JSON object naming the mailbox
// by its store ids, behind the service token (the core checks it before a call arrives here).
//
//	/internal/v1/ext/activesync/devices   the mailbox's devices
//	/internal/v1/ext/activesync/remove    remove one ("device"): it has to be set up again
type deviceCalls struct{ h *Handler }

// maxCallBody is the most a device call may send.
const maxCallBody = 4 << 10

type deviceCall struct {
	Tenant   string `json:"tenant"`
	Mailbox  string `json:"mailbox"`
	Address  string `json:"address,omitempty"`
	Device   string `json:"device,omitempty"`
	Host     string `json:"host,omitempty"`
	Username string `json:"username,omitempty"`
	Schema   string `json:"schema,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Kind     string `json:"kind,omitempty"`
}

// device is one device as the control plane reads it: times in Unix seconds, 0 for never. The IMEI, the phone number
// and the mobile operator are not given.
type device struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	Model        string `json:"model"`
	FriendlyName string `json:"friendly_name"`
	OS           string `json:"os"`
	UserAgent    string `json:"user_agent"`
	FirstSeen    int64  `json:"first_seen"`
	LastSeen     int64  `json:"last_seen"`
	LastSync     int64  `json:"last_sync"`
	Provisioned  bool   `json:"provisioned"`
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func (c deviceCalls) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call, _ := strings.CutPrefix(r.URL.Path, "/internal/v1/ext/"+Name+"/")
	if call != ext.CallDevices && call != ext.CallRemove && call != ext.CallAutodiscover && call != ext.CallProfile {
		answerJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		answerJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	req, err := decodeCall(http.MaxBytesReader(w, r.Body, maxCallBody))
	if err != nil {
		answerJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	switch call {
	case ext.CallAutodiscover:
		c.autodiscover(w, req)
		return
	case ext.CallProfile:
		c.profile(w, req)
		return
	}
	mb := ext.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}
	failed := func(what string, err error) {
		c.h.log.Error("activesync: "+what+" failed", "tenant", req.Tenant, "mailbox", req.Mailbox, "error", err.Error())
		answerJSON(w, http.StatusInternalServerError, map[string]string{"error": "store_error"})
	}
	if call == "devices" {
		list, err := c.h.Devices(mb)
		if err != nil {
			failed("listing the activesync devices", err)
			return
		}
		out := make([]device, 0, len(list))
		for _, d := range list {
			out = append(out, device{ID: d.ID, Type: d.Type, Model: d.Model, FriendlyName: d.FriendlyName, OS: d.OS,
				UserAgent: d.UserAgent, FirstSeen: unix(d.FirstSeen), LastSeen: unix(d.LastSeen), LastSync: unix(d.LastSync),
				Provisioned: d.Provisioned})
		}
		answerJSON(w, http.StatusOK, map[string]any{"devices": out})
		return
	}
	if req.Device == "" || len(req.Device) > 32 {
		answerJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	found, err := c.h.RemoveDevice(mb, req.Device)
	switch {
	case err != nil:
		failed("removing an activesync device", err)
	case !found:
		answerJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
	default:
		answerJSON(w, http.StatusOK, map[string]any{"removed": req.Device})
	}
}

// decodeCall reads one call strictly: one JSON object of known fields with store ids of the right form.
func decodeCall(r io.Reader) (deviceCall, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxCallBody+1))
	if err != nil {
		return deviceCall{}, err
	}
	if len(body) > maxCallBody {
		return deviceCall{}, errors.New("activesync: the call is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req deviceCall
	if err := dec.Decode(&req); err != nil {
		return deviceCall{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return deviceCall{}, errors.New("activesync: more than one value")
	}
	if !storeID(req.Tenant) || !storeID(req.Mailbox) {
		return deviceCall{}, fmt.Errorf("activesync: not valid store ids")
	}
	return req, nil
}

// storeID reports whether s is a store id: a UUID in lower case.
func storeID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}

func answerJSON(w http.ResponseWriter, status int, v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}
