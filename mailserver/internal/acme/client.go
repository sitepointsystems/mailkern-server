// Package acme is our own ACME client (RFC 8555) for the mail ports' certificates (M1.20, decision D2;
// docs/MAILSERVER.md section 6, "Certificates"), on the standard library only.
//
// It registers an account with an ECDSA P-256 key, orders a certificate for the mail host names, answers the
// HTTP-01 challenges through a Responder served on the internal HTTP port, finalizes the order with a CSR and
// downloads the chain, checked: the leaf holds our key and every name, and each certificate is signed by the next.
//
// Everything the CA sends is untrusted input: every answer has a size limit, every URL must be https, redirects are
// not followed, every object is checked before use, and polling is bounded. Keeping keys and certificates on disk,
// renewal and the hot reload into the listeners are part 2 (M1.21).
package acme

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limits.
const (
	MaxJSONBytes   = 64 << 10  // a directory, account, order, authorization or problem
	MaxChainBytes  = 256 << 10 // a PEM certificate chain
	MaxChainCerts  = 8
	MaxNames       = 10 // names in one order; the mail host needs two
	MaxPolls       = 100
	MaxURLBytes    = 2048
	MaxRetryAfter  = 60 * time.Second
	DefaultPoll    = 2 * time.Second
	RequestTimeout = 30 * time.Second // one HTTP call
	maxNonceBytes  = 256
	badNonceRetry  = 3
)

// Config is the client's settings.
type Config struct {
	// DirectoryURL is the CA's directory, https only.
	DirectoryURL string
	// AccountKey signs every request; ECDSA on P-256.
	AccountKey *ecdsa.PrivateKey
	// AgreeTerms must be true: newAccount says the CA's terms of service are agreed to.
	AgreeTerms bool
	// Contact is optional, at most two "mailto:" addresses for the CA's expiry notices.
	Contact []string
	// HTTPClient is optional (tests give one that trusts their CA); its redirects are never followed.
	HTTPClient *http.Client
	// PollInterval is the wait between polls when the CA names none; DefaultPoll when zero.
	PollInterval time.Duration
	Log          *slog.Logger
}

// Client talks to one CA with one account key. Its methods may be called from one goroutine at a time.
type Client struct {
	cfg  Config
	http *http.Client
	poll time.Duration

	mu    sync.Mutex
	dir   *Directory
	kid   string
	nonce string
}

// Directory is the part of the CA's directory (RFC 8555 section 7.1.1) this client uses.
type Directory struct {
	NewNonce   string `json:"newNonce"`
	NewAccount string `json:"newAccount"`
	NewOrder   string `json:"newOrder"`
}

// New checks the settings and makes the client. It does not call the CA.
func New(cfg Config) (*Client, error) {
	if err := checkURL(cfg.DirectoryURL); err != nil {
		return nil, fmt.Errorf("acme: the directory URL: %w", err)
	}
	if err := checkKey(cfg.AccountKey); err != nil {
		return nil, err
	}
	if !cfg.AgreeTerms {
		return nil, errors.New("acme: the CA's terms of service must be agreed to")
	}
	if len(cfg.Contact) > 2 {
		return nil, errors.New("acme: at most two contacts")
	}
	for _, c := range cfg.Contact {
		addr, ok := strings.CutPrefix(c, "mailto:")
		if !ok || !mailAddress(addr) {
			return nil, errors.New("acme: a contact is mailto: and an address")
		}
	}
	if cfg.Log == nil {
		return nil, errors.New("acme: the log is required")
	}
	hc := &http.Client{Timeout: RequestTimeout}
	if cfg.HTTPClient != nil {
		c := *cfg.HTTPClient
		hc = &c
		if hc.Timeout == 0 || hc.Timeout > RequestTimeout {
			hc.Timeout = RequestTimeout
		}
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = DefaultPoll
	}
	return &Client{cfg: cfg, http: hc, poll: min(poll, MaxRetryAfter)}, nil
}

