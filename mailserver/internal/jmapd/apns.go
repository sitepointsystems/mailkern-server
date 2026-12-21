// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/apns"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/fcm"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The APNs relay for the iOS app (work item #1477; the contract is the plan note "Mailkern iOS push: the app and
// relay contract"). The relay is a push.Transport in the same push.Mux as web push, and a few routes of the JMAP
// host under /push/apns/:
//
//   - POST /push/apns/devices, signed in as the page is (the session cookie with the CSRF header, or HTTP Basic),
//     registers an APNs device token for the account and answers an opaque random deviceId, a deviceSecret and
//     the url for the PushSubscription: https://<host>/push/apns/d/<deviceId>. Registering the same
//     deviceClientId again keeps the id and url, takes the new token and answers a new secret.
//   - A PushSubscription whose url is a relay address is the relay's: it must name a device of the same account
//     (another account's device is invalidProperties) and no message goes over the network to the url.
//   - The server's PushVerification for it is kept by the relay (an hour at most) and fetched once by the app with
//     GET /push/apns/d/<deviceId>/verification and the device secret as a bearer token. No push goes to the device
//     for it.
//   - A StateChange with Email for the device's own account is a look at the account's Inbox: more unread than the
//     last push said is an alert that says "New mail" with the unread count as the badge; fewer is the badge
//     alone; the same is nothing. No subject, sender, address or message id goes to Apple.
//   - APNs answering 410 or BadDeviceToken removes the device, and the dispatcher drops the subscription. DELETE
//     /push/apns/d/<deviceId> with the secret (at sign-out) removes the device and its subscriptions.
//   - Devices are the mailbox's "apns" setting, so they are backed up and removed with the mailbox. The secret is
//     kept only as its SHA-256. The device token is never logged: logs name a device by the first 8 characters of
//     its id.
//   - Limits: 16 devices and 10 registrations an hour per account; per device 10 notifications at once and then
//     one every 30 seconds (a *push.RetryLater beyond that, so the dispatcher sends the newest count later).
//
// FCM for the Android app (work item #1504, the contract's section "Android: FCM") is the relay's second target,
// with everything above shared: SetFCM, the routes under /push/fcm/ (POST /push/fcm/devices with token and
// deviceClientId, no environment; /push/fcm/d/<deviceId> for verification and sign-out), and a device record with
// "platform": "fcm" in the same "apns" setting (a record without it is APNs, so devices stored before stay iOS).
// One index and one set of limits: 16 devices an account, iOS and Android together. A device is reached only under
// its own platform's prefix. The push is an FCM data message, {"type": "new-mail" | "count", "count": "<N>"}, HIGH
// for new mail and NORMAL for a changed count, collapse key "new-mail", a day's TTL; nothing else goes to Google.

const (
	apnsSetting         = "apns"
	apnsDevicesPath     = "/push/apns/devices"
	apnsDevicePrefix    = "/push/apns/d/"
	maxAPNSDevices      = 16
	maxAPNSRegsPerHour  = 10
	maxAPNSBody         = 4 << 10
	apnsCodeLife        = time.Hour
	apnsBurst           = 10
	apnsRefill          = 30 * time.Second
	apnsTTL             = 24 * time.Hour
	apnsDeviceIDLen     = 22 // base64url of 16 random bytes
	apnsDeviceSecretLen = 43 // base64url of 32 random bytes

	fcmDevicesPath  = "/push/fcm/devices"
	fcmDevicePrefix = "/push/fcm/d/"
	fcmCollapseKey  = "new-mail"

	platformAPNs = ""    // a device record without a platform is APNs
	platformFCM  = "fcm" // an Android device
)

// devicePrefix is the relay address prefix of a platform's devices.
func devicePrefix(platform string) string {
	if platform == platformFCM {
		return fcmDevicePrefix
	}
	return apnsDevicePrefix
}

// platformName names a platform in logs and messages.
func platformName(platform string) string {
	if platform == platformFCM {
		return "fcm"
	}
	return "apns"
}

// APNSSender sends one notification to APNs: an *apns.Client, or a fake in tests.
type APNSSender interface {
	Send(ctx context.Context, n apns.Notification) error
}

