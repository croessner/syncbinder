// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package vcardconv

import (
	"cmp"
	"encoding/base64"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscard"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

// A line is a property, with the parameters that the conversion used.
type line struct {
	contentline.Property

	used []string
}

func (l *line) use(name string) string {
	l.used = append(l.used, name)

	return l.Param(name)
}

func (l *line) text() string { return contentline.Unescape(l.Value) }

// rest preserves the parameters that did not convert.
func (l *line) rest(o Object) {
	left := jcal.Parameters(l.Property, append(l.used, "VALUE", "PROP-ID", "DERIVED")...)
	if left != nil {
		o["vCardParams"] = left
	}
}

// types takes the values of TYPE that words names and returns the others.
func (l *line) types(o Object, property string, words []pair, all []string) (left []string) {
	set := Object{}

	for _, v := range all {
		i := slices.IndexFunc(words, func(p pair) bool { return strings.EqualFold(p.vcard, v) })
		if i < 0 {
			left = append(left, v)
		} else {
			set[words[i].js] = true
		}
	}

	if len(set) > 0 {
		o[property] = set
	}

	return left
}

func (l *line) allTypes() []string {
	var all []string

	for _, v := range l.ParamValues("TYPE") {
		all = append(all, strings.Split(v, ",")...)
	}

	return all
}

// keepTypes replaces TYPE by those values that did not convert.
func (l *line) keepTypes(left []string) {
	l.Params = slices.DeleteFunc(slices.Clone(l.Params), func(p contentline.Param) bool { return p.Name == "TYPE" })
	if len(left) > 0 {
		l.Property = l.With("TYPE", lower(left)...)
	}
}

type reader struct {
	*Converter

	v       Version
	card    Object
	left    []any
	labels  map[string]string     // group to label
	labeled map[string]bool       // groups whose label was taken
	grouped map[string][][]string // group to the paths of its objects
}

func (c *Converter) read(comp *contentline.Component, v Version) Object {
	r := &reader{
		Converter: c, v: v, card: Object{"@type": "Card", "version": jscard.Version},
		labels: map[string]string{}, labeled: map[string]bool{}, grouped: map[string][][]string{},
	}

	for _, p := range comp.Properties {
		if p.Name == "X-ABLABEL" && p.Group != "" {
			r.labels[strings.ToLower(p.Group)] = unwrap(contentline.Unescape(p.Value))
		}
	}

	// LANGUAGE says which of several texts is the main one.
	if s := comp.Value("LANGUAGE"); jsschema.IsLanguage(s) {
		r.card["language"] = s
	}

	for _, group := range alternatives(comp.Properties, jsobj.Text(r.card, "language")) {
		r.alternatives(group)
	}

	r.places(comp)
	r.dates(comp)
	r.finish(comp)

	return r.card
}

// alternatives puts properties together that say the same in several
// languages (RFC 6350, section 5.4), the main one first.
func alternatives(all []contentline.Property, main string) [][]line {
	var groups [][]line

	at := map[string]int{}

	for _, p := range all {
		key := p.Param("ALTID")
		if key != "" || p.Name == "N" || p.Name == "FN" {
			key = p.Name + ":" + key
			if p.Name == "N" || p.Name == "FN" {
				key = p.Name
			}

			if i, ok := at[key]; ok {
				groups[i] = append(groups[i], line{Property: p})

				continue
			}

			at[key] = len(groups)
		}

		groups = append(groups, []line{{Property: p}})
	}

	rank := func(l line) int {
		switch language := l.Param("LANGUAGE"); {
		case l.Param("PHONETIC") != "" || l.Param("SCRIPT") != "":
			return 3
		case language == "":
			return 0
		case strings.EqualFold(language, main):
			return 1
		}

		return 2
	}

	for _, g := range groups {
		slices.SortStableFunc(g, func(a, b line) int { return rank(a) - rank(b) })
	}

	return groups
}

func (r *reader) keep(l line) { r.left = append(r.left, jcal.Property(l.Property)) }

func (r *reader) alternatives(group []line) {
	first := group[0]
	if len(group) > 1 || first.Name == "FN" || first.Name == "N" {
		tag := first.Param("LANGUAGE")
		if r.card["language"] == nil && jsschema.IsLanguage(tag) {
			r.card["language"] = tag
		}

		if strings.EqualFold(tag, jsobj.Text(r.card, "language")) {
			first.used = append(first.used, "LANGUAGE", "ALTID")
		}
	}

	path := r.main(first)
	for _, other := range group[1:] {
		r.alternative(path, other)
	}
}

// alternative reads one more property that says the same as the one at path.
func (r *reader) alternative(path []string, l line) {
	main := jsobj.Text(r.card, "language")
	tag := cmp.Or(l.Param("LANGUAGE"), main)
	same := strings.EqualFold(tag, main)

	switch {
	case l.Param("PHONETIC") != "" || l.Param("SCRIPT") != "":
		if path == nil || !r.phonetic(path, l, tag, same) {
			r.keep(l)
		}
	case path != nil && !same && jsschema.IsLanguage(tag):
		r.translate(path, l, tag)
	case l.Name == "N" || l.Name == "FN":
		r.keep(l)
	default:
		r.main(l)
	}
}

func (r *reader) localize(tag string, patch Object) {
	all := child(child(r.card, "localizations"), tag)
	for k, v := range patch {
		all[k] = v
	}
}

func child(o Object, name string) Object {
	c, ok := o[name].(Object)
	if !ok {
		c = Object{}
		o[name] = c
	}

	return c
}

// translate adds a property in another language.
func (r *reader) translate(path []string, l line, tag string) {
	l.used = append(l.used, "LANGUAGE", "ALTID")

	other := &reader{
		Converter: r.Converter, v: r.v, card: Object{}, labels: r.labels, labeled: r.labeled, grouped: map[string][][]string{},
	}

	at := other.main(l)
	if at == nil {
		r.keep(l)

		return
	}

	from, _ := jsobj.Get(r.card, path...).(Object)
	to, _ := jsobj.Get(other.card, at...).(Object)
	patch := Object{}

	for p, v := range jsobj.Diff(from, to) {
		// A language has other texts, but nothing less.
		if v != nil {
			patch[jsobj.Pointer(path...)+"/"+p] = v
		}
	}

	r.localize(tag, patch)
}

var phoneticSystems = []string{"ipa", "jyut", "piny", "script"}

// phonetic adds how the parts of a name or an address sound (section 2.3.15).
func (r *reader) phonetic(path []string, l line, tag string, same bool) bool {
	system, script := l.Param("PHONETIC"), l.Param("SCRIPT")
	parts := map[string][]string{"N": nameParts, "ADR": addressParts}[l.Name]

	if parts == nil || !slices.Contains(phoneticSystems, strings.ToLower(system)) || script != "" && len(script) != 4 ||
		!jsschema.IsLanguage(cmp.Or(tag, "und")) {
		return false
	}

	main, _ := jsobj.Get(r.card, path...).(Object)
	have, _ := main["components"].([]any)

	own := Object{}
	components(own, &l, parts)

	sound, _ := own["components"].([]any)
	if len(sound) == 0 || !slices.EqualFunc(have, sound, func(a, b any) bool { return a.(Object)["kind"] == b.(Object)["kind"] }) {
		return false
	}

	at, patch := jsobj.Pointer(path...), Object{}

	if !strings.EqualFold(system, "script") {
		patch[at+"/phoneticSystem"] = strings.ToLower(system)
	}

	if script != "" {
		patch[at+"/phoneticScript"] = script
	}

	for i, v := range sound {
		if c, _ := v.(Object); c["kind"] != "separator" {
			patch[at+"/components/"+strconv.Itoa(i)+"/phonetic"] = c["value"]
		}
	}

	if !same {
		r.localize(tag, patch)

		return true
	}

	card, err := jsobj.Apply(r.card, patch)
	if err == nil {
		r.card = card
	}

	return err == nil
}

// main converts a property and returns the path of the object it became.
func (r *reader) main(l line) []string {
	name := l.Name
	switch name {
	case "X-SOCIALPROFILE":
		name = "SOCIALPROFILE"
	case "X-ADDRESSBOOKSERVER-MEMBER":
		r.member(l)

		return nil
	}

	if i, ok := items[name]; ok {
		return r.item(name, i, l)
	}

	if f, ok := single[name]; ok {
		return f(r, l)
	}

	if !slices.Contains(elsewhere, l.Name) {
		r.keep(l)
	}

	return nil
}

// elsewhere are the properties that are read in the end or say nothing.
var elsewhere = []string{
	"VERSION", "LANGUAGE", "X-ABLABEL", "X-ABADR", "GEO", "TZ", "BDAY", "BIRTHPLACE", "DEATHDATE", "DEATHPLACE", "ANNIVERSARY",
	"X-ABDATE", "JSPROP", "BEGIN", "END",
}

// add puts an object into the collection under its own key.
func (r *reader) add(collection string, l line, o Object) []string {
	path := jsobj.Path(collection)
	all := r.card

	for _, name := range path {
		all = child(all, name)
	}

	key := l.Param("PROP-ID")
	if !jsschema.IsID(key) {
		key = jcal.Key(l.Name + ":" + l.Value)
	}

	for i, first := 2, key; all[key] != nil; i++ {
		key = jcal.Key(first + strconv.Itoa(i))
	}

	all[key] = o

	path = append(path, key)

	if g := strings.ToLower(l.Group); g != "" {
		r.grouped[g] = append(r.grouped[g], path)
	}

	return path
}

func (r *reader) item(name string, i item, l line) []string {
	if name == "NICKNAME" {
		return r.nicknames(i, l)
	}

	o := Object{}
	if i.kind != "" {
		o["kind"] = i.kind
	}

	if !r.value(name, i, &l, o) {
		r.keep(l)

		return nil
	}

	r.common(name, i, &l, o)

	l.rest(o)

	return r.add(i.collection, l, o)
}

func (r *reader) nicknames(i item, l line) []string {
	var path []string

	for n, v := range contentline.Split(l.Value, ',') {
		one := l
		if one.Value = v; one.text() == "" {
			continue
		}

		if n > 0 {
			one.Params = slices.DeleteFunc(slices.Clone(l.Params), func(p contentline.Param) bool { return p.Name == "PROP-ID" })
		}

		o := Object{"name": one.text()}
		r.common(l.Name, i, &one, o)
		one.rest(o)

		at := r.add(i.collection, one, o)
		if path == nil {
			path = at
		}
	}

	return path
}

// value converts the value itself. It reports whether that was possible.
func (r *reader) value(name string, i item, l *line, o Object) bool {
	v := l.text()

	switch {
	case v == "":
		return false
	case i.media:
		v = r.binary(l, o)
	case i.uri:
		v = l.Value
	}

	if i.uri && !jsschema.IsURI(v) {
		return false
	}

	switch name {
	case "EMAIL":
		if !jsschema.IsEmail(v) {
			return false
		}
	case "LANG":
		if !jsschema.IsLanguage(v) {
			return false
		}
	case "IMPP", "SOCIALPROFILE":
		r.service(name, l, o)

		if name == "IMPP" {
			o["vCardName"] = "impp"
		} else if !jsschema.IsURI(l.Value) || strings.EqualFold(l.Param("VALUE"), "TEXT") {
			o["user"] = v

			return true
		} else {
			v = l.Value
		}
	}

	o[i.value] = v

	return true
}

func (r *reader) service(name string, l *line, o Object) {
	service, user := "SERVICE-TYPE", "USERNAME"
	if l.Param(service) == "" && l.Param("X-SERVICE-TYPE") != "" {
		service = "X-SERVICE-TYPE"
	}

	if l.Param(user) == "" && l.Param("X-USER") != "" {
		user = "X-USER"
	}

	jsobj.Put(o, "service", l.use(service))
	jsobj.Put(o, "user", l.use(user))

	// Apple names the service in TYPE.
	if types := l.allTypes(); l.Name == "X-SOCIALPROFILE" && o["service"] == nil {
		for i, t := range types {
			if !strings.EqualFold(t, "pref") && !strings.EqualFold(t, "home") && !strings.EqualFold(t, "work") {
				o["service"] = t

				l.keepTypes(slices.Delete(types, i, i+1))

				break
			}
		}
	}

	_ = name
}

// binary returns the URI of a file. Version 3.0 has its data in the text.
func (r *reader) binary(l *line, o Object) string {
	if kind := l.Param("MEDIATYPE"); kind != "" {
		o["mediaType"] = l.use("MEDIATYPE")
	}

	if e := l.Param("ENCODING"); !strings.EqualFold(e, "B") && !strings.EqualFold(e, "BASE64") {
		return l.Value
	}

	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(l.Value, " ", ""))
	if err != nil {
		return ""
	}

	l.used = append(l.used, "ENCODING")
	kind := ""

	var left []string

	for _, t := range l.allTypes() {
		if m, ok := formats[strings.ToUpper(t)]; ok {
			kind = m
		} else if strings.Contains(t, "/") {
			kind = strings.ToLower(t)
		} else {
			left = append(left, t)
		}
	}

	l.keepTypes(left)

	if kind == "" {
		kind, _, _ = strings.Cut(http.DetectContentType(data), ";")
	}

	o["mediaType"] = kind

	return "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString(data)
}

