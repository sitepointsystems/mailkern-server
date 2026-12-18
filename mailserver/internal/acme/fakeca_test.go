package acme

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCA is an ACME server for the tests (RFC 8555), over TLS on loopback. It checks what a real CA checks: every
// request is a JWS signed with ES256 by a known account (or, for newAccount, by the key it carries), with a nonce
// it issued and not yet used, for the URL it was sent to. It validates HTTP-01 by asking the responder it was
// given, as the CA would over port 80, and issues from its own CA key, made at run time.
type fakeCA struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	responder http.Handler
	caKey     *ecdsa.PrivateKey
	caCert    *x509.Certificate

	nonces   map[string]bool
	accounts map[string]*ecdsa.PublicKey // kid -> key
	created  int
	orders   map[string]*fakeOrder
	authzs   map[string]*fakeAuthz
	seq      int

	// knobs
	badNonceOnce  bool             // the next POST is refused with badNonce
	pendingPolls  int              // an authorization stays pending this many polls after its challenge started
	wrongKeyAuth  bool             // the CA expects another key authorization: the challenge fails
	chainKey      *ecdsa.PublicKey // issue for this key instead of the CSR's
	directoryBody string           // a directory answer instead of the real one
	bigOrder      bool             // the new order answer is larger than the client reads
	redirectDir   bool             // the directory answers with a redirect
	posts         []string         // paths posted to, in order
}

type fakeOrder struct {
	names    []string
	authzs   []string
	status   string
	certPEM  []byte
	location string
}

type fakeAuthz struct {
	name    string
	token   string
	status  string
	polls   int
	kid     string
	problem string
}

func newFakeCA(t *testing.T, responder http.Handler) *fakeCA {
	t.Helper()
	f := &fakeCA{t: t, responder: responder, nonces: map[string]bool{}, accounts: map[string]*ecdsa.PublicKey{},
		orders: map[string]*fakeOrder{}, authzs: map[string]*fakeAuthz{}}
	var err error
	if f.caKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mailkern test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &f.caKey.PublicKey, f.caKey)
	if err != nil {
		t.Fatal(err)
	}
	if f.caCert, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCA) url(path string) string { return f.srv.URL + path }

func (f *fakeCA) newNonce() string {
	f.seq++
	n := fmt.Sprintf("nonce%06d", f.seq)
	f.nonces[n] = true
	return n
}

func (f *fakeCA) problem(w http.ResponseWriter, status int, typ, detail string) {
	w.Header().Set("Replay-Nonce", f.newNonce())
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "urn:ietf:params:acme:error:" + typ, "detail": detail, "status": status})
}

func (f *fakeCA) json(w http.ResponseWriter, status int, location string, v any) {
	w.Header().Set("Replay-Nonce", f.newNonce())
	w.Header().Set("Content-Type", "application/json")
	if location != "" {
		w.Header().Set("Location", location)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeCA) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/dir" && r.Method == http.MethodGet:
		if f.redirectDir {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if f.directoryBody != "" {
			io.WriteString(w, f.directoryBody)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"newNonce": f.url("/nonce"), "newAccount": f.url("/acct"), "newOrder": f.url("/order"),
			"revokeCert": f.url("/revoke")})
	case r.URL.Path == "/nonce" && (r.Method == http.MethodHead || r.Method == http.MethodGet):
		w.Header().Set("Replay-Nonce", f.newNonce())
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPost:
		f.post(w, r)
	default:
		http.NotFound(w, r)
	}
}

// verify checks the JWS and returns its payload ("" for POST-as-GET), the signer's kid (or "" for a jwk) and key.
func (f *fakeCA) verify(r *http.Request) (string, string, *ecdsa.PublicKey, string) {
	if r.Header.Get("Content-Type") != "application/jose+json" {
		return "", "", nil, "content type"
	}
	var body jwsBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		return "", "", nil, "not a JWS"
	}
	hdrJSON, err := b64.DecodeString(body.Protected)
	if err != nil {
		return "", "", nil, "protected"
	}
	var h protected
	if err := json.Unmarshal(hdrJSON, &h); err != nil {
		return "", "", nil, "protected json"
	}
	if h.Alg != "ES256" || h.URL != f.url(r.URL.Path) {
		return "", "", nil, "alg or url"
	}
	if !f.nonces[h.Nonce] {
		return "", "", nil, "badNonce"
	}
	delete(f.nonces, h.Nonce)
	var pub *ecdsa.PublicKey
	switch {
	case h.JWK != nil && h.KID == "":
		x, err1 := b64.DecodeString(h.JWK.X)
		y, err2 := b64.DecodeString(h.JWK.Y)
		if err1 != nil || err2 != nil || h.JWK.Crv != "P-256" || h.JWK.Kty != "EC" || len(x) != 32 || len(y) != 32 {
			return "", "", nil, "jwk"
		}
		if pub, err = ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...)); err != nil {
			return "", "", nil, "jwk point"
		}
	case h.JWK == nil && h.KID != "":
		if pub = f.accounts[h.KID]; pub == nil {
			return "", "", nil, "accountDoesNotExist"
		}
	default:
		return "", "", nil, "jwk and kid"
	}
	sig, err := b64.DecodeString(body.Signature)
	if err != nil || len(sig) != 64 {
		return "", "", nil, "signature form"
	}
	sum := sha256.Sum256([]byte(body.Protected + "." + body.Payload))
	if !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return "", "", nil, "signature"
	}
	payload, err := b64.DecodeString(body.Payload)
	if err != nil {
		return "", "", nil, "payload"
	}
	return string(payload), h.KID, pub, ""
}

