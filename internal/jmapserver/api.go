// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package jmapserver answers JMAP (RFC 8620) for calendars
// (draft-ietf-jmap-calendars) and contacts (RFC 9610).
package jmapserver

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsschema"
)

// The capabilities.
const (
	capCore      = "urn:ietf:params:jmap:core"
	capCalendars = "urn:ietf:params:jmap:calendars"
	capParse     = "urn:ietf:params:jmap:calendars:parse"
	capContacts  = "urn:ietf:params:jmap:contacts"
	capTasks     = "urn:ietf:params:jmap:tasks"
	capMail      = "urn:ietf:params:jmap:mail" // of the mail store

	capPrincipals   = "urn:ietf:params:jmap:principals"
	capOwner        = "urn:ietf:params:jmap:principals:owner" // of an account only
	capAvailability = "urn:ietf:params:jmap:principals:availability"

	// capJoined is an extension for who joins several servers to one: with it a
	// new push subscription may bring its ID, so that it has the same everywhere.
	capJoined = "https://nauthilus.org/ns/jmap/joined-subscriptions"

	// capInvitations is an extension: whether invitations that arrive by mail are
	// entered.
	capInvitations = "https://syncbinder.de/jmap/invitation-settings"

	// capSharing is an extension: whether a person can share, and with the people
	// of which domains.
	capSharing = "https://syncbinder.de/jmap/sharing"
	// capDelegates is an extension: who acts for a person.
	capDelegates = "https://syncbinder.de/jmap/delegates"

	// capPrivate is an extension: the owner of a calendar can let others see what
	// stands in private events, and only a request that names it gets that.
	capPrivate = "https://syncbinder.de/jmap/private-events"

	// capLinks is an extension: addresses under which people without an account
	// read a calendar.
	capLinks = "https://syncbinder.de/jmap/calendar-links"

	// capFeeds is an extension: calendars elsewhere that the server reads for a
	// person.
	capFeeds = "https://syncbinder.de/jmap/calendar-subscriptions"

	// capFiles is an extension: whole calendars and address books as files.
	capFiles = "https://syncbinder.de/jmap/files"
)

var capabilities = []string{capCore, capCalendars, capParse, capContacts, capTasks, capPrincipals, capAvailability, capVAPID, capJoined, capInvitations, capDelegates, capPrivate, capLinks, capFeeds, capSharing, capFiles}

// The limits of the core capability (RFC 8620 §2).
const (
	maxRequestBytes = 10 << 20
	maxCalls        = 32
	maxObjectsInGet = 1000
	maxObjectsInSet = 500
	maxUploads      = 4
	maxDepth        = 64
	// What the resolved references of one request and its responses may take. A
	// reference can name a result that itself came from references.
	maxResolvedBytes = 8 << 20
	maxResponseBytes = 64 << 20
)

// object is a JSON object whose members are decoded one by one.
type object map[string]jsontext.Value

// request is the Request object (RFC 8620 §3.3). Duplicate names and invalid
// UTF-8 are errors of the decoder (I-JSON, RFC 7493).
type request struct {
	Using       []string          `json:"using"`
	MethodCalls []invocation      `json:"methodCalls"`
	CreatedIDs  map[string]string `json:"createdIds,omitzero"`
}

// invocation is a method call or response (RFC 8620 §3.2).
type invocation struct {
	Name string
	Args jsontext.Value
	ID   string
}

var errInvocation = errors.New("an invocation is an array of a name, an object and an ID")

// UnmarshalJSON implements json.Unmarshaler.
func (i *invocation) UnmarshalJSON(b []byte) error {
	var parts []jsontext.Value
	if err := json.Unmarshal(b, &parts); err != nil || len(parts) != 3 || parts[1].Kind() != '{' || parts[0].Kind() != '"' || parts[2].Kind() != '"' {
		return errInvocation
	}

	i.Args = parts[1]

	return errors.Join(json.Unmarshal(parts[0], &i.Name), json.Unmarshal(parts[2], &i.ID))
}

// MarshalJSON implements json.Marshaler.
func (i invocation) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{i.Name, i.Args, i.ID})
}

// response is the Response object (RFC 8620 §3.4).
type response struct {
	MethodResponses []invocation      `json:"methodResponses"`
	CreatedIDs      map[string]string `json:"createdIds,omitzero"`
	SessionState    string            `json:"sessionState"`
}

// problem is a request-level error (RFC 8620 §3.6.1, RFC 7807).
type problem struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitzero"`
	Limit  string `json:"limit,omitzero"`
}