var formats = map[string]string{
	"JPEG": "image/jpeg", "JPG": "image/jpeg", "PNG": "image/png", "GIF": "image/gif", "WEBP": "image/webp", "HEIC": "image/heic",
	"BASIC": "audio/basic", "WAVE": "audio/wav", "MP3": "audio/mpeg", "PGP": "application/pgp-keys", "X509": "application/pkix-cert",
}

// common converts what several properties have.
func (r *reader) common(name string, i item, l *line, o Object) {
	left := l.allTypes()

	if name == "TEL" {
		left = l.types(o, "features", featureWords, left)
	}

	if i.contexts {
		left = l.types(o, "contexts", contextWords, left)
	}

	if name == "EMAIL" {
		left = slices.DeleteFunc(left, func(s string) bool { return strings.EqualFold(s, "INTERNET") })
	}

	if i.pref {
		left = l.pref(o, left)
	}

	l.keepTypes(left)

	if label := r.labels[strings.ToLower(l.Group)]; label != "" && i.label {
		o["label"] = label
		r.labeled[strings.ToLower(l.Group)] = true
	}

	switch i.collection {
	case "personalInfo":
		l.level(name, o)
		l.index(o)
	case "directories":
		l.index(o)
	case "notes":
		l.note(o)
	}
}

