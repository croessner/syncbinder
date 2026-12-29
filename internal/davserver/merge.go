// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// A program that writes a resource has seen only the text of it. What the text
// does not show, it cannot want to remove. So only the difference between the
// text it got and the one it writes changes the stored object.

// merge applies to old what a program changed: shown is what it could see of
// old, sent is what it wrote.
func merge(old, shown, sent groupware.Object) (groupware.Object, error) {
	sent = align(shown, sent)

	n, err := jsobj.Apply(old, jsobj.Diff(shown, sent))
	if err != nil {
		return nil, err
	}

	dropBlobs(n)

	return n, nil
}

// align gives the parts of sent the IDs that they have in shown. A program that
// does not know the parameter JSID loses them.
func align(shown, sent groupware.Object) groupware.Object {
	sent = jsobj.Clone(sent)

	for _, property := range jsobj.Keys(sent) {
		now, _ := sent[property].(groupware.Object)
		before, _ := shown[property].(groupware.Object)

		if now == nil || before == nil || property == "recurrenceOverrides" || property == "iCalendar" || property == "vCard" {
			continue
		}

		fresh := slices.DeleteFunc(jsobj.Keys(now), func(id string) bool { return before[id] != nil || !isObject(now[id]) })
		gone := slices.DeleteFunc(jsobj.Keys(before), func(id string) bool { return now[id] != nil || !isObject(before[id]) })

		rename := func(from, to string) {
			now[to] = now[from]
			delete(now, from)
			renameInOverrides(sent, jsobj.Pointer(property, from), jsobj.Pointer(property, to))

			fresh = slices.DeleteFunc(fresh, func(id string) bool { return id == from })
			gone = slices.DeleteFunc(gone, func(id string) bool { return id == to })
		}

		for _, id := range slices.Clone(fresh) {
			if i := slices.IndexFunc(gone, func(g string) bool { return jsobj.Equal(before[g], now[id]) }); i >= 0 {
				rename(id, gone[i])
			}
		}

		if len(fresh) == 1 && len(gone) == 1 {
			rename(fresh[0], gone[0])
		}
	}

	return sent
}

func isObject(v any) bool { _, ok := v.(groupware.Object); return ok }

func renameInOverrides(o groupware.Object, from, to string) {
	all, _ := o["recurrenceOverrides"].(groupware.Object)

	for _, id := range jsobj.Keys(all) {
		patch, _ := all[id].(groupware.Object)

		for _, p := range jsobj.Keys(patch) {
			if p == from || strings.HasPrefix(p, from+"/") {
				v := patch[p]
				delete(patch, p)
				patch[to+p[len(from):]] = v
			}
		}
	}
}

// dropBlobs removes the reference to a stored file where the program sent
// another one.
func dropBlobs(v any) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			dropBlobs(e)
		}
	case groupware.Object:
		if v["blobId"] != nil {
			for _, name := range []string{"href", "uri"} {
				if s, _ := v[name].(string); strings.HasPrefix(s, "data:") {
					delete(v, "blobId")
				}
			}
		}

		for _, e := range v {
			dropBlobs(e)
		}
	}
}

// hasExtensions reports whether a text has a property that only a program has
// that keeps what it does not know.
func hasExtensions(all []*contentline.Component) bool {
	return slices.ContainsFunc(all, func(c *contentline.Component) bool { return c.Get("JSPROP") != nil || hasExtensions(c.Components) })
}

func dropExtensions(all []*contentline.Component) {
	for _, c := range all {
		c.Properties = slices.DeleteFunc(c.Properties, func(p contentline.Property) bool { return p.Name == "JSPROP" })
		dropExtensions(c.Components)
	}
}

// seen returns the text of an object as the program that wrote sent has seen
// it: without the extensions if it does not keep them.
func seen(text, sent string) string {
	wrote, err := contentline.Parse(sent, contentline.DefaultLimits)
	if err != nil || hasExtensions(wrote) {
		return text
	}

	all, err := contentline.Parse(text, contentline.DefaultLimits)
	if err != nil {
		return text
	}

	dropExtensions(all)

	var b strings.Builder
	for _, c := range all {
		b.WriteString(c.String())
	}

	return b.String()
}

// same reports whether a program wrote an object as it is in another
// collection. Which program wrote it does not matter, nor when as long as
// nobody else takes part.
func same(shown, sent groupware.Object) bool {
	shown, sent = jsobj.Clone(shown), align(shown, sent)
	ignored := []string{"prodId"}

	if shown["organizerCalendarAddress"] == nil {
		ignored = append(ignored, "updated", "created", "sequence")
	}

	for _, name := range ignored {
		delete(shown, name)
		delete(sent, name)
	}

	return jsobj.Equal(shown, sent)
}