// FCMSender sends one data message to FCM: an *fcm.Client, or a fake in tests.
type FCMSender interface {
	Send(ctx context.Context, m fcm.Message) error
}

// apnsDevice is one registered device as stored, of either platform.
type apnsDevice struct {
	ID             string    `json:"id"`
	Platform       string    `json:"platform,omitempty"` // platformAPNs ("") or platformFCM
	Secret         string    `json:"secret"`             // the SHA-256 of the device secret, hex
	Token          string    `json:"token"`
	Environment    string    `json:"environment"` // APNs only
	DeviceClientID string    `json:"deviceClientId"`
	Created        time.Time `json:"created"`
	Badge          *int      `json:"badge,omitempty"` // the unread count the last notification said
	Inbox          *apnsMark `json:"inbox,omitempty"` // the Inbox as of the last look, to tell new mail
}

// apnsMark is where the Inbox stood at the relay's last look for a device: an unseen message with a UID at or above
// UIDNext (of the same UIDValidity) is new mail since.
type apnsMark struct {
	UIDValidity uint32 `json:"uidvalidity"`
	UIDNext     uint32 `json:"uidnext"`
}

type apnsFile struct {
	Version int          `json:"version"`
	Devices []apnsDevice `json:"devices"`
}

type apnsCode struct {
	subscription string
	code         string
	at           time.Time
}

type apnsBucket struct {
	tokens int
	at     time.Time
}

// apnsRelay is the relay: the transport and the routes, for APNs, FCM or both.
type apnsRelay struct {
	s       *Server
	sender  APNSSender // nil while APNs is off
	sandbox bool
	fcm     FCMSender // nil while FCM is off

	fileMu sync.Mutex // one read-modify-write of an apns setting at a time
	once   sync.Once  // the index of the devices in the store, read at the first need

	mu      sync.Mutex
	index   map[string]store.Mailbox // device id: its mailbox
	codes   map[string]apnsCode      // device id: the verification code waiting
	regs    map[store.Mailbox][]time.Time
	buckets map[string]*apnsBucket
}

// SetAPNs turns the APNs relay on, with the sender for Apple; sandbox lets development builds register. Call it
// after SetPush (it puts the relay in front of the transport SetPush gave, or turns push on with the relay alone),
// and before Handler.
func (s *Server) SetAPNs(sender APNSSender, sandbox bool) {
	if sender == nil {
		return
	}
	r := s.relay()
	r.sender, r.sandbox = sender, sandbox
}

// SetFCM turns FCM on in the relay, with the sender for Google (#1504). Like SetAPNs, call it after SetPush and
// before Handler; with SetAPNs as well, in either order, the one relay serves both.
func (s *Server) SetFCM(sender FCMSender) {
	if sender == nil {
		return
	}
	s.relay().fcm = sender
}

// relay is the server's relay, made and put in front of the push transport at the first need.
func (s *Server) relay() *apnsRelay {
	if s.apns != nil {
		return s.apns
	}
	r := &apnsRelay{s: s, index: map[string]store.Mailbox{},
		codes: map[string]apnsCode{}, regs: map[store.Mailbox][]time.Time{}, buckets: map[string]*apnsBucket{}}
	s.apns = r
	if s.push == nil {
		s.SetPush(push.Mux{r}, "")
	} else {
		s.push.t = push.Mux{r, s.push.t}
	}
	return r
}

// serves reports whether the relay sends for a platform now.
func (r *apnsRelay) serves(platform string) bool {
	if platform == platformFCM {
		return r.fcm != nil
	}
	return r.sender != nil
}

func (r *apnsRelay) clock() time.Time { return r.s.push.clock() }

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func secretHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func validDeviceID(id string) bool {
	if len(id) != apnsDeviceIDLen {
		return false
	}
	_, err := decodeB64URL(id)
	return err == nil && !strings.ContainsAny(id, "=+/")
}

// ---- The devices ----

