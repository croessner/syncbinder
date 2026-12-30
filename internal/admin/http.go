// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package admin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/credfile"
	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

const (
	maxJSON = 1 << 20
	maxFile = 256 << 20
	maxZone = 64 << 20

	maxMail = 32 << 20

	pathMCP  = "/mcp"
	incoming = "POST /v1/tenants/{tenant}/messages"
)

// Key is a token that opens the administration.
type Key struct {
	name string
	sum  [sha256.Size]byte
	role string
}

// may reports whether a token is good for an operation.
func (k *Key) may(pattern string) bool {
	switch k.role {
	case config.RoleWrite:
		return true
	case config.RoleMail:
		return pattern == incoming
	default:
		return strings.HasPrefix(pattern, http.MethodGet+" ")
	}
}

// Keys reads the tokens of the configuration.
func Keys(tokens []config.Token) ([]Key, error) {
	var all []Key

	for _, t := range tokens {
		s, err := credfile.Secret(t.File, "management token "+t.Name)
		if err != nil {
			return nil, err
		}

		if len(s) < 24 {
			return nil, fmt.Errorf("management token %s: shorter than 24 characters", t.Name)
		}

		all = append(all, Key{t.Name, sha256.Sum256([]byte(s)), t.Role})
	}

	return all, nil
}

// call is one request to the API.
type call struct {
	*http.Request

	tenant, subject, id string
}

// flag reads a parameter that is true or false.
func (c *call) flag(name string) (bool, error) {
	switch c.URL.Query().Get(name) {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	}

	return false, wrong(name + " is true or false")
}

func (c *call) number(name string, standard int) (int, error) {
	v := c.URL.Query().Get(name)
	if v == "" {
		return standard, nil
	}

	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, wrong(name + " is not a number")
	}

	return n, nil
}

func (c *call) read(limit int64) ([]byte, error) {
	data, err := io.ReadAll(http.MaxBytesReader(nil, c.Body, limit))

	var large *http.MaxBytesError

	switch {
	case errors.As(err, &large):
		return nil, &problem{http.StatusRequestEntityTooLarge, "too_large", "the body is too large"}
	case err != nil:
		return nil, wrong("the body is incomplete")
	}

	return data, nil
}

func (c *call) json(v any) error { return c.jsonUpTo(maxJSON, v) }

func (c *call) jsonUpTo(limit int64, v any) error {
	data, err := c.read(limit)
	if err != nil {
		return err
	}

	if err := json.Unmarshal(data, v, json.RejectUnknownMembers(true)); err != nil {
		return wrong("the body is not the JSON that is expected: " + err.Error())
	}

	return nil
}

func (c *call) principal() string { return c.PathValue("principal") }

// download is an answer that is a file.
type download struct {
	name, mediaType string
	data            []byte
}

// made is an answer about something new.
type made struct{ v any }

type operation func(ctx context.Context, c *call) (any, error)

const (
	one   = "/v1/tenants/{tenant}/accounts/{subject}"
	piece = one + "/collections/{id}"
	share = piece + "/shares/{principal}"
	acts  = one + "/delegates/{principal}"
	links = one + "/links"
	link  = links + "/{id}"
	rooms = "/v1/tenants/{tenant}/rooms"
	room  = rooms + "/{address}"

	people = "/v1/tenants/{tenant}/people"
	rule   = people + "/{domain}"
)

