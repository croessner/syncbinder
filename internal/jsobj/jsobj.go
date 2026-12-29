// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package jsobj works with JSON objects as JSCalendar and JSContact use them:
// patches with JSON pointers, comparison and copies. Values have the types that
// encoding/json gives them.
package jsobj

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Object is a JSON object.
type Object = map[string]any

// ErrPatch is a patch that does not fit the object.
var ErrPatch = errors.New("invalid patch")

// Clone copies v with everything in it.
func Clone[T any](v T) T {
	c, _ := clone(v).(T)

	return c
}

func clone(v any) any {
	switch v := v.(type) {
	case Object:
		if v == nil {
			return v
		}

		c := make(Object, len(v))
		for k, e := range v {
			c[k] = clone(e)
		}

		return c
	case []any:
		if v == nil {
			return v
		}

		c := make([]any, len(v))
		for i, e := range v {
			c[i] = clone(e)
		}

		return c
	default:
		return v
	}
}

// Equal compares two values.
func Equal(a, b any) bool { return reflect.DeepEqual(a, b) }

var (
	escape   = strings.NewReplacer("~", "~0", "/", "~1")
	unescape = strings.NewReplacer("~1", "/", "~0", "~")
)

// Pointer joins the parts of a path.
func Pointer(parts ...string) string {
	escaped := make([]string, len(parts))
	for i, p := range parts {
		escaped[i] = escape.Replace(p)
	}

	return strings.Join(escaped, "/")
}

// Path splits a pointer into its parts.
func Path(pointer string) []string {
	parts := strings.Split(pointer, "/")
	for i, p := range parts {
		parts[i] = unescape.Replace(p)
	}

	return parts
}

// Get returns the value at a path, nil if there is none.
func Get(o Object, path ...string) any {
	var v any = o

	for _, p := range path {
		inner, ok := v.(Object)
		if !ok {
			return nil
		}

		v = inner[p]
	}

	return v
}

// Apply returns o with the patch applied. o stays as it is. A patch counts in
// full or not at all (JSCalendar, section 1.5.9).
func Apply(o, patch Object) (Object, error) {
	pointers := make([]string, 0, len(patch))
	for p := range patch {
		pointers = append(pointers, p)
	}

	// With "/" as the lowest character, a prefix stands right before the
	// pointers that it is a prefix of.
	slices.SortFunc(pointers, func(a, b string) int { return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/")) })

	for i, p := range pointers {
		if i > 0 && strings.HasPrefix(p, pointers[i-1]+"/") {
			return nil, fmt.Errorf("%w: %q and %q overlap", ErrPatch, pointers[i-1], p)
		}
	}

	o = Clone(o)

	for _, p := range pointers {
		if err := set(o, Path(p), Clone(patch[p])); err != nil {
			return nil, fmt.Errorf("%w: %q %s", ErrPatch, p, err.Error())
		}
	}

	return o, nil
}

func set(at any, path []string, value any) error {
	for {
		key, last := path[0], len(path) == 1

		switch v := at.(type) {
		case Object:
			if last {
				if value == nil {
					delete(v, key)
				} else {
					v[key] = value
				}

				return nil
			}

			next, ok := v[key]
			if !ok {
				return errors.New("names nothing that exists")
			}

			at = next
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != key {
				return errors.New("names no entry of the list")
			}

			if last {
				if value == nil {
					return errors.New("removes an entry of a list")
				}

				v[i] = value

				return nil
			}

			at = v[i]
		default:
			return errors.New("names nothing that exists")
		}

		path = path[1:]
	}
}

// Diff returns the patch that turns from into to. Lists count as one value.
func Diff(from, to Object) Object {
	patch := Object{}
	diff(patch, "", from, to)

	return patch
}

func diff(patch Object, prefix string, from, to Object) {
	for k := range from {
		if _, ok := to[k]; !ok {
			patch[prefix+escape.Replace(k)] = nil
		}
	}

	for k, v := range to {
		old, ok := from[k]
		if ok && Equal(old, v) {
			continue
		}

		a, wasObject := old.(Object)
		b, isObject := v.(Object)

		if wasObject && isObject {
			diff(patch, prefix+escape.Replace(k)+"/", a, b)
		} else {
			patch[prefix+escape.Replace(k)] = Clone(v)
		}
	}
}

// Text returns a string property, empty if there is none.
func Text(o Object, name string) string {
	s, _ := o[name].(string)

	return s
}

// Keys returns the sorted keys of an object, none if v is not one.
func Keys(v any) []string {
	o, _ := v.(Object)

	all := make([]string, 0, len(o))
	for k := range o {
		all = append(all, k)
	}

	slices.Sort(all)

	return all
}

// Inner returns the object with this key in v, nil if there is none.
func Inner(v any, key string) Object {
	o, _ := v.(Object)
	inner, _ := o[key].(Object)

	return inner
}

// Put sets a string property unless the string is empty.
func Put(o Object, name, v string) {
	if v != "" {
		o[name] = v
	}
}

// Set makes a set of all values that are not empty.
func Set(values []string) Object {
	o := Object{}

	for _, v := range values {
		if v != "" {
			o[v] = true
		}
	}

	return o
}

// SortedKeys returns the keys of any map in order.
func SortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
