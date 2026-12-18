// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sieve

import (
	"strings"
	"unicode/utf8"
)

// Comparators (RFC 4790 and RFC 5051) and the match types :is, :contains and :matches (RFC 5228, 2.7.1).

type comparator int

const (
	cmpASCIICase comparator = iota
	cmpOctet
	cmpUnicodeCase
)

var comparators = map[string]comparator{"i;ascii-casemap": cmpASCIICase, "i;octet": cmpOctet, "i;unicode-casemap": cmpUnicodeCase}

type matchType string

const (
	matchIs       matchType = "is"
	matchContains matchType = "contains"
	matchMatches  matchType = "matches"
)

// fold is the form in which the comparator compares a string. i;unicode-casemap folds case without normalising.
func (c comparator) fold(s string) string {
	switch c {
	case cmpASCIICase:
		return asciiLower(s)
	case cmpUnicodeCase:
		return strings.ToLower(strings.ToUpper(s))
	}
	return s
}

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// matches reports whether value matches key under the matcher. Each comparison costs budget the bytes it reads,
// and a :matches pattern every step it takes; a comparison that would pass the budget answers false with the budget
// below zero.
func (m matcher) matches(value, key string, budget *int) bool {
	*budget -= len(value) + len(key)
	if *budget < 0 {
		return false
	}
	v, k := m.cmp.fold(value), m.cmp.fold(key)
	switch m.match {
	case matchContains:
		return strings.Contains(v, k)
	case matchMatches:
		return glob(v, k, m.cmp == cmpOctet, budget)
	}
	return v == k
}

// glob matches a :matches pattern: "*" any run, "?" one character (one octet with i;octet), a backslash takes the
// next character as it is. It backtracks only to the last star, so a pattern costs at most the product of the two
// lengths, and each step is taken from budget.
func glob(s, pattern string, octets bool, budget *int) bool {
	type item struct {
		kind byte // 'l' a literal, '?' one character, '*' a run
		r    string
	}
	var pat []item
	for i := 0; i < len(pattern); {
		c := pattern[i]
		switch {
		case c == '*':
			if len(pat) == 0 || pat[len(pat)-1].kind != '*' {
				pat = append(pat, item{kind: '*'})
			}
			i++
		case c == '?':
			pat = append(pat, item{kind: '?'})
			i++
		default:
			if c == '\\' && i+1 < len(pattern) {
				i++
			}
			n := 1
			if !octets {
				_, n = utf8.DecodeRuneInString(pattern[i:])
			}
			pat = append(pat, item{kind: 'l', r: pattern[i : i+n]})
			i += n
		}
	}
	step := func(at int) int { // the length of the character at s[at]
		if octets {
			return 1
		}
		_, n := utf8.DecodeRuneInString(s[at:])
		return n
	}
	si, pi := 0, 0
	starP, starS := -1, 0
	for si < len(s) {
		if *budget--; *budget < 0 {
			return false
		}
		if pi < len(pat) {
			switch it := pat[pi]; it.kind {
			case '*':
				starP, starS = pi, si
				pi++
				continue
			case '?':
				si += step(si)
				pi++
				continue
			default:
				if strings.HasPrefix(s[si:], it.r) {
					si += len(it.r)
					pi++
					continue
				}
			}
		}
		if starP < 0 {
			return false
		}
		starS += step(starS)
		si, pi = starS, starP+1
	}
	for pi < len(pat) && pat[pi].kind == '*' {
		pi++
	}
	return pi == len(pat)
}
