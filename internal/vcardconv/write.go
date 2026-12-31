// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package vcardconv

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscard"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

type writer struct {
	*Converter

	v      Version
	card   Object
	out    *contentline.Component
	groups map[string]bool // in use
}

// Write converts a card to a vCard of the given version.
func (c *Converter) Write(card Object, v Version) string {
	w := &writer{Converter: c, v: v, card: card, out: &contentline.Component{Name: "VCARD"}, groups: map[string]bool{}}
	kept, _ := card["vCardProps"].([]any)

	w.reserve(kept)
	w.head()
	w.names()
	w.organizations()

	for _, collection := range order {
		w.collection(collection)
	}

	w.addresses()
	w.dates()
	w.sets()

	for _, v := range kept {
		if p, ok := jcal.ParseProperty(v); ok && !slices.Contains(decided, p.Name) {
			w.out.Append(p)
		}
	}

	w.extend()

	return w.out.String()
}

// decided are the properties that are never taken from what is preserved.
var decided = []string{"VERSION", "UID", "PRODID", "REV", "CREATED", "LANGUAGE", "JSPROP", "MEMBER", "X-ADDRESSBOOKSERVER-MEMBER"}

// reserve notes the groups that are preserved, so that no other one gets
// their name.
func (w *writer) reserve(kept []any) {
	for _, v := range kept {
		if p, ok := jcal.ParseProperty(v); ok {
			w.groups[strings.ToLower(p.Group)] = true
		}
	}

	for _, collection := range append([]string{"organizations", "addresses", "anniversaries"}, order...) {
		all := jsobj.Get(w.card, jsobj.Path(collection)...)
		for _, key := range jsobj.Keys(all) {
			w.groups[groupOf(jsobj.Inner(all, key))] = true
		}
	}
}

func groupOf(o Object) string {
	return strings.ToLower(jsobj.Text(jsobj.Inner(o, "vCardParams"), "group"))
}

// group returns the preserved group of an object, or a new one.
func (w *writer) group(o Object) string {
	if g := groupOf(o); contentline.IsName(g) {
		return g
	}

	for i := 1; ; i++ {
		if g := "item" + strconv.Itoa(i); !w.groups[g] {
			w.groups[g] = true

			return g
		}
	}
}

func (w *writer) text(name, v string) {
	if v != "" {
		w.out.Add(name, contentline.Escape(v))
	}
}

func (w *writer) head() {
	w.out.Add("VERSION", string(w.v))
	w.text("PRODID", cmp.Or(jsobj.Text(w.card, "prodId"), w.ProdID))

	uid := contentline.Property{Name: "UID", Value: contentline.Escape(jsobj.Text(w.card, "uid"))}
	if w.v == V4 && !jsschema.IsURI(jsobj.Text(w.card, "uid")) {
		uid = uid.With("VALUE", "text")
	}

	w.out.Append(uid)

	if s, ok := jcal.FormatStamp(w.card["updated"]); ok {
		w.out.Add("REV", s)
	}

	if s, ok := jcal.FormatStamp(w.card["created"]); ok {
		w.out.Add("CREATED", s)
	}

	w.text("LANGUAGE", jsobj.Text(w.card, "language"))

	kind := jsobj.Text(w.card, "kind")

	switch {
	case kind == "" || strings.Contains(kind, ":"):
	case w.v == V4:
		w.out.Add("KIND", kind)
	case kind == "group":
		w.out.Add("X-ADDRESSBOOKSERVER-KIND", kind)
	default:
		w.out.Add("KIND", kind)
	}
}

