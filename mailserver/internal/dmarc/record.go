package dmarc

import (
	"errors"
	"strings"
)

// Policy is what a domain asks receivers to do with mail that fails DMARC.
type Policy string

// The policies, RFC 9989 section 4.7.
const (
	PolicyNone       Policy = "none"
	PolicyQuarantine Policy = "quarantine"
	PolicyReject     Policy = "reject"
)

// Limits of the record parser.
const (
	MaxRecord = 4096 // longer TXT strings are not DMARC records we read
	maxTags   = 32
)

// Record is a DMARC policy record (RFC 9989 section 4.7), with the tags this receiver uses. The reporting tags
// (rua, ruf, fo, rf, ri) are read past; pct (RFC 7489) is gone from the revision and ignored.
type Record struct {
	P      Policy // none when absent or not one of the three
	SP, NP Policy // "" when absent
	ADKIM  byte   // 'r' (default) or 's'
	ASPF   byte   // 'r' (default) or 's'
	PSD    byte   // 'y', 'n' or 'u' (default)
	// Testing is t=y: the domain is trying its policy out, and a receiver applies one step less (reject as
	// quarantine, quarantine as none).
	Testing bool
}

var errNotDMARC = errors.New("dmarc: not a DMARC record")

// IsDMARC tells whether a TXT string is meant as a DMARC record: it starts with the v=DMARC1 tag. Others at the
// same name are not DMARC records and are discarded (RFC 9989 section 4.10).
func IsDMARC(txt string) bool {
	tag, _, _ := strings.Cut(txt, ";")
	name, value, ok := strings.Cut(tag, "=")
	return ok && strings.TrimSpace(name) == "v" && strings.TrimSpace(value) == "DMARC1"
}

// ParseRecord reads a DMARC record. The v tag must come first; a tag list it cannot read (a part without "=",
// a tag twice, more than 32 tags, more than 4 KiB) is an error, and the record counts as not published. Known
// tags with a value outside their range count as absent; unknown tags are ignored (section 4.7).
func ParseRecord(txt string) (Record, error) {
	if len(txt) > MaxRecord {
		return Record{}, errors.New("dmarc: record too long")
	}
	if !IsDMARC(txt) {
		return Record{}, errNotDMARC
	}
	r := Record{P: PolicyNone, ADKIM: 'r', ASPF: 'r', PSD: 'u'}
	seen := map[string]bool{}
	parts := strings.Split(txt, ";")
	if len(parts) > maxTags+1 {
		return Record{}, errors.New("dmarc: too many tags")
	}
	for _, part := range parts {
		part = strings.Trim(part, " \t\r\n")
		if part == "" {
			continue // a trailing or doubled ";" (the first part is the v tag)
		}
		name, value, ok := strings.Cut(part, "=")
		if !ok {
			return Record{}, errors.New("dmarc: a tag without a value")
		}
		name, value = strings.ToLower(strings.Trim(name, " \t")), strings.Trim(value, " \t")
		if name == "" || seen[name] {
			return Record{}, errors.New("dmarc: an empty or repeated tag")
		}
		seen[name] = true
		switch name {
		case "p":
			if p, ok := policy(value); ok {
				r.P = p
			}
		case "sp":
			if p, ok := policy(value); ok {
				r.SP = p
			}
		case "np":
			if p, ok := policy(value); ok {
				r.NP = p
			}
		case "adkim":
			if v := strings.ToLower(value); v == "r" || v == "s" {
				r.ADKIM = v[0]
			}
		case "aspf":
			if v := strings.ToLower(value); v == "r" || v == "s" {
				r.ASPF = v[0]
			}
		case "psd":
			if v := strings.ToLower(value); v == "y" || v == "n" || v == "u" {
				r.PSD = v[0]
			}
		case "t":
			r.Testing = strings.EqualFold(value, "y")
		}
	}
	return r, nil
}

func policy(v string) (Policy, bool) {
	switch p := Policy(strings.ToLower(v)); p {
	case PolicyNone, PolicyQuarantine, PolicyReject:
		return p, true
	}
	return "", false
}
