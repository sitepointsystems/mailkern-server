// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// The request log (#2483): one line for each request of a signed-in device, so "the phone hangs" or "the mail is
// empty" can be read from the log. It says which command, how it ended, how long it took and how much went each way.
// It never holds an address, a password, a subject, a name, a folder or anything else of the mail: only numbers, ids
// of the store and the protocol's own words.
//
//	duration_ms   with the time a Ping or a Sync with Wait was held
//	statuses      the ActiveSync statuses in the answer, each once: "Ping:2", "Collection:1", "Fetch:6"
//	items, more   items sent, and whether the device was told there are more
//	classes       of a Sync: the classes of the collections it names, each once: "calendar,mail"
//	received      of a Sync: what the device sent, by class and operation: "calendar:Change=1"
//	sent          of a Sync: what it was sent, the same way: "calendar:Add=1"
//	meetings      of a Sync: MeetingStatus/ResponseType/ResponseRequested of the meetings sent, each once: "3/5/1"
//	collections   of a Sync: what it asked for and got, for each collection (collFacts, #2620)
//	ping          why a Ping ended (pingEnd), and heartbeat the seconds it asked for
//	state_bytes   of a Sync or Ping: the size of the mailbox's device state
//	body_forms    the bodies sent, by type, form and whether they were cut: "4:opaque=1,2:text:cut=3"
//	bodies        message, contact and event bodies sent; empty_bodies those that show nothing
//	cut           the answer did not reach the device whole: it went away, or was too slow

// An answer has answerTime to reach the device, and a second more for each answerRate bytes, at most maxAnswerTime.
// The listener's own write timeout of a minute runs from the request, so a held Sync or a large attachment on a slow
// line was cut in the middle and asked for again without end.
const (
	answerTime    = time.Minute
	answerRate    = 16 << 10
	maxAnswerTime = 15 * time.Minute
)

func timeToAnswer(size int) time.Duration {
	return min(answerTime+time.Duration(size/answerRate)*time.Second, maxAnswerTime)
}

// countingWriter remembers what was answered.
type countingWriter struct {
	http.ResponseWriter
	status, bytes int
	failed        bool
}

func (w *countingWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *countingWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	w.failed = w.failed || err != nil
	return n, err
}

