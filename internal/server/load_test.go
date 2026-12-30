// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest && loadtest

package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/httpserve"
	"github.com/croessner/syncbinder/internal/nauthilus/nauthilustest"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
	"github.com/croessner/syncbinder/internal/testpki"
	"github.com/croessner/syncbinder/internal/texts"
)

// The load test fills a database like that of a large organization once, and
// measures the server on it as programs use it. See contrib/loadtest.

// class is a group of people with as much in their accounts.
type class struct {
	name                     string
	people, events, contacts int
}

var classes = []class{
	{"normal", 50000, 30, 5},
	{"busy", 200, 3000, 500},
	{"heavy", 10, 20000, 2000},
	{"largest", 1, 90000, 5000},
}

const (
	loadDatabase = "syncbinder_load"
	loadTenant   = "example"
	groupsOfAll  = 500
)

// directoryPeople are those in the address book of the organization.
var directoryPeople = 50000

// share takes only a part of the people, for a quick look.
func share(t *testing.T) {
	t.Helper()

	s := os.Getenv("LOAD_SHARE")
	if s == "" {
		return
	}

	part, err := strconv.ParseFloat(s, 64)
	if err != nil || part <= 0 || part > 1 {
		t.Fatalf("LOAD_SHARE is %q", s)
	}

	of := func(n int) int { return max(1, int(float64(n)*part)) }

	directoryPeople = of(directoryPeople)
	for i := range classes {
		classes[i].people = of(classes[i].people)
	}
}

func subject(c class, n int) string { return fmt.Sprintf("%s-%d", c.name, n) }

func groupsOf(n int) []string {
	return []string{"group-" + strconv.Itoa(n%groupsOfAll), "department-" + strconv.Itoa(n%20)}
}

var words = strings.Fields("Planning Review Budget Project Customer Workshop Meeting Release Quarter Report Design Team Interview Training Contract Architecture Support Migration Security Audit Offer Launch Roadmap Status Travel Lunch")

func text(r *rand.Rand, n int) string {
	all := make([]string, n)
	for i := range all {
		all[i] = words[r.IntN(len(words))]
	}

	return strings.Join(all, " ")
}

var (
	given    = strings.Fields("Anna Bernd Clara David Eva Felix Greta Hans Ina Jan Karla Lukas Maria Nils Olga Paul Rosa Stefan Tina Uwe Vera Walter Yvonne Zoe Jürgen Björn")
	surnames = strings.Fields("Müller Schmidt Schneider Fischer Weber Meyer Wagner Becker Schulz Hoffmann Koch Richter Klein Wolf Schröder Neumann Schwarz Braun Zimmermann Krüger Hartmann Lange Werner Lehmann Köhler Maier")
)

type object = store.Object

func event(r *rand.Rand, uid string, zones *time.Location) (o object, starts time.Time, ends *time.Time) {
	day := time.Date(2021, 1, 1, 7+r.IntN(11), 30*r.IntN(2), 0, 0, zones).AddDate(0, 0, r.IntN(365*7))
	end := day.Add(time.Hour)
	ends = &end

	people := object{"o": object{"@type": "Participant", "name": "Organizer", "calendarAddress": "mailto:organizer@example.com", "isOwner": true, "roles": object{"owner": true, "attendee": true}, "participationStatus": "accepted"}}

	for i := range r.IntN(7) {
		n := r.IntN(50000)
		people["p"+strconv.Itoa(i)] = object{
			"@type": "Participant", "name": given[n%len(given)] + " " + surnames[n/7%len(surnames)], "calendarAddress": fmt.Sprintf("mailto:normal-%d@example.com", n),
			"roles": object{"attendee": true}, "participationStatus": "accepted", "expectReply": true,
		}
	}

	o = object{
		"@type": "Event", "uid": uid, "title": text(r, 3), "description": text(r, 5+r.IntN(60)), "start": day.Format("2006-01-02T15:04:05"), "timeZone": "Europe/Berlin", "duration": "PT1H",
		"created": "2025-01-01T00:00:00Z", "updated": "2025-01-01T00:00:00Z", "locations": object{"l": object{"@type": "Location", "name": "Room " + strconv.Itoa(r.IntN(100))}},
		"participants": people, "alerts": object{"a": object{"@type": "Alert", "trigger": object{"@type": "OffsetTrigger", "offset": "-PT15M"}}},
	}

	switch n := r.IntN(50); {
	case n == 0: // goes on for ever
		o["recurrenceRule"], ends = object{"@type": "RecurrenceRule", "frequency": "weekly"}, nil
	case n < 5:
		o["recurrenceRule"] = object{"@type": "RecurrenceRule", "frequency": "weekly", "count": 20}
		end = end.AddDate(0, 0, 7*19)
	}

	return o, day, ends
}

