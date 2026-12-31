// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
	"github.com/croessner/syncbinder/internal/store"
)

// DAVProperties is the property of a collection that holds the properties of
// WebDAV that mean nothing to SyncBinder.
const DAVProperties = "syncbinder:dav"

const most = 1<<31 - 1

// maxDAVProperties bounds the properties without a meaning, in bytes.
const maxDAVProperties = 64 << 10

// Properties are the properties of a collection that a user may set, with
// their values if nobody did.
func Properties(k store.Kind) map[string]any {
	switch k {
	case store.AddressBook:
		return map[string]any{"name": nil, "description": nil, "sortOrder": 0.0, "isSubscribed": true}
	case store.TaskList:
		return map[string]any{
			"name": nil, "description": nil, "color": nil, "sortOrder": 0.0, "isSubscribed": true, "isVisible": true,
			"defaultAlertsWithTime": nil, "defaultAlertsWithoutTime": nil, "timeZone": nil,
		}
	}

	return map[string]any{
		"name": nil, "description": nil, "color": nil, "sortOrder": 0.0, "isSubscribed": true, "isVisible": true, "includeInAvailability": "all",
		"defaultAlertsWithTime": nil, "defaultAlertsWithoutTime": nil, "timeZone": nil,
	}
}

var collectionChecks = map[string]jsschema.Check{
	"name": func(v any, at string, _ *caltime.Zones) error {
		if s, ok := v.(string); !ok || strings.TrimSpace(s) == "" || len(s) > 255 {
			return jsschema.Wrong(at, "not a text of 1 to 255 octets")
		}

		return nil
	},
	"description":              jsschema.Text,
	"sortOrder":                jsschema.Number(0, most),
	"isSubscribed":             jsschema.Boolean,
	"isVisible":                jsschema.Boolean,
	"includeInAvailability":    jsschema.Only("all", "attending", "none"),
	"timeZone":                 jsschema.Zone,
	"color":                    jsschema.Color,
	"defaultAlertsWithTime":    defaultAlerts,
	"defaultAlertsWithoutTime": defaultAlerts,
	DAVProperties: func(v any, at string, _ *caltime.Zones) error {
		o, ok := v.(Object)
		if !ok {
			return jsschema.Wrong(at, "not an object")
		}

		size := 0

		for name, value := range o {
			s, ok := value.(string)
			if size += len(name) + len(s); !ok || size > maxDAVProperties {
				return jsschema.Wrong(at, "too much")
			}
		}

		return nil
	},
}

func defaultAlerts(v any, at string, z *caltime.Zones) error {
	if _, ok := v.(Object); !ok {
		return jsschema.Wrong(at, "not an object")
	}

	for _, id := range jsobj.Keys(v) {
		if jsobj.Get(v.(Object), id, "trigger", "@type") == "AbsoluteTrigger" {
			return jsschema.Wrong(jsschema.Under(at, id)+"/trigger", "a default alert has no absolute time")
		}
	}

	return jscal.CheckAlerts(v, at, z)
}

func (w *Writer) checkCollection(ctx context.Context, n *store.Collection) error {
	for _, name := range jsobj.Keys(n.Data) {
		v := n.Data[name]
		if name == "isDefault" {
			continue
		}

		check := collectionChecks[name]
		if _, own := Properties(n.Kind)[name]; check == nil || !own && name != DAVProperties {
			return invalid(name, "no such property")
		}

		if v == nil {
			delete(n.Data, name)

			continue
		}

		if err := errors.Join(check(v, name, w.Rules), jsschema.ValidText(v, name)); err != nil {
			return refused(err)
		}
	}

	if n.Data["name"] == nil {
		return invalid("name", "missing")
	}

	return w.uniqueAlerts(ctx, n)
}

// uniqueAlerts refuses an ID of a default alert that another one has.
func (w *Writer) uniqueAlerts(ctx context.Context, n *store.Collection) error {
	names := []string{"defaultAlertsWithTime", "defaultAlertsWithoutTime"}
	if n.Data[names[0]] == nil && n.Data[names[1]] == nil {
		return nil
	}

	all, err := w.Collections(ctx, n.Kind)
	if err != nil {
		return err
	}

	seen := map[string]bool{}

	for _, c := range append(all, n) {
		if c != n && c.ID == n.ID {
			continue
		}

		for _, name := range names {
			for _, id := range jsobj.Keys(c.Data[name]) {
				if seen[id] && c == n {
					return invalid(name+"/"+id, "another default alert has this ID")
				}

				seen[id] = true
			}
		}
	}

	return nil
}

