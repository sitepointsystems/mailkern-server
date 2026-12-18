// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// The conversion of a Microsoft 365 contact (Graph's contact resource, v1.0) to a vCard 4.0 (RFC 6350), the version
// a card made over JMAP is stored in (#1147 S1):
//
//	displayName              FN (else the name's parts, the company, the first address)
//	surname, givenName, middleName, title, generation   N
//	nickName                 NICKNAME
//	yomiGivenName, yomiSurname, yomiCompanyName          X-PHONETIC-FIRST-NAME, -LAST-NAME, -ORG (Apple's)
//	companyName, department  ORG
//	jobTitle, profession     TITLE, ROLE
//	emailAddresses           EMAIL, the first PREF=1
//	businessPhones, homePhones, mobilePhone   TEL;TYPE=work,voice / home,voice / cell
//	homeAddress, businessAddress, otherAddress   ADR;TYPE=home / work / (none)
//	businessHomePage         URL;TYPE=work
//	birthday                 BDAY (a date; Outlook's year 1604, "no year", as --MMDD)
//	personalNotes            NOTE
//	categories               CATEGORIES
//	spouseName, children     RELATED;VALUE=text;TYPE=spouse / child
//	imAddresses              IMPP for one with a URI scheme (sip:...), else X-MS-IMADDRESS
//	assistantName, manager   X-MS-ASSISTANT, X-MS-MANAGER (Outlook's own names)
//	officeLocation, initials, fileAs   X-MS-OFFICE-LOCATION, X-MS-INITIALS, X-MS-FILE-AS
//	lastModifiedDateTime     REV
//	the contact's photo      PHOTO, a data: URI
//
// The UID is drawn from the contact's immutable id, so the same contact always makes the same card, and a card is
// the same bytes for the same contact and photo: what did not change at Microsoft is not written again. What the
// contact has no value for is left out. The name an address of emailAddresses shows is not kept: an address book
// has no place for it.

// contactFields are the fields a contact listing asks for.
const contactFields = "id,changeKey,lastModifiedDateTime,displayName,givenName,middleName,surname,nickName,title," +
	"generation,initials,yomiGivenName,yomiSurname,yomiCompanyName,fileAs,emailAddresses,imAddresses,businessPhones," +
	"homePhones,mobilePhone,jobTitle,companyName,department,officeLocation,profession,businessHomePage,assistantName," +
	"manager,homeAddress,businessAddress,otherAddress,birthday,personalNotes,spouseName,children,categories"

type wireAddress struct {
	Street          string `json:"street"`
	City            string `json:"city"`
	State           string `json:"state"`
	CountryOrRegion string `json:"countryOrRegion"`
	PostalCode      string `json:"postalCode"`
}

func (a *wireAddress) empty() bool {
	return a == nil || strings.TrimSpace(a.Street+a.City+a.State+a.CountryOrRegion+a.PostalCode) == ""
}

type wireContact struct {
	ID              string          `json:"id"`
	Removed         json.RawMessage `json:"@removed"`
	ChangeKey       string          `json:"changeKey"`
	LastModified    string          `json:"lastModifiedDateTime"`
	DisplayName     string          `json:"displayName"`
	GivenName       string          `json:"givenName"`
	MiddleName      string          `json:"middleName"`
	Surname         string          `json:"surname"`
	NickName        string          `json:"nickName"`
	Title           string          `json:"title"`
	Generation      string          `json:"generation"`
	Initials        string          `json:"initials"`
	YomiGivenName   string          `json:"yomiGivenName"`
	YomiSurname     string          `json:"yomiSurname"`
	YomiCompanyName string          `json:"yomiCompanyName"`
	FileAs          string          `json:"fileAs"`
	EmailAddresses  []wireEmail     `json:"emailAddresses"`
	IMAddresses     []string        `json:"imAddresses"`
	BusinessPhones  []string        `json:"businessPhones"`
	HomePhones      []string        `json:"homePhones"`
	MobilePhone     string          `json:"mobilePhone"`
	JobTitle        string          `json:"jobTitle"`
	CompanyName     string          `json:"companyName"`
	Department      string          `json:"department"`
	OfficeLocation  string          `json:"officeLocation"`
	Profession      string          `json:"profession"`
	BusinessHome    string          `json:"businessHomePage"`
	AssistantName   string          `json:"assistantName"`
	Manager         string          `json:"manager"`
	HomeAddress     *wireAddress    `json:"homeAddress"`
	BusinessAddress *wireAddress    `json:"businessAddress"`
	OtherAddress    *wireAddress    `json:"otherAddress"`
	Birthday        string          `json:"birthday"`
	PersonalNotes   string          `json:"personalNotes"`
	SpouseName      string          `json:"spouseName"`
	Children        []string        `json:"children"`
	Categories      []string        `json:"categories"`
}

