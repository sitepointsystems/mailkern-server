package reportin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
)

// The TLS report of RFC 8460 section 4.4, the fields we read. Others are allowed and ignored.
type wireTLSReport struct {
	Org       *string `json:"organization-name"`
	DateRange *struct {
		Start string `json:"start-datetime"`
		End   string `json:"end-datetime"`
	} `json:"date-range"`
	ReportID *string `json:"report-id"`
	Policies []struct {
		Policy struct {
			Type   string `json:"policy-type"`
			Domain string `json:"policy-domain"`
		} `json:"policy"`
		Summary struct {
			Successful *int64 `json:"total-successful-session-count"`
			Failed     *int64 `json:"total-failure-session-count"`
		} `json:"summary"`
		Failures []struct {
			Result      string `json:"result-type"`
			SendingIP   string `json:"sending-mta-ip"`
			ReceivingMX string `json:"receiving-mx-hostname"`
			ReceivingIP string `json:"receiving-ip"`
			Count       *int64 `json:"failed-session-count"`
		} `json:"failure-details"`
	} `json:"policies"`
}

// parseTLSRPT reads an SMTP TLS report: at most MaxJSONBytes of one JSON object, MaxPolicies policies about one
// domain, MaxRecords failure details. Its rows are the failure details summed by result, sending MTA and receiving
// MX and IP.
func parseTLSRPT(r io.Reader) (*Report, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxJSONBytes+1))
	if err != nil {
		var ref *Refusal
		if errors.As(err, &ref) {
			return nil, err
		}
		return nil, refuse("the report cannot be read")
	}
	if len(data) > MaxJSONBytes {
		return nil, refuse("the JSON is larger than %d bytes", MaxJSONBytes)
	}
	var w wireTLSReport
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&w); err != nil {
		return nil, ErrNotAReport
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, refuse("the JSON has data after the report")
	}
	if w.Org == nil && w.ReportID == nil && w.Policies == nil {
		return nil, ErrNotAReport
	}
	rep := &Report{Kind: KindTLSRPT}
	var ok bool
	if w.Org == nil {
		return nil, refuse("the organization-name is missing")
	}
	if rep.Org, ok = cleanText(*w.Org); !ok {
		return nil, refuse("the organization-name is missing or not printable")
	}
	if w.ReportID == nil {
		return nil, refuse("the report-id is missing")
	}
	if rep.ReportID, ok = cleanText(*w.ReportID); !ok {
		return nil, refuse("the report-id is missing or not printable")
	}
	if w.DateRange == nil {
		return nil, refuse("the date-range is missing")
	}
	var err1, err2 error
	rep.Begin, err1 = time.Parse(time.RFC3339, w.DateRange.Start)
	rep.End, err2 = time.Parse(time.RFC3339, w.DateRange.End)
	if err1 != nil || err2 != nil {
		return nil, refuse("the date-range is not in RFC 3339 form")
	}
	rep.Begin, rep.End = rep.Begin.UTC(), rep.End.UTC()
	if err := span(rep.Begin, rep.End); err != nil {
		return nil, err
	}
	if len(w.Policies) == 0 || len(w.Policies) > MaxPolicies {
		return nil, refuse("the report has no policies or more than %d", MaxPolicies)
	}
	var types []string
	var sum rows
	var ok64, failed uint64
	for _, p := range w.Policies {
		domain, good := domainName(p.Policy.Domain)
		if !good {
			return nil, refuse("a policy-domain is not a domain name")
		}
		if rep.Domain == "" {
			rep.Domain = domain
		} else if domain != rep.Domain {
			return nil, refuse("the policies are about more than one domain")
		}
		if t := word(p.Policy.Type); t != "" && !slices.Contains(types, t) {
			types = append(types, t)
		}
		s, f := p.Summary.Successful, p.Summary.Failed
		if s == nil || f == nil || *s < 0 || *f < 0 || *s > MaxCount || *f > MaxCount {
			return nil, refuse("a policy's summary is missing or out of range")
		}
		ok64 += uint64(*s)
		failed += uint64(*f)
		for _, fd := range p.Failures {
			if rep.Records++; rep.Records > MaxRecords {
				return nil, refuse("the report has more than %d failure details", MaxRecords)
			}
			if fd.Count == nil || *fd.Count < 0 || *fd.Count > MaxCount {
				rep.Skipped++
				continue
			}
			row := Row{Result: word(fd.Result)}
			if row.Result == "" {
				rep.Skipped++
				continue
			}
			row.SourceIP, _ = ipAddr(fd.SendingIP)
			row.ReceivingIP, _ = ipAddr(fd.ReceivingIP)
			row.ReceivingMX, _ = domainName(fd.ReceivingMX)
			sum.add(row, uint64(*fd.Count))
		}
	}
	if ok64+failed > maxTotal {
		return nil, refuse("the report counts more than %d sessions", uint64(maxTotal))
	}
	rep.Policy = strings.Join(types, ",")
	if len(rep.Policy) > 64 {
		rep.Policy = rep.Policy[:max(0, strings.LastIndexByte(rep.Policy[:64], ','))]
	}
	rep.Messages, rep.Passed, rep.Failed = ok64+failed, ok64, failed
	rep.Rows, rep.RowsDropped = sum.done()
	return rep, nil
}
