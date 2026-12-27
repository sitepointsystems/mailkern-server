// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A mailbox of another tenant cannot be reached by any tool, not by its account, its folder's id or its message's id:
// they answer as ones that do not exist (#2268, and the write tools of #2269).
func TestMCPReachesNoOtherTenant(t *testing.T) {
	ts, sub := submitServer(t)
	withMCP(t, ts)
	own := ts.handle(t, mbOne)
	mine := put(t, own, own.Inbox(), simple("ann@example.com", userOne, "Plan of mine", "Tue, 01 Dec 2026 10:00:00 +0000", "my own words"), time.Now(), 0)
	h := ts.handle(t, otherTenant)
	folder, err := h.CreateFolder("Faraway")
	if err != nil {
		t.Fatal(err)
	}
	// a draft that one@ could send, were it its own
	theirs := put(t, h, folder.ID, simple(userOne, "outside@example.net", "Faraway plan", "Tue, 01 Dec 2026 11:00:00 +0000", "faraway words"), time.Now(), store.FlagDraft)

	if got := foundIDs(ts.toolOK(t, "mail_messages_search", `{}`)); !slices.Equal(got, []string{mine}) {
		t.Errorf("search: %v", got)
	}
	if got := foundIDs(ts.toolOK(t, "mail_messages_search", `{"text":"faraway"}`)); len(got) != 0 {
		t.Errorf("the other tenant's mail is found: %v", got)
	}
	if got := asJSON(ts.toolOK(t, "mail_folders_list", `{}`)); strings.Contains(got, "Faraway") || strings.Contains(got, mailboxID(folder.ID)) {
		t.Errorf("folders: %s", got)
	}

	ts.sameAsUnknown(t, theirs, "e"+strings.Repeat("0", len(theirs)-1))
	for tool, args := range map[string]string{"mail_messages_search": `{"folder":"ID"}`, "mail_messages_move": `{"ids":["` + mine + `"],"folder":"ID"}`} {
		want := ts.toolFails(t, tool, strings.ReplaceAll(args, "ID", "Mnothing"), "not_found")
		if got := ts.toolFails(t, tool, strings.ReplaceAll(args, "ID", mailboxID(folder.ID)), "not_found"); asJSON(got) != asJSON(want) {
			t.Errorf("%s: %v", tool, got)
		}
	}
	for _, tool := range mcpTools { // none takes an account, whatever else it takes
		ts.toolFails(t, tool.name, `{"accountId":"`+acct(otherTenant)+`"}`, "invalidArguments")
	}
	if len(sub.sent) != 0 {
		t.Errorf("%d sent", len(sub.sent))
	}
	if m, err := h.Messages(folder.ID); err != nil || len(m) != 1 || m[0].Flags != store.FlagDraft {
		t.Errorf("the other tenant's message changed: %v %v", m, err)
	}
}