// checkURL: an absolute https URL with a host, no user information, within the length limit.
func checkURL(s string) error {
	if len(s) == 0 || len(s) > MaxURLBytes {
		return errors.New("empty or too long")
	}
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return errors.New("not an https URL with a host")
	}
	return nil
}

func mailAddress(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || domain == "" || len(s) > 254 || strings.Contains(domain, "@") {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f || strings.IndexByte(`<>"\,;`, s[i]) >= 0 {
			return false
		}
	}
	return true
}

// ValidName: a host name the client may ask for: lower-case LDH labels, at least two, no wildcard (HTTP-01 cannot
// prove one), at most 253 bytes.
func ValidName(name string) bool {
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// Problem is an error document from the CA (RFC 8555 section 6.7, RFC 7807).
type Problem struct {
	Type   string `json:"type"`
	Detail string `json:"detail"`
	Status int    `json:"status"`
}

func (p *Problem) Error() string {
	return "acme: " + printable(p.Type, 100) + ": " + printable(p.Detail, 300)
}

// printable keeps what the CA wrote readable and short in our logs.
func printable(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= max {
			b.WriteString("…")
			break
		}
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		b.WriteRune(r)
	}
	return b.String()
}

const errPrefix = "urn:ietf:params:acme:error:"

type response struct {
	status   int
	header   http.Header
	body     []byte
	location string
}

// do makes one call and reads at most limit bytes of the answer, taking its Replay-Nonce.
func (c *Client) do(ctx context.Context, method, u string, body []byte, accept string, limit int) (*response, error) {
	if err := checkURL(u); err != nil {
		return nil, fmt.Errorf("acme: a URL from the CA: %w", err)
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, fmt.Errorf("acme: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/jose+json")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "mailkern-mk-mail")
	resp, err := c.http.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return nil, fmt.Errorf("acme: %s: %w", method, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("acme: %w", err)
	}
	if len(data) > limit {
		return nil, fmt.Errorf("acme: an answer larger than %d bytes", limit)
	}
	if n := resp.Header.Get("Replay-Nonce"); validNonce(n) {
		c.mu.Lock()
		c.nonce = n
		c.mu.Unlock()
	}
	r := &response{status: resp.StatusCode, header: resp.Header, body: data}
	if loc := resp.Header.Get("Location"); loc != "" {
		if err := checkURL(loc); err != nil {
			return nil, fmt.Errorf("acme: a Location from the CA: %w", err)
		}
		r.location = loc
	}
	return r, nil
}