// refused turns an error of a check into a refusal.
func refused(err error) error {
	var p *jsschema.PropertyError
	if errors.As(err, &p) {
		return invalid(p.Property, "%s", p.Reason)
	}

	return err
}

// IsDefault reports whether a collection is the default one of its kind.
func IsDefault(c *store.Collection) bool { return c.Data["isDefault"] == true }

// neighbours are the kinds whose collections lie in the same place of DAV, so
// that no two can have the same name.
func neighbours(k store.Kind) []store.Kind {
	if k == store.AddressBook {
		return []store.Kind{k}
	}

	return []store.Kind{store.Calendar, store.TaskList}
}

// AddCollection creates a collection. Without a name for the address its ID is
// used.
func (w *Writer) AddCollection(ctx context.Context, k store.Kind, name string, data Object) (*store.Collection, error) {
	if !w.MayManage() {
		return nil, errRights
	}

	if _, _, hosted := ReadHostedName(name); hosted {
		return nil, invalid("name", "names like this belong to collections of others")
	}

	n := &store.Collection{Kind: k, Name: name, Data: jsobj.Clone(data)}
	delete(n.Data, "isDefault")

	if err := w.checkCollection(ctx, n); err != nil {
		return nil, err
	}

	var all []*store.Collection

	n.Data["isDefault"] = true

	for _, near := range neighbours(k) {
		some, err := w.whole.Collections(ctx, near)
		if err != nil {
			return nil, err
		}

		if near == k && len(some) > 0 {
			delete(n.Data, "isDefault")
		}

		all = append(all, some...)
	}

	if len(all) >= w.User.Tenant.Limits.Collections {
		return nil, &Refusal{Kind: ErrOverQuota, Text: "too many collections"}
	}

	if name == "" {
		// The ID is the number of the change that creates it.
		n.Name = "c" + strconv.FormatInt(w.c.Seq+1, 36)
		for slices.ContainsFunc(all, func(c *store.Collection) bool { return c.Name == n.Name }) {
			n.Name += "-"
		}
	}

	for _, c := range all {
		if c.Name == n.Name {
			return nil, &Refusal{Kind: ErrExists}
		}
	}

	if err := w.c.AddCollection(ctx, n); err != nil || w.IsOwner() {
		return n, err
	}

	w.rights[n.ID] = AllRights(k)
	w.limit()
	_, err := w.seeCollections([]*store.Collection{n}, nil)

	return n, err
}

// UpdateCollection stores changed data of a collection. It reports whether
// anything changed.
func (w *Writer) UpdateCollection(ctx context.Context, c *store.Collection, data Object) (bool, error) {
	if !w.IsOwner() {
		changed, err := w.updateHosted(ctx, c, data)

		// Who does not want to see it any more ends the subscription, see the
		// package feeds.
		if changed && err == nil && w.whole.Kind == store.Subscribed && data["isSubscribed"] == false {
			err = w.c.HurryFeed(ctx)
		}

		return changed, err
	}

	n := *c
	n.Data = jsobj.Clone(data)
	delete(n.Data, "isDefault")

	if err := w.checkCollection(ctx, &n); err != nil {
		return false, err
	}

	if IsDefault(c) {
		n.Data["isDefault"] = true
	}

	if jsobj.Equal(n.Data, c.Data) {
		return false, nil
	}

	c.Data = n.Data

	return true, w.c.UpdateCollection(ctx, c)
}

