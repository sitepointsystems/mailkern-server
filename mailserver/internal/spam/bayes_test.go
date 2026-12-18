package spam

import (
	"bytes"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

func bayesText(t *testing.T, msg string) bayes.Text {
	t.Helper()
	m, err := mimeparse.Parse(strings.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	text, err := BayesText(Input{Message: m, File: bytes.NewReader([]byte(msg)), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// M6.1: what the learning filter reads of a message.
func TestBayesText(t *testing.T) {
	msg := "From: Sender <sender@example.org>\r\nSubject: =?utf-8?q?Gr=C3=BC=C3=9Fe_and_a_prize?=\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nPlain w=C3=B8rds here\r\n" +
		"--b\r\nContent-Type: text/html\r\n\r\n<p>Html &amp; <b>bold</b><script>hidden()</script></p>\r\n" +
		"--b\r\nContent-Type: application/pdf; name=Report.PDF\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte("%PDF secretword")) + "\r\n" +
		"--b\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=notes.txt\r\n\r\nattachedword\r\n" +
		"--b--\r\n"
	got := bayesText(t, msg)
	if got.Subject != "Grüße and a prize" || !slices.Equal(got.From, []string{"sender@example.org"}) {
		t.Fatalf("%+v", got)
	}
	body := strings.Join(got.Bodies, "|")
	if !strings.Contains(body, "Plain wørds here") || !strings.Contains(body, "Html &") || !strings.Contains(body, "bold") {
		t.Fatalf("bodies %q", body)
	}
	for _, not := range []string{"hidden", "<p>", "secretword", "attachedword"} {
		if strings.Contains(body, not) {
			t.Fatalf("bodies hold %q: %q", not, body)
		}
	}
	want := []bayes.Attachment{{Name: "report.pdf", Type: "application/pdf"}, {Name: "notes.txt", Type: "text/plain"}}
	if !slices.Equal(got.Attachments, want) {
		t.Fatalf("attachments %+v", got.Attachments)
	}
}

// Text past the filter's budget is not handed on.
func TestBayesTextBudget(t *testing.T) {
	big := strings.Repeat("word ", bayes.MaxText/5+100)
	msg := "From: a@example.org\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\n" + big + "\r\n--b\r\nContent-Type: text/plain\r\n\r\nlate\r\n--b--\r\n"
	got := bayesText(t, msg)
	n := 0
	for _, b := range got.Bodies {
		n += len(b)
	}
	if n > bayes.MaxText || strings.Contains(strings.Join(got.Bodies, ""), "late") {
		t.Fatalf("%d bytes handed on", n)
	}
}

func TestBayesHit(t *testing.T) {
	for _, c := range []struct {
		c    bayes.Classification
		rule string
	}{
		{bayes.Classification{Probability: 1}, ""}, // not scored: below the floor
		{bayes.Classification{Scored: true, Probability: 0.5}, ""},
		{bayes.Classification{Scored: true, Probability: 1}, ""}, // no clues
		{bayes.Classification{Scored: true, Probability: 0.995, Clues: 5}, "bayes_99"},
		{bayes.Classification{Scored: true, Probability: 0.96, Clues: 5}, "bayes_95"},
		{bayes.Classification{Scored: true, Probability: 0.85, Clues: 5}, "bayes_80"},
		{bayes.Classification{Scored: true, Probability: 0.6, Clues: 5}, "bayes_60"},
		{bayes.Classification{Scored: true, Probability: 0.59, Clues: 5}, ""},
		{bayes.Classification{Scored: true, Probability: 0.06, Clues: 5}, ""},
		{bayes.Classification{Scored: true, Probability: 0.05, Clues: 5}, "bayes_05"},
		{bayes.Classification{Scored: true, Probability: 0.001, Clues: 5}, "bayes_00"},
	} {
		h, ok := BayesHit(c.c)
		if h.Rule != c.rule || ok != (c.rule != "") {
			t.Errorf("%+v: %+v %v", c.c, h, ok)
		}
	}
	// Each rule's score is within the rules' range, below zero only for ham, and never near a threshold alone.
	for _, r := range BayesRules {
		if r.Score == 0 || r.Score > 50 || r.Score < -10 || (r.Score < 0) != strings.HasPrefix(r.Name, "bayes_0") {
			t.Errorf("%s scores %s", r.Name, r.Score)
		}
	}
}
