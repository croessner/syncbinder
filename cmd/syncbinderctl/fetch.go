// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/croessner/syncbinder/internal/admin"
	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/credfile"
	"github.com/croessner/syncbinder/internal/davclient"
	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
)

const (
	kindCalendar = "calendar"
	kindTasks    = "tasklist"
	kindContacts = "addressbook"
)

// fetching is one call of the command fetch.
type fetching struct {
	*ctl

	from                      *davclient.Client
	tenant, subject           string
	user, passwordFile, trust string
	only                      []string
	into, intoKind            string
	list, replace             bool
	there                     []admin.Collection
	rows                      [][]string
}

// fetch copies calendars and address books from another server.
func (c *ctl) fetch() *cobra.Command {
	f := &fetching{ctl: c}

	cmd := command("fetch TENANT SUBJECT URL", "Copy calendars, task lists and address books from another CalDAV or CardDAV server", func(cmd *cobra.Command, args []string) error {
		f.tenant, f.subject = args[0], args[1]

		return f.run(cmd, args[2])
	})
	cmd.Long = cmd.Short + `.

URL is the address of the other server. SyncBinder reads there as the person,
and changes nothing. A collection goes into the one that has the same last part
of its address, which is created if it is missing. Tasks among events go into a
task list of their own. What belongs to somebody else, and is only shared with
the person, is left out unless --only names it. The command can be repeated: what is there already stays
as it is, unless --replace is set. Nobody gets an invitation.`

	s := cmd.Flags()
	s.StringVar(&f.user, "user", "", "name of the person at the other server")
	s.StringVar(&f.passwordFile, "password-file", "", "file with the password or app password there")
	s.StringVar(&f.trust, "from-ca-file", "", "certificate authority of the other server, if the system does not know it")
	s.StringSliceVar(&f.only, "only", nil, "copy only the collection with this path; can be repeated")
	s.StringVar(&f.into, "into", "", "ID of the collection to copy into, with a single --only")
	s.BoolVar(&f.list, "list", false, "show what is there and copy nothing")
	s.BoolVar(&f.replace, "replace", false, "replace what is there already instead of leaving it")

	_ = cmd.MarkFlagRequired("user")
	_ = cmd.MarkFlagRequired("password-file")

	return cmd
}

// connect prepares the way to the other server.
func (f *fetching) connect() error {
	password, err := credfile.Secret(f.passwordFile, "password file")
	if err != nil {
		return err
	}

	t, err := credfile.Client(&config.ClientTLS{CAFile: f.trust}, "")
	if err != nil {
		return err
	}

	f.from = davclient.New(&http.Transport{TLSClientConfig: t, Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 10 * time.Second}, f.user, password)

	return nil
}

func (f *fetching) run(cmd *cobra.Command, address string) error {
	if f.into != "" && len(f.only) != 1 {
		return errors.New("--into needs exactly one --only")
	}

	if err := f.connect(); err != nil {
		return err
	}

	all, err := f.from.Collections(cmd.Context(), address)
	if err != nil {
		return err
	}

	for _, name := range f.from.Missing {
		fmt.Fprintln(cmd.ErrOrStderr(), "the other server does not offer "+name)
	}

	if f.list {
		f.rows = [][]string{{"PATH", "KIND", "OF", "NAME"}}
		for _, one := range all {
			f.rows = append(f.rows, []string{one.Path(), generalKind(one), map[bool]string{true: "somebody else", false: "the person"}[one.Foreign], one.Name})
		}

		return f.show(cmd)
	}

	for _, path := range f.only {
		if !slices.ContainsFunc(all, func(one *davclient.Collection) bool { return one.Path() == path }) {
			return fmt.Errorf("the other server has no %q; --list shows what it has", path)
		}
	}

	if len(f.only) > 0 {
		all = slices.DeleteFunc(all, func(one *davclient.Collection) bool { return !slices.Contains(f.only, one.Path()) })
	}

	return f.copyAll(cmd, all)
}

func (f *fetching) copyAll(cmd *cobra.Command, all []*davclient.Collection) error {
	var a admin.AccountDetails
	if _, err := f.get(cmd.Context(), account(f.tenant, f.subject), &a); err != nil {
		return err
	}

	f.there, f.rows = a.Collections, [][]string{reportHead}

	if f.into != "" {
		i := slices.IndexFunc(f.there, func(c admin.Collection) bool { return c.ID == f.into })
		if i < 0 {
			return errors.New("the account has no collection with the ID of --into")
		}

		// A calendar and an address book may have the same path there.
		f.intoKind = f.there[i].Kind

		if all = slices.DeleteFunc(all, func(one *davclient.Collection) bool { return one.Contacts != (f.intoKind == kindContacts) }); len(all) == 0 {
			return errors.New("what --only names does not fit into the collection of --into")
		}
	}

	for _, one := range all {
		if one.Foreign && len(f.only) == 0 {
			f.rows = append(f.rows, reportRows(one.Path()+" (of somebody else, left out)", &davserver.Report{})...)

			continue
		}

		left, err := f.copy(cmd.Context(), one)
		if err != nil {
			return errors.Join(fmt.Errorf("%s: %w", one.Path(), err), f.show(cmd))
		}

		if left > 0 {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s: %d objects hold nothing that can be copied\n", one.Path(), left)
		}
	}

	return f.show(cmd)
}

