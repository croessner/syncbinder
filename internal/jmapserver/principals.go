// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Principals (RFC 9670, section 2) are the persons and groups that Nauthilus
// names. Nobody can list them all: a client finds those around the user, and
// others by exactly their name.

// maxLookups bounds the names that one request looks for.
const maxLookups = 5

var principalProperties = []string{"id", "type", "name", "description", "email", "timeZone", "capabilities", "accounts"}

// host returns the account of a principal, if the user sees anything there.
func (t *turn) host(ctx context.Context, p *store.Principal) (*groupware.Host, error) {
	if _, _, err := t.visit(ctx, ""); err != nil { // reads the hosts
		return nil, err
	}

	for _, h := range t.hosts {
		if h.PrincipalID() == p.ID {
			return h, nil
		}
	}

	return nil, nil //nolint:nilnil // there is none
}

// typeOf is the type of a principal, whose account is h if the user sees it.
func typeOf(p *store.Principal, h *groupware.Host) string {
	switch {
	case strings.HasPrefix(p.ID, store.GroupPrefix):
		return "group"
	case h != nil && h.Kind == store.Equipment:
		return "resource"
	case h != nil && h.Kind == store.Directory:
		return "other"
	case strings.HasPrefix(p.ID, store.RoomPrefix):
		return "location"
	}

	return "individual"
}

func (t *turn) viewPrincipal(ctx context.Context, p *store.Principal, share bool) (groupware.Object, error) {
	id := groupware.IDOf(p.ID)
	if id == "" {
		return nil, nil //nolint:nilnil // it cannot be named
	}

	h, err := t.host(ctx, p)
	if err != nil {
		return nil, err
	}

	o := groupware.Object{"id": id, "type": typeOf(p, h), "name": cmp.Or(p.Display, p.Name), "description": nil, "email": nil, "timeZone": nil, "accounts": nil}

	var address any

	if all := groupware.AddressesOf(p.Name); len(all) > 0 && !strings.HasPrefix(p.ID, store.GroupPrefix) {
		address, o["email"] = all[0], strings.TrimPrefix(all[0], "mailto:")
	}

	self := p.ID == store.PersonPrefix+t.login.Subject
	// where are the accounts of the person by what the user may find there.
	where := map[string]any{capCalendars: nil, capContacts: nil, capTasks: nil}
	busy := self

	switch {
	case self:
		for name := range where {
			where[name] = t.login.Subject
		}

		reach, err := t.srv.service.Reach(ctx, t.login)
		if err != nil {
			return nil, err
		}

		o["accounts"] = groupware.Object{t.login.Subject: t.srv.ownAccount(t.login, reach)}
	case h != nil:
		o["description"], busy = orNull(h.About), h.FreeBusy

		for name, there := range map[string]bool{capCalendars: h.Calendars, capContacts: h.Contacts, capTasks: h.TaskLists && may(t.login, capTasks)} {
			if there {
				where[name] = h.Subject
				o["accounts"] = groupware.Object{h.Subject: t.srv.hostAccount(t.login, h)}
			}
		}
	}

	all := groupware.Object{}
	o["capabilities"] = all

	for name, account := range where {
		if may(t.login, name) {
			all[name] = groupware.Object{"accountId": account, "mayShareWith": share}
		}
	}

	if calendars, ok := all[capCalendars].(groupware.Object); ok {
		calendars["mayGetAvailability"], calendars["calendarAddress"] = busy, address
	}

	return o, nil
}

func (t *turn) viewPrincipals(ctx context.Context, found []store.Principal) ([]groupware.Object, error) {
	share, err := t.srv.service.Shareable(ctx, t.login, found)
	if err != nil {
		return nil, err
	}

	var all []groupware.Object

	for i := range found {
		o, err := t.viewPrincipal(ctx, &found[i], share[found[i].ID])
		if err != nil {
			return nil, err
		}

		if o != nil {
			all = append(all, o)
		}
	}

	return all, nil
}

func (t *turn) limited(err error) *methodError {
	if errors.Is(err, groupware.ErrTooMany) {
		return &methodError{Type: errRateLimit, Description: err.Error()}
	}

	return t.explain(err)
}

// principals returns those with these IDs.
func (t *turn) principals(ctx context.Context, ids []string) ([]store.Principal, error) {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = groupware.PrincipalOf(id)
	}

	return t.srv.service.Principals(ctx, t.login, names)
}

// around are the principals that the user sees without asking for one, and the
// state: it changes with what is told of them. Of others nobody hears when they
// change in the directory.
func (t *turn) around(ctx context.Context) ([]groupware.Object, string, *methodError) {
	found, err := t.srv.service.Around(ctx, t.login)
	if err != nil {
		return nil, "", t.explain(err)
	}

	all, err := t.viewPrincipals(ctx, found)
	if err != nil {
		return nil, "", t.explain(err)
	}

	sorted := slices.SortedFunc(slices.Values(all), func(a, b groupware.Object) int { return strings.Compare(jsobj.Text(a, "id"), jsobj.Text(b, "id")) })

	return all, short(string(asDeterministic(sorted))), nil
}