func validNonce(n string) bool {
	if n == "" || len(n) > maxNonceBytes {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func mediaType(h http.Header) string {
	mt, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	return mt
}

// problemOf reads an error answer as a Problem, or says what was wrong with it.
func problemOf(r *response) error {
	if mediaType(r.header) == "application/problem+json" {
		var p Problem
		if err := json.Unmarshal(r.body, &p); err == nil && p.Type != "" {
			return &p
		}
	}
	return fmt.Errorf("acme: status %d", r.status)
}

func (c *Client) directory(ctx context.Context) (*Directory, error) {
	c.mu.Lock()
	d := c.dir
	c.mu.Unlock()
	if d != nil {
		return d, nil
	}
	r, err := c.do(ctx, http.MethodGet, c.cfg.DirectoryURL, nil, "application/json", MaxJSONBytes)
	if err != nil {
		return nil, err
	}
	if r.status != http.StatusOK || mediaType(r.header) != "application/json" {
		return nil, problemOf(r)
	}
	d, err = DecodeDirectory(r.body)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.dir = d
	c.mu.Unlock()
	return d, nil
}

// DecodeDirectory reads and checks a directory: the three resources this client uses, each an https URL.
func DecodeDirectory(data []byte) (*Directory, error) {
	var d Directory
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("acme: the directory: %w", err)
	}
	for _, u := range []string{d.NewNonce, d.NewAccount, d.NewOrder} {
		if err := checkURL(u); err != nil {
			return nil, fmt.Errorf("acme: the directory: %w", err)
		}
	}
	return &d, nil
}

func (c *Client) freshNonce(ctx context.Context) (string, error) {
	c.mu.Lock()
	n := c.nonce
	c.nonce = ""
	c.mu.Unlock()
	if n != "" {
		return n, nil
	}
	d, err := c.directory(ctx)
	if err != nil {
		return "", err
	}
	if _, err := c.do(ctx, http.MethodHead, d.NewNonce, nil, "*/*", 0); err != nil {
		return "", err
	}
	c.mu.Lock()
	n = c.nonce
	c.nonce = ""
	c.mu.Unlock()
	if n == "" {
		return "", errors.New("acme: the CA gave no nonce")
	}
	return n, nil
}

// post signs payload (nil: POST-as-GET) for u and sends it, trying again on badNonce. An answer outside 2xx is
// returned as its Problem.
func (c *Client) post(ctx context.Context, u string, payload []byte, accept string, limit int) (*response, error) {
	c.mu.Lock()
	kid := c.kid
	c.mu.Unlock()
	for attempt := 0; ; attempt++ {
		nonce, err := c.freshNonce(ctx)
		if err != nil {
			return nil, err
		}
		body, err := sign(c.cfg.AccountKey, kid, nonce, u, payload)
		if err != nil {
			return nil, err
		}
		r, err := c.do(ctx, http.MethodPost, u, body, accept, limit)
		if err != nil {
			return nil, err
		}
		if r.status >= 200 && r.status < 300 {
			return r, nil
		}
		perr := problemOf(r)
		var p *Problem
		if errors.As(perr, &p) && p.Type == errPrefix+"badNonce" && attempt < badNonceRetry {
			continue
		}
		return nil, perr
	}
}

type account struct {
	Status string `json:"status"`
}

// Register creates the account, or finds it when the key already has one, and returns its URL.
func (c *Client) Register(ctx context.Context) (string, error) {
	c.mu.Lock()
	kid := c.kid
	c.mu.Unlock()
	if kid != "" {
		return kid, nil
	}
	d, err := c.directory(ctx)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(struct {
		Terms   bool     `json:"termsOfServiceAgreed"`
		Contact []string `json:"contact,omitempty"`
	}{true, c.cfg.Contact})
	if err != nil {
		return "", err
	}
	r, err := c.post(ctx, d.NewAccount, payload, "application/json", MaxJSONBytes)
	if err != nil {
		return "", err
	}
	var a account
	if r.location == "" || (r.status != http.StatusCreated && r.status != http.StatusOK) {
		return "", errors.New("acme: the account answer has no account URL")
	}
	if err := json.Unmarshal(r.body, &a); err != nil || a.Status != "valid" {
		return "", errors.New("acme: the account is not valid")
	}
	c.mu.Lock()
	c.kid = r.location
	c.mu.Unlock()
	c.cfg.Log.Info("acme account ready", "created", r.status == http.StatusCreated)
	return r.location, nil
}

// Order is an order object (RFC 8555 section 7.1.3), checked.
type Order struct {
	Status         string       `json:"status"`
	Identifiers    []Identifier `json:"identifiers"`
	Authorizations []string     `json:"authorizations"`
	Finalize       string       `json:"finalize"`
	Certificate    string       `json:"certificate"`
	Error          *Problem     `json:"error"`
}

// Identifier is a name in an order or authorization.
type Identifier struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

var orderStates = []string{"pending", "ready", "processing", "valid", "invalid"}

// DecodeOrder reads an order and checks it against the names asked for: the same names, one authorization URL per
// name at most, every URL https, a certificate URL once it is valid.
func DecodeOrder(data []byte, names []string) (*Order, error) {
	var o Order
	if err := json.Unmarshal(data, &o); err != nil {
		return nil, fmt.Errorf("acme: the order: %w", err)
	}
	if !slices.Contains(orderStates, o.Status) {
		return nil, errors.New("acme: the order has an unknown status")
	}
	got := make([]string, 0, len(o.Identifiers))
	for _, id := range o.Identifiers {
		if id.Type != "dns" {
			return nil, errors.New("acme: the order names something other than a DNS name")
		}
		got = append(got, id.Value)
	}
	slices.Sort(got)
	want := slices.Clone(names)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return nil, errors.New("acme: the order is for other names than asked for")
	}
	if len(o.Authorizations) > len(names) {
		return nil, errors.New("acme: the order has more authorizations than names")
	}
	for _, u := range o.Authorizations {
		if err := checkURL(u); err != nil {
			return nil, fmt.Errorf("acme: an authorization URL: %w", err)
		}
	}
	if err := checkURL(o.Finalize); err != nil {
		return nil, fmt.Errorf("acme: the finalize URL: %w", err)
	}
	if o.Status == "valid" {
		if err := checkURL(o.Certificate); err != nil {
			return nil, fmt.Errorf("acme: the certificate URL: %w", err)
		}
	}
	return &o, nil
}

