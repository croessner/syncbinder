// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package icalconv

import (
	"encoding/base64"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

// part is a JSCalendar object that is made from a component, with what the
// component has beyond it.
type part struct {
	name                  string
	o                     Object
	properties, component []any
	converted             Object
}

func newPart(c *contentline.Component) *part {
	return &part{name: strings.ToLower(c.Name), o: Object{}}
}

// keep preserves a property that has no counterpart.
func (t *part) keep(p contentline.Property) { t.properties = append(t.properties, jcal.Property(p)) }

// silent are parameters that the conversion settles or that carry nothing.
var silent = []string{"VALUE", "TZID", "ENCODING", "JSID", "DERIVED"}

// rest preserves the parameters of a property that did not convert. The path
// names what the property became.
func (t *part) rest(path string, p contentline.Property, used ...string) {
	left := jcal.Parameters(p, slices.Concat(silent, used)...)
	if left == nil {
		return
	}

	if t.converted == nil {
		t.converted = Object{}
	}

	t.converted[path] = Object{"name": strings.ToLower(p.Name), "parameters": left}
}

func (t *part) finish() Object {
	if len(t.properties)+len(t.component)+len(t.converted) == 0 {
		return t.o
	}

	i := Object{"name": t.name}
	if len(t.properties) > 0 {
		i["properties"] = t.properties
	}

	if len(t.component) > 0 {
		i["components"] = t.component
	}

	if len(t.converted) > 0 {
		i["convertedProperties"] = t.converted
	}

	t.o["iCalendar"] = i

	return t.o
}

func (t *part) collection(name string) Object {
	all, ok := t.o[name].(Object)
	if !ok {
		all = Object{}
		t.o[name] = all
	}

	return all
}

// add puts v into a collection. The key is the one that the text names, or
// one made from it, so that the same text gives the same key again.
func (t *part) add(collection, id, text string, v Object) string {
	all := t.collection(collection)

	key := id
	if !jsschema.IsID(key) {
		key = jcal.Key(text)
	}

	for i, first := 2, key; all[key] != nil; i++ {
		key = jcal.Key(first + strconv.Itoa(i))
	}

	all[key] = v

	return key
}

func lower(values []string) []string {
	all := make([]string, len(values))
	for i, v := range values {
		all[i] = strings.ToLower(v)
	}

	return all
}

// linkOf converts a property that became a Link. It reports whether it was one.
func (t *part) link(p contentline.Property) bool {
	o, used := Object{}, []string{"FMTTYPE"}
	href := p.Value

	switch p.Name {
	case "ATTACH", "IMAGE":
		used = append(used, "FILENAME", "SIZE")

		jsobj.Put(o, "title", p.Param("FILENAME"))

		if n, err := strconv.ParseUint(p.Param("SIZE"), 10, 53); err == nil {
			o["size"] = float64(n)
		}

		if p.Name == "IMAGE" {
			o["rel"] = "icon"

			if d := p.ParamValues("DISPLAY"); d != nil {
				o["display"] = jsobj.Set(lower(d))
			}

			used = append(used, "DISPLAY")
		}

		if strings.EqualFold(p.Param("ENCODING"), "BASE64") {
			if _, err := base64.StdEncoding.DecodeString(p.Value); err != nil {
				return false
			}

			href = "data:" + p.Param("FMTTYPE") + ";base64," + p.Value
		}
	case "URL":
		o["rel"] = "describedby"
	case "LINK":
		if v := p.Param("VALUE"); v != "" && !strings.EqualFold(v, "URI") {
			return false
		}

		used = append(used, "LABEL", "LINKREL")

		jsobj.Put(o, "title", p.Param("LABEL"))
		jsobj.Put(o, "rel", p.Param("LINKREL"))
	default:
		return false
	}

	if !jsschema.IsURI(href) {
		return false
	}

	jsobj.Put(o, "contentType", p.Param("FMTTYPE"))

	if o["href"] = href; o["rel"] == "icon" && !jscal.IsImage(o) {
		return false
	}

	key := t.add("links", p.Param("JSID"), p.Value, o)
	t.rest(jsobj.Pointer("links", key), p, used...)

	return true
}

func derived(p *contentline.Property) bool {
	return p != nil && strings.EqualFold(p.Param("DERIVED"), "TRUE")
}

// describe converts DESCRIPTION and STYLED-DESCRIPTION, whichever is the
// original.
func (t *part) describe(c *contentline.Component) {
	plain, styled := c.Get("DESCRIPTION"), c.Get("STYLED-DESCRIPTION")

	if styled != nil {
		kind := strings.ToLower(styled.Param("FMTTYPE"))
		if v := styled.Param("VALUE"); v != "" && !strings.EqualFold(v, "TEXT") || kind != "" && !jscal.IsText(kind) {
			t.keep(*styled)
			styled = nil
		} else if plain != nil && derived(styled) && !derived(plain) {
			styled = nil
		}
	}

	p := plain
	if styled != nil {
		p = styled
		jsobj.Put(t.o, "descriptionContentType", styled.Param("FMTTYPE"))
	}

	if p != nil {
		t.o["description"] = contentline.Unescape(p.Value)
		t.rest("description", *p, "FMTTYPE")
	}
}

var (
	tags   = regexp.MustCompile(`(?s)<[^>]*>`)
	breaks = regexp.MustCompile(`(?i)<(br|/p|/div|/li|/h[1-6]|/tr)\b[^>]*>`)
	hidden = regexp.MustCompile(`(?is)<(style|script|head)\b.*?</(style|script|head)>`)
)

func plainText(s string) string {
	s = breaks.ReplaceAllString(hidden.ReplaceAllString(s, ""), "\n")

	return strings.TrimSpace(html.UnescapeString(tags.ReplaceAllString(s, "")))
}

// out writes a component from an object.
type out struct {
	c         *contentline.Component
	within    string // the UID of the event
	converted Object
	kept      []contentline.Property
}

// newOut begins a component with what the object preserves for it. Properties
// that the object itself decides on are not taken from there.
func newOut(name string, o Object, own ...string) *out {
	w := &out{c: &contentline.Component{Name: name}}
	i, _ := o["iCalendar"].(Object)
	w.converted, _ = i["convertedProperties"].(Object)

	properties, _ := i["properties"].([]any)
	for _, v := range properties {
		if p, ok := jcal.ParseProperty(v); ok && !slices.Contains(own, p.Name) && p.Name != "JSPROP" && p.Name != "JSID" {
			w.kept = append(w.kept, p)
		}
	}

	// The text may not nest deeper than Read allows.
	depth := 1
	if name == eventName || name == taskName {
		depth = 2
	}

	components, _ := i["components"].([]any)
	for _, v := range components {
		if c, ok := jcal.ParseComponent(v, depth); ok && !slices.Contains([]string{eventName, taskName, "VCALENDAR", "VTIMEZONE"}, c.Name) {
			w.c.Components = append(w.c.Components, c)
		}
	}

	return w
}

func (w *out) keptValue(name string) string {
	for i := range w.kept {
		if w.kept[i].Name == name {
			return w.kept[i].Value
		}
	}

	return ""
}

// property appends p with the parameters that were preserved for the path.
func (w *out) property(path string, p contentline.Property) {
	if c, ok := w.converted[path].(Object); ok && strings.EqualFold(jsobj.Text(c, "name"), p.Name) {
		p = jcal.WithParameters(p, c["parameters"])
	}

	w.c.Append(p)
}

func (w *out) text(path, name, v string) {
	if v != "" {
		w.property(path, contentline.Property{Name: name, Value: contentline.Escape(v)})
	}
}

// finish appends what was preserved, after everything else.
func (w *out) finish() *contentline.Component {
	w.c.Properties = append(w.c.Properties, w.kept...)

	return w.c
}

// named adds the key of an object, unless the text gives the same one.
func named(p contentline.Property, key string) contentline.Property {
	if key != jcal.Key(p.Value) {
		p = p.With("JSID", key)
	}

	return p
}

func param(p *contentline.Property, name, v string) {
	if v != "" {
		*p = p.With(name, v)
	}
}

func (w *out) links(o Object) {
	for _, key := range jsobj.Keys(o["links"]) {
		w.link(key, jsobj.Inner(o["links"], key))
	}
}

// linkForm says which property and which parameter for the title suit a link.
func (w *out) linkForm(l Object) (name, title string) {
	switch rel := jsobj.Text(l, "rel"); {
	case rel == "" || rel == "enclosure":
		return "ATTACH", "FILENAME"
	case rel == "icon" && jscal.IsImage(l):
		return "IMAGE", "FILENAME"
	case rel == "describedby" && w.c.Get("URL") == nil && l["title"] == nil:
		return "URL", "LABEL"
	}

	return "LINK", "LABEL"
}

func (w *out) link(key string, l Object) {
	name, title := w.linkForm(l)
	p := contentline.Property{Name: name, Value: jsobj.Text(l, "href")}

	if head, data, ok := strings.Cut(p.Value, ";base64,"); ok && strings.HasPrefix(head, "data:") && title == "FILENAME" {
		if _, err := base64.StdEncoding.DecodeString(data); err == nil {
			p.Value = data
			p = p.With("ENCODING", "BASE64").With("VALUE", "BINARY")
		}
	}

	if (name == "IMAGE" || name == "LINK") && p.Param("VALUE") == "" {
		p = p.With("VALUE", "URI")
	}

	p = named(p, key)

	param(&p, "FMTTYPE", jsobj.Text(l, "contentType"))
	param(&p, title, jsobj.Text(l, "title"))

	if n, ok := l["size"].(float64); ok && title == "FILENAME" {
		p = p.With("SIZE", jcal.Number(n))
	}

	if d := upper(jsobj.Keys(l["display"])); len(d) > 0 && name == "IMAGE" {
		p = p.With("DISPLAY", d...)
	}

	if name == "LINK" {
		param(&p, "LINKREL", jsobj.Text(l, "rel"))
	}

	w.property(jsobj.Pointer("links", key), p)
}

func upper(values []string) []string {
	all := make([]string, len(values))
	for i, v := range values {
		all[i] = strings.ToUpper(v)
	}

	return all
}

func (w *out) describe(o Object) {
	text := jsobj.Text(o, "description")

	kind := jsobj.Text(o, "descriptionContentType")
	if text == "" || kind == "" || strings.EqualFold(kind, "text/plain") {
		w.text("description", "DESCRIPTION", text)

		return
	}

	w.property("description", contentline.Property{Name: "STYLED-DESCRIPTION", Value: contentline.Escape(text)}.With("VALUE", "TEXT").With("FMTTYPE", kind))
	w.c.Append(contentline.Property{Name: "DESCRIPTION", Value: contentline.Escape(plainText(text))}.With("DERIVED", "TRUE"))
}

// mailbox is the address in a mailto URI that holds nothing else.
func mailbox(uri string) (string, bool) {
	if len(uri) < 7 || !strings.EqualFold(uri[:7], "mailto:") {
		return "", false
	}

	s, err := url.PathUnescape(uri[7:])

	return s, err == nil && !strings.ContainsAny(uri, "?,") && jsschema.IsEmail(s)
}

func mailto(address string) string {
	return "mailto:" + strings.ReplaceAll(url.PathEscape(address), "%40", "@")
}
