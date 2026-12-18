package acme

import (
	"errors"
	"net/http"
	"strings"
	"sync"
)

// ChallengePath is where the CA fetches an HTTP-01 key authorization (RFC 8555 section 8.3). The proxy routes this
// path on the mail host names to mk-mail's internal HTTP port (docs/MAILSERVER.md section 6, "Certificates").
const ChallengePath = "/.well-known/acme-challenge/"

// Limits of the responder.
const (
	MaxPending  = 16  // challenges answered at once; an order for the mail names has two
	minTokenLen = 16  // RFC 8555 asks for at least 128 bits of entropy
	maxTokenLen = 128 // Let's Encrypt's tokens are 43 characters
)

// Responder answers HTTP-01 challenges for the tokens the client is working on, and nothing else: an unknown
// token, another path or another method gets a plain 404 or 405. It holds no secret: a key authorization is the
// public token and the public key's thumbprint.
type Responder struct {
	mu      sync.Mutex
	pending map[string]string
}

// NewResponder makes an empty responder.
func NewResponder() *Responder {
	return &Responder{pending: map[string]string{}}
}

// validToken: base64url characters only (RFC 8555 section 8.3), within the limits.
func validToken(t string) bool {
	if len(t) < minTokenLen || len(t) > maxTokenLen {
		return false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (r *Responder) set(token, keyAuth string) error {
	if !validToken(token) {
		return errors.New("acme: a challenge token outside its form")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.pending[token]; !ok && len(r.pending) >= MaxPending {
		return errors.New("acme: too many challenges at once")
	}
	r.pending[token] = keyAuth
	return nil
}

func (r *Responder) remove(token string) {
	r.mu.Lock()
	delete(r.pending, token)
	r.mu.Unlock()
}

// Pending is how many challenges the responder answers now.
func (r *Responder) Pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending)
}

// ServeHTTP answers GET and HEAD ChallengePath<token>.
func (r *Responder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	token, ok := strings.CutPrefix(req.URL.Path, ChallengePath)
	if !ok || !validToken(token) {
		http.NotFound(w, req)
		return
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.mu.Lock()
	keyAuth, found := r.pending[token]
	r.mu.Unlock()
	if !found {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if req.Method == http.MethodGet {
		_, _ = w.Write([]byte(keyAuth))
	}
}