func principalGet(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readGet(args, principalProperties, nil)
	if merr != nil {
		return nil, merr
	}

	all, state, merr := t.around(ctx)
	if merr != nil {
		return nil, merr
	}

	if q.ids != nil {
		found, err := t.principals(ctx, q.ids)
		if err != nil {
			return nil, t.limited(err)
		}

		if all, err = t.viewPrincipals(ctx, found); err != nil {
			return nil, t.explain(err)
		}
	}

	out := t.newGet(state)

	for _, o := range all {
		out.List = append(out.List, q.pick(o))
	}

	for _, id := range q.ids {
		if !slices.ContainsFunc(all, func(o groupware.Object) bool { return o["id"] == id }) {
			out.NotFound = append(out.NotFound, id)
		}
	}

	return out, nil
}

func principalChanges(ctx context.Context, t *turn, args object) (any, *methodError) {
	_, state, merr := t.around(ctx)
	if merr != nil {
		return nil, merr
	}

	return t.fixedChanges(args, state)
}

// principalSet refuses everything: principals change at Nauthilus.
func principalSet(ctx context.Context, t *turn, args object) (any, *methodError) {
	all, state, merr := t.around(ctx)
	if merr != nil {
		return nil, merr
	}

	return t.fixedSet(args, nil, all, state)
}

// principalSearch is the filter of a Principal/query and the names in it.
type principalSearch struct {
	names []string
	// addresses says that the client knows the condition for them.
	addresses bool
	accepts   func(groupware.Object) bool
}

func holds(v any, part string) bool {
	s, _ := v.(string)

	return strings.Contains(strings.ToLower(s), strings.ToLower(part))
}

func hasAccount(o groupware.Object, ids *[]string) bool {
	return ids == nil || slices.ContainsFunc(*ids, func(id string) bool { return jsobj.Inner(o["accounts"], id) != nil })
}

func hasAddress(o groupware.Object, address string) bool {
	return strings.EqualFold(jsobj.Text(jsobj.Inner(o["capabilities"], capCalendars), "calendarAddress"), address)
}

func (s *principalSearch) condition(fields object) (func(groupware.Object) bool, *methodError) {
	var (
		accounts                                  *[]string
		email, name, text, kind, zone, calAddress *string
	)

	want := map[string]any{
		"accountIds": &accounts, "email": &email, "name": &name, "text": &text, "type": &kind, "timeZone": &zone,
	}
	if s.addresses {
		want["calendarAddress"] = &calAddress
	}

	if err := takeKnown(fields, want); err != nil {
		return nil, err
	}

	for _, v := range []*string{email, name, text, calAddress} {
		if v != nil && *v != "" && !slices.Contains(s.names, *v) {
			s.names = append(s.names, *v)
		}
	}

	is := func(want *string, test func(string) bool) bool { return want == nil || test(*want) }

	return func(o groupware.Object) bool {
		return hasAccount(o, accounts) &&
			is(email, func(v string) bool { return holds(o["email"], v) }) &&
			is(name, func(v string) bool { return holds(o["name"], v) }) &&
			is(text, func(v string) bool { return holds(o["name"], v) || holds(o["email"], v) }) &&
			is(kind, func(v string) bool { return o["type"] == v }) &&
			is(zone, func(v string) bool { return o["timeZone"] == v }) &&
			is(calAddress, func(v string) bool { return hasAddress(o, v) })
	}, nil
}

func principalQuery(ctx context.Context, t *turn, args object) (any, *methodError) {
	var (
		raw  jsonFilter
		sort []*comparator
		s    = &principalSearch{addresses: slices.Contains(t.using, capAvailability)}
	)

	q, merr := readQuery(args, map[string]any{"filter": &raw, "sort": &sort})
	if merr != nil {
		return nil, merr
	}

	if len(sort) > 0 {
		return nil, &methodError{Type: errUnsupportedSort, Description: "principals come in the order of their names"}
	}

	if s.accepts, merr = readTree(raw, 0, s.condition); merr != nil {
		return nil, merr
	}

	found, merr := t.findPrincipals(ctx, s.names)
	if merr != nil {
		return nil, merr
	}

	all, err := t.viewPrincipals(ctx, found)
	if err != nil {
		return nil, t.explain(err)
	}

	all = slices.DeleteFunc(all, func(o groupware.Object) bool { return !s.accepts(o) })
	slices.SortStableFunc(all, func(a, b groupware.Object) int {
		return strings.Compare(strings.ToLower(jsobj.Text(a, "name")), strings.ToLower(jsobj.Text(b, "name")))
	})

	ids := []string{}
	for _, o := range all {
		ids = append(ids, jsobj.Text(o, "id"))
	}

	return q.answerFixed(t, ids, short(strings.Join(ids, " ")))
}

