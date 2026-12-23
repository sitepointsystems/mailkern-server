// Package health serves mk-mail's internal HTTP port: /healthz now, the internal API and metrics in later
// milestones (docs/MAILSERVER.md, sections 1 and 6). The port is for the container network only and is never
// published.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// Limits of the internal server. Nothing on this port needs more.
const (
	ReadHeaderTimeout = 5 * time.Second
	ReadTimeout       = 10 * time.Second
	WriteTimeout      = 10 * time.Second
	IdleTimeout       = 60 * time.Second
	MaxHeaderBytes    = 8 << 10 // 8 KiB
	ShutdownTimeout   = 10 * time.Second
)

// Status is the body of /healthz.
type Status struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	// Listeners is the mail listeners that are on, such as "smtp". With none on it is empty, not missing.
	Listeners []string `json:"listeners"`
	// Spool is the inbound spool's depth, when the daemon has a spool.
	Spool any `json:"spool,omitempty"`
	// Delivery is the delivery into mailboxes, when the daemon delivers.
	Delivery any `json:"delivery,omitempty"`
	// Trace is the mail trace's journal, when the daemon records one.
	Trace any `json:"trace,omitempty"`
	// Certificates is the ACME client's certificate for the mail ports, when it is on (M1.21).
	Certificates any `json:"certificates,omitempty"`
	// SearchIndexing is the indexer of the mailboxes' word indexes, when the daemon has a mail store.
	SearchIndexing any `json:"search_indexing,omitempty"`
	// VirusScanning is the virus scanner's state, when the daemon has a scanner (docs/VIRUS-SCANNING.md, section 5).
	// Its warnings never change Status: mk-mail itself is fine, and taking it out of service would stop all mail.
	VirusScanning any `json:"virus_scanning,omitempty"`
	// Changes is the control plane's change feed (#1548): cursor, last good poll, lag, failures and resets.
	Changes any `json:"changes,omitempty"`
	// DNSCheck is the connect-time checks on port 25 (#1554): the reverse DNS policy, the lookups skipped past the
	// cap on lookups in flight, and the IPs cached.
	DNSCheck any `json:"dnscheck,omitempty"`
	// DNSBL is the blocklists on port 25 (#1554): each zone's action, its queries today (UTC) and its alarm, when the
	// list answered with one of its error codes in the last day.
	DNSBL any `json:"dnsbl,omitempty"`
	// Backups is the last backup and the last restore check (#1719), when the daemon has a mail store. A late or failed
	// one never changes Status: mk-mail itself is fine, and taking it out of service would stop all mail.
	Backups any `json:"backups,omitempty"`
	// ErasureSweep is the daily sweep of leftovers (#1772): its alarm says that too much of the store is unknown to the
	// control plane, so it erased nothing. It never changes Status either.
	ErasureSweep any `json:"erasure_sweep,omitempty"`
}

// Info is what /healthz reports besides "ok".
type Info struct {
	Version   string
	Listeners []string
	// Spool, when set, is asked for the spool's status on each request.
	Spool func() any
	// Delivery, when set, is asked for the delivery's status on each request.
	Delivery func() any
	// Trace, when set, is asked for the trace journal's status on each request.
	Trace func() any
	// Challenges, when set, answers ACME HTTP-01 challenges under /.well-known/acme-challenge/ (M1.20); without it
	// that path is a plain 404 like any other.
	Challenges http.Handler
	// Certificates, when set, is asked for the certificate's status on each request.
	Certificates func() any
	// SearchIndexing, when set, is asked for the indexer's status on each request.
	SearchIndexing func() any
	// VirusScanning, when set, is asked for the virus scanner's state on each request.
	VirusScanning func() any
	// Changes, when set, is asked for the change feed's state on each request.
	Changes func() any
	// DNSCheck, when set, is asked for the connect-time checks' state on each request.
	DNSCheck func() any
	// DNSBL, when set, is asked for the blocklists' state on each request.
	DNSBL func() any
	// Backups, when set, is asked for the backup status on each request.
	Backups func() any
	// ErasureSweep, when set, is asked for the sweep's state on each request.
	ErasureSweep func() any
	// Internal, when set, serves mk-mail's internal API under /internal/v1/ (M1.11 part 3: the quarantine); it checks
	// the service token itself. Without it that path is a plain 404.
	Internal http.Handler
}

// Handler answers GET and HEAD /healthz with 200 and the status, any other method there with 405, and every
// other path with 404. listeners are the mail listeners that are on.
func Handler(version string, listeners ...string) http.Handler {
	return HandlerFor(Info{Version: version, Listeners: listeners})
}

// HandlerFor is Handler with everything the status can report.
func HandlerFor(info Info) http.Handler {
	mux := http.NewServeMux()
	if info.Internal != nil {
		mux.Handle("/internal/v1/", info.Internal)
	}
	if info.Challenges != nil {
		mux.Handle("/.well-known/acme-challenge/", info.Challenges)
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		st := Status{Status: "ok", Version: info.Version, Listeners: append([]string{}, info.Listeners...)}
		if info.Spool != nil {
			st.Spool = info.Spool()
		}
		if info.Delivery != nil {
			st.Delivery = info.Delivery()
		}
		if info.Certificates != nil {
			st.Certificates = info.Certificates()
		}
		if info.Trace != nil {
			st.Trace = info.Trace()
		}
		if info.SearchIndexing != nil {
			st.SearchIndexing = info.SearchIndexing()
		}
		if info.VirusScanning != nil {
			st.VirusScanning = info.VirusScanning()
		}
		if info.Changes != nil {
			st.Changes = info.Changes()
		}
		if info.DNSCheck != nil {
			st.DNSCheck = info.DNSCheck()
		}
		if info.DNSBL != nil {
			st.DNSBL = info.DNSBL()
		}
		if info.Backups != nil {
			st.Backups = info.Backups()
		}
		if info.ErasureSweep != nil {
			st.ErasureSweep = info.ErasureSweep()
		}
		body, err := json.Marshal(st)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(append(body, '\n'))
		}
	})
	return mux
}

// NewServer returns the internal HTTP server with its limits set; listeners go into the status.
func NewServer(version string, listeners ...string) *http.Server {
	return NewServerFor(Info{Version: version, Listeners: listeners})
}

// NewServerFor is NewServer with everything the status can report.
func NewServerFor(info Info) *http.Server {
	return &http.Server{
		Handler:           HandlerFor(info),
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
	}
}

// Serve serves on the listener until ctx ends, then shuts down gracefully. It returns nil after a clean
// shutdown and the server's error otherwise.
func Serve(ctx context.Context, srv *http.Server, ln net.Listener) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown: %w", err)
		}
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

// Probe asks http://addr/healthz and returns nil only for a 200 whose body says "ok". It is what
// `mk-mail healthcheck` runs, so the container's health check needs no curl in the image.
func Probe(ctx context.Context, addr string) error {
	client := &http.Client{
		Timeout: 3 * time.Second,
		// The probe never follows a redirect: /healthz answers itself or fails.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz answered %d", resp.StatusCode)
	}
	var s Status
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&s); err != nil {
		return fmt.Errorf("healthz body: %w", err)
	}
	if s.Status != "ok" {
		return fmt.Errorf("healthz status %q", s.Status)
	}
	return nil
}