// Unwrap lets http.ResponseController reach the connection.
func (w *countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// maxStatuses bounds the statuses of one line.
const maxStatuses = 12

// answerFacts are the numbers of an answer.
type answerFacts struct {
	statuses             []string
	items, bodies, empty int
	more                 bool
	forms                opCounts
}

func (f *answerFacts) read(n *Node) {
	if n == nil {
		return
	}
	_, name, _ := strings.Cut(n.Name, ":")
	switch n.Name {
	case "AirSync:Add", "AirSync:Change", "AirSync:Delete", "AirSync:SoftDelete", "AirSync:Fetch", "ItemOperations:Fetch":
		f.items++
	case "Search:Result", "Find:Result":
		if len(n.Children) > 0 {
			f.items++
		}
	case "AirSync:MoreAvailable":
		f.more = true
	case "AirSyncBase:Body":
		f.bodies++
		f.forms.count(bodyForm(n))
		if d := n.Child("AirSyncBase:Data"); d == nil || len(d.Opaque) == 0 && (strings.TrimSpace(d.Text) == "" || d.Text == plainToHTML("")) {
			f.empty++
		}
		return
	}
	for _, c := range n.Children {
		if strings.HasSuffix(c.Name, ":Status") {
			if s := name + ":" + c.Text; len(f.statuses) < maxStatuses && !slices.Contains(f.statuses, s) {
				f.statuses = append(f.statuses, s)
			}
			continue
		}
		f.read(c)
	}
}

// syncFacts are what a Sync was about (#2551): without the class, a meeting answered on a phone could not be told from
// any other Sync of the same size. Only this package's own words and numbers go in, nothing a device made up.
type syncFacts struct {
	classes, meetings []string
	received, sent    opCounts
	collections       []collFacts
	ping              pingEnd
	heartbeat         int
	state             int // bytes
}

// collFacts are one collection of a Sync (#2620): what the phone asked for, what was stored of it and what was used.
// Numbers and fixed words only.
type collFacts struct {
	id     string // the device's id of the folder, not logged
	Type   int    `json:"folder_type"` // FolderHierarchy Type: 2 the Inbox, 8 the calendar; 0 a folder the device does not have
	KeyIn  uint64 `json:"key_in"`
	KeyOut uint64 `json:"key_out"`
	// Asked is the FilterType the request named; "no options", "no filter" (Options without a FilterType), "not valid"
	// or "repeat" (an empty or partial Sync, which names nothing).
	Asked     string `json:"filter_asked"`
	Stored    int    `json:"filter_stored"`
	Used      int    `json:"filter_used"` // with the mail window's cap
	Body      string `json:"body_asked"`  // type:truncation of each BodyPreference of the request
	BodyKept  string `json:"body_stored"` // the same of the stored options
	MIME      int    `json:"mime"`        // MIMESupport, stored
	Window    int    `json:"window"`      // WindowSize, as it was used
	FetchOnly bool   `json:"fetch_only"`
	Known     int    `json:"known"` // the messages, contacts or events the phone has after the answer
}

// maxCollFacts bounds the collections of one line.
const maxCollFacts = 20

// Why a Ping ended.
type pingEnd string

const (
	pingEndWaiting   pingEnd = "changes waiting" // they were there when it came
	pingEndChanges   pingEnd = "changes"
	pingEndHeartbeat pingEnd = "heartbeat"
	pingEndNewer     pingEnd = "newer ping"
	pingEndRemoved   pingEnd = "device removed"
	pingEndGone      pingEnd = "phone gone"
	pingEndStopping  pingEnd = "stopping" // mk-mail shuts down
	pingEndRefused   pingEnd = "refused"  // not held: its status says why
)

// pinged notes why a Ping ended.
func (r request) pinged(why pingEnd) {
	if r.sync != nil {
		r.sync.ping = why
	}
}

// stateSize notes the size of the device state a request used.
func (r request) stateSize(n int) {
	if r.sync != nil {
		r.sync.state = n
	}
}

// bodyForm is a body's type, whether it went as text or opaque, and whether it was cut.
func bodyForm(n *Node) string {
	form := "none"
	if d := n.Child("AirSyncBase:Data"); d != nil {
		if form = "text"; len(d.Opaque) > 0 {
			form = "opaque"
		}
	}
	s := n.ChildText("AirSyncBase:Type") + ":" + form
	if n.ChildText("AirSyncBase:Truncated") == "1" {
		s += ":cut"
	}
	return s
}

// bodyPrefs writes body preferences as type:truncation, "4:0" for a whole MIME message.
func bodyPrefs(list []bodyPref) string {
	parts := make([]string, 0, len(list))
	for _, p := range list {
		parts = append(parts, strconv.Itoa(p.Type)+":"+strconv.FormatInt(p.Truncation, 10))
	}
	return strings.Join(parts, ",")
}

// askedFilter is the FilterType of a request's Collection in the words of collFacts.Asked.
func askedFilter(c *Node, opts *syncOptions) string {
	if opts == nil {
		return "no options"
	}
	for _, o := range c.Children {
		if o.Name == "AirSync:Options" && o.ChildText("AirSync:Class") != "SMS" {
			f := o.Child("AirSync:FilterType")
			if f == nil {
				return "no filter"
			}
			if n, err := strconv.Atoi(f.Text); err == nil && n >= 0 && n <= 8 {
				return strconv.Itoa(n)
			}
		}
	}
	return "not valid"
}

// noteCollection adds what one collection asked for and got. A held Sync comes here again: only its answer is new.
func (h *Handler) noteCollection(f *syncFacts, coll mailColl, folder int, cr *collReq, cs *collState, answer *Node) {
	out, _ := parseSyncKey(answer.ChildText("AirSync:SyncKey"))
	known := 0
	if cs != nil {
		known = len(cs.Items)
		if set, err := parseUIDSet(cs.Known); err == nil {
			known += len(set)
		}
	}
	for i := range f.collections {
		if f.collections[i].id == cr.id {
			f.collections[i].KeyOut, f.collections[i].Known = out, known
			return
		}
	}
	if len(f.collections) >= maxCollFacts {
		return
	}
	in, _ := parseSyncKey(cr.syncKey)
	c := collFacts{id: cr.id, Type: folder, KeyIn: in, KeyOut: out, Asked: cr.asked, Window: cr.window, FetchOnly: fetchOnly(cr.commands), Known: known}
	if opts := cr.opts; opts != nil || cr.fetch != nil {
		if opts == nil {
			opts = cr.fetch
		}
		c.Body = bodyPrefs(opts.Body)
	}
	if cs != nil {
		c.Stored, c.Used, c.MIME, c.BodyKept = cs.Opts.Filter, cs.Opts.Filter, cs.Opts.MIMESupport, bodyPrefs(cs.Opts.Body)
		if coll.mail {
			c.Used = h.mailFilter(coll, cs.Opts.Filter)
		}
	}
	f.collections = append(f.collections, c)
}

// opCounts counts operations by "class:Operation", in the order they were first seen.
type opCounts struct {
	keys []string
	n    map[string]int
}

func (o *opCounts) add(class string, commands *Node) {
	for _, c := range commands.childrenOrNil() {
		op := "other"
		switch c.Name {
		case "AirSync:Add", "AirSync:Change", "AirSync:Delete", "AirSync:SoftDelete", "AirSync:Fetch":
			_, op, _ = strings.Cut(c.Name, ":")
		}
		o.count(class + ":" + op)
	}
}

func (o *opCounts) count(key string) {
	if o.n == nil {
		o.n = map[string]int{}
	}
	if o.n[key] == 0 {
		o.keys = append(o.keys, key)
	}
	o.n[key]++
}

func (o *opCounts) String() string {
	parts := make([]string, 0, len(o.keys))
	for _, k := range o.keys {
		parts = append(parts, k+"="+strconv.Itoa(o.n[k]))
	}
	return strings.Join(parts, ",")
}

// noteSync adds one collection of a Sync and its answer to the facts of the request.
func (h *Handler) noteSync(f *syncFacts, mh ext.Mail, d *deviceState, cr *collReq, answer *Node) {
	if f == nil {
		return
	}
	class := "unknown" // a folder the device does not have
	coll, ok := resolveColl(mh, d.Hierarchy, cr.id)
	folder := 0
	if ok {
		folder = d.Hierarchy.Sent[cr.id].Type
		if class = h.collKind(coll); class == "" {
			class = "other" // the Outbox, or a stand-in without its store
			if coll.mail {
				class = "mail"
			}
		}
	}
	h.noteCollection(f, coll, folder, cr, d.Mail[coll.key], answer)
	if !slices.Contains(f.classes, class) {
		f.classes = append(f.classes, class)
	}
	f.received.add(class, cr.commands)
	f.sent.add(class, answer.Child("AirSync:Commands"))
	if class != pimCalendar {
		return
	}
	for _, part := range []string{"AirSync:Commands", "AirSync:Responses"} { // the items sent, and those fetched
		for _, c := range answer.Child(part).childrenOrNil() {
			app := c.Child("AirSync:ApplicationData")
			if st := app.ChildText("Calendar:MeetingStatus"); st != "" && st != "0" {
				m := st + "/" + app.ChildText("Calendar:ResponseType") + "/" + app.ChildText("Calendar:ResponseRequested")
				if len(f.meetings) < maxStatuses && !slices.Contains(f.meetings, m) {
					f.meetings = append(f.meetings, m)
				}
			}
		}
	}
}

// logRequest writes the line. req is empty for a request that could not be read.
func (h *Handler) logRequest(acc Account, req request, in int, out *Node, w *countingWriter, took time.Duration) {
	var f answerFacts
	f.read(out)
	s := req.sync
	if s == nil {
		s = &syncFacts{}
	}
	device := req.DeviceID // enough of it to tell the phones of one mailbox apart
	if len(device) > 6 {
		device = device[len(device)-6:]
	}
	level := h.log.Info
	if w.failed || w.status >= 500 && !(w.status == http.StatusServiceUnavailable && h.stopping()) {
		level = h.log.Warn
	}
	level("activesync request", "tenant", acc.Tenant, "mailbox", acc.Mailbox.ID, "device", device, "device_type", req.DeviceType,
		"version", req.Version, "command", req.Cmd, "http_status", w.status, "statuses", strings.Join(f.statuses, ","),
		"duration_ms", took.Milliseconds(), "bytes_in", in, "bytes_out", w.bytes, "items", f.items, "more", f.more,
		"classes", strings.Join(s.classes, ","), "received", s.received.String(), "sent", s.sent.String(), "meetings", strings.Join(s.meetings, ","),
		"collections", s.collections, "ping", string(s.ping), "heartbeat", s.heartbeat, "state_bytes", s.state,
		"body_forms", f.forms.String(), "bodies", f.bodies, "empty_bodies", f.empty, "cut", w.failed)
}

// logRefused writes a line for each item of the device's that a Sync refused (#2486): the kind of item, what the
// device wanted and the status it got. The phone keeps such an item for itself, so this is where it can be seen.
func (h *Handler) logRefused(acc Account, coll mailColl, answer *Node) {
	kind := h.collKind(coll)
	if kind == "" {
		kind = "mail"
	}
	for _, r := range answer.Child("AirSync:Responses").childrenOrNil() {
		if s := r.ChildText("AirSync:Status"); s != "" && s != syncOK {
			_, command, _ := strings.Cut(r.Name, ":")
			h.log.Info("activesync item refused", "tenant", acc.Tenant, "mailbox", acc.Mailbox.ID, "kind", kind, "command", command, "status", s)
		}
	}
}
