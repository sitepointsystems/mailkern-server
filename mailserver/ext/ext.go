// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package ext is the mail server's extension API (#1427, S2): the contract between mk-mail's core and an extension
// built into the same binary.
//
// An extension is a Go package that implements Extension and registers itself, usually from an init function:
//
//	func init() { ext.Register(myExtension{}) }
//
// A distribution is a main package that imports the core's server and the extensions it wants, and calls
// server.Main. The core checks each registered extension's manifest, refuses one built for another major version
// of this API (with a log line, and the daemon goes on without it), and starts the others with a Host: what the core
// lends an extension. An extension that does not start is left out the same way; nothing it mounted is served.
//
// What the API offers: since 1.0, a logger, its own settings in the environment (MK_EXT_<NAME>_*), HTTP paths on the
// JMAP listener, calls on the internal port under /internal/v1/ext/<name>/ behind the service token, logins for the
// protocols it declares, a settings namespace of its own in each mailbox, the submission path, sending as another
// mailbox, and the tenant directory; since 1.1 (#1427 S3, stores.go), the mail store, the calendars with their
// to-dos, the address books, the out-of-office reply, their change notifications and a key of its own; since 1.2
// (#1427 S5, setup.go), what the control plane shows and answers for it (a device list, Autodiscover, Apple profile
// kinds), and taking over settings and a key the core kept before the extension existed (Legacy). Notes are
// messages in the mail store, in the format of package applenote. mk-mail lists the started extensions' manifests
// at GET /internal/v1/extensions.
//
// The formats an extension reads and writes are public packages of the core too: ical, vcard, mimeparse, mailtext,
// imip, applenote and sendas.
//
// Versioning: APIVersion is major.minor. A minor version only adds; a breaking change comes only with a new major,
// announced one release ahead. The core starts an extension built for its own major and any minor.
//
// Package exttest is the contract suite every extension can run, and an in-memory Host for its own tests.
package ext

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
)

// APIVersion is a version of this API: major.minor.
type APIVersion struct {
	Major, Minor int
}

// API is the version of this API the core serves. An extension puts it in its manifest's API, so the version it was
// built against is recorded when it is compiled.
var API = APIVersion{Major: 1, Minor: 2}

func (v APIVersion) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// MarshalText writes the version as "major.minor", as /internal/v1/extensions shows it.
func (v APIVersion) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// Compatible reports whether the core, which serves API, can start an extension built for v: the same major. A
// minor newer than the core's is accepted too (the extension then may find a Host call it expects missing at build
// time, never at run time).
func Compatible(v APIVersion) error {
	if v.Major != API.Major {
		return fmt.Errorf("%w: built for API %s, this core serves API %s", ErrAPIMajor, v, API)
	}
	return nil
}

// Extension is what an extension implements.
type Extension interface {
	// Manifest describes the extension. The core reads it once, before Start.
	Manifest() Manifest
	// Start begins the extension's work with what the host lends it. It mounts its paths and its internal calls and
	// returns; work that lasts runs in goroutines that end with ctx. An error leaves the extension out: nothing it
	// mounted is served, and the daemon goes on without it.
	Start(ctx context.Context, host Host) error
	// Stop ends the extension's work at shutdown, within ctx. It is called only after a Start that returned nil.
	Stop(ctx context.Context) error
}

// Manifest is what an extension says about itself.
type Manifest struct {
	// Name is the extension's name (ValidName): its namespace in the environment, the internal port and the mailbox
	// settings.
	Name string `json:"name"`
	// Version is the extension's own version, such as "1.4.2"; shown, never compared.
	Version string `json:"version"`
	// API is the version of this API the extension was built for: ext.API at its build.
	API APIVersion `json:"api"`
	// Protocols are the login protocols the extension adds, which a mailbox can be allowed (Host.Logins).
	Protocols []Protocol `json:"protocols"`
	// Paths are the HTTP paths it mounts on the JMAP listener (Host.MountHTTP; ValidPath).
	Paths []string `json:"paths"`
	// Internal are the internal calls it serves: the first segment after /internal/v1/ext/<name>/ (ValidKey).
	Internal []string `json:"internal"`
	// Setup is what the control plane shows and answers for the extension (API 1.2, setup.go); nil for nothing.
	Setup *Setup `json:"setup,omitempty"`
}

