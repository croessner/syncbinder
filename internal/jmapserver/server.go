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
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/collate"
	"github.com/croessner/syncbinder/internal/feeds"
	"github.com/croessner/syncbinder/internal/gate"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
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
	language   = "en" // of all descriptions of errors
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
	// ProdID names the program in the files that it writes.
	ProdID string
	// Mail is where files of messages come from, nil without.
	Mail *MailStore
	// Tenant and Push are for messages to programs that do not run; Push is nil
	// without.
	Tenant *groupware.Tenant
	Push   *Push
	// Feeds reads calendars elsewhere. It is needed if the tenant has them.
	Feeds *feeds.Keeper
	Log   *slog.Logger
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
	push    *pusher // nil without
}

type userHandler func(http.ResponseWriter, *http.Request, *groupware.User)

// New returns the server.
func New(service *groupware.Service, o Options) *Server {
	s := &Server{Options: o, service: service, log: o.Log, mail: o.Mail, uploads: gate.New(1024, maxUploads, uploadWait)}
	s.events = &events{srv: s, each: map[int64]map[*listener]struct{}{}, streams: map[int64]map[chan struct{}]struct{}{}}

	if o.Push != nil {
		s.push = newPusher(s, o.Push)
	}

	return s
}

// ValidAccount reports whether an identifier can be the ID of an account
// (RFC 8620, section 1.2).
func ValidAccount(id string) bool { return groupware.ValidID(id) && id != "_public" }

// hosts are the accounts that others share with the user. One whose identifier
// cannot be the ID of an account is there for CalDAV and CardDAV only.
func (s *Server) hosts(ctx context.Context, u *groupware.User) ([]*groupware.Host, error) {
	all, err := s.service.Hosts(ctx, u)

	return slices.DeleteFunc(all, func(h *groupware.Host) bool { return !ValidAccount(h.Subject) }), err
}

// Changed tells the programs that an account changed.
func (s *Server) Changed(account int64) {
	s.events.wake(account)
	s.push.changed(account)
}

// ChangedAll tells the programs that anything may have changed.
func (s *Server) ChangedAll() {
	s.events.wakeAll()
	s.push.changed(0)
}

// Rung tells the programs of a person of an alert.
func (s *Server) Rung(account int64, alert string) {
	s.events.ring(account, alert)

	if s.push != nil {
		s.push.look()
	}
}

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