func (l *line) level(name string, o Object) {
	level := strings.ToLower(l.Param("LEVEL"))
	if name == "EXPERTISE" {
		level = js(levels, level)
	}

	if level == "high" || level == "medium" || level == "low" {
		o["level"] = level

		l.use("LEVEL")
	}
}

func (l *line) index(o Object) {
	if n, err := strconv.ParseUint(l.Param("INDEX"), 10, 31); err == nil && n > 0 {
		o["listAs"] = float64(n)

		l.use("INDEX")
	}
}

func (l *line) pref(o Object, types []string) []string {
	n := len(types)

	types = slices.DeleteFunc(types, func(s string) bool { return strings.EqualFold(s, "PREF") })
	if len(types) < n {
		o["pref"] = 1.0
	}

	if v, err := strconv.ParseUint(l.Param("PREF"), 10, 31); err == nil && v >= 1 && v <= 100 {
		o["pref"] = float64(v)

		l.use("PREF")
	}

	return types
}

func (l *line) note(o Object) {
	if s, err := stamp(l.Param("CREATED")); err == nil {
		o["created"] = s

		l.use("CREATED")
	}

	author := Object{}
	jsobj.Put(author, "name", l.use("AUTHOR-NAME"))

	if jsschema.IsURI(l.Param("AUTHOR")) {
		author["uri"] = l.use("AUTHOR")
	}

	if len(author) > 0 {
		o["author"] = author
	}
}