// Protocol is a login protocol an extension adds.
type Protocol struct {
	// Name is the protocol's name (ValidName), the value in a mailbox's protocols.
	Name string `json:"name"`
	// Label is the protocol's name for people, such as "Example sync".
	Label string `json:"label"`
	// Statement is shown next to the protocol's switch in the control plane; empty for none.
	Statement string `json:"statement"`
}

// Host is what the core lends an extension. Every call is safe for concurrent use.
type Host interface {
	// Logger is the daemon's log, with the extension's name on every line.
	Logger() *slog.Logger
	// Env reads MK_EXT_<NAME>_<key>, NAME being the extension's name in upper case. key is upper-case letters,
	// digits and underscores (ValidEnvKey); any other key reads "". Nothing outside the namespace can be read.
	Env(key string) string
	// MountHTTP serves path on the JMAP listener (behind the proxy, on the mail host names): exactly path, or, when
	// path ends in "/", everything under it. The path must be in the manifest; it is served once Start returned nil.
	// Only during Start. ErrUnavailable: the JMAP listener is off, and the path is not served.
	MountHTTP(path string, handler http.Handler) error
	// MountInternal serves handler at /internal/v1/ext/<name>/ on the internal port, where only requests with the
	// service token arrive and only the calls in the manifest are passed on (others are 404). The request's path is
	// the full path. Only during Start. ErrUnavailable: there is no internal API (no control plane).
	MountInternal(handler http.Handler) error
	// Logins checks logins for one of the manifest's protocols with the control plane.
	Logins(protocol string) (Logins, error)
	// Settings is one document in the extension's own namespace of a mailbox's settings. key is ValidKey.
	Settings(mailbox Mailbox, key string) (Setting, error)
	// Submit sends a message down the submission path: the recipient checks, the limits, DKIM signing and the
	// outbound path port 587 uses. A refusal is a *SubmitRefusal. ErrUnavailable: there is no submission path.
	Submit(ctx context.Context, s Submission) error
	// MaySendAs reports whether viewer may send as address, another mailbox (a shared mailbox it is a member of, or
	// one that granted it the right); false without sharing.
	MaySendAs(viewer Mailbox, address string) bool
	// Directory is one tenant's directory of mailboxes; never another tenant's.
	Directory(tenant string) Directory

	// API 1.1 (stores.go)

	// Mail opens a mailbox's mail store, making the mailbox with its default folders on first use. ErrInvalid: a
	// mailbox of the wrong form.
	Mail(mailbox Mailbox) (Mail, error)
	// Calendars are the calendars and to-do lists; ErrUnavailable without the CalDAV listener.
	Calendars() (Calendars, error)
	// Contacts are the address books; ErrUnavailable without the CalDAV listener.
	Contacts() (Contacts, error)
	// Vacation is a mailbox's out-of-office reply.
	Vacation(mailbox Mailbox) (Vacation, error)
	// OnChange calls f, from then on, with the mailbox of every change of its mail, calendars, to-dos or address
	// books, whoever made it. f is called with a store's lock held: it must return at once and never call the Host.
	// Only during Start.
	OnChange(f func(Mailbox)) error
	// Key is a secret of the extension's own, at least 32 bytes, the same at every start of the daemon and never
	// logged, to key what the extension hands out (such as tokens). ErrUnavailable: the core has no secret to derive
	// it from (it runs without the control plane).
	Key() ([]byte, error)
}

// Mailbox is a mailbox in the store: its tenant's and its own store id.
type Mailbox struct {
	Tenant string `json:"tenant"`
	ID     string `json:"id"`
}

// Account is a mailbox a login opened.
type Account struct {
	Address string
	// Aliases are the mailbox's other addresses, lower case: with Address, the senders it may send as.
	Aliases []string
	// Tenant is the tenant's public id, for logs.
	Tenant  string
	Mailbox Mailbox
}