func (p *problem) Error() string { return p.Type + ": " + p.Detail }

const (
	problemUnknownCapability = "urn:ietf:params:jmap:error:unknownCapability"
	problemNotJSON           = "urn:ietf:params:jmap:error:notJSON"
	problemNotRequest        = "urn:ietf:params:jmap:error:notRequest"
	problemLimit             = "urn:ietf:params:jmap:error:limit"
)

// methodError is a method-level error (RFC 8620 §3.6.2).
type methodError struct {
	Type        string `json:"type"`
	Description string `json:"description,omitzero"`
}

func (e *methodError) Error() string { return e.Type + ": " + e.Description }

const (
	errServerUnavailable = "serverUnavailable"
	errServerFail        = "serverFail"
	errPartialFail       = "serverPartialFail"
	errUnknownMethod     = "unknownMethod"
	errInvalidArguments  = "invalidArguments"
	errInvalidReference  = "invalidResultReference"
	errAccountNotFound   = "accountNotFound"
	errRequestTooLarge   = "requestTooLarge"
	errStateMismatch     = "stateMismatch"
	errCannotCalculate   = "cannotCalculateChanges"
	errAnchorNotFound    = "anchorNotFound"
	errNotSupported      = "accountNotSupportedByMethod"
	errFromNotFound      = "fromAccountNotFound"
	errFromNotSupported  = "fromAccountNotSupportedByMethod"
	errTooManyChanges    = "tooManyChanges"
	errTooLongPeriod     = "expandDurationTooLarge"
	errOccurrences       = "cannotCalculateOccurrences"
	errUnsupportedFilter = "unsupportedFilter"
	errUnsupportedSort   = "unsupportedSort"
	errNotFound          = "notFound"
	errForbidden         = "forbidden"
	errTooLarge          = "tooLarge"
	errRateLimit         = "rateLimit"
)

func invalidArguments(format string, a ...any) *methodError {
	return &methodError{Type: errInvalidArguments, Description: fmt.Sprintf(format, a...)}
}

// parseRequest reads a Request object.
func parseRequest(body []byte, tenant *groupware.Tenant) (*request, *problem) {
	if !jsontext.Value(body).IsValid() || !isIJSON(body) {
		return nil, &problem{Type: problemNotJSON, Status: 400, Detail: "the body is not I-JSON"}
	}

	var r request
	if err := json.Unmarshal(body, &r); err != nil || r.Using == nil || r.MethodCalls == nil || !validIDs(r.CreatedIDs) {
		return nil, &problem{Type: problemNotRequest, Status: 400, Detail: "the body is not a Request object"}
	}

	if len(r.MethodCalls) > maxCalls {
		return nil, &problem{Type: problemLimit, Status: 400, Limit: "maxCallsInRequest", Detail: "at most " + strconv.Itoa(maxCalls) + " method calls"}
	}

	for _, u := range r.Using {
		if !slices.Contains(capabilities, u) || u == capTasks && !tenant.Tasks {
			return nil, &problem{Type: problemUnknownCapability, Status: 400, Detail: "the capability " + strconv.Quote(clip(u)) + " is not offered here"}
		}
	}

	return &r, nil
}

// clip bounds a client's text in a message.
func clip(s string) string {
	if len(s) > 100 {
		return strings.ToValidUTF8(s[:100], "")
	}

	return s
}

func validIDs(created map[string]string) bool {
	for name, id := range created {
		if !groupware.ValidID(name) || !groupware.ValidID(id) {
			return false
		}
	}

	return true
}

// isIJSON checks what the decoder does not: the nesting, and the characters
// that I-JSON forbids (RFC 7493, section 2.1).
func isIJSON(b []byte) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(b))

	for {
		token, err := dec.ReadToken()
		if err != nil {
			return true // the end
		}

		if dec.StackDepth() > maxDepth || token.Kind() == '"' && strings.ContainsFunc(token.String(), jsschema.NoCharacter) {
			return false
		}
	}
}

// reference is a ResultReference (RFC 8620 §3.7).
type reference struct {
	ResultOf *string `json:"resultOf"`
	Name     *string `json:"name"`
	Path     *string `json:"path"`
}

