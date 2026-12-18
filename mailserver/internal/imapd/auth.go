package imapd

import (
	"context"
	"errors"
	"net/netip"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Account is a mailbox a login opened.
type Account struct {
	Address string
	Tenant  string // the tenant's public id or store id, for logs only
	Mailbox store.Mailbox
}

// Authenticator checks a login: the mailbox file (package directory) or the control plane (package
// controlplane), adapted by the daemon. It never logs the password.
type Authenticator interface {
	Authenticate(ctx context.Context, username, password string, remote netip.Addr) (Account, error)
}

// The answers an Authenticator gives besides an account. Any other error counts as ErrUnavailable.
var (
	// ErrBadLogin: the address or the password is wrong (NO [AUTHENTICATIONFAILED]).
	ErrBadLogin = errors.New("imapd: the address or the password is wrong")
	// ErrUnavailable: the login could not be checked now (NO [UNAVAILABLE]); it does not count as a failure.
	ErrUnavailable = errors.New("imapd: logins cannot be checked now")
)

// Refused is a right password whose mailbox may not log in now: its tenant suspended, the mailbox paused or
// IMAP not allowed for it (NO [AUTHORIZATIONFAILED]). Reason is for the log.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return "imapd: login refused: " + r.Reason }

// Limits of a login's parts.
const (
	maxUsername = 254
	maxPassword = 1024
)