// Logins checks logins for one protocol.
type Logins interface {
	// Check checks a login. remote is the client's address, passed on for the control plane's records. The errors
	// are ErrBadLogin, ErrNotOn, ErrRefused and ErrUnavailable.
	Check(ctx context.Context, username, password string, remote netip.Addr) (Account, error)
}

// Setting is one settings document. Each Write replaces it whole; a crash leaves the old or the new one.
type Setting interface {
	// Read reads the document; one never written gives ErrNoSetting.
	Read() ([]byte, error)
	// Write replaces it. At most MaxSetting bytes.
	Write(data []byte) error
}

// MaxSetting is the largest settings document.
const MaxSetting = 4 << 20

// Submission is a message for the submission path.
type Submission struct {
	// Account is the mailbox that sends; From must be its address, an alias, or one it may send as.
	Account Account
	From    string
	To      []string
	Message []byte
}

// SubmitRefusal is a message the submission path did not take.
type SubmitRefusal struct {
	// Recipients are the refused recipients with their SMTP replies, when the refusal was per recipient.
	Recipients map[string]string
	// Reply and Code are the SMTP reply, when the whole message was refused.
	Reply string
	Code  int
	// Temporary: trying again later may succeed.
	Temporary bool
}

func (r *SubmitRefusal) Error() string {
	if r.Reply != "" {
		return "ext: the message was refused: " + r.Reply
	}
	return fmt.Sprintf("ext: %d recipients were refused", len(r.Recipients))
}

// Directory is one tenant's mailboxes.
type Directory interface {
	// Search finds at most max mailboxes whose address or alias matches query.
	Search(ctx context.Context, query string, max int) ([]DirEntry, error)
}

// DirEntry is a mailbox in a tenant's directory.
type DirEntry struct {
	Address string
	Aliases []string
}

// The errors of the Host and of Logins.Check. ErrUnavailable: the part is off, or cannot be reached now.
// ErrNotDeclared: a path, protocol or call not in the manifest. ErrInvalid: a key, path or mailbox of the wrong form.
// ErrReserved: a name or protocol the core keeps for itself.
var (
	ErrUnavailable = errors.New("ext: not available now")
	ErrNotDeclared = errors.New("ext: not declared in the extension's manifest")
	ErrInvalid     = errors.New("ext: not valid")
	ErrNoSetting   = errors.New("ext: the setting was never written")
	ErrBadLogin    = errors.New("ext: the address or the password is wrong")
	ErrNotOn       = errors.New("ext: the protocol is not turned on for this mailbox")
	ErrRefused     = errors.New("ext: the mailbox may not log in now (paused or suspended)")
	ErrDuplicate   = errors.New("ext: an extension of this name is registered already")
	ErrAPIMajor    = errors.New("ext: built for another major version of the API")
	ErrReserved    = errors.New("ext: the core keeps this name for itself")
)

// The registry: the extensions built into this binary.
var (
	registryMu sync.Mutex
	registry   []Extension
)