func (f *fakeCA) post(w http.ResponseWriter, r *http.Request) {
	f.posts = append(f.posts, r.URL.Path)
	if f.badNonceOnce {
		f.badNonceOnce = false
		f.problem(w, 400, "badNonce", "try again")
		return
	}
	payload, kid, pub, bad := f.verify(r)
	switch bad {
	case "":
	case "badNonce":
		f.problem(w, 400, "badNonce", "unknown nonce")
		return
	case "accountDoesNotExist":
		f.problem(w, 400, "accountDoesNotExist", "no such account")
		return
	default:
		f.problem(w, 400, "malformed", bad)
		return
	}
	path := r.URL.Path
	if path != "/acct" && kid == "" {
		f.problem(w, 400, "malformed", "kid required")
		return
	}
	switch {
	case path == "/acct":
		if kid != "" {
			f.problem(w, 400, "malformed", "jwk required")
			return
		}
		var req struct {
			Terms bool `json:"termsOfServiceAgreed"`
		}
		if json.Unmarshal([]byte(payload), &req) != nil || !req.Terms {
			f.problem(w, 403, "userActionRequired", "agree to the terms")
			return
		}
		for k, p := range f.accounts {
			if p.Equal(pub) {
				f.json(w, 200, k, map[string]string{"status": "valid"})
				return
			}
		}
		f.created++
		k := f.url(fmt.Sprintf("/acct/%d", f.created))
		f.accounts[k] = pub
		f.json(w, 201, k, map[string]string{"status": "valid"})
	case path == "/order":
		var req struct {
			Identifiers []Identifier `json:"identifiers"`
		}
		if json.Unmarshal([]byte(payload), &req) != nil || len(req.Identifiers) == 0 {
			f.problem(w, 400, "malformed", "identifiers")
			return
		}
		f.seq++
		id := fmt.Sprint(f.seq)
		o := &fakeOrder{status: "pending", location: f.url("/order/" + id)}
		for i, ident := range req.Identifiers {
			o.names = append(o.names, ident.Value)
			az := fmt.Sprintf("/authz/%s-%d", id, i)
			f.authzs[az] = &fakeAuthz{name: ident.Value, token: fmt.Sprintf("token%s%dABCDEFGHIJKLMNOPQRSTUVWXYZabcdef", id, i), status: "pending", kid: kid}
			o.authzs = append(o.authzs, az)
		}
		f.orders["/order/"+id] = o
		if f.bigOrder {
			w.Header().Set("Replay-Nonce", f.newNonce())
			w.Header().Set("Location", o.location)
			w.WriteHeader(201)
			io.WriteString(w, `{"status":"pending","x":"`+strings.Repeat("a", MaxJSONBytes)+`"}`)
			return
		}
		f.json(w, 201, o.location, f.orderJSON("/order/"+id))
	case strings.HasPrefix(path, "/authz/"):
		az := f.authzs[path]
		if az == nil || az.kid != kid {
			f.problem(w, 404, "malformed", "no such authorization")
			return
		}
		if az.status == "processing" {
			if az.polls > 0 {
				az.polls--
			} else {
				f.validate(az)
			}
		}
		f.json(w, 200, "", f.authzJSON(path))
	case strings.HasPrefix(path, "/chall/"):
		az := f.authzs["/authz/"+strings.TrimPrefix(path, "/chall/")]
		if az == nil || az.kid != kid || payload != "{}" {
			f.problem(w, 400, "malformed", "challenge")
			return
		}
		if az.status == "pending" {
			az.status, az.polls = "processing", f.pendingPolls
		}
		f.json(w, 200, "", map[string]string{"type": "http-01", "url": f.url(path), "status": "processing", "token": az.token})
	case strings.HasPrefix(path, "/order/"):
		if f.orders[path] == nil {
			f.problem(w, 404, "malformed", "no such order")
			return
		}
		f.json(w, 200, "", f.orderJSON(path))
	case strings.HasPrefix(path, "/finalize/"):
		f.finalize(w, "/order/"+strings.TrimPrefix(path, "/finalize/"), payload)
	case strings.HasPrefix(path, "/cert/"):
		o := f.orders["/order/"+strings.TrimPrefix(path, "/cert/")]
		if o == nil || o.certPEM == nil || payload != "" {
			f.problem(w, 404, "malformed", "no certificate")
			return
		}
		w.Header().Set("Replay-Nonce", f.newNonce())
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		w.Write(o.certPEM)
	default:
		f.problem(w, 404, "malformed", "unknown resource")
	}
}

