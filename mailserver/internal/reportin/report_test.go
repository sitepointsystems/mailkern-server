package reportin

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A DMARC aggregate report as a receiver writes one, by hand, about example.com.
const dmarcXML = `<?xml version="1.0" encoding="UTF-8"?>
<feedback xmlns="urn:ietf:params:xml:ns:dmarc-2.0">
  <version>1.0</version>
  <report_metadata>
    <org_name>receiver.example</org_name>
    <email>noreply-dmarc@receiver.example</email>
    <report_id>r-2026-12-07-1</report_id>
    <date_range><begin>1796601600</begin><end>1796688000</end></date_range>
  </report_metadata>
  <policy_published><domain>Example.COM</domain><adkim>r</adkim><aspf>r</aspf><p>quarantine</p><sp>none</sp></policy_published>
  <record>
    <row><source_ip>192.0.2.10</source_ip><count>7</count>
      <policy_evaluated><disposition>none</disposition><dkim>pass</dkim><spf>fail</spf></policy_evaluated></row>
    <identifiers><header_from>example.com</header_from></identifiers>
    <auth_results><dkim><domain>example.com</domain><result>pass</result></dkim></auth_results>
  </record>
  <record>
    <row><source_ip>198.51.100.4</source_ip><count>2</count>
      <policy_evaluated><disposition>quarantine</disposition><dkim>fail</dkim><spf>fail</spf></policy_evaluated></row>
    <identifiers><header_from>example.com</header_from></identifiers>
  </record>
  <record>
    <row><source_ip>192.0.2.10</source_ip><count>3</count>
      <policy_evaluated><disposition>none</disposition><dkim>pass</dkim><spf>fail</spf></policy_evaluated></row>
    <identifiers><header_from>example.com</header_from></identifiers>
  </record>
  <record>
    <row><source_ip>not-an-ip</source_ip><count>5</count></row>
  </record>
</feedback>
`

const tlsJSON = `{
  "organization-name": "Receiver Example Inc.",
  "date-range": {"start-datetime": "2026-12-07T00:00:00Z", "end-datetime": "2026-12-07T23:59:59Z"},
  "contact-info": "smtp-tls-reporting@receiver.example",
  "report-id": "2026-12-07T00:00:00Z_example.com",
  "policies": [{
    "policy": {"policy-type": "no-policy-found", "policy-domain": "example.com"},
    "summary": {"total-successful-session-count": 40, "total-failure-session-count": 3},
    "failure-details": [
      {"result-type": "certificate-expired", "sending-mta-ip": "203.0.113.9", "receiving-mx-hostname": "mx.example.com.", "receiving-ip": "192.0.2.25", "failed-session-count": 2},
      {"result-type": "starttls-not-supported", "sending-mta-ip": "203.0.113.9", "receiving-mx-hostname": "mx.example.com", "failed-session-count": 1}
    ]
  }]
}`

