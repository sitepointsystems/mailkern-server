// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/relay"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// envOutboundSpoolDir is the outbound spool's directory (#1553), or "off".
const envOutboundSpoolDir = "MK_MAIL_OUTBOUND_SPOOL_DIR"

// withSpools is /healthz's spool with the outbound spool under outbound, when it is on, and the forwards to outside
// addresses under forward (#1755).
type withSpools struct {
	spool.Status
	Outbound *spool.OutboundStatus `json:"outbound,omitempty"`
	Forward  forwardStatus         `json:"forward"`
}

// openOutboundSpool opens the outbound spool next to the inbound one (or where MK_MAIL_OUTBOUND_SPOOL_DIR says), lets
// the relay spool into it and makes its worker. It returns nils when the setting is off.
func openOutboundSpool(getenv func(string) string, inboundDir string, r *relay.Relay, send relay.Sender, reports relay.Reporter,
	journal *trace.Journal, hostname string, log *slog.Logger) (*spool.Outbound, *relay.Spooler, error) {
	dir := setting("", getenv(envOutboundSpoolDir), filepath.Join(filepath.Dir(inboundDir), "outbound"))
	if dir == off {
		log.Info("outbound spool off: a sending path that does not answer is a 451")
		return nil, nil, nil
	}
	o, err := spool.NewOutbound(spool.DefaultOutboundConfig(dir), log)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", envOutboundSpoolDir, err)
	}
	var tracer trace.Recorder // a nil *trace.Journal would be a non-nil interface
	if journal != nil {
		tracer = journal
	}
	w, err := relay.NewSpooler(o, send, reports, tracer, hostname, log)
	if err != nil {
		return nil, nil, err
	}
	r.SetSpool(o)
	return o, w, nil
}
