// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/vcardconv"
)

const cardType = "text/vcard"

// contacts is the format of CardDAV.
type contacts struct{ prodID string }

func (f contacts) converter(ctx context.Context, r *groupware.Reader) *vcardconv.Converter {
	return &vcardconv.Converter{Zones: r.Rules, ProdID: f.prodID, Known: func(uid string) bool {
		all, err := r.ItemsWith(ctx, store.Contact, uid)

		return err == nil && len(all) > 0
	}}
}

func (f contacts) read(ctx context.Context, w *groupware.Writer, _ *store.Collection, text string) (string, func(here, elsewhere []*store.Item) ([]groupware.Incoming, error), error) {
	conv := f.converter(ctx, &w.Reader)

	sent, version, err := conv.Read(text)
	if err != nil {
		return "", nil, err
	}

	// shown is the card as the program can have seen it.
	shown := func(i *store.Item) (groupware.Object, error) {
		data, err := w.Embed(ctx, i.Data)
		if err != nil {
			return nil, err
		}

		o, _, err := conv.Read(seen(conv.Write(data, version), text))

		return o, err
	}

	return jsobj.Text(sent, "uid"), func(here, elsewhere []*store.Item) ([]groupware.Incoming, error) {
		if len(here) > 0 {
			i := here[0]

			before, err := shown(i)
			if err != nil {
				return nil, err
			}

			n, err := merge(i.Data, before, sent)

			return []groupware.Incoming{{Data: n, Item: i}}, err
		}

		if len(elsewhere) > 0 {
			i := elsewhere[0]

			before, err := shown(i)
			if err != nil {
				return nil, err
			}

			if !same(before, sent) {
				return nil, groupware.ErrOtherContents
			}

			return []groupware.Incoming{{Data: i.Data, Item: i}}, nil
		}

		return []groupware.Incoming{{Data: sent}}, nil
	}, nil
}

// versionOf is the version of vCard that a request wants.
func versionOf(want *node) (vcardconv.Version, error) {
	version := vcardconv.V3

	if want != nil {
		if v, ok := want.Attr("version"); ok {
			version = vcardconv.Version(v)
		}

		if t, ok := want.Attr("content-type"); ok && t != cardType {
			version = ""
		}
	}

	if version != vcardconv.V3 && version != vcardconv.V4 {
		return "", condition(http.StatusForbidden, davxml.New(davxml.CardDAV, "supported-address-data"), "only versions 3.0 and 4.0 of vCard are possible")
	}

	return version, nil
}

func (f contacts) write(ctx context.Context, r *groupware.Reader, _ *store.Collection, items []*store.Item, want *node) (string, string, error) {
	version, err := versionOf(want)
	if err != nil {
		return "", "", err
	}

	if len(items) == 0 {
		return "", "", store.ErrNotFound
	}

	data, err := r.Embed(ctx, items[0].Data)
	if err != nil {
		return "", "", err
	}

	text := f.converter(ctx, r).Write(data, version)

	if want != nil {
		if wanted := want.All(davxml.CardDAV, "prop"); len(wanted) > 0 {
			all, err := contentline.Parse(text, contentline.DefaultLimits)
			if err != nil {
				return "", "", err
			}

			pick(all[0], wanted)
			text = all[0].String()
		}
	}

	return text, cardType + "; charset=utf-8; version=" + string(version), nil
}

func (f contacts) properties() map[davxml.Name]property { return contactProperties }

var contactProperties = map[davxml.Name]property{
	name(davxml.CardDAV, "addressbook-home-set"):    homeSet(davxml.CardDAV, "addressbook-home-set"),
	name(davxml.CardDAV, "addressbook-description"): only(at(atCollection), worded(name(davxml.CardDAV, "addressbook-description"), "description")),
	name(davxml.CardDAV, "supported-address-data"): only(at(atCollection), fixed(func(*request, *resource) *node {
		one := func(version string) *node {
			return davxml.New(davxml.CardDAV, "address-data-type").With("content-type", cardType).With("version", version)
		}

		return davxml.New(davxml.CardDAV, "supported-address-data", one("3.0"), one("4.0"))
	})),
	name(davxml.CardDAV, "supported-collation-set"): only(at(atCollection, atObject), fixed(func(*request, *resource) *node { return collationSet(davxml.CardDAV) })),
	name(davxml.CardDAV, "max-resource-size"):       only(at(atCollection), text(davxml.CardDAV, "max-resource-size", maxResource)),
}

