package spool

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dkim"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spf"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// EnvelopeVersion is the version of the envelope file's format. Version 2 added the virus scan (Virus, V3). A file of
// version 1 is still read: it was written before scanning existed and is delivered as not scanned.
const (
	EnvelopeVersion       = 2
	oldestEnvelopeVersion = 1
)

// The verdicts an entry can carry (M1.11): the Inbox, the Junk folder, or the tenant's quarantine. A rejected
// message is never spooled.
const (
	VerdictAccept     = "accept"
	VerdictTag        = "tag"
	VerdictQuarantine = "quarantine"
)

// Spam is the verdict's score and the rules that fired, in tenths of a point.
type Spam struct {
	Score int       `json:"score_tenths"`
	Rules []SpamHit `json:"rules"`
}

// SpamHit is one rule that fired.
type SpamHit struct {
	Rule  string `json:"rule"`
	Score int    `json:"score_tenths"`
}

// Limits of the spam block.
const (
	maxSpamScore = 1_000_000
	maxRuleName  = 40
)

func (s *Spam) check() error {
	if s.Score < 0 || s.Score > maxSpamScore || len(s.Rules) > spam.MaxHits {
		return errors.New("envelope: bad spam score")
	}
	sum := 0
	for _, h := range s.Rules {
		if h.Rule == "" || len(h.Rule) > maxRuleName || strings.Trim(h.Rule, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" ||
			h.Score < 0 || h.Score > int(spam.GTUBEScore) {
			return errors.New("envelope: bad spam rule")
		}
		sum += h.Score
	}
	if sum > s.Score {
		return errors.New("envelope: the rules score more than the total")
	}
	return nil
}

// Limits of the envelope reader.
const (
	MaxEnvelopeBytes = 1 << 20
	maxRecipients    = 1000 // the SMTP server's ceiling per message
	maxAddress       = 254
	maxHelo          = 255
)

// Envelope is the envelope file next to each spooled message: <id>.env, JSON, written after the message and
// renamed into place last, so its presence marks a complete entry.
type Envelope struct {
	Version        int       `json:"version"`
	ID             string    `json:"id"`
	TraceID        string    `json:"trace_id"`
	SessionTraceID string    `json:"session_trace_id"`
	ReceivedAt     time.Time `json:"received_at"`
	RemoteIP       string    `json:"remote_ip"`
	Helo           string    `json:"helo"`
	TLS            bool      `json:"tls"`
	// Auth is the account that logged in to submit the message (587 or 465); empty for mail received on 25.
	Auth string `json:"auth,omitempty"`
	// MailFrom is the envelope sender, "" for the null sender.
	MailFrom   string   `json:"mail_from"`
	Recipients []string `json:"recipients"`
	Body       string   `json:"body"`
	// Size and SHA256 are of the message file.
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Verdict is where the message goes: accept, tag or quarantine (M1.11); "accept" when it was not judged.
	Verdict string `json:"verdict"`
	// Verdicts is each recipient's verdict, in the order of Recipients, when their tenants' policies give them
	// different ones (M1.11 part 2); absent when they all have Verdict. See VerdictOf.
	Verdicts []string `json:"verdicts,omitempty"`
	// Spam is the verdict's score and rules (M1.11); absent when the message was not judged.
	Spam *Spam `json:"spam,omitempty"`
	// Learned is each recipient's learning filter rule, in the order of Recipients, "" for none (M6.2): its own
	// tenant's opinion, part of its own score but not of Spam. Absent when no recipient has one. See LearnedOf.
	Learned []string `json:"learned,omitempty"`
	// Virus is the virus scan of mail received on 25 (V3); absent when it was not scanned. A copy it holds goes to the
	// quarantine whatever Verdict and Verdicts say, which stay the spam verdict's: see VerdictOf.
	Virus *Virus `json:"virus,omitempty"`
	// SPF is the SPF outcome of mail received on 25 (M1.8); absent when it was not checked.
	SPF *SPF `json:"spf,omitempty"`
	// DKIM is the DKIM outcome of mail received on 25 (M1.9); absent when it was not checked.
	DKIM *DKIM `json:"dkim,omitempty"`
	// DMARC is the DMARC outcome of mail received on 25 (M1.10); absent when it was not checked.
	DMARC *DMARC `json:"dmarc,omitempty"`
}

// DMARC is the evaluation of each author domain (M1.10).
type DMARC struct {
	Results []DMARCResult `json:"results"`
	Lookups int           `json:"lookups"`
}

// DMARCResult is one author domain's evaluation (dmarc.Outcome, checked on reading).
type DMARCResult struct {
	Result       string `json:"result"`
	FromDomain   string `json:"from_domain"`
	PolicyDomain string `json:"policy_domain"`
	OrgDomain    string `json:"org_domain"`
	Policy       string `json:"policy"`
	Disposition  string `json:"disposition"`
	SPFAligned   bool   `json:"spf_aligned"`
	DKIMAligned  bool   `json:"dkim_aligned"`
	Reason       string `json:"reason,omitempty"`
}

func (d *DMARC) check() error {
	if len(d.Results) == 0 || len(d.Results) > dmarc.MaxAuthors || d.Lookups < 0 || d.Lookups > dmarc.MaxLookups {
		return errors.New("envelope: bad dmarc count")
	}
	policy := func(p string) bool {
		return p == string(dmarc.PolicyNone) || p == string(dmarc.PolicyQuarantine) || p == string(dmarc.PolicyReject)
	}
	for _, r := range d.Results {
		switch dmarc.Result(r.Result) {
		case dmarc.None, dmarc.Pass, dmarc.Fail, dmarc.TempError, dmarc.PermError:
		default:
			return errors.New("envelope: bad dmarc result")
		}
		switch {
		case r.FromDomain == "" && r.Result != string(dmarc.PermError) || len(r.FromDomain) > maxDKIMName || !printable(r.FromDomain):
			return errors.New("envelope: bad dmarc from domain")
		case len(r.PolicyDomain) > maxDKIMName || !printable(r.PolicyDomain) || len(r.OrgDomain) > maxDKIMName || !printable(r.OrgDomain):
			return errors.New("envelope: bad dmarc domain")
		case !policy(r.Policy) || !policy(r.Disposition):
			return errors.New("envelope: bad dmarc policy")
		case len(r.Reason) > maxDKIMReason || !textOnly(r.Reason):
			return errors.New("envelope: bad dmarc reason")
		}
	}
	return nil
}

// DKIM is the result of each DKIM signature checked, none for a message without one.
type DKIM struct {
	Signatures []DKIMSignature `json:"signatures"`
}

// DKIMSignature is one signature's result (dkim.Result, checked on reading).
type DKIMSignature struct {
	Result    string `json:"result"`
	Reason    string `json:"reason,omitempty"`
	Domain    string `json:"domain"`
	Selector  string `json:"selector"`
	Algorithm string `json:"algorithm"`
	// BodyLength is the l= tag, -1 without one: only that much of the body is signed.
	BodyLength int64 `json:"body_length"`
}

// Limits of the DKIM block; the SMTP server cuts its values to them.
const (
	maxDKIMReason    = 200
	maxDKIMName      = 255
	maxDKIMAlgorithm = 32
)

func (d *DKIM) check() error {
	if len(d.Signatures) > dkim.MaxSignatures {
		return errors.New("envelope: too many dkim signatures")
	}
	for _, s := range d.Signatures {
		switch {
		case s.Result != dkim.Pass && s.Result != dkim.Fail && s.Result != dkim.PermError && s.Result != dkim.TempError:
			return errors.New("envelope: bad dkim result")
		case len(s.Reason) > maxDKIMReason || !textOnly(s.Reason):
			return errors.New("envelope: bad dkim reason")
		case len(s.Domain) > maxDKIMName || !printable(s.Domain) || len(s.Selector) > maxDKIMName || !printable(s.Selector):
			return errors.New("envelope: bad dkim domain or selector")
		case len(s.Algorithm) > maxDKIMAlgorithm || !printable(s.Algorithm):
			return errors.New("envelope: bad dkim algorithm")
		case s.BodyLength < -1:
			return errors.New("envelope: bad dkim body length")
		}
	}
	return nil
}

// SPF is what the delivery writes as Received-SPF and Authentication-Results (spf.Outcome, checked on reading).
type SPF struct {
	Result      string `json:"result"`
	Identity    string `json:"identity"`
	Domain      string `json:"domain"`
	Mechanism   string `json:"mechanism"`
	Lookups     int    `json:"lookups"`
	VoidLookups int    `json:"void_lookups"`
}

func (s *SPF) check() error {
	known := false
	for _, r := range spf.Results {
		known = known || s.Result == string(r)
	}
	switch {
	case !known:
		return errors.New("envelope: bad spf result")
	case s.Identity != "mailfrom" && s.Identity != "helo":
		return errors.New("envelope: bad spf identity")
	case len(s.Domain) > maxHelo || !printable(s.Domain):
		return errors.New("envelope: bad spf domain")
	case len(s.Mechanism) > spf.MaxMechanism || !textOnly(s.Mechanism):
		return errors.New("envelope: bad spf mechanism")
	case s.Lookups < 0 || s.Lookups > spf.MaxLookups+1 || s.VoidLookups < 0 || s.VoidLookups > spf.MaxVoidLookups+1:
		return errors.New("envelope: bad spf lookup count")
	}
	return nil
}

// textOnly: printable ASCII, spaces allowed.
func textOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// ReadEnvelope parses and checks an envelope file. It refuses anything larger than MaxEnvelopeBytes, unknown
// fields, trailing data, and every field outside its form.
func ReadEnvelope(data []byte) (Envelope, error) {
	if len(data) > MaxEnvelopeBytes {
		return Envelope{}, errors.New("envelope: too large")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var e Envelope
	if err := dec.Decode(&e); err != nil {
		return Envelope{}, fmt.Errorf("envelope: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Envelope{}, errors.New("envelope: data after the object")
	}
	if err := e.check(); err != nil {
		return Envelope{}, err
	}
	return e, nil
}

func (e Envelope) check() error {
	switch {
	case e.Version < oldestEnvelopeVersion || e.Version > EnvelopeVersion:
		return fmt.Errorf("envelope: version %d", e.Version)
	case !ValidID(e.ID):
		return errors.New("envelope: bad id")
	case !traceid.Valid(e.TraceID) || !traceid.Valid(e.SessionTraceID) || len(e.TraceID) <= len(e.SessionTraceID) || e.TraceID[:len(e.SessionTraceID)] != e.SessionTraceID:
		return errors.New("envelope: bad trace id")
	case e.ReceivedAt.IsZero() || e.ReceivedAt.Year() < 2000 || e.ReceivedAt.Year() > 9999:
		return errors.New("envelope: bad received time")
	case e.Body != "7BIT" && e.Body != "8BITMIME":
		return errors.New("envelope: bad body type")
	case e.Size < 0 || e.Size > Ceilings.MaxMessageSize:
		return errors.New("envelope: bad size")
	case len(e.SHA256) != 64 || !isLowerHex(e.SHA256):
		return errors.New("envelope: bad sha256")
	case e.Verdict != VerdictAccept && e.Verdict != VerdictTag && e.Verdict != VerdictQuarantine,
		e.Verdict != VerdictAccept && e.Spam == nil:
		return errors.New("envelope: bad verdict")
	case len(e.Recipients) == 0 || len(e.Recipients) > maxRecipients:
		return errors.New("envelope: bad recipient count")
	case len(e.Helo) > maxHelo || !printable(e.Helo):
		return errors.New("envelope: bad helo")
	case e.MailFrom != "" && !validAddress(e.MailFrom):
		return errors.New("envelope: bad sender")
	case e.Auth != "" && (!validAddress(e.Auth) || !e.TLS && e.RemoteIP != ""):
		// A submission is authenticated inside TLS; only the tests' pipes, which have no address, do without.
		return errors.New("envelope: bad authenticated account")
	}
	if e.RemoteIP != "" {
		if _, err := netip.ParseAddr(e.RemoteIP); err != nil {
			return errors.New("envelope: bad remote ip")
		}
	}
	if e.SPF != nil {
		if e.Auth != "" {
			return errors.New("envelope: spf on a submission")
		}
		if err := e.SPF.check(); err != nil {
			return err
		}
	}
	if e.DKIM != nil {
		if e.Auth != "" {
			return errors.New("envelope: dkim on a submission")
		}
		if err := e.DKIM.check(); err != nil {
			return err
		}
	}
	if e.Spam != nil {
		if e.Auth != "" {
			return errors.New("envelope: a verdict on a submission")
		}
		if err := e.Spam.check(); err != nil {
			return err
		}
	}
	if e.Virus != nil {
		if e.Version < 2 || e.Auth != "" {
			return errors.New("envelope: a virus scan on a submission or in version 1")
		}
		if err := e.Virus.check(len(e.Recipients)); err != nil {
			return err
		}
	}
	if e.DMARC != nil {
		if e.Auth != "" {
			return errors.New("envelope: dmarc on a submission")
		}
		if err := e.DMARC.check(); err != nil {
			return err
		}
	}
	for _, r := range e.Recipients {
		if !validAddress(r) {
			return errors.New("envelope: bad recipient")
		}
	}
	if e.Verdicts != nil {
		if e.Spam == nil || len(e.Verdicts) != len(e.Recipients) {
			return errors.New("envelope: bad verdicts")
		}
		for _, v := range e.Verdicts {
			if v != VerdictAccept && v != VerdictTag && v != VerdictQuarantine {
				return errors.New("envelope: bad verdicts")
			}
		}
	}
	if e.Learned != nil {
		if e.Spam == nil || len(e.Learned) != len(e.Recipients) {
			return errors.New("envelope: bad learned rules")
		}
		for _, r := range e.Learned {
			if _, ok := bayesRule(r); r != "" && !ok {
				return errors.New("envelope: bad learned rules")
			}
		}
	}
	return nil
}

// bayesRule is the learning filter's rule of that name.
func bayesRule(name string) (spam.Hit, bool) {
	for _, r := range spam.BayesRules {
		if r.Name == name {
			return spam.Hit{Rule: r.Name, Score: r.Score}, true
		}
	}
	return spam.Hit{}, false
}

// LearnedOf is the learning filter's rule for the recipient at index i of Recipients, if it has one (M6.2).
func (e Envelope) LearnedOf(i int) (spam.Hit, bool) {
	if i < 0 || i >= len(e.Learned) || e.Learned[i] == "" {
		return spam.Hit{}, false
	}
	return bayesRule(e.Learned[i])
}

// LearnedFor is LearnedOf for a recipient's address: the first recipient with it.
func (e Envelope) LearnedFor(rcpt string) (spam.Hit, bool) {
	for i, r := range e.Recipients {
		if r == rcpt {
			return e.LearnedOf(i)
		}
	}
	return spam.Hit{}, false
}

// VerdictOf is where the message goes for the recipient at index i of Recipients, the stricter of the virus scan's
// outcome and the spam verdict: quarantine when its copy is held for a virus, else SpamVerdictOf.
func (e Envelope) VerdictOf(i int) string {
	if e.HeldForVirus(i) {
		return VerdictQuarantine
	}
	return e.SpamVerdictOf(i)
}

// SpamVerdictOf is the spam verdict for the recipient at index i of Recipients: its own when the recipients have their
// own (Verdicts), else the message's.
func (e Envelope) SpamVerdictOf(i int) string {
	if e.Verdicts != nil && i >= 0 && i < len(e.Verdicts) {
		return e.Verdicts[i]
	}
	return e.Verdict
}

// VerdictFor is VerdictOf for a recipient's address: the first recipient with it.
func (e Envelope) VerdictFor(rcpt string) string {
	return e.VerdictOf(slices.Index(e.Recipients, rcpt))
}

// SpamVerdictFor is SpamVerdictOf for a recipient's address: the first recipient with it.
func (e Envelope) SpamVerdictFor(rcpt string) string {
	return e.SpamVerdictOf(slices.Index(e.Recipients, rcpt))
}

func isLowerHex(s string) bool {
	_, err := hex.DecodeString(s)
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'F' {
			return false
		}
	}
	return err == nil
}

func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// validAddress: what the SMTP parser can produce, 1 to 254 printable ASCII characters without a space, quote
// or angle bracket.
func validAddress(s string) bool {
	if s == "" || len(s) > maxAddress || !printable(s) {
		return false
	}
	return !bytes.ContainsAny([]byte(s), "\"<>")
}
