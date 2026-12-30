// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package imip

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// language holds the words for the part that people read.
type language struct {
	name                                                string
	weekdays                                            [7]string
	months                                              [12]string
	day                                                 func(l *language, t time.Time) string
	oclock                                              string
	to, when, where, organizer, note, repeats, untitled string
	invite, change, cancel, replied                     string    // subjects
	invites, changes, cancels                           string    // with the name of the organizer
	answers                                             [3]string // accepted, tentative, declined: subjects
	answered                                            [3]string // with the name of the participant
	others                                              string    // with the number of further dates
	alert, reminds, busy                                string
}

var languages = map[string]*language{
	"en": {
		name:     "en",
		weekdays: [7]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"},
		months:   [12]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
		day: func(l *language, t time.Time) string {
			return fmt.Sprintf("%s, %d %s %d", l.weekdays[t.Weekday()], t.Day(), l.months[t.Month()-1], t.Year())
		},
		to: "to", when: "When", where: "Where", organizer: "Organizer", note: "Description", repeats: "This event repeats.", untitled: "Untitled event",
		invite: "Invitation: %s", change: "Changed: %s", cancel: "Cancelled: %s", replied: "Answer: %s",
		invites: "%s invites you to an event.", changes: "%s has changed an event.", cancels: "%s has cancelled an event.",
		answers:  [3]string{"Accepted: %s", "Tentative: %s", "Declined: %s"},
		answered: [3]string{"%s accepts the invitation.", "%s will perhaps come.", "%s declines the invitation."},
		others:   "The message is also about %d more dates of this event.",
		alert:    "Reminder: %s", reminds: "This is the reminder of an event in your calendar.", busy: "Busy",
	},
	"de": {
		name:     "de",
		weekdays: [7]string{"Sonntag", "Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag"},
		months:   [12]string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"},
		day: func(l *language, t time.Time) string {
			return fmt.Sprintf("%s, %d. %s %d", l.weekdays[t.Weekday()], t.Day(), l.months[t.Month()-1], t.Year())
		},
		oclock: " Uhr", to: "bis", when: "Wann", where: "Wo", organizer: "Organisiert von", note: "Beschreibung", repeats: "Dieser Termin wiederholt sich.", untitled: "Termin ohne Titel",
		invite: "Einladung: %s", change: "Geändert: %s", cancel: "Abgesagt: %s", replied: "Antwort: %s",
		invites: "%s lädt zu einem Termin ein.", changes: "%s hat einen Termin geändert.", cancels: "%s hat einen Termin abgesagt.",
		answers:  [3]string{"Zugesagt: %s", "Unter Vorbehalt: %s", "Abgelehnt: %s"},
		answered: [3]string{"%s nimmt die Einladung an.", "%s kommt vielleicht.", "%s lehnt die Einladung ab."},
		others:   "Die Nachricht betrifft noch %d weitere Tage dieses Termins.",
		alert:    "Erinnerung: %s", reminds: "Dies ist die Erinnerung an einen Termin im eigenen Kalender.", busy: "Belegt",
	},
}

// Busy is the title of what somebody does not tell more about.
func Busy(language string) string { return languageOf(language).busy }

// Languages lists those that a text can be written in.
func Languages() []string { return jsobj.SortedKeys(languages) }

func languageOf(name string) *language {
	if l := languages[name]; l != nil {
		return l
	}

	return languages["en"]
}

type text struct{ subject, body string }

const (
	longTitle = 200
	longNote  = 10_000
)

// describe says in words what a message is about.
func (l *language) describe(z *caltime.Zones, m Mail) text {
	e := m.Message.Events[0]
	who := cmp.Or(plain(m.From.Name, longTitle), m.From.Address)

	var subject, intro string

	switch m.Message.Method {
	case itip.Cancel:
		subject, intro = l.cancel, l.cancels
	case itip.Reply:
		subject, intro = l.replied, ""

		for _, key := range jsobj.Keys(e["participants"]) {
			if n, ok := map[string]int{"accepted": 0, "tentative": 1, "declined": 2}[jsobj.Text(jsobj.Inner(e["participants"], key), "participationStatus")]; ok {
				subject, intro = l.answers[n], l.answered[n]
			}
		}
	default:
		subject, intro = l.invite, l.invites
		if n, _ := e["sequence"].(float64); n > 0 {
			subject, intro = l.change, l.changes
		}
	}

	if intro != "" {
		intro = fmt.Sprintf(intro, who)
	}

	t := text{subject: fmt.Sprintf(subject, l.title(e)), body: l.body(z, e, intro)}
	if n := len(m.Message.Events) - 1; n > 0 {
		t.body += "\n" + fmt.Sprintf(l.others, n) + "\n"
	}

	return t
}