// property adds the parameters that all objects have and writes p.
func (w *writer) property(p contentline.Property, key string, o Object, types []string) {
	params := jsobj.Clone(jsobj.Inner(o, "vCardParams"))

	// The values of TYPE come from two places. Those that the standard does not
	// know come first: the programs of Apple take the first that they know, and
	// a number that is iphone and cell would lose the label iPhone.
	kept := jcal.WithParameters(contentline.Property{}, Object{"type": params["type"]})
	types = append(kept.ParamValues("TYPE"), types...)

	delete(params, "type")

	if pref, ok := o["pref"].(float64); ok {
		if w.v == V4 {
			p = p.With("PREF", jcal.Number(pref))
		} else if pref == 1 {
			types = append(types, "pref")
		}
	}

	if len(types) > 0 {
		p = p.With("TYPE", types...)
	}

	if key != "" {
		p = p.With("PROP-ID", key)
	}

	p = jcal.WithParameters(p, params)

	if g := groupOf(o); p.Group == "" && contentline.IsName(g) {
		p.Group = g
	}

	label := jsobj.Text(o, "label")
	if label != "" && p.Group == "" {
		p.Group = w.group(o)
	}

	w.out.Append(p)

	if label != "" {
		if w.v == V3 {
			label = wrap(label)
		}

		w.out.Append(contentline.Property{Group: p.Group, Name: "X-ABLabel", Value: contentline.Escape(label)})
	}
}

// words are the values of TYPE for a set.
func words(set any, table []pair) []string {
	var all []string

	for _, key := range jsobj.Keys(set) {
		for _, w := range table {
			if w.js == key {
				all = append(all, strings.ToLower(w.vcard))

				break
			}
		}
	}

	return all
}

func (w *writer) names() {
	o := jsobj.Inner(w.card, "name")
	full := jsobj.Text(o, "full")
	fn := contentline.Property{Name: "FN", Value: contentline.Escape(full)}

	// Without a name version 4.0 has an empty one (RFC 9555, section 3.1), but
	// programs for version 3.0 show nothing then.
	if full == "" {
		fn.Value = contentline.Escape(w.derived(o))
		if w.v == V4 && fn.Value != "" {
			fn = fn.With("DERIVED", "TRUE")
		}
	}

	all, _ := o["components"].([]any)

	if w.v == V4 && len(all) > 0 {
		w.out.Append(fn)
	} else {
		w.out.Append(jcal.WithParameters(fn, o["vCardParams"]))
	}

	switch {
	case len(all) > 0:
		p := contentline.Property{Name: "N"}
		p.Value = w.components(&p, o, nameParts)

		sorted := make([]string, len(nameParts))
		for i, kind := range nameParts {
			sorted[i] = contentline.Escape(jsobj.Text(jsobj.Inner(o, "sortAs"), kind))
		}

		if s := strings.TrimRight(strings.Join(sorted, ","), ","); s != "" && w.v == V4 {
			p = p.With("SORT-AS", s)
		}

		p = jcal.WithParameters(p, o["vCardParams"])

		if sound, ok := w.sound("N", o, nameParts); ok {
			p = p.With("ALTID", "1")
			w.out.Append(p)
			w.out.Append(sound.With("ALTID", "1"))
		} else {
			w.out.Append(p)
		}
	case w.v == V3:
		// This version demands N.
		given, family := "", contentline.Unescape(fn.Value)
		if i := strings.LastIndexByte(family, ' '); i >= 0 && (w.card["kind"] == nil || w.card["kind"] == "individual") {
			given, family = family[:i], family[i+1:]
		}

		w.out.Add("N", contentline.Escape(family)+";"+contentline.Escape(given)+";;;")
	}
}

// sound is how the parts of a name or an address sound, if all of them say so.
func (w *writer) sound(name string, o Object, kinds []string) (contentline.Property, bool) {
	p := contentline.Property{Name: name}
	o = jsobj.Clone(o)
	all, _ := o["components"].([]any)

	for _, v := range all {
		c, _ := v.(Object)
		if c["kind"] == "separator" {
			continue
		}

		if jsobj.Text(c, "phonetic") == "" || w.v == V3 {
			return p, false
		}

		c["value"] = c["phonetic"]
	}

	p.Value = w.components(&p, o, kinds)
	p = p.With("PHONETIC", cmp.Or(jsobj.Text(o, "phoneticSystem"), "script"))

	return with(p, "SCRIPT", jsobj.Text(o, "phoneticScript")), len(all) > 0
}

