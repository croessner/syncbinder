// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package admin

import (
	"context"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Sharing is what others may do in an account.
type Sharing struct {
	Shares    []Share     `json:"shares"`
	Delegates []Principal `json:"delegates"`
}

// Share is what a principal may do in a collection.
type Share struct {
	Collection string    `json:"collection"`
	Principal  Principal `json:"principal"`
	Rights     []string  `json:"rights"`
}

// Principal is a person, a group or everybody.
type Principal struct {
	ID   string `json:"id"` // person: and the subject, group: and the name, or everybody
	Name string `json:"name"`
}

// NewShare is what a share is set with.
type NewShare struct {
	Rights []string `json:"rights"`
}

// The two kinds of principals as the administration writes them.
var principalKinds = map[string]string{"person:": store.PersonPrefix, "group:": store.GroupPrefix}

// everybody is all users of the tenant.
const everybody = "everybody"

func showPrincipal(p store.Principal) Principal {
	if p.ID == store.Everybody {
		return Principal{everybody, p.Display}
	}

	id := p.ID

	for shown, stored := range principalKinds {
		if rest, ok := strings.CutPrefix(p.ID, stored); ok {
			id = shown + rest
		}
	}

	return Principal{id, p.Name}
}

func readPrincipal(id string) (string, error) {
	if id == everybody {
		return store.Everybody, nil
	}

	for shown, stored := range principalKinds {
		if rest, ok := strings.CutPrefix(id, shown); ok && rest != "" {
			return stored + rest, nil
		}
	}

	return "", wrong("a principal is person: and a subject, group: and a name, or everybody")
}

// know makes a group known that nobody of was here yet. Nothing else can tell
// whether it exists.
func (a *Admin) know(ctx context.Context, t *groupware.Tenant, principal string) error {
	if principal == store.Everybody {
		return a.Service.Store.PutPrincipals(ctx, t.Name, groupware.Everybody)
	}

	name, ok := strings.CutPrefix(principal, store.GroupPrefix)
	if !ok {
		return nil
	}

	return a.Service.Store.PutPrincipals(ctx, t.Name, store.Principal{ID: principal, Name: name})
}

// Sharing returns the shares and the delegates of an account.
func (a *Admin) Sharing(ctx context.Context, tenant, subject string) (*Sharing, error) {
	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return nil, err
	}

	out := &Sharing{Shares: []Share{}, Delegates: []Principal{}}

	return out, a.Service.Read(ctx, u, func(r *groupware.Reader) error {
		collections := map[string]store.Kind{}

		for _, k := range kinds {
			all, err := r.Collections(ctx, k)
			if err != nil {
				return err
			}

			for _, c := range all {
				collections[c.ID] = k
			}
		}

		shares, err := r.Shares(ctx)
		if err != nil {
			return err
		}

		for _, s := range shares {
			out.Shares = append(out.Shares, Share{s.Collection, showPrincipal(s.Principal), namesOf(groupware.Rights(s.Rights), collections[s.Collection])})
		}

		delegates, err := r.Delegates(ctx)
		for _, p := range delegates {
			out.Delegates = append(out.Delegates, showPrincipal(p))
		}

		return err
	})
}

func namesOf(rights groupware.Rights, k store.Kind) []string {
	o := rights.Object(k)

	return slices.DeleteFunc(jsobj.SortedKeys(o), func(name string) bool { return o[name] != true })
}

// PutShare sets what a principal may do in a collection. Without any right the
// share ends.
func (a *Admin) PutShare(ctx context.Context, tenant, subject, id, principal string, n NewShare) error {
	who, err := readPrincipal(principal)
	if err != nil {
		return err
	}

	t, err := a.tenant(tenant)
	if err != nil {
		return err
	}

	if len(n.Rights) > 0 {
		if err := a.know(ctx, t, who); err != nil {
			return err
		}
	}

	o := groupware.Object{}
	for _, name := range n.Rights {
		o[name] = true
	}

	return a.collection(ctx, tenant, subject, id, func(w *groupware.Writer, c *store.Collection) error {
		rights, err := groupware.ReadRights(c.Kind, o)
		if err != nil {
			return err
		}

		w.General = true

		return w.Share(ctx, c, map[string]groupware.Rights{who: rights})
	})
}

// SetDelegate lets a principal act for the owner of an account in everything,
// or not any more.
func (a *Admin) SetDelegate(ctx context.Context, tenant, subject, principal string, on bool) error {
	who, err := readPrincipal(principal)
	if err != nil {
		return err
	}

	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return err
	}

	if on {
		if err := a.know(ctx, u.Tenant, who); err != nil {
			return err
		}
	}

	return a.Service.Write(ctx, u, func(w *groupware.Writer) error {
		have, err := w.Delegates(ctx)
		if err != nil {
			return err
		}

		all := []string{}
		for _, p := range have {
			all = append(all, p.ID)
		}

		if slices.Contains(all, who) == on {
			return nil
		}

		if all = append(all, who); !on {
			all = slices.DeleteFunc(all, func(id string) bool { return id == who })
		}

		return w.SetDelegates(ctx, all)
	})
}