// stamp reads a time in UTC in the basic or the extended format.
func stamp(s string) (string, error) {
	if len(s) > 16 { // an extended format, perhaps with fractions of a second
		s, _, _ = strings.Cut(s, ".")
		s = strings.TrimSuffix(s, "Z") + "Z"
	}

	t, err := jcal.ParseTime(strings.NewReplacer("-", "", ":", "").Replace(s))

	return jcal.Stamp(t.Local), err
}

// single converts the properties that a card has once, or that have a form of
// their own.
var single map[string]func(*reader, line) []string

func init() {
	single = map[string]func(*reader, line) []string{
		"FN": func(r *reader, l line) []string {
			if strings.EqualFold(l.Param("DERIVED"), "TRUE") || l.text() == "" {
				return nil
			}

			o := child(r.card, "name")
			o["full"] = l.text()
			l.rest(o)

			return []string{"name"}
		},
		"N":   (*reader).name,
		"ADR": (*reader).address,
		"ORG": (*reader).org,
		"CATEGORIES": func(r *reader, l line) []string {
			for _, v := range contentline.Split(l.Value, ',') {
				if v = contentline.Unescape(v); v != "" {
					child(r.card, "keywords")[v] = true
				}
			}

			return nil
		},
		"MEMBER": func(r *reader, l line) []string {
			// Only a UID that is there without "urn:uuid:" is meant without it.
			v := l.Value
			if bare, ok := strings.CutPrefix(v, "urn:uuid:"); ok && r.Known != nil && !r.Known(v) && r.Known(bare) {
				v = bare
			}

			child(r.card, "members")[v] = true

			return nil
		},
		"KIND":                     (*reader).kind,
		"X-ADDRESSBOOKSERVER-KIND": (*reader).kind,
		"RELATED":                  (*reader).related,
		"GRAMGENDER": func(r *reader, l line) []string {
			if v := strings.ToLower(l.Value); slices.Contains(jscard.Genders, v) {
				child(r.card, "speakToAs")["grammaticalGender"] = v
			} else {
				r.keep(l)
			}

			return nil
		},
		"UID":    func(r *reader, l line) []string { r.card["uid"] = l.text(); return nil },
		"PRODID": func(r *reader, l line) []string { jsobj.Put(r.card, "prodId", l.text()); return nil },
		"REV":    func(r *reader, l line) []string { return r.stamp("updated", l) },
		"CREATED": func(r *reader, l line) []string {
			return r.stamp("created", l)
		},
	}
}

