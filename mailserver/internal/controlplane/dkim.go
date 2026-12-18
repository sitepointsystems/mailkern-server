package controlplane

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dkim"
)

// DKIM keys (M2.2, docs/MAILSERVER.md section 1): GET /internal/v1/dkim-keys/{domain} answers the private keys
// to sign the domain's mail with. They are held in memory only, as parsed keys, for 15 minutes, and up to 60
// minutes while the control plane does not answer, so a submission can still be signed; they are never written
// to disk or logged, and an error never shows them.
//
// The control plane answers only keys whose DNS record it has found, newest per algorithm, so a signature
// always has a published key. No key at all is a valid answer: the domain's mail is then not signed.

const (
	dkimFresh     = 15 * time.Minute
	maxDKIMKeys   = 4
	maxPrivateB64 = 8 << 10
)

type wireDKIMKeys struct {
	Domain string `json:"domain"`
	Keys   []struct {
		Selector   string `json:"selector"`
		Algorithm  string `json:"algorithm"`
		PrivateKey string `json:"private_key"`
	} `json:"keys"`
}

// DKIMKeys returns the signing keys of a local domain; none when it has no published key.
func (c *Client) DKIMKeys(ctx context.Context, domain string) ([]dkim.Key, error) {
	domain = strings.ToLower(domain)
	now := c.now()
	if e, ok := c.dkim.get(domain); ok && now.Sub(e.at) < e.fresh {
		return e.val, e.err
	}
	if domain == "" || len(domain) > 253 || !printable(domain) || strings.Contains(domain, "@") {
		return nil, ErrNotLocal
	}
	status, body, err := c.do(ctx, http.MethodGet, "/internal/v1/dkim-keys/"+url.PathEscape(domain), nil)
	var keys []dkim.Key
	switch {
	case err == nil && status == http.StatusOK:
		keys, err = DecodeDKIMKeys(body, domain)
	case err == nil && status == http.StatusNotFound:
		err = problemError(body, map[string]error{"not_local": ErrNotLocal})
	case err == nil:
		err = fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	switch {
	case err == nil:
		c.dkim.put(domain, entry[[]dkim.Key]{val: keys, at: now, fresh: dkimFresh})
	case errors.Is(err, ErrNotLocal):
		c.dkim.put(domain, entry[[]dkim.Key]{err: err, at: now, fresh: negativeFresh})
	default:
		if e, ok := c.dkim.get(domain); ok && e.err == nil && now.Sub(e.at) < staleMax {
			return e.val, nil // the control plane is down: sign with the keys seen in the last hour
		}
	}
	return keys, err
}

// DecodeDKIMKeys reads and checks a DKIM keys answer for domain. A key that cannot be read makes the whole
// answer unusable: signing with only some of the keys would hide the fault.
func DecodeDKIMKeys(data []byte, domain string) ([]dkim.Key, error) {
	var w wireDKIMKeys
	if err := decodeStrict(data, &w); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Domain != domain || w.Keys == nil || len(w.Keys) > maxDKIMKeys {
		return nil, fmt.Errorf("%w: a bad DKIM keys answer", ErrUnavailable)
	}
	keys := make([]dkim.Key, 0, len(w.Keys))
	for _, k := range w.Keys {
		if k.Selector == "" || len(k.Selector) > 63 || k.Selector != strings.ToLower(k.Selector) || !printable(k.Selector) ||
			len(k.PrivateKey) > maxPrivateB64 {
			return nil, fmt.Errorf("%w: a bad DKIM key", ErrUnavailable)
		}
		der, err := base64.StdEncoding.DecodeString(k.PrivateKey)
		if err != nil {
			return nil, fmt.Errorf("%w: a DKIM key is not base64", ErrUnavailable)
		}
		priv, err := dkim.ParsePrivateKey(der)
		if err != nil {
			return nil, fmt.Errorf("%w: a DKIM key cannot be read", ErrUnavailable)
		}
		// the algorithm named must be the key's, and the key one we sign with
		if alg, err := dkim.AlgorithmOf(priv); err != nil || alg != k.Algorithm {
			return nil, fmt.Errorf("%w: a DKIM key does not match its algorithm", ErrUnavailable)
		}
		keys = append(keys, dkim.Key{Domain: domain, Selector: k.Selector, Private: priv})
	}
	if len(keys) > 0 {
		if _, err := dkim.NewSigner(keys); err != nil {
			return nil, fmt.Errorf("%w: a DKIM key's domain or selector is not a DNS name", ErrUnavailable)
		}
	}
	return keys, nil
}
