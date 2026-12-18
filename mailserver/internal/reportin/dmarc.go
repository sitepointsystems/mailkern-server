package reportin

import (
	"encoding/xml"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

// parseDMARC reads a DMARC aggregate report (RFC 9990; the RFC 7489 format is the same in what we read) as a stream
// of tokens: at most MaxTokens, MaxDepth deep, no DOCTYPE, no entity beyond XML's own, no processing instruction
// but the declaration, no encoding but UTF-8. Elements are known by their local names, any namespace. Of each
// record it keeps the source IP, the count, the evaluated disposition, DKIM and SPF and the header From domain.
func parseDMARC(r io.Reader) (*Report, error) {
	d := xml.NewDecoder(r)
	d.Strict = true
	d.CharsetReader = nil // a declared encoding other than UTF-8 fails
	d.Entity = nil        // only &lt; &gt; &amp; &apos; &quot; and character references

	rep := &Report{Kind: KindDMARC}
	var (
		path              []string
		text              strings.Builder
		begin, end        string
		rec               dmarcRecord
		sum               rows
		tokens            int
		sawRoot, sawMeta  bool
		sawPolicy         bool
		org, id, domain   string
		policy            string
		passed, total     uint64
		inRecord, rootEnd bool
	)
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var ref *Refusal
			if errors.As(err, &ref) {
				return nil, err
			}
			if strings.Contains(err.Error(), "CharsetReader") {
				return nil, refuse("the XML is not in UTF-8")
			}
			if !sawRoot {
				return nil, ErrNotAReport
			}
			return nil, refuse("the XML is not well formed")
		}
		if tokens++; tokens > MaxTokens {
			return nil, refuse("the XML has more than %d tokens", MaxTokens)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if rootEnd {
				return nil, refuse("the XML has more than one root element")
			}
			name := t.Name.Local
			if len(path) == 0 {
				if name != "feedback" {
					return nil, ErrNotAReport
				}
				sawRoot = true
			}
			path = append(path, name)
			if len(path) > MaxDepth {
				return nil, refuse("the XML is nested deeper than %d", MaxDepth)
			}
			text.Reset()
			if len(path) == 2 && name == "record" {
				if rep.Records++; rep.Records > MaxRecords {
					return nil, refuse("the report has more than %d records", MaxRecords)
				}
				rec, inRecord = dmarcRecord{}, true
			}
		case xml.CharData:
			if len(path) > 0 && wanted(path) {
				if text.Len()+len(t) > MaxValueBytes {
					return nil, refuse("a value is longer than %d bytes", MaxValueBytes)
				}
				text.Write(t)
			}
		case xml.EndElement:
			v := strings.TrimSpace(text.String())
			text.Reset()
			switch strings.Join(path, "/") {
			case "feedback/report_metadata":
				sawMeta = true
			case "feedback/report_metadata/org_name":
				org = v
			case "feedback/report_metadata/report_id":
				id = v
			case "feedback/report_metadata/date_range/begin":
				begin = v
			case "feedback/report_metadata/date_range/end":
				end = v
			case "feedback/policy_published":
				sawPolicy = true
			case "feedback/policy_published/domain":
				domain = v
			case "feedback/policy_published/p":
				policy = v
			case "feedback/record/row/source_ip":
				rec.ip = v
			case "feedback/record/row/count":
				rec.count = v
			case "feedback/record/row/policy_evaluated/disposition":
				rec.disposition = v
			case "feedback/record/row/policy_evaluated/dkim":
				rec.dkim = v
			case "feedback/record/row/policy_evaluated/spf":
				rec.spf = v
			case "feedback/record/identifiers/header_from":
				rec.headerFrom = v
			case "feedback/record":
				if inRecord {
					row, n, ok := rec.row()
					if !ok {
						rep.Skipped++
					} else {
						if total += n; total > maxTotal {
							return nil, refuse("the report counts more than %d messages", uint64(maxTotal))
						}
						if row.DKIM == "pass" || row.SPF == "pass" {
							passed += n
						}
						sum.add(row, n)
					}
					inRecord = false
				}
			}
			path = path[:len(path)-1]
			if len(path) == 0 {
				rootEnd = true
			}
		case xml.Directive:
			return nil, refuse("the XML has a DOCTYPE or another directive")
		case xml.ProcInst:
			if t.Target != "xml" || tokens != 1 {
				return nil, refuse("the XML has a processing instruction")
			}
		case xml.Comment:
		}
	}
	if !sawRoot || !rootEnd {
		return nil, ErrNotAReport
	}
	if !sawMeta || !sawPolicy {
		return nil, refuse("the report has no report_metadata or policy_published")
	}
	var ok bool
	if rep.Org, ok = cleanText(org); !ok {
		return nil, refuse("the org_name is missing or not printable")
	}
	if rep.ReportID, ok = cleanText(id); !ok {
		return nil, refuse("the report_id is missing or not printable")
	}
	if rep.Domain, ok = domainName(domain); !ok {
		return nil, refuse("the policy domain is not a domain name")
	}
	var err1, err2 error
	rep.Begin, err1 = unixTime(begin)
	rep.End, err2 = unixTime(end)
	if err1 != nil || err2 != nil {
		return nil, refuse("the date range is not in seconds")
	}
	if err := span(rep.Begin, rep.End); err != nil {
		return nil, err
	}
	rep.Policy = word(policy)
	rep.Messages, rep.Passed, rep.Failed = total, passed, total-passed
	rep.Rows, rep.RowsDropped = sum.done()
	return rep, nil
}

// wanted: the elements whose text is read; all other text is skipped unread.
func wanted(path []string) bool {
	switch path[len(path)-1] {
	case "org_name", "report_id", "begin", "end", "domain", "p", "source_ip", "count", "disposition", "dkim", "spf", "header_from":
		return true
	}
	return false
}

type dmarcRecord struct {
	ip, count, disposition, dkim, spf, headerFrom string
}

// row: the record as a summary row and its count, or false when its IP or count is out of form. A header From that
// is not a domain name is left empty rather than refusing the record.
func (r dmarcRecord) row() (Row, uint64, bool) {
	ip, ok := ipAddr(r.ip)
	if !ok {
		return Row{}, 0, false
	}
	n, err := strconv.ParseUint(r.count, 10, 64)
	if err != nil || n > MaxCount {
		return Row{}, 0, false
	}
	from, _ := domainName(r.headerFrom)
	return Row{SourceIP: ip, Disposition: word(r.disposition), DKIM: word(r.dkim), SPF: word(r.spf), HeaderFrom: from}, n, true
}

func unixTime(s string) (time.Time, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || n > 1<<40 {
		return time.Time{}, errors.New("not a time")
	}
	return time.Unix(n, 0).UTC(), nil
}
