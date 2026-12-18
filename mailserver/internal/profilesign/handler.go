package profilesign

import (
	"bytes"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Path is the internal call: POST the profile (an XML property list), get back the SignedData in DER.
const Path = "/internal/v1/profiles/sign"

// ContentType is the type of the answer, and of a signed profile wherever it is served (Apple's own type for
// .mobileconfig files; a device opens it as a profile, signed or not).
const ContentType = "application/x-apple-aspen-config"

// Certificate is where the signing certificate comes from: the ACME manager's current one or the configured
// files. An error means there is none to sign with now (ACME has not got one yet); the call then answers 503.
type Certificate func() (*tls.Certificate, error)

// Handler serves Path with the service token. Only a configuration profile is signed: an XML property list whose
// top level says PayloadType Configuration. The key of a certificate browsers trust is not for signing anything
// else, even for a caller with the token.
func Handler(cert Certificate, token string, now func() time.Time, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		if r.URL.Path != Path {
			problem(w, http.StatusNotFound, "not_found")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			problem(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxContent+1))
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) || len(body) > MaxContent {
			problem(w, http.StatusRequestEntityTooLarge, "too_large")
			return
		}
		if err != nil || !IsProfile(body) {
			problem(w, http.StatusBadRequest, "not_a_profile")
			return
		}
		if cert == nil {
			problem(w, http.StatusServiceUnavailable, "signing_unavailable")
			return
		}
		c, err := cert()
		if err != nil || c == nil {
			problem(w, http.StatusServiceUnavailable, "signing_unavailable")
			return
		}
		signed, err := Sign(body, c, now(), nil)
		if err != nil {
			if log != nil {
				log.Warn("a profile could not be signed", "error", err.Error())
			}
			problem(w, http.StatusServiceUnavailable, "signing_unavailable")
			return
		}
		w.Header().Set("Content-Type", ContentType)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(signed)
	})
}

// IsProfile reports whether b looks like an Apple configuration profile: an XML property list (UTF-8, no
// document type other than Apple's plist one, no entity declarations) whose text names PayloadType Configuration.
// It is a gate against signing other things, not a parser: the device reads the profile.
func IsProfile(b []byte) bool {
	s := string(b)
	if !strings.HasPrefix(s, `<?xml version="1.0" encoding="UTF-8"?>`) || !strings.Contains(s, "<plist version=\"1.0\">") || !strings.HasSuffix(strings.TrimSpace(s), "</plist>") {
		return false
	}
	if strings.Contains(s, "<!ENTITY") || bytes.IndexByte(b, 0) >= 0 {
		return false
	}
	// The top-level dictionary's keys are indented by one tab, as the control plane writes them (and Apple's tools).
	return strings.Contains(s, "\n\t<key>PayloadType</key>\n\t<string>Configuration</string>\n")
}

func problem(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}
