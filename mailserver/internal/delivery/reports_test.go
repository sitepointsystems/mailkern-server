package delivery

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/reportin"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

type offers struct {
	mu    sync.Mutex
	items []reportin.Item
	errs  []error
}

func (o *offers) Offer(it reportin.Item, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.items = append(o.items, it)
	o.errs = append(o.errs, err)
}

const reportXML = `<?xml version="1.0"?><feedback><report_metadata><org_name>receiver.example</org_name><report_id>r1</report_id>` +
	`<date_range><begin>1796601600</begin><end>1796688000</end></date_range></report_metadata>` +
	`<policy_published><domain>example.com</domain><p>none</p></policy_published>` +
	`<record><row><source_ip>192.0.2.1</source_ip><count>3</count><policy_evaluated><disposition>none</disposition><dkim>pass</dkim><spf>pass</spf></policy_evaluated></row>` +
	`<identifiers><header_from>example.com</header_from></identifiers></record></feedback>`

func reportMail(t *testing.T, xml []byte) string {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write(xml)
	_ = w.Close()
	return "From: dmarc@receiver.example\r\nTo: one@example.com\r\nSubject: Report Domain: example.com Submitter: receiver.example Report-ID: <r1>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: application/gzip; name=\"r.xml.gz\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		wrap(base64.StdEncoding.EncodeToString(b.Bytes())) + "\r\n"
}

func wrap(s string) string {
	var out []string
	for len(s) > 76 {
		out, s = append(out, s[:76]), s[76:]
	}
	return strings.Join(append(out, s), "\r\n")
}

// M6.5: a report stored into two mailboxes is read once and offered for each copy, with the copy's mailbox and
// blob; a quarantined copy and an ordinary message are not offered; a bomb is offered as its refusal.
func TestTheDeliveryReadsReports(t *testing.T) {
	e := setup(t)
	o := &offers{}
	e.agent.SetReports(o)
	e.put(t, reportMail(t, []byte(reportXML)), rcpt("one@example.com"), rcpt("two@example.com"))
	e.put(t, msg, rcpt("one@example.com"))
	e.putWith(t, reportMail(t, []byte(reportXML)), func(se *smtpd.Envelope) {
		se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 100}, Outcome: spam.Quarantine}
	}, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 3 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if len(o.items) != 2 {
		t.Fatalf("%d offers", len(o.items))
	}
	for i, mb := range [](struct{ tenant, id string }){{one.Tenant, one.ID}, {two.Tenant, two.ID}} {
		it := o.items[i]
		if o.errs[i] != nil || it.Tenant != mb.tenant || it.Mailbox != mb.id || it.Blob == "" || it.Report == nil || it.Report.Domain != "example.com" || it.Report.Messages != 3 {
			t.Fatalf("offer %d: %+v %v", i, it, o.errs[i])
		}
	}
	// both copies are in their mailboxes, as they came
	if len(e.mailbox(t, one)) != 2 || len(e.mailbox(t, two)) != 1 {
		t.Fatal("the copies are not stored")
	}

	bomb := append([]byte("<feedback>"), bytes.Repeat([]byte(" "), 2<<20)...)
	e.put(t, reportMail(t, bomb), rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	var ref *reportin.Refusal
	if len(o.errs) != 3 || !errors.As(o.errs[2], &ref) || o.items[2].Report != nil {
		t.Fatalf("%+v %v", o.items, o.errs)
	}
}
