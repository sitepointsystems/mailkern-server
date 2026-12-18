// Package spam scores a received message and decides what happens to it (docs/MAILSERVER.md section 4, stages
// 9, 10 and 12; M1.11): our own rule set over the parsed message (package mimeparse) and what the SMTP session
// learnt (SPF, DMARC, the envelope), GTUBE, the total score and the outcome against the thresholds.
//
// Scores are in tenths of a point, so sums are exact. Each rule scores 0.1 to 5; GTUBE scores 1000, above any
// threshold a policy may set, so it always gives the top outcome that is on. The scores are a guess until real
// mail flows; every verdict records each rule that fired.
package spam

import (
	"errors"
	"strconv"
)

// Score is a number of tenths of a point.
type Score int

// String writes the score with one decimal, such as "7.5".
func (s Score) String() string {
	sign := ""
	if s < 0 {
		sign, s = "-", -s
	}
	return sign + strconv.Itoa(int(s)/10) + "." + strconv.Itoa(int(s)%10)
}

// Outcome is what happens to the message.
type Outcome string

// The outcomes, mildest first (section 4, "Outcomes per tenant policy").
const (
	Accept     Outcome = "accept"     // the Inbox
	Tag        Outcome = "tag"        // the Junk folder
	Quarantine Outcome = "quarantine" // held outside the mailbox
	Reject     Outcome = "reject"     // 550 5.7.1 in the session; nothing stored
)

// Off is a threshold that is switched off.
const Off Score = -1

// MaxThreshold is the highest a threshold may be: below GTUBE's score, so GTUBE always reaches the top outcome
// that is on.
const MaxThreshold Score = 9999

// GTUBEScore is GTUBE's score: 1000 points.
const GTUBEScore Score = 10000

// Thresholds are the scores from which each outcome applies; Off switches one off.
type Thresholds struct {
	Tag, Quarantine, Reject Score
}

// DefaultThresholds are 5, 10 and 15 points.
var DefaultThresholds = Thresholds{Tag: 50, Quarantine: 100, Reject: 150}

// Validate checks that each threshold is off or from 0.1 to 999.9 points, and that those on rise with the
// outcome.
func (t Thresholds) Validate() error {
	last := Score(0)
	for _, s := range []Score{t.Tag, t.Quarantine, t.Reject} {
		if s == Off {
			continue
		}
		if s < 1 || s > MaxThreshold {
			return errors.New("spam: a threshold is from 0.1 to 999.9 points, or off")
		}
		if s <= last {
			return errors.New("spam: the thresholds must rise from tag to quarantine to reject")
		}
		last = s
	}
	return nil
}

// Decide gives the outcome of a score: the strictest one that is on and whose threshold it reaches.
func (t Thresholds) Decide(s Score) Outcome {
	switch {
	case t.Reject != Off && s >= t.Reject:
		return Reject
	case t.Quarantine != Off && s >= t.Quarantine:
		return Quarantine
	case t.Tag != Off && s >= t.Tag:
		return Tag
	}
	return Accept
}

// Hit is one rule that fired.
type Hit struct {
	Rule  string
	Score Score
}

// Result is a message's score and the rules that made it.
type Result struct {
	Score Score
	Hits  []Hit
}