// Authorization is an authorization object (RFC 8555 section 7.1.4).
type Authorization struct {
	Status     string      `json:"status"`
	Identifier Identifier  `json:"identifier"`
	Challenges []Challenge `json:"challenges"`
	Wildcard   bool        `json:"wildcard"`
}

// Challenge is one way to prove control of a name.
type Challenge struct {
	Type   string   `json:"type"`
	URL    string   `json:"url"`
	Status string   `json:"status"`
	Token  string   `json:"token"`
	Error  *Problem `json:"error"`
}

var authzStates = []string{"pending", "valid", "invalid", "deactivated", "expired", "revoked"}

// DecodeAuthorization reads an authorization and checks it is for one of names, not a wildcard, with at most 8
// challenges, an http-01 one with a token in its form when it is pending.
func DecodeAuthorization(data []byte, names []string) (*Authorization, error) {
	var a Authorization
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, fmt.Errorf("acme: the authorization: %w", err)
	}
	switch {
	case !slices.Contains(authzStates, a.Status):
		return nil, errors.New("acme: the authorization has an unknown status")
	case a.Identifier.Type != "dns" || !slices.Contains(names, a.Identifier.Value) || a.Wildcard:
		return nil, errors.New("acme: the authorization is for another name")
	case len(a.Challenges) > 8:
		return nil, errors.New("acme: too many challenges")
	}
	for _, ch := range a.Challenges {
		if ch.Type != "http-01" {
			continue
		}
		if err := checkURL(ch.URL); err != nil {
			return nil, fmt.Errorf("acme: a challenge URL: %w", err)
		}
		if !validToken(ch.Token) {
			return nil, errors.New("acme: a challenge token outside its form")
		}
	}
	if a.Status == "pending" && a.http01() == nil {
		return nil, errors.New("acme: the CA offers no http-01 challenge")
	}
	return &a, nil
}

func (a *Authorization) http01() *Challenge {
	for i := range a.Challenges {
		if a.Challenges[i].Type == "http-01" {
			return &a.Challenges[i]
		}
	}
	return nil
}

// Certificate is an issued certificate: the chain as DER, leaf first, and as PEM, ready to be stored.
type Certificate struct {
	Chain [][]byte
	Leaf  *x509.Certificate
	PEM   []byte
}

