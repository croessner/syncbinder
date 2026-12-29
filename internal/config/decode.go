// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package config

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/yamlsrc"
)

// A decoder fills a structure from a file. Its messages name the place and the
// setting, never a value.
type decoder struct {
	errs []error
}

func (d *decoder) wrong(n *yamlsrc.Node, path, format string, a ...any) {
	d.errs = append(d.errs, fmt.Errorf("line %s: %s: %s", n.Pos, path, fmt.Sprintf(format, a...)))
}

func (d *decoder) value(n *yamlsrc.Node, v reflect.Value, path string) {
	if n.Kind == yamlsrc.Null {
		d.wrong(n, path, "has no value")

		return
	}

	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		d.value(n, v.Elem(), path)
	case reflect.Struct:
		d.object(n, v, path)
	case reflect.Slice:
		if n.Kind != yamlsrc.Sequence {
			d.wrong(n, path, "is not a list")

			return
		}

		v.Set(reflect.MakeSlice(v.Type(), len(n.Items), len(n.Items)))

		for i, item := range n.Items {
			d.value(item, v.Index(i), path+"["+strconv.Itoa(i)+"]")
		}
	case reflect.Map: // of texts
		if n.Kind != yamlsrc.Mapping {
			d.wrong(n, path, "is not a group of values")

			return
		}

		v.Set(reflect.MakeMap(v.Type()))

		for i, key := range n.Keys {
			text := reflect.New(v.Type().Elem()).Elem()
			d.value(n.Values[i], text, path+"."+clip(key.Value))
			v.SetMapIndex(reflect.ValueOf(key.Value), text)
		}
	default:
		if n.Kind != yamlsrc.Scalar {
			d.wrong(n, path, "is not a single value")
		} else if err := scalar(n, v); err != "" {
			d.wrong(n, path, "%s", err)
		}
	}
}

func scalar(n *yamlsrc.Node, v reflect.Value) string {
	switch {
	case v.Type() == reflect.TypeFor[Duration]():
		t, err := time.ParseDuration(n.Value)
		if err != nil || t < 0 {
			return "is not a duration such as 30s"
		}

		v.SetInt(int64(t))
	case v.Type() == reflect.TypeFor[Bytes]():
		size, ok := bytesOf(n.Value)
		if !ok {
			return "is not a size such as 25MiB"
		}

		v.SetInt(size)
	case v.Kind() == reflect.String:
		v.SetString(n.Value)
	default:
		return plain(n, v)
	}

	return ""
}

func plain(n *yamlsrc.Node, v reflect.Value) string {
	switch v.Kind() {
	case reflect.Bool:
		if !n.Plain || n.Value != "true" && n.Value != "false" {
			return "is neither true nor false"
		}

		v.SetBool(n.Value == "true")
	case reflect.Float64:
		f, err := strconv.ParseFloat(n.Value, 64)
		if err != nil || !n.Plain || !(f >= 0 && f <= 1) {
			return "is not a number from 0 to 1"
		}

		v.SetFloat(f)
	default:
		i, err := strconv.ParseInt(n.Value, 10, 32)
		if err != nil || !n.Plain || i < 0 {
			return "is not a number"
		}

		v.SetInt(i)
	}

	return ""
}

func bytesOf(s string) (int64, bool) {
	factor := int64(1)

	for i, unit := range []string{"KiB", "MiB", "GiB", "TiB"} {
		if number, ok := strings.CutSuffix(s, unit); ok {
			s, factor = strings.TrimSpace(number), 1<<(10*(i+1))
		}
	}

	n, err := strconv.ParseInt(s, 10, 32)

	return n * factor, err == nil && n >= 0
}

func (d *decoder) object(n *yamlsrc.Node, v reflect.Value, path string) {
	if n.Kind != yamlsrc.Mapping {
		d.wrong(n, path, "is not a group of settings")

		return
	}

	if start, ok := v.Addr().Interface().(interface{ defaults() }); ok {
		start.defaults()
	}

	t := v.Type()

	var names []string

	for i := range t.NumField() {
		names = append(names, t.Field(i).Tag.Get("yaml"))
	}

	for i, key := range n.Keys {
		at := strings.TrimPrefix(path+"."+key.Value, ".")

		f := slices.Index(names, key.Value)
		if f < 0 {
			d.wrong(key, strings.TrimPrefix(path+"."+clip(key.Value), "."), "there is no such setting")

			continue
		}

		d.value(n.Values[i], v.Field(f), at)
	}
}

func clip(s string) string {
	if len(s) > 40 {
		return strings.ToValidUTF8(s[:40], "") + "..."
	}

	return s
}