// derived is a full name for a card that has none.
func (w *writer) derived(o Object) string {
	all, _ := o["components"].([]any)
	if len(all) == 0 && w.v == V3 {
		return w.otherName()
	}

	by := map[string][]string{}
	ordered, separator := o["isOrdered"] == true, " "

	if s, ok := o["defaultSeparator"].(string); ok {
		separator = s
	}

	var b strings.Builder

	glue := ""

	for _, v := range all {
		c, _ := v.(Object)
		kind, value := jsobj.Text(c, "kind"), jsobj.Text(c, "value")

		if kind == "separator" {
			glue = value

			continue
		}

		by[kind] = append(by[kind], value)

		if b.Len() > 0 {
			b.WriteString(glue)
		}

		b.WriteString(value)

		glue = separator
	}

	if ordered {
		return b.String()
	}

	var parts []string
	for _, kind := range []string{"title", "given", "given2", "surname", "surname2", "generation", "credential"} {
		parts = append(parts, by[kind]...)
	}

	return strings.Join(parts, " ")
}

// otherName is what a program can show for a card without a name.
func (w *writer) otherName() string {
	for _, f := range [][2]string{{"organizations", "name"}, {"nicknames", "name"}, {"emails", "address"}, {"phones", "number"}} {
		for _, key := range jsobj.Keys(w.card[f[0]]) {
			if s := jsobj.Text(jsobj.Inner(w.card[f[0]], key), f[1]); s != "" {
				return s
			}
		}
	}

	return ""
}

// older says which components also stand in a second place, where programs that
// do not know the new ones look for them.
var older = map[string]map[string]int{
	"name":    {"surname2": 0, "generation": 4},
	"address": {"room": 1, "floor": 1, "apartment": 1, "building": 1, "number": 2, "name": 2, "block": 2, "direction": 2, "landmark": 2, "subdistrict": 2, "district": 2},
}

// structured collects the parts of a structured value.
type structured struct {
	kinds       []string
	fields, old [][]string // old holds the values that also stand in a second place
	entries     []string   // of JSCOMPS
}

func (s *structured) add(kind, value string, second map[string]int) {
	if i, ok := second[kind]; ok {
		s.old[i] = append(s.old[i], value)
	}

	// The last place is the new one.
	at := len(s.kinds) - 1
	for at >= 0 && s.kinds[at] != kind {
		at--
	}

	if at < 0 || at >= len(s.fields) || value == "" {
		return
	}

	entry := strconv.Itoa(at)
	if n := len(s.fields[at]); n > 0 {
		entry += "," + strconv.Itoa(n)
	}

	s.fields[at] = append(s.fields[at], value)
	s.entries = append(s.entries, entry)
}

// components writes a structured value, and sets JSCOMPS if the order counts.
func (w *writer) components(p *contentline.Property, o Object, kinds []string) string {
	second, size, small := older["name"], len(kinds), 5
	if p.Name == "ADR" {
		second, small = older["address"], 7
	}

	if w.v == V3 {
		size = small
	}

	s := &structured{kinds: kinds, fields: make([][]string, size), old: make([][]string, size), entries: []string{""}}

	if d, ok := o["defaultSeparator"].(string); ok {
		s.entries[0] = "s," + contentline.Escape(d)
	}

	all, _ := o["components"].([]any)
	for _, v := range all {
		c, _ := v.(Object)
		if kind, value := jsobj.Text(c, "kind"), contentline.Escape(jsobj.Text(c, "value")); kind == "separator" {
			s.entries = append(s.entries, "s,"+value)
		} else {
			s.add(kind, value, second)
		}
	}

	text := make([]string, size)

	for i := range text {
		separator := ","
		if p.Name == "ADR" && i == 2 {
			// The parts of a street are one line for older programs.
			separator = " "
		}

		text[i] = strings.Trim(strings.Join(append(s.fields[i], strings.Join(s.old[i], separator)), ","), ",")
	}

	if o["isOrdered"] == true && w.v == V4 {
		*p = p.With("JSCOMPS", strings.Join(s.entries, ";"))
	}

	return strings.Join(text, ";")
}