func maxResource(q *request, _ *resource) string { return strconv.FormatInt(q.most(), 10) }

// most is how many bytes the text of an object may have. Files in the text take
// a third more room than their contents. What it becomes is bounded as well.
func (q *request) most() int64 {
	return int64(2*q.user.Tenant.Limits.ItemBytes + q.user.Tenant.Limits.FileBytes*3/2)
}

func (f contacts) report(ctx context.Context, q *request, name string) error {
	if name == "addressbook-multiget" {
		return q.multiget()
	}

	filter := q.body.Get(davxml.CardDAV, "filter")
	if filter == nil {
		return refuse(http.StatusBadRequest, "the filter is missing")
	}

	if err := checkFilter(filter); err != nil {
		return err
	}

	version, err := versionOf(q.body.Get(davxml.DAV, "prop").Get(davxml.CardDAV, "address-data"))
	if err != nil {
		return err
	}

	var out *node

	if err := q.read(func(r *groupware.Reader) error {
		in, all, err := q.candidates(r)
		if err != nil {
			return err
		}

		all, err = q.within(r, in.c, all, store.Range{})
		if err != nil {
			return err
		}

		var (
			conv  = f.converter(ctx, r)
			files = names(filter, "PHOTO", "LOGO", "SOUND", "KEY", "ATTACH")
		)

		out, err = q.answerQuery(all, limit(q.body.Get(davxml.CardDAV, "limit").Get(davxml.CardDAV, "nresults"), math.MaxInt), func(s *resource) (bool, error) {
			if len(filter.Children) == 0 {
				return true, nil
			}

			data := s.items[0].Data

			if files {
				if data, err = r.Embed(ctx, data); err != nil {
					return false, err
				}
			}

			cards, err := contentline.Parse(conv.Write(data, version), contentline.DefaultLimits)
			if err != nil {
				return false, err
			}

			return matchCard(filter, cards[0]), nil
		})

		return err
	}); err != nil {
		return err
	}

	q.xml(http.StatusMultiStatus, out)

	return nil
}

// names reports whether a filter is about one of the properties.
func names(filter *node, properties ...string) bool {
	for _, f := range filter.Children {
		n, _ := f.Attr("name")
		_, n = splitGroup(n)

		for _, p := range properties {
			if n == p {
				return true
			}
		}
	}

	return false
}

// tested combines the results of tests by the attribute test.
func tested(n *node, results []bool) bool {
	test, _ := n.Attr("test")
	all := test == "allof"

	for _, r := range results {
		if r != all {
			return r
		}
	}

	return all || len(results) == 0
}

func matchCard(filter *node, card *contentline.Component) bool {
	var results []bool

	for _, f := range filter.All(davxml.CardDAV, "prop-filter") {
		n, _ := f.Attr("name")
		found := named(card.Properties, n)

		if f.Get(davxml.CardDAV, "is-not-defined") != nil {
			results = append(results, len(found) == 0)

			continue
		}

		hit := false
		for _, p := range found {
			hit = hit || matchCardProperty(f, p)
		}

		results = append(results, hit)
	}

	return tested(filter, results)
}

func matchCardProperty(f *node, p *contentline.Property) bool {
	var results []bool

	for _, c := range f.Children {
		if c.Is(davxml.CardDAV, "text-match") {
			results = append(results, matchText(c, plainValue(p.Value)))
		} else {
			results = append(results, matchParam(c, p))
		}
	}

	return tested(f, results)
}

// plainValue is a value as people read it: the parts of a name follow each
// other with semicolons.
func plainValue(raw string) string {
	parts := contentline.Split(raw, ';')
	for i := range parts {
		parts[i] = contentline.Unescape(parts[i])
	}

	return strings.Join(parts, ";")
}