// load reads an account's devices. The caller holds fileMu.
func (r *apnsRelay) load(mb store.Mailbox) (apnsFile, error) {
	f := apnsFile{Version: 1}
	data, err := r.s.store.ReadSetting(mb, apnsSetting)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(data, &f); err != nil {
		r.s.log.Warn("apns devices unreadable", "account", accountID(mb), "error", err.Error())
		return apnsFile{Version: 1}, nil // the next write replaces it
	}
	return f, nil
}

// save writes an account's devices. The caller holds fileMu.
func (r *apnsRelay) save(mb store.Mailbox, f apnsFile) error {
	f.Version = 1
	if f.Devices == nil {
		f.Devices = []apnsDevice{}
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return r.s.store.WriteSetting(mb, apnsSetting, data)
}

// ensureIndex reads which mailbox each device is of, once: the store's tenants, their mailboxes and their
// "apns" settings. Registrations and removals keep it from then on.
func (r *apnsRelay) ensureIndex() {
	r.once.Do(func() {
		if r.s.store == nil {
			return
		}
		tenants, err := r.s.store.Tenants()
		if err != nil {
			r.s.log.Warn("apns devices not indexed", "error", err.Error())
			return
		}
		for _, t := range tenants {
			ids, err := r.s.store.MailboxIDs(t)
			if err != nil {
				continue
			}
			for _, id := range ids {
				mb := store.Mailbox{Tenant: t, ID: id}
				data, err := r.s.store.ReadSetting(mb, apnsSetting)
				if err != nil {
					continue
				}
				var f apnsFile
				if json.Unmarshal(data, &f) != nil {
					continue
				}
				r.mu.Lock()
				for _, d := range f.Devices {
					r.index[d.ID] = mb
				}
				r.mu.Unlock()
			}
		}
	})
}

var errNoDevice = errors.New("jmapd: no such apns device")

// device finds a device by its id.
func (r *apnsRelay) device(id string) (store.Mailbox, apnsDevice, error) {
	r.ensureIndex()
	r.mu.Lock()
	mb, ok := r.index[id]
	r.mu.Unlock()
	if !ok {
		return mb, apnsDevice{}, errNoDevice
	}
	r.fileMu.Lock()
	f, err := r.load(mb)
	r.fileMu.Unlock()
	if err != nil {
		return mb, apnsDevice{}, err
	}
	i := slices.IndexFunc(f.Devices, func(d apnsDevice) bool { return d.ID == id })
	if i < 0 {
		return mb, apnsDevice{}, errNoDevice
	}
	return mb, f.Devices[i], nil
}

// remove takes a device away with its subscriptions and what the relay keeps of it.
func (r *apnsRelay) remove(mb store.Mailbox, id, reason string) error {
	r.fileMu.Lock()
	f, err := r.load(mb)
	if err == nil {
		n := len(f.Devices)
		f.Devices = slices.DeleteFunc(f.Devices, func(d apnsDevice) bool { return d.ID == id })
		if len(f.Devices) != n {
			err = r.save(mb, f)
		}
	}
	r.fileMu.Unlock()
	if err != nil {
		r.s.log.Error("apns device could not be removed", "account", accountID(mb), "device", shortID(id), "error", err.Error())
		return err
	}
	r.mu.Lock()
	delete(r.index, id)
	delete(r.codes, id)
	delete(r.buckets, id)
	r.mu.Unlock()
	r.dropSubscriptions(mb, id, reason)
	r.s.log.Info("apns device removed", "account", accountID(mb), "device", shortID(id), "reason", reason)
	return nil
}

// dropSubscriptions removes the account's push subscriptions whose url is the device's.
func (r *apnsRelay) dropSubscriptions(mb store.Mailbox, id, reason string) {
	p := r.s.push
	p.fileMu.Lock()
	defer p.fileMu.Unlock()
	f, err := p.load(mb)
	if err != nil {
		return
	}
	var dropped []string
	f.Subscriptions = slices.DeleteFunc(f.Subscriptions, func(s pushSub) bool {
		dev, _, ok := r.deviceOf(s.URL)
		if ok && dev == id {
			dropped = append(dropped, s.ID)
			return true
		}
		return false
	})
	if len(dropped) == 0 {
		return
	}
	if err := p.save(mb, f, nil); err != nil {
		r.s.log.Error("jmap push subscription could not be dropped", "account", accountID(mb), "error", err.Error())
		return
	}
	for _, sid := range dropped {
		p.forget(sid)
		r.s.log.Info("jmap push subscription dropped", "account", accountID(mb), "subscription", sid, "reason", reason)
	}
}

// deviceOf is the device id and the platform of a relay address: https, the path /push/apns/d/<id> or
// /push/fcm/d/<id> and nothing more, on the server's public host when one is set.
func (r *apnsRelay) deviceOf(raw string) (string, string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", "", false
	}
	platform := platformAPNs
	id, ok := strings.CutPrefix(u.EscapedPath(), apnsDevicePrefix)
	if !ok {
		platform = platformFCM
		if id, ok = strings.CutPrefix(u.EscapedPath(), fcmDevicePrefix); !ok {
			return "", "", false
		}
	}
	if pub := r.s.cfg.PublicURL; pub != "" {
		if p, err := url.Parse(pub); err != nil || !strings.EqualFold(p.Host, u.Host) {
			return "", "", false
		}
	}
	return id, platform, true
}