func (w *writer) organizations() {
	all := w.card["organizations"]
	for _, key := range jsobj.Keys(all) {
		o := jsobj.Inner(all, key)
		names, sorted := []string{contentline.Escape(jsobj.Text(o, "name"))}, []string{contentline.Escape(jsobj.Text(o, "sortAs"))}

		units, _ := o["units"].([]any)
		for _, v := range units {
			u, _ := v.(Object)
			names = append(names, contentline.Escape(jsobj.Text(u, "name")))
			sorted = append(sorted, contentline.Escape(jsobj.Text(u, "sortAs")))
		}

		p := contentline.Property{Name: "ORG", Value: strings.Join(names, ";")}
		if s := strings.TrimRight(strings.Join(sorted, ","), ","); s != "" && w.v == V4 {
			p = p.With("SORT-AS", s)
		}

		if w.titled(key) {
			p.Group = w.orgGroup(key, o)
		}

		w.property(p, key, o, words(o["contexts"], contextWords))
	}
}

func (w *writer) titled(org string) bool {
	titles := w.card["titles"]

	return slices.ContainsFunc(jsobj.Keys(titles), func(key string) bool { return jsobj.Inner(titles, key)["organizationId"] == org })
}

func (w *writer) orgGroup(key string, o Object) string {
	if g := groupOf(o); contentline.IsName(g) {
		return g
	}

	g := "org" + strconv.Itoa(slices.Index(jsobj.Keys(w.card["organizations"]), key)+1)
	w.groups[g] = true

	return g
}

func (w *writer) collection(collection string) {
	all := jsobj.Get(w.card, jsobj.Path(collection)...)

	for _, key := range jsobj.Keys(all) {
		o := jsobj.Inner(all, key)

		name := nameOf(collection, o)
		if name == "" {
			continue // JSPROP carries it
		}

		w.item(name, key, o)
	}
}

// nameOf is the property that an object becomes.
func nameOf(collection string, o Object) string {
	if collection == "onlineServices" {
		if strings.EqualFold(jsobj.Text(o, "vCardName"), "impp") && o["uri"] != nil {
			return "IMPP"
		}

		return "SOCIALPROFILE"
	}

	kind := jsobj.Text(o, "kind")
	if collection == "titles" && kind == "" {
		kind = "title"
	}

	for name, i := range items {
		if i.collection == collection && i.kind == kind {
			return name
		}
	}

	return ""
}

func (w *writer) item(name, key string, o Object) {
	i := items[name]
	v := jsobj.Text(o, i.value)
	p := contentline.Property{Name: name, Value: contentline.Escape(v)}

	if i.uri {
		p.Value = v
	}

	types := words(o["contexts"], contextWords)

	switch name {
	case "TEL":
		types = append(types, words(o["features"], featureWords)...)

		if at := slices.Index(types, "main-number"); at >= 0 && w.v == V3 {
			types[at] = "main" // the word of Apple's programs; that of RFC 9554 is for 4.0
		}

		p = w.number(p, v)
	case "EMAIL":
		if w.v == V3 {
			types = append([]string{"INTERNET"}, types...)
		}
	case "IMPP", "SOCIALPROFILE":
		p, types = w.service(p, o, types)
	case "TITLE", "ROLE":
		id := jsobj.Text(o, "organizationId")
		if org := jsobj.Inner(w.card["organizations"], id); org != nil {
			p.Group = w.orgGroup(id, org)
		}
	case "NOTE":
		p = note(p, o)
	case "EXPERTISE", "HOBBY", "INTEREST":
		level := jsobj.Text(o, "level")
		if name == "EXPERTISE" {
			level = vcardOf(levels, level)
		}

		p = with(p, "LEVEL", level)
	}

	if n, ok := o["listAs"].(float64); ok {
		p = p.With("INDEX", jcal.Number(n))
	}

	if i.media {
		p, types = w.binary(p, o, types)
	}

	w.property(p, key, o, types)
}

// number writes a phone number. Programs for version 3.0 expect no URI.
func (w *writer) number(p contentline.Property, v string) contentline.Property {
	scheme, number, _ := strings.Cut(v, ":")

	switch {
	case !strings.EqualFold(scheme, "tel"):
	case w.v == V4:
		p.Value = v

		return p.With("VALUE", "URI")
	default:
		p.Value = contentline.Escape(number)
	}

	return p
}

func with(p contentline.Property, name, v string) contentline.Property {
	if v == "" {
		return p
	}

	return p.With(name, v)
}