// Obtain orders a certificate for names with certKey (ECDSA P-256), answering the challenges through responder.
// It registers the account first when needed.
func (c *Client) Obtain(ctx context.Context, names []string, certKey *ecdsa.PrivateKey, responder *Responder) (*Certificate, error) {
	if len(names) == 0 || len(names) > MaxNames {
		return nil, fmt.Errorf("acme: 1 to %d names", MaxNames)
	}
	seen := map[string]bool{}
	for _, n := range names {
		if !ValidName(n) || seen[n] {
			return nil, fmt.Errorf("acme: a bad or repeated name %q", printable(n, 80))
		}
		seen[n] = true
	}
	if err := checkKey(certKey); err != nil {
		return nil, err
	}
	if certKey.Equal(c.cfg.AccountKey) {
		return nil, errors.New("acme: the certificate key must not be the account key")
	}
	if responder == nil {
		return nil, errors.New("acme: the responder is required")
	}
	if _, err := c.Register(ctx); err != nil {
		return nil, err
	}
	d, err := c.directory(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]Identifier, len(names))
	for i, n := range names {
		ids[i] = Identifier{Type: "dns", Value: n}
	}
	payload, err := json.Marshal(struct {
		Identifiers []Identifier `json:"identifiers"`
	}{ids})
	if err != nil {
		return nil, err
	}
	r, err := c.post(ctx, d.NewOrder, payload, "application/json", MaxJSONBytes)
	if err != nil {
		return nil, err
	}
	if r.status != http.StatusCreated || r.location == "" {
		return nil, errors.New("acme: the new order has no URL")
	}
	orderURL := r.location
	order, err := DecodeOrder(r.body, names)
	if err != nil {
		return nil, err
	}
	for _, az := range order.Authorizations {
		if err := c.authorize(ctx, az, names, responder); err != nil {
			return nil, err
		}
	}
	if order, err = c.waitOrder(ctx, orderURL, names, "ready"); err != nil {
		return nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: names[0]}, DNSNames: names}, certKey)
	if err != nil {
		return nil, fmt.Errorf("acme: the CSR: %w", err)
	}
	payload, err = json.Marshal(struct {
		CSR string `json:"csr"`
	}{b64.EncodeToString(csr)})
	if err != nil {
		return nil, err
	}
	if _, err := c.post(ctx, order.Finalize, payload, "application/json", MaxJSONBytes); err != nil {
		return nil, err
	}
	if order, err = c.waitOrder(ctx, orderURL, names, "valid"); err != nil {
		return nil, err
	}
	r, err = c.post(ctx, order.Certificate, nil, "application/pem-certificate-chain", MaxChainBytes)
	if err != nil {
		return nil, err
	}
	if mediaType(r.header) != "application/pem-certificate-chain" {
		return nil, errors.New("acme: the certificate is not a PEM chain")
	}
	cert, err := ParseChain(r.body, &certKey.PublicKey, names, time.Now())
	if err != nil {
		return nil, err
	}
	c.cfg.Log.Info("acme certificate issued", "names", names, "not_after", cert.Leaf.NotAfter.UTC().Format(time.RFC3339), "chain", len(cert.Chain))
	return cert, nil
}

// authorize proves control of one name: the key authorization goes into the responder, the challenge is
// started, and the authorization is polled until it is valid. The responder forgets the token afterwards.
func (c *Client) authorize(ctx context.Context, azURL string, names []string, responder *Responder) error {
	r, err := c.post(ctx, azURL, nil, "application/json", MaxJSONBytes)
	if err != nil {
		return err
	}
	az, err := DecodeAuthorization(r.body, names)
	if err != nil {
		return err
	}
	switch az.Status {
	case "valid":
		return nil // proved before, within the CA's reuse period
	case "pending":
	default:
		return fmt.Errorf("acme: the authorization for %s is %s", az.Identifier.Value, az.Status)
	}
	ch := az.http01()
	keyAuth, err := KeyAuthorization(ch.Token, &c.cfg.AccountKey.PublicKey)
	if err != nil {
		return err
	}
	if err := responder.set(ch.Token, keyAuth); err != nil {
		return err
	}
	defer responder.remove(ch.Token)
	if _, err := c.post(ctx, ch.URL, []byte("{}"), "application/json", MaxJSONBytes); err != nil {
		return err
	}
	for i := 0; i < MaxPolls; i++ {
		if err := c.wait(ctx, r); err != nil {
			return err
		}
		if r, err = c.post(ctx, azURL, nil, "application/json", MaxJSONBytes); err != nil {
			return err
		}
		if az, err = DecodeAuthorization(r.body, names); err != nil {
			return err
		}
		switch az.Status {
		case "valid":
			c.cfg.Log.Info("acme name proved", "name", az.Identifier.Value)
			return nil
		case "pending":
			continue
		}
		if ch := az.http01(); ch != nil && ch.Error != nil {
			return fmt.Errorf("acme: %s was not proved: %w", az.Identifier.Value, ch.Error)
		}
		return fmt.Errorf("acme: the authorization for %s is %s", az.Identifier.Value, az.Status)
	}
	return errors.New("acme: the authorization did not finish")
}

