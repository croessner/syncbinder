// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package vcardconv converts contacts between vCard, versions 3.0 (RFC 2426)
// and 4.0 (RFC 6350, RFC 9554), and JSContact, by the rules of RFC 9555.
// Version 3.0 also knows the extensions that Apple's programs brought into
// general use.
package vcardconv

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscard"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

// Object is a JSContact object.
type Object = jsobj.Object

// ErrInvalid is a text that is not a valid vCard.
var ErrInvalid = errors.New("invalid vCard")

// ErrResource is a text that is no address object resource (RFC 6352,
// section 5.1).
var ErrResource = errors.New("not an address object resource")

// ErrVersion is a version of vCard that is neither 3.0 nor 4.0.
var ErrVersion = errors.New("unsupported version of vCard")

// Version is a version of vCard.
type Version string

// The versions that are supported.
const (
	V3 Version = "3.0"
	V4 Version = "4.0"
)

// Converter converts contacts. A file that a card names by its blobId has to be
// put into the card before.
type Converter struct {
	Zones  *caltime.Zones
	ProdID string
	// Known reports whether a contact with this UID exists. Members of groups
	// in version 3.0 leave open whether "urn:uuid:" belongs to the UID.
	Known func(uid string) bool
}

// An item is a property that becomes an object in a collection.
type item struct {
	collection string // a pointer
	value      string // the property that holds the value
	kind       string
	uri        bool // the value must be a URI
	contexts   bool
	pref       bool
	label      bool
	media      bool // MEDIATYPE and binary values
	plain      bool // needs no kind to be told from others of the collection
}

var items = map[string]item{
	"EMAIL":         {collection: "emails", value: "address", contexts: true, pref: true, label: true},
	"IMPP":          {collection: "onlineServices", value: "uri", uri: true, contexts: true, pref: true, label: true},
	"SOCIALPROFILE": {collection: "onlineServices", value: "uri", contexts: true, pref: true, label: true},
	"TEL":           {collection: "phones", value: "number", contexts: true, pref: true, label: true},
	"LANG":          {collection: "preferredLanguages", value: "language", contexts: true, pref: true},
	"NICKNAME":      {collection: "nicknames", value: "name", contexts: true, pref: true},
	"PHOTO":         {collection: "media", value: "uri", kind: "photo", uri: true, contexts: true, pref: true, label: true, media: true},
	"LOGO":          {collection: "media", value: "uri", kind: "logo", uri: true, contexts: true, pref: true, label: true, media: true},
	"SOUND":         {collection: "media", value: "uri", kind: "sound", uri: true, contexts: true, pref: true, label: true, media: true},
	"SOURCE":        {collection: "directories", value: "uri", kind: "entry", uri: true, contexts: true, pref: true, label: true, media: true},
	"ORG-DIRECTORY": {collection: "directories", value: "uri", kind: "directory", uri: true, contexts: true, pref: true, label: true, media: true},
	"URL":           {collection: "links", value: "uri", uri: true, contexts: true, pref: true, label: true, media: true, plain: true},
	"CONTACT-URI":   {collection: "links", value: "uri", kind: "contact", uri: true, contexts: true, pref: true, label: true, media: true},
	"KEY":           {collection: "cryptoKeys", value: "uri", uri: true, contexts: true, pref: true, label: true, media: true, plain: true},
	"CALADRURI":     {collection: "schedulingAddresses", value: "uri", uri: true, contexts: true, pref: true, label: true},
	"CALURI":        {collection: "calendars", value: "uri", kind: "calendar", uri: true, contexts: true, pref: true, label: true, media: true},
	"FBURL":         {collection: "calendars", value: "uri", kind: "freeBusy", uri: true, contexts: true, pref: true, label: true, media: true},
	"TITLE":         {collection: "titles", value: "name", kind: "title"},
	"ROLE":          {collection: "titles", value: "name", kind: "role"},
	"EXPERTISE":     {collection: "personalInfo", value: "value", kind: "expertise", label: true},
	"HOBBY":         {collection: "personalInfo", value: "value", kind: "hobby", label: true},
	"INTEREST":      {collection: "personalInfo", value: "value", kind: "interest", label: true},
	"NOTE":          {collection: "notes", value: "note"},
	"PRONOUNS":      {collection: "speakToAs/pronouns", value: "pronouns", contexts: true, pref: true},
}

