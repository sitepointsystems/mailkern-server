// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import "strings"

// The domains looked up. A domain is a plain host name: ASCII letters, digits and hyphens in labels of 1 to 63,
// at least two labels, at most 253 bytes, and a last label that is not all digits (so no IP literal). Nothing else
// can reach logo.dev's URL: no path, query, port, user part or scheme. Names under the special-use and private
// endings (.local, .internal, .arpa and the like) are never sent.

// MaxDomain is the longest domain name.
const MaxDomain = 253

// private are the endings that are never a brand on the internet (RFC 6761, RFC 6762, RFC 8375, ICANN's .internal,
// and names in common private use).
var private = map[string]bool{
	"local": true, "internal": true, "arpa": true, "localhost": true, "test": true, "example": true, "invalid": true,
	"onion": true, "home": true, "lan": true, "corp": true, "localdomain": true, "intranet": true, "private": true,
	"alt": true,
}

// Plain reads s as a domain name, lower case and without a final dot. ok is false for anything that is not a
// plain host name on the internet.
func Plain(s string) (string, bool) {
	s = strings.TrimSuffix(strings.ToLower(s), ".")
	if s == "" || len(s) > MaxDomain {
		return "", false
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return "", false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return "", false
		}
		for i := 0; i < len(l); i++ {
			if c := l[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", false
			}
		}
	}
	last := labels[len(labels)-1]
	if private[last] || strings.Trim(last, "0123456789") == "" {
		return "", false
	}
	return s, true
}

// twoPart are the common endings of two labels under which names are registered (co.uk, com.au, co.jp and the
// like): a short built-in list, the owner's choice of 2026-12-18 (question 1811) over the whole public suffix list.
// A name under an ending not in it is cut to its last two labels; a rare miss costs one lookup more.
var twoPart = map[string]bool{}

func init() {
	for _, e := range strings.Fields(`
		co.uk org.uk me.uk ltd.uk plc.uk net.uk ac.uk gov.uk sch.uk nhs.uk police.uk
		com.au net.au org.au edu.au gov.au asn.au id.au
		co.nz net.nz org.nz ac.nz govt.nz geek.nz kiwi.nz
		co.jp ne.jp or.jp ac.jp go.jp gr.jp ed.jp lg.jp
		co.kr ne.kr or.kr ac.kr go.kr re.kr
		com.cn net.cn org.cn gov.cn edu.cn ac.cn
		com.hk net.hk org.hk edu.hk gov.hk
		com.tw net.tw org.tw edu.tw gov.tw
		com.sg net.sg org.sg edu.sg gov.sg
		com.my net.my org.my edu.my gov.my
		co.in net.in org.in firm.in gen.in ind.in ac.in edu.in gov.in
		co.id or.id ac.id go.id web.id
		co.th in.th ac.th go.th or.th
		com.ph net.ph org.ph edu.ph gov.ph
		com.vn net.vn org.vn edu.vn gov.vn
		com.pk net.pk org.pk edu.pk gov.pk
		com.bd net.bd org.bd edu.bd gov.bd
		com.lk org.lk edu.lk gov.lk
		co.il org.il net.il ac.il gov.il muni.il
		com.tr net.tr org.tr edu.tr gov.tr k12.tr
		com.sa net.sa org.sa edu.sa gov.sa
		com.eg net.eg org.eg edu.eg gov.eg
		com.qa net.qa org.qa edu.qa gov.qa
		com.kw net.kw org.kw edu.kw gov.kw
		com.bh net.bh org.bh edu.bh gov.bh
		com.om net.om org.om edu.om gov.om
		co.ae net.ae org.ae ac.ae gov.ae
		co.za net.za org.za ac.za gov.za web.za
		com.ng net.ng org.ng edu.ng gov.ng
		co.ke or.ke ac.ke go.ke
		co.tz or.tz ac.tz go.tz
		co.ug or.ug ac.ug go.ug
		com.gh org.gh edu.gh gov.gh
		co.ma net.ma org.ma ac.ma gov.ma
		com.br net.br org.br edu.br gov.br art.br
		com.ar net.ar org.ar edu.ar gob.ar
		com.mx net.mx org.mx edu.mx gob.mx
		com.co net.co org.co edu.co gov.co
		com.pe net.pe org.pe edu.pe gob.pe
		com.ve net.ve org.ve edu.ve gob.ve
		com.ec net.ec org.ec edu.ec gob.ec
		com.uy net.uy org.uy edu.uy gub.uy
		com.py net.py org.py edu.py gov.py
		com.bo net.bo org.bo edu.bo gob.bo
		gob.cl
		com.do net.do org.do edu.do gob.do
		com.gt net.gt org.gt edu.gt gob.gt
		co.cr or.cr ac.cr go.cr
		com.pa net.pa org.pa edu.pa gob.pa
		com.ua net.ua org.ua edu.ua gov.ua in.ua
		com.ru net.ru org.ru
		com.pl net.pl org.pl edu.pl gov.pl
		com.gr net.gr org.gr edu.gr gov.gr
		com.cy net.cy org.cy ac.cy gov.cy
		com.mt net.mt org.mt edu.mt gov.mt
		co.at or.at ac.at gv.at
		com.es nom.es org.es edu.es gob.es
		com.pt org.pt edu.pt gov.pt
		co.hu org.hu
		com.ro org.ro
		co.rs org.rs edu.rs
		com.hr
		co.no
		co.ve
	`) {
		twoPart[e] = true
	}
}

// Registrable is the part of a plain domain name under which it is registered, the name logo.dev knows the brand
// by: mail.example.com is example.com, and www.example.co.uk is example.co.uk.
func Registrable(d string) string {
	labels := strings.Split(d, ".")
	n := len(labels)
	if n <= 2 {
		return d
	}
	if twoPart[labels[n-2]+"."+labels[n-1]] {
		return strings.Join(labels[n-3:], ".")
	}
	return labels[n-2] + "." + labels[n-1]
}

// Lookup is the domain an address's domain is looked up as: Plain, then Registrable. ok is false for a domain that
// is never sent.
func Lookup(domain string) (string, bool) {
	d, ok := Plain(domain)
	if !ok {
		return "", false
	}
	r := Registrable(d)
	if twoPart[r] {
		return "", false // co.uk itself is no brand
	}
	return r, true
}