func note(p contentline.Property, o Object) contentline.Property {
	if s, ok := jcal.FormatStamp(o["created"]); ok {
		p = p.With("CREATED", s)
	}

	author := jsobj.Inner(o, "author")

	return with(with(p, "AUTHOR", jsobj.Text(author, "uri")), "AUTHOR-NAME", jsobj.Text(author, "name"))
}

func (w *writer) service(p contentline.Property, o Object, types []string) (contentline.Property, []string) {
	service, user, uri := jsobj.Text(o, "service"), jsobj.Text(o, "user"), jsobj.Text(o, "uri")

	if uri != "" {
		p.Value = uri
	} else {
		p.Value = contentline.Escape(user)
		p = p.With("VALUE", "TEXT")
		user = ""
	}

	switch {
	case w.v == V4:
		p = with(with(p, "SERVICE-TYPE", service), "USERNAME", user)
	case p.Name == "IMPP":
		p = with(with(p, "X-SERVICE-TYPE", service), "X-USER", user)
	default:
		p.Name = "X-SOCIALPROFILE"
		p = with(p, "X-USER", user)

		if service != "" {
			types = append([]string{service}, types...)
		}
	}

	return p, types
}

// binary writes a file. Version 3.0 has its data in the text.
func (w *writer) binary(p contentline.Property, o Object, types []string) (contentline.Property, []string) {
	kind := jsobj.Text(o, "mediaType")

	head, data, ok := strings.Cut(p.Value, ";base64,")
	if ok = ok && strings.HasPrefix(head, "data:"); !ok {
		if w.v == V3 && p.Name != "URL" {
			p = p.With("VALUE", "uri")
		}

		return with(p, "MEDIATYPE", kind), types
	}

	if w.v == V4 {
		if kind != strings.TrimPrefix(head, "data:") {
			p = with(p, "MEDIATYPE", kind)
		}

		return p, types
	}

	p.Value = data
	p = p.With("ENCODING", "b")
	kind = strings.TrimPrefix(head, "data:")

	name := kind

	for _, f := range []string{"JPEG", "PNG", "GIF", "PGP", "X509", "BASIC"} {
		if formats[f] == kind {
			name = f
		}
	}

	if name != "" {
		types = append([]string{name}, types...)
	}

	return p, types
}

func (w *writer) addresses() {
	all := w.card["addresses"]
	for _, key := range jsobj.Keys(all) {
		o := jsobj.Inner(all, key)
		p := contentline.Property{Name: "ADR"}
		full, country := jsobj.Text(o, "full"), jsobj.Text(o, "countryCode")

		if p.Value = w.components(&p, o, addressParts); w.v == V4 {
			p = with(with(with(with(p, "LABEL", full), "GEO", jsobj.Text(o, "coordinates")), "TZ", jsobj.Text(o, "timeZone")), "CC", country)
		} else {
			if o["components"] == nil {
				p.Value = ";;" + contentline.Escape(full) + ";;;;"
			}

			if country != "" {
				p.Group = w.group(o)
			}
		}

		sound, ok := w.sound("ADR", o, addressParts)
		if ok {
			p = p.With("ALTID", key)
		}

		w.property(p, key, o, words(o["contexts"], addressWords))

		if ok {
			w.out.Append(sound.With("ALTID", key))
		}

		if w.v == V3 && country != "" {
			w.out.Append(contentline.Property{Group: p.Group, Name: "X-ABADR", Value: strings.ToLower(country)})
		}
	}
}

func (w *writer) dates() {
	names := map[string][2]string{"birth": {"BDAY", "BIRTHPLACE"}, "death": {"DEATHDATE", "DEATHPLACE"}, "wedding": {"ANNIVERSARY", ""}}
	all := w.card["anniversaries"]
	seen := map[string]bool{}

	for _, key := range jsobj.Keys(all) {
		o := jsobj.Inner(all, key)
		kind := jsobj.Text(o, "kind")
		n := names[kind]

		p, ok := w.date(contentline.Property{Name: n[0]}, jsobj.Inner(o, "date"))
		if n[0] == "" || !ok || seen[kind] && kind != "wedding" {
			continue // JSPROP carries it
		}

		seen[kind] = true

		// Apple knows a wedding day only as a date with a label.
		if w.v == V3 && kind == "wedding" {
			p.Name = "X-ABDATE"
			o = jsobj.Clone(o)
			o["label"] = "Anniversary"
		}

		w.property(p, key, o, nil)

		if place := jsobj.Inner(o, "place"); n[1] != "" && place != nil {
			p := contentline.Property{Name: n[1], Value: contentline.Escape(jsobj.Text(place, "full"))}
			if p.Value == "" {
				p.Value = jsobj.Text(place, "coordinates")
				p = p.With("VALUE", "URI")
			}

			if p.Value != "" {
				w.out.Append(jcal.WithParameters(p, place["vCardParams"]))
			}
		}
	}
}

