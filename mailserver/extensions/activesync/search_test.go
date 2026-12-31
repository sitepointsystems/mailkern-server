// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// indexMessages puts messages of the mailbox into its word index, the newest first, until it holds n.
func (c *mailClient) indexMessages(n int) {
	c.t.Helper()
	if err := testHost(c.h).Index(c.mh.Mailbox(), n); err != nil {
		c.t.Fatal(err)
	}
}

// answer is what a Search or Find gave: the items of the Range, how many there are in all, and the files it opened.
type answer struct {
	status, total, rng string
	ids                []string
	opens              int64
}

func (c *mailClient) search(free, rng string, extra ...*Node) answer {
	c.t.Helper()
	and := E("Search:And", append([]*Node{T("AirSync:Class", "Email"), T("Search:FreeText", free)}, extra...)...)
	before := testHost(c.h).BlobOpens()
	_, out := c.post("Search", E("Search:Search", E("Search:Store", T("Search:Name", "Mailbox"), E("Search:Query", and),
		E("Search:Options", T("Search:Range", rng)))))
	st := out.Child("Search:Response").Child("Search:Store")
	a := answer{status: st.ChildText("Search:Status"), total: st.ChildText("Search:Total"), rng: st.ChildText("Search:Range"), opens: testHost(c.h).BlobOpens() - before}
	for _, r := range st.childrenOrNil() {
		if r.Name == "Search:Result" && r.ChildText("Search:LongId") != "" {
			a.ids = append(a.ids, r.ChildText("Search:LongId"))
		}
	}
	return a
}

func (c *mailClient) find(free, rng string) answer {
	c.t.Helper()
	before := testHost(c.h).BlobOpens()
	_, out := c.post("Find", E("Find:Find", T("Find:SearchId", "s1"), E("Find:ExecuteSearch", E("Find:MailBoxSearchCriterion",
		E("Find:Query", T("AirSync:Class", "Email"), T("Find:FreeText", free)), E("Find:Options", T("Find:Range", rng))))))
	resp := out.Child("Find:Response")
	a := answer{status: out.ChildText("Find:Status"), total: resp.ChildText("Find:Total"), rng: resp.ChildText("Find:Range"), opens: testHost(c.h).BlobOpens() - before}
	for _, r := range resp.childrenOrNil() {
		if r.Name == "Find:Result" {
			a.ids = append(a.ids, r.ChildText("AirSync:ServerId"))
		}
	}
	return a
}

// Search and Find match as Email/query (docs/SEARCH-INDEX.md, decision D15), and the same without an index, with one
// that is half built and with a whole one. With that, only the results are opened, to show them, and the messages that
// have the words of a phrase.
func TestSearchMatching(t *testing.T) {
	c := newMailClient(t)
	now := time.Now()
	mail := func(days int, folder, subject, body string) string {
		return itemID(c.ids[folder], c.add(folder, plainMessage(subject, body), now.AddDate(0, 0, -days), 0).UID)
	}
	report := mail(1, "INBOX", "Kvartalsrapport", "The annual report on the budget.")
	lunch := mail(2, "Archive", "Lunch", "Report back: annual lunch.")
	city := mail(3, "INBOX", "Plan", "Budget for the city.")
	html := itemID(c.ids["INBOX"], c.add("INBOX", htmlOnlyMessage("Page", "<p class=\"blue\">Fish &amp; chips</p>"), now.AddDate(0, 0, -4), 0).UID)
	for _, n := range []int{0, 2, 4} {
		c.indexMessages(n)
		for _, tc := range []struct {
			text    string
			want    []string
			phrases int // messages with the words of its phrase
		}{
			{"kvart", []string{report}, 0},
			{"rapport", nil, 0}, // inside a word
			{"REPORT annual", []string{report, lunch}, 0},
			{`"annual report"`, []string{report}, 2},
			{`"annual report" kvart`, []string{report}, 1},
			{"annual lunch carol", []string{lunch}, 0}, // in three fields
			{"budget", []string{report, city}, 0},
			{"phone@mail", []string{report, lunch, city, html}, 0},
			{"chips", []string{html}, 0},
			{"blue", nil, 0},
			{"--", nil, 0}, // no word
		} {
			for name, a := range map[string]answer{"Search": c.search(tc.text, "0-9"), "Find": c.find(tc.text, "0-9")} {
				if a.status != "1" || a.total != strconv.Itoa(len(tc.want)) || !slices.Equal(a.ids, tc.want) {
					t.Errorf("%d indexed, %s %s: %+v, want %v", n, name, tc.text, a, tc.want)
				}
				if want := int64(len(tc.want) + tc.phrases); n == 4 && a.opens != want {
					t.Errorf("%s %s: %d files opened, want %d", name, tc.text, a.opens, want)
				}
			}
		}
	}
	for _, text := range []string{"", "  ", strings.Repeat("word ", 17), strings.Repeat("x", maxSearchText+1)} {
		if s, f := c.search(text, "0-9"), c.find(text, "0-9"); s.status != searchProtocol || f.status != findBadRequest {
			t.Errorf("%q: Search %q and Find %q", text, s.status, f.status)
		}
	}
	if a := c.search(strings.Repeat("annual ", 16), "0-9"); a.status != searchOK || a.total != "2" {
		t.Errorf("16 words: %+v", a)
	}
}

