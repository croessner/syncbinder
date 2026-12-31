// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"errors"
	"slices"

	"github.com/croessner/syncbinder/internal/feeds"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// CalendarSubscription is an extension: a calendar elsewhere that the server
// reads for a person. Its events lie in an account of its own. Subscriptions are
// in the account of the person only.

var feedProperties = []string{"id", "url", "accountId", "calendarId", "created", "lastFetched", "lastError"}

func viewFeed(f *store.Feed) groupware.Object {
	o := groupware.Object{"id": f.ID, "url": f.URL, "accountId": f.ID, "calendarId": orNull(f.Calendar), "created": utc(f.Created), "lastFetched": orTime(f.Fetched), "lastError": orNull(f.Failure)}

	return o
}

func (t *turn) viewFeeds(ctx context.Context) (views []groupware.Object, byID map[string]*store.Feed, state string, err error) {
	all, err := t.srv.service.Feeds(ctx, t.user)
	byID = map[string]*store.Feed{}

	for _, f := range all {
		byID[f.ID] = f
		views = append(views, viewFeed(f))
	}

	return views, byID, short(string(asDeterministic(views))), err
}

func feedGet(ctx context.Context, t *turn, args object) (any, *methodError) {
	all, _, state, err := t.viewFeeds(ctx)
	if err != nil {
		return nil, t.explain(err)
	}

	return t.fixedGet(args, feedProperties, all, state)
}

// feedSet asks other servers, so it is no transaction: each subscription counts
// for itself.
func feedSet(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readSet(args, nil)
	if merr != nil {
		return nil, merr
	}

	out := t.newSet()

	_, known, state, err := t.viewFeeds(ctx)
	if err == nil {
		out.OldState = state
		err = q.check(state)
	}

	if err == nil {
		err = t.setFeeds(ctx, q, known, out)
	}

	if err == nil {
		_, _, out.NewState, err = t.viewFeeds(ctx)
	}

	return out, t.explain(err)
}

func (t *turn) setFeeds(ctx context.Context, q *setRequest, known map[string]*store.Feed, out *setResponse) error {
	defer func() { t.hosts = nil }() // there are others now

	for _, id := range q.destroy {
		err := groupware.ErrNotFound

		if f := known[id]; f != nil {
			if err = t.srv.service.DropFeed(ctx, t.user.Tenant, f); err == nil {
				out.Destroyed = append(out.Destroyed, id)
			}
		}

		if err := noted(err, out.NotDestroyed, id); err != nil {
			return err
		}
	}

	for _, name := range jsobj.SortedKeys(q.create) {
		if err := noted(fetched(t.makeFeed(ctx, name, q.create[name], out)), out.NotCreated, name); err != nil {
			return err
		}
	}

	for _, id := range jsobj.SortedKeys(q.update) {
		if slices.Contains(q.destroy, id) {
			out.NotUpdated[id] = &setError{Type: "willDestroy"}

			continue
		}

		if err := noted(fetched(t.moveFeed(ctx, known[id], q.update[id], out)), out.NotUpdated, id); err != nil {
			return err
		}
	}

	return nil
}

// fetched explains why a calendar was not read.
func fetched(err error) error {
	var why feeds.Failure
	if errors.As(err, &why) {
		return &setError{Type: "fetchFailed", Reason: string(why), Description: why.Error()}
	}

	return err
}

func addressIn(o groupware.Object) (string, error) {
	s, ok := o["url"].(string)
	if !ok {
		return "", wrongProperty("url", "it is needed")
	}

	address, err := feeds.Address(s)
	if err != nil {
		return "", wrongProperty("url", err.Error())
	}

	return address, nil
}

func (t *turn) makeFeed(ctx context.Context, name string, o groupware.Object, out *setResponse) error {
	data := groupware.Object{}

	for property, v := range o {
		switch property {
		case "url":
		case "name", "color":
			if v != nil {
				data[property] = v
			}
		default:
			return wrongProperty(property, "it cannot be set")
		}
	}

	address, err := addressIn(o)
	if err != nil {
		return err
	}

	f, err := t.srv.Feeds.Subscribe(ctx, t.user, address, data)
	if f == nil {
		return err
	}

	t.created[name] = f.ID

	view, err := t.seeFeed(ctx, f.ID)
	if err != nil {
		return err
	}

	// The name and the color are those of the calendar from now on.
	out.Created[name] = news(groupware.Object{"url": o["url"]}, view)

	return nil
}

func (t *turn) moveFeed(ctx context.Context, f *store.Feed, patch groupware.Object, out *setResponse) error {
	if f == nil {
		return groupware.ErrNotFound
	}

	o, err := jsobj.Apply(viewFeed(f), patch)
	if err != nil {
		return err
	}

	before := viewFeed(f)
	for name := range o {
		if name != "url" && !jsobj.Equal(o[name], before[name]) {
			return wrongProperty(name, "it cannot change")
		}
	}

	if _, given := patch["url"]; !given {
		out.Updated[f.ID] = nil

		return nil
	}

	address, err := addressIn(o)
	if err != nil {
		return err
	}

	if err := t.srv.Feeds.Move(ctx, f, address); err != nil {
		return err
	}

	view, err := t.seeFeed(ctx, f.ID)
	if err == nil {
		out.Updated[f.ID] = orNil(news(o, view))
	}

	return err
}

func (t *turn) seeFeed(ctx context.Context, id string) (groupware.Object, error) {
	_, known, _, err := t.viewFeeds(ctx)
	if err != nil {
		return nil, err
	}

	f := known[id]
	if f == nil {
		return nil, groupware.ErrNotFound
	}

	return viewFeed(f), nil
}
