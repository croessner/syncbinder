//go:build pgtest

package groupware_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
)

type object = groupware.Object

type fixture struct {
	*testing.T
	s *groupware.Service
	u *groupware.User
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	s := groupware.New(storetest.Open(t))
	limits := groupware.DefaultLimits
	limits.Collections, limits.FileBytes = 4, 100

	u := &groupware.User{Subject: "s", Attribute: "uid", Name: "max@example.org", Calendars: true, Tasks: true, Contacts: true, Tenant: &groupware.Tenant{
		Name: "t", TimeZone: "Europe/Berlin", CalendarName: "Calendar", TaskListName: "Tasks", AddressBookName: "Contacts", Limits: limits, People: groupware.People{Sharing: groupware.WholeTenant, Delegates: true},
	}}

	storetest.LetShare(t, s.Store, "t")

	for range 2 {
		if err := s.Open(t.Context(), u, nil); err != nil {
			t.Fatal(err)
		}
	}

	return &fixture{t, s, u}
}

func (f *fixture) write(do func(context.Context, *groupware.Writer) error) error {
	return f.s.Write(f.Context(), f.u, func(w *groupware.Writer) error { return do(f.Context(), w) })
}

func (f *fixture) read(do func(context.Context, *groupware.Reader) error) {
	f.Helper()

	if err := f.s.Read(f.Context(), f.u, func(r *groupware.Reader) error { return do(f.Context(), r) }); err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) collections(k store.Kind) (all []*store.Collection) {
	f.Helper()
	f.read(func(ctx context.Context, r *groupware.Reader) (err error) {
		all, err = r.Collections(ctx, k)

		return err
	})

	return all
}

func (f *fixture) items(k store.Kind) (all []*store.Item) {
	f.Helper()
	f.read(func(ctx context.Context, r *groupware.Reader) (err error) {
		all, err = r.ItemsIn(ctx, k, store.Range{})

		return err
	})

	return all
}

func (f *fixture) entries(collection string) map[string]int64 {
	f.Helper()

	all := map[string]int64{}

	f.read(func(ctx context.Context, r *groupware.Reader) error {
		found, err := r.Entries(ctx, collection, nil)
		for _, e := range found {
			all[e.Name] = e.Changed
		}

		return err
	})

	return all
}

func (f *fixture) apply(k store.Kind, drafts ...*groupware.Draft) {
	f.Helper()

	if err := f.write(func(ctx context.Context, w *groupware.Writer) error { return w.Apply(ctx, k, drafts) }); err != nil {
		f.Fatal(err)
	}
}

func parse(t testing.TB, s string) (o object) {
	t.Helper()

	if err := json.Unmarshal([]byte(s), &o); err != nil {
		t.Fatalf("%v: %s", err, s)
	}

	return o
}

func event(t testing.TB, uid, more string, in ...string) *store.Item {
	t.Helper()

	return &store.Item{In: in, Data: parse(t, `{"@type":"Event","version":"2.0","uid":"`+uid+`","updated":"2026-01-01T00:00:00Z","start":"2026-01-05T09:00:00","timeZone":"Europe/Berlin","duration":"PT1H"`+more+`}`)}
}

func contact(t testing.TB, uid, more string, in ...string) *store.Item {
	t.Helper()

	return &store.Item{In: in, Data: parse(t, `{"@type":"Card","version":"2.0","uid":"`+uid+`"`+more+`}`)}
}

