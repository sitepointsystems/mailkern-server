package pop3d

import (
	"context"
	"errors"
	"net/netip"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Account is a mailbox a login opened.
type Account struct {
	Address string
	Tenant  string // the tenant's public id or store id, for logs only
	Mailbox store.Mailbox
}

// Authenticator checks a login: the mailbox file or the control plane, adapted by the daemon. It never logs the
// password.
type Authenticator interface {
	Authenticate(ctx context.Context, username, password string, remote netip.Addr) (Account, error)
}

// The answers an Authenticator gives besides an account. Any other error counts as ErrUnavailable.
var (
	// ErrBadLogin: the address or the password is wrong (-ERR [AUTH]).
	ErrBadLogin = errors.New("pop3d: the address or the password is wrong")
	// ErrUnavailable: the login could not be checked now (-ERR [SYS/TEMP]); it does not count as a failure.
	ErrUnavailable = errors.New("pop3d: logins cannot be checked now")
)

// Refused is a right password whose mailbox may not log in now: its tenant suspended, the mailbox paused or POP3
// not allowed for it (-ERR [AUTH]). Reason is for the log.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return "pop3d: login refused: " + r.Reason }

// Limits of a login's parts.
const (
	maxUsername = 254
	maxPassword = 1024
)

// Locks holds the mailboxes that have a POP3 session: RFC 1939 gives a session the maildrop to itself, so a
// second POP3 login to the same mailbox gets -ERR [IN-USE]. IMAP sessions are not counted: what they expunge
// meanwhile is skipped by RETR and QUIT.
type Locks struct {
	mu   sync.Mutex
	held map[store.Mailbox]struct{}
}

// NewLocks returns an empty set.
func NewLocks() *Locks { return &Locks{held: map[store.Mailbox]struct{}{}} }

func (l *Locks) take(mb store.Mailbox) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.held[mb]; ok {
		return false
	}
	l.held[mb] = struct{}{}
	return true
}

func (l *Locks) release(mb store.Mailbox) {
	l.mu.Lock()
	delete(l.held, mb)
	l.mu.Unlock()
}