type wireEmail struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// photo is a contact's photo: its media type (image/jpeg, image/png or image/gif) and its bytes.
type photo struct {
	mediaType string
	data      []byte
}

// contactUID is the UID of the card of the contact with the immutable id.
func contactUID(id string) string {
	sum := sha256.Sum256([]byte("mailkern microsoft365 contact v1\x00" + id))
	sum[6] = sum[6]&0x0f | 0x80 // version 8: a UUID of its own form (RFC 9562 section 5.8)
	sum[8] = sum[8]&0x3f | 0x80
	h := hex.EncodeToString(sum[:16])
	return "urn:uuid:" + h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

var uriScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]{0,31}:\S`)

// contactCard writes the contact, and its photo when p is not nil, as a vCard 4.0.
func contactCard(c *wireContact, p *photo) ([]byte, error) {
	var props []vcard.Property
	add := func(name, value string, params ...vcard.Param) {
		props = append(props, vcard.Property{Name: name, Params: params, Value: value})
	}
	text := func(name, value string, params ...vcard.Param) {
		if v := strings.TrimSpace(value); v != "" {
			add(name, vcard.EscapeText(v), params...)
		}
	}
	typ := func(v ...string) vcard.Param { return vcard.Param{Name: "TYPE", Values: v} }

	add("VERSION", "4.0")
	add("UID", contactUID(c.ID))
	add("FN", vcard.EscapeText(fullName(c)))
	if parts := []string{c.Surname, c.GivenName, c.MiddleName, c.Title, c.Generation}; strings.TrimSpace(strings.Join(parts, "")) != "" {
		comps := make([][]string, len(parts))
		for i, v := range parts {
			comps[i] = []string{strings.TrimSpace(v)}
		}
		add("N", vcard.JoinStructured(comps))
	}
	text("NICKNAME", c.NickName)
	text("X-PHONETIC-FIRST-NAME", c.YomiGivenName)
	text("X-PHONETIC-LAST-NAME", c.YomiSurname)
	if strings.TrimSpace(c.CompanyName+c.Department) != "" {
		comps := [][]string{{strings.TrimSpace(c.CompanyName)}}
		if d := strings.TrimSpace(c.Department); d != "" {
			comps = append(comps, []string{d})
		}
		add("ORG", vcard.JoinStructured(comps))
	}
	text("X-PHONETIC-ORG", c.YomiCompanyName)
	text("TITLE", c.JobTitle)
	text("ROLE", c.Profession)
	first := true
	for _, e := range c.EmailAddresses {
		if a := strings.TrimSpace(e.Address); a != "" {
			if first {
				text("EMAIL", a, vcard.Param{Name: "PREF", Values: []string{"1"}})
				first = false
			} else {
				text("EMAIL", a)
			}
		}
	}
	for _, t := range c.BusinessPhones {
		text("TEL", t, vcard.Param{Name: "VALUE", Values: []string{"text"}}, typ("work", "voice"))
	}
	for _, t := range c.HomePhones {
		text("TEL", t, vcard.Param{Name: "VALUE", Values: []string{"text"}}, typ("home", "voice"))
	}
	text("TEL", c.MobilePhone, vcard.Param{Name: "VALUE", Values: []string{"text"}}, typ("cell"))
	for _, a := range []struct {
		addr *wireAddress
		kind string
	}{{c.HomeAddress, "home"}, {c.BusinessAddress, "work"}, {c.OtherAddress, ""}} {
		if a.addr.empty() {
			continue
		}
		v := vcard.JoinStructured([][]string{{""}, {""}, {strings.TrimSpace(a.addr.Street)}, {strings.TrimSpace(a.addr.City)},
			{strings.TrimSpace(a.addr.State)}, {strings.TrimSpace(a.addr.PostalCode)}, {strings.TrimSpace(a.addr.CountryOrRegion)}})
		if a.kind != "" {
			add("ADR", v, typ(a.kind))
		} else {
			add("ADR", v)
		}
	}
	text("URL", c.BusinessHome, typ("work"))
	if b := birthday(c.Birthday); b != "" {
		add("BDAY", b)
	}
	text("NOTE", c.PersonalNotes)
	var cats []string
	for _, v := range c.Categories {
		if v = strings.TrimSpace(v); v != "" {
			cats = append(cats, vcard.EscapeText(v))
		}
	}
	if len(cats) > 0 {
		add("CATEGORIES", strings.Join(cats, ","))
	}
	text("RELATED", c.SpouseName, vcard.Param{Name: "VALUE", Values: []string{"text"}}, typ("spouse"))
	for _, v := range c.Children {
		text("RELATED", v, vcard.Param{Name: "VALUE", Values: []string{"text"}}, typ("child"))
	}
	for _, v := range c.IMAddresses {
		v = strings.TrimSpace(v)
		if uriScheme.MatchString(v) && !strings.ContainsAny(v, " \t\r\n,;\\") && v == vcard.EscapeText(v) {
			add("IMPP", v)
		} else {
			text("X-MS-IMADDRESS", v)
		}
	}
	text("X-MS-ASSISTANT", c.AssistantName)
	text("X-MS-MANAGER", c.Manager)
	text("X-MS-OFFICE-LOCATION", c.OfficeLocation)
	text("X-MS-INITIALS", c.Initials)
	text("X-MS-FILE-AS", c.FileAs)
	if t, err := time.Parse(time.RFC3339Nano, c.LastModified); err == nil && t.Year() > 0 && t.Year() < 10000 {
		add("REV", t.UTC().Format("20060102T150405Z"))
	}
	if p != nil && len(p.data) > 0 {
		add("PHOTO", "data:"+p.mediaType+";base64,"+base64.StdEncoding.EncodeToString(p.data))
	}
	card := &vcard.Card{Props: props}
	data, err := card.Encode()
	if err != nil {
		return nil, err
	}
	// what is stored must read back: the address book checks it again
	parsed, err := vcard.Parse(data)
	if err == nil {
		err = vcard.Validate(parsed)
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// fullName is the contact's name as a person reads it.
func fullName(c *wireContact) string {
	if v := strings.TrimSpace(c.DisplayName); v != "" {
		return v
	}
	var parts []string
	for _, v := range []string{c.Title, c.GivenName, c.MiddleName, c.Surname, c.Generation} {
		if v = strings.TrimSpace(v); v != "" {
			parts = append(parts, v)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, " ")
	}
	for _, v := range []string{c.FileAs, c.NickName, c.CompanyName} {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	for _, e := range c.EmailAddresses {
		if v := strings.TrimSpace(e.Address); v != "" {
			return v
		}
	}
	return ""
}

// birthday is Graph's birthday (a time, by Outlook at noon or midnight UTC of the day) as a vCard date. Outlook
// keeps a birthday without a year in 1604.
func birthday(v string) string {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(v))
	if err != nil {
		if t, err = time.Parse("2006-01-02", strings.TrimSpace(v)); err != nil {
			return ""
		}
	}
	if t.Year() == 1604 {
		return t.Format("--0102")
	}
	if t.Year() < 1 || t.Year() > 9999 {
		return ""
	}
	return t.Format("20060102")
}
