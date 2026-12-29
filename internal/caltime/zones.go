// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package caltime

import (
	"archive/zip"
	"bufio"
	"bytes"
	_ "embed" // the time zone rules
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// zoneinfo.zip is lib/time/zoneinfo.zip of the Go distribution, unchanged.
//
//go:embed zoneinfo.zip
var shipped []byte

// ShippedVersion is the version of the IANA database in zoneinfo.zip.
const ShippedVersion = "2026c"

// UTC is the zone of an object whose times were written in UTC.
const UTC = "Etc/UTC"

// Zones are the time zones of one version of the IANA database.
type Zones struct {
	// Version names the version of the rules, such as 2026c.
	Version string

	data    map[string][]byte
	folded  map[string]string // lower case to the real name
	targets []string          // the names to try for foreign rules, in order

	mu     sync.Mutex
	loaded map[string]*time.Location
}

// Shipped returns the zones that come with the program.
func Shipped() (*Zones, error) {
	r, err := zip.NewReader(bytes.NewReader(shipped), int64(len(shipped)))
	if err != nil {
		return nil, fmt.Errorf("time zones of the program: %w", err)
	}

	return read(r, ShippedVersion)
}

// FromDirectory returns the zones of a directory in the usual form, such as
// /usr/share/zoneinfo. It must name its version in the file tzdata.zi.
func FromDirectory(path string) (*Zones, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, fmt.Errorf("time zones: %w", err)
	}
	defer root.Close()

	f, err := root.Open("tzdata.zi")
	if err != nil {
		return nil, fmt.Errorf("time zones: no version: %w", err)
	}
	defer f.Close()

	line, _ := bufio.NewReader(io.LimitReader(f, 128)).ReadString('\n')

	version, ok := strings.CutPrefix(strings.TrimSpace(line), "# version ")
	if !ok || version == "" {
		return nil, errors.New("time zones: tzdata.zi names no version")
	}

	return read(root.FS(), version)
}

// Pack returns the rules in the form that Unpack reads.
func (z *Zones) Pack() ([]byte, error) {
	var b bytes.Buffer

	w := zip.NewWriter(&b)

	for _, name := range slices.Sorted(maps.Keys(z.data)) {
		f, err := w.Create(name)
		if err != nil {
			return nil, err
		}

		if _, err := f.Write(z.data[name]); err != nil {
			return nil, err
		}
	}

	err := w.Close()

	return b.Bytes(), err
}

// Unpack returns the zones of a version that Pack wrote.
func Unpack(version string, data []byte) (*Zones, error) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("time zones %s: %w", version, err)
	}

	return read(r, version)
}

// Replace gives a zone the rules of another one, for tests.
func (z *Zones) Replace(name, by string) {
	z.data[name] = z.data[by]

	z.mu.Lock()
	defer z.mu.Unlock()

	delete(z.loaded, name)
}

// Differ reports whether a zone has other rules in the two versions, at any
// time that events can lie in. A zone that only one of them has differs.
func Differ(name string, a, b *Zones) bool {
	if bytes.Equal(a.data[name], b.data[name]) {
		return a.data[name] == nil
	}

	loc, ok := a.Get(name)
	if !ok {
		return true
	}

	from, to := Min.In(time.UTC), Max.In(time.UTC)
	offset, changes := Rules(loc, from, to)

	return !b.Same(name, offset, changes, from, to)
}

// maxZoneBytes bounds one file; the largest one has less than 4 KiB.
const maxZoneBytes = 1 << 20

