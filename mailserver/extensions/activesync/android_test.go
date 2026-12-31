// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Android's Exchange clients (work item #783), as recorded exchanges.
//
// The AOSP walk is rebuilt from the AOSP Exchange client's source (platform/packages/apps/Exchange, the code the
// Gmail app's Exchange account grew from), read on 2026-12-11: its query (DeviceType "Android", a DeviceId of
// "androidc" and digits, User as the login typed), the login with an empty domain ("\user", as Android's
// "Domain\Username" field fills it), X-MS-PolicyKey "0" before Provision, protocol 14.1 (its highest), the device
// information inside Provision (14.1), its policy parser's rules (ProvisionParser), its first Sync of a folder with no
// options, then DeletesAsMoves, GetChanges, a window of 10 and HTML bodies cut at 200,000 bytes (EasSyncMail), its
// Ping heartbeat of 8 to 28 minutes (EasPing), attachments by ItemOperations (EasLoadAttachment), and SendMail,
// SmartReply and SmartForward with a ClientId of "SendMail-" and nanoseconds, the MIME as opaque data, and the
// quoted text cut off (EasOutboxSync, Rfc822Output). The Samsung walk follows the same protocol at 16.1 with the
// device information Samsung Email sends; Samsung's client is not open source, so its details (DeviceType, the
// Supported list) are the protocol's, not read from its code. Neither is a capture from a phone: the device checks
// are in docs/ACTIVESYNC.md (in this folder, "Android").

const (
	aospDeviceID    = "androidc1234567890"
	samsungDeviceID = "SEC1F2E3D4C5B6A7"
)

// androidDevice is a phone speaking as an Android client does.
type androidDevice struct {
	t                      *testing.T
	h                      *Handler
	id, typ, user, version string
	key                    string            // the final policy key, "" before Provision
	ids                    map[string]string // "type:N" and folder name to collection id
}

func (d *androidDevice) query(cmd string) string {
	return "Cmd=" + cmd + "&User=" + url.QueryEscape(d.user) + "&DeviceId=" + d.id + "&DeviceType=" + d.typ
}

func (d *androidDevice) post(cmd string, body *Node) (*httptest.ResponseRecorder, *Node) {
	d.t.Helper()
	key := d.key
	if key == "" {
		key = "0" // AOSP sends a zero key until it has one
	}
	return do(d.t, d.h, call{query: d.query(cmd), user: d.user, pass: testPW, version: d.version, policyKey: key, body: body})
}

