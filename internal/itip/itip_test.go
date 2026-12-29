// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package itip

import (
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jsobj"
)

const (
	ann  = "mailto:ann@example.org"
	ben  = "mailto:ben@example.org"
	cleo = "mailto:cleo@example.net"
)

func side(t *testing.T, own string) *Side {
	t.Helper()

	z, err := caltime.Shipped()
	if err != nil {
		t.Fatal(err)
	}

	return &Side{Rules: z, Now: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC), Own: []string{own}}
}

func parse(t *testing.T, s string) Object {
	t.Helper()

	var o Object
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		t.Fatal(err, s)
	}

	return o
}

const base = `{"@type":"Event","uid":"u1","updated":"2026-04-01T00:00:00Z","title":"Talk","start":"2026-05-04T10:00:00","timeZone":"Europe/Berlin",
	"duration":"PT1H","sequence":1,"organizerCalendarAddress":"mailto:ann@example.org","participants":{
	"a":{"calendarAddress":"mailto:ann@example.org","isOwner":true,"participationStatus":"accepted"},
	"b":{"calendarAddress":"mailto:ben@example.org"},"c":{"calendarAddress":"mailto:cleo@example.net","participationStatus":"tentative","scheduleSequence":1}}}`

// event is the base event with a patch.
func event(t *testing.T, patch string) Object {
	t.Helper()

	o, err := jsobj.Apply(parse(t, base), parse(t, patch))
	if err != nil {
		t.Fatal(err)
	}

	return o
}

const weekly = `"recurrenceRule":{"frequency":"weekly","count":4}`

// told writes messages in short: method, receiver, and the occurrences.
func told(all []Message) string {
	var lines []string

	for _, m := range all {
		line := m.Method + " " + strings.TrimPrefix(m.To[:strings.IndexByte(m.To, '@')], "mailto:")
		if m.Quiet {
			line += " quiet"
		}

		for _, e := range m.Events {
			if id := jsobj.Text(e, recurrenceID); id != "" {
				line += " " + id[:10]
			}

			if len(m.Events) > 0 && m.Method == Reply {
				line += " " + jsobj.Text(jsobj.Inner(e[participants], jsobj.Keys(e[participants])[0]), status)
			}
		}

		lines = append(lines, line)
	}

	slices.Sort(lines)

	return strings.Join(lines, "\n")
}

