package dkim

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Algorithms.
const (
	RSASHA256     = "rsa-sha256"
	Ed25519SHA256 = "ed25519-sha256"
)

// RSA key sizes: verifiers take 1024 to 4096 bits (RFC 8301, section 3.2); our own keys are 2048.
const (
	minRSABits     = 1024
	maxRSABits     = 4096
	minSignRSABits = 2048
)

// ParsePrivateKey reads a PKCS #8 private key, DER, RSA or Ed25519, as the control plane hands it over.
func ParsePrivateKey(der []byte) (crypto.Signer, error) {
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, errors.New("dkim: the private key is not PKCS #8")
	}
	switch k := k.(type) {
	case *rsa.PrivateKey:
		if b := k.N.BitLen(); b < minRSABits || b > maxRSABits {
			return nil, fmt.Errorf("dkim: an RSA key of %d bits", b)
		}
		return k, nil
	case ed25519.PrivateKey:
		return k, nil
	}
	return nil, errors.New("dkim: the private key is neither RSA nor Ed25519")
}

// AlgorithmOf is the signing algorithm for a key; an error for a key we do not sign with.
func AlgorithmOf(k crypto.Signer) (string, error) {
	switch k := k.(type) {
	case *rsa.PrivateKey:
		if k.N.BitLen() < minSignRSABits || k.N.BitLen() > maxRSABits {
			return "", fmt.Errorf("dkim: will not sign with an RSA key of %d bits", k.N.BitLen())
		}
		return RSASHA256, nil
	case ed25519.PrivateKey:
		return Ed25519SHA256, nil
	}
	return "", errors.New("dkim: the key is neither RSA nor Ed25519")
}

// PublicKeyRecord is the TXT record that publishes a key (RFC 6376, 3.6.1; RFC 8463, 4.2): the RSA key as a
// SubjectPublicKeyInfo, the Ed25519 key as its 32 bytes.
func PublicKeyRecord(k crypto.Signer) (string, error) {
	switch pub := k.Public().(type) {
	case *rsa.PublicKey:
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			return "", err
		}
		return "v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(der), nil
	case ed25519.PublicKey:
		return "v=DKIM1; k=ed25519; p=" + base64.StdEncoding.EncodeToString(pub), nil
	}
	return "", errors.New("dkim: the key is neither RSA nor Ed25519")
}

// keyRecord is a parsed key record.
type keyRecord struct {
	keyType string // "rsa" or "ed25519"
	key     crypto.PublicKey
	revoked bool
	strict  bool // t=s: i= must be d= exactly
}

var errRevoked = errors.New("dkim: the key is revoked (empty p=)")

// parseKeyRecord parses a key record (RFC 6376, 3.6.1). Unknown tags are ignored, as the RFC says.
func parseKeyRecord(txt string) (keyRecord, error) {
	if len(txt) > maxKeyRecord {
		return keyRecord{}, errors.New("dkim: the key record is too long")
	}
	tags, err := parseTags(txt)
	if err != nil {
		return keyRecord{}, errors.New("dkim: the key record is malformed")
	}
	if len(tags) > 0 && tags[0].name == "v" && tags[0].value != "DKIM1" {
		return keyRecord{}, errors.New("dkim: the key record's version is not DKIM1")
	}
	m := tagMap(tags)
	for i, t := range tags {
		if t.name == "v" && i != 0 {
			return keyRecord{}, errors.New("dkim: v= is not the first tag of the key record")
		}
	}
	rec := keyRecord{keyType: "rsa"}
	if k, ok := m["k"]; ok {
		rec.keyType = strings.ToLower(k)
	}
	if h, ok := m["h"]; ok && !listHas(h, "sha256") {
		return keyRecord{}, errors.New("dkim: the key record does not allow sha256")
	}
	if s, ok := m["s"]; ok && !listHas(s, "*") && !listHas(s, "email") {
		return keyRecord{}, errors.New("dkim: the key record is not for email")
	}
	if t, ok := m["t"]; ok && listHas(t, "s") {
		rec.strict = true
	}
	p, ok := m["p"]
	if !ok {
		return keyRecord{}, errors.New("dkim: the key record has no p=")
	}
	p = stripFWS(p)
	if p == "" {
		rec.revoked = true
		return rec, errRevoked
	}
	raw, err := base64.StdEncoding.DecodeString(p)
	if err != nil {
		return keyRecord{}, errors.New("dkim: the key record's p= is not base64")
	}
	switch rec.keyType {
	case "rsa":
		pub, err := x509.ParsePKIXPublicKey(raw)
		if err != nil {
			// some publish a bare PKCS #1 key
			if pk, err2 := x509.ParsePKCS1PublicKey(raw); err2 == nil {
				pub = pk
			} else {
				return keyRecord{}, errors.New("dkim: the key record's RSA key cannot be read")
			}
		}
		rk, ok := pub.(*rsa.PublicKey)
		if !ok {
			return keyRecord{}, errors.New("dkim: the key record's key is not RSA")
		}
		if b := rk.N.BitLen(); b < minRSABits || b > maxRSABits {
			return keyRecord{}, fmt.Errorf("dkim: an RSA key of %d bits", b)
		}
		rec.key = rk
	case "ed25519":
		if len(raw) != ed25519.PublicKeySize {
			return keyRecord{}, errors.New("dkim: the Ed25519 key is not 32 bytes")
		}
		rec.key = ed25519.PublicKey(raw)
	default:
		return keyRecord{}, errors.New("dkim: unknown key type " + rec.keyType)
	}
	return rec, nil
}

// listHas reports whether a colon-separated list holds v, in any case.
func listHas(list, v string) bool {
	for _, e := range strings.Split(list, ":") {
		if strings.EqualFold(strings.TrimSpace(e), v) {
			return true
		}
	}
	return false
}
