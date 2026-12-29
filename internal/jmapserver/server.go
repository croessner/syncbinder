// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/collate"
	"github.com/croessner/syncbinder/internal/gate"
	"github.com/croessner/syncbinder/internal/groupware"
)

// The resources of the server.
const (
	pathWellKnown = "/.well-known/jmap"
	pathSession   = "/jmap/session"
	pathAPI       = "/jmap/api"
	pathEvents    = "/jmap/eventsource"
	pathUpload    = "/jmap/upload/"
	pathDownload  = "/jmap/download/"

	jsonType   = "application/json"
	uploadWait = 5 * time.Second
)

// Handles reports whether the server answers a path.
func Handles(path string) bool { return path == pathWellKnown || strings.HasPrefix(path, "/jmap/") }

// Options are the settings of a server.
type Options struct {
	// PublicURL is where clients reach the server, without a slash at the end.
	PublicURL string
	// Requests is how many requests one person may have in work. The caller
	// makes sure of it.
	Requests int
	// Streams is how many event streams may be open, StreamsEach how many of
	// one account.
	Streams, StreamsEach int
	// Mail is where files of messages come from, nil without.
	Mail *MailStore
	Log  *slog.Logger
	// Count is told the result of every method call; it may be nil.
	Count func(method, result string)
}

// Server answers JMAP for one tenant.
type Server struct {
	Options

	service *groupware.Service
	log     *slog.Logger
	mail    *MailStore
	uploads *gate.Gate
	events  *events
}

type userHandler func(http.ResponseWriter, *http.Request, *groupware.User)

// New returns the server.
func New(service *groupware.Service, o Options) *Server {
	s := &Server{Options: o, service: service, log: o.Log, mail: o.Mail, uploads: gate.New(1024, maxUploads, uploadWait)}
	s.events = &events{srv: s, streams: map[int64]map[chan struct{}]struct{}{}}

	return s
}

// ValidAccount reports whether an identifier can be the ID of an account
// (RFC 8620, section 1.2).
func ValidAccount(id string) bool { return validID.MatchString(id) && id != "_public" }

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)

// Changed tells the event streams that an account changed.
func (s *Server) Changed(account int64) { s.events.wake(account) }

// ChangedAll tells the event streams that anything may have changed.
func (s *Server) ChangedAll() { s.events.wakeAll() }

// OpenStreams is the number of open event streams.
func (s *Server) OpenStreams() int { return s.events.open() }

// Serve answers a request of a user who is logged in.
func (s *Server) Serve(w http.ResponseWriter, r *http.Request, u *groupware.User) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if !ValidAccount(u.Subject) {
		s.log.Warn("the identifier of a user cannot be an account ID of JMAP", "account", u.Name)
		fail(w, &problem{Status: http.StatusForbidden, Detail: "this account cannot use JMAP"})

		return
	}

	method, next := s.route(r)

	switch {
	case next == nil:
		fail(w, &problem{Status: http.StatusNotFound})
	case r.Method != method && (method != http.MethodGet || r.Method != http.MethodHead):
		w.Header().Set("Allow", method)
		fail(w, &problem{Status: http.StatusMethodNotAllowed})
	default:
		next(w, r, u)
	}
}

// route finds what answers a path, and sets its parts.
func (s *Server) route(r *http.Request) (method string, _ userHandler) {
	switch path := r.URL.Path; {
	case path == pathWellKnown || path == pathSession:
		return http.MethodGet, s.session
	case path == pathAPI:
		return http.MethodPost, s.api
	case path == pathEvents:
		return http.MethodGet, s.events.serve
	case strings.HasPrefix(path, pathUpload):
		r.SetPathValue("account", strings.TrimSuffix(path[len(pathUpload):], "/"))

		return http.MethodPost, s.upload
	case strings.HasPrefix(path, pathDownload):
		parts := strings.SplitN(path[len(pathDownload):], "/", 3)
		if len(parts) != 3 {
			return "", nil
		}

		for i, name := range []string{"account", "blob", "name"} {
			r.SetPathValue(name, parts[i])
		}

		return http.MethodGet, s.download
	}

	return "", nil
}

func fail(w http.ResponseWriter, p *problem) {
	if p.Type == "" {
		p.Type = "about:blank"
	}

	raw, _ := json.Marshal(p)

	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_, _ = w.Write(raw)
}

func unavailableNow(w http.ResponseWriter, detail string) {
	w.Header().Set("Retry-After", "10")
	fail(w, &problem{Status: http.StatusServiceUnavailable, Detail: detail})
}