// operations are the calls of the API by pattern.
func (a *Admin) operations() map[string]operation {
	all := a.sharingOperations()
	maps.Copy(all, map[string]operation{
		"GET /v1/status":     func(ctx context.Context, _ *call) (any, error) { return a.Status(ctx) },
		"GET /v1/time-zones": func(ctx context.Context, _ *call) (any, error) { return a.Zones(ctx) },
		"PUT /v1/time-zones/{version}": func(ctx context.Context, c *call) (any, error) {
			return nil, a.addZones(ctx, c)
		},
		"POST /v1/time-zones/{version}/activate": func(ctx context.Context, c *call) (any, error) {
			err := a.Service.Store.ActivateZones(ctx, c.id)
			if errors.Is(err, store.ErrNotFound) {
				err = missing("version")
			}

			return nil, err
		},
		"GET /v1/tenants": func(context.Context, *call) (any, error) { return a.ListTenants(), nil },
		"GET /v1/tenants/{tenant}/accounts": func(ctx context.Context, c *call) (any, error) {
			limit, err := c.number("limit", 100)
			if err != nil {
				return nil, err
			}

			return a.ListAccounts(ctx, c.tenant, c.URL.Query().Get("after"), limit)
		},
		"GET " + rooms: func(ctx context.Context, c *call) (any, error) { return a.ListRooms(ctx, c.tenant) },
		"PUT " + room: func(ctx context.Context, c *call) (any, error) {
			var n NewRoom
			if err := c.json(&n); err != nil {
				return nil, err
			}

			return a.PutRoom(ctx, c.tenant, c.PathValue("address"), n)
		},
		"DELETE " + room: func(ctx context.Context, c *call) (any, error) {
			return nil, a.DeleteRoom(ctx, c.tenant, c.PathValue("address"))
		},
		incoming: func(ctx context.Context, c *call) (any, error) {
			var m Message
			if err := c.jsonUpTo(maxMail, &m); err != nil {
				return nil, err
			}

			return a.Receive(ctx, c.tenant, m)
		},
		"GET " + one: func(ctx context.Context, c *call) (any, error) { return a.Account(ctx, c.tenant, c.subject) },
		"PUT " + one: func(ctx context.Context, c *call) (any, error) {
			var n NewAccount
			if err := c.json(&n); err != nil {
				return nil, err
			}

			return a.PutAccount(ctx, c.tenant, c.subject, n)
		},
		"DELETE " + one: func(ctx context.Context, c *call) (any, error) {
			return nil, a.DeleteAccount(ctx, c.tenant, c.subject)
		},
		"GET " + one + "/shares": func(ctx context.Context, c *call) (any, error) { return a.Sharing(ctx, c.tenant, c.subject) },
		"PUT " + share: func(ctx context.Context, c *call) (any, error) {
			var n NewShare
			if err := c.json(&n); err != nil {
				return nil, err
			}

			return nil, a.PutShare(ctx, c.tenant, c.subject, c.id, c.principal(), n)
		},
		"DELETE " + share: func(ctx context.Context, c *call) (any, error) {
			return nil, a.PutShare(ctx, c.tenant, c.subject, c.id, c.principal(), NewShare{})
		},
		"GET " + one + "/archive": func(ctx context.Context, c *call) (any, error) {
			data, err := a.Archive(ctx, c.tenant, c.subject)

			return &download{c.subject + ".zip", "application/zip", data}, err
		},
		"POST " + one + "/archive": func(ctx context.Context, c *call) (any, error) {
			replace, err := c.flag("replace")
			if err != nil {
				return nil, err
			}

			data, err := a.contents(c)
			if err != nil {
				return nil, err
			}

			return a.Restore(ctx, c.tenant, c.subject, data, replace)
		},
		"POST " + one + "/collections": func(ctx context.Context, c *call) (any, error) {
			var n NewCollection
			if err := c.json(&n); err != nil {
				return nil, err
			}

			v, err := a.AddCollection(ctx, c.tenant, c.subject, n)

			return made{v}, err
		},
		"PATCH " + piece: func(ctx context.Context, c *call) (any, error) {
			var n NewCollection
			if err := c.json(&n); err != nil {
				return nil, err
			}

			return a.PatchCollection(ctx, c.tenant, c.subject, c.id, n)
		},
		"DELETE " + piece: func(ctx context.Context, c *call) (any, error) {
			contents, err := c.flag("contents")
			if err != nil {
				return nil, err
			}

			return nil, a.DeleteCollection(ctx, c.tenant, c.subject, c.id, contents)
		},
		"GET " + piece + "/contents": func(ctx context.Context, c *call) (any, error) {
			text, mediaType, err := a.Export(ctx, c.tenant, c.subject, c.id)
			end := map[string]string{"text/calendar": ".ics", "text/vcard": ".vcf"}[mediaType]

			return &download{c.id + end, mediaType + "; charset=utf-8", []byte(text)}, err
		},
		"POST " + piece + "/contents": func(ctx context.Context, c *call) (any, error) {
			replace, err := c.flag("replace")
			if err != nil {
				return nil, err
			}

			data, err := a.contents(c)
			if err != nil {
				return nil, err
			}

			return a.Import(ctx, c.tenant, c.subject, c.id, string(data), replace)
		},
	})

	return all
}

// sharingOperations are about who else sees and does something in an account.
func (a *Admin) sharingOperations() map[string]operation {
	return map[string]operation{
		"PUT " + acts: func(ctx context.Context, c *call) (any, error) {
			var private *bool

			if c.URL.Query().Has("private") {
				v, err := c.flag("private")
				if err != nil {
					return nil, err
				}

				private = &v
			}

			return nil, a.PutDelegate(ctx, c.tenant, c.subject, c.principal(), private)
		},
		"DELETE " + acts: func(ctx context.Context, c *call) (any, error) {
			return nil, a.DeleteDelegate(ctx, c.tenant, c.subject, c.principal())
		},
		"GET " + people: func(ctx context.Context, c *call) (any, error) { return a.PeopleRules(ctx, c.tenant) },
		"PUT " + rule: func(ctx context.Context, c *call) (any, error) {
			var n NewPeopleRule
			if err := c.json(&n); err != nil {
				return nil, err
			}

			return a.PutPeopleRule(ctx, c.tenant, c.PathValue("domain"), n)
		},
		"DELETE " + rule: func(ctx context.Context, c *call) (any, error) {
			return nil, a.DeletePeopleRule(ctx, c.tenant, c.PathValue("domain"))
		},
		"GET " + links: func(ctx context.Context, c *call) (any, error) { return a.Links(ctx, c.tenant, c.subject) },
		"POST " + links: func(ctx context.Context, c *call) (any, error) {
			var n NewLink
			if err := c.json(&n); err != nil {
				return nil, err
			}

			v, err := a.AddLink(ctx, c.tenant, c.subject, n)

			return made{v}, err
		},
		"POST " + link + "/renew": func(ctx context.Context, c *call) (any, error) {
			v, err := a.RenewLink(ctx, c.tenant, c.subject, c.id)

			return made{v}, err
		},
		"DELETE " + link: func(ctx context.Context, c *call) (any, error) {
			return nil, a.DeleteLink(ctx, c.tenant, c.subject, c.id)
		},
	}
}

