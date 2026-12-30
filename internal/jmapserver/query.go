// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/collate"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/texts"
)

// comparator is one step of the order (RFC 8620, section 5.5).
type comparator struct {
	property, collation string
	ascending           bool

	form func(string) string
}

// UnmarshalJSON implements json.Unmarshaler.
func (c *comparator) UnmarshalJSON(b []byte) error {
	c.ascending = true

	var o object
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}

	if err := o.take(map[string]any{"property": &c.property, "isAscending": &c.ascending, "collation": &c.collation}); err != nil {
		return err
	}

	if c.property == "" {
		return invalidArguments("a sort has no property")
	}

	return nil
}

// queryRequest has the arguments of a /query.
type queryRequest struct {
	position, offset int
	anchor           *string
	limit            *int
	total            bool
}

func readQuery(args object, more map[string]any) (*queryRequest, *methodError) {
	q := &queryRequest{}

	want := map[string]any{"position": &q.position, "anchor": &q.anchor, "anchorOffset": &q.offset, "limit": &q.limit, "calculateTotal": &q.total}
	for k, v := range more {
		want[k] = v
	}

	if err := args.take(want); err != nil {
		return nil, err
	}

	if q.limit != nil && *q.limit < 0 {
		return nil, invalidArguments("limit is not a number from 0 on")
	}

	return q, nil
}

type queryResponse struct {
	AccountID  string   `json:"accountId"`
	QueryState string   `json:"queryState"`
	CanChanges bool     `json:"canCalculateChanges"`
	Position   int      `json:"position"`
	IDs        []string `json:"ids"`
	Total      *int     `json:"total,omitzero"`
	Limit      *int     `json:"limit,omitzero"`
}

// maxQuery bounds the IDs of one answer.
const maxQuery = 10000

func (q *queryRequest) answer(t *turn, ids []string, state string) (any, *methodError) {
	at := q.position
	if at < 0 {
		at = max(at+len(ids), 0)
	}

	if q.anchor != nil {
		at = slices.Index(ids, *q.anchor)
		if at < 0 {
			return nil, &methodError{Type: errAnchorNotFound}
		}

		at = max(at+q.offset, 0)
	}

	out := &queryResponse{AccountID: t.account, QueryState: state, CanChanges: true, Position: at, IDs: []string{}}
	if q.total {
		out.Total = new(len(ids))
	}

	most := maxQuery
	if q.limit != nil && *q.limit < most {
		most = *q.limit
	} else if q.limit != nil && *q.limit > most || q.limit == nil && len(ids)-at > most {
		out.Limit = &most
	}

	if at < len(ids) {
		out.IDs = append(out.IDs, ids[at:min(at+most, len(ids))]...)
	} else {
		out.Position = min(at, len(ids))
	}

	return out, nil
}

// answerFixed is an answer whose changes nobody can calculate.
func (q *queryRequest) answerFixed(t *turn, ids []string, state string) (any, *methodError) {
	out, err := q.answer(t, ids, state)
	if a, ok := out.(*queryResponse); ok {
		a.CanChanges = false
	}

	return out, err
}

type queryChangesRequest struct {
	since string
	upTo  *string
	most  *int
	total bool
}

func readQueryChanges(args object, more map[string]any) (*queryChangesRequest, *methodError) {
	var (
		q     = &queryChangesRequest{}
		since *string
	)

	want := map[string]any{"sinceQueryState": &since, "maxChanges": &q.most, "upToId": &q.upTo, "calculateTotal": &q.total}
	for k, v := range more {
		want[k] = v
	}

	switch err := args.take(want); {
	case err != nil:
		return nil, err
	case since == nil:
		return nil, invalidArguments("sinceQueryState is missing")
	case q.most != nil && *q.most <= 0:
		return nil, invalidArguments("maxChanges is a number above 0")
	}

	q.since = *since

	return q, nil
}

type added struct {
	ID    string `json:"id"`
	Index int    `json:"index"`
}

type queryChangesResponse struct {
	AccountID string   `json:"accountId"`
	Old       string   `json:"oldQueryState"`
	New       string   `json:"newQueryState"`
	Total     *int     `json:"total,omitzero"`
	Removed   []string `json:"removed"`
	Added     []added  `json:"added"`
}