func gz(t testing.TB, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func zipped(t testing.TB, files map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, data := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func refusedWith(t *testing.T, err error, part string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || !strings.Contains(r.Reason, part) {
		t.Fatalf("want a refusal with %q, got %v", part, err)
	}
}

func TestDMARCPlainGzipAndZip(t *testing.T) {
	for name, data := range map[string][]byte{
		"plain": []byte(dmarcXML),
		"gzip":  gz(t, []byte(dmarcXML)),
		"zip":   zipped(t, map[string][]byte{"receiver.example!example.com!1796601600!1796688000.xml": []byte(dmarcXML)}),
		"bom":   append([]byte{0xef, 0xbb, 0xbf}, dmarcXML...),
	} {
		t.Run(name, func(t *testing.T) {
			rep, err := Parse(data)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Kind != KindDMARC || rep.Org != "receiver.example" || rep.ReportID != "r-2026-12-07-1" || rep.Domain != "example.com" || rep.Policy != "quarantine" {
				t.Fatalf("%+v", rep)
			}
			if !rep.Begin.Equal(time.Unix(1796601600, 0)) || !rep.End.Equal(time.Unix(1796688000, 0)) {
				t.Fatalf("range %v %v", rep.Begin, rep.End)
			}
			if rep.Messages != 12 || rep.Passed != 10 || rep.Failed != 2 || rep.Records != 4 || rep.Skipped != 1 {
				t.Fatalf("counts %+v", rep)
			}
			want := []Row{
				{Count: 10, SourceIP: "192.0.2.10", Disposition: "none", DKIM: "pass", SPF: "fail", HeaderFrom: "example.com"},
				{Count: 2, SourceIP: "198.51.100.4", Disposition: "quarantine", DKIM: "fail", SPF: "fail", HeaderFrom: "example.com"},
			}
			if fmt.Sprint(rep.Rows) != fmt.Sprint(want) || rep.RowsDropped != 0 {
				t.Fatalf("rows %+v", rep.Rows)
			}
		})
	}
}

func TestTLSRPT(t *testing.T) {
	for name, data := range map[string][]byte{"plain": []byte(tlsJSON), "gzip": gz(t, []byte(tlsJSON))} {
		t.Run(name, func(t *testing.T) {
			rep, err := Parse(data)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Kind != KindTLSRPT || rep.Org != "Receiver Example Inc." || rep.Domain != "example.com" || rep.Policy != "no-policy-found" {
				t.Fatalf("%+v", rep)
			}
			if rep.Messages != 43 || rep.Passed != 40 || rep.Failed != 3 || rep.Records != 2 || len(rep.Rows) != 2 {
				t.Fatalf("%+v", rep)
			}
			if r := rep.Rows[0]; r != (Row{Count: 2, Result: "certificate-expired", SourceIP: "203.0.113.9", ReceivingMX: "mx.example.com", ReceivingIP: "192.0.2.25"}) {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestTLSRPTRefusesMixedDomains(t *testing.T) {
	two := strings.Replace(tlsJSON, `"policies": [{`, `"policies": [{"policy": {"policy-type": "sts", "policy-domain": "other.example"}, "summary": {"total-successful-session-count": 1, "total-failure-session-count": 0}}, {`, 1)
	_, err := Parse([]byte(two))
	refusedWith(t, err, "more than one domain")
}

func TestNotAReport(t *testing.T) {
	for _, data := range []string{"", "   ", "hello", `<html><body>hi</body></html>`, `{"hello": 1}`, `[1,2]`} {
		if _, err := Parse([]byte(data)); !errors.Is(err, ErrNotAReport) {
			t.Fatalf("%q: %v", data, err)
		}
	}
}

func TestXMLLimits(t *testing.T) {
	cases := map[string]struct{ xml, reason string }{
		"doctype": {`<?xml version="1.0"?><!DOCTYPE feedback [<!ENTITY a "aaaa">]><feedback>&a;</feedback>`, "DOCTYPE"},
		"entity":  {`<feedback><report_metadata><org_name>&lol;</org_name></report_metadata></feedback>`, "not well formed"},
		"deep":    {"<feedback>" + strings.Repeat("<x>", MaxDepth) + strings.Repeat("</x>", MaxDepth) + "</feedback>", "deeper"},
		"value":   {"<feedback><report_metadata><org_name>" + strings.Repeat("a", MaxValueBytes+1) + "</org_name></report_metadata></feedback>", "longer"},
		"pi":      {`<feedback><?php echo 1; ?></feedback>`, "processing instruction"},
		"latin1":  {`<?xml version="1.0" encoding="ISO-8859-1"?><feedback></feedback>`, "UTF-8"},
		"no meta": {`<feedback><policy_published><domain>example.com</domain></policy_published></feedback>`, "report_metadata"},
		"bad dom": {strings.Replace(dmarcXML, "Example.COM", "exa mple", 1), "domain"},
		"range":   {strings.Replace(dmarcXML, "<end>1796688000</end>", "<end>1796000000</end>", 1), "ends before"},
		"roots":   {"<feedback><report_metadata/></feedback><feedback/>", "more than one root"},
		"count":   {strings.Replace(dmarcXML, "<count>7</count>", "<count>18446744073709551615</count>", 1), ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rep, err := Parse([]byte(c.xml))
			if c.reason == "" {
				// a record with a count beyond MaxCount is skipped, not counted
				if err != nil || rep.Skipped != 2 || rep.Messages != 5 {
					t.Fatalf("%+v %v", rep, err)
				}
				return
			}
			refusedWith(t, err, c.reason)
		})
	}
}

func TestTooManyRecords(t *testing.T) {
	rec := "<record><row><source_ip>192.0.2.1</source_ip><count>1</count></row></record>"
	head, _, _ := strings.Cut(dmarcXML, "<record>")
	data := head + strings.Repeat(rec, MaxRecords+1) + "</feedback>"
	_, err := Parse([]byte(data)) // repeated records pack beyond the ratio: plain
	refusedWith(t, err, "records")
}

func TestRowsKeepTheLargest(t *testing.T) {
	var b strings.Builder
	head, _, _ := strings.Cut(dmarcXML, "<record>")
	b.WriteString(head)
	for i := range MaxRows + 20 {
		fmt.Fprintf(&b, "<record><row><source_ip>10.%d.%d.1</source_ip><count>%d</count></row></record>", i/256, i%256, i+1)
	}
	b.WriteString("</feedback>")
	rep, err := Parse([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != MaxRows || rep.RowsDropped != 20 || rep.Rows[0].Count != MaxRows+20 || rep.Rows[MaxRows-1].Count != 21 {
		t.Fatalf("%d rows, %d dropped, first %d, last %d", len(rep.Rows), rep.RowsDropped, rep.Rows[0].Count, rep.Rows[MaxRows-1].Count)
	}
}

func TestPackingLimits(t *testing.T) {
	// a gzip bomb: 33 MiB of zeros after the root element
	bomb := gz(t, append([]byte("<feedback>"), bytes.Repeat([]byte(" "), MaxUnpackedBytes+1)...))
	_, err := Parse(bomb)
	refusedWith(t, err, "unpacks to more")

	// the ratio: 1 MiB of spaces packs to about 1 KiB, more than 100 to 1
	spaces := gz(t, append([]byte("<feedback>"+strings.Repeat(" ", 1<<20)), "</feedback>"...))
	if len(spaces)*MaxRatio >= 1<<20 {
		t.Fatalf("the sample packs to %d bytes, not tight enough", len(spaces))
	}
	_, err = Parse(spaces)
	refusedWith(t, err, "unpacks to more")

	_, err = Parse(zipped(t, map[string][]byte{"a.xml": []byte(dmarcXML), "b.xml": []byte(dmarcXML)}))
	refusedWith(t, err, "2 entries")

	damaged := gz(t, []byte(dmarcXML))
	damaged[len(damaged)-6] ^= 0xff // the CRC-32
	_, err = Parse(damaged)
	refusedWith(t, err, "damaged")

	_, err = Parse([]byte("PK\x03\x04 not a zip"))
	refusedWith(t, err, "directory")

	big := make([]byte, MaxJSONBytes+1)
	copy(big, `{"organization-name": "x", "pad": "`)
	for i := 36; i < len(big); i++ {
		big[i] = 'a'
	}
	_, err = Parse(big)
	refusedWith(t, err, "JSON is larger")
}

func TestZipEntries(t *testing.T) {
	one := zipped(t, map[string][]byte{"r.xml": []byte(dmarcXML)})
	if n, ok := zipEntries(one); !ok || n != 1 {
		t.Fatal(n, ok)
	}
	if _, ok := zipEntries(one[:len(one)-1]); ok {
		t.Fatal("a cut archive")
	}
}

// message makes a report mail as receivers send them: multipart/mixed or multipart/report with a base64 part.
func message(subject, ctype, filename string, attachment []byte) []byte {
	enc := base64.StdEncoding.EncodeToString(attachment)
	var lines []string
	for len(enc) > 76 {
		lines, enc = append(lines, enc[:76]), enc[76:]
	}
	lines = append(lines, enc)
	return []byte("From: noreply-dmarc@receiver.example\r\nTo: dmarc@example.com\r\nSubject: " + subject + "\r\n" +
		"Date: Tue, 8 Dec 2026 10:00:00 +0000\r\nMessage-ID: <r1@receiver.example>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n--b1\r\nContent-Type: text/plain\r\n\r\nThis is a report.\r\n" +
		"--b1\r\nContent-Type: " + ctype + "; name=\"" + filename + "\"\r\nContent-Transfer-Encoding: base64\r\n" +
		"Content-Disposition: attachment; filename=\"" + filename + "\"\r\n\r\n" + strings.Join(lines, "\r\n") + "\r\n--b1--\r\n")
}

func TestReadAMessage(t *testing.T) {
	msg := message("Report Domain: example.com Submitter: receiver.example Report-ID: <r-1>", "application/gzip", "receiver.example!example.com!1!2.xml.gz", gz(t, []byte(dmarcXML)))
	r := bytes.NewReader(msg)
	if !Looks(r, int64(len(msg))) {
		t.Fatal("the subject was not seen")
	}
	rep, err := Read(r, int64(len(msg)))
	if err != nil || rep.Domain != "example.com" || rep.Messages != 12 {
		t.Fatalf("%+v %v", rep, err)
	}
	tls := message("Report Domain: example.com Submitter: receiver.example Report-ID: <t-1>", "application/tlsrpt+gzip", "r.json.gz", gz(t, []byte(tlsJSON)))
	rep, err = Read(bytes.NewReader(tls), int64(len(tls)))
	if err != nil || rep.Kind != KindTLSRPT {
		t.Fatalf("%+v %v", rep, err)
	}
	octet := message("Report Domain: example.com", "application/octet-stream", "report.zip", zipped(t, map[string][]byte{"r.xml": []byte(dmarcXML)}))
	if rep, err = Read(bytes.NewReader(octet), int64(len(octet))); err != nil || rep.Kind != KindDMARC {
		t.Fatalf("%+v %v", rep, err)
	}
	plain := message("Hello", "application/pdf", "invoice.pdf", []byte("%PDF-1.4"))
	if Looks(bytes.NewReader(plain), int64(len(plain))) {
		t.Fatal("an ordinary message looked like a report")
	}
	if _, err := Read(bytes.NewReader(plain), int64(len(plain))); !errors.Is(err, ErrNotAReport) {
		t.Fatal(err)
	}
	bomb := message("Report Domain: example.com", "application/gzip", "r.xml.gz", gz(t, append([]byte("<feedback>"), bytes.Repeat([]byte(" "), 4<<20)...)))
	_, err = Read(bytes.NewReader(bomb), int64(len(bomb)))
	refusedWith(t, err, "unpacks to more")
}

func TestLooksSeesOnlyTheHeader(t *testing.T) {
	body := []byte("Subject: hello\r\n\r\nReport Domain: example.com\r\n")
	if Looks(bytes.NewReader(body), int64(len(body))) {
		t.Fatal("the body was read as the header")
	}
	field := []byte("TLS-Report-Domain: example.com\r\nSubject: x\r\n\r\n")
	if !Looks(bytes.NewReader(field), int64(len(field))) {
		t.Fatal("the TLS-Report-Domain field was not seen")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(dmarcXML))
	f.Add(gz(f, []byte(dmarcXML)))
	f.Add(zipped(f, map[string][]byte{"r.xml": []byte(dmarcXML)}))
	f.Add([]byte(tlsJSON))
	f.Add(gz(f, []byte(tlsJSON)))
	f.Add([]byte(`<!DOCTYPE x><feedback/>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		rep, err := Parse(data)
		if err != nil {
			return
		}
		if rep.Kind != KindDMARC && rep.Kind != KindTLSRPT || rep.Org == "" || rep.ReportID == "" || rep.Domain == "" ||
			len(rep.Rows) > MaxRows || rep.Passed+rep.Failed != rep.Messages || rep.End.Before(rep.Begin) {
			t.Fatalf("%+v", rep)
		}
		if _, err := (Item{Tenant: "00000000-0000-0000-0000-000000000000", Mailbox: "00000000-0000-0000-0000-000000000000", Blob: "b", Report: rep}).Encode(); err != nil {
			t.Fatal(err)
		}
	})
}

func FuzzRead(f *testing.F) {
	f.Add(message("Report Domain: example.com", "application/gzip", "r.xml.gz", gz(f, []byte(dmarcXML))))
	f.Add(message("Report Domain: example.com", "application/tlsrpt+json", "r.json", []byte(tlsJSON)))
	f.Fuzz(func(t *testing.T, msg []byte) {
		_ = Looks(bytes.NewReader(msg), int64(len(msg)))
		if rep, err := Read(bytes.NewReader(msg), int64(len(msg))); err == nil && len(rep.Rows) > MaxRows {
			t.Fatal("too many rows")
		}
	})
}