// contents reads what goes into an account.
func (a *Admin) contents(c *call) ([]byte, error) {
	t, err := a.tenant(c.tenant)
	if err != nil {
		return nil, err
	}

	return c.read(most(t))
}

// addZones stores a version of the rules that syncbinderctl packed.
func (a *Admin) addZones(ctx context.Context, c *call) error {
	data, err := c.read(maxZone)
	if err != nil {
		return err
	}

	z, err := caltime.Unpack(c.id, data)
	if err != nil {
		return wrong(err.Error())
	}

	return a.Service.Store.AddZones(ctx, z)
}

// Handler answers the API and, if mcp is set, the assistants.
func (a *Admin) Handler(keys []Key, mcp bool) http.Handler {
	mux := http.NewServeMux()

	for pattern, run := range a.operations() {
		mux.Handle(pattern, a.guard(keys, pattern, a.answer(pattern, run)))
	}

	if mcp {
		mux.Handle(pathMCP, a.guard(keys, "GET "+pathMCP, a.mcp()))
	}

	return mux
}

type callerKey struct{}

// guard lets only those in who have a token.
func (a *Admin) guard(keys []Key, pattern string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		sum := sha256.Sum256([]byte(strings.TrimSpace(token)))

		var who *Key

		for i := range keys {
			if subtle.ConstantTimeCompare(sum[:], keys[i].sum[:]) == 1 && strings.EqualFold(scheme, "Bearer") {
				who = &keys[i]
			}
		}

		peer, _ := netip.ParseAddrPort(r.RemoteAddr)

		switch {
		case who == nil:
			a.Log.Warn("administration refused", "client", peer.Addr().String())
			w.Header().Set("WWW-Authenticate", `Bearer realm="SyncBinder administration"`)
			tell(w, &problem{http.StatusUnauthorized, "unauthorized", "a valid token is needed"})
		case !who.may(pattern):
			tell(w, &problem{http.StatusForbidden, "forbidden", "the token is not good for this"})
		default:
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, who.name)))
		}
	})
}

func tell(w http.ResponseWriter, p *problem) { reply(w, p.Status, p) }

func reply(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		status, raw = http.StatusInternalServerError, []byte(`{"code":"internal","message":"the answer cannot be written"}`)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(raw, '\n'))
}

// explain turns an error into what the caller is told.
func (a *Admin) explain(err error) *problem {
	var (
		p *problem
		r *groupware.Refusal
	)

	switch {
	case errors.As(err, &p):
		return p
	case errors.Is(err, groupware.ErrHasContents):
		return &problem{http.StatusConflict, "not_empty", "the collection is not empty; contents=true deletes what is in it"}
	case errors.Is(err, groupware.ErrExists):
		return &problem{http.StatusConflict, "exists", "there is one already"}
	case errors.Is(err, groupware.ErrForbidden):
		return &problem{http.StatusForbidden, "forbidden", err.Error()}
	case errors.As(err, &r) && !errors.Is(err, groupware.ErrNotFound):
		return &problem{http.StatusBadRequest, "invalid", r.Error()}
	case errors.Is(err, davserver.ErrFile):
		return &problem{http.StatusBadRequest, "invalid", err.Error()}
	case errors.Is(err, store.ErrAttribute):
		return &problem{http.StatusConflict, "attribute", err.Error()}
	case errors.Is(err, store.ErrNotFound), errors.Is(err, groupware.ErrNotFound):
		return &problem{http.StatusNotFound, "not_found", "it is gone"}
	}

	a.Log.Error("administration failed", "error", err)

	return &problem{http.StatusServiceUnavailable, "unavailable", "the service cannot answer now"}
}

func (a *Admin) answer(pattern string, run operation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &call{r, r.PathValue("tenant"), r.PathValue("subject"), cmp.Or(r.PathValue("id"), r.PathValue("version"), r.PathValue("address"))}
		v, err := run(r.Context(), c)

		if r.Method != http.MethodGet {
			result := "ok"
			if err != nil {
				result = a.explain(err).Code
			}

			a.Log.Info("administration", "caller", r.Context().Value(callerKey{}), "operation", pattern, "tenant", c.tenant, "subject", c.subject, "id", c.id, "principal", c.principal(), "result", result)
		}

		if err != nil {
			tell(w, a.explain(err))

			return
		}

		switch v := v.(type) {
		case nil:
			w.WriteHeader(http.StatusNoContent)
		case made:
			reply(w, http.StatusCreated, v.v)
		case *download:
			w.Header().Set("Content-Type", v.mediaType)
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": url.PathEscape(v.name)}))
			_, _ = w.Write(v.data)
		default:
			reply(w, http.StatusOK, v)
		}
	})
}
