// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"errors"
	"net/http"

	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/icalconv"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/vcardconv"
)

// conditions are the preconditions that errors stand for. An empty namespace is
// that of the protocol.
var conditions = []struct {
	err         error
	status      int
	space, name string
}{
	{groupware.ErrOtherContents, http.StatusForbidden, davxml.SyncBinder, "same-uid-elsewhere"},
	{groupware.ErrTooLarge, http.StatusForbidden, "", "max-resource-size"},
	{groupware.ErrOverQuota, http.StatusInsufficientStorage, davxml.DAV, "quota-not-exceeded"},
	{groupware.ErrTooMany, http.StatusForbidden, davxml.SyncBinder, "too-many"},
	{groupware.ErrForbidden, http.StatusForbidden, davxml.DAV, "need-privileges"},
	{groupware.ErrCalculate, http.StatusForbidden, davxml.DAV, "number-of-matches-within-limits"},
	{icalconv.ErrResource, http.StatusForbidden, "", "valid-calendar-object-resource"},
	{icalconv.ErrComponent, http.StatusForbidden, "", "supported-calendar-component"},
	{icalconv.ErrScale, http.StatusForbidden, "", "supported-rscale"},
	{icalconv.ErrInvalid, http.StatusForbidden, "", "valid-calendar-data"},
	{vcardconv.ErrVersion, http.StatusForbidden, "", "supported-address-data"},
	{vcardconv.ErrResource, http.StatusForbidden, "", "valid-address-data"},
	{vcardconv.ErrInvalid, http.StatusForbidden, "", "valid-address-data"},
}

// explain finds the answer for an error.
func (q *request) explain(err error) *failure {
	var (
		f    *failure
		r    *groupware.Refusal
		zone *icalconv.ZoneError
	)

	if errors.As(err, &f) {
		return f
	}

	if errors.As(err, &zone) {
		return condition(http.StatusForbidden, davxml.New(davxml.SyncBinder, "known-time-zone"), err.Error())
	}

	if errors.As(err, &r) && errors.Is(r.Kind, groupware.ErrExists) && r.Entry != nil {
		c, _ := q.collectionName(r.Entry.Collection)
		at := davxml.Href(q.href(address{atObject, q.person.Account, c, r.Entry.Name}))

		return condition(http.StatusForbidden, davxml.New(q.space, "no-uid-conflict", at), "the collection has an object with this UID already")
	}

	for _, c := range conditions {
		if errors.Is(err, c.err) {
			space := c.space
			if space == "" {
				space = q.space
			}

			return condition(c.status, davxml.New(space, c.name), err.Error())
		}
	}

	switch {
	case errors.Is(err, groupware.ErrInvalid):
		return condition(http.StatusForbidden, q.valid(), err.Error())
	case errors.Is(err, groupware.ErrPrecondition):
		return refuse(http.StatusPreconditionFailed, err.Error())
	case errors.Is(err, store.ErrNotFound), errors.Is(err, groupware.ErrNotFound):
		return refuse(http.StatusNotFound, "there is nothing at this address")
	case errors.Is(err, groupware.ErrExists):
		return refuse(http.StatusMethodNotAllowed, "exists already")
	case errors.Is(err, store.ErrDatabase):
		return refuse(http.StatusServiceUnavailable, "the service cannot answer now")
	}

	return refuse(http.StatusInternalServerError, "")
}

// collectionName returns the name of a collection of the user.
func (q *request) collectionName(id string) (name string, err error) {
	err = q.read(func(r *groupware.Reader) error {
		all, err := r.Collections(q.ctx, q.collection)

		for _, c := range all {
			if c.ID == id {
				name = homeName(r, c)
			}
		}

		return err
	})

	return name, err
}