// findPrincipals returns those around the user and those with one of the names.
func (t *turn) findPrincipals(ctx context.Context, names []string) ([]store.Principal, *methodError) {
	found, err := t.srv.service.Around(ctx, t.login)
	if err != nil {
		return nil, t.explain(err)
	}

	for _, name := range names {
		if t.lookups++; t.lookups > maxLookups {
			return nil, &methodError{Type: errRequestTooLarge, Description: "too many names in one request"}
		}

		more, err := t.srv.service.Named(ctx, t.login, name)
		if err != nil {
			return nil, t.limited(err)
		}

		for _, p := range more {
			if !slices.ContainsFunc(found, func(o store.Principal) bool { return o.ID == p.ID }) {
				found = append(found, p)
			}
		}
	}

	return found, nil
}

func principalQueryChanges(_ context.Context, _ *turn, args object) (any, *methodError) {
	var filter, sort any

	if _, merr := readQueryChanges(args, map[string]any{"filter": &filter, "sort": &sort}); merr != nil {
		return nil, merr
	}

	return nil, &methodError{Type: errCannotCalculate}
}

type busyPeriod struct {
	Start     string  `json:"utcStart"`
	End       string  `json:"utcEnd"`
	Status    string  `json:"busyStatus"`
	Event     any     `json:"event"`
	AccountID *string `json:"accountId"`
}

type availabilityResponse struct {
	AccountID string        `json:"accountId"`
	List      []*busyPeriod `json:"list"`
}

func availabilityGet(ctx context.Context, t *turn, args object) (any, *methodError) {
	var (
		id, start, end *string
		details        bool
		properties     *[]string
	)

	if merr := args.take(map[string]any{"id": &id, "utcStart": &start, "utcEnd": &end, "showDetails": &details, "eventProperties": &properties}); merr != nil {
		return nil, merr
	}

	if id == nil || start == nil || end == nil {
		return nil, invalidArguments("id, utcStart and utcEnd are needed")
	}

	from, to, merr := t.period(start, end)
	if merr != nil {
		return nil, merr
	}

	account, merr := t.busyAccount(ctx, *id)
	if merr != nil {
		return nil, merr
	}

	out := &availabilityResponse{AccountID: t.account, List: []*busyPeriod{}}
	pick := &getRequest{properties: orAll(properties)}
	t.user = account

	return out, t.read(ctx, func(r *groupware.Reader) error {
		all, err := r.Available(ctx, from, to, details)
		if err != nil {
			return err
		}

		for _, s := range all {
			p := &busyPeriod{Start: utc(s.Start), End: utc(s.End), Status: s.Status}

			if s.Item != nil {
				o, err := t.occurrence(r, s.Item, s.Occurrence)
				if err != nil {
					return err
				}

				if o != nil {
					p.Event, p.AccountID = pick.pick(o), new(r.Subject)
				}
			}

			out.List = append(out.List, p)
		}

		return nil
	})
}

func (t *turn) period(start, end *string) (from, to time.Time, _ *methodError) {
	from, err1 := utcTime(start)
	to, err2 := utcTime(end)

	switch length := to.Sub(from); {
	case err1 != nil:
		return from, to, err1
	case err2 != nil:
		return from, to, err2
	case length <= 0:
		return from, to, invalidArguments("utcEnd has to come after utcStart")
	case length > t.login.Tenant.Limits.SearchedDuration:
		return from, to, &methodError{Type: errTooLarge}
	}

	return from, to, nil
}

func orAll(properties *[]string) []string {
	if properties == nil {
		return nil
	}

	return append([]string{}, *properties...)
}

// busyAccount finds the account whose owner is a principal.
func (t *turn) busyAccount(ctx context.Context, id string) (*groupware.User, *methodError) {
	name := groupware.PrincipalOf(id)
	if name == "" {
		return nil, &methodError{Type: errNotFound}
	}

	if name == store.PersonPrefix+t.login.Subject {
		return t.login, nil
	}

	h, err := t.host(ctx, &store.Principal{ID: name})
	if err != nil {
		return nil, t.explain(err)
	}

	if h != nil && h.FreeBusy {
		return t.login.In(h.Account), nil
	}

	found, err := t.srv.service.Principals(ctx, t.login, []string{name})

	switch {
	case err != nil:
		return nil, t.limited(err)
	case len(found) == 0:
		return nil, &methodError{Type: errNotFound}
	}

	return nil, &methodError{Type: errForbidden}
}