func (r *reader) stamp(name string, l line) []string {
	if s, err := stamp(l.Value); err == nil {
		r.card[name] = s
	}

	return nil
}

func (r *reader) kind(l line) []string {
	if v := strings.ToLower(l.Value); slices.Contains(jscard.Kinds, v) {
		r.card["kind"] = v
	} else {
		r.keep(l)
	}

	return nil
}

// member reads a member of a group as Apple writes it: always with
// "urn:uuid:", whether the UID has it or not.
func (r *reader) member(l line) {
	v := l.Value
	if bare, ok := strings.CutPrefix(v, "urn:uuid:"); ok && (r.Known == nil || !r.Known(v)) {
		v = bare
	}

	if v != "" {
		child(r.card, "members")[v] = true
	}
}

func (r *reader) related(l line) []string {
	key := l.text()
	if key == "" {
		return nil
	}

	o := child(child(r.card, "relatedTo"), key)

	var left []string

	set, _ := o["relation"].(Object)
	if set == nil {
		set = Object{}
	}

	for _, t := range lower(l.allTypes()) {
		if slices.Contains(jscard.Relations, t) {
			set[t] = true
		} else {
			left = append(left, t)
		}
	}

	o["relation"] = set

	l.keepTypes(left)
	l.rest(o)

	return nil
}

type part struct {
	kind, value   string
	index, second int
}