// route finds what answers a path, and sets its parts. A program that reads the
// session of the mail store may ask here by the same paths, which end with a
// slash there.
func (s *Server) route(r *http.Request) (method string, _ userHandler) {
	switch path := r.URL.Path; {
	case is(path, pathWellKnown) || is(path, pathSession):
		return http.MethodGet, s.session
	case is(path, pathAPI):
		return http.MethodPost, s.api
	case IsStream(path):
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

func is(path, wanted string) bool { return strings.TrimSuffix(path, "/") == wanted }

// IsStream reports whether a path is that of the event streams.
func IsStream(path string) bool { return is(path, pathEvents) }

func fail(w http.ResponseWriter, p *problem) {
	if p.Type == "" {
		p.Type = "about:blank"
	}

	raw, _ := json.Marshal(p)

	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Content-Language", language)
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
	w.Header().Set("Content-Language", language)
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

func (s *Server) describe(u *groupware.User, hosts []*groupware.Host, reach *groupware.Reach) session {
	l := u.Tenant.Limits
	base := s.PublicURL

	out := session{Capabilities: map[string]any{capCore: map[string]any{
		"maxSizeUpload": l.FileBytes, "maxConcurrentUpload": maxUploads, "maxSizeRequest": maxRequestBytes, "maxConcurrentRequests": s.Requests,
		"maxCallsInRequest": maxCalls, "maxObjectsInGet": maxObjectsInGet, "maxObjectsInSet": maxObjectsInSet, "collationAlgorithms": collate.Names(),
	}}}
	if s.push != nil {
		out.Capabilities[capJoined] = map[string]any{}
		out.Capabilities[capVAPID] = map[string]any{"applicationServerKey": s.push.Client.Signer.Public}
	}

	own := s.ownAccount(u, reach)
	out.Accounts, out.PrimaryAccounts = map[string]sessionAccount{u.Subject: own}, map[string]string{}

	for name := range own.Capabilities {
		if name != capOwner {
			out.Capabilities[name], out.PrimaryAccounts[name] = map[string]any{}, u.Subject
		}
	}

	for _, h := range hosts {
		// Without a subscription a client finds it by its principal only.
		if h.Subscribed {
			out.Accounts[h.Subject] = s.hostAccount(u, h)
		}
	}

	out.Username, out.APIURL = u.Name, base+pathAPI
	out.UploadURL, out.DownloadURL = base+pathUpload+"{accountId}/", base+pathDownload+"{accountId}/{blobId}/{name}?accept={type}"
	out.EventSourceURL = base + pathEvents + "?types={types}&closeafter={closeafter}&ping={ping}"
	out.State = short(string(asDeterministic(out)))

	return out
}

// ownAccount describes the account of a user to them.
func (s *Server) ownAccount(u *groupware.User, reach *groupware.Reach) sessionAccount {
	all := capabilitiesFor(u, true)
	all[capPrincipals] = map[string]any{"currentUserPrincipalId": orNull(groupware.IDOf(store.PersonPrefix + u.Subject))}

	if u.Calendars {
		all[capAvailability] = map[string]any{"maxAvailabilityDuration": longest(u)}
	}

	if may(u, capInvitations) {
		all[capInvitations] = map[string]any{}
	}

	sharing := map[string]any{"mayShare": reach.Sharing, "domains": nil}
	if all[capSharing] = sharing; reach.Domains != nil {
		sharing["domains"] = reach.Domains
	}

	// Who has a delegate can end that even if the rules allow no new ones.
	if may(u, capDelegates) {
		most := 0
		if reach.Delegates {
			most = groupware.MaxShares
		}

		all[capDelegates] = map[string]any{"maxDelegates": most}
	}

	if may(u, capLinks) {
		all[capLinks] = map[string]any{"maxLinksPerCalendar": groupware.MaxLinks}
	}

	if may(u, capFeeds) {
		all[capFeeds] = map[string]any{"maxSubscriptions": s.Feeds.Most}
	}

	owned(all, u, store.PersonPrefix+u.Subject)

	return sessionAccount{Name: u.Name, IsPersonal: true, Capabilities: all}
}

// hostAccount describes the account of somebody else.
func (s *Server) hostAccount(u *groupware.User, h *groupware.Host) sessionAccount {
	there := *u
	there.Calendars, there.Tasks, there.Contacts = h.Calendars, h.TaskLists, h.Contacts
	all := capabilitiesFor(&there, h.Delegate)

	if h.Kind == store.Subscribed { // it belongs to nobody, not even to a room
		if may(u, capFeeds) {
			all[capFeeds] = map[string]any{"subscriptionId": h.Subject}
		}
	} else {
		owned(all, u, h.PrincipalID())
	}

	return sessionAccount{Name: h.Name, Capabilities: all}
}

func owned(all map[string]any, u *groupware.User, principal string) {
	if id := groupware.IDOf(principal); id != "" {
		all[capOwner] = map[string]any{"accountIdForPrincipal": u.Subject, "principalId": id}
	}
}

func orNull(s string) any {
	if s == "" {
		return nil
	}

	return s
}

func longest(u *groupware.User) string {
	return caltime.Duration{Days: int(u.Tenant.Limits.SearchedDuration / (24 * time.Hour))}.String()
}

func capabilitiesFor(u *groupware.User, mayCreate bool) map[string]any {
	l, all := u.Tenant.Limits, map[string]any{}

	if u.Calendars {
		var most any
		if l.Participants > 0 {
			most = l.Participants
		}

		all[capCalendars] = map[string]any{
			"maxCalendarsPerEvent": l.CollectionsEach, "minDateTime": utc(caltime.Min.In(time.UTC)), "maxDateTime": utc(caltime.Max.In(time.UTC)),
			"maxExpandedQueryDuration": longest(u),
			"maxParticipantsPerEvent":  most, "mayCreateCalendar": mayCreate,
		}
		all[capParse], all[capPrivate] = map[string]any{}, map[string]any{}
	}

	if u.Contacts {
		all[capContacts] = map[string]any{"maxAddressBooksPerCard": l.CollectionsEach, "mayCreateAddressBook": mayCreate}
	}

	if may(u, capTasks) {
		all[capTasks] = map[string]any{
			"maxTaskListsPerTask": l.CollectionsEach, "minDateTime": utc(caltime.Min.In(time.UTC)), "maxDateTime": utc(caltime.Max.In(time.UTC)),
			"maxExpandedQueryDuration": longest(u), "mayCreateTaskList": mayCreate,
		}
	}

	if may(u, capFiles) {
		all[capFiles] = map[string]any{}
	}

	return all
}

func (s *Server) session(w http.ResponseWriter, r *http.Request, u *groupware.User) {
	hosts, err := s.hosts(r.Context(), u)
	if err != nil {
		s.failed(w, u, err)

		return
	}

	reach, err := s.service.Reach(r.Context(), u)
	if err != nil {
		s.failed(w, u, err)

		return
	}

	s.answer(w, http.StatusOK, s.describe(u, hosts, reach))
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

	req, bad := parseRequest(body, u.Tenant)
	if bad != nil {
		fail(w, bad)

		return
	}

	t := &turn{login: u, user: u, srv: s, r: r, using: req.Using, created: map[string]string{}}
	for k, v := range req.CreatedIDs {
		t.created[k] = v
	}

	ctx, cancel := context.WithTimeout(r.Context(), groupware.RequestTime)
	defer cancel()

	reach, err := s.service.Reach(ctx, u)
	if err != nil {
		s.failed(w, u, err)

		return
	}

	t.run(ctx, req.MethodCalls)

	hosts, err := s.hosts(ctx, u)
	if err != nil {
		s.log.Warn("shared accounts not read", "account", u.Name, "error", err)

		hosts = t.hosts // the answer has to say what was done
	}

	out := response{MethodResponses: t.done, SessionState: s.describe(u, hosts, reach).State}
	if out.MethodResponses == nil {
		out.MethodResponses = []invocation{}
	}

	if req.CreatedIDs != nil {
		out.CreatedIDs = t.created
	}

	s.answer(w, http.StatusOK, out)
}