// validate fetches the key authorization from the responder, as the CA would from http://<name>/.well-known/….
func (f *fakeCA) validate(az *fakeAuthz) {
	want, err := KeyAuthorization(az.token, f.accounts[az.kid])
	if err != nil || f.wrongKeyAuth {
		want = "something else"
	}
	rec := httptest.NewRecorder()
	f.responder.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+az.name+ChallengePath+az.token, nil))
	if rec.Code == 200 && rec.Body.String() == want {
		az.status = "valid"
		return
	}
	az.status, az.problem = "invalid", fmt.Sprintf("the key authorization at %s did not match", az.name)
}

func (f *fakeCA) authzJSON(path string) map[string]any {
	az := f.authzs[path]
	st := az.status
	if st == "processing" {
		st = "pending"
	}
	ch := map[string]any{"type": "http-01", "url": f.url("/chall/" + strings.TrimPrefix(path, "/authz/")), "token": az.token, "status": az.status}
	if az.problem != "" {
		ch["error"] = map[string]any{"type": "urn:ietf:params:acme:error:incorrectResponse", "detail": az.problem, "status": 403}
	}
	return map[string]any{"status": st, "identifier": map[string]string{"type": "dns", "value": az.name},
		"challenges": []any{map[string]any{"type": "dns-01", "url": f.url("/chall/dns"), "token": az.token, "status": "pending"}, ch}}
}

func (f *fakeCA) orderJSON(path string) map[string]any {
	o := f.orders[path]
	if o.status == "pending" {
		ready := true
		for _, az := range o.authzs {
			switch f.authzs[az].status {
			case "valid":
			case "invalid":
				o.status = "invalid"
			default:
				ready = false
			}
		}
		if ready && o.status == "pending" {
			o.status = "ready"
		}
	}
	ids := []map[string]string{}
	for _, n := range o.names {
		ids = append(ids, map[string]string{"type": "dns", "value": n})
	}
	authzs := []string{}
	for _, az := range o.authzs {
		authzs = append(authzs, f.url(az))
	}
	id := strings.TrimPrefix(path, "/order/")
	m := map[string]any{"status": o.status, "identifiers": ids, "authorizations": authzs, "finalize": f.url("/finalize/" + id)}
	if o.status == "valid" {
		m["certificate"] = f.url("/cert/" + id)
	}
	return m
}

func (f *fakeCA) finalize(w http.ResponseWriter, path, payload string) {
	o := f.orders[path]
	if o == nil || o.status != "ready" {
		f.problem(w, 403, "orderNotReady", "the order is not ready")
		return
	}
	var req struct {
		CSR string `json:"csr"`
	}
	der, err := []byte(nil), json.Unmarshal([]byte(payload), &req)
	if err == nil {
		der, err = b64.DecodeString(req.CSR)
	}
	var csr *x509.CertificateRequest
	if err == nil {
		csr, err = x509.ParseCertificateRequest(der)
	}
	if err != nil || csr.CheckSignature() != nil {
		f.problem(w, 400, "badCSR", "the CSR does not parse or verify")
		return
	}
	got, want := slices.Clone(csr.DNSNames), slices.Clone(o.names)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		f.problem(w, 400, "badCSR", "the CSR names other names")
		return
	}
	pub := csr.PublicKey
	if f.chainKey != nil {
		pub = f.chainKey
	}
	f.seq++
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(int64(f.seq + 1000)), Subject: pkix.Name{CommonName: o.names[0]}, DNSNames: o.names,
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(90 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leaf, err := x509.CreateCertificate(rand.Reader, tmpl, f.caCert, pub, f.caKey)
	if err != nil {
		f.t.Errorf("issue: %v", err)
		f.problem(w, 500, "serverInternal", "issue")
		return
	}
	o.certPEM = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.caCert.Raw})...)
	o.status = "processing"
	f.json(w, 200, "", f.orderJSON(path))
	o.status = "valid"
}