func TestOrganizer(t *testing.T) {
	for _, c := range []struct{ name, before, after, want string }{
		{"new", ``, `{}`, "request ben\nrequest cleo"},
		{"draft", ``, `{"isDraft":true}`, ""},
		{"draft ends", `{"isDraft":true}`, `{}`, "request ben\nrequest cleo"},
		{"draft deleted", `{"isDraft":true}`, ``, ""},
		{"title", `{}`, `{"title":"Walk"}`, "request ben\nrequest cleo"},
		{"alert", `{}`, `{"useDefaultAlerts":true,"color":"red","updated":"2026-04-02T00:00:00Z"}`, ""},
		{"answer noted", `{}`, `{"participants/b/participationStatus":"accepted","participants/b/scheduleUpdated":"2026-04-02T00:00:00Z"}`, "request ben quiet\nrequest cleo quiet"},
		{"bookkeeping only", `{}`, `{"participants/b/scheduleUpdated":"2026-04-02T00:00:00Z"}`, ""},
		{"one more", `{"participants/c":null}`, `{}`, "request ben quiet\nrequest cleo"},
		{"one less", `{}`, `{"participants/c":null}`, "cancel cleo\nrequest ben quiet"},
		{"deleted", `{}`, ``, "cancel ben\ncancel cleo"},
		{"cancelled", `{}`, `{"status":"cancelled"}`, "cancel ben\ncancel cleo"},
		{"deleted after", `{"status":"cancelled"}`, ``, ""},
		{"excluded", `{` + weekly + `}`, `{` + weekly + `,"recurrenceOverrides":{"2026-05-11T10:00:00":{"excluded":true}}}`, "cancel ben 2026-05-11\ncancel cleo 2026-05-11"},
		{"one cancelled", `{` + weekly + `}`, `{` + weekly + `,"recurrenceOverrides":{"2026-05-11T10:00:00":{"status":"cancelled"}}}`, "cancel ben 2026-05-11\ncancel cleo 2026-05-11"},
		{"extra date gone", `{` + weekly + `,"recurrenceOverrides":{"2026-05-12T10:00:00":{}}}`, `{` + weekly + `}`, "cancel ben 2026-05-12\ncancel cleo 2026-05-12"},
		{"only once", `{` + weekly + `,"participants/c":null}`,
			`{` + weekly + `,"participants/c":null,"recurrenceOverrides":{"2026-05-11T10:00:00":{"participants/c":{"calendarAddress":"mailto:cleo@example.net"}}}}`,
			"request ben quiet\nrequest cleo 2026-05-11"},
		{"not once", `{` + weekly + `}`, `{` + weekly + `,"recurrenceOverrides":{"2026-05-11T10:00:00":{"participants/c":null}}}`, "cancel cleo 2026-05-11\nrequest ben quiet"},
		{"own alert once", `{` + weekly + `}`, `{` + weekly + `,"recurrenceOverrides":{"2026-05-11T10:00:00":{"color":"red"}}}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var before, after Object
			if c.before != "" {
				before = event(t, c.before)
			}

			if c.after != "" {
				after = event(t, c.after)
			}

			all, err := side(t, ann).Messages(before, after, Wish{})
			if got := told(all); err != nil || got != c.want {
				t.Fatalf("%v\n%s\nwant\n%s", err, got, c.want)
			}

			for _, m := range all {
				if m.Method == Cancel && c.after == "" && numberOf(m.Events[0]) != 2 {
					t.Error("sequence of a cancellation", m.Events[0][sequence])
				}
			}
		})
	}
}

func TestWishes(t *testing.T) {
	e := event(t, `{}`)

	all, err := side(t, ann).Messages(e, e, Wish{Force: []string{ben}})
	if got := told(all); err != nil || got != "request ben" {
		t.Fatal(got, err)
	}

	all, err = side(t, ann).Messages(nil, e, Wish{Without: []string{strings.ToUpper(ben)}})
	if got := told(all); err != nil || got != "request cleo" {
		t.Fatal(got, err)
	}

	s := side(t, ann)
	s.SentBy = "desk@example.org"

	all, err = s.Messages(nil, event(t, `{"hideAttendees":true,"alerts":{"1":{}},"participants/c/scheduleUpdated":"2026-01-01T00:00:00Z"}`), Wish{})
	if err != nil || len(all) != 2 {
		t.Fatal(all, err)
	}

	for _, m := range all {
		o := m.Events[0]
		if len(jsobj.Keys(o[participants])) != 2 || o["sentBy"] != "desk@example.org" || o[hidden] != nil || o["alerts"] != nil || strings.Contains(jsonOf(t, o), "schedule") {
			t.Error(m.To, jsonOf(t, o))
		}
	}
}

func jsonOf(t *testing.T, o Object) string {
	t.Helper()

	b, err := json.Marshal(o, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func TestAttendee(t *testing.T) {
	const yes, no = `"participants/b/participationStatus":"accepted"`, `"participants/b/participationStatus":"declined"`

	for _, c := range []struct {
		name, before, after, want string
		decline                   bool
	}{
		{"entered", ``, `{}`, "", false},
		{"accepted", `{}`, `{` + yes + `}`, "reply ann accepted", false},
		{"entered accepted", ``, `{` + yes + `}`, "reply ann accepted", false},
		{"alert", `{` + yes + `}`, `{` + yes + `,"color":"red"}`, "", false},
		{"deleted", `{` + yes + `}`, ``, "reply ann declined", false},
		{"deleted unanswered", `{}`, ``, "", false},
		{"deleted unanswered, told", `{}`, ``, "reply ann declined", true},
		{"deleted declined", `{` + no + `}`, ``, "", false},
		{"deleted cancelled", `{` + yes + `,"status":"cancelled"}`, ``, "", false},
		{"one not", `{` + weekly + `,` + yes + `}`, `{` + weekly + `,` + yes + `,"recurrenceOverrides":{"2026-05-11T10:00:00":{` + no + `}}}`, "reply ann 2026-05-11 declined", false},
		{"one deleted", `{` + weekly + `,` + yes + `}`, `{` + weekly + `,` + yes + `,"recurrenceOverrides":{"2026-05-11T10:00:00":{"excluded":true}}}`, "reply ann 2026-05-11 declined", false},
		{"one again", `{` + weekly + `,` + yes + `,"recurrenceOverrides":{"2026-05-11T10:00:00":{` + no + `}}}`, `{` + weekly + `,` + yes + `}`, "reply ann 2026-05-11 accepted", false},
		{"all but one", `{` + weekly + `}`, `{` + weekly + `,` + yes + `,"recurrenceOverrides":{"2026-05-11T10:00:00":{` + no + `}}}`, "reply ann accepted 2026-05-11 declined", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var before, after Object
			if c.before != "" {
				before = event(t, c.before)
			}

			if c.after != "" {
				after = event(t, c.after)
			}

			all, err := side(t, ben).Messages(before, after, Wish{Decline: c.decline})
			if got := told(all); err != nil || got != c.want {
				t.Fatalf("%v\n%s\nwant\n%s", err, got, c.want)
			}

			for _, m := range all {
				for _, e := range m.Events {
					if len(jsobj.Keys(e[participants])) != 1 || e[sequence] != 1.0 {
						t.Error(jsonOf(t, e))
					}
				}
			}
		})
	}
}

func take(t *testing.T, own, method, sender string, stored Object, message string) (Object, error) {
	t.Helper()

	var have []Object
	if stored != nil {
		have = []Object{stored}
	}

	edits, err := side(t, own).Take(method, sender, []Object{event(t, message)}, have)
	if err != nil {
		return nil, err
	}

	if len(edits) != 1 || stored != nil && !jsobj.Equal(edits[0].Old, stored) {
		t.Fatal(edits)
	}

	return edits[0].New, nil
}

func TestTakeRequest(t *testing.T) {
	e, err := take(t, ben, Request, ann, nil, `{"alerts":{"1":{}},"method":"request","color":"red"}`)
	if err != nil || e["alerts"] != nil || e["method"] != nil || e["color"] != nil || e["useDefaultAlerts"] != true {
		t.Fatal(e, err)
	}

	have := event(t, `{"color":"blue","privacy":"private","participants/b/participationStatus":"accepted"}`)

	// The answer holds as long as the time does.
	for patch, want := range map[string]any{
		`{"title":"Walk","updated":"2026-04-02T00:00:00Z"}`:                               "accepted",
		`{"start":"2026-05-04T12:00:00","sequence":2,"updated":"2026-04-02T00:00:00Z"}`:   nil,
		`{"participants/b/participationStatus":"tentative","color":"red","privacy":null}`: "tentative",
	} {
		e, err := take(t, ben, Request, ann, have, patch)
		if err != nil || e["color"] != "blue" || e["privacy"] != "private" || jsobj.Get(e, participants, "b", status) != want {
			t.Error(patch, jsonOf(t, e), err)
		}
	}

	for _, c := range []struct {
		own, method, sender, message string
		stored                       Object
		want                         error
	}{
		{ben, Request, ann, `{"sequence":0}`, have, ErrStale},
		{ben, Request, ann, `{"updated":"2026-03-01T00:00:00Z"}`, have, ErrStale},
		{ben, Request, cleo, `{}`, nil, ErrStranger},
		{ben, Request, cleo, `{"organizerCalendarAddress":"mailto:cleo@example.net","sequence":9}`, have, ErrStranger},
		{"mailto:dora@example.org", Request, ann, `{}`, nil, ErrUninvited},
		{ann, Request, ann, `{}`, nil, ErrOwn},
		{ben, "counter", ann, `{}`, have, ErrMethod},
		{ben, Cancel, ann, `{}`, nil, ErrUnknown},
		{ben, Cancel, cleo, `{}`, have, ErrStranger},
	} {
		if _, err := take(t, c.own, c.method, c.sender, c.stored, c.message); !errors.Is(err, c.want) {
			t.Error(c.method, c.sender, c.message, err, "want", c.want)
		}
	}

	// Anybody can write into a message that they send for somebody else.
	for _, method := range []string{Request, Cancel} {
		if _, err := take(t, ben, method, cleo, have, `{"sentBy":"cleo@example.net","sequence":9}`); !errors.Is(err, ErrStranger) {
			t.Error(method, "sent for the organizer:", err)
		}
	}
}

const second = "2026-05-11T10:00:00"

func TestTakeOccurrence(t *testing.T) {
	const once = `"recurrenceId":"` + second + `","recurrenceIdTimeZone":"Europe/Berlin","start":"2026-05-11T15:00:00","sequence":2`

	have := event(t, `{`+weekly+`,"participants/b/participationStatus":"accepted"}`)

	e, err := take(t, ben, Request, ann, have, `{`+once+`}`)
	patch := jsobj.Inner(e[overrides], second)

	if err != nil || patch["start"] != "2026-05-11T15:00:00" || e["start"] != have["start"] || e["recurrenceRule"] == nil {
		t.Fatal(jsonOf(t, e), err)
	}

	one, err := at(e, second)
	if got, _ := StatusOf(one, []string{ben}); err != nil || got != needsAction {
		t.Error("the answer to a moved occurrence", got, err)
	}

	e, err = take(t, ben, Cancel, ann, have, `{`+once+`}`)
	if err != nil || jsobj.Inner(e[overrides], second)["status"] != cancelled || e["status"] != nil {
		t.Error(jsonOf(t, e), err)
	}

	if e, err = take(t, ben, Cancel, ann, have, `{"sequence":2}`); err != nil || e["status"] != cancelled || e["title"] != "Talk" {
		t.Error(jsonOf(t, e), err)
	}

	// Without the series it stands for itself, until the series comes.
	single, err := take(t, ben, Request, ann, nil, `{`+once+`,"participants/b/participationStatus":"accepted"}`)
	if err != nil || single[recurrenceID] != second {
		t.Fatal(single, err)
	}

	edits, err := side(t, ben).Take(Request, ann, []Object{event(t, `{`+weekly+`,"recurrenceOverrides":{"`+second+`":{"start":"2026-05-11T15:00:00"}}}`)}, []Object{single})
	if err != nil || len(edits) != 2 || edits[0].New != nil || edits[1].Old != nil {
		t.Fatal(edits, err)
	}

	one, err = at(edits[1].New, second)
	if got, _ := StatusOf(one, []string{ben}); err != nil || got != "accepted" {
		t.Error("the answer that was there before the series:", got, err)
	}
}

func TestTakeReply(t *testing.T) {
	have := event(t, `{`+weekly+`,"alerts":{"1":{}}}`)

	const (
		only = `"participants":{"x":{"calendarAddress":"MAILTO:ben@example.org","participationStatus":"accepted"}}`
		late = `"updated":"2026-04-05T00:00:00Z"`
	)

	e, err := take(t, ann, Reply, ben, have, `{`+only+`,`+late+`,"title":"Hacked","start":"2026-05-04T10:00:00"}`)
	if err != nil || e["title"] != "Talk" || jsobj.Get(e, participants, "b", status) != "accepted" || jsobj.Get(e, participants, "b", "scheduleSequence") != 1.0 {
		t.Fatal(jsonOf(t, e), err)
	}

	if _, err := take(t, ann, Reply, ben, e, `{`+only+`,"updated":"2026-04-04T00:00:00Z"}`); !errors.Is(err, ErrStale) {
		t.Error("an older answer:", err)
	}

	for want, c := range map[error][2]string{
		ErrStranger:  {cleo, `{` + only + `}`},
		ErrUninvited: {"mailto:eve@example.com", `{"participants":{"x":{"calendarAddress":"mailto:eve@example.com","participationStatus":"accepted"}}}`},
		ErrStale:     {ben, `{` + only + `,"sequence":0,"start":"2026-05-05T10:00:00"}`},
		ErrUnknown:   {ben, `{` + only + `,"recurrenceId":"2026-05-12T10:00:00"}`},
	} {
		if _, err := take(t, ann, Reply, c[0], have, c[1]); !errors.Is(err, want) {
			t.Error(c, err, "want", want)
		}
	}

	e, err = take(t, ann, Reply, ben, have, `{`+only+`,`+late+`,"recurrenceId":"`+second+`","start":"`+second+`"}`)
	if err != nil || jsobj.Get(e, overrides, second, "participants/b/participationStatus") != "accepted" || jsobj.Get(e, participants, "b", status) != nil {
		t.Error(jsonOf(t, e), err)
	}
}

// TestTakeElsewhere: a message names the occurrences in a zone of its own.
func TestTakeElsewhere(t *testing.T) {
	const utc = `"recurrenceId":"2026-05-11T08:00:00","recurrenceIdTimeZone":"Etc/UTC","start":"2026-05-11T08:00:00","timeZone":"Etc/UTC"`

	have := event(t, `{`+weekly+`}`)

	e, err := take(t, ben, Cancel, ann, have, `{`+utc+`}`)
	if err != nil || jsobj.Get(e, overrides, second, "status") != cancelled {
		t.Error(jsonOf(t, e), err)
	}

	e, err = take(t, ann, Reply, ben, have, `{`+utc+`,"sequence":0,"participants/b/participationStatus":"declined"}`)
	if err != nil || jsobj.Get(e, overrides, second, "participants/b/participationStatus") != declined {
		t.Error(jsonOf(t, e), err)
	}

	e, err = take(t, ben, Cancel, ann, have, `{"recurrenceId":"2026-05-11T00:00:00","start":"2026-05-11T00:00:00","timeZone":null,"showWithoutTime":true}`)
	if err != nil || jsobj.Get(e, overrides, second, "status") != cancelled {
		t.Error(jsonOf(t, e), err)
	}

	// An occurrence that is here without its series.
	single := event(t, `{"recurrenceId":"`+second+`","recurrenceIdTimeZone":"Europe/Berlin","start":"`+second+`","participants/b/participationStatus":"accepted"}`)
	if e, err = take(t, ben, Cancel, ann, single, `{`+utc+`}`); err != nil || e["status"] != cancelled {
		t.Error(jsonOf(t, e), err)
	}

	single = event(t, `{`+utc+`,"participants/b/participationStatus":"accepted"}`)

	edits, err := side(t, ben).Take(Request, ann, []Object{have}, []Object{single})
	if err != nil || len(edits) != 2 {
		t.Fatal(edits, err)
	}

	one, err := at(edits[1].New, second)
	if got, _ := StatusOf(one, []string{ben}); err != nil || got != accepted {
		t.Error("the answer from before the series:", got, err)
	}
}

// TestTakeWhole: messages about a series and its exceptions.
func TestTakeWhole(t *testing.T) {
	const once = `"recurrenceId":"` + second + `","recurrenceIdTimeZone":"Europe/Berlin","start":"` + second + `"`

	have := event(t, `{`+weekly+`,"status":"tentative","recurrenceOverrides":{"`+second+`":{"status":"confirmed","alerts":{"1":{}}}}}`)

	// All of it is cancelled, whatever an exception said.
	edits, err := side(t, ben).Take(Cancel, ann, []Object{event(t, `{`+once+`}`), event(t, `{}`)}, []Object{have})
	if err != nil || len(edits) != 1 {
		t.Fatal(edits, err)
	}

	if one, err := at(edits[0].New, second); err != nil || one["status"] != cancelled || one["alerts"] == nil {
		t.Error(jsonOf(t, one), err)
	}

	// An answer to all with another one to an exception.
	edits, err = side(t, ann).Take(Reply, ben, []Object{
		event(t, `{`+once+`,"participants/b/participationStatus":"declined"}`), event(t, `{"participants/b/participationStatus":"accepted"}`),
	}, []Object{have})
	if err != nil || len(edits) != 1 {
		t.Fatal(edits, err)
	}

	one, err := at(edits[0].New, second)
	if got, _ := StatusOf(one, []string{ben}); err != nil || got != declined {
		t.Error(got, err)
	}

	if got, _ := StatusOf(edits[0].New, []string{ben}); got != accepted {
		t.Error(got)
	}

	// The own alert of an occurrence stays, although the message does not name it.
	e, err := take(t, ben, Request, ann, have, `{`+weekly+`,"title":"New","updated":"2026-04-02T00:00:00Z"}`)
	if err != nil || jsobj.Get(e, overrides, second, "alerts") == nil || jsobj.Get(e, overrides, second, "status") != nil {
		t.Error(jsonOf(t, e), err)
	}

	e, err = take(t, ben, Request, ann, have, `{"title":"Once","updated":"2026-04-02T00:00:00Z"}`)
	if err != nil || e[overrides] != nil {
		t.Error("an occurrence that is no more:", jsonOf(t, e), err)
	}
}