func (l *language) title(e Object) string {
	return cmp.Or(plain(jsobj.Text(e, "title"), longTitle), l.untitled)
}

func (l *language) body(z *caltime.Zones, e Object, intro string) string {
	var b strings.Builder

	if intro != "" {
		b.WriteString(intro + "\n\n")
	}

	b.WriteString(l.title(e) + "\n\n")

	line := func(name, value string) {
		if value != "" {
			b.WriteString(name + ": " + value + "\n")
		}
	}

	line(l.when, l.times(z, e))

	if e["recurrenceRule"] != nil {
		b.WriteString(l.repeats + "\n")
	}

	line(l.where, places(e))
	line(l.organizer, organizerOf(e))

	if note := jsobj.Text(e, "description"); note != "" && (e["descriptionContentType"] == nil || strings.HasPrefix(jsobj.Text(e, "descriptionContentType"), "text/plain")) {
		if r := []rune(note); len(r) > longNote {
			note = string(r[:longNote]) + "…"
		}

		b.WriteString("\n" + l.note + ":\n" + strings.TrimSpace(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(note)) + "\n")
	}

	return b.String()
}

func places(e Object) string {
	var all []string

	for _, key := range jsobj.Keys(e["locations"]) {
		if name := plain(jsobj.Text(jsobj.Inner(e["locations"], key), "name"), longTitle); name != "" {
			all = append(all, name)
		}
	}

	for _, key := range jsobj.Keys(e["virtualLocations"]) {
		if uri := plain(jsobj.Text(jsobj.Inner(e["virtualLocations"], key), "uri"), 2000); uri != "" {
			all = append(all, uri)
		}
	}

	return strings.Join(all, ", ")
}

func organizerOf(e Object) string {
	at := jsobj.Text(e, "organizerCalendarAddress")

	for _, key := range jsobj.Keys(e["participants"]) {
		if p := jsobj.Inner(e["participants"], key); itip.Same(jsobj.Text(p, "calendarAddress"), at) {
			if name := plain(jsobj.Text(p, "name"), longTitle); name != "" {
				return name
			}
		}
	}

	address, _ := AddressOf(at)

	return address
}

// times says when an event takes place, in its own time zone.
func (l *language) times(z *caltime.Zones, e Object) string {
	start, err := caltime.ParseLocal(cmp.Or(jsobj.Text(e, "start"), jsobj.Text(e, "due"))) // a task may have only the latter
	if err != nil {
		return ""
	}

	d, _ := caltime.ParseDuration(jsobj.Text(e, "duration"), false)
	name := jsobj.Text(e, "timeZone")

	loc, ok := z.Get(name)
	if !ok {
		loc = time.UTC
	}

	end := start.Add(d, loc)
	first := l.day(l, start.Fields())

	if e["showWithoutTime"] == true {
		// The end is the first moment that does not belong to it.
		if last := (end - 1).Midnight(); last > start.Midnight() {
			return first + " " + l.to + " " + l.day(l, last.Fields())
		}

		return first
	}

	clock := func(t caltime.Local) string { return t.Fields().Format("15:04") }
	zone := ""

	if name != "" {
		zone = " (" + name + ")"
	}

	switch {
	case end <= start:
		return first + ", " + clock(start) + l.oclock + zone
	case end.Midnight() == start.Midnight():
		return first + ", " + clock(start) + " " + l.to + " " + clock(end) + l.oclock + zone
	default:
		return first + ", " + clock(start) + l.oclock + " " + l.to + " " + l.day(l, end.Fields()) + ", " + clock(end) + l.oclock + zone
	}
}