// split takes a structured value apart. Values that older programs find in a
// second place count once (sections 2.5.5 and 2.6.1).
func split(value string, kinds []string) []part {
	var all []part

	fields := contentline.Split(value, ';')
	for i, f := range fields[:min(len(fields), len(kinds))] {
		for j, v := range contentline.Split(f, ',') {
			if v = contentline.Unescape(v); v != "" {
				all = append(all, part{kinds[i], v, i, j})
			}
		}
	}

	has := func(index int, value string) bool {
		return slices.ContainsFunc(all, func(p part) bool { return p.index == index && p.value == value })
	}

	if len(kinds) == len(nameParts) {
		return slices.DeleteFunc(all, func(p part) bool { return p.index == 0 && has(5, p.value) || p.index == 4 && has(6, p.value) })
	}

	if slices.ContainsFunc(all, func(p part) bool { return p.index > 6 }) {
		all = slices.DeleteFunc(all, func(p part) bool { return p.index == 1 || p.index == 2 })
	}

	// The new components stand where the old ones did, as in figure 15.
	place := func(p part) int {
		if i, ok := older["address"][p.kind]; ok {
			return i
		}

		return p.index
	}

	slices.SortStableFunc(all, func(a, b part) int { return place(a) - place(b) })

	return all
}

// components sets the parts of a name or an address, in the order that
// JSCOMPS gives, if it is there and valid (section 3.3.1).
func components(o Object, l *line, kinds []string) {
	all := split(l.Value, kinds)
	if len(all) == 0 {
		return
	}

	if ordered, separator, ok := arrange(l.Param("JSCOMPS"), all); ok {
		o["components"], o["isOrdered"] = ordered, true
		jsobj.Put(o, "defaultSeparator", separator)
	} else {
		list := make([]any, len(all))
		for i, p := range all {
			list[i] = Object{"kind": p.kind, "value": p.value}
		}

		o["components"] = list
	}

	l.used = append(l.used, "JSCOMPS")
}

func arrange(s string, all []part) (list []any, separator string, ok bool) {
	entries := contentline.Split(s, ';')
	if s == "" || len(entries) < 2 {
		return nil, "", false
	}

	seen := map[part]bool{}

	for i, e := range entries {
		if v, is := strings.CutPrefix(e, "s,"); is {
			if v = contentline.Unescape(v); i == 0 {
				separator = v
			} else {
				list = append(list, Object{"kind": "separator", "value": v})
			}

			continue
		}

		if i == 0 {
			if e != "" {
				return nil, "", false
			}

			continue
		}

		first, second, _ := strings.Cut(e, ",")
		a, err1 := strconv.Atoi(first)
		b, err2 := strconv.Atoi(cmp.Or(second, "0"))

		at := slices.IndexFunc(all, func(p part) bool { return p.index == a && p.second == b })
		if err1 != nil || err2 != nil || at < 0 || seen[all[at]] {
			return nil, "", false
		}

		seen[all[at]] = true
		list = append(list, Object{"kind": all[at].kind, "value": all[at].value})
	}

	return list, separator, len(seen) == len(all)
}

func sortValues(l *line) []string {
	s := strings.Join(l.ParamValues("SORT-AS"), ",")
	l.used = append(l.used, "SORT-AS")

	return contentline.Split(s, ',')
}

func (r *reader) name(l line) []string {
	o := Object{}
	components(o, &l, nameParts)

	if o["components"] == nil {
		return nil
	}

	sorted := Object{}

	for i, v := range sortValues(&l) {
		if v = contentline.Unescape(v); v != "" && i < len(nameParts) &&
			slices.ContainsFunc(o["components"].([]any), func(c any) bool { return c.(Object)["kind"] == nameParts[i] }) {
			sorted[nameParts[i]] = v
		}
	}

	if len(sorted) > 0 {
		o["sortAs"] = sorted
	}

	l.rest(o)

	to := child(r.card, "name")
	for k, v := range o {
		to[k] = v
	}

	return []string{"name"}
}

