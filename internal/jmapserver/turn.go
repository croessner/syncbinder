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
	"github.com/croessner/syncbinder/internal/trace"
)

// turn is one request of a user while it is answered.
type turn struct {
	srv *Server
	// login is the person who asks, user the same in the account that the
	// current call names.
	login, user *groupware.User
	account     string
	guest       *groupware.Host // of the current call, nil at home
	hosts       []*groupware.Host
	implied     []invocation // calls that follow from the current one
	lookups     int          // of principals so far
	r           *http.Request
	using       []string
	created     map[string]string
	done        []invocation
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
	taskListType    = &dataType{"TaskList", capTasks, store.TaskList}
	taskType        = &dataType{"Task", capTasks, store.Task}
)

// The types without a kind of their own in the store.
const (
	identityName  = "ParticipantIdentity"
	settingsName  = "InvitationSettings"
	delegatesName = "DelegateSettings"
	linkName      = "CalendarLink"
	feedName      = "CalendarSubscription"
	principalName = "Principal"
)

// methods are the calls the server answers.
var methods = allMethods()

func allMethods() map[string]served {
	all := map[string]served{
		"Core/echo":                        {capCore, func(_ context.Context, _ *turn, args object) (any, *methodError) { return args, nil }},
		pushName + "/get":                  {capCore, pushGet},
		pushName + "/set":                  {capCore, pushSet},
		"CalendarEvent/parse":              {capParse, eventParse},
		identityName + "/get":              {capCalendars, identityGet},
		identityName + "/changes":          {capCalendars, identityChanges},
		identityName + "/set":              {capCalendars, identitySet},
		settingsName + "/get":              {capInvitations, settingsGet},
		settingsName + "/set":              {capInvitations, settingsSet},
		delegatesName + "/get":             {capDelegates, delegatesGet},
		delegatesName + "/set":             {capDelegates, delegatesSet},
		linkName + "/get":                  {capLinks, linkGet},
		linkName + "/set":                  {capLinks, linkSet},
		feedName + "/get":                  {capFeeds, feedGet},
		feedName + "/set":                  {capFeeds, feedSet},
		principalName + "/get":             {capPrincipals, principalGet},
		principalName + "/changes":         {capPrincipals, principalChanges},
		principalName + "/set":             {capPrincipals, principalSet},
		principalName + "/query":           {capPrincipals, principalQuery},
		principalName + "/queryChanges":    {capPrincipals, principalQueryChanges},
		principalName + "/getAvailability": {capAvailability, availabilityGet},
		eventType.name + "/get":            {capCalendars, scheduledGet(eventType)},
		taskType.name + "/get":             {capTasks, scheduledGet(taskType)},
		cardType.name + "/get":             {capContacts, cardGet},
		"Blob/copy":                        {capCore, blobCopy},
	}

	for _, d := range []*dataType{calendarType, addressBookType, taskListType} {
		all[d.name+"/get"] = served{d.capability, collectionGet(d)}
		all[d.name+"/set"] = served{d.capability, collectionSet(d)}
		all[d.name+"/export"] = served{capFiles, exportOf(d)}
		all[d.name+"/import"] = served{capFiles, importOf(d)}
	}

	for _, d := range []*noticeType{eventNoticeType, taskNoticeType, shareNoticeType} {
		all[d.name+"/get"] = served{d.capability, d.get}
		all[d.name+"/changes"] = served{d.capability, d.changes}
		all[d.name+"/set"] = served{d.capability, d.set}
		all[d.name+"/query"] = served{d.capability, d.query}
		all[d.name+"/queryChanges"] = served{d.capability, d.queryChanges}
	}

	for _, d := range []*dataType{eventType, cardType, taskType} {
		all[d.name+"/set"] = served{d.capability, itemSet(d)}
		all[d.name+"/copy"] = served{d.capability, itemCopy(d)}
		all[d.name+"/query"] = served{d.capability, queryOf(d)}
		all[d.name+"/queryChanges"] = served{d.capability, queryChangesOf(d)}
	}

	for _, d := range []*dataType{calendarType, addressBookType, taskListType, eventType, cardType, taskType} {
		all[d.name+"/changes"] = served{d.capability, changesOf(d)}
	}

	return all
}