func card(r *rand.Rand, uid string, n int) object {
	g, s := given[r.IntN(len(given))], surnames[r.IntN(len(surnames))]
	address := fmt.Sprintf("%s.%s.%d@example.com", strings.ToLower(g), strings.ToLower(s), n)

	return object{
		"@type": "Card", "version": "1.0", "kind": "individual", "uid": uid,
		"name":   object{"full": g + " " + s, "isOrdered": true, "components": []any{object{"kind": "given", "value": g}, object{"kind": "separator", "value": " "}, object{"kind": "surname", "value": s}}},
		"emails": object{"m1": object{"address": address, "contexts": object{"work": true}}}, "phones": object{"p1": object{"number": fmt.Sprintf("+49 641 %06d", n), "features": object{"voice": true}, "contexts": object{"work": true}}},
		"organizations": object{"o": object{"name": "Example", "units": []any{object{"name": words[n%len(words)]}}}}, "titles": object{"t": object{"name": words[n/3%len(words)]}},
	}
}

// account fills one account.
type filler struct {
	*testing.T

	conn    *pgx.Conn
	zones   string
	loc     *time.Location
	objects []([]any)
	members []([]any)
	entries []([]any)
}

func (f *filler) flush(ctx context.Context) {
	for _, t := range []struct {
		name    string
		columns string
		rows    *[][]any
	}{
		{"objects", "tenant account id kind uid data size starts ends created changed search", &f.objects},
		{"memberships", "tenant account object collection entered", &f.members},
		{"entries", "tenant account collection name uid changed tag", &f.entries},
	} {
		if _, err := f.conn.CopyFrom(ctx, pgx.Identifier{t.name}, strings.Fields(t.columns), pgx.CopyFromRows(*t.rows)); err != nil {
			f.Fatal(t.name, err)
		}

		*t.rows = (*t.rows)[:0]
	}
}

func (f *filler) account(ctx context.Context, id int64, kind int, name string, groups []string, events, contacts int) {
	seq := id << 32
	r := rand.New(rand.NewPCG(uint64(id), 1))

	exec := func(sql string, args ...any) {
		if _, err := f.conn.Exec(ctx, sql, args...); err != nil {
			f.Fatal(err)
		}
	}

	next := func(letter string) (int64, string) {
		seq++

		return seq, letter + strconv.FormatInt(seq, 36)
	}

	exec(`INSERT INTO accounts (tenant, id, subject, name, display, kind, groups, attribute, seq, floor, states, zones) OVERRIDING SYSTEM VALUE VALUES ($1, $2, $3, $4, $3, $5, $6, 'uid', $7, $7, array_fill($7::bigint, ARRAY[8]), $8)`,
		loadTenant, id, name, name+"@example.com", kind, groups, seq, f.zones)

	collections := map[string]string{}

	for _, c := range []struct {
		letter, name string
		kind         int
	}{{"c", "default", 1}, {"h", "tasks", 7}, {"a", "default", 3}} {
		n, cid := next(c.letter)
		collections[c.letter] = cid
		exec(`INSERT INTO collections (tenant, account, id, kind, name, data, created, changed, content) VALUES ($1, $2, $3, $4, $5, $6, $7, $7, $8)`,
			loadTenant, id, cid, c.kind, c.name, object{"name": c.name, "isDefault": true}, n, id<<32+int64(events+contacts)+3)
	}

	add := func(kind int, letter, collection, end string, data object, starts, ends any) {
		n, oid := next(letter)
		raw, _ := json.Marshal(data)
		uid := data["uid"].(string)
		f.objects = append(f.objects, []any{loadTenant, id, oid, kind, uid, raw, len(raw), starts, ends, n, n, texts.Index(data, kind == 4)})
		f.members = append(f.members, []any{loadTenant, id, oid, collection, n})
		f.entries = append(f.entries, []any{loadTenant, id, collection, uid + end, uid, n, n})
	}

	for i := range events {
		o, starts, ends := event(r, fmt.Sprintf("%08x-%s-e%d", r.Uint32(), name, i), f.loc)
		add(2, "e", collections["c"], ".ics", o, starts, ends)
	}

	for i := range contacts {
		add(4, "k", collections["a"], ".vcf", card(r, fmt.Sprintf("%08x-%s-k%d", r.Uint32(), name, i), i), nil, nil)
	}

	exec(`UPDATE accounts SET seq = $3, states = array_fill($3::bigint, ARRAY[8]) WHERE tenant = $1 AND id = $2`, loadTenant, id, seq)

	if kind == 0 {
		exec(`INSERT INTO principals (tenant, id, name, display) VALUES ($1, 'p:' || $2::text, $3, $2)`, loadTenant, name, name+"@example.com")
	} else {
		exec(`INSERT INTO principals (tenant, id, name, display) VALUES ($1, 'r:' || $2::text, $3, $2)`, loadTenant, name, name)
		exec(`INSERT INTO shares (tenant, account, collection, grantee, rights, began) VALUES ($1, $2, $3, 'g:', $4, $5)`, loadTenant, id, collections["a"], 2, id<<32)
	}

	if len(f.objects) > 20000 {
		f.flush(ctx)
	}
}

