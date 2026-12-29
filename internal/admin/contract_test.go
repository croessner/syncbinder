// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package admin

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/croessner/syncbinder/docs/api"
	"github.com/croessner/syncbinder/internal/davserver"
)

type object = map[string]any

func contract(t *testing.T) object {
	t.Helper()

	var c object
	if err := yaml.Unmarshal(api.AdminV1, &c); err != nil {
		t.Fatal(err)
	}

	return c
}

// The contract has the operations of the server, no more and no less.
func TestContractOperations(t *testing.T) {
	var described, there []string

	for path, item := range contract(t)["paths"].(object) {
		for method := range item.(object) {
			described = append(described, strings.ToUpper(method)+" "+path)
		}
	}

	for pattern := range (&Admin{}).operations() {
		there = append(there, pattern)
	}

	slices.Sort(described)
	slices.Sort(there)

	if !slices.Equal(described, there) {
		t.Errorf("contract:\n%s\nserver:\n%s", strings.Join(described, "\n"), strings.Join(there, "\n"))
	}
}

// fields compares a type with its schema.
func fields(schemas object, s object, v reflect.Type, at string) (wrong []string) {
	if ref, ok := s["$ref"].(string); ok {
		s = schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(object)
	}

	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}

	kinds := map[reflect.Kind]string{reflect.String: "string", reflect.Bool: "boolean", reflect.Int: "integer", reflect.Int64: "integer", reflect.Slice: "array", reflect.Struct: "object", reflect.Map: "object"}
	want := kinds[v.Kind()]

	if s["format"] == "date-time" {
		want = "string"
	}

	if s["type"] != want {
		return []string{fmt.Sprintf("%s is %v, not %s", at, s["type"], want)}
	}

	if v.Kind() == reflect.Slice {
		return fields(schemas, s["items"].(object), v.Elem(), at+"[]")
	}

	if v.Kind() != reflect.Struct || want != "object" {
		return nil
	}

	properties := s["properties"].(object)
	names := map[string]bool{}

	for _, f := range reflect.VisibleFields(v) {
		tag, options, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous || tag == "-" {
			continue
		}

		names[tag] = true

		p, ok := properties[tag].(object)
		if !ok {
			wrong = append(wrong, at+"."+tag+" is not described")

			continue
		}

		if required, _ := s["required"].([]any); s["additionalProperties"] == nil && slices.Contains(required, any(tag)) == (options == "omitzero") {
			wrong = append(wrong, at+"."+tag+" is wrongly required or not")
		}

		wrong = append(wrong, fields(schemas, p, f.Type, at+"."+tag)...)
	}

	for name := range properties {
		if !names[name] {
			wrong = append(wrong, at+"."+name+" does not exist")
		}
	}

	return wrong
}

func TestContractSchemas(t *testing.T) {
	schemas := contract(t)["components"].(object)["schemas"].(object)

	for name, v := range map[string]any{
		"Error": problem{}, "Status": Status{}, "TimeZones": TimeZones{}, "TenantList": List[Tenant]{}, "AccountList": List[Account]{}, "Account": Account{},
		"AccountDetails": AccountDetails{}, "NewAccount": NewAccount{}, "Collection": Collection{}, "Report": davserver.Report{}, "Restored": Restored{}, "NewCollection": NewCollection{},
		"RoomList": List[Room]{}, "Room": Room{}, "NewRoom": NewRoom{}, "Sharing": Sharing{}, "Share": Share{}, "Principal": Principal{}, "NewShare": NewShare{}, "Message": Message{}, "Outcome": Outcome{},
	} {
		for _, w := range fields(schemas, schemas[name].(object), reflect.TypeOf(v), name) {
			if w != "TenantList.next is not described" && w != "RoomList.next is not described" { // it is never there
				t.Error(w)
			}
		}
	}
}