// ---- The transport ----

func (r *apnsRelay) Name() string { return "apns" }

// Check takes a relay address of a device of the subscription's own account; anything else that is not a relay
// address is push.ErrNotMine, for web push.
func (r *apnsRelay) Check(sub push.Subscription) error {
	id, platform, ok := r.deviceOf(sub.URL)
	if !ok {
		return push.ErrNotMine
	}
	if !r.serves(platform) {
		return errors.New("this server does not relay to " + platformName(platform))
	}
	if !validDeviceID(id) {
		return errors.New("the url names no device registered at /push/" + platformName(platform) + "/devices")
	}
	if len(sub.P256DH) > 0 || len(sub.Auth) > 0 {
		return errors.New("a relay address takes no keys")
	}
	mb, dev, err := r.device(id)
	if errors.Is(err, errNoDevice) || err == nil && (accountID(mb) != sub.Owner || dev.Platform != platform) {
		return errors.New("the url names no device of this account")
	}
	return err
}

// Send keeps a PushVerification for the app to fetch, and turns a StateChange of the account's mail into an
// APNs notification of the Inbox's unread count.
func (r *apnsRelay) Send(ctx context.Context, sub push.Subscription, msg push.Message) error {
	id, platform, ok := r.deviceOf(sub.URL)
	if !ok || !r.serves(platform) {
		return push.ErrRefused
	}
	mb, dev, err := r.device(id)
	switch {
	case errors.Is(err, errNoDevice), err == nil && (accountID(mb) != sub.Owner || dev.Platform != platform):
		return push.ErrGone
	case err != nil:
		return err
	}
	var body struct {
		Type         string                       `json:"@type"`
		Subscription string                       `json:"pushSubscriptionId"`
		Code         string                       `json:"verificationCode"`
		Changed      map[string]map[string]string `json:"changed"`
	}
	if json.Unmarshal(msg.Body, &body) != nil {
		return push.ErrRefused
	}
	switch body.Type {
	case "PushVerification":
		r.mu.Lock()
		if len(r.codes) >= 100000 {
			clear(r.codes)
		}
		r.codes[id] = apnsCode{subscription: body.Subscription, code: body.Code, at: r.clock()}
		r.mu.Unlock()
		return nil
	case "StateChange":
		if _, ok := body.Changed[sub.Owner]["Email"]; !ok {
			return nil
		}
		return r.notify(ctx, mb, dev)
	}
	return nil
}

// apnsAlert and apnsBadge are the only two payloads the relay sends.
type apnsAlert struct {
	APS struct {
		Alert struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		} `json:"alert"`
		Badge    int    `json:"badge"`
		Sound    string `json:"sound"`
		ThreadID string `json:"thread-id"`
	} `json:"aps"`
}

type apnsBadge struct {
	APS struct {
		Badge int `json:"badge"`
	} `json:"aps"`
}