// fill makes the database if there is none.
func fill(t *testing.T) *store.Store {
	t.Helper()

	ctx := t.Context()
	c := storetest.Named(t, loadDatabase)

	st, err := store.Open(ctx, c)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(st.Close)

	if err := Prepare(ctx, st, &config.Config{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	conn, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close(ctx) }()

	// The server leaves the address book of the organization alone while it is new.
	const fresh = `UPDATE accounts SET seen = now() WHERE kind = 3`

	full, err := conn.Exec(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}

	if full.RowsAffected() > 0 {
		return st
	}

	begin := time.Now()

	z, err := caltime.Shipped()
	if err != nil {
		t.Fatal(err)
	}

	f := &filler{T: t, conn: conn, zones: z.Version}
	f.loc, _ = z.Get("Europe/Berlin")

	if _, err := conn.Exec(ctx, `INSERT INTO principals (tenant, id, name) VALUES ($1, 'g:', '')`, loadTenant); err != nil {
		t.Fatal(err)
	}

	id := int64(1)
	f.account(ctx, id, 3, directoryAccount, []string{}, 0, directoryPeople)

	for g := range groupsOfAll {
		if _, err := conn.Exec(ctx, `INSERT INTO principals (tenant, id, name) VALUES ($1, 'g:' || $2::text, $2)`, loadTenant, "group-"+strconv.Itoa(g)); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := conn.Exec(ctx, `INSERT INTO principals (tenant, id, name) SELECT $1, 'g:department-' || n, 'department-' || n FROM generate_series(0, 19) n`, loadTenant); err != nil {
		t.Fatal(err)
	}

	for _, c := range classes {
		for i := range c.people {
			id++
			f.account(ctx, id, 0, subject(c, i), groupsOf(i), c.events, c.contacts)
		}
	}

	f.flush(ctx)

	for _, sql := range []string{
		`INSERT INTO people_rules VALUES ('` + loadTenant + `', '', true, true, '{*}')`,
		// Every fifth person shares the calendar with their group, some with a department, and each with a colleague.
		`INSERT INTO shares SELECT tenant, account, id, 'g:group-' || account % 500, 15, account << 32 FROM collections WHERE kind = 1 AND account % 5 = 0`,
		`INSERT INTO shares SELECT tenant, account, id, 'g:department-' || account % 20, 3, account << 32 FROM collections WHERE kind = 1 AND account % 200 = 0`,
		`INSERT INTO shares SELECT c.tenant, c.account, c.id, 'p:' || a.subject, 15, c.account << 32 FROM collections c JOIN accounts a ON a.tenant = c.tenant AND a.id = c.account + 1 WHERE c.kind = 1 AND c.account > 1`,
		`UPDATE accounts a SET items = o.n, item_bytes = o.size FROM (SELECT tenant, account, count(*) AS n, sum(size) AS size FROM objects GROUP BY tenant, account) o
			WHERE o.tenant = a.tenant AND o.account = a.id`,
		fresh,
		`SELECT setval(pg_get_serial_sequence('accounts', 'id'), (SELECT max(id) FROM accounts))`,
		`VACUUM ANALYZE`,
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(sql, err)
		}
	}

	t.Logf("filled in %s", time.Since(begin).Round(time.Second))

	return st
}

type loaded struct {
	*testing.T

	client *http.Client
	front  string
	st     *store.Store
	db     *pgxpool.Pool

	once  sync.Once
	state string
}

// serve starts the server on the database.
func serve(t *testing.T, st *store.Store) *loaded {
	t.Helper()

	dir := t.TempDir()
	users := map[string]nauthilustest.Identity{}

	for _, c := range classes {
		for i := range c.people {
			s := subject(c, i)
			users[s+"@example.com"] = nauthilustest.Identity{Password: "synthetic", Account: s + "@example.com", UniqueID: s, DisplayName: s, Groups: groupsOf(i)}
		}
	}

	login := nauthilustest.Start(t, "service", "synthetic-service", users)
	ca := testpki.NewCA(t, "server")
	leaf := ca.Server(t, "127.0.0.1")

	for name, data := range map[string][]byte{"chain.pem": leaf.ChainPEM, "key.pem": leaf.KeyPEM, "nauthilus.pem": login.CA.PEM, "service": []byte("synthetic-service\n")} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	c, err := config.Parse([]byte(strings.NewReplacer("DIR", dir, "NAUTHILUS", login.Addr).Replace(loadSettings)))
	if err != nil {
		t.Fatal(err)
	}

	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.PEM)

	l := &loaded{T: t, st: st, client: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, MaxIdleConnsPerHost: 200}}}
	ctx, cancel := context.WithCancel(context.Background())
	up, done := make(chan []*httpserve.Listener, 1), make(chan error, 1)

	go func() {
		done <- run(ctx, st, c, slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn})), func(l []*httpserve.Listener) { up <- l })
	}()

	select {
	case all := <-up:
		l.front = "https://" + all[0].Addr().String()
	case err := <-done:
		t.Fatal(err)
	}

	t.Cleanup(func() {
		l.client.CloseIdleConnections()
		cancel()

		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	if l.db, err = pgxpool.NewWithConfig(ctx, storetest.Named(t, loadDatabase)); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(l.db.Close)

	return l
}

const loadSettings = `
database: {host: /unused}
tenants:
  - name: example
    time_zone: Europe/Berlin
    public_url: https://mail.example.com
    people: {sharing: tenant, delegates: true}
    listen:
      - address: 127.0.0.1:0
        tls: {cert_file: DIR/chain.pem, key_file: DIR/key.pem}
    login:
      nauthilus: {endpoint: "NAUTHILUS", tls: {ca_file: DIR/nauthilus.pem}, user: service, password_file: DIR/service}
      passwords: [caldav, carddav, jmap]
    directory: {name: Organization}
    limits: {concurrent: 1000, concurrent_per_user: 200}
`

func (l *loaded) do(method, path, who, body, depth string) (string, error) {
	r, err := http.NewRequestWithContext(l.Context(), method, l.front+path, strings.NewReader(body))
	if err != nil {
		return "", err
	}

	r.SetBasicAuth(who+"@example.com", "synthetic")
	r.Header.Set("Depth", depth)

	if strings.HasPrefix(body, "{") {
		r.Header.Set("Content-Type", "application/json")
	}

	w, err := l.client.Do(r)
	if err != nil {
		return "", err
	}

	defer func() { _ = w.Body.Close() }()

	b, err := io.ReadAll(w.Body)
	if err == nil && w.StatusCode/100 != 2 {
		err = fmt.Errorf("%s %s: %s %.300s", method, path, w.Status, b)
	}

	return string(b), err
}

func (l *loaded) jmap(who, calls string) (string, error) {
	a, err := l.do("POST", "/jmap/api", who, `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:calendars","urn:ietf:params:jmap:contacts"],"methodCalls":[`+calls+`]}`, "0")
	if err == nil && strings.Contains(a, `["error"`) {
		err = fmt.Errorf("%.300s", a)
	}

	return a, err
}

// directory is an answer with the state of the address book of the organization.
func (l *loaded) directory(who string) string {
	l.once.Do(func() {
		var err error
		if l.state, err = l.jmap(who, `["ContactCard/get",{"accountId":"`+directoryAccount+`","ids":[]},"a"]`); err != nil {
			l.Error(err)
		}
	})

	return l.state
}

func (l *loaded) id(who string) (id int64, seq int64) {
	a, err := l.st.Find(l.Context(), loadTenant, who)
	if err != nil {
		l.Fatal(err)
	}

	return a.ID, a.Seq
}

// scenario is something that programs do again and again.
type scenario struct {
	name    string
	classes []string
	workers int
	do      func(l *loaded, who string, id, seq int64) error
}

const week = `"before":"2026-03-09T00:00:00","after":"2026-03-02T00:00:00"`

func must(_ string, err error) error { return err }

func calendar(id int64) string { return fmt.Sprintf("/caldav/calendars/%d/default/", id) }

const directoryAccount = "org_contacts"

var number atomic.Int64

var scenarios = []scenario{
	{"JMAP: events of a week", []string{"normal", "busy", "heavy", "largest"}, 8, func(l *loaded, who string, _, _ int64) error {
		return must(l.jmap(who, `["CalendarEvent/query",{"accountId":"`+who+`","filter":{`+week+`},"expandRecurrences":true,"limit":100,"sort":[{"property":"start"}]},"a"],["CalendarEvent/get",{"accountId":"`+who+`","#ids":{"resultOf":"a","name":"CalendarEvent/query","path":"/ids"}},"b"]`))
	}},
	{"JMAP: what changed, nothing", []string{"normal", "largest"}, 8, func(l *loaded, who string, _, seq int64) error {
		return must(l.jmap(who, `["CalendarEvent/changes",{"accountId":"`+who+`","sinceState":"`+strconv.FormatInt(seq, 36)+`"},"a"]`))
	}},
	{"JMAP: what changed in the directory", []string{"normal"}, 8, func(l *loaded, who string, _, _ int64) error {
		_, state, _ := strings.Cut(l.directory(who), `"state":"`)
		state, _, _ = strings.Cut(state, `"`)

		return must(l.jmap(who, `["ContactCard/changes",{"accountId":"`+directoryAccount+`","sinceState":"`+state+`"},"a"]`))
	}},
	{"JMAP: search in titles", []string{"normal", "busy", "heavy", "largest"}, 4, func(l *loaded, who string, _, _ int64) error {
		return must(l.jmap(who, `["CalendarEvent/query",{"accountId":"`+who+`","filter":{"title":"budget audit"},"limit":50},"a"]`))
	}},
	{"JMAP: search for a phrase", []string{"normal", "busy", "heavy", "largest"}, 4, func(l *loaded, who string, _, _ int64) error {
		return must(l.jmap(who, `["CalendarEvent/query",{"accountId":"`+who+`","filter":{"text":"\"budget audit budget\""},"limit":50},"a"]`))
	}},
	{"JMAP: contact by name", []string{"normal", "busy", "heavy", "largest"}, 4, func(l *loaded, who string, _, _ int64) error {
		return must(l.jmap(who, `["ContactCard/query",{"accountId":"`+who+`","filter":{"name":"schrö"},"limit":20,"sort":[{"property":"name/surname"}]},"a"]`))
	}},
	{"JMAP: person in the directory", []string{"normal"}, 4, func(l *loaded, who string, _, _ int64) error {
		return must(l.jmap(who, `["ContactCard/query",{"accountId":"`+directoryAccount+`","filter":{"text":"jürgen schrö"},"limit":20,"sort":[{"property":"name/surname"}]},"a"]`))
	}},
	{"CalDAV: events of a month", []string{"normal", "busy", "heavy", "largest"}, 8, func(l *loaded, who string, id, _ int64) error {
		return must(l.do("REPORT", calendar(id), who, `<c:calendar-query xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns="DAV:"><prop><getetag/></prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range start="20260301T000000Z" end="20260401T000000Z"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`, "1"))
	}},
	{"CalDAV: list of all events", []string{"normal", "busy", "largest"}, 4, func(l *loaded, who string, id, _ int64) error {
		return must(l.do("PROPFIND", calendar(id), who, `<propfind xmlns="DAV:"><prop><getetag/></prop></propfind>`, "1"))
	}},
	{"CalDAV: free and busy times of a month", []string{"normal", "busy", "heavy", "largest"}, 8, func(l *loaded, who string, id, _ int64) error {
		return must(l.do("REPORT", calendar(id), who, `<c:free-busy-query xmlns:c="urn:ietf:params:xml:ns:caldav"><c:time-range start="20260301T000000Z" end="20260401T000000Z"/></c:free-busy-query>`, "1"))
	}},
	{"CalDAV: new event", []string{"normal", "busy", "heavy", "largest"}, 8, func(l *loaded, who string, id, _ int64) error {
		n := number.Add(1)
		uid := fmt.Sprintf("load-%d-%d", time.Now().UnixNano(), n)

		return must(l.do("PUT", calendar(id)+uid+".ics", who, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:"+uid+"\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260605T090000Z\r\nDTEND:20260605T100000Z\r\nSUMMARY:Load\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n", "0"))
	}},
}

func TestLoad(t *testing.T) {
	share(t)

	l := serve(t, fill(t))

	period := 5 * time.Second
	if d, err := time.ParseDuration(os.Getenv("LOAD_PERIOD")); err == nil {
		period = d
	}

	only := os.Getenv("LOAD_ONLY")

	l.alerts()

	fmt.Printf("%-42s %-8s %8s %10s %9s %9s\n", "what", "account", "at once", "per second", "median", "95 %")

	for _, s := range scenarios {
		if !strings.Contains(s.name, only) {
			continue
		}

		for _, c := range classes {
			if slices.Contains(s.classes, c.name) {
				l.measure(s, c, period)
			}
		}
	}
}

// alerts measures how fast the alerts of all people are calculated again, as
// after a start, and then ends that, so that it does not disturb the rest.
func (l *loaded) alerts() {
	left := func() (n int) {
		if err := l.db.QueryRow(l.Context(), `SELECT count(*) FROM clocks WHERE stale`).Scan(&n); err != nil {
			l.Fatal(err)
		}

		return n
	}

	const period = 20 * time.Second

	// The server spreads the work. Here it has to do all that it can.
	if _, err := l.db.Exec(l.Context(), `UPDATE clocks SET due = now() WHERE stale`); err != nil {
		l.Fatal(err)
	}

	time.Sleep(period / 4)

	before := left()

	time.Sleep(period)
	fmt.Printf("alerts of %.0f people calculated per second, %d people in all\n", float64(before-left())/period.Seconds(), before)

	for range 3 {
		if _, err := l.db.Exec(l.Context(), `UPDATE clocks SET stale = false, due = NULL, lease = NULL`); err != nil {
			l.Fatal(err)
		}

		time.Sleep(time.Second)
	}
}

func (l *loaded) measure(s scenario, c class, period time.Duration) {
	var (
		mu    sync.Mutex
		times []time.Duration
		wait  sync.WaitGroup
	)

	begin := time.Now()

	for w := range s.workers {
		wait.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 2))

			for time.Since(begin) < period {
				who := subject(c, r.IntN(c.people))
				id, seq := l.id(who)
				at := time.Now()
				err := s.do(l, who, id, seq)
				took := time.Since(at)

				if err != nil {
					l.Errorf("%s: %s: %v", s.name, who, err)

					return
				}

				mu.Lock()

				times = append(times, took)
				mu.Unlock()
			}
		})
	}

	wait.Wait()

	if len(times) == 0 {
		return
	}

	slices.Sort(times)

	fmt.Printf("%-42s %-8s %8d %10.1f %9s %9s\n", s.name, c.name, s.workers, float64(len(times))/time.Since(begin).Seconds(), round(times[len(times)/2]), round(times[len(times)*95/100]))
}

func round(d time.Duration) string { return fmt.Sprintf("%.1f ms", float64(d.Microseconds())/1000) }