// may reports whether the login is good for a capability.
func may(u *groupware.User, capability string) bool {
	switch capability {
	case capCalendars, capParse, capAvailability:
		return u.Calendars
	case capContacts:
		return u.Contacts
	case capTasks:
		return u.Tasks && u.Tenant.Tasks
	}

	return mayExtended(u, capability)
}

// mayExtended is may for the extensions.
func mayExtended(u *groupware.User, capability string) bool {
	switch capability {
	case capInvitations:
		return u.Calendars && u.Tenant.Enter
	case capDelegates: // they act in both
		return u.Calendars && u.Contacts
	case capPrivate:
		return u.Calendars
	case capFiles:
		return u.Calendars || u.Contacts || may(u, capTasks)
	case capLinks:
		return u.Calendars && u.Tenant.Links != ""
	case capFeeds:
		return u.Calendars && u.Tenant.Feeds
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

		answer, err := t.follow(ctx, name, c)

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

		if next := t.implied; len(next) > 0 {
			t.implied = nil
			next[0].ID = c.ID
			t.run(ctx, next)
		}
	}
}

// follow is call within a span.
func (t *turn) follow(ctx context.Context, name string, c invocation) (any, *methodError) {
	ctx, span := trace.Start(ctx, name, trace.Internal)

	answer, err := t.call(ctx, c)
	if err != nil {
		span.Set("jmap.error", err.Type)
	}

	span.End(err != nil && err.Type == errServerFail)

	return answer, err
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

	if c.Name != "Core/echo" && !strings.HasPrefix(c.Name, pushName+"/") {
		var account string
		if json.Unmarshal(args["accountId"], &account) != nil || !groupware.ValidID(account) {
			return nil, invalidArguments("accountId is missing or no ID")
		}

		if err := t.enter(ctx, account, m.capability); err != nil {
			return nil, err
		}

		delete(args, "accountId")
	}

	return m.run(ctx, t, args)
}

// visit returns the user in an account and what they may see there, nil if
// there is no such account for them.
func (t *turn) visit(ctx context.Context, account string) (*groupware.User, *groupware.Host, error) {
	if account == t.login.Subject {
		return t.login, nil, nil
	}

	if t.hosts == nil {
		all, err := t.srv.hosts(ctx, t.login)
		if err != nil {
			return nil, nil, err
		}

		t.hosts = append([]*groupware.Host{}, all...)
	}

	for _, h := range t.hosts {
		if h.Subject == account && (h.Calendars || h.Contacts || h.TaskLists && t.login.Tenant.Tasks) {
			u := t.login.In(h.Account)
			u.Calendars, u.Tasks, u.Contacts, u.Standard = h.Calendars, h.TaskLists, h.Contacts, !slices.Contains(t.using, capPrivate)

			return u, h, nil
		}
	}

	return nil, nil, nil
}

// personal are the capabilities that a person has in their own account only.
var personal = []string{capPrincipals, capAvailability, capInvitations, capDelegates, capLinks, capFeeds, capSharing}

// enter makes an account that of the current call.
func (t *turn) enter(ctx context.Context, account, capability string) *methodError {
	u, h, err := t.visit(ctx, account)

	switch {
	case err != nil:
		return t.explain(err)
	case u == nil:
		return &methodError{Type: errAccountNotFound}
	case !may(u, capability) || h != nil && slices.Contains(personal, capability):
		return &methodError{Type: errNotSupported}
	}

	t.user, t.account, t.guest = u, account, h

	return nil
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
	case errors.Is(err, groupware.ErrNotFound) && t.user.Host != nil:
		return &methodError{Type: errAccountNotFound} // nothing is shared any more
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

// readID is creationID for an argument that has to be an ID. A reference that
// means nothing stays as it is.
func (t *turn) readID(id string) (string, *methodError) {
	if !groupware.ValidID(strings.TrimPrefix(id, "#")) {
		return "", invalidArguments("%s is no ID", clip(id))
	}

	return t.creationID(id), nil
}

// setError says why one object was not changed (RFC 8620, section 5.3).
type setError struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitzero"`
	Properties  []string `json:"properties,omitzero"`
	ExistingID  string   `json:"existingId,omitzero"`
	Reason      string   `json:"reason,omitzero"` // of an extension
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
	{groupware.ErrNoMessage, "noSupportedScheduleMethods"},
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
			out := &setError{Type: k.kind, Description: err.Error()}
			if errors.As(err, &r) && r.Property != "" {
				out.Properties = jsobj.Path(r.Property)[:1]
			}

			return out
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
