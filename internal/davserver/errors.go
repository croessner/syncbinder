// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"cmp"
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
		if f.cond.Is(davxml.DAV, "need-privileges") {
			return q.needs(f.text)
		}

		return f
	}

	if errors.Is(err, groupware.ErrForbidden) {
		return q.needs(err.Error())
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
			return condition(c.status, davxml.New(cmp.Or(c.space, q.space), c.name), err.Error())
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

// needs says which privilege is missing (RFC 3744, section 7.1.1).
func (q *request) needs(text string) *failure {
	at, privilege := q.at, "write-content"

	switch q.r.Method {
	case "PROPPATCH":
		privilege = "write-properties"
	case "MKCOL", "MKCALENDAR":
		at, privilege = address{level: atHome, account: at.account}, "bind"
	case http.MethodDelete, "MOVE":
		privilege = "unbind"

		if at.level == atObject {
			at.level, at.name = atCollection, ""
		}
	case "COPY":
		at, privilege = q.destination(), "bind"
		if at.level == atObject {
			at.level, at.name = atCollection, ""
		}
	case http.MethodPost, "ACL":
		privilege = "write-acl"
	}

	return condition(http.StatusForbidden, dav("need-privileges", dav("resource", davxml.Href(q.href(at)), dav("privilege", dav(privilege)))), text)
}

// collectionName returns the name of a collection of the user.
func (q *request) collectionName(id string) (name string, err error) {
	err = q.service.Read(q.ctx, q.user, func(r *groupware.Reader) error {
		all, err := q.collections(r)

		for _, c := range all {
			if c.ID == id {
				name = homeName(r, c)
			}
		}

		return err
	})

	return name, err
}
