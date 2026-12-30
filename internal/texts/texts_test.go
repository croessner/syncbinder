package texts_test

import (
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/collate"
	"github.com/croessner/syncbinder/internal/texts"
)

// TestIndex: whatever a condition finds stands in the index.
func TestIndex(t *testing.T) {
	event := texts.Object{
		"title": "Größe", "description": "50 % off", "organizerCalendarAddress": "mailto:max@example.org",
		"locations":    texts.Object{"l": texts.Object{"name": "Köln"}},
		"participants": texts.Object{"p": texts.Object{"name": "Eva", "isOwner": true}},
		"recurrenceOverrides": texts.Object{"2026-01-12T09:00:00": texts.Object{
			"title": "Party", "locations/l/name": "Bonn", "participants": texts.Object{"q": texts.Object{"email": "tom@example.org"}},
		}},
	}
	card := texts.Object{
		"name":          texts.Object{"components": []any{texts.Object{"kind": "given", "value": "Eva"}, texts.Object{"kind": "surname", "value": "Zimmer"}}, "full": "Dr. Eva Zimmer"},
		"organizations": texts.Object{"o": texts.Object{"name": "Example", "units": []any{texts.Object{"name": "Sales"}}}},
		"addresses":     texts.Object{"a": texts.Object{"components": []any{texts.Object{"kind": "name", "value": "Main Street"}, texts.Object{"kind": "number", "value": "1"}}}},
		"emails":        texts.Object{"e": texts.Object{"address": "eva@example.org"}},
	}

	for _, one := range []struct {
		o       texts.Object
		contact bool
		fields  texts.Fields
		more    []string
	}{
		{event, false, texts.Event, []string{"party", "bonn", "tom@example", "50 %"}},
		{card, true, texts.Card, []string{"eva zimmer", "main street 1", "sales"}},
	} {
		index := texts.Index(one.o, one.contact)

		for name, find := range one.fields {
			for _, s := range append(find(one.o), one.more...) {
				if !strings.Contains(index, collate.Fold(s)) {
					t.Errorf("%s: %q is missing in %q", name, s, index)
				}
			}
		}
	}

	// Too much is not kept in part.
	if got := texts.Index(texts.Object{"title": "a", "description": strings.Repeat("x", 40<<10)}, false); got != "" {
		t.Errorf("%d bytes", len(got))
	}
}