func (r *reader) org(l line) []string {
	o := Object{}

	var units []any

	sorted := sortValues(&l)

	for i, v := range contentline.Split(l.Value, ';') {
		v = contentline.Unescape(v)
		if v == "" {
			continue
		}

		to := o
		if i > 0 {
			to = Object{}
			units = append(units, to)
		}

		to["name"] = v

		if i < len(sorted) {
			jsobj.Put(to, "sortAs", contentline.Unescape(sorted[i]))
		}
	}

	if units != nil {
		o["units"] = units
	}

	if len(o) == 0 {
		return nil
	}

	l.keepTypes(l.types(o, "contexts", contextWords, l.allTypes()))
	l.rest(o)

	return r.add("organizations", l, o)
}

func (r *reader) address(l line) []string {
	o := Object{}
	components(o, &l, addressParts)
	jsobj.Put(o, "full", l.use("LABEL"))

	if g := l.Param("GEO"); jsschema.IsGeo(g) {
		o["coordinates"] = l.use("GEO")
	}

	if z := r.zone(l.Param("TZ")); z != "" {
		o["timeZone"] = z

		l.use("TZ")
	}

	if countryForm.MatchString(l.Param("CC")) {
		o["countryCode"] = l.use("CC")
	}

	if len(o) == 0 {
		return nil
	}

	l.keepTypes(l.pref(o, l.types(o, "contexts", addressWords, l.allTypes())))
	l.rest(o)

	return r.add("addresses", l, o)
}

var plainGeo = regexp.MustCompile(`^\+?(-?\d+(?:\.\d+)?)[;,]\+?(-?\d+(?:\.\d+)?)$`)

// position reads a GEO, TZ or X-ABADR property: a property of an address.
func (r *reader) position(l line) (name, v string) {
	switch text := l.text(); l.Name {
	case "GEO":
		if plainGeo.MatchString(text) {
			return "coordinates", plainGeo.ReplaceAllString(text, "geo:$1,$2")
		}

		if jsschema.IsGeo(l.Value) {
			return "coordinates", l.Value
		}
	case "TZ":
		return "timeZone", r.zone(text)
	case "X-ABADR":
		if countryForm.MatchString(text) && l.Group != "" {
			return "countryCode", strings.ToUpper(text)
		}
	}

	return "", ""
}

var countryForm = regexp.MustCompile(`^[A-Za-z]{2}$`)

// places reads GEO, TZ and X-ABADR into the address that they belong to
// (section 2.8.3), or into one of their own.
func (r *reader) places(comp *contentline.Component) {
	single := map[string]Object{} // group to address

	for _, p := range comp.Properties {
		if p.Name != "GEO" && p.Name != "TZ" && p.Name != "X-ABADR" {
			continue
		}

		l, g := line{Property: p}, strings.ToLower(p.Group)
		name, v := r.position(l)

		o := r.addressOf(g)
		if o == nil || o[name] != nil {
			o = single[g]
		}

		switch {
		case v == "" || p.Name == "X-ABADR" && o == nil:
			r.keep(l)
		case o == nil || o[name] != nil:
			o = Object{name: v}
			l.rest(o)
			r.add("addresses", l, o)

			single[g] = o
		default:
			o[name] = v
		}
	}
}

// addressOf is the only address of a group, or the only one without a group.
func (r *reader) addressOf(group string) Object {
	var found []string

	for _, key := range jsobj.Keys(r.card["addresses"]) {
		in := ""

		for g, paths := range r.grouped {
			if slices.ContainsFunc(paths, func(p []string) bool { return p[0] == "addresses" && p[1] == key }) {
				in = g
			}
		}

		if in == group {
			found = append(found, key)
		}
	}

	if len(found) != 1 {
		return nil
	}

	return jsobj.Inner(r.card["addresses"], found[0])
}

var dateForm = regexp.MustCompile(`^(?:(\d{4})-?|--)(?:(\d\d)(?:-?(\d\d))?)?(?:T00:?00(?::?00)?)?$`)