// A phrase is looked for in the newest messages only, when more have its words than one search reads.
func TestSearchPhraseLimit(t *testing.T) {
	old := maxPhraseReads
	maxPhraseReads = 3
	t.Cleanup(func() { maxPhraseReads = old })
	c := newMailClient(t)
	var newest []string
	for i := range 6 {
		m := c.add("INBOX", plainMessage("x", "The annual report."), time.Now().AddDate(0, 0, -i), 0)
		if i < 3 {
			newest = append(newest, itemID(c.ids["INBOX"], m.UID))
		}
	}
	c.indexMessages(6)
	if a := c.search(`"annual report"`, "0-9"); a.total != "3" || !slices.Equal(a.ids, newest) {
		t.Errorf("%+v, want %v", a, newest)
	}
}

// In a mailbox of more than 5,000 messages, where Search and Find once stopped, the oldest message is found, the total
// counts every one, and the last Range can be asked for. The messages the index does not hold yet count as well.
func TestSearchMoreThan5000Messages(t *testing.T) {
	const messages = 5_120
	c := newMailClient(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	msgs := make([]ext.Message, messages) // the first is the oldest
	var wg sync.WaitGroup
	const writers = 32 // each message waits for the disk
	for w := range writers {
		wg.Go(func() {
			for i := w; i < messages; i += writers {
				body := "everyone"
				if i == 0 {
					body = "everyone projektplan"
				}
				m, err := c.mh.Append(c.mh.Inbox(), strings.NewReader("Subject: s\r\n\r\n"+body+"\r\n"), start.Add(time.Duration(i)*time.Minute), 0, nil)
				if err != nil {
					t.Error(err)
					return
				}
				msgs[i] = m
			}
		})
	}
	if wg.Wait(); t.Failed() {
		return
	}
	id := func(i int) string { return itemID(c.ids["INBOX"], msgs[i].UID) }
	for _, indexed := range []int{messages - 50, messages} {
		c.indexMessages(indexed)
		read := int64(messages - indexed)
		for name, run := range map[string]func(text, rng string) answer{
			"Search": func(text, rng string) answer { return c.search(text, rng) }, "Find": c.find,
		} {
			if a := run("projekt", "0-9"); a.total != "1" || !slices.Equal(a.ids, []string{id(0)}) || a.opens != read+1 {
				t.Errorf("%d indexed, %s of the oldest: %+v", indexed, name, a)
			}
			a := run("everyone", "5118-5127")
			if a.total != strconv.Itoa(messages) || a.rng != "5118-5119" || !slices.Equal(a.ids, []string{id(1), id(0)}) || a.opens != read+2 {
				t.Errorf("%d indexed, %s of every message: %+v", indexed, name, a)
			}
		}
	}
}
