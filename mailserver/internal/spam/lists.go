package spam

import (
	"errors"
	"slices"
	"strings"
)

// Limits of the allow and block lists (M1.11 part 3), as the control plane keeps them.
const (
	// MaxListEntries is the most entries a tenant has in all its lists, its mailboxes' included.
	MaxListEntries = 200
	// MaxListEntry is the longest entry: an address (local part and domain) or a domain.
	MaxListEntry = 254
)

// ListVerdict is what a recipient's lists say about a message's senders.
type ListVerdict string

const (
	// Unlisted is a message no list names: the score decides.
	Unlisted ListVerdict = ""
	// Allowed is a sender on an allow list: accepted into the Inbox whatever its score, unless it carries GTUBE.
	// DMARC p=reject was applied before (smtpd), so an allow-list entry cannot pass a forged author.
	Allowed ListVerdict = "allow"
	// Blocked is a sender on a block list: rejected, as a reject outcome of the policy is.
	Blocked ListVerdict = "block"
)

// List is one level of lists: entries in lower case, each an address ("user@example.com") or a domain
// ("example.com", which names its subdomains too).
type List struct {
	Allow, Block []string
}

// Lists are a recipient's lists (docs/MAILSERVER.md section 4, "Allow and block lists"): its mailbox's and its
// tenant's. The mailbox's decide first; within a level, block wins over allow.
type Lists struct {
	Mailbox, Tenant List
}

// Verdict is what the lists say about a message whose senders are the envelope sender and the addresses of its
// From field (in any case; empty ones are skipped). Any of them on a list counts.
func (l Lists) Verdict(senders []string) ListVerdict {
	clean := make([]string, 0, len(senders))
	for _, s := range senders {
		if s = strings.ToLower(s); s != "" && !slices.Contains(clean, s) {
			clean = append(clean, s)
		}
	}
	for _, level := range []List{l.Mailbox, l.Tenant} {
		if listed(level.Block, clean) {
			return Blocked
		}
		if listed(level.Allow, clean) {
			return Allowed
		}
	}
	return Unlisted
}

// Empty reports whether no level has an entry.
func (l Lists) Empty() bool {
	return len(l.Mailbox.Allow)+len(l.Mailbox.Block)+len(l.Tenant.Allow)+len(l.Tenant.Block) == 0
}

func listed(entries, senders []string) bool {
	for _, s := range senders {
		at := strings.LastIndexByte(s, '@')
		domain := s[at+1:]
		for _, e := range entries {
			if strings.IndexByte(e, '@') >= 0 {
				if e == s {
					return true
				}
			} else if domain == e || strings.HasSuffix(domain, "."+e) {
				return true
			}
		}
	}
	return false
}

// ValidListEntry reports whether e may be an entry: lower case printable ASCII without spaces, quotes, angle
// brackets, slashes, backslashes, commas, semicolons or parentheses (nothing JSON escapes, so 200 entries fit a
// 64 KiB answer), at most MaxListEntry bytes; an address has one @ with something on each side, and every domain
// has a dot inside, no empty label and no leading or trailing dot.
func ValidListEntry(e string) bool {
	if e == "" || len(e) > MaxListEntry || e != strings.ToLower(e) {
		return false
	}
	for i := 0; i < len(e); i++ {
		if c := e[i]; c < 0x21 || c > 0x7e || strings.IndexByte(`"<>\/,;()`, c) >= 0 {
			return false
		}
	}
	domain := e
	if at := strings.IndexByte(e, '@'); at >= 0 {
		if at == 0 || strings.Count(e, "@") != 1 {
			return false
		}
		domain = e[at+1:]
	}
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return false
	}
	return true
}

// CheckLists checks lists as received: valid entries, none twice within a level, at most MaxListEntries in all.
func CheckLists(l Lists) error {
	n := 0
	for _, level := range []List{l.Mailbox, l.Tenant} {
		seen := map[string]bool{}
		for _, e := range slices.Concat(level.Allow, level.Block) {
			if !ValidListEntry(e) {
				return errors.New("spam: a list entry is not an address or a domain")
			}
			if seen[e] {
				return errors.New("spam: a list entry is on a level twice")
			}
			seen[e] = true
			n++
		}
	}
	if n > MaxListEntries {
		return errors.New("spam: too many list entries")
	}
	return nil
}

// DecideListed is a recipient's outcome with its list verdict: block rejects, allow accepts unless the message
// carries GTUBE (which then goes by the thresholds, as it always reaches the strictest outcome on), and an
// unlisted message goes by the thresholds.
func (t Thresholds) DecideListed(res Result, v ListVerdict) Outcome {
	switch v {
	case Blocked:
		return Reject
	case Allowed:
		if !res.HasGTUBE() {
			return Accept
		}
	}
	return t.Decide(res.Score)
}

// HasGTUBE reports whether the GTUBE rule fired.
func (r Result) HasGTUBE() bool {
	return slices.ContainsFunc(r.Hits, func(h Hit) bool { return h.Rule == "gtube" })
}