func (s *Server) answer(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		s.log.Error("answer not built", "protocol", "jmap", "error", err)
		fail(w, &problem{Status: http.StatusInternalServerError})

		return
	}

	w.Header().Set("Content-Type", jsonType)
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// session is the Session object (RFC 8620, section 2).
type session struct {
	Capabilities    map[string]any            `json:"capabilities"`
	Accounts        map[string]sessionAccount `json:"accounts"`
	PrimaryAccounts map[string]string         `json:"primaryAccounts"`
	Username        string                    `json:"username"`
	APIURL          string                    `json:"apiUrl"`
	DownloadURL     string                    `json:"downloadUrl"`
	UploadURL       string                    `json:"uploadUrl"`
	EventSourceURL  string                    `json:"eventSourceUrl"`
	State           string                    `json:"state"`
}

type sessionAccount struct {
	Name         string         `json:"name"`
	IsPersonal   bool           `json:"isPersonal"`
	IsReadOnly   bool           `json:"isReadOnly"`
	Capabilities map[string]any `json:"accountCapabilities"`
}

func (s *Server) describe(u *groupware.User) session {
	l := u.Tenant.Limits
	base := s.PublicURL

	capabilities := map[string]any{capCore: map[string]any{
		"maxSizeUpload": l.FileBytes, "maxConcurrentUpload": maxUploads, "maxSizeRequest": maxRequestBytes, "maxConcurrentRequests": s.Requests,
		"maxCallsInRequest": maxCalls, "maxObjectsInGet": maxObjectsInGet, "maxObjectsInSet": maxObjectsInSet, "collationAlgorithms": collate.Names(),
	}}
	account, primary := map[string]any{}, map[string]string{}

	add := func(name string, details map[string]any) {
		capabilities[name], account[name], primary[name] = map[string]any{}, details, u.Subject
	}

	if u.Calendars {
		var most any
		if l.Participants > 0 {
			most = l.Participants
		}

		add(capCalendars, map[string]any{
			"maxCalendarsPerEvent": l.CollectionsEach, "minDateTime": utc(caltime.Min.In(time.UTC)), "maxDateTime": utc(caltime.Max.In(time.UTC)),
			"maxExpandedQueryDuration": caltime.Duration{Days: int(l.SearchedDuration / (24 * time.Hour))}.String(),
			"maxParticipantsPerEvent":  most, "mayCreateCalendar": true,
		})
		add(capParse, map[string]any{})
	}

	if u.Contacts {
		add(capContacts, map[string]any{"maxAddressBooksPerCard": l.CollectionsEach, "mayCreateAddressBook": true})
	}

	out := session{
		Capabilities: capabilities, Accounts: map[string]sessionAccount{u.Subject: {Name: u.Name, IsPersonal: true, Capabilities: account}},
		PrimaryAccounts: primary, Username: u.Name,
		APIURL: base + pathAPI, UploadURL: base + pathUpload + "{accountId}/", DownloadURL: base + pathDownload + "{accountId}/{blobId}/{name}?accept={type}",
		EventSourceURL: base + pathEvents + "?types={types}&closeafter={closeafter}&ping={ping}",
	}
	out.State = short(string(asDeterministic(out)))

	return out
}

func (s *Server) session(w http.ResponseWriter, _ *http.Request, u *groupware.User) {
	s.answer(w, http.StatusOK, s.describe(u))
}

// api answers a Request object.
func (s *Server) api(w http.ResponseWriter, r *http.Request, u *groupware.User) {
	if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != jsonType {
		fail(w, &problem{Type: problemNotJSON, Status: http.StatusBadRequest, Detail: "the content type is not application/json"})

		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))

	var large *http.MaxBytesError

	switch {
	case errors.As(err, &large):
		fail(w, &problem{Type: problemLimit, Status: http.StatusBadRequest, Limit: "maxSizeRequest"})

		return
	case err != nil:
		fail(w, &problem{Status: http.StatusBadRequest, Detail: "the request is incomplete"})

		return
	}

	req, bad := parseRequest(body)
	if bad != nil {
		fail(w, bad)

		return
	}

	t := &turn{user: u, srv: s, r: r, using: req.Using, created: map[string]string{}}
	for k, v := range req.CreatedIDs {
		t.created[k] = v
	}

	ctx, cancel := context.WithTimeout(r.Context(), groupware.RequestTime)
	defer cancel()

	t.run(ctx, req.MethodCalls)

	out := response{MethodResponses: t.done, SessionState: s.describe(u).State}
	if out.MethodResponses == nil {
		out.MethodResponses = []invocation{}
	}

	if req.CreatedIDs != nil {
		out.CreatedIDs = t.created
	}

	s.answer(w, http.StatusOK, out)
}