// notify tells the device of the Inbox. Unseen mail come since the last look is an alert, "New mail" with the
// Inbox's unread count as the badge, one per arrival and none replacing another; a changed count and nothing new
// (mail read, or deleted) is the badge alone. The count is always the server's own, now.
func (r *apnsRelay) notify(ctx context.Context, mb store.Mailbox, dev apnsDevice) error {
	in, err := r.inbox(mb)
	if err != nil {
		return err
	}
	count := in.Unseen
	last := 0
	if dev.Badge != nil {
		last = *dev.Badge
	}
	mark := apnsMark{UIDValidity: in.UIDValidity, UIDNext: in.UIDNext}
	fresh := count > last // a device with no mark yet, or an Inbox made again: the count alone can tell
	if m := dev.Inbox; m != nil && m.UIDValidity == in.UIDValidity {
		fresh = in.NewestUnseen != 0 && in.NewestUnseen >= m.UIDNext
	}
	if !fresh && count == last {
		if dev.Inbox == nil || *dev.Inbox != mark {
			r.keep(mb, dev.ID, nil, mark) // mail that came in seen is not new mail later either
		}
		return nil
	}
	if wait, ok := r.allow(dev.ID); !ok {
		return &push.RetryLater{After: wait}
	}
	if dev.Platform == platformFCM {
		return r.notifyFCM(ctx, mb, dev, fresh, count, mark)
	}
	n := apns.Notification{Token: dev.Token, Environment: dev.Environment, PushType: "alert", TTL: apnsTTL}
	kind := "alert"
	if fresh {
		var a apnsAlert
		a.APS.Alert.Title, a.APS.Alert.Body = "Mailkern", "New mail"
		a.APS.Badge, a.APS.Sound, a.APS.ThreadID = count, "default", "new-mail"
		n.Payload, _ = json.Marshal(a)
		n.Priority = 10
	} else {
		var b apnsBadge
		b.APS.Badge = count
		n.Payload, _ = json.Marshal(b)
		n.Priority, kind = 5, "badge"
	}
	err = r.sender.Send(ctx, n)
	if errors.Is(err, push.ErrGone) {
		_ = r.remove(mb, dev.ID, "gone at APNs")
		return push.ErrGone
	}
	if err != nil {
		return err
	}
	r.keep(mb, dev.ID, &count, mark)
	r.s.log.Info("apns notification sent", "account", accountID(mb), "device", shortID(dev.ID), "kind", kind, "badge", count)
	return nil
}

// notifyFCM sends the Android device its data message: "new-mail" at HIGH priority for new mail, "count" at NORMAL
// for a changed count, both with the Inbox's unread count and nothing else.
func (r *apnsRelay) notifyFCM(ctx context.Context, mb store.Mailbox, dev apnsDevice, fresh bool, count int, mark apnsMark) error {
	m := fcm.Message{Token: dev.Token, Data: map[string]string{"type": "count", "count": strconv.Itoa(count)},
		Priority: fcm.PriorityNormal, CollapseKey: fcmCollapseKey, TTL: apnsTTL}
	if fresh {
		m.Data["type"], m.Priority = "new-mail", fcm.PriorityHigh
	}
	err := r.fcm.Send(ctx, m)
	if errors.Is(err, push.ErrGone) {
		_ = r.remove(mb, dev.ID, "gone at FCM")
		return push.ErrGone
	}
	if errors.Is(err, push.ErrRefused) {
		// Our own message's fault, not the device's (plan #1504, decision 5): logged, and the device and its
		// subscription stay. The count is not kept, so the next change tries again.
		r.s.log.Warn("fcm notification refused", "account", accountID(mb), "device", shortID(dev.ID), "error", err.Error())
		return nil
	}
	if err != nil {
		return err
	}
	r.keep(mb, dev.ID, &count, mark)
	r.s.log.Info("fcm notification sent", "account", accountID(mb), "device", shortID(dev.ID), "kind", m.Data["type"], "count", count)
	return nil
}

// inbox is the account's Inbox with its counts; an account without one counts nothing.
func (r *apnsRelay) inbox(mb store.Mailbox) (store.FolderSummary, error) {
	h, err := r.s.store.Open(mb)
	if err != nil {
		return store.FolderSummary{}, err
	}
	sums, _ := h.Summaries()
	for _, s := range sums {
		if s.Role == "inbox" {
			return s, nil
		}
	}
	return store.FolderSummary{}, nil
}

