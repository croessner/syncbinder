package jsobj

import (
	"encoding/json"
	"errors"
	"testing"
)

func parse(t *testing.T, s string) Object {
	t.Helper()

	var o Object
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		t.Fatal(err)
	}

	return o
}

const sample = `{"title":"a","links":{"x/y":{"href":"1"},"k":{"href":"2","~t":true}},"list":[1,{"a":1}]}`

func TestApply(t *testing.T) {
	for patch, want := range map[string]string{
		`{}`:             sample,
		`{"title":null}`: `{"links":{"x/y":{"href":"1"},"k":{"href":"2","~t":true}},"list":[1,{"a":1}]}`,
		`{"links/x~1y/href":"3","links/k/~0t":null,"new":[]}`: `{"title":"a","links":{"x/y":{"href":"3"},"k":{"href":"2"}},"list":[1,{"a":1}],"new":[]}`,
		`{"list/1/a":2,"links":null,"gone":null}`:             `{"title":"a","list":[1,{"a":2}]}`,
		`{"links/k":null,"links.k":1}`:                        `{"title":"a","links":{"x/y":{"href":"1"}},"list":[1,{"a":1}],"links.k":1}`,
	} {
		from := parse(t, sample)

		got, err := Apply(from, parse(t, patch))
		if err != nil || !Equal(got, parse(t, want)) {
			t.Errorf("%s: %v, %v", patch, got, err)
		}

		if !Equal(from, parse(t, sample)) {
			t.Errorf("%s changed the original", patch)
		}
	}

	for _, patch := range []string{
		`{"nothing/a":1}`, `{"title/a":1}`, `{"list/2":1}`, `{"list/-":1}`, `{"list/01":1}`, `{"list/0":null}`,
		`{"links":{},"links/k/href":"1"}`, `{"links":{},"links-a":1,"links/k":{}}`,
	} {
		if _, err := Apply(parse(t, sample), parse(t, patch)); !errors.Is(err, ErrPatch) {
			t.Errorf("%s: %v", patch, err)
		}
	}
}

func TestDiff(t *testing.T) {
	a := parse(t, sample)

	for to, patches := range map[string]int{
		sample: 0,
		`{"title":"b","links":{"x/y":{"href":"1"},"k":{"href":"2","~t":false}},"list":[2]}`: 3,
		`{"links":"none"}`: 3,
	} {
		b := parse(t, to)
		patch := Diff(a, b)

		got, err := Apply(a, patch)
		if err != nil || !Equal(got, b) || len(patch) != patches {
			t.Errorf("%s: %v gives %v, %v", to, patch, got, err)
		}
	}
}

func TestGet(t *testing.T) {
	if o := parse(t, sample); Get(o, "links", "x/y", "href") != "1" || Get(o, "title", "x") != nil || Get(o, "no") != nil {
		t.Error("wrong value")
	}
}
