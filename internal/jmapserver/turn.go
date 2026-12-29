// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// turn is one request of a user while it is answered.
type turn struct {
	srv     *Server
	user    *groupware.User
	r       *http.Request
	using   []string
	created map[string]string
	done    []invocation
	// resolved and answered are the octets of references and responses so far.
	resolved, answered int
}

// method answers one call. args lack the account.
type method func(ctx context.Context, t *turn, args object) (any, *methodError)

type served struct {
	capability string
	run        method
}

// dataType is a type of objects.
type dataType struct {
	name       string
	capability string
	kind       store.Kind
}

var (
	calendarType    = &dataType{"Calendar", capCalendars, store.Calendar}
	eventType       = &dataType{"CalendarEvent", capCalendars, store.Event}
	addressBookType = &dataType{"AddressBook", capContacts, store.AddressBook}
	cardType        = &dataType{"ContactCard", capContacts, store.Contact}
)

// The types without a kind of their own in the store.
const (
	identityName     = "ParticipantIdentity"
	notificationName = "CalendarEventNotification"
)

// methods are the calls the server answers.
var methods = allMethods()

func allMethods() map[string]served {
	all := map[string]served{
		"Core/echo":                        {capCore, func(_ context.Context, _ *turn, args object) (any, *methodError) { return args, nil }},
		"CalendarEvent/parse":              {capParse, eventParse},
		identityName + "/get":              {capCalendars, identityGet},
		identityName + "/changes":          {capCalendars, identityChanges},
		identityName + "/set":              {capCalendars, identitySet},
		notificationName + "/get":          {capCalendars, notificationGet},
		notificationName + "/changes":      {capCalendars, notificationChanges},
		notificationName + "/set":          {capCalendars, notificationSet},
		notificationName + "/query":        {capCalendars, notificationQuery},
		notificationName + "/queryChanges": {capCalendars, notificationQueryChanges},
		eventType.name + "/query":          {capCalendars, queryOf(eventType)},
		eventType.name + "/queryChanges":   {capCalendars, queryChangesOf(eventType)},
		cardType.name + "/query":           {capContacts, queryOf(cardType)},
		cardType.name + "/queryChanges":    {capContacts, queryChangesOf(cardType)},
		eventType.name + "/get":            {capCalendars, eventGet},
		cardType.name + "/get":             {capContacts, cardGet},
		"Blob/copy":                        {capCore, copyOf},
		eventType.name + "/copy":           {capCalendars, copyOf},
		cardType.name + "/copy":            {capContacts, copyOf},
	}

	for _, d := range []*dataType{calendarType, addressBookType} {
		all[d.name+"/get"] = served{d.capability, collectionGet(d)}
		all[d.name+"/set"] = served{d.capability, collectionSet(d)}
	}

	for _, d := range []*dataType{eventType, cardType} {
		all[d.name+"/set"] = served{d.capability, itemSet(d)}
	}

	for _, d := range []*dataType{calendarType, addressBookType, eventType, cardType} {
		all[d.name+"/changes"] = served{d.capability, changesOf(d)}
	}

	return all
}

// may reports whether the login is good for a capability.
func may(u *groupware.User, capability string) bool {
	switch capability {
	case capCalendars, capParse:
		return u.Calendars
	case capContacts:
		return u.Contacts
	}

	return true
}

// run answers the calls in order.
func (t *turn) run(ctx context.Context, calls []invocation) {
	for _, c := range calls {
		name, kind := c.Name, "ok"
		if _, ok := methods[name]; !ok {
			name = "unknown"
		}

		answer, err := t.call(ctx, c)

		body := answer
		if err != nil {
			c.Name, body, kind = "error", err, err.Type
		}

		if t.srv.Count != nil {
			t.srv.Count(name, kind)
		}

		raw, merr := json.Marshal(body)
		if merr != nil {
			t.srv.log.Error("answer not built", "method", name, "error", merr)

			c.Name, raw = "error", []byte(`{"type":"`+errServerFail+`"}`)
		}

		// The response to a change has to say what happened.
		if t.answered += len(raw); t.answered > maxResponseBytes && !strings.HasSuffix(c.Name, "/set") {
			t.answered -= len(raw)
			c.Name, raw = "error", []byte(`{"type":"`+errRequestTooLarge+`"}`)
		}

		t.done = append(t.done, invocation{c.Name, raw, c.ID})
	}
}

