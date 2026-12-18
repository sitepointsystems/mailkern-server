// Package bayes is mk-mail's learning filter (docs/MAILSERVER.md, section 4 stage 11 and section 7 M6; M6.1):
// our own Bayesian classifier, with
//
//   - a token database per tenant (db.go): for each token, the number of trained spam and ham messages that held
//     it, and the number of messages trained of each kind. Tokens are kept as 64 bits of a SHA-256, never as the
//     words themselves, so the file holds no text of anyone's mail;
//   - the tokens of a message (tokenize.go), within limits;
//   - the Robinson-Fisher combination of the tokens' spam probabilities (classify.go), as in Gary Robinson's
//     "A Statistical Approach to the Spam Problem" and the chi-squared combining of SpamBayes;
//   - a floor: no score until the tenant has trained at least Floor.Spam spam and Floor.Ham ham messages;
//   - the tenants' databases on disk through the store, a few of them held in memory (tenants.go);
//   - the ledger of the messages the users judged (ledger.go, M6.2), so each counts once.
//
// Training from the users' Junk and Not-junk actions is package training; the score in the verdict is
// spam.BayesHit, asked per recipient by the SMTP server (M6.2).
package bayes

import (
	"crypto/sha256"
	"encoding/binary"
)

// Token is one token of a message: the first 64 bits of a SHA-256 of its text. 64 bits keep the chance of two
// tokens of one tenant sharing a value negligible, and SHA-256 keeps a sender from choosing words that land on
// another token's counts.
type Token uint64

// HashToken is the Token of a token's text.
func HashToken(s string) Token {
	h := sha256.New()
	h.Write([]byte("mailkern bayes v1\x00"))
	h.Write([]byte(s))
	var sum [sha256.Size]byte
	return Token(binary.BigEndian.Uint64(h.Sum(sum[:0])[:8]))
}