// updateHosted changes a collection of somebody else. Most of it the user sets
// only for themselves.
func (w *Writer) updateHosted(ctx context.Context, c *store.Collection, data Object) (bool, error) {
	n := *c
	n.Data = jsobj.Clone(data)
	delete(n.Data, "isDefault")

	if err := w.checkCollection(ctx, &n); err != nil {
		return false, err
	}

	if IsDefault(c) {
		n.Data["isDefault"] = true
	}

	if c.Kind == store.Calendar && n.Data[availability] == nil {
		n.Data[availability] = Properties(c.Kind)[availability]
	}

	if jsobj.Equal(n.Data, c.Data) {
		return false, nil
	}

	if !jsobj.Equal(n.Data["description"], c.Data["description"]) {
		if !w.MayManage() {
			return false, &Refusal{Kind: ErrForbidden, Property: "description"}
		}

		whole, err := w.wholeCollection(ctx, c)
		if err == nil {
			if whole.Data["description"] = n.Data["description"]; n.Data["description"] == nil {
				delete(whole.Data, "description")
			}

			err = w.c.UpdateCollection(ctx, whole)
		}

		if err != nil {
			return false, err
		}
	}

	own := maps.Clone(w.settings[c.ID])
	if own == nil {
		own = Object{}
	}

	for _, name := range slices.Concat(inherited, separate) {
		if v, before := n.Data[name], c.Data[name]; !jsobj.Equal(v, before) {
			own[name] = v
		}
	}

	c.Data, w.settings[c.ID] = n.Data, own

	return true, w.c.SetCollection(ctx, c, w.User.Subject, own)
}

// SetDefault makes a collection the default one. It returns the collections
// that changed.
func (w *Writer) SetDefault(ctx context.Context, k store.Kind, id string) (changed []*store.Collection, err error) {
	if !w.MayManage() {
		return nil, errRights
	}

	all, err := w.whole.Collections(ctx, k)
	if err != nil {
		return nil, err
	}

	found := false
	for _, c := range all {
		found = found || c.ID == id
	}

	if !found {
		return nil, nil
	}

	for _, c := range all {
		if IsDefault(c) == (c.ID == id) {
			continue
		}

		if delete(c.Data, "isDefault"); c.ID == id {
			c.Data["isDefault"] = true
		}

		if err := w.c.UpdateCollection(ctx, c); err != nil {
			return nil, err
		}

		changed = append(changed, c)
	}

	return w.seeCollections(changed, nil)
}

// DeleteCollection deletes a collection. If contents is set, what lies in it
// leaves it, and is deleted unless it lies in another one too.
func (w *Writer) DeleteCollection(ctx context.Context, c *store.Collection, contents bool) error {
	if w.Rights(c)&MayDelete == 0 {
		return errRights
	}

	shares, err := w.whole.Shares(ctx)
	if err != nil {
		return err
	}

	whole, err := w.wholeCollection(ctx, c)
	if err != nil {
		return err
	}

	// What the user does not see goes too.
	full := *w
	full.quiet, full.Reader = true, Reader{View: w.whole, User: w.User.host(), Rules: w.Rules, Now: w.Now, whole: w.whole}

	if err := full.deleteCollection(ctx, c, contents); err != nil {
		return err
	}

	w.mailed = w.mailed || full.mailed

	for _, s := range shares {
		if s.Collection == c.ID {
			if err := w.tell(ctx, c, whole.Data["name"], s.ID, Rights(s.Rights), 0); err != nil {
				return err
			}
		}
	}

	if !w.IsOwner() {
		delete(w.rights, c.ID)
		w.limit()
	}

	return nil
}

func (w *Writer) deleteCollection(ctx context.Context, c *store.Collection, contents bool) error {
	items, err := w.ItemsIn(ctx, c.Kind.Of(), store.Range{Collections: []string{c.ID}})
	if err != nil {
		return err
	}

	if len(items) > 0 && !contents {
		return &Refusal{Kind: ErrHasContents}
	}

	drafts := make([]*Draft, len(items))
	for i, item := range items {
		drafts[i] = Leave(item, c.ID)
	}

	if err := w.Apply(ctx, c.Kind.Of(), drafts); err != nil {
		return err
	}

	if err := w.c.DeleteCollection(ctx, c); err != nil {
		return err
	}

	// c may be older than another change that made it the default one.
	all, err := w.Collections(ctx, c.Kind)
	if err != nil || len(all) == 0 || slices.ContainsFunc(all, IsDefault) {
		return err
	}

	_, err = w.SetDefault(ctx, c.Kind, all[0].ID)

	return err
}
