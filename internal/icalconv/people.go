// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package icalconv

import (
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

type pair struct{ ical, js string }

const partstat = "PARTSTAT"

// Values that a table does not have are preserved as a parameter.
var (
	kindsOfUser = []pair{{"INDIVIDUAL", "individual"}, {"GROUP", "group"}, {"RESOURCE", "resource"}, {"ROOM", "location"}}
	roles       = []pair{
		{"CHAIR", "chair"}, {"REQ-PARTICIPANT", "required"}, {"OPT-PARTICIPANT", "optional"}, {"NON-PARTICIPANT", "informational"},
	}
	states = []pair{
		{"NEEDS-ACTION", "needs-action"}, {"ACCEPTED", "accepted"}, {"DECLINED", "declined"}, {"TENTATIVE", "tentative"},
		{"DELEGATED", "delegated"},
	}
	attendeeWords = []struct {
		param, property string
		values          []pair
	}{{"CUTYPE", "kind", kindsOfUser}, {"ROLE", "role", roles}, {partstat, "participationStatus", states}}
	// progresses are the answers to a task that say more than that it is
	// accepted.
	progresses   = []string{"in-process", "completed", "failed"}
	attendeeSets = []pair{{"DELEGATED-FROM", "delegatedFrom"}, {"DELEGATED-TO", "delegatedTo"}, {"MEMBER", "memberOf"}}
)

// person converts the parameters of an ATTENDEE or ORGANIZER property into o,
// and returns those it used.
func person(p contentline.Property, o Object) []string {
	used := []string{"CN"}

	jsobj.Put(o, "name", p.Param("CN"))

	if v := p.Param("EMAIL"); jsschema.IsEmail(v) {
		o["email"] = v

		used = append(used, "EMAIL")
	}

	if v, ok := mailbox(p.Param("SENT-BY")); ok {
		o["sentBy"] = v

		used = append(used, "SENT-BY")
	}

	return used
}

func attendee(p contentline.Property, o Object) []string {
	used := append(person(p, o), "RSVP", "OWNER")

	for _, name := range []pair{{"RSVP", "expectReply"}, {"OWNER", "isOwner"}} {
		if strings.EqualFold(p.Param(name.ical), "TRUE") {
			o[name.js] = true
		}
	}

	for _, w := range attendeeWords {
		for _, v := range w.values {
			if strings.EqualFold(p.Param(w.param), v.ical) {
				o[w.property] = v.js

				used = append(used, w.param)
			}
		}
	}

	for _, s := range attendeeSets {
		set := Object{}

		for _, v := range p.ParamValues(s.ical) {
			if jsschema.IsURI(v) {
				set[v] = true
			}
		}

		if len(set) > 0 {
			o[s.js] = set

			used = append(used, s.ical)
		}
	}

	return used
}

// people reads the organizer, the attendees and the participants.
func (e *event) people() error {
	organizer := e.comp.Get("ORGANIZER")
	if organizer != nil && !jsschema.IsURI(organizer.Value) {
		e.keep(*organizer)

		organizer = nil
	}

	owners := false
	found := map[string]string{} // address to key

	for _, p := range e.comp.Properties {
		if p.Name != "ATTENDEE" {
			continue
		}

		address := strings.ToLower(p.Value)

		// JSCalendar has participants with an address only with an organizer.
		if organizer == nil || !jsschema.IsURI(p.Value) || found[address] != "" {
			e.keep(p)

			continue
		}

		o := Object{"calendarAddress": p.Value}
		used := attendee(p, o)

		if progress := strings.ToLower(p.Param(partstat)); e.task && slices.Contains(progresses, progress) {
			o["participationStatus"], o["progress"] = "accepted", progress

			used = append(used, partstat)
		}

		owners = owners || o["isOwner"] == true

		found[address] = e.add("participants", p.Param("JSID"), p.Value, o)
		e.rest(jsobj.Pointer("participants", found[address], "calendarAddress"), p, used...)
	}

	if organizer != nil {
		e.organizer(*organizer, owners, found)
	}

	for _, c := range e.comp.Components {
		if c.Name == "PARTICIPANT" {
			e.participant(c, organizer != nil, found)
		}
	}

	return nil
}

func (e *event) organizer(p contentline.Property, owners bool, found map[string]string) {
	e.o["organizerCalendarAddress"] = p.Value

	o := Object{"calendarAddress": p.Value, "isOwner": true}
	used := person(p, o)
	jsobj.Put(e.o, "sentBy", jsobj.Text(o, "sentBy"))

	e.rest("organizerCalendarAddress", p, used...)

	address := strings.ToLower(p.Value)
	if key := found[address]; key != "" {
		for name, v := range o {
			if all := jsobj.Inner(e.o["participants"], key); all[name] == nil {
				all[name] = v
			}
		}

		return
	}

	if len(o) > 2 || !owners {
		found[address] = e.add("participants", p.Param("JSID"), p.Value, o)
	}
}

func (e *event) participant(c *contentline.Component, organized bool, found map[string]string) {
	t := newPart(c)
	id, other := identity(e.o["uid"], c)
	address := c.Value("CALENDAR-ADDRESS")

	key := found[strings.ToLower(address)]
	if key != "" {
		t.o = jsobj.Inner(e.o["participants"], key)
	} else if jsschema.IsURI(address) && organized {
		t.o["calendarAddress"] = address

		if id == "" || c.Get("JSID") == nil {
			id, other = jcal.Key(address), c.Get("UID") != nil
		}
	}

	t.describe(c)

	t.personal(c, other || key != "")
	e.inner(t, c)

	if key == "" {
		e.add("participants", id, c.String(), t.finish())
	} else {
		t.finish()
	}
}

// personal reads the properties of a PARTICIPANT component one by one.
func (t *part) personal(c *contentline.Component, uid bool) {
	for _, p := range c.Properties {
		switch p.Name {
		case "DESCRIPTION", "STYLED-DESCRIPTION", "JSID", "JSPROP":
		case "CALENDAR-ADDRESS":
			if t.o["calendarAddress"] == nil {
				t.keep(p)
			}
		case "SUMMARY":
			if t.o["name"] == nil {
				jsobj.Put(t.o, "name", contentline.Unescape(p.Value))
			}
		case "PARTICIPANT-TYPE":
			if !strings.EqualFold(p.Value, typeOf(t.o)) {
				t.keep(p)
			}
		case "UID":
			if uid {
				t.keep(p)
			}
		default:
			if !t.link(p) {
				t.keep(p)
			}
		}
	}
}

// people writes the organizer, the attendees and the participants.
func (w *out) people(o Object) {
	organizer := jsobj.Text(o, "organizerCalendarAddress")
	all := o["participants"]

	if organizer != "" {
		p := contentline.Property{Name: "ORGANIZER", Value: organizer}

		for _, key := range jsobj.Keys(all) {
			if who := jsobj.Inner(all, key); strings.EqualFold(jsobj.Text(who, "calendarAddress"), organizer) {
				if onlyOrganizer(who) {
					p = named(p, key)
				}

				writePerson(&p, who)
			}
		}

		if s := jsobj.Text(o, "sentBy"); s != "" && p.Param("SENT-BY") == "" {
			p = p.With("SENT-BY", mailto(s))
		}

		w.property("organizerCalendarAddress", p)
	}

	for _, key := range jsobj.Keys(all) {
		who := jsobj.Inner(all, key)
		address := jsobj.Text(who, "calendarAddress")

		if address != "" && (!strings.EqualFold(address, organizer) || !onlyOrganizer(who)) {
			w.attendee(key, who, strings.EqualFold(address, organizer))
		}

		if address == "" || who["description"] != nil || len(jsobj.Keys(who["links"])) > 0 || who["iCalendar"] != nil {
			w.participant(key, who)
		}
	}
}

func writePerson(p *contentline.Property, o Object) {
	param(p, "CN", jsobj.Text(o, "name"))
	param(p, "EMAIL", jsobj.Text(o, "email"))

	if s := jsobj.Text(o, "sentBy"); s != "" {
		*p = p.With("SENT-BY", mailto(s))
	}
}

// onlyOrganizer reports whether the ORGANIZER property says everything.
func onlyOrganizer(o Object) bool {
	o = jscal.SimplifyParticipant(o)
	for name := range o {
		switch name {
		case "calendarAddress", "name", "email", "sentBy", "isOwner", "description", "descriptionContentType", "links", "iCalendar":
		default:
			return false
		}
	}

	return o["isOwner"] == true
}

func (w *out) attendee(key string, o Object, organizer bool) {
	p := named(contentline.Property{Name: "ATTENDEE", Value: jsobj.Text(o, "calendarAddress")}, key)
	writePerson(&p, o)

	progress := jsobj.Text(o, "progress")
	if slices.Contains(progresses, progress) {
		p = p.With(partstat, strings.ToUpper(progress))
	}

	for _, word := range attendeeWords {
		if p.Param(word.param) != "" {
			continue
		}

		for _, v := range word.values {
			if jsobj.Text(o, word.property) == v.js {
				p = p.With(word.param, v.ical)
			}
		}
	}

	for _, s := range attendeeSets {
		if v := jsobj.Keys(o[s.js]); len(v) > 0 {
			p = p.With(s.ical, v...)
		}
	}

	if o["expectReply"] == true {
		p = p.With("RSVP", "TRUE")
	}

	if o["isOwner"] == true && !organizer {
		p = p.With("OWNER", "TRUE")
	}

	w.property(jsobj.Pointer("participants", key, "calendarAddress"), p)
}

func (w *out) participant(key string, o Object) {
	t := newOut("PARTICIPANT", o, "CALENDAR-ADDRESS", "DESCRIPTION", "STYLED-DESCRIPTION")

	address := jsobj.Text(o, "calendarAddress")
	if address == "" {
		t.text("name", "SUMMARY", jsobj.Text(o, "name"))
		t.identify(w.within, key)
	} else {
		t.c.Add("CALENDAR-ADDRESS", address)

		if t.keptValue("UID") == "" {
			t.c.Add("UID", jcal.Key(address))
		}
	}

	if t.keptValue("PARTICIPANT-TYPE") == "" {
		t.c.Add("PARTICIPANT-TYPE", typeOf(o))
	}

	t.describe(o)
	t.links(o)
	w.c.Components = append(w.c.Components, t.finish())
}

// uidOf is the UID of an object in an event. A key only has to be unique in the
// event, a UID in the whole world (RFC 9074, section 4).
func uidOf(within, key string) string {
	if jsschema.IsUUID(key) {
		return key
	}

	return jcal.Key(within + "/" + key)
}

// identify writes the UID of an object, and its key if that is another one.
func (w *out) identify(within, key string) {
	uid := w.keptValue("UID")
	if uid == "" {
		uid = uidOf(within, key)
		w.c.Add("UID", uid)
	}

	if uid != key {
		w.c.Add("JSID", key)
	}
}

// typeOf is the type of a participant (RFC 9073, section 6.2). JSCalendar only
// tells whether somebody takes part or is informed.
func typeOf(o Object) string {
	if o["role"] == "informational" {
		return "INACTIVE"
	}

	return "ACTIVE"
}