func TestCollections(t *testing.T) {
	f := newFixture(t)

	first := f.collections(store.Calendar)
	if len(first) != 1 || !groupware.IsDefault(first[0]) || first[0].Data["name"] != "Calendar" || len(f.collections(store.AddressBook)) != 1 {
		t.Fatalf("a new account has %v", first)
	}

	for data, want := range map[string]error{
		`{}`: groupware.ErrInvalid, `{"name":" "}`: groupware.ErrInvalid, `{"name":"x","color":"#12"}`: groupware.ErrInvalid,
		`{"name":"x","timeZone":"Mars"}`: groupware.ErrInvalid, `{"name":"x","more":1}`: groupware.ErrInvalid,
		`{"name":"x","defaultAlertsWithTime":{"a":{"trigger":{"@type":"AbsoluteTrigger","when":"2026-01-01T00:00:00Z"}}}}`: groupware.ErrInvalid,
		`{"name":"x","defaultAlertsWithTime":{"a":{"trigger":{"offset":"-PT5M"}}},"color":"red","description":null}`:       nil,
	} {
		err := f.write(func(ctx context.Context, w *groupware.Writer) error {
			c, err := w.AddCollection(ctx, store.Calendar, "", parse(t, data))
			if err == nil && (c.Name != c.ID || c.Data["description"] != nil || groupware.IsDefault(c)) {
				t.Errorf("%+v", c)
			}

			return err
		})
		if !errors.Is(err, want) {
			t.Errorf("%s: %v", data, err)
		}
	}

	second := f.collections(store.Calendar)[1]

	if err := f.write(func(ctx context.Context, w *groupware.Writer) error {
		_, err := w.AddCollection(ctx, store.Calendar, "b", parse(t, `{"name":"x","defaultAlertsWithTime":{"a":{"trigger":{"offset":"-PT5M"}}}}`))

		return err
	}); !errors.Is(err, groupware.ErrInvalid) {
		t.Errorf("an alert ID twice: %v", err)
	}

	if err := f.write(func(ctx context.Context, w *groupware.Writer) error {
		changed, err := w.SetDefault(ctx, store.Calendar, second.ID)
		if len(changed) != 2 {
			t.Errorf("%v", changed)
		}

		data := jsobj.Clone(second.Data)
		data["name"] = "new"

		c, err2 := w.CollectionNamed(ctx, store.Calendar, second.Name)
		ok, err3 := w.UpdateCollection(ctx, c, data)
		again, err4 := w.UpdateCollection(ctx, c, data)

		if !ok || again || !groupware.IsDefault(c) {
			t.Errorf("%v, %v, %v", ok, again, c)
		}

		return errors.Join(err, err2, err3, err4)
	}); err != nil {
		t.Error(err)
	}

	f.apply(store.Event, &groupware.Draft{New: event(t, "a", "", first[0].ID, second.ID)}, &groupware.Draft{New: event(t, "b", "", second.ID)})

	for _, contents := range []bool{false, true} {
		err := f.write(func(ctx context.Context, w *groupware.Writer) error {
			c, err := w.CollectionNamed(ctx, store.Calendar, second.Name)

			return errors.Join(err, w.DeleteCollection(ctx, c, contents))
		})
		if (err == nil) != contents {
			t.Errorf("%v: %v", contents, err)
		}
	}

	if c := f.collections(store.Calendar); len(c) != 1 || !groupware.IsDefault(c[0]) {
		t.Errorf("%v", c)
	}

	if left := f.items(store.Event); len(left) != 1 || left[0].UID != "a" || !slices.Equal(left[0].In, []string{first[0].ID}) {
		t.Errorf("%v", left)
	}
}

