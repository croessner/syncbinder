package contentline

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const event = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nuid:1\r\n" +
	"ATTENDEE;CN=\"Anna; B\";MEMBER=\"mailto:a@example.org\",\"mailto:b@example.org\":mailto:c@exam\r\n ple.org\r\n" +
	"SUMMARY;X-A=say ^'hi^'^n^^:one\\, two\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

func TestParse(t *testing.T) {
	all, err := Parse(event, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}

	e := all[0].Components[0]
	a := e.Get("ATTENDEE")

	if e.Value("UID") != "1" || a.Value != "mailto:c@example.org" || a.Param("CN") != "Anna; B" ||
		!slices.Equal(a.ParamValues("MEMBER"), []string{"mailto:a@example.org", "mailto:b@example.org"}) {
		t.Fatalf("%+v", e)
	}

	s := e.Get("SUMMARY")
	if s.Param("X-A") != "say \"hi\"\n^" || Unescape(s.Value) != "one, two" {
		t.Fatalf("%+v", s)
	}

	again, err := Parse(all[0].String(), DefaultLimits)
	if err != nil || again[0].String() != all[0].String() {
		t.Fatalf("%v\n%s", err, all[0])
	}

	// Line feeds alone, a byte order mark, empty lines and folding inside a character's text.
	if _, err := Parse("\ufeff"+strings.ReplaceAll(event, "\r\n", "\n")+"\n\n", DefaultLimits); err != nil {
		t.Error(err)
	}
}

func TestParseErrors(t *testing.T) {
	wrap := func(s string) string { return "BEGIN:VCARD\r\n" + s + "\r\nEND:VCARD\r\n" }

	for name, in := range map[string]string{
		"no colon":          wrap("SUMMARY"),
		"no name":           wrap(":x"),
		"space in name":     wrap("A B:x"),
		"open quote":        wrap(`A;B="x:y`),
		"text after quote":  wrap(`A;B="x"y:z`),
		"parameter to end":  wrap("A;B=x"),
		"control character": wrap("A:x\x00y"),
		"not UTF-8":         wrap("A:\xff"),
		"outside":           "A:b\r\n",
		"no end":            "BEGIN:VCARD\r\n",
		"wrong end":         "BEGIN:VCARD\r\nEND:VEVENT\r\n",
		"end first":         "END:VCARD\r\n",
	} {
		if _, err := Parse(in, DefaultLimits); !errors.Is(err, ErrSyntax) {
			t.Errorf("%s: %v", name, err)
		}
	}

	for name, l := range map[string]Limits{"bytes": {10, 100, 4}, "properties": {1 << 20, 3, 4}, "depth": {1 << 20, 100, 1}} {
		if _, err := Parse(event, l); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestFold: no line is longer than 75 bytes, and no character is cut.
func TestFold(t *testing.T) {
	c := &Component{Name: "VEVENT"}
	c.Add("SUMMARY", strings.Repeat("Grüße ", 60))

	for line := range strings.SplitSeq(c.String(), "\r\n") {
		if len(line) > 75 || strings.ToValidUTF8(line, "") != line {
			t.Errorf("%d bytes: %q", len(line), line)
		}
	}

	all, err := Parse(c.String(), DefaultLimits)
	if err != nil || all[0].Value("SUMMARY") != c.Value("SUMMARY") {
		t.Errorf("%v", err)
	}
}

// TestInjection: a value or parameter cannot start a new line.
func TestInjection(t *testing.T) {
	c := &Component{Name: "VEVENT"}
	c.Append(Property{Name: "X", Value: "a\r\nEND:VEVENT"}.With("CN", "b\r\nATTENDEE:x\r"))

	all, err := Parse(c.String(), DefaultLimits)
	if err != nil || len(all) != 1 || len(all[0].Properties) != 1 {
		t.Fatalf("%v: %q", err, c.String())
	}
}

func TestSplit(t *testing.T) {
	if got := Split(`a\;b;c;;d\\;`, ';'); !slices.Equal(got, []string{`a\;b`, "c", "", `d\\`, ""}) {
		t.Errorf("%q", got)
	}

	for _, s := range []string{"a,b;c\\d\ne", "", `\n`, `C:\new`} {
		if got := Unescape(Escape(s)); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add(event)
	f.Add("BEGIN:VCARD\nitem1.TEL;HOME:1\nEND:VCARD\n")
	f.Fuzz(func(t *testing.T, s string) {
		all, err := Parse(s, DefaultLimits)
		if err != nil {
			return
		}

		for _, c := range all {
			again, err := Parse(c.String(), DefaultLimits)
			if err != nil || len(again) != 1 || again[0].String() != c.String() {
				t.Fatalf("%v: %q", err, c.String())
			}
		}
	})
}