// answer tells what changed: all that is not as it was is taken out, and what
// of it is in the result now, comes in again.
func (q *queryChangesRequest) answer(t *turn, changed, ids []string, state string) (any, *methodError) {
	out := &queryChangesResponse{AccountID: t.account, Old: q.since, New: state, Removed: filled(changed), Added: []added{}}
	if q.total {
		out.Total = new(len(ids))
	}

	for i, id := range ids {
		if slices.Contains(changed, id) {
			out.Added = append(out.Added, added{id, i})
		}
	}

	if q.most != nil && len(out.Removed)+len(out.Added) > *q.most {
		return nil, &methodError{Type: errTooManyChanges}
	}

	return out, nil
}

// search is what is asked for, for both methods.
type search struct {
	*dataType

	Filter jsonFilter
	Sort   []*comparator
	Expand bool
	Zone   string

	filter *filter
	loc    *time.Location
}

func (s *search) args() map[string]any {
	want := map[string]any{"filter": &s.Filter, "sort": &s.Sort}
	if s.kind.Scheduled() {
		s.Zone = caltime.UTC
		want["expandRecurrences"], want["timeZone"] = &s.Expand, &s.Zone
	}

	return want
}

var sortable = map[store.Kind][]string{
	store.Event:   {"start", "uid", "id", "created", "updated"},
	store.Task:    {"id", "uid", "due", "start", "sortOrder", "priority", "progress", "percentComplete", "created", "updated"},
	store.Contact: {"created", "updated", "name/given", "name/surname", "name/surname2"},
}

// prepare checks the filter and the order.
func (s *search) prepare(r *groupware.Reader) error {
	for _, c := range s.Sort {
		if !slices.Contains(sortable[s.kind], c.property) {
			return &methodError{Type: errUnsupportedSort, Description: "cannot sort by " + clip(c.property)}
		}

		form, ok := collate.Form(cmp.Or(c.collation, collate.Unicode))
		if !ok {
			return &methodError{Type: errUnsupportedSort, Description: "unknown collation"}
		}

		c.form = form
	}

	var ok bool
	if s.loc, ok = r.Rules.Get(cmp.Or(s.Zone, caltime.UTC)); !ok {
		return invalidArguments("the time zone is not known")
	}

	var err error
	if s.filter, err = readFilter(s.Filter, s.kind, s.loc, 0); err != nil || !s.Expand {
		return err
	}

	f := s.filter

	switch {
	case f == nil || f.operator != "" || f.from.IsZero() || f.to.IsZero():
		return invalidArguments("expandRecurrences needs a condition with before and after")
	case f.to.Sub(f.from) > r.User.Tenant.Limits.SearchedDuration:
		return &methodError{Type: errTooLongPeriod}
	}

	return nil
}

// optional are what a task need not have.
var optional = []string{"due", "start", "priority", "percentComplete"}

// row is one result with the values it is ordered by.
type row struct {
	id   string
	keys []string
}

func (s *search) run(ctx context.Context, r *groupware.Reader) ([]string, error) {
	var rows []row

	if err := s.candidates(ctx, r, func(i *store.Item) error {
		found, err := s.rows(i, r)
		if errors.Is(err, groupware.ErrCalculate) {
			return nil // one object must not hide the others
		}

		if err != nil {
			return err
		}

		if rows = append(rows, found...); s.Expand && len(rows) > r.User.Tenant.Limits.Occurrences {
			return &methodError{Type: errOccurrences, Description: "too many occurrences"}
		}

		return nil
	}); err != nil {
		return nil, err
	}

	slices.SortFunc(rows, func(a, b row) int {
		for i, c := range s.Sort {
			// What a task does not have comes last in both directions.
			if missing := a.keys[i] == ""; missing != (b.keys[i] == "") && slices.Contains(optional, c.property) {
				if missing {
					return 1
				}

				return -1
			}

			n := strings.Compare(a.keys[i], b.keys[i])
			if !c.ascending {
				n = -n
			}

			if n != 0 {
				return n
			}
		}

		return strings.Compare(a.id, b.id)
	})

	ids := make([]string, len(rows))
	for i, one := range rows {
		ids[i] = one.id
	}

	return ids, nil
}

// candidates calls each with the items that the filter may accept.
func (s *search) candidates(ctx context.Context, r *groupware.Reader, each func(*store.Item) error) error {
	in := store.Range{}

	for _, f := range s.filter.needed() {
		if f.uid != nil {
			items, err := r.ItemsWith(ctx, s.kind, *f.uid)
			for _, i := range items {
				err = errors.Join(err, each(i))
			}

			return err
		}

		in.Words = append(in.Words, f.words...)

		if f.in != nil {
			in.Collections = []string{*f.in}
		}

		if !f.from.IsZero() || !f.to.IsZero() {
			in.From, in.To = f.from, f.to
		}
	}

	// Times without a zone lie elsewhere in the store.
	if !in.From.IsZero() {
		in.From = in.From.AddDate(0, 0, -2)
	}

	if !in.To.IsZero() {
		in.To = in.To.AddDate(0, 0, 2)
	}

	return r.Each(ctx, s.kind, in, each)
}