func TestApply(t *testing.T) {
	f := newFixture(t)
	c := f.collections(store.Calendar)[0].ID

	good := &groupware.Draft{New: event(t, "a/b", "", c)}
	drafts := []*groupware.Draft{
		good,
		{New: event(t, "a/b", "", c)},
		{New: event(t, "a/b", `,"recurrenceId":"2026-01-06T09:00:00"`, c)},
		{New: event(t, "s", `,"recurrenceId":"2026-01-06T09:00:00"`, c)},
		{New: event(t, "s", `,"recurrenceId":"2026-01-07T09:00:00"`, c)},
		{New: event(t, "p", `,"recurrenceId":"2026-01-06T09:00:00"`, c)},
		{New: event(t, "p", `,"recurrenceId":"2026-01-07T09:00:00","privacy":"private"`, c)},
		{New: event(t, "n", "")},
		{New: event(t, "n", "", "x")},
		{New: event(t, "n", `,"method":"request"`, c)},
		{New: event(t, "n", `,"timeZone":"Mars"`, c)},
		{New: event(t, "n", `,"title":"`+strings.Repeat("x", 1<<20)+`"`, c)},
		{New: event(t, "n", `,"title":"a\u0000b"`, c)},
	}
	wants := []error{nil, groupware.ErrExists, groupware.ErrExists, nil, nil, groupware.ErrInvalid, groupware.ErrInvalid, groupware.ErrInvalid,
		groupware.ErrInvalid, groupware.ErrInvalid, groupware.ErrInvalid, groupware.ErrTooLarge, groupware.ErrInvalid}

	f.apply(store.Event, drafts...)

	for i, want := range wants {
		if !errors.Is(drafts[i].Err, want) {
			t.Errorf("%d: %v, instead of %v", i, drafts[i].Err, want)
		}
	}

	var r *groupware.Refusal
	if !errors.As(drafts[1].Err, &r) || r.Item != good.New || r.Item.ID == "" {
		t.Errorf("in the way: %+v", r)
	}

	before := f.entries(c)
	if len(before) != 2 || before["s.ics"] == 0 {
		t.Errorf("%v", before)
	}

	// The series replaces its single occurrences.
	drafts = []*groupware.Draft{{Old: drafts[3].New}, {New: event(t, "s", `,"recurrenceRule":{"frequency":"daily"}`, c)}, {Old: drafts[4].New}}
	f.apply(store.Event, drafts...)

	for _, d := range drafts {
		if d.Err != nil {
			t.Error(d.Err)
		}
	}

	if after := f.entries(c); len(after) != 2 || after["s.ics"] <= before["s.ics"] {
		t.Errorf("%v, before %v", after, before)
	}

	// Without a change there is no new ETag.
	before = f.entries(c)

	i := f.items(store.Event)[0]
	same := *i
	f.apply(store.Event, &groupware.Draft{Old: i, New: &same})

	if after := f.entries(c); !jsobj.Equal(toAny(before), toAny(after)) {
		t.Errorf("%v, before %v", after, before)
	}
}

func toAny(m map[string]int64) object {
	o := object{}
	for k, v := range m {
		o[k] = float64(v)
	}

	return o
}

// A refused item leaves none of its files.
func TestFilesOfRefused(t *testing.T) {
	f := newFixture(t)
	book := f.collections(store.AddressBook)[0].ID
	bad := &groupware.Draft{New: contact(t, "a", `,"nonsense":"\u0000","media":{"1":{"@type":"Media","kind":"sound","uri":"data:audio/x;base64,AAAA"}}`, book)}
	good := &groupware.Draft{New: contact(t, "b", `,"media":{"1":{"@type":"Media","kind":"sound","uri":"data:audio/x;base64,BBBB"}}`, book)}
	f.apply(store.Contact, bad, good)

	if bad.Err == nil || good.Err != nil {
		t.Fatalf("%v, %v", bad.Err, good.Err)
	}

	f.read(func(ctx context.Context, r *groupware.Reader) error {
		u, err := r.Usage(ctx)
		if err != nil || u.FileBytes != 3 {
			t.Errorf("%+v, %v", u, err)
		}

		_, err = r.File(ctx, groupware.Files(good.New.Data)[0])

		return err
	})
}

// TestRefused: what cannot be calculated or refers to nothing is refused, and
// names never meet.
func TestRefused(t *testing.T) {
	f := newFixture(t)
	cal, book := f.collections(store.Calendar)[0].ID, f.collections(store.AddressBook)[0].ID

	costly := &groupware.Draft{New: event(t, "a", `,"recurrenceRule":{"frequency":"secondly","count":2000000000}`, cal)}
	f.apply(store.Event, costly)

	lost := &groupware.Draft{New: contact(t, "b", `,"media":{"1":{"@type":"Media","kind":"sound","uri":"https://example.org/x","blobId":"none"}}`, book)}
	good := &groupware.Draft{New: contact(t, "c", "", book)}
	f.apply(store.Contact, lost, good)

	if costly.Err == nil || lost.Err == nil || good.Err != nil {
		t.Errorf("%v, %v, %v", costly.Err, lost.Err, good.Err)
	}

	// A name that a new calendar would get is taken already.
	if err := f.write(func(ctx context.Context, w *groupware.Writer) error {
		if _, err := w.AddCollection(ctx, store.Calendar, "c"+strconv.FormatInt(w.Seq+2, 36), object{"name": "x"}); err != nil {
			return err
		}

		_, err := w.AddCollection(ctx, store.Calendar, "", object{"name": "y"})

		return err
	}); err != nil {
		t.Error(err)
	}

	if err := f.write(func(ctx context.Context, w *groupware.Writer) error {
		_, err := w.AddCollection(ctx, store.Calendar, "z", object{"name": "z", groupware.DAVProperties: "text"})

		return err
	}); err == nil {
		t.Error("properties that are no object were stored")
	}
}

