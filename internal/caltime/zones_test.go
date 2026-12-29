package caltime

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func zones(t testing.TB) *Zones {
	t.Helper()

	z, err := Shipped()
	if err != nil {
		t.Fatal(err)
	}

	return z
}

func TestNamed(t *testing.T) {
	z := zones(t)

	for in, want := range map[string]string{
		"Europe/Berlin":                         "Europe/Berlin",
		"europe/berlin":                         "Europe/Berlin",
		"US/Eastern":                            "US/Eastern",
		"/example.org/20250101_1/Europe/Berlin": "Europe/Berlin",
		"/x/America/Argentina/Buenos_Aires":     "America/Argentina/Buenos_Aires",
		"W. Europe Standard Time":               "Europe/Berlin",
		"Eastern Standard Time":                 "America/New_York",
		"UTC":                                   "UTC",
		"Berlin":                                "",
		"Example/EST":                           "",
		"../../etc/passwd":                      "",
		"":                                      "",
		"(UTC+01:00) Amsterdam, Berlin, Bern":   "",
		"Customized Time Zone":                  "",
	} {
		if got, ok := z.Named(in); got != want || ok != (want != "") {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// TestWindows: every zone in the table exists.
func TestWindows(t *testing.T) {
	z := zones(t)

	for name, real := range windows {
		if _, ok := z.Get(real); !ok {
			t.Errorf("%s: no zone %s", name, real)
		}
	}
}

func TestMatch(t *testing.T) {
	z := zones(t)
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}

		return v
	}
	summer, winter := Change{at("2027-03-28T01:00:00Z"), 7200}, Change{at("2027-10-31T01:00:00Z"), 3600}
	from, to := at("2027-01-01T00:00:00Z"), at("2027-12-31T00:00:00Z")

	for _, tc := range []struct {
		offset  int
		changes []Change
		to      time.Time
		want    string
	}{
		{3600, []Change{summer, winter}, to, "Europe/Berlin"},
		// Too many zones match one winter month, and none is preferred.
		{3600, nil, at("2027-02-01T00:00:00Z"), ""},
		{0, nil, to, "Etc/UTC"},
		{20700, nil, to, "Asia/Katmandu"},
		// A change in the wrong hour matches nothing.
		{3600, []Change{{summer.At.Add(time.Hour), 7200}, winter}, to, ""},
		{3600, []Change{summer}, to, ""},
		{1234, nil, to, ""},
	} {
		if got, ok := z.Match(tc.offset, tc.changes, from, tc.to); got != tc.want || ok != (tc.want != "") {
			t.Errorf("%d %v: %q, want %q", tc.offset, tc.changes, got, tc.want)
		}
	}

	if got, _ := z.Match(3600, nil, from, at("2027-02-01T00:00:00Z"), "Europe/Moscow", "Africa/Lagos", "Europe/Paris"); got != "Africa/Lagos" {
		t.Errorf("preferred: %q", got)
	}
}

func TestFromDirectory(t *testing.T) {
	dir, z := t.TempDir(), zones(t)

	write := func(name string, raw []byte) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := FromDirectory(dir); err == nil {
		t.Error("a directory without a version was accepted")
	}

	write("tzdata.zi", []byte("# version 2030a\n# more\n"))

	for _, name := range []string{UTC, "America/New_York"} {
		write(name, z.data[name])
	}

	if _, err := FromDirectory(dir); err == nil {
		t.Error("a directory without Berlin was accepted")
	}

	// Rules that differ from the shipped ones show which are in use.
	write("Europe/Berlin", z.data["Asia/Kathmandu"])
	write("zone.tab", []byte("no zone"))

	own, err := FromDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}

	loc, _ := own.Get("Europe/Berlin")
	if _, offset := time.Unix(0, 0).In(loc).Zone(); own.Version != "2030a" || offset == 3600 || len(own.data) != 3 {
		t.Errorf("version %s, offset %d, %d zones", own.Version, offset, len(own.data))
	}
}