func read(from fs.FS, version string) (*Zones, error) {
	z := &Zones{Version: version, data: map[string][]byte{}, folded: map[string]string{}, loaded: map[string]*time.Location{}}

	err := fs.WalkDir(from, ".", func(name string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case name == "posix" || name == "right":
			// The same zones again, the latter with leap seconds.
			return fs.SkipDir
		case d.IsDir() || name == "Factory" || name == "localtime" || name == "posixrules":
			return nil
		}

		f, err := from.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()

		raw, err := io.ReadAll(io.LimitReader(f, maxZoneBytes))
		if err != nil {
			return err
		}

		if bytes.HasPrefix(raw, []byte("TZif")) {
			z.data[name] = raw
			z.folded[strings.ToLower(name)] = name
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("time zones: %w", err)
	}

	for _, name := range []string{UTC, "Europe/Berlin", "America/New_York"} {
		if _, ok := z.Get(name); !ok {
			return nil, fmt.Errorf("time zones: %s is missing or damaged", name)
		}
	}

	z.targets = z.order()

	return z, nil
}

// order lists the names for Match: those without changes of the clock first,
// then the zones that Windows names, then all others.
func (z *Zones) order() []string {
	var fixed, usual, other []string

	named := map[string]bool{}
	for _, name := range windows {
		named[name] = true
	}

	for name := range z.data {
		switch {
		case strings.HasPrefix(name, "Etc/"):
			fixed = append(fixed, name)
		case named[name]:
			usual = append(usual, name)
		case strings.Contains(name, "/"):
			other = append(other, name)
		}
	}

	slices.Sort(fixed)
	slices.Sort(usual)
	slices.Sort(other)

	return slices.Concat([]string{UTC}, fixed, usual, other)
}

// Get returns the zone with exactly this name.
func (z *Zones) Get(name string) (*time.Location, bool) {
	z.mu.Lock()
	defer z.mu.Unlock()

	if loc, ok := z.loaded[name]; ok {
		return loc, true
	}

	raw, ok := z.data[name]
	if !ok {
		return nil, false
	}

	loc, err := time.LoadLocationFromTZData(name, raw)
	if err != nil {
		return nil, false
	}

	z.loaded[name] = loc

	return loc, true
}

// Named finds the IANA name in the name another program uses for a zone: the
// name itself, one at the end of a longer name, or one of Windows.
func (z *Zones) Named(name string) (string, bool) {
	name = strings.TrimSpace(name)

	if real, ok := z.folded[strings.ToLower(name)]; ok {
		return real, true
	}

	// "/example.org/20250101_1/Europe/Berlin": the longest end that is a name
	// with a region, so that "Example/EST" is not taken for EST.
	rest := name
	for {
		_, after, ok := strings.Cut(rest, "/")
		if !ok || !strings.Contains(after, "/") {
			break
		}

		if real, ok := z.folded[strings.ToLower(after)]; ok {
			return real, true
		}

		rest = after
	}

	if real, ok := windows[name]; ok {
		if _, known := z.data[real]; known {
			return real, true
		}
	}

	return "", false
}

// Change is a change of the clock: from At on the offset to UTC, in seconds,
// is Offset.
type Change struct {
	At     time.Time
	Offset int
}

// Match finds a zone with the same rules from one time to another: offset at
// the beginning, and then exactly the given changes in ascending order. The
// preferred zones are tried first. Without one of them, a zone counts only if
// all that match are equal to the end of time, so that it is never a guess.
func (z *Zones) Match(offset int, changes []Change, from, to time.Time, prefer ...string) (string, bool) {
	for _, name := range prefer {
		if z.Same(name, offset, changes, from, to) {
			return name, true
		}
	}

	found := ""

	for _, name := range z.targets {
		if !z.Same(name, offset, changes, from, to) {
			continue
		}

		if found == "" {
			found = name
		} else if !z.equal(found, name, from) {
			return "", false
		}
	}

	return found, found != ""
}

// Same reports whether a zone has the given rules, see Match.
func (z *Zones) Same(name string, offset int, changes []Change, from, to time.Time) bool {
	loc, ok := z.Get(name)

	return ok && same(loc, offset, changes, from, to)
}

// Rules returns the rules of loc from one time to another, as Match takes them.
func Rules(loc *time.Location, from, to time.Time) (offset int, changes []Change) {
	at := from.In(loc)
	_, offset = at.Zone()
	last := offset

	for {
		_, end := at.ZoneBounds()
		if end.IsZero() || end.After(to) {
			return offset, changes
		}

		at = end.In(loc)
		if _, own := at.Zone(); own != last {
			changes = append(changes, Change{end, own})
			last = own
		}
	}
}

func (z *Zones) equal(a, b string, from time.Time) bool {
	loc, _ := z.Get(a)
	to := Max.In(time.UTC)
	offset, changes := Rules(loc, from, to)

	return z.Same(b, offset, changes, from, to)
}

func same(loc *time.Location, offset int, changes []Change, from, to time.Time) bool {
	at := from.In(loc)

	if _, own := at.Zone(); own != offset {
		return false
	}

	for {
		_, end := at.ZoneBounds()
		if end.IsZero() || end.After(to) {
			return len(changes) == 0 || changes[0].At.After(to)
		}

		at = end.In(loc)

		_, own := at.Zone()
		if own == offset {
			// Only the name changed, or whether it counts as summer time.
			continue
		}

		if len(changes) == 0 || !changes[0].At.Equal(end) || changes[0].Offset != own {
			return false
		}

		offset, changes = own, changes[1:]
	}
}