// date reads a date, a part of one, or a time in UTC (section 2.2.2).
func date(l *line) Object {
	v := strings.TrimSpace(l.Value)

	if len(v) > 10 && strings.HasSuffix(v, "Z") {
		if s, err := stamp(v); err == nil {
			return Object{"@type": "Timestamp", "utc": s}
		}
	}

	m := dateForm.FindStringSubmatch(v)
	scale := strings.ToLower(l.Param("CALSCALE"))

	if m == nil || scale != "" && scale != "gregorian" || strings.EqualFold(l.Param("VALUE"), "TEXT") {
		return nil
	}

	// Apple writes a year that is not known as this one.
	if omit := l.Param("X-APPLE-OMIT-YEAR"); omit != "" && omit == m[1] {
		m[1] = ""
	}

	l.used = append(l.used, "CALSCALE", "X-APPLE-OMIT-YEAR")
	o := Object{}

	for i, name := range []string{"year", "month", "day"} {
		if n, err := strconv.Atoi(m[i+1]); err == nil {
			o[name] = float64(n)
		}
	}

	if o["year"] == nil && o["day"] == nil {
		return nil
	}

	return o
}

var dateKinds = map[string]string{
	"BDAY": "birth", "BIRTHPLACE": "birth", "DEATHDATE": "death", "DEATHPLACE": "death", "ANNIVERSARY": "wedding", "X-ABDATE": "wedding",
}

// dates reads the anniversaries (section 2.5.1).
func (r *reader) dates(comp *contentline.Component) {
	found := map[string]Object{}

	for _, p := range comp.Properties {
		if dateKinds[p.Name] != "" && !strings.HasSuffix(p.Name, "PLACE") {
			r.anniversary(line{Property: p}, found)
		}
	}

	for _, p := range comp.Properties {
		if dateKinds[p.Name] != "" && strings.HasSuffix(p.Name, "PLACE") {
			r.placeOf(line{Property: p}, found[dateKinds[p.Name]])
		}
	}
}

func (r *reader) anniversary(l line, found map[string]Object) {
	kind := dateKinds[l.Name]

	if l.Name == "X-ABDATE" {
		g := strings.ToLower(l.Group)
		if r.labels[g] != "Anniversary" {
			r.keep(l)

			return
		}

		r.labeled[g] = true

		l.keepTypes(l.pref(Object{}, l.allTypes()))
	}

	d := date(&l)
	if d == nil || jscard.CheckDate(d) != nil || found[kind] != nil && kind != "wedding" {
		r.keep(l)

		return
	}

	o := Object{"kind": kind, "date": d}
	found[kind] = o

	l.rest(o)
	r.add("anniversaries", l, o)
}

// placeOf adds the place to an anniversary that has a date.
func (r *reader) placeOf(l line, o Object) {
	place := Object{}

	switch uri := strings.EqualFold(l.Param("VALUE"), "URI"); {
	case uri && jsschema.IsGeo(l.Value):
		place["coordinates"] = l.Value
	case !uri && l.text() != "":
		place["full"] = l.text()
	}

	if o == nil || len(place) == 0 || o["place"] != nil {
		r.keep(l)

		return
	}

	l.rest(place)
	o["place"] = place
}

// finish reads what depends on groups, and the extensions.
func (r *reader) finish(comp *contentline.Component) {
	for _, paths := range r.grouped {
		var orgs []string

		for _, p := range paths {
			if p[0] == "organizations" {
				orgs = append(orgs, p[1])
			}
		}

		for _, p := range paths {
			if o, _ := jsobj.Get(r.card, p...).(Object); p[0] == "titles" && len(orgs) == 1 {
				o["organizationId"] = orgs[0]
			}
		}
	}

	for _, p := range comp.Properties {
		if p.Name == "X-ABLABEL" && !r.labeled[strings.ToLower(p.Group)] {
			r.keep(line{Property: p})
		}
	}

	if len(r.left) > 0 {
		r.card["vCardProps"] = r.left
	}

	// The group matters only if something of it had to be kept.
	for _, v := range r.left {
		params, _ := v.([]any)[1].(Object)
		group := jsobj.Text(params, "group")

		for _, path := range r.grouped[group] {
			if o, _ := jsobj.Get(r.card, path...).(Object); o != nil {
				child(o, "vCardParams")["group"] = group
			}
		}
	}

	if r.card["members"] != nil {
		r.card["kind"] = "group"
	}

	jcal.ReadExtensions(r.card, comp.Properties, "vCard")
}
