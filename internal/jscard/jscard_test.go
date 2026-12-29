package jscard

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

func parse(t *testing.T, s string) Object {
	t.Helper()

	var o Object
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		t.Fatalf("%v: %s", err, s)
	}

	return o
}

func TestValidate(t *testing.T) {
	z, err := caltime.Shipped()
	if err != nil {
		t.Fatal(err)
	}

	for more, property := range map[string]string{
		``: "", `,"version":"3.0"`: "version", `,"Kind":"org"`: "Kind", `,"kind":"Org"`: "kind", `,"kind":"example.com:x"`: "",
		`,"extra":1`: "extra", `,"future":1`: "", `,"example.com:x":1`: "", `,"uid":""`: "uid",
		`,"members":{"a":true}`: "members", `,"members":{"a":true},"kind":"group"`: "",
		`,"name":{}`: "name/full", `,"name":{"full":"x"}`: "",
		`,"name":{"components":[{"kind":"given","value":"x"},{"kind":"separator","value":"-"}]}`:      "name/components",
		`,"name":{"isOrdered":true,"components":[{"kind":"separator","value":"-"}]}`:                  "name/components",
		`,"name":{"defaultSeparator":"-","components":[{"kind":"given","value":"x"}]}`:                "name/defaultSeparator",
		`,"name":{"components":[{"kind":"given","value":"x","phonetic":"y"}]}`:                        "name/phoneticSystem",
		`,"name":{"components":[{"kind":"given","value":"x","phonetic":"y"}],"phoneticSystem":"ipa"}`: "",
		`,"name":{"components":[{"kind":"given","value":"x"}],"sortAs":{"surname":"y"}}`:              "name/sortAs/surname",
		`,"organizations":{"a":{}}`:                                                               "organizations/a/name",
		`,"emails":{"a":{"address":"x"}}`:                                                         "emails/a/address",
		`,"emails":{"a b":{"address":"x@example.org"}}`:                                           "emails/a b",
		`,"emails":{"a":{"address":"x@example.org","contexts":{"home":true}}}`:                    "emails/a/contexts/home",
		`,"emails":{"a":{"address":"x@example.org","pref":0}}`:                                    "emails/a/pref",
		`,"addresses":{"a":{"timeZone":"Mars/Base"}}`:                                             "addresses/a/timeZone",
		`,"media":{"a":{"kind":"photo"}}`:                                                         "media/a/uri",
		`,"media":{"a":{"kind":"photo","blobId":"x"}}`:                                            "",
		`,"anniversaries":{"a":{"kind":"birth","date":{"month":2,"day":30}}}`:                     "anniversaries/a/date/day",
		`,"anniversaries":{"a":{"kind":"birth","date":{"month":2,"day":29}}}`:                     "",
		`,"anniversaries":{"a":{"kind":"birth","date":{"year":2001,"month":2,"day":29}}}`:         "anniversaries/a/date/day",
		`,"anniversaries":{"a":{"kind":"birth","date":{"month":2}}}`:                              "anniversaries/a/date/year",
		`,"anniversaries":{"a":{"kind":"birth","date":{"@type":"Timestamp","utc":"2001-01-01"}}}`: "anniversaries/a/date/utc",
		`,"titles":{"a":{"name":"Boss"}},"localizations":{"fr":{"titles/a/name":"Patron"}}`:       "",
		`,"titles":{"a":{"name":"Boss"}},"localizations":{"fr":{"titles/a/name":1}}`:              "titles/a/name",
		`,"titles":{"a":{"name":"Boss"}},"localizations":{"fr":{"titles/b/name":"Patron"}}`:       "localizations/fr",
		`,"localizations":{"fr":{"localizations":null}}`:                                          "localizations/fr/localizations",
		`,"localizations":{"":{}}`:                                                                "localizations/",
	} {
		err := Validate(parse(t, `{"@type":"Card","version":"2.0"`+more+`}`), z)

		var p *jsschema.PropertyError

		got := ""
		if errors.As(err, &p) {
			got = p.Property
		}

		if got != property || err != nil && p == nil {
			t.Errorf("%s: %v, want %q", more, err, property)
		}
	}
}

func TestSimplify(t *testing.T) {
	got := Simplify(parse(t, `{"@type":"Card","kind":"individual","name":{"@type":"Name","isOrdered":false,"components":[{"@type":"NameComponent","kind":"given","value":"x"}]},
		"anniversaries":{"a":{"date":{"@type":"Timestamp","utc":"x"}},"b":{"@type":"Anniversary","date":{"@type":"PartialDate","year":1}}},"titles":{"a":{"kind":"title"}}}`))
	want := parse(t, `{"@type":"Card","name":{"components":[{"kind":"given","value":"x"}]},"anniversaries":{"a":{"date":{"@type":"Timestamp","utc":"x"}},"b":{"date":{"year":1}}},"titles":{"a":{}}}`)

	if !jsobj.Equal(got, want) {
		t.Errorf("%v", jsobj.Diff(want, got))
	}
}
