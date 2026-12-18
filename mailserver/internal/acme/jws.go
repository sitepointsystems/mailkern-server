package acme

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
)

// JWS signing for ACME (RFC 8555 section 6.2, RFC 7515): ES256 over P-256 only, the flattened JSON serialization,
// the account key as "jwk" for newAccount and its URL as "kid" afterwards. Our own code over crypto/ecdsa.

var b64 = base64.RawURLEncoding

// jwk is the account key as a JSON Web Key (RFC 7517). Its fields are in the order RFC 7638 needs for the thumbprint.
type jwk struct {
	Crv string `json:"crv"`
	Kty string `json:"kty"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// checkKey accepts only an ECDSA key on P-256: the one algorithm this client signs with.
func checkKey(k *ecdsa.PrivateKey) error {
	if k == nil || k.Curve != elliptic.P256() {
		return errors.New("acme: the key must be ECDSA on P-256")
	}
	return nil
}

func publicJWK(pub *ecdsa.PublicKey) (jwk, error) {
	raw, err := pub.Bytes() // 0x04 || X || Y, each 32 bytes
	if err != nil || len(raw) != 65 {
		return jwk{}, errors.New("acme: the key cannot be encoded")
	}
	return jwk{Crv: "P-256", Kty: "EC", X: b64.EncodeToString(raw[1:33]), Y: b64.EncodeToString(raw[33:])}, nil
}

// Thumbprint is the RFC 7638 thumbprint of the account key, base64url: the second half of every key authorization.
func Thumbprint(pub *ecdsa.PublicKey) (string, error) {
	k, err := publicJWK(pub)
	if err != nil {
		return "", err
	}
	// The members in lexicographic order without white space, which is how encoding/json writes this struct.
	data, err := json.Marshal(k)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return b64.EncodeToString(sum[:]), nil
}

// KeyAuthorization is what the HTTP-01 resource answers for token (RFC 8555 section 8.1).
func KeyAuthorization(token string, pub *ecdsa.PublicKey) (string, error) {
	tp, err := Thumbprint(pub)
	if err != nil {
		return "", err
	}
	return token + "." + tp, nil
}

type protected struct {
	Alg   string `json:"alg"`
	Nonce string `json:"nonce"`
	URL   string `json:"url"`
	JWK   *jwk   `json:"jwk,omitempty"`
	KID   string `json:"kid,omitempty"`
}

// jwsBody is a flattened JWS.
type jwsBody struct {
	Protected string `json:"protected"`
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

// sign makes the request body for url. payload nil is a POST-as-GET (an empty payload); kid empty puts the key in.
func sign(key *ecdsa.PrivateKey, kid, nonce, url string, payload []byte) ([]byte, error) {
	h := protected{Alg: "ES256", Nonce: nonce, URL: url, KID: kid}
	if kid == "" {
		k, err := publicJWK(&key.PublicKey)
		if err != nil {
			return nil, err
		}
		h.JWK = &k
	}
	hdr, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	body := jwsBody{Protected: b64.EncodeToString(hdr)}
	if payload != nil {
		body.Payload = b64.EncodeToString(payload)
	}
	sum := sha256.Sum256([]byte(body.Protected + "." + body.Payload))
	der, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		return nil, fmt.Errorf("acme: %w", err)
	}
	var rs struct{ R, S *big.Int }
	if rest, err := asn1.Unmarshal(der, &rs); err != nil || len(rest) != 0 {
		return nil, errors.New("acme: the signature cannot be read")
	}
	// JWS wants R and S as two fixed 32-byte big-endian numbers (RFC 7518 section 3.4).
	sig := make([]byte, 64)
	rs.R.FillBytes(sig[:32])
	rs.S.FillBytes(sig[32:])
	body.Signature = b64.EncodeToString(sig)
	return json.Marshal(body)
}