// keep stores the Inbox mark of the device's last look and, when a notification went, the count it said.
func (r *apnsRelay) keep(mb store.Mailbox, id string, count *int, mark apnsMark) {
	r.fileMu.Lock()
	defer r.fileMu.Unlock()
	f, err := r.load(mb)
	if err != nil {
		return
	}
	i := slices.IndexFunc(f.Devices, func(d apnsDevice) bool { return d.ID == id })
	if i < 0 {
		return
	}
	if count != nil {
		f.Devices[i].Badge = count
	}
	f.Devices[i].Inbox = &mark
	if err := r.save(mb, f); err != nil {
		r.s.log.Warn("apns badge not kept", "account", accountID(mb), "device", shortID(id), "error", err.Error())
	}
}

// allow takes one notification from the device's bucket: apnsBurst at once, then one every apnsRefill. It answers
// the wait when the bucket is empty.
func (r *apnsRelay) allow(id string) (time.Duration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	b := r.buckets[id]
	if b == nil {
		if len(r.buckets) >= 100000 {
			clear(r.buckets)
		}
		b = &apnsBucket{tokens: apnsBurst, at: now}
		r.buckets[id] = b
	}
	if gained := int(now.Sub(b.at) / apnsRefill); gained > 0 {
		b.tokens = min(apnsBurst, b.tokens+gained)
		b.at = b.at.Add(time.Duration(gained) * apnsRefill)
		if b.tokens == apnsBurst {
			b.at = now
		}
	}
	if b.tokens == 0 {
		return b.at.Add(apnsRefill).Sub(now), false
	}
	b.tokens--
	return 0, true
}

// allowRegistration counts a registration against the account's hourly limit.
func (r *apnsRelay) allowRegistration(mb store.Mailbox) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	list := slices.DeleteFunc(r.regs[mb], func(t time.Time) bool { return now.Sub(t) >= time.Hour })
	if len(list) >= maxAPNSRegsPerHour {
		r.regs[mb] = list
		return false
	}
	if len(r.regs) >= 100000 {
		clear(r.regs)
	}
	r.regs[mb] = append(list, now)
	return true
}

// ---- The routes ----

// apnsRoutes adds the relay's routes, under /push/apns/ and /push/fcm/; a platform's routes answer 404 while it is
// off (SetAPNs and SetFCM may come after Handler).
func (s *Server) apnsRoutes(mux *http.ServeMux) {
	for _, platform := range []string{platformAPNs, platformFCM} {
		off := func(w http.ResponseWriter) bool {
			if s.apns == nil || !s.apns.serves(platform) {
				s.writeJSON(w, http.StatusNotFound, map[string]any{"type": "about:blank", "status": 404})
				return true
			}
			return false
		}
		register := s.authed(func(w http.ResponseWriter, req *http.Request, acc Account) { s.apns.register(w, req, acc, platform) })
		devices, prefix := apnsDevicesPath, apnsDevicePrefix
		if platform == platformFCM {
			devices, prefix = fcmDevicesPath, fcmDevicePrefix
		}
		mux.HandleFunc("POST "+devices, func(w http.ResponseWriter, req *http.Request) {
			if !off(w) {
				register.ServeHTTP(w, req)
			}
		})
		mux.HandleFunc("GET "+prefix+"{id}/verification", func(w http.ResponseWriter, req *http.Request) {
			if !off(w) {
				s.apns.verification(w, req, platform)
			}
		})
		mux.HandleFunc("DELETE "+prefix+"{id}", func(w http.ResponseWriter, req *http.Request) {
			if !off(w) {
				s.apns.unregister(w, req, platform)
			}
		})
	}
}

func (r *apnsRelay) problem(w http.ResponseWriter, status int, typ, description string) {
	w.Header().Set("Cache-Control", "no-store")
	r.s.writeJSON(w, status, map[string]string{"type": typ, "description": description})
}