func (w *writer) date(p contentline.Property, d Object) (contentline.Property, bool) {
	if s := jsobj.Text(d, "utc"); s != "" {
		if w.v == V3 {
			p.Value = s

			return p.With("VALUE", "date-time"), true
		}

		s, ok := jcal.FormatStamp(s)
		p.Value = s

		return p, ok
	}

	year, hasYear := d["year"].(float64)
	month, hasMonth := d["month"].(float64)
	day, hasDay := d["day"].(float64)

	switch {
	case w.v == V3 && !hasDay:
		return p, false
	case w.v == V3:
		if !hasYear {
			year = 1604
			p = p.With("X-APPLE-OMIT-YEAR", "1604")
		}

		p.Value = fmt.Sprintf("%04.0f-%02.0f-%02.0f", year, month, day)
		p = p.With("VALUE", "date")
	case !hasYear:
		p.Value = fmt.Sprintf("--%02.0f%02.0f", month, day)
	case !hasMonth:
		p.Value = fmt.Sprintf("%04.0f", year)
	case !hasDay:
		p.Value = fmt.Sprintf("%04.0f-%02.0f", year, month)
	default:
		p.Value = fmt.Sprintf("%04.0f%02.0f%02.0f", year, month, day)
	}

	return p, true
}

func (w *writer) sets() {
	if s := jsobj.Text(jsobj.Inner(w.card, "speakToAs"), "grammaticalGender"); s != "" && !strings.Contains(s, ":") {
		w.out.Add("GRAMGENDER", strings.ToUpper(s))
	}

	keywords := jsobj.Keys(w.card["keywords"])
	for i := range keywords {
		keywords[i] = contentline.Escape(keywords[i])
	}

	if len(keywords) > 0 {
		w.out.Add("CATEGORIES", strings.Join(keywords, ","))
	}

	for _, uid := range jsobj.Keys(w.card["members"]) {
		switch {
		case w.v == V3:
			w.out.Add("X-ADDRESSBOOKSERVER-MEMBER", "urn:uuid:"+strings.TrimPrefix(uid, "urn:uuid:"))
		case jsschema.IsURI(uid):
			w.out.Add("MEMBER", uid)
		case jsschema.IsUUID(uid):
			w.out.Add("MEMBER", "urn:uuid:"+uid)
		} // JSPROP carries others
	}

	for _, key := range jsobj.Keys(w.card["relatedTo"]) {
		o := jsobj.Inner(w.card["relatedTo"], key)

		var types []string

		for _, t := range jsobj.Keys(o["relation"]) {
			if !strings.Contains(t, ":") {
				types = append(types, t)
			}
		}

		p := contentline.Property{Name: "RELATED", Value: key}
		if !strings.Contains(key, ":") || strings.ContainsAny(key, " \n") {
			p.Value = contentline.Escape(key)
			p = p.With("VALUE", "TEXT")
		}

		w.property(p, "", o, types)
	}
}

// extend adds what the text does not say yet. It reads the text again and
// compares: what is missing goes into JSPROP properties.
func (w *writer) extend() {
	got := jscard.Simplify(w.read(w.out, w.v))
	want := jscard.Simplify(w.card)

	for _, name := range []string{"version", "prodId"} {
		delete(want, name)
		delete(got, name)
	}

	// Version 3.0 leaves open how the UID of a member begins.
	if w.v == V3 {
		delete(want, "members")
	}

	jcal.WriteExtensions(w.out, want, got, "vCard")
}