// TestFreeName: an object of JMAP never takes the address of another one.
func TestFreeName(t *testing.T) {
	f := newFixture(t)
	c := f.collections(store.Calendar)[0]
	sum := sha256.Sum256([]byte("v"))

	for _, name := range []string{"v.ics", hex.EncodeToString(sum[:20]) + ".ics"} {
		if err := f.put(c.Name, name, "u"+name, func(_, _ []*store.Item) ([]groupware.Incoming, error) {
			return []groupware.Incoming{{Data: event(t, "u"+name, "").Data}}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	f.apply(store.Event, &groupware.Draft{New: event(t, "v", "", c.ID)})

	if all := f.entries(c.ID); len(all) != 3 {
		t.Error(all)
	}
}

// A transaction must not wait for a second connection.
func TestOneConnection(t *testing.T) {
	c := storetest.Config(t, false)
	c.MaxConns = 1

	s, err := store.Open(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	u := &groupware.User{Subject: "s", Attribute: "uid", Name: "x", Tenant: &groupware.Tenant{Name: "t", CalendarName: "C", TaskListName: "Tasks", AddressBookName: "A", Limits: groupware.DefaultLimits}}
	if err := groupware.New(s).Open(ctx, u, nil); err != nil {
		t.Fatal(err)
	}
}

func TestQuota(t *testing.T) {
	f := newFixture(t)
	c := f.collections(store.Calendar)[0].ID
	f.u.Tenant.Limits.Items, f.u.Tenant.Limits.Bytes = 2, 1500

	big := `,"title":"` + strings.Repeat("x", 800) + `"`
	drafts := []*groupware.Draft{{New: event(t, "a", big, c)}, {New: event(t, "b", big, c)}, {New: event(t, "c", "", c)}, {New: event(t, "d", "", c)}}
	f.apply(store.Event, drafts...)

	for i, want := range []error{nil, groupware.ErrOverQuota, nil, groupware.ErrOverQuota} {
		if !errors.Is(drafts[i].Err, want) {
			t.Errorf("%d: %v, instead of %v", i, drafts[i].Err, want)
		}
	}

	f.u.Tenant.Limits.Items, f.u.Tenant.Limits.Bytes = 1, 10

	for more, want := range map[string]error{big[:len(big)-2] + `"`: nil, big + `,"priority":1`: groupware.ErrOverQuota} {
		d := &groupware.Draft{Old: drafts[0].New, New: event(t, "a", more, c)}
		if f.apply(store.Event, d); !errors.Is(d.Err, want) {
			t.Errorf("%d bytes more: %v, instead of %v", len(more)-len(big), d.Err, want)
		}
	}

	if err := f.write(func(ctx context.Context, w *groupware.Writer) error {
		_, err := w.Upload(ctx, "text/plain", []byte("0123456789x"))

		return err
	}); !errors.Is(err, groupware.ErrOverQuota) {
		t.Errorf("an upload: %v", err)
	}
}

func TestFiles(t *testing.T) {
	f := newFixture(t)
	c := f.collections(store.AddressBook)[0].ID
	png := "data:image/png;base64,iVBORw0KGgo="

	drafts := []*groupware.Draft{
		{New: contact(t, "a", `,"media":{"p":{"kind":"photo","uri":"`+png+`"},"l":{"kind":"logo","uri":"https://example.org/x"}}`, c)},
		{New: contact(t, "b", `,"media":{"p":{"kind":"photo","uri":"data:,hello%20world"}}`, c)},
		{New: contact(t, "c", `,"media":{"p":{"kind":"photo","blobId":"sb-x"}}`, c)},
		{New: contact(t, "d", `,"media":{"p":{"kind":"logo","uri":"data:;base64,`+strings.Repeat("aaaa", 50)+`"}}`, c)},
		{New: contact(t, "a", "", c)},
	}
	f.apply(store.Contact, drafts...)

	for i, want := range []error{nil, groupware.ErrInvalid, groupware.ErrInvalid, groupware.ErrTooLarge, groupware.ErrExists} {
		if !errors.Is(drafts[i].Err, want) {
			t.Errorf("%d: %v, instead of %v", i, drafts[i].Err, want)
		}
	}

	i := f.items(store.Contact)[0]
	photo := jsobj.Inner(i.Data["media"], "p")

	if photo["uri"] != nil || !strings.HasPrefix(jsobj.Text(photo, "blobId"), store.FilePrefix) || photo["mediaType"] != "image/png" {
		t.Errorf("%v", photo)
	}

	f.read(func(ctx context.Context, r *groupware.Reader) error {
		o, err := r.Embed(ctx, i.Data)
		if p := jsobj.Inner(o["media"], "p"); err != nil || p["uri"] != png || p["blobId"] != nil {
			t.Errorf("%v, %v", p, err)
		}

		if photo["blobId"] == nil {
			t.Error("the stored object was changed")
		}

		return nil
	})
}

func always(*store.Entry) error { return nil }

func (f *fixture) put(collection, name, uid string, objects func(here, elsewhere []*store.Item) ([]groupware.Incoming, error)) error {
	return f.write(func(ctx context.Context, w *groupware.Writer) error {
		c, err := w.CollectionNamed(ctx, store.Calendar, collection)
		if err != nil {
			return err
		}

		_, err = w.PutResource(ctx, c, name, uid, always, objects)

		return err
	})
}

func TestResources(t *testing.T) {
	f := newFixture(t)

	if err := f.write(func(ctx context.Context, w *groupware.Writer) error {
		_, err := w.AddCollection(ctx, store.Calendar, "two", object{"name": "two"})

		return err
	}); err != nil {
		t.Fatal(err)
	}

	one, two := f.collections(store.Calendar)[0].ID, f.collections(store.Calendar)[1].ID
	fresh := func(more string) func(_, _ []*store.Item) ([]groupware.Incoming, error) {
		return func(here, _ []*store.Item) ([]groupware.Incoming, error) {
			in := groupware.Incoming{Data: event(t, "u", more).Data}
			if len(here) > 0 {
				in.Item = here[0]
			}

			return []groupware.Incoming{in}, nil
		}
	}

	if err := errors.Join(f.put("default", "x", "u", fresh("")), f.put("default", "x", "u", fresh(`,"title":"b"`))); err != nil {
		t.Fatal(err)
	}

	if err := f.put("default", "y", "u", fresh("")); !errors.Is(err, groupware.ErrExists) {
		t.Errorf("the same UID in a collection: %v", err)
	}

	if err := f.put("default", "x", "v", fresh("")); !errors.Is(err, groupware.ErrExists) {
		t.Errorf("another UID: %v", err)
	}

	if err := f.put("two", "y", "u", fresh("")); !errors.Is(err, groupware.ErrOtherContents) {
		t.Errorf("other contents elsewhere: %v", err)
	}

	if err := f.put("two", "y", "u", func(_, elsewhere []*store.Item) ([]groupware.Incoming, error) {
		return []groupware.Incoming{{Data: elsewhere[0].Data, Item: elsewhere[0]}}, nil
	}); err != nil {
		t.Error(err)
	}

	before := f.entries(one)["x"]

	if err := f.put("two", "y", "u", fresh(`,"title":"c"`)); err != nil {
		t.Error(err)
	}

	if after := f.entries(one)["x"]; after <= before || len(f.items(store.Event)) != 1 {
		t.Errorf("a change in one shows in both: %d, before %d", after, before)
	}

	transfer := func(from, name, to, target string, move bool) error {
		return f.write(func(ctx context.Context, w *groupware.Writer) error {
			a, err1 := w.CollectionNamed(ctx, store.Calendar, from)
			b, err2 := w.CollectionNamed(ctx, store.Calendar, to)
			e, err3 := w.Entry(ctx, a.ID, name)

			if err := errors.Join(err1, err2, err3); err != nil {
				return err
			}

			_, err := w.Transfer(ctx, a, e, b, target, move, always)

			return err
		})
	}

	if err := transfer("default", "x", "two", "z", true); !errors.Is(err, groupware.ErrExists) {
		t.Errorf("beside the same UID: %v", err)
	}

	for _, step := range [][3]string{{"default", "x", "z"}, {"default", "z", "x"}} {
		if err := transfer(step[0], step[1], step[0], step[2], true); err != nil {
			t.Errorf("a new name: %v", err)
		}
	}

	if err := transfer("default", "x", "two", "y", true); err != nil {
		t.Error(err)
	}

	if len(f.entries(one)) != 0 || len(f.entries(two)) != 1 || !slices.Equal(f.items(store.Event)[0].In, []string{two}) {
		t.Errorf("%v, %v", f.entries(one), f.entries(two))
	}
}

func TestBusy(t *testing.T) {
	f := newFixture(t)
	c := f.collections(store.Calendar)[0]

	f.apply(store.Event,
		&groupware.Draft{New: event(t, "a", `,"recurrenceRule":{"frequency":"daily","count":5},"recurrenceOverrides":{"2026-01-07T09:00:00":{"freeBusyStatus":"free"},"2026-01-08T09:00:00":{"status":"tentative"}}`, c.ID)},
		&groupware.Draft{New: event(t, "b", `,"status":"cancelled"`, c.ID)},
		&groupware.Draft{New: &store.Item{In: []string{c.ID}, Data: parse(t, `{"@type":"Event","version":"2.0","uid":"d","updated":"2026-01-01T00:00:00Z","start":"2026-01-06T00:00:00","showWithoutTime":true,"duration":"P1D"}`)}},
		&groupware.Draft{New: &store.Item{In: []string{c.ID}, Data: parse(t, `{"@type":"Event","version":"2.0","uid":"moment","updated":"2026-01-01T00:00:00Z","start":"2026-01-07T12:00:00"}`)}})

	f.read(func(ctx context.Context, r *groupware.Reader) error {
		all, err := r.Busy(ctx, c, time.Date(2026, 1, 5, 8, 30, 0, 0, time.UTC), time.Date(2026, 1, 8, 12, 0, 0, 0, time.UTC))

		var got []string
		for _, p := range all {
			got = append(got, p.Start.UTC().Format("02T15")+"-"+p.End.UTC().Format("02T15"))
		}

		if want := []string{"05T08-05T09", "05T23-06T23", "06T08-06T09", "08T08-08T09"}; err != nil || !slices.Equal(got, want) || !all[3].Tentative {
			t.Errorf("%v, %v", got, err)
		}

		return nil
	})
}

func TestRenew(t *testing.T) {
	f := newFixture(t)
	c := f.collections(store.Calendar)[0].ID

	f.apply(store.Event, &groupware.Draft{New: event(t, "a", "", c)}, &groupware.Draft{New: event(t, "b", `,"endTimeZone":"Asia/Tokyo"`, c)})

	z, err := caltime.Shipped()
	if err != nil {
		t.Fatal(err)
	}

	// Tokyo gets the rules of Kathmandu.
	z.Version = "2099a"
	z.Replace("Asia/Tokyo", "Asia/Kathmandu")

	if err := errors.Join(f.s.Store.AddZones(t.Context(), z), f.s.Store.ActivateZones(t.Context(), z.Version)); err != nil {
		t.Fatal(err)
	}

	before := f.entries(c)

	if n, err := f.s.RenewAll(t.Context(), 10); err != nil || n != 1 {
		t.Errorf("%d, %v", n, err)
	}

	if after := f.entries(c); after["a.ics"] != before["a.ics"] || after["b.ics"] <= before["b.ics"] {
		t.Errorf("%v, before %v", after, before)
	}

	if n, err := f.s.RenewAll(t.Context(), 10); err != nil || n != 0 {
		t.Errorf("%d, %v", n, err)
	}
}