// order is the order in which the collections are written.
var order = []string{
	"nicknames", "titles", "emails", "phones", "onlineServices", "preferredLanguages", "schedulingAddresses", "calendars", "links",
	"directories", "media", "cryptoKeys", "speakToAs/pronouns", "personalInfo", "notes",
}

// The components of N and ADR. A second name of the same kind in ADR is the
// one that older programs know.
var (
	nameParts    = []string{"surname", "given", "given2", "title", "credential", "surname2", "generation"}
	addressParts = []string{
		"postOfficeBox", "apartment", "name", "locality", "region", "postcode", "country",
		"room", "apartment", "floor", "number", "name", "building", "block", "subdistrict", "district", "landmark", "direction",
	}
)

type pair struct{ vcard, js string }

func js(all []pair, vcard string) string {
	for _, p := range all {
		if strings.EqualFold(p.vcard, vcard) {
			return p.js
		}
	}

	return vcard
}

func vcardOf(all []pair, js string) string {
	for _, p := range all {
		if p.js == js {
			return p.vcard
		}
	}

	return js
}

var (
	contextWords = []pair{{"HOME", "private"}, {"WORK", "work"}}
	addressWords = []pair{{"HOME", "private"}, {"WORK", "work"}, {"BILLING", "billing"}, {"DELIVERY", "delivery"}}
	featureWords = []pair{
		{"CELL", "mobile"}, {"VOICE", "voice"}, {"FAX", "fax"}, {"MAIN-NUMBER", "main-number"}, {"MAIN", "main-number"},
		{"PAGER", "pager"}, {"TEXT", "text"}, {"TEXTPHONE", "textphone"}, {"VIDEO", "video"},
	}
	levels = []pair{{"beginner", "low"}, {"average", "medium"}, {"expert", "high"}}
)

// Labels that Apple's programs translate, written _$!<Label>!$_ there.
var appleLabels = []string{
	"Anniversary", "Home", "HomeFAX", "HomePage", "Main", "Mobile", "Other", "OtherFAX", "Pager", "School", "Work", "WorkFAX",
}

func unwrap(label string) string {
	if s, ok := strings.CutPrefix(label, "_$!<"); ok {
		if s, ok := strings.CutSuffix(s, ">!$_"); ok {
			return s
		}
	}

	return label
}

func wrap(label string) string {
	if slices.Contains(appleLabels, label) {
		return "_$!<" + label + ">!$_"
	}

	return label
}

// Read converts one contact. It also returns the version of the text.
func (c *Converter) Read(text string) (Object, Version, error) {
	all, err := contentline.Parse(text, contentline.DefaultLimits)

	switch {
	case err != nil:
		return nil, "", fmt.Errorf("%w: %w", ErrInvalid, err)
	case len(all) != 1 || all[0].Name != "VCARD" || len(all[0].Components) > 0:
		return nil, "", fmt.Errorf("%w: not exactly one vCard", ErrResource)
	}

	v := Version(all[0].Value("VERSION"))
	if v != V3 && v != V4 {
		return nil, v, ErrVersion
	}

	if all[0].Value("UID") == "" {
		return nil, v, fmt.Errorf("%w: no UID", ErrResource)
	}

	for _, p := range all[0].Properties {
		if id := p.Param("PROP-ID"); id != "" && !jsschema.IsID(id) {
			return nil, v, fmt.Errorf("%w: PROP-ID: not a valid key", ErrInvalid)
		}
	}

	card := c.read(all[0], v)
	if err := jscard.Validate(card, c.Zones); err != nil {
		return nil, v, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return card, v, nil
}

func lower(values []string) []string {
	all := make([]string, len(values))
	for i, v := range values {
		all[i] = strings.ToLower(v)
	}

	return all
}

// zone is the time zone that a TZ property or parameter names, if it is one.
func (c *Converter) zone(s string) string {
	if name, ok := c.Zones.Named(s); ok && strings.EqualFold(name, s) {
		return name
	}

	d := strings.ReplaceAll(s, ":", "")
	if len(d) == 3 {
		d += "00"
	}

	t, err := jcal.ParseTime("20000101T" + strings.TrimLeft(d, "+-") + "00")
	if len(d) != 5 || err != nil || !strings.HasSuffix(d, "00") {
		return ""
	}

	hour := t.Local.Fields().Hour()

	switch {
	case hour == 0:
		return caltime.UTC
	case d[0] == '-' && hour <= 12:
		return fmt.Sprintf("Etc/GMT+%d", hour)
	case d[0] == '+' && hour <= 14:
		return fmt.Sprintf("Etc/GMT-%d", hour)
	}

	return ""
}