// register is POST /push/apns/devices and POST /push/fcm/devices.
func (r *apnsRelay) register(w http.ResponseWriter, req *http.Request, acc Account, platform string) {
	var in struct {
		Token          string `json:"token"`
		Environment    string `json:"environment"`
		DeviceClientID string `json:"deviceClientId"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxAPNSBody))
	if err := dec.Decode(&in); err != nil {
		fields := "token, environment and deviceClientId"
		if platform == platformFCM {
			fields = "token and deviceClientId"
		}
		r.problem(w, http.StatusBadRequest, "invalidArguments", "The body is not a JSON object with "+fields+".")
		return
	}
	if platform == platformFCM {
		in.Environment = "" // FCM has none; the token is opaque and kept as sent
		if !fcm.ValidToken(in.Token) {
			r.problem(w, http.StatusBadRequest, "invalidToken", "The token is not an FCM registration token of 1 to 512 letters, digits, '_', ':' and '-'.")
			return
		}
	} else {
		in.Token = strings.ToLower(in.Token)
		switch {
		case !apns.ValidToken(in.Token):
			r.problem(w, http.StatusBadRequest, "invalidToken", "The token is not an APNs device token in hex of at most 200 characters.")
			return
		case in.Environment != apns.Production && in.Environment != apns.Sandbox:
			r.problem(w, http.StatusBadRequest, "invalidEnvironment", "The environment is not production or sandbox.")
			return
		case in.Environment == apns.Sandbox && !r.sandbox:
			r.problem(w, http.StatusBadRequest, "invalidEnvironment", "This server sends to the production APNs only.")
			return
		}
	}
	switch {
	case in.DeviceClientID == "" || len(in.DeviceClientID) > maxDeviceClientID || printable(in.DeviceClientID, maxDeviceClientID) != in.DeviceClientID:
		r.problem(w, http.StatusBadRequest, "invalidDeviceClientId", "The deviceClientId is empty, too long or not plain text.")
		return
	}
	base, ok := r.s.baseURL(req)
	if !ok {
		r.problem(w, http.StatusBadRequest, "invalidArguments", "The request names no host.")
		return
	}
	if !r.allowRegistration(acc.Mailbox) {
		r.problem(w, http.StatusTooManyRequests, "rateLimit", "Too many registrations for this account in the last hour.")
		return
	}
	r.ensureIndex()
	mb := acc.Mailbox
	secret := randomToken(32)
	r.fileMu.Lock()
	f, err := r.load(mb)
	if err != nil {
		r.fileMu.Unlock()
		r.problem(w, http.StatusServiceUnavailable, "serverFail", "The device could not be kept; try again later.")
		return
	}
	status := http.StatusOK
	i := slices.IndexFunc(f.Devices, func(d apnsDevice) bool { return d.DeviceClientID == in.DeviceClientID && d.Platform == platform })
	if i < 0 {
		same := 0 // records of this token under another install id, replaced below
		for _, d := range f.Devices {
			if d.Token == in.Token && d.Platform == platform {
				same++
			}
		}
		if len(f.Devices)-same >= maxAPNSDevices {
			r.fileMu.Unlock()
			r.problem(w, http.StatusConflict, "tooManyDevices", "This account has the most devices it may have; remove one first.")
			return
		}
		f.Devices = append(f.Devices, apnsDevice{ID: randomToken(16), Platform: platform, DeviceClientID: in.DeviceClientID, Created: r.clock()})
		i = len(f.Devices) - 1
		status = http.StatusCreated
	}
	if f.Devices[i].Token != in.Token {
		f.Devices[i].Badge, f.Devices[i].Inbox = nil, nil // a new token is a new badge on the phone
	}
	f.Devices[i].Token, f.Devices[i].Environment, f.Devices[i].Secret = in.Token, in.Environment, secretHash(secret)
	dev := f.Devices[i]
	// The same token under another install id of this account is the same phone: one record, one notification.
	var replaced []string
	f.Devices = slices.DeleteFunc(f.Devices, func(d apnsDevice) bool {
		if d.ID != dev.ID && d.Token == dev.Token && d.Platform == dev.Platform {
			replaced = append(replaced, d.ID)
			return true
		}
		return false
	})
	err = r.save(mb, f)
	r.fileMu.Unlock()
	if err != nil {
		r.problem(w, http.StatusServiceUnavailable, "serverFail", "The device could not be kept; try again later.")
		return
	}
	r.mu.Lock()
	r.index[dev.ID] = mb
	for _, id := range replaced {
		delete(r.index, id)
		delete(r.codes, id)
		delete(r.buckets, id)
	}
	r.mu.Unlock()
	for _, id := range replaced {
		r.dropSubscriptions(mb, id, "replaced")
		r.s.log.Info(platformName(platform)+" device removed", "account", accountID(mb), "device", shortID(id), "reason", "replaced")
	}
	if platform == platformFCM {
		r.s.log.Info("fcm device registered", "account", accountID(mb), "tenant", acc.Tenant, "device", shortID(dev.ID), "new", status == http.StatusCreated)
	} else {
		r.s.log.Info("apns device registered", "account", accountID(mb), "tenant", acc.Tenant, "device", shortID(dev.ID), "environment", dev.Environment, "new", status == http.StatusCreated)
	}
	w.Header().Set("Cache-Control", "no-store")
	r.s.writeJSON(w, status, map[string]string{"deviceId": dev.ID, "deviceSecret": secret, "url": base + devicePrefix(platform) + dev.ID})
}

// deviceAuthed checks the device secret of a request to /push/apns/d/<id> or /push/fcm/d/<id>. found is false for
// an unknown device and for a device of the other platform; ok is false when the request was answered.
func (r *apnsRelay) deviceAuthed(w http.ResponseWriter, req *http.Request, platform string) (mb store.Mailbox, id string, found, ok bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !r.s.secure(req) {
		r.problem(w, http.StatusForbidden, "forbidden", "The relay is served over https only.")
		return mb, "", false, false
	}
	id = req.PathValue("id")
	auth := req.Header.Get("Authorization")
	secret, hasBearer := strings.CutPrefix(auth, "Bearer ")
	if !hasBearer || len(secret) != apnsDeviceSecretLen || !validDeviceID(id) {
		r.problem(w, http.StatusUnauthorized, "unauthorized", "Send the device secret as a bearer token.")
		return mb, id, false, false
	}
	mb, dev, err := r.device(id)
	if errors.Is(err, errNoDevice) || err == nil && dev.Platform != platform {
		return mb, id, false, true
	}
	if err != nil {
		r.problem(w, http.StatusServiceUnavailable, "serverFail", "Try again later.")
		return mb, id, false, false
	}
	want := secretHash(secret)
	if subtle.ConstantTimeCompare([]byte(want), []byte(dev.Secret)) != 1 {
		r.problem(w, http.StatusUnauthorized, "unauthorized", "The device secret does not match.")
		return mb, id, true, false
	}
	return mb, id, true, true
}

// verification is GET /push/{apns,fcm}/d/<id>/verification: the code the server sent, once.
func (r *apnsRelay) verification(w http.ResponseWriter, req *http.Request, platform string) {
	_, id, found, ok := r.deviceAuthed(w, req, platform)
	if !ok {
		return
	}
	if !found {
		r.problem(w, http.StatusNotFound, "notFound", "No such device.")
		return
	}
	r.mu.Lock()
	c, has := r.codes[id]
	if has {
		delete(r.codes, id)
	}
	r.mu.Unlock()
	if !has || r.clock().Sub(c.at) > apnsCodeLife {
		r.problem(w, http.StatusNotFound, "notYet", "No verification code has come for this device yet.")
		return
	}
	r.s.writeJSON(w, http.StatusOK, map[string]string{"pushSubscriptionId": c.subscription, "verificationCode": c.code})
}

// unregister is DELETE /push/{apns,fcm}/d/<id>: the device and its subscriptions go. 204 also for a device that is
// gone already.
func (r *apnsRelay) unregister(w http.ResponseWriter, req *http.Request, platform string) {
	mb, id, found, ok := r.deviceAuthed(w, req, platform)
	if !ok {
		return
	}
	if found {
		if err := r.remove(mb, id, "signed out"); err != nil {
			r.problem(w, http.StatusServiceUnavailable, "serverFail", "Try again later.")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