// show writes the rows, the first of which is a head.
func (f *fetching) show(cmd *cobra.Command) error {
	raw, err := indented(f.rows[1:])
	if err != nil {
		return err
	}

	return f.table(cmd.OutOrStdout(), raw, f.rows...)
}

// copy copies one collection. left is how many objects were read and neither
// copied nor refused.
func (f *fetching) copy(ctx context.Context, from *davclient.Collection) (left int, err error) {
	reports := map[string]*davserver.Report{}

	left, err = f.from.Objects(ctx, from, func(texts []string) error {
		sorted := map[string][]string{}

		for _, t := range texts {
			kind := kindOf(from, t)
			sorted[kind] = append(sorted[kind], t)
		}

		for _, kind := range []string{kindCalendar, kindTasks, kindContacts} {
			if len(sorted[kind]) == 0 {
				continue
			}

			if reports[kind] == nil {
				reports[kind] = &davserver.Report{}
			}

			if err := f.put(ctx, from, kind, sorted[kind], reports[kind]); err != nil {
				return err
			}
		}

		return nil
	})

	for _, kind := range []string{kindCalendar, kindTasks, kindContacts} {
		if r := reports[kind]; r != nil {
			f.rows = append(f.rows, reportRows(from.Path()+" ("+kind+")", r)...)
			left -= r.Added + r.Replaced + r.Unchanged + len(r.Refused)
		}
	}

	if len(reports) == 0 {
		f.rows = append(f.rows, reportRows(from.Path()+" ("+generalKind(from)+", empty)", &davserver.Report{})...)
	}

	return left, err
}

func generalKind(from *davclient.Collection) string {
	if from.Contacts {
		return kindContacts
	}

	return kindCalendar
}

func kindOf(from *davclient.Collection, text string) string {
	switch upper := strings.ToUpper(text); {
	case from.Contacts:
		return kindContacts
	case strings.Contains(upper, "\nBEGIN:VTODO") && !strings.Contains(upper, "\nBEGIN:VEVENT"):
		return kindTasks
	}

	return kindCalendar
}

func (f *fetching) put(ctx context.Context, from *davclient.Collection, kind string, texts []string, n *davserver.Report) error {
	id, err := f.place(ctx, from, kind)
	if err != nil {
		return err
	}

	at := account(f.tenant, f.subject, "collections", id, "contents") + "?replace=" + strconv.FormatBool(f.replace)

	send := func(text string) error {
		raw, err := f.call(ctx, http.MethodPost, at, []byte(text))
		if err != nil {
			return err
		}

		var r davserver.Report
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}

		n.Added, n.Replaced, n.Unchanged, n.Refused = n.Added+r.Added, n.Replaced+r.Replaced, n.Unchanged+r.Unchanged, append(n.Refused, r.Refused...)

		return nil
	}

	joined := ""
	for _, t := range texts {
		joined += strings.TrimRight(t, "\r\n") + "\r\n"
	}

	var no *failure

	if err := send(joined); !errors.As(err, &no) || no.Code != "invalid" {
		return err
	}

	// One of them cannot be read, so each is tried alone.
	for _, t := range texts {
		if err := send(t); errors.As(err, &no) && no.Code == "invalid" {
			n.Refused = append(n.Refused, davserver.Refused{UID: uidOf(t), Reason: no.Message})
		} else if err != nil {
			return err
		}
	}

	return nil
}

func uidOf(text string) string {
	for line := range strings.Lines(text) {
		if uid, ok := strings.CutPrefix(line, "UID:"); ok {
			return strings.TrimSpace(uid)
		}
	}

	return "without UID"
}

// newPath is the last part of the address that a copy gets.
func newPath(from *davclient.Collection, kind string) string {
	path := from.Path()

	if _, _, hosted := groupware.ReadHostedName(path); hosted {
		path = "from-" + path // names like this belong to SyncBinder
	}

	if kind == kindTasks {
		path += "-tasks"
	}

	return path
}

// place finds or creates the collection that a copy goes into.
func (f *fetching) place(ctx context.Context, from *davclient.Collection, kind string) (string, error) {
	path, name := newPath(from, kind), cmp.Or(from.Name, from.Path())

	for _, c := range f.there {
		if c.Kind == kind && (c.ID == f.into || f.intoKind != kind && c.Path == path) {
			return c.ID, nil
		}
	}

	settings := map[string]any{"name": name}
	if len(from.Color) >= 7 && from.Color[0] == '#' && kind != kindContacts {
		settings["color"] = from.Color[:7] // some add an opacity
	}

	raw, err := f.call(ctx, http.MethodPost, account(f.tenant, f.subject, "collections"), map[string]any{"kind": kind, "path": path, "settings": settings})
	if err != nil {
		return "", err
	}

	var c admin.Collection
	if err := json.Unmarshal(raw, &c); err != nil {
		return "", err
	}

	f.there = append(f.there, c)

	return c.ID, nil
}