func (s *search) rows(i *store.Item, r *groupware.Reader) ([]row, error) {
	c := &candidate{Item: i}

	if s.kind.Scheduled() {
		var err error
		if c.series, err = jscal.Open(i.Data, r.Rules, s.loc); err != nil {
			return nil, err
		}
	}

	if !s.Expand || !c.series.Recurs() {
		ok, err := s.filter.accepts(c)
		if err != nil || !ok {
			return nil, err
		}

		o := jscal.Occurrence{Event: i.Data}
		if c.series != nil {
			if o.Start, o.End, err = c.series.Times(); err != nil {
				return nil, err
			}
		}

		return []row{{i.ID, s.keys(i.ID, o)}}, nil
	}

	var (
		rows []row
		most = r.User.Tenant.Limits.Occurrences
	)

	err := c.series.Each(s.filter.from, s.filter.to, func(o jscal.Occurrence) bool {
		if s.filter.touches(o) && s.filter.fits(c, []groupware.Object{o.Event}) {
			id := instanceID(i.ID, o.ID)
			rows = append(rows, row{id, s.keys(id, o)})
		}

		return len(rows) <= most
	})

	return rows, err
}

func (s *search) keys(id string, at jscal.Occurrence) []string {
	o := at.Event
	keys := make([]string, len(s.Sort))

	for i, c := range s.Sort {
		switch part, isName := strings.CutPrefix(c.property, "name/"); {
		case c.property == "id":
			keys[i] = id
		case c.property == "start" && o["start"] != nil:
			keys[i] = utc(at.Start)
		case c.property == "due" && o["due"] != nil:
			keys[i] = utc(at.End)
		case isName:
			keys[i] = c.form(strings.Join(texts.NameParts(o, part), " "))
		case c.property == "uid":
			keys[i] = c.form(jsobj.Text(o, c.property))
		case s.kind == store.Task && c.property != "created" && c.property != "updated":
			keys[i] = taskKey(o, c.property)
		default:
			keys[i] = jsobj.Text(o, c.property)
		}
	}

	return keys
}

// queryState also names the rules that occurrences are calculated by.
func (s *search) queryState(r *groupware.Reader) string {
	return stateOf(r.State(s.kind)) + s.suffix(r)
}

func (s *search) suffix(r *groupware.Reader) string {
	if s.kind.Scheduled() {
		return suffix(r) + "." + r.Rules.Version
	}

	return suffix(r)
}

func queryOf(d *dataType) method {
	return func(ctx context.Context, t *turn, args object) (any, *methodError) {
		s := &search{dataType: d}

		q, merr := readQuery(args, s.args())
		if merr != nil {
			return nil, merr
		}

		var out any

		merr = t.read(ctx, func(r *groupware.Reader) error {
			if err := s.prepare(r); err != nil {
				return err
			}

			ids, err := s.run(ctx, r)
			if err != nil {
				return err
			}

			var merr *methodError
			if out, merr = q.answer(t, ids, s.queryState(r)); merr != nil {
				return merr
			}

			return nil
		})

		return out, merr
	}
}

func queryChangesOf(d *dataType) method {
	return func(ctx context.Context, t *turn, args object) (any, *methodError) {
		s := &search{dataType: d}

		q, merr := readQueryChanges(args, s.args())
		if merr != nil {
			return nil, merr
		}

		var out any

		merr = t.read(ctx, func(r *groupware.Reader) error {
			if err := s.prepare(r); err != nil {
				return err
			}

			since, err := numberIn(q.since, s.suffix(r))
			if err != nil {
				return err
			}

			c, err := r.Since(ctx, d.kind, since, 0)
			if err != nil {
				return err
			}

			changed := slices.Concat(c.Created, c.Updated, c.Destroyed)
			if s.Expand && len(changed) > 0 {
				// Which occurrences there were before is not known.
				return &methodError{Type: errCannotCalculate}
			}

			ids, err := s.run(ctx, r)
			if err != nil {
				return err
			}

			var merr *methodError
			if out, merr = q.answer(t, changed, ids, s.queryState(r)); merr != nil {
				return merr
			}

			return nil
		})

		return out, merr
	}
}