func (t *turn) call(ctx context.Context, c invocation) (any, *methodError) {
	m, ok := methods[c.Name]
	if !ok || !slices.Contains(t.using, m.capability) {
		return nil, &methodError{Type: errUnknownMethod}
	}

	args := object{}
	if err := json.Unmarshal(c.Args, &args); err != nil {
		return nil, invalidArguments("the arguments are not an object")
	}

	if err := t.resolve(args); err != nil {
		return nil, err
	}

	if c.Name != "Core/echo" {
		var account string
		if json.Unmarshal(args["accountId"], &account) != nil {
			return nil, invalidArguments("accountId is missing")
		}

		if account != t.user.Subject {
			return nil, &methodError{Type: errAccountNotFound}
		}

		if !may(t.user, m.capability) {
			return nil, &methodError{Type: errNotSupported}
		}

		delete(args, "accountId")
	}

	return m.run(ctx, t, args)
}

// copyOf answers /copy. There is one account only, and nothing can be copied
// within it.
func copyOf(_ context.Context, t *turn, args object) (any, *methodError) {
	var from string
	if json.Unmarshal(args["fromAccountId"], &from) != nil {
		return nil, invalidArguments("fromAccountId is missing")
	}

	if from == t.user.Subject {
		return nil, invalidArguments("both accounts are the same")
	}

	return nil, &methodError{Type: errFromNotFound}
}

// read calls f with the account as it is.
func (t *turn) read(ctx context.Context, f func(*groupware.Reader) error) *methodError {
	return t.explain(t.srv.service.Read(ctx, t.user, f))
}

func (t *turn) write(ctx context.Context, f func(*groupware.Writer) error) *methodError {
	before := maps.Clone(t.created)

	err := t.srv.service.Write(ctx, t.user, f)
	if err != nil {
		t.created = before // nothing of it was kept
	}

	return t.explain(err)
}

// explain is the method error for a failed step.
func (t *turn) explain(err error) *methodError {
	var me *methodError

	switch {
	case err == nil:
		return nil
	case errors.As(err, &me):
		return me
	case errors.Is(err, store.ErrTooOld):
		return &methodError{Type: errCannotCalculate}
	case errors.Is(err, groupware.ErrCalculate):
		return &methodError{Type: errOccurrences, Description: err.Error()}
	}

	t.srv.log.Error("request failed", "protocol", "jmap", "account", t.user.Name, "error", err)

	if errors.Is(err, store.ErrDatabase) {
		return &methodError{Type: errServerUnavailable, Description: "the service cannot answer now, try again later"}
	}

	return &methodError{Type: errServerFail}
}

// creationID replaces "#name" by the ID created under that name (RFC 8620,
// section 5.3).
func (t *turn) creationID(id string) string {
	if name, ok := strings.CutPrefix(id, "#"); ok {
		if made, ok := t.created[name]; ok {
			return made
		}
	}

	return id
}

// setError says why one object was not changed (RFC 8620, section 5.3).
type setError struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitzero"`
	Properties  []string `json:"properties,omitzero"`
	ExistingID  string   `json:"existingId,omitzero"`
}

func (e *setError) Error() string { return e.Type + ": " + e.Description }

func wrongProperty(name, text string) *setError {
	return &setError{Type: "invalidProperties", Properties: []string{name}, Description: text}
}

var refusals = []struct {
	err  error
	kind string
}{
	{groupware.ErrNotFound, "notFound"}, {store.ErrNotFound, "notFound"}, {groupware.ErrForbidden, "forbidden"}, {groupware.ErrTooLarge, "tooLarge"},
	{groupware.ErrOverQuota, "overQuota"}, {groupware.ErrTooMany, "overQuota"}, {jsobj.ErrPatch, "invalidPatch"},
}

// refusal turns an error that concerns one object into a set error, nil if it
// concerns more.
func refusal(err error) *setError {
	var (
		r *groupware.Refusal
		s *setError
	)

	if errors.As(err, &s) {
		return s
	}

	for _, k := range refusals {
		if errors.Is(err, k.err) {
			return &setError{Type: k.kind, Description: err.Error()}
		}
	}

	if !errors.As(err, &r) {
		return nil
	}

	switch {
	case errors.Is(r.Kind, groupware.ErrExists) && r.Item != nil:
		return &setError{Type: "alreadyExists", ExistingID: r.Item.ID, Description: err.Error()}
	case r.Property != "":
		path := jsobj.Path(r.Property)

		return &setError{Type: "invalidProperties", Properties: path[:1], Description: err.Error()}
	}

	return &setError{Type: "invalidProperties", Properties: []string{}, Description: err.Error()}
}

// asDeterministic encodes a value whose encoding cannot fail.
func asDeterministic(v any) jsontext.Value {
	raw, _ := json.Marshal(v, json.Deterministic(true))

	return raw
}