// resolve replaces every "#name" argument by the value it refers to.
func (t *turn) resolve(args object) *methodError {
	for k, v := range args {
		name, ok := strings.CutPrefix(k, "#")
		if !ok {
			continue
		}

		if _, both := args[name]; both {
			return invalidArguments("%s is given twice", clip(name))
		}

		var ref reference
		if err := json.Unmarshal(v, &ref); err != nil || ref.ResultOf == nil || ref.Name == nil || ref.Path == nil {
			return &methodError{Type: errInvalidReference}
		}

		i := slices.IndexFunc(t.done, func(d invocation) bool { return d.ID == *ref.ResultOf })
		if i < 0 || t.done[i].Name != *ref.Name {
			return &methodError{Type: errInvalidReference}
		}

		got, ok := pointer(t.done[i].Args, *ref.Path)
		if !ok {
			return &methodError{Type: errInvalidReference}
		}

		if t.resolved += len(got); t.resolved > maxResolvedBytes {
			return &methodError{Type: errRequestTooLarge, Description: "the references name too much"}
		}

		delete(args, k)
		args[name] = got
	}

	return nil
}

// pointer evaluates a JSON Pointer (RFC 6901) with the "*" of RFC 8620 §3.7,
// which maps the rest of the path over an array and flattens arrays.
func pointer(v jsontext.Value, path string) (jsontext.Value, bool) {
	if path == "" {
		return v, true
	}

	if path[0] != '/' {
		return nil, false
	}

	token, rest, more := strings.Cut(path[1:], "/")
	if more {
		rest = "/" + rest
	}

	token = strings.NewReplacer("~1", "/", "~0", "~").Replace(token)

	switch v.Kind() {
	case '{':
		var o object
		if json.Unmarshal(v, &o) != nil {
			return nil, false
		}

		next, ok := o[token]
		if !ok {
			return nil, false
		}

		return pointer(next, rest)
	case '[':
		var list []jsontext.Value
		if json.Unmarshal(v, &list) != nil {
			return nil, false
		}

		if token == "*" {
			return pointerAll(list, rest)
		}

		i, err := strconv.Atoi(token)
		if err != nil || i < 0 || i >= len(list) || strconv.Itoa(i) != token {
			return nil, false
		}

		return pointer(list[i], rest)
	}

	return nil, false
}

func pointerAll(list []jsontext.Value, rest string) (jsontext.Value, bool) {
	out := []jsontext.Value{}

	for _, e := range list {
		got, ok := pointer(e, rest)
		if !ok {
			return nil, false
		}

		if got.Kind() != '[' {
			out = append(out, got)

			continue
		}

		var inner []jsontext.Value
		if json.Unmarshal(got, &inner) != nil {
			return nil, false
		}

		out = append(out, inner...)
	}

	raw, err := json.Marshal(out)

	return raw, err == nil
}

// take decodes the named arguments into the values of want and refuses any
// other. A missing argument leaves its value as it is.
func (o object) take(want map[string]any) *methodError {
	for k, v := range o {
		dst, ok := want[k]
		if !ok {
			return invalidArguments("unknown argument %s", clip(k))
		}

		if !fits(v, dst) || json.Unmarshal(v, dst) != nil {
			return invalidArguments("%s has the wrong type", clip(k))
		}

		if slices.Contains(idArguments, k) && !holdsIDs(dst) {
			return invalidArguments("%s is no ID", clip(k))
		}
	}

	return nil
}

// idArguments are those of the type Id that cannot be a reference to something
// new.
var idArguments = []string{"id", "anchor", "upToId", "fromAccountId", "blobIds", "accountIds", "calendarEventIds", "taskIds", "objectAccountId"}

func holdsIDs(v any) bool {
	var ids []string

	switch v := v.(type) {
	case **string:
		if *v != nil {
			ids = []string{**v}
		}
	case *[]string:
		ids = *v
	case **[]string:
		if *v != nil {
			ids = **v
		}
	}

	return !slices.ContainsFunc(ids, func(id string) bool { return !groupware.ValidID(id) })
}

// maxInteger is the largest number that every program reads as it is meant
// (RFC 8620, section 1.3).
const maxInteger = 1<<53 - 1

// fits looks for what the decoder would let pass: null for a value that cannot
// be null, and numbers that are too large.
func fits(raw jsontext.Value, dst any) bool {
	switch raw.Kind() {
	case 'n':
		switch dst.(type) {
		case *bool, *int, *string:
			return false
		}
	case '0':
		n, err := strconv.ParseInt(string(raw), 10, 64)

		return err == nil && -maxInteger <= n && n <= maxInteger
	case '[':
		var all []jsontext.Value

		return json.Unmarshal(raw, &all) == nil && !slices.ContainsFunc(all, func(v jsontext.Value) bool { return v.Kind() == 'n' })
	}

	return true
}