// provision runs both steps as AOSP does: the device information with the request for the policy (14.1 and
// later), then the acknowledgement. It returns the policy document.
func (d *androidDevice) provision(info *Node) *Node {
	d.t.Helper()
	_, out := d.post("Provision", E("Provision:Provision", E("Settings:DeviceInformation", info),
		E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", policyType)))))
	if out.ChildText("Provision:Status") != "1" || out.Child("Settings:DeviceInformation").ChildText("Settings:Status") != "1" {
		d.t.Fatalf("provision: %+v", out)
	}
	policy := out.Child("Provision:Policies").Child("Provision:Policy")
	doc := policy.Child("Provision:Data").Child("Provision:EASProvisionDoc")
	temp := policy.ChildText("Provision:PolicyKey")
	_, out = d.post("Provision", E("Provision:Provision", E("Provision:Policies", E("Provision:Policy",
		T("Provision:PolicyType", policyType), T("Provision:PolicyKey", temp), T("Provision:Status", "1")))))
	d.key = out.Child("Provision:Policies").Child("Provision:Policy").ChildText("Provision:PolicyKey")
	if doc == nil || d.key == "" {
		d.t.Fatalf("provision: %+v", out)
	}
	return doc
}

func (d *androidDevice) folderSync() []seen {
	d.t.Helper()
	_, out := d.post("FolderSync", E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", "0")))
	if out.ChildText("FolderHierarchy:Status") != "1" {
		d.t.Fatalf("FolderSync: %+v", out)
	}
	all := adds(out, "Add")
	d.ids = map[string]string{}
	for _, e := range all {
		d.ids["type:"+e.typ] = e.id
		d.ids[e.name] = e.id
	}
	return all
}

func (d *androidDevice) sync(coll *Node) *Node {
	d.t.Helper()
	_, out := d.post("Sync", E("AirSync:Sync", E("AirSync:Collections", coll)))
	got := out.Child("AirSync:Collections").Child("AirSync:Collection")
	if got == nil || got.ChildText("AirSync:Status") != syncOK {
		d.t.Fatalf("Sync: %+v", out)
	}
	return got
}

// aospRefuses lists what the AOSP Exchange client's ProvisionParser (parseProvisionDocWbxml) would not accept in a
// policy: anything there makes it ask the person to accept security rules it cannot apply, or refuse the account.
func aospRefuses(doc *Node) []string {
	var bad []string
	v := func(k string) string { return doc.ChildText("Provision:" + k) }
	for _, k := range []string{"AllowStorageCard", "AllowUnsignedApplications", "AllowUnsignedInstallationPackages", "AllowWiFi",
		"AllowTextMessaging", "AllowPOPIMAPEmail", "AllowIrDA", "AllowHTMLEmail", "AllowBrowser", "AllowConsumerEmail", "AllowInternetSharing"} {
		if v(k) == "0" {
			bad = append(bad, k)
		}
	}
	if v("AllowBluetooth") != "2" {
		bad = append(bad, "AllowBluetooth")
	}
	for _, k := range []string{"DevicePasswordEnabled", "RequireDeviceEncryption", "RequireStorageCardEncryption", "RequireSignedSMIMEMessages",
		"RequireEncryptedSMIMEMessages", "RequireSignedSMIMEAlgorithm", "RequireEncryptionSMIMEAlgorithm", "RequireManualSyncWhenRoaming"} {
		if v(k) == "1" {
			bad = append(bad, k)
		}
	}
	if v("AttachmentsEnabled") != "1" {
		bad = append(bad, "AttachmentsEnabled")
	}
	for _, k := range []string{"MaxEmailBodyTruncationSize", "MaxEmailHTMLBodyTruncationSize"} {
		if v(k) != "-1" {
			bad = append(bad, k)
		}
	}
	for _, k := range []string{"ApprovedApplicationList", "UnapprovedInROMApplicationList"} {
		if len(doc.Child("Provision:"+k).childrenOrNil()) > 0 {
			bad = append(bad, k)
		}
	}
	// getValueInt: an empty value is 0, anything else must be a number
	num := regexp.MustCompile(`^-?[0-9]*$`)
	for _, c := range doc.childrenOrNil() {
		if !num.MatchString(c.Text) {
			bad = append(bad, c.Name+" is not a number")
		}
	}
	return bad
}

// sentTexts is the text and HTML a message sent carries, decoded.
func sentTexts(t *testing.T, msg []byte) (plainText, htmlText string) {
	t.Helper()
	parsed, err := mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits())
	if err != nil {
		t.Fatalf("the message sent does not parse: %v\n%s", err, msg)
	}
	mm := &mailMsg{ra: bytes.NewReader(msg), msg: parsed, textIdx: -1, htmlIdx: -1}
	mm.walk()
	plainText, _ = mm.text(mm.textIdx, maxTextRead)
	htmlText, _ = mm.text(mm.htmlIdx, maxTextRead)
	return plainText, htmlText
}

// aospText is a message as AOSP's Rfc822Output writes one with no attachments: the fixed headers, Bcc included
// (ActiveSync must get it), and the text in base64.
func aospText(subject, to, text string) string {
	return "Date: Fri, 11 Dec 2026 10:15:00 +0100\r\nSubject: " + subject + "\r\nMessage-ID: <" + strings.ReplaceAll(subject, " ", ".") + ".1@android.example>\r\n" +
		"From: phone@mail.example.com\r\nTo: " + to + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(text)) + "\r\n"
}

func aospCompose(cmd, clientID string, source *Node, mime string) *Node {
	n := E("ComposeMail:"+cmd, T("ComposeMail:ClientId", clientID), E("ComposeMail:SaveInSentItems"))
	if source != nil {
		n.Children = append(n.Children, source)
	}
	n.Children = append(n.Children, &Node{Name: "ComposeMail:Mime", Opaque: []byte(mime)})
	return n
}

// TestAndroidAOSPExchangeWalk: the Gmail app's Exchange account, as the AOSP Exchange client sets an account up and
// uses it at 14.1, from the login with an empty domain to SmartForward.
func TestAndroidAOSPExchangeWalk(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	sub := &fakeSubmitter{}
	h.SetSubmitter(sub)
	d := &androidDevice{t: t, h: h, id: aospDeviceID, typ: "Android", user: `\` + testUser, version: "14.1"}

	// OPTIONS: AOSP takes the highest version both speak, 14.1
	w, _ := do(t, h, call{method: http.MethodOptions, user: d.user, pass: testPW})
	if w.Code != http.StatusOK || !slices.Contains(strings.Split(w.Header().Get("MS-ASProtocolVersions"), ","), "14.1") {
		t.Fatalf("OPTIONS: %d %v", w.Code, w.Header())
	}
	// FolderSync with key 0 before Provision: 142, and AOSP provisions
	if _, out := d.post("FolderSync", E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", "0"))); out.ChildText("FolderHierarchy:Status") != statusDeviceNotProvisioned {
		t.Fatalf("FolderSync before Provision: %+v", out)
	}
	doc := d.provision(E("Settings:Set", T("Settings:Model", "Pixel 8"), T("Settings:IMEI", "356938035643809"), T("Settings:OS", "Android 14"),
		T("Settings:PhoneNumber", "+12025550100"), T("Settings:UserAgent", "Android/14-EAS-2.0"), T("Settings:MobileOperator", "Example Mobile (23801)")))
	if bad := aospRefuses(doc); len(bad) > 0 {
		t.Fatalf("AOSP would not accept the policy: %v", bad)
	}

	// FolderSync: every folder AOSP keeps (mail, calendar, contacts; it ignores tasks and notes)
	all := d.folderSync()
	for name, typ := range map[string]string{"INBOX": "2", "Drafts": "3", "Trash": "4", "Sent": "5", "Outbox": "6", "Calendar": "8", "Contacts": "9"} {
		if e := byName(all, name); e.typ != typ {
			t.Errorf("%s: %+v", name, e)
		}
	}

	mh, err := h.host.Mail(testAccount().Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	folders := map[string]ext.FolderInfo{}
	for _, f := range mh.Folders() {
		folders[f.Name] = f
	}
	orig, err := mh.Append(folders["INBOX"].ID, strings.NewReader(htmlMessage("Quarterly report", "q3@example.com")), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The first Sync of the Inbox has no options and no GetChanges; the next asks as EasSyncMail does.
	inbox := d.ids["INBOX"]
	got := d.sync(collection(inbox, "0"))
	key := got.ChildText("AirSync:SyncKey")
	if key == "0" || got.Child("AirSync:Commands") != nil {
		t.Fatalf("first Sync: %+v", got)
	}
	aospOptions := func() []*Node {
		return []*Node{T("AirSync:DeletesAsMoves", "1"), E("AirSync:GetChanges"), T("AirSync:WindowSize", "10"),
			E("AirSync:Options", T("AirSync:FilterType", "3"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "2"), T("AirSyncBase:TruncationSize", "200000")))}
	}
	got = d.sync(collection(inbox, key, aospOptions()...))
	key = got.ChildText("AirSync:SyncKey")
	added := commands(got, "Add")
	if len(added) != 1 || added[0].ChildText("AirSync:ServerId") != itemID(inbox, orig.UID) {
		t.Fatalf("Sync: %+v", got)
	}
	app := added[0].Child("AirSync:ApplicationData")
	body := app.Child("AirSyncBase:Body")
	if body.ChildText("AirSyncBase:Type") != "2" || !strings.Contains(body.ChildText("AirSyncBase:Data"), "<b>in</b>") || body.Child("AirSyncBase:Truncated") != nil {
		t.Fatalf("body: %+v", body)
	}
	ref := app.Child("AirSyncBase:Attachments").Child("AirSyncBase:Attachment").ChildText("AirSyncBase:FileReference")
	if ref == "" {
		t.Fatalf("attachments: %+v", app)
	}

	// The attachment, by ItemOperations as AOSP fetches it at 14.0 and later.
	_, out := d.post("ItemOperations", E("ItemOperations:ItemOperations", E("ItemOperations:Fetch",
		T("ItemOperations:Store", "Mailbox"), T("AirSyncBase:FileReference", ref))))
	fetch := out.Child("ItemOperations:Response").Child("ItemOperations:Fetch")
	if out.ChildText("ItemOperations:Status") != "1" || fetch.ChildText("ItemOperations:Status") != "1" ||
		fetch.Child("ItemOperations:Properties").ChildText("ItemOperations:Data") != base64.StdEncoding.EncodeToString(pdfBytes) {
		t.Fatalf("attachment: %+v", out)
	}

	// Ping at AOSP's heartbeats (8 minutes at first, 28 at most): accepted, and mail already waiting answers at once.
	if _, err := mh.Append(folders["INBOX"].ID, strings.NewReader(plainMessage("Lunch", "Noon?")), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	for _, beat := range []int{480, 1680} {
		_, out = d.post("Ping", pingReq(beat, [2]string{inbox, "Email"}, [2]string{d.ids["type:8"], "Calendar"}, [2]string{d.ids["type:9"], "Contacts"}))
		if out.ChildText("Ping:Status") != "2" || !slices.Equal(pingIDs(out), []string{inbox}) {
			t.Fatalf("Ping %d: %+v", beat, out)
		}
	}
	got = d.sync(collection(inbox, key, aospOptions()...))
	key = got.ChildText("AirSync:SyncKey")
	if len(commands(got, "Add")) != 1 {
		t.Fatalf("Sync after the Ping: %+v", got)
	}

	// SendMail as EasOutboxSync sends it: ClientId "SendMail-<nanoseconds>", SaveInSentItems, the MIME opaque.
	if _, out := d.post("SendMail", aospCompose("SendMail", "SendMail-1765444500123456789", nil, aospText("Lunch", "dave@example.com", "Noon works.\r\n"))); out != nil {
		t.Fatalf("SendMail: %+v", out)
	}
	if text, _ := sentTexts(t, sub.msg); text != "Noon works.\r\n" || !slices.Equal(sub.rcpts, []string{"dave@example.com"}) {
		t.Fatalf("SendMail sent: %q %v", text, sub.rcpts)
	}

	// SmartReply: AOSP cuts its quoted text off and expects the server to add the original.
	src := E("ComposeMail:Source", T("ComposeMail:ItemId", itemID(inbox, orig.UID)), T("ComposeMail:FolderId", inbox))
	if _, out := d.post("SmartReply", aospCompose("SmartReply", "SendMail-1765444500223456789", src, aospText("Re: Quarterly report", "alice@example.com", "Sounds good.\r\n"))); out != nil {
		t.Fatalf("SmartReply: %+v", out)
	}
	text, _ := sentTexts(t, sub.msg)
	if !strings.HasPrefix(text, "Sounds good.\r\n") || strings.Count(text, quoteSeparator) != 1 ||
		!strings.Contains(text, "From: \"Alice Example\" <alice@example.com>\r\n") || !strings.Contains(text, "Subject: Quarterly report\r\n") ||
		!strings.Contains(text, "The numbers are in.") || !bytes.Contains(sub.msg, []byte("In-Reply-To: <q3@example.com>\r\n")) {
		t.Fatalf("SmartReply sent:\n%s", sub.msg)
	}

	// SmartForward: AOSP sends only the attachments the original does not have (none here) and no quoted text; the
	// recipient gets the original's text and its attachment.
	if _, out := d.post("SmartForward", aospCompose("SmartForward", "SendMail-1765444500323456789", src, aospText("Fwd: Quarterly report", "erin@example.com", "FYI.\r\n"))); out != nil {
		t.Fatalf("SmartForward: %+v", out)
	}
	text, _ = sentTexts(t, sub.msg)
	if !strings.HasPrefix(text, "FYI.\r\n") || strings.Count(text, quoteSeparator) != 1 || !strings.Contains(text, "The numbers are in.") ||
		!bytes.Contains(sub.msg, []byte(base64.StdEncoding.EncodeToString(pdfBytes))) {
		t.Fatalf("SmartForward sent:\n%s", sub.msg)
	}
	m, _ := mh.Messages(folders["INBOX"].ID)
	if i := slices.IndexFunc(m, func(x ext.Message) bool { return x.UID == orig.UID }); i < 0 || m[i].Flags&ext.FlagAnswered == 0 || !slices.Contains(m[i].Keywords, forwardedKeyword) {
		t.Fatalf("the original is not marked: %+v", m)
	}
	saved, _ := mh.Messages(folders["Sent"].ID)
	if len(saved) != 3 {
		t.Fatalf("Sent holds %d", len(saved))
	}

	// The device list shows the phone; the IMEI and the number stay out of it.
	devs, err := h.Devices(testAccount().Mailbox)
	if err != nil || len(devs) != 1 || devs[0].Type != "Android" || devs[0].Model != "Pixel 8" || devs[0].OS != "Android 14" || devs[0].LastSync.IsZero() {
		t.Fatalf("devices: %+v %v", devs, err)
	}
	_ = key
}

// TestSmartQuoteForms: the original is added once, in both the text and the HTML of the device's message, not when
// the device quoted it already or sent ReplaceMime, and as a part of its own under a forward with no text.
func TestSmartQuoteForms(t *testing.T) {
	c := newMailClient(t)
	sub := &fakeSubmitter{}
	c.h.SetSubmitter(sub)
	orig := c.add("INBOX", htmlMessage("Quarterly report", "q4@example.com"), time.Now(), ext.FlagSeen)
	c.drain("INBOX", c.prime("INBOX", nil))
	src := func() *Node {
		return E("ComposeMail:Source", T("ComposeMail:FolderId", c.ids["INBOX"]), T("ComposeMail:ItemId", itemID(c.ids["INBOX"], orig.UID)))
	}
	send := func(cmd, id, mime string, extra ...*Node) (string, string) {
		t.Helper()
		n := E("ComposeMail:"+cmd, T("ComposeMail:ClientId", id), src())
		n.Children = append(n.Children, extra...)
		n.Children = append(n.Children, &Node{Name: "ComposeMail:Mime", Opaque: []byte(mime)})
		if _, out := c.post(cmd, n); out != nil {
			t.Fatalf("%s %s: %+v", cmd, id, out)
		}
		return sentTexts(t, sub.msg)
	}
	head := "From: phone@mail.example.com\r\nTo: alice@example.com\r\nSubject: Re: Quarterly report\r\nMIME-Version: 1.0\r\n"

	// text and HTML (as Samsung Email and iOS write a reply): both get the original, the HTML its HTML
	text, htm := send("SmartReply", "q1", head+"Content-Type: multipart/alternative; boundary=\"alt\"\r\n\r\n"+
		"--alt\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nGreat news.\r\n"+
		"--alt\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<html><body><p>Great news.</p></body></html>\r\n--alt--\r\n")
	if !strings.HasPrefix(text, "Great news.") || strings.Count(text, quoteSeparator) != 1 || !strings.Contains(text, "The numbers are in.") {
		t.Fatalf("text: %q", text)
	}
	if !strings.HasPrefix(htm, "<html><body><p>Great news.</p>") || !strings.HasSuffix(strings.TrimSpace(htm), "</body></html>") ||
		!strings.Contains(htm, "<b>From:</b> &#34;Alice Example&#34; &lt;alice@example.com&gt;<br>") || !strings.Contains(htm, "<p>The numbers are <b>in</b>.</p>") {
		t.Fatalf("html: %q", htm)
	}

	// quoted by the device already (with quote marks and other line breaks): not twice
	text, _ = send("SmartReply", "q2", head+"Content-Type: text/plain; charset=utf-8\r\n\r\nAgreed.\r\n\r\nOn Monday Alice wrote:\r\n>   The numbers\r\n> are in.\r\n")
	if strings.Contains(text, quoteSeparator) {
		t.Fatalf("quoted twice: %q", text)
	}

	// ReplaceMime: the device's message as it is
	text, _ = send("SmartReply", "q3", head+"\r\nOnly this.\r\n", E("ComposeMail:ReplaceMime"))
	if text != "Only this.\r\n" {
		t.Fatalf("ReplaceMime: %q", text)
	}

	// a forward of a new attachment with no text: the original's text becomes the first part
	text, _ = send("SmartForward", "q4", "From: phone@mail.example.com\r\nTo: erin@example.com\r\nSubject: Fwd\r\nMIME-Version: 1.0\r\n"+
		"Content-Type: multipart/mixed; boundary=\"mx\"\r\n\r\n--mx\r\nContent-Type: image/png; name=\"a.png\"\r\nContent-Disposition: attachment; filename=\"a.png\"\r\n"+
		"Content-Transfer-Encoding: base64\r\n\r\niVBORw0KGgo=\r\n--mx--\r\n")
	if !strings.HasPrefix(text, quoteSeparator) || !strings.Contains(text, "The numbers are in.") ||
		!bytes.Contains(sub.msg, []byte("iVBORw0KGgo=")) || !bytes.Contains(sub.msg, []byte(base64.StdEncoding.EncodeToString(pdfBytes))) {
		t.Fatalf("forward without text:\n%s", sub.msg)
	}

	// a charset Mailkern does not decode is left alone
	text, _ = send("SmartReply", "q5", head+"Content-Type: text/plain; charset=x-unknown-7\r\n\r\nHello.\r\n")
	if strings.Contains(text, quoteSeparator) {
		t.Fatalf("unknown charset: %q", text)
	}
}

// TestSamsungEmailWalk: Samsung Email at 16.1: its device information, the folder list with tasks and notes, the
// contacts it keeps with a Supported list and an address in the form "Name" <address>, and Ping over mail, calendar
// and contacts.
func TestSamsungEmailWalk(t *testing.T) {
	c := newPIMClient(t)
	d := &androidDevice{t: t, h: c.h, id: samsungDeviceID, typ: "SAMSUNGSMS918B", user: testUser, version: "16.1"}
	doc := d.provision(E("Settings:Set", T("Settings:Model", "SM-S918B"), T("Settings:IMEI", "356938035643809"), T("Settings:FriendlyName", "Galaxy S23 Ultra"),
		T("Settings:OS", "Android 14"), T("Settings:OSLanguage", "English"), T("Settings:PhoneNumber", "+12025550100"),
		T("Settings:UserAgent", "SAMSUNG-SM-S918B/101.140101"), T("Settings:EnableOutboundSMS", "0"), T("Settings:MobileOperator", "Example Mobile")))
	if bad := aospRefuses(doc); len(bad) > 0 {
		t.Fatalf("the policy asks for: %v", bad)
	}
	all := d.folderSync()
	for _, typ := range []string{"2", "3", "4", "5", "6", "7", "8", "9", "10"} {
		if d.ids["type:"+typ] == "" {
			t.Errorf("no folder of type %s: %+v", typ, all)
		}
	}

	// contacts: key 0 with the fields the phone keeps, then a contact made on it
	contacts := d.ids["type:9"]
	got := d.sync(collection(contacts, "0", E("AirSync:Supported", E("Contacts:FirstName"), E("Contacts:LastName"), E("Contacts:FileAs"),
		E("Contacts:MobilePhoneNumber"), E("Contacts:Email1Address"), E("Contacts:CompanyName"))))
	key := got.ChildText("AirSync:SyncKey")
	got = d.sync(collection(contacts, key, E("AirSync:GetChanges"), T("AirSync:WindowSize", "50"),
		E("AirSync:Options", E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "1"), T("AirSyncBase:TruncationSize", "32768"))),
		E("AirSync:Commands", E("AirSync:Add", T("AirSync:ClientId", "1001"), E("AirSync:ApplicationData",
			T("Contacts:FileAs", "Example, Ann"), T("Contacts:FirstName", "Ann"), T("Contacts:LastName", "Example"),
			T("Contacts:MobilePhoneNumber", "+1 202 555 0150"), T("Contacts:Email1Address", `"Ann Example" <ann@example.com>`))))))
	resp := got.Child("AirSync:Responses").Child("AirSync:Add")
	id, ok := pimID(resp.ChildText("AirSync:ServerId"), contacts)
	if resp.ChildText("AirSync:Status") != syncOK || !ok {
		t.Fatalf("contact add: %+v", got)
	}
	card := c.readCard(id)
	if !regexp.MustCompile(`(?m)^EMAIL[^:\r\n]*:ann@example\.com\r?$`).MatchString(card) || !strings.Contains(card, "+1 202 555 0150") {
		t.Fatalf("stored card:\n%s", card)
	}
	key = got.ChildText("AirSync:SyncKey")

	// Ping over the three classes: a contact made elsewhere wakes it for the contacts folder only
	if _, err := c.cards.CreateCard(c.mb, c.defaultBook(), []byte(sampleCard)); err != nil {
		t.Fatal(err)
	}
	_, out := d.post("Ping", pingReq(1500, [2]string{d.ids["INBOX"], "Email"}, [2]string{d.ids["type:8"], "Calendar"}, [2]string{contacts, "Contacts"}))
	if out.ChildText("Ping:Status") != "2" || !slices.Equal(pingIDs(out), []string{contacts}) {
		t.Fatalf("Ping: %+v", out)
	}

	devs, err := c.h.Devices(testAccount().Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(devs, func(x Device) bool { return x.ID == strings.ToLower(samsungDeviceID) })
	if i < 0 || devs[i].Type != "SAMSUNGSMS918B" || devs[i].FriendlyName != "Galaxy S23 Ultra" || devs[i].UserAgent != "SAMSUNG-SM-S918B/101.140101" {
		t.Fatalf("devices: %+v", devs)
	}
	_ = key
}