// Register adds an extension to the binary's registry; an extension calls it from its init function. It panics on
// a nil extension: that is a mistake in the build, as is a second registration of the same name, which the core
// reports at start.
func Register(e Extension) {
	if e == nil {
		panic("ext: Register of a nil extension")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	registry = append(registry, e)
}

// Registered returns the registered extensions, in the order they registered.
func Registered() []Extension {
	registryMu.Lock()
	defer registryMu.Unlock()
	return append([]Extension(nil), registry...)
}

// reservedProtocols are the core's protocols, which no extension may declare.
var reservedProtocols = []string{"imap", "pop3", "smtp", "jmap", "caldav", "carddav"}

// reservedNames are extension names no extension may take.
var reservedNames = []string{}

// CheckManifest reports the first thing in m that is not valid: the name, the protocols, the paths and the internal
// calls (each of its form, none twice). It does not check the API version (Compatible does).
func CheckManifest(m Manifest) error {
	if !ValidName(m.Name) {
		return fmt.Errorf("%w: the name %q (a lower-case letter, then up to 31 lower-case letters and digits)", ErrInvalid, m.Name)
	}
	if contains(reservedNames, m.Name) {
		return fmt.Errorf("%w: the name %q", ErrReserved, m.Name)
	}
	if len(m.Version) > 64 || !printable(m.Version) {
		return fmt.Errorf("%w: the version of %s", ErrInvalid, m.Name)
	}
	seen := map[string]bool{}
	for _, p := range m.Protocols {
		switch {
		case !ValidName(p.Name):
			return fmt.Errorf("%w: the protocol %q of %s", ErrInvalid, p.Name, m.Name)
		case contains(reservedProtocols, p.Name):
			return fmt.Errorf("%w: the protocol %q of %s", ErrReserved, p.Name, m.Name)
		case seen[p.Name]:
			return fmt.Errorf("%w: the protocol %q of %s is declared twice", ErrInvalid, p.Name, m.Name)
		case p.Label == "" || len(p.Label) > 64 || !printable(p.Label) || len(p.Statement) > 2000 || !printable(p.Statement):
			return fmt.Errorf("%w: the label or the statement of the protocol %q of %s", ErrInvalid, p.Name, m.Name)
		}
		seen[p.Name] = true
	}
	for i, p := range m.Paths {
		if !ValidPath(p) {
			return fmt.Errorf("%w: the path %q of %s", ErrInvalid, p, m.Name)
		}
		for _, q := range m.Paths[:i] {
			if Overlap(p, q) {
				return fmt.Errorf("%w: the paths %q and %q of %s overlap", ErrInvalid, q, p, m.Name)
			}
		}
	}
	seen = map[string]bool{}
	for _, c := range m.Internal {
		if !ValidKey(c) || seen[c] {
			return fmt.Errorf("%w: the internal call %q of %s", ErrInvalid, c, m.Name)
		}
		seen[c] = true
	}
	return checkSetup(m)
}

// ValidName reports whether s is an extension's or a protocol's name: a lower-case letter, then up to 31 lower-case
// letters and digits.
func ValidName(s string) bool {
	if len(s) == 0 || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// ValidKey reports whether s is a settings key or an internal call's name: a lower-case letter or digit, then up to
// 63 lower-case letters, digits and hyphens.
func ValidKey(s string) bool {
	if len(s) == 0 || len(s) > 64 || s[0] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// ValidEnvKey reports whether s is a key for Host.Env: an upper-case letter, then up to 63 upper-case letters,
// digits and underscores.
func ValidEnvKey(s string) bool {
	if len(s) == 0 || len(s) > 64 || s[0] < 'A' || s[0] > 'Z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// EnvName is the environment variable Host.Env reads for an extension's key: MK_EXT_<NAME>_<KEY>.
func EnvName(extension, key string) (string, bool) {
	if !ValidName(extension) || !ValidEnvKey(key) {
		return "", false
	}
	return "MK_EXT_" + strings.ToUpper(extension) + "_" + key, true
}

// ValidPath reports whether s is a path an extension may mount: "/" and then segments of letters, digits and "-._~",
// none empty, "." or "..", at most 128 bytes; a final "/" mounts everything under it. "/" alone is not one.
func ValidPath(s string) bool {
	if len(s) < 2 || len(s) > 128 || s[0] != '/' {
		return false
	}
	segs := strings.Split(strings.TrimSuffix(s[1:], "/"), "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0) {
				return false
			}
		}
	}
	return true
}

// Overlap reports whether two mount paths could serve the same request: the same path, or one a subtree ("/" at the
// end) the other is under. Case is ignored, as the proxy in front may ignore it.
func Overlap(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	under := func(p, tree string) bool {
		return strings.HasSuffix(tree, "/") && (strings.HasPrefix(p, tree) || p == strings.TrimSuffix(tree, "/"))
	}
	return a == b || under(a, b) || under(b, a)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// printable: no control characters and valid text, so a manifest's strings are safe in logs and pages.
func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 && r != '\n' || r == 0x7f || r == 0xfffd {
			return false
		}
	}
	return true
}
