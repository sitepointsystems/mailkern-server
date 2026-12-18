package spam

import (
	"html"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
)

// BayesText is what the learning filter reads of a message (M6.1): the decoded subject, the From field's
// addresses, the text of each text/plain and text/html body that is not an attachment (HTML as the text a reader
// sees), and each attachment's name and type. Bodies are decoded within MaxPartScan per part and MaxScan per
// message, as for the rules; bayes.Tokenize then reads at most bayes.MaxText of it all.
func BayesText(in Input) (bayes.Text, error) {
	s := &scan{in: in, budget: MaxScan, decoded: map[int][]byte{}}
	m := in.Message
	var t bayes.Text
	if m.Subject != nil {
		t.Subject = m.Subject.Decoded
	}
	if m.From != nil {
		for _, a := range m.From.Addresses {
			if len(t.From) >= bayes.MaxAddresses {
				break
			}
			t.From = append(t.From, a.Addr)
		}
	}
	left := bayes.MaxText
	for _, i := range s.leaves() {
		p := m.Parts[i]
		if attachment(p) {
			if len(t.Attachments) < bayes.MaxAttachments {
				t.Attachments = append(t.Attachments, bayes.Attachment{Name: filename(p), Type: p.ContentType.Type + "/" + p.ContentType.Subtype})
			}
			continue
		}
		if p.ContentType.Type != "text" || left <= 0 {
			continue
		}
		var text string
		switch p.ContentType.Subtype {
		case "plain":
			text = string(s.body(i))
		case "html":
			text = visibleText(s.body(i), left)
		default:
			continue
		}
		if s.err != nil {
			return bayes.Text{}, s.err
		}
		if len(text) > left {
			text = text[:left] // Tokenize keeps to whole runes
		}
		left -= len(text)
		t.Bodies = append(t.Bodies, text)
	}
	return t, nil
}

// visibleText is the text a reader sees in HTML, at most limit bytes: tags become white space and entities are
// decoded.
func visibleText(b []byte, limit int) string {
	var out strings.Builder
	tokens(b, func(t token) {
		if out.Len() >= limit {
			return
		}
		if t.tag != "" {
			out.WriteByte(' ')
			return
		}
		text := html.UnescapeString(string(t.text))
		out.WriteString(text[:min(len(text), limit-out.Len())])
	})
	return out.String()
}

// The learning filter's rules (M6.1): one of them fires when a tenant's database has passed its floor and is
// sure enough of the message, either way. Their scores are a guess until real mail flows (section 9), as the
// other rules' are. The ham rules are below zero, as in SpamAssassin, but small: they cannot outweigh GTUBE, a
// block or a failed DMARC policy.
var BayesRules = []Rule{
	{Name: "bayes_99", Score: 35, About: "the learning filter is at least 99% sure it is spam"},
	{Name: "bayes_95", Score: 25, About: "the learning filter is at least 95% sure it is spam"},
	{Name: "bayes_80", Score: 15, About: "the learning filter is at least 80% sure it is spam"},
	{Name: "bayes_60", Score: 5, About: "the learning filter leans towards spam (60%)"},
	{Name: "bayes_05", Score: -5, About: "the learning filter is at least 95% sure it is not spam"},
	{Name: "bayes_00", Score: -10, About: "the learning filter is at least 99% sure it is not spam"},
}

// BayesHit is the rule a classification fires, if any: none when it is not scored or had no tokens to go by.
func BayesHit(c bayes.Classification) (Hit, bool) {
	if !c.Scored || c.Clues == 0 {
		return Hit{}, false
	}
	var name string
	switch p := c.Probability; {
	case p >= 0.99:
		name = "bayes_99"
	case p >= 0.95:
		name = "bayes_95"
	case p >= 0.80:
		name = "bayes_80"
	case p >= 0.60:
		name = "bayes_60"
	case p <= 0.01:
		name = "bayes_00"
	case p <= 0.05:
		name = "bayes_05"
	default:
		return Hit{}, false
	}
	for _, r := range BayesRules {
		if r.Name == name {
			return Hit{Rule: r.Name, Score: r.Score}, true
		}
	}
	return Hit{}, false
}