// waitOrder polls the order until it reaches want; invalid, or a state past want, ends it.
func (c *Client) waitOrder(ctx context.Context, orderURL string, names []string, want string) (*Order, error) {
	var last *response
	for i := 0; i < MaxPolls; i++ {
		if last != nil {
			if err := c.wait(ctx, last); err != nil {
				return nil, err
			}
		}
		r, err := c.post(ctx, orderURL, nil, "application/json", MaxJSONBytes)
		if err != nil {
			return nil, err
		}
		o, err := DecodeOrder(r.body, names)
		if err != nil {
			return nil, err
		}
		switch {
		case o.Status == want:
			return o, nil
		case o.Status == "invalid":
			if o.Error != nil {
				return nil, fmt.Errorf("acme: the order failed: %w", o.Error)
			}
			return nil, errors.New("acme: the order failed")
		case want == "ready" && o.Status != "pending",
			want == "valid" && o.Status != "ready" && o.Status != "processing":
			return nil, fmt.Errorf("acme: the order is %s, not %s", o.Status, want)
		}
		last = r
	}
	return nil, errors.New("acme: the order did not finish")
}

// wait sleeps for the answer's Retry-After (seconds, at most MaxRetryAfter) or the poll interval, or until ctx ends.
func (c *Client) wait(ctx context.Context, r *response) error {
	d := c.poll
	if s, err := strconv.Atoi(r.header.Get("Retry-After")); err == nil && s > 0 {
		d = min(time.Duration(s)*time.Second, MaxRetryAfter)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ParseChain reads a PEM certificate chain and checks it: only CERTIFICATE blocks, 1 to MaxChainCerts of them, the
// leaf holding pub and every name and valid at now, and each certificate signed by the next.
func ParseChain(data []byte, pub *ecdsa.PublicKey, names []string, now time.Time) (*Certificate, error) {
	var out Certificate
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, errors.New("acme: the chain holds something other than certificates")
		}
		if len(out.Chain) == MaxChainCerts {
			return nil, errors.New("acme: the chain is too long")
		}
		out.Chain = append(out.Chain, block.Bytes)
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("acme: the chain has data that is not PEM")
	}
	if len(out.Chain) == 0 {
		return nil, errors.New("acme: the chain is empty")
	}
	certs := make([]*x509.Certificate, len(out.Chain))
	for i, der := range out.Chain {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, fmt.Errorf("acme: a certificate in the chain: %w", err)
		}
		certs[i] = cert
	}
	leaf := certs[0]
	lp, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	switch {
	case !ok || !lp.Equal(pub):
		return nil, errors.New("acme: the certificate is not for our key")
	case now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter):
		return nil, errors.New("acme: the certificate is not valid now")
	}
	for _, n := range names {
		if err := leaf.VerifyHostname(n); err != nil {
			return nil, fmt.Errorf("acme: the certificate does not name %s", n)
		}
	}
	for i := 0; i+1 < len(certs); i++ {
		if err := certs[i].CheckSignatureFrom(certs[i+1]); err != nil {
			return nil, fmt.Errorf("acme: certificate %d of the chain is not signed by the next", i+1)
		}
	}
	out.Leaf = leaf
	var buf bytes.Buffer
	for _, der := range out.Chain {
		_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	out.PEM = buf.Bytes()
	return &out, nil
}
