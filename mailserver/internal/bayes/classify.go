package bayes

import (
	"cmp"
	"errors"
	"math"
	"slices"
)

// Floor is the number of trained spam and ham messages a tenant needs before its database scores. Below it the
// counts say more about a few users' clicks than about the tenant's mail.
type Floor struct {
	Spam, Ham int
}

// DefaultFloor is 200 of each, the figure SpamAssassin and SpamBayes start from.
var DefaultFloor = Floor{Spam: 200, Ham: 200}

// The floor's range: a floor under MinFloor would let a handful of messages decide, and MaxFloor keeps the
// setting sane.
const (
	MinFloor = 20
	MaxFloor = 1_000_000
)

// Validate checks that both numbers are from MinFloor to MaxFloor.
func (f Floor) Validate() error {
	if f.Spam < MinFloor || f.Spam > MaxFloor || f.Ham < MinFloor || f.Ham > MaxFloor {
		return errors.New("bayes: the floor is from 20 to 1,000,000 messages of each kind")
	}
	return nil
}

// The combination's constants, those of SpamBayes.
const (
	// unknownStrength (s) and unknownProb (x) pull a token seen in few messages towards x (Robinson):
	// f(w) = (s·x + n·p(w)) / (s + n).
	unknownStrength = 0.45
	unknownProb     = 0.5
	// minStrength: a token whose f(w) is within this of 0.5 says nothing and is left out.
	minStrength = 0.1
	// MaxClues is the most tokens combined: the strongest ones.
	MaxClues = 150
)

// Classification is the filter's opinion of a message.
type Classification struct {
	// Scored is false below the floor: then Probability is 0.5 and means nothing.
	Scored bool
	// Probability is from 0 (ham) to 1 (spam); 0.5 is no opinion.
	Probability float64
	// Clues is the number of tokens combined; with none, Probability is 0.5.
	Clues int
}

type clue struct {
	tok      Token
	prob     float64
	strength float64
}

// Classify combines the strongest tokens' probabilities with Fisher's method, as SpamBayes does (Robinson-Fisher,
// "chi-squared combining"). For each token, p(w) = b/(b+g) where b and g are the shares of trained spam and ham
// messages that held it; f(w) pulls p(w) towards 0.5 when the token was seen in few messages. Tokens with f(w)
// within 0.1 of 0.5 are left out, and at most MaxClues of the rest, the farthest from 0.5, are combined:
//
//	S = 1 - C⁻¹(-2·Σ ln(1-f(w)), 2n)    H = 1 - C⁻¹(-2·Σ ln f(w), 2n)    I = (1 + S - H) / 2
//
// where C⁻¹ is the chi-squared distribution's survival function. I is near 1 for spam, near 0 for ham, and near
// 0.5 both when the message is unlike anything trained and when it has strong signs of both.
func (d *DB) Classify(tokens []Token, f Floor) Classification {
	if int(d.spam) < f.Spam || int(d.ham) < f.Ham || d.spam == 0 || d.ham == 0 {
		return Classification{Probability: 0.5}
	}
	nspam, nham := float64(d.spam), float64(d.ham)
	var clues []clue
	for _, t := range distinct(tokens) {
		sc, hc := d.counts(t)
		if sc == 0 && hc == 0 {
			continue
		}
		b := math.Min(1, float64(sc)/nspam)
		g := math.Min(1, float64(hc)/nham)
		p := b / (b + g)
		n := float64(sc) + float64(hc)
		fw := (unknownStrength*unknownProb + n*p) / (unknownStrength + n)
		if s := math.Abs(fw - 0.5); s >= minStrength {
			clues = append(clues, clue{t, fw, s})
		}
	}
	slices.SortFunc(clues, func(a, b clue) int {
		if c := cmp.Compare(b.strength, a.strength); c != 0 {
			return c
		}
		return cmp.Compare(a.tok, b.tok)
	})
	clues = clues[:min(len(clues), MaxClues)]
	return Classification{Scored: true, Probability: combine(clues), Clues: len(clues)}
}

// combine is Fisher's method over the clues' probabilities, each strictly between 0 and 1 (f(w) never reaches
// either end, as s is above zero), so the logarithms are finite.
func combine(clues []clue) float64 {
	if len(clues) == 0 {
		return 0.5
	}
	var lnSpam, lnHam float64
	for _, c := range clues {
		lnHam += math.Log(c.prob)
		lnSpam += math.Log1p(-c.prob)
	}
	v := 2 * len(clues)
	s := 1 - chi2Q(-2*lnSpam, v)
	h := 1 - chi2Q(-2*lnHam, v)
	return (1 + s - h) / 2
}

// chi2Q is the probability that a chi-squared variable with v degrees of freedom, v even, is at least x2: the
// closed form for even v, e^(-m)·Σ m^i/i! for i below v/2, with m = x2/2.
func chi2Q(x2 float64, v int) float64 {
	m := x2 / 2
	term := math.Exp(-m)
	sum := term
	for i := 1; i < v/2; i++ {
		term *= m / float64(i)
		sum += term
	}
	return math.Min(sum, 1)
}
