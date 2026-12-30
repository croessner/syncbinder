// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Command syncbinderctl administers SyncBinder over its HTTP interface.
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/croessner/syncbinder/internal/admin"
	"github.com/croessner/syncbinder/internal/buildinfo"
	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/davserver"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	err := program().ExecuteContext(ctx)

	stop()

	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "syncbinderctl:", err)

		os.Exit(1)
	}
}

// ctl is what all commands share.
type ctl struct {
	client

	json bool
}

func program() *cobra.Command {
	c := &ctl{}
	root := &cobra.Command{
		Use: "syncbinderctl", Short: "Administer SyncBinder", Version: buildinfo.Effective(), SilenceUsage: true, SilenceErrors: true,
	}
	root.SetVersionTemplate(buildinfo.Line("syncbinderctl") + "\n")

	f := root.PersistentFlags()
	f.StringVar(&c.url, "url", env("SYNCBINDER_URL", "https://127.0.0.1:8444"), "address of the administration (SYNCBINDER_URL)")
	f.StringVar(&c.tokenFile, "token-file", env("SYNCBINDER_TOKEN_FILE", ""), "file with the token (SYNCBINDER_TOKEN_FILE)")
	f.StringVar(&c.caFile, "ca-file", env("SYNCBINDER_CA_FILE", ""), "certificate authority of the server, if the system does not know it (SYNCBINDER_CA_FILE)")
	f.StringVar(&c.certFile, "cert-file", env("SYNCBINDER_CERT_FILE", ""), "client certificate, if the server wants one (SYNCBINDER_CERT_FILE)")
	f.StringVar(&c.keyFile, "key-file", env("SYNCBINDER_KEY_FILE", ""), "its key (SYNCBINDER_KEY_FILE)")
	f.BoolVar(&c.json, "json", false, "write the answer of the server as JSON")

	root.AddCommand(c.status(), c.tenants(), c.zones(), c.accounts(), c.rooms(), c.collections(), c.fetch(), c.people(), c.shares(), c.delegates(), c.links(), c.backup(), c.restore())

	return root
}

func group(use, short string, all ...*cobra.Command) *cobra.Command {
	g := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs}
	g.AddCommand(all...)

	return g
}

// command makes a command with a fixed number of arguments, which use names.
func command(use, short string, run func(cmd *cobra.Command, args []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(len(strings.Fields(use)) - 1), RunE: run}
}

// table writes rows, or the raw answer.
func (c *ctl) table(w io.Writer, raw []byte, rows ...[]string) error {
	if c.json {
		_, err := w.Write(raw)

		return err
	}

	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, r := range rows {
		_, _ = fmt.Fprintln(t, strings.Join(r, "\t"))
	}

	return t.Flush()
}

func (c *ctl) status() *cobra.Command {
	return command("status", "Show the state of the server", func(cmd *cobra.Command, _ []string) error {
		var s admin.Status

		raw, err := c.get(cmd.Context(), path("status"), &s)
		if err != nil {
			return err
		}

		return c.table(cmd.OutOrStdout(), raw,
			[]string{"Version", s.Version}, []string{"Started", s.Started.Format("2006-01-02 15:04:05 MST")}, []string{"Schema", strconv.Itoa(s.Schema)},
			[]string{"Connections", fmt.Sprintf("%d in use, %d open, %d at most", s.Database.InUse, s.Database.Connections, s.Database.Most)},
			[]string{"Time zones", fmt.Sprintf("%s, %d accounts behind", s.TimeZones.Active, s.TimeZones.Behind)})
	})
}

func (c *ctl) tenants() *cobra.Command {
	return command("tenants", "List the tenants", func(cmd *cobra.Command, _ []string) error {
		var l admin.List[admin.Tenant]

		raw, err := c.get(cmd.Context(), path("tenants"), &l)
		if err != nil {
			return err
		}

		rows := [][]string{{"NAME", "TIME ZONE", "ITEMS", "BYTES"}}
		for _, t := range l.Items {
			rows = append(rows, []string{t.Name, t.TimeZone, strconv.FormatInt(t.Limits.Items, 10), strconv.FormatInt(t.Limits.Bytes, 10)})
		}

		return c.table(cmd.OutOrStdout(), raw, rows...)
	})
}

func (c *ctl) zones() *cobra.Command {
	list := command("list", "List the stored versions", func(cmd *cobra.Command, _ []string) error {
		var z admin.TimeZones

		raw, err := c.get(cmd.Context(), path("time-zones"), &z)
		if err != nil {
			return err
		}

		rows := [][]string{{"VERSION", "ACTIVE"}}
		for _, v := range z.Known {
			rows = append(rows, []string{v, map[bool]string{true: "yes"}[v == z.Active]})
		}

		return c.table(cmd.OutOrStdout(), raw, rows...)
	})
	add := command("add DIRECTORY", "Store the rules of a directory such as /usr/share/zoneinfo", func(cmd *cobra.Command, args []string) error {
		z, err := caltime.FromDirectory(args[0])
		if err != nil {
			return err
		}

		data, err := z.Pack()
		if err != nil {
			return err
		}

		if _, err := c.call(cmd.Context(), http.MethodPut, path("time-zones", z.Version), data); err != nil {
			return err
		}

		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Stored %s. \"syncbinderctl zones activate %s\" puts it to use.\n", z.Version, z.Version)

		return err
	})
	activate := command("activate VERSION", "Use a stored version", func(cmd *cobra.Command, args []string) error {
		_, err := c.call(cmd.Context(), http.MethodPost, path("time-zones", args[0], "activate"), nil)

		return err
	})

	return group("zones", "Rules of the time zones", list, add, activate)
}

func (c *ctl) eachAccount(ctx context.Context, tenant string, f func(admin.Account) error) error {
	for after := ""; ; {
		var l admin.List[admin.Account]
		if _, err := c.get(ctx, path("tenants", tenant, "accounts")+"?limit=1000&after="+url.QueryEscape(after), &l); err != nil {
			return err
		}

		for _, a := range l.Items {
			if err := f(a); err != nil {
				return err
			}
		}

		if after = l.Next; after == "" {
			return nil
		}
	}
}

func (c *ctl) showAccount(w io.Writer, raw []byte) error {
	var a admin.AccountDetails
	if err := json.Unmarshal(raw, &a); err != nil {
		return err
	}

	from := a.Attribute
	if from == "" {
		from = a.Kind
	}

	rows := [][]string{
		{"Subject", a.Subject + " (" + from + ")"}, {"Name", strings.TrimSpace(a.Name + "  " + a.DisplayName)}, {"Time zone", a.TimeZone},
		{"Invitations", a.Invitations},
		{"Last seen", a.Seen.Format("2006-01-02 15:04:05 MST")},
		{"Holds", fmt.Sprintf("%d events and contacts (%d bytes), %d files (%d bytes)", a.Usage.Items, a.Usage.ItemBytes, a.Usage.Files, a.Usage.FileBytes)},
	}

	if err := c.table(w, raw, rows...); err != nil || c.json {
		return err
	}

	rows = [][]string{{"", ""}, {"ID", "KIND", "PATH", "NAME", "RESOURCES", "DEFAULT"}}

	for _, o := range a.Collections {
		name, _ := o.Settings["name"].(string)
		rows = append(rows, []string{o.ID, o.Kind, o.Path, name, strconv.Itoa(o.Resources), map[bool]string{true: "yes"}[o.Default]})
	}

	return c.table(w, nil, rows...)
}

func (c *ctl) accounts() *cobra.Command {
	list := command("list TENANT", "List the accounts of a tenant", func(cmd *cobra.Command, args []string) error {
		all := admin.List[admin.Account]{Items: []admin.Account{}}
		rows := [][]string{{"SUBJECT", "NAME", "KIND", "LAST SEEN"}}

		if err := c.eachAccount(cmd.Context(), args[0], func(a admin.Account) error {
			all.Items, rows = append(all.Items, a), append(rows, []string{a.Subject, a.Name, a.Kind, a.Seen.Format("2006-01-02 15:04")})

			return nil
		}); err != nil {
			return err
		}

		raw, err := indented(all)
		if err != nil {
			return err
		}

		return c.table(cmd.OutOrStdout(), raw, rows...)
	})
	show := command("show TENANT SUBJECT", "Show an account", func(cmd *cobra.Command, args []string) error {
		raw, err := c.call(cmd.Context(), http.MethodGet, account(args[0], args[1]), nil)
		if err != nil {
			return err
		}

		return c.showAccount(cmd.OutOrStdout(), raw)
	})

	var n admin.NewAccount

	put := func(cmd *cobra.Command, args []string) error {
		if z := cmd.Flags().Lookup("time-zone"); z.Changed {
			v := z.Value.String()
			n.TimeZone = &v
		}

		raw, err := c.call(cmd.Context(), http.MethodPut, account(args[0], args[1]), body(n))
		if err != nil {
			return err
		}

		return c.showAccount(cmd.OutOrStdout(), raw)
	}

	create := command("create TENANT SUBJECT", "Create an account before its first login", put)
	create.Flags().StringVar(&n.Attribute, "attribute", "", "attribute of the login server that the subject comes from")
	create.Flags().StringVar(&n.Name, "name", "", "account name")
	create.Flags().String("time-zone", "", "time zone of the person")

	set := command("set TENANT SUBJECT", "Change an account", put)
	set.Flags().String("time-zone", "", "time zone of the person, empty for none")
	set.Flags().StringVar(&n.Invitations, "invitations", "", "what happens to invitations that arrive by mail: enter or ignore")
	set.MarkFlagsOneRequired("time-zone", "invitations")

	drop := command("delete TENANT SUBJECT", "Delete an account with everything in it", func(cmd *cobra.Command, args []string) error {
		if err := sure(cmd); err != nil {
			return err
		}

		_, err := c.call(cmd.Context(), http.MethodDelete, account(args[0], args[1]), nil)

		return err
	})
	drop.Flags().Bool("yes", false, "really delete it; this cannot be undone")

	return group("accounts", "Accounts of a tenant", list, show, create, set, drop, c.export(true), c.load(true))
}

// rooms are the rooms and the equipment.
func (c *ctl) rooms() *cobra.Command {
	list := command("list TENANT", "List the rooms and the equipment of a tenant", func(cmd *cobra.Command, args []string) error {
		var l admin.List[admin.Room]

		raw, err := c.get(cmd.Context(), path("tenants", args[0], "rooms"), &l)
		if err != nil {
			return err
		}

		rows := [][]string{{"ADDRESS", "KIND", "NAME", "SUBJECT", "DESCRIPTION"}}
		for _, r := range l.Items {
			rows = append(rows, []string{r.Address, r.Kind, r.Name, r.Subject, r.Description})
		}

		return c.table(cmd.OutOrStdout(), raw, rows...)
	})
	set := command("set TENANT ADDRESS", "Create or change a room or a piece of equipment", func(cmd *cobra.Command, args []string) error {
		n := map[string]any{}

		for _, name := range []string{"name", "kind", "description", "time-zone"} {
			if f := cmd.Flags().Lookup(name); f.Changed {
				n[strings.ReplaceAll(name, "-", "_")] = f.Value.String()
			}
		}

		raw, err := c.call(cmd.Context(), http.MethodPut, path("tenants", args[0], "rooms", args[1]), n)
		if err != nil {
			return err
		}

		_, err = cmd.OutOrStdout().Write(raw)

		return err
	})
	set.Long = set.Short + `.

Events of the tenant book it by inviting its address. Whoever may see when it is
free can book it, and at first that is everybody. To change this, use
"syncbinderctl shares" with the subject of the room.`
	set.Flags().String("name", "", "name that people see")
	set.Flags().String("kind", "room", "room or equipment; this cannot change later")
	set.Flags().String("description", "", "such as the number of seats")
	set.Flags().String("time-zone", "", "time zone of the place")

	drop := command("delete TENANT ADDRESS", "Delete a room with its calendar", func(cmd *cobra.Command, args []string) error {
		if err := sure(cmd); err != nil {
			return err
		}

		_, err := c.call(cmd.Context(), http.MethodDelete, path("tenants", args[0], "rooms", args[1]), nil)

		return err
	})
	drop.Flags().Bool("yes", false, "really delete it; this cannot be undone")

	return group("rooms", "Rooms and equipment that events can book", list, set, drop)
}

// body leaves out what is not set, so that the server does not see it.
func body(n admin.NewAccount) map[string]any {
	out := map[string]any{}
	if n.Attribute != "" {
		out["attribute"] = n.Attribute
	}

	if n.Name != "" {
		out["name"] = n.Name
	}

	if n.TimeZone != nil {
		out["time_zone"] = *n.TimeZone
	}

	if n.Invitations != "" {
		out["invitations"] = n.Invitations
	}

	return out
}

func sure(cmd *cobra.Command) error {
	if yes, _ := cmd.Flags().GetBool("yes"); !yes {
		return errors.New("this cannot be undone; add --yes if it is meant")
	}

	return nil
}

func output(cmd *cobra.Command, file string, data []byte) error {
	if file == "-" {
		_, err := cmd.OutOrStdout().Write(data)

		return err
	}

	return os.WriteFile(file, data, 0o600)
}

// export writes an account as an archive, or a collection as a file.
func (c *ctl) export(whole bool) *cobra.Command {
	use, short := "export TENANT SUBJECT ID", "Write a calendar as iCalendar or an address book as vCard"
	if whole {
		use, short = "export TENANT SUBJECT", "Write an account as a ZIP archive"
	}

	cmd := command(use, short, func(cmd *cobra.Command, args []string) error {
		at := account(args[0], args[1], "archive")
		if !whole {
			at = account(args[0], args[1], "collections", args[2], "contents")
		}

		data, err := c.call(cmd.Context(), http.MethodGet, at, nil)
		if err != nil {
			return err
		}

		file, _ := cmd.Flags().GetString("output")

		return output(cmd, file, data)
	})
	cmd.Flags().StringP("output", "o", "-", "file to write, - for the standard output")

	return cmd
}

// load reads what export wrote, or a file of another program.
func (c *ctl) load(whole bool) *cobra.Command {
	use, short := "import TENANT SUBJECT ID FILE", "Add the events or contacts of a file to a collection"
	if whole {
		use, short = "import TENANT SUBJECT FILE", "Read an archive into an account"
	}

	cmd := command(use, short, func(cmd *cobra.Command, args []string) error {
		data, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return err
		}

		at := account(args[0], args[1], "archive")
		if !whole {
			at = account(args[0], args[1], "collections", args[2], "contents")
		}

		if replace, _ := cmd.Flags().GetBool("replace"); replace {
			at += "?replace=true"
		}

		raw, err := c.call(cmd.Context(), http.MethodPost, at, data)
		if err != nil {
			return err
		}

		return c.report(cmd.OutOrStdout(), raw, whole)
	})
	cmd.Flags().Bool("replace", false, "replace what is there already instead of leaving it")

	return cmd
}

var reportHead = []string{"COLLECTION", "ADDED", "REPLACED", "UNCHANGED", "REFUSED"}

func reportRows(name string, r *davserver.Report) [][]string {
	rows := [][]string{{name, strconv.Itoa(r.Added), strconv.Itoa(r.Replaced), strconv.Itoa(r.Unchanged), strconv.Itoa(len(r.Refused))}}
	for _, o := range r.Refused {
		rows = append(rows, []string{"  refused " + o.UID + ": " + o.Reason})
	}

	return rows
}

func (c *ctl) report(w io.Writer, raw []byte, whole bool) error {
	rows := [][]string{reportHead}

	if whole {
		var r admin.Restored
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}

		for _, o := range r.Collections {
			rows = append(rows, reportRows(o.Collection.Path, o.Report)...)
		}
	} else {
		var r davserver.Report
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}

		rows = append(rows, reportRows("", &r)...)
	}

	return c.table(w, raw, rows...)
}

func (c *ctl) collections() *cobra.Command {
	flags := func(cmd *cobra.Command) *cobra.Command {
		cmd.Flags().String("name", "", "name that people see")
		cmd.Flags().String("settings", "", `other properties as JSON, such as {"color":"#0a84ff"}`)
		cmd.Flags().Bool("default", false, "make it the default of its kind")

		return cmd
	}
	read := func(cmd *cobra.Command) (map[string]any, error) {
		settings := map[string]any{}
		if s, _ := cmd.Flags().GetString("settings"); s != "" {
			if err := json.Unmarshal([]byte(s), &settings); err != nil {
				return nil, errors.New("--settings is no JSON object")
			}
		}

		if name, _ := cmd.Flags().GetString("name"); name != "" {
			settings["name"] = name
		}

		standard, _ := cmd.Flags().GetBool("default")

		return map[string]any{"settings": settings, "default": standard}, nil
	}
	show := func(cmd *cobra.Command, method, at string, body any) error {
		raw, err := c.call(cmd.Context(), method, at, body)
		if err != nil {
			return err
		}

		_, err = cmd.OutOrStdout().Write(raw)

		return err
	}

	create := flags(command("create TENANT SUBJECT KIND", "Create a collection of the kind calendar, tasklist or addressbook", func(cmd *cobra.Command, args []string) error {
		n, err := read(cmd)
		if err != nil {
			return err
		}

		n["kind"] = args[2]
		n["path"], _ = cmd.Flags().GetString("path")

		return show(cmd, http.MethodPost, account(args[0], args[1], "collections"), n)
	}))
	create.Flags().String("path", "", "last part of its address for CalDAV or CardDAV")

	set := flags(command("set TENANT SUBJECT ID", "Change a collection", func(cmd *cobra.Command, args []string) error {
		n, err := read(cmd)
		if err != nil {
			return err
		}

		return show(cmd, http.MethodPatch, account(args[0], args[1], "collections", args[2]), n)
	}))

	drop := command("delete TENANT SUBJECT ID", "Delete a collection", func(cmd *cobra.Command, args []string) error {
		at := account(args[0], args[1], "collections", args[2])

		if contents, _ := cmd.Flags().GetBool("contents"); contents {
			if err := sure(cmd); err != nil {
				return err
			}

			at += "?contents=true"
		}

		_, err := c.call(cmd.Context(), http.MethodDelete, at, nil)

		return err
	})
	drop.Flags().Bool("contents", false, "also delete what is in it")
	drop.Flags().Bool("yes", false, "really delete the contents; this cannot be undone")

	return group("collections", "Calendars and address books of an account", create, set, drop, c.export(false), c.load(false))
}

func (c *ctl) sharing(cmd *cobra.Command, args []string) (*admin.Sharing, []byte, error) {
	var s admin.Sharing

	raw, err := c.get(cmd.Context(), account(args[0], args[1], "shares"), &s)

	return &s, raw, err
}

func (c *ctl) shares() *cobra.Command {
	list := command("list TENANT SUBJECT", "List who may do what in the collections of an account", func(cmd *cobra.Command, args []string) error {
		s, raw, err := c.sharing(cmd, args)
		if err != nil {
			return err
		}

		rows := [][]string{{"COLLECTION", "WITH", "NAME", "RIGHTS"}}
		for _, o := range s.Shares {
			rows = append(rows, []string{o.Collection, o.Principal.ID, o.Principal.Name, strings.Join(o.Rights, ",")})
		}

		return c.table(cmd.OutOrStdout(), raw, rows...)
	})
	set := command("set TENANT SUBJECT ID PRINCIPAL RIGHTS", "Share a collection with person:SUBJECT, group:NAME or everybody", func(cmd *cobra.Command, args []string) error {
		_, err := c.call(cmd.Context(), http.MethodPut, account(args[0], args[1], "collections", args[2], "shares", args[3]), map[string]any{"rights": strings.Split(args[4], ",")})

		return err
	})
	set.Long = set.Short + `.

RIGHTS are names with commas between them. In a calendar: mayReadFreeBusy,
mayReadItems, mayWriteAll, mayWriteOwn, mayUpdatePrivate, mayRSVP, mayShare,
mayDelete, and mayReadPrivate for what stands in private events. In an address book: mayRead, mayWrite, mayShare, mayDelete.`

	drop := command("delete TENANT SUBJECT ID PRINCIPAL", "End a share", func(cmd *cobra.Command, args []string) error {
		_, err := c.call(cmd.Context(), http.MethodDelete, account(args[0], args[1], "collections", args[2], "shares", args[3]), nil)

		return err
	})

	return group("shares", "What others may do in the collections of an account", list, set, drop)
}

func (c *ctl) delegates() *cobra.Command {
	list := command("list TENANT SUBJECT", "List who acts for the owner of an account in everything", func(cmd *cobra.Command, args []string) error {
		s, raw, err := c.sharing(cmd, args)
		if err != nil {
			return err
		}

		rows := [][]string{{"PRINCIPAL", "NAME", "PRIVATE"}}
		for _, p := range s.Delegates {
			rows = append(rows, []string{p.ID, p.Name, strconv.FormatBool(p.Private)})
		}

		return c.table(cmd.OutOrStdout(), raw, rows...)
	})

	var private bool

	add := command("add TENANT SUBJECT PRINCIPAL", "Let person:SUBJECT or group:NAME act for the owner", func(cmd *cobra.Command, args []string) error {
		at := account(args[0], args[1], "delegates", args[2])
		if cmd.Flags().Changed("private") {
			at += "?private=" + strconv.FormatBool(private)
		}

		_, err := c.call(cmd.Context(), http.MethodPut, at, nil)

		return err
	})
	add.Flags().BoolVar(&private, "private", false, "whether they can read what stands in private events (without it, as before)")

	remove := command("remove TENANT SUBJECT PRINCIPAL", "End that", func(cmd *cobra.Command, args []string) error {
		_, err := c.call(cmd.Context(), http.MethodDelete, account(args[0], args[1], "delegates", args[2]), nil)

		return err
	})

	return group("delegates", "Who acts for the owner of an account", list, add, remove)
}

func (c *ctl) people() *cobra.Command {
	yes := map[bool]string{true: "yes", false: "no"}

	list := command("list TENANT", "List the rules, * for all domains without one", func(cmd *cobra.Command, args []string) error {
		var p admin.People

		raw, err := c.get(cmd.Context(), path("tenants", args[0], "people"), &p)
		if err != nil {
			return err
		}

		rows := [][]string{{"DOMAIN", "SHARING", "DELEGATES", "OTHERS"}}
		for _, r := range p.Items {
			rows = append(rows, []string{r.Domain, yes[r.Sharing], yes[r.Delegates], strings.Join(r.Others, ",")})
		}

		rows = append(rows, []string{"(at most)", p.Limit.Sharing, yes[p.Limit.Delegates], ""})

		return c.table(cmd.OutOrStdout(), raw, rows...)
	})

	var n admin.NewPeopleRule

	set := command("set TENANT DOMAIN", "Set what the people of a domain can do, * for all without a rule", func(cmd *cobra.Command, args []string) error {
		_, err := c.call(cmd.Context(), http.MethodPut, path("tenants", args[0], "people", args[1]), n)

		return err
	})
	set.Long = set.Short + `.

Without --sharing they find nobody and share nothing. With it, they find the people
of their own domain by exactly their name. Those of another domain only if the
rules of both domains name the other one with --others. Shares that the rules do
not allow any more rest until they do again.`
	set.Flags().BoolVar(&n.Sharing, "sharing", false, "find others and share with them")
	set.Flags().BoolVar(&n.Delegates, "delegates", false, "appoint delegates and be one, needs --sharing")
	set.Flags().StringSliceVar(&n.Others, "others", nil, "other domains, with commas between them, or * for all")

	drop := command("delete TENANT DOMAIN", "End the rule of a domain, so that the one for * counts", func(cmd *cobra.Command, args []string) error {
		_, err := c.call(cmd.Context(), http.MethodDelete, path("tenants", args[0], "people", args[1]), nil)

		return err
	})

	return group("people", "Who can find whom, share and appoint delegates", list, set, drop)
}

func (c *ctl) links() *cobra.Command {
	list := command("list TENANT SUBJECT", "List the links, without their addresses", func(cmd *cobra.Command, args []string) error {
		var l admin.List[admin.Link]

		raw, err := c.get(cmd.Context(), account(args[0], args[1], "links"), &l)
		if err != nil {
			return err
		}

		rows := [][]string{{"ID", "COLLECTION", "NAME", "DETAILS", "EXPIRES", "LAST USED"}}

		for _, o := range l.Items {
			expires := ""
			if !o.Expires.IsZero() {
				expires = o.Expires.Format(time.RFC3339)
			}

			rows = append(rows, []string{o.ID, o.Collection, o.Name, strconv.FormatBool(o.Details), expires, o.LastUsed})
		}

		return c.table(cmd.OutOrStdout(), raw, rows...)
	})

	show := func(cmd *cobra.Command, raw []byte) error {
		var l admin.Link
		if err := json.Unmarshal(raw, &l); err != nil {
			return err
		}

		return c.table(cmd.OutOrStdout(), raw, []string{"ID", "ADDRESS"}, []string{l.ID, l.URL})
	}

	var (
		n       admin.NewLink
		expires string
	)

	add := command("add TENANT SUBJECT COLLECTION", "Show a calendar to who has the address, which is told only now", func(cmd *cobra.Command, args []string) error {
		body := map[string]any{"collection": args[2], "name": n.Name, "details": n.Details}
		if expires != "" {
			body["expires"] = expires
		}

		raw, err := c.call(cmd.Context(), http.MethodPost, account(args[0], args[1], "links"), body)
		if err != nil {
			return err
		}

		return show(cmd, raw)
	})
	add.Flags().StringVar(&n.Name, "name", "", "what the link is called")
	add.Flags().BoolVar(&n.Details, "details", false, "show titles, places and descriptions, not only when the owner is busy")
	add.Flags().StringVar(&expires, "expires", "", "when it ends, such as 2027-01-31T00:00:00Z")

	renew := command("renew TENANT SUBJECT ID", "Replace a link by one with a new address", func(cmd *cobra.Command, args []string) error {
		raw, err := c.call(cmd.Context(), http.MethodPost, account(args[0], args[1], "links", args[2], "renew"), nil)
		if err != nil {
			return err
		}

		return show(cmd, raw)
	})
	drop := command("delete TENANT SUBJECT ID", "End a link", func(cmd *cobra.Command, args []string) error {
		_, err := c.call(cmd.Context(), http.MethodDelete, account(args[0], args[1], "links", args[2]), nil)

		return err
	})

	return group("links", "Calendars of an account that people without an account can read", list, add, renew, drop)
}

const archiveEnd = ".zip"

// backup writes an archive for each account of a tenant.
func (c *ctl) backup() *cobra.Command {
	return command("backup TENANT DIRECTORY", "Write an archive of each account of a tenant into a directory", func(cmd *cobra.Command, args []string) error {
		if err := os.MkdirAll(args[1], 0o700); err != nil {
			return err
		}

		n := 0

		if err := c.eachAccount(cmd.Context(), args[0], func(a admin.Account) error {
			data, err := c.call(cmd.Context(), http.MethodGet, account(args[0], a.Subject, "archive"), nil)
			if err != nil {
				return fmt.Errorf("%s: %w", a.Subject, err)
			}

			n++

			return os.WriteFile(filepath.Join(args[1], fileName(a.Subject)), data, 0o600)
		}); err != nil {
			return err
		}

		_, err := fmt.Fprintf(cmd.OutOrStdout(), "%d accounts written\n", n)

		return err
	})
}

// fileName is a file name for a subject, which could be anything.
func fileName(subject string) string { return "account-" + url.PathEscape(subject) + archiveEnd }

// restore reads the archives of backup, and creates accounts that are missing.
func (c *ctl) restore() *cobra.Command {
	cmd := command("restore TENANT DIRECTORY", "Read the archives of a backup, and create the accounts that are missing", func(cmd *cobra.Command, args []string) error {
		files, err := filepath.Glob(filepath.Join(args[1], "account-*"+archiveEnd))
		if err != nil {
			return err
		}

		query := ""
		if replace, _ := cmd.Flags().GetBool("replace"); replace {
			query = "?replace=true"
		}

		for _, file := range files {
			if err := c.restoreOne(cmd, args[0], file, query); err != nil {
				return fmt.Errorf("%s: %w", filepath.Base(file), err)
			}
		}

		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d accounts read\n", len(files))

		return err
	})
	cmd.Flags().Bool("replace", false, "replace what is there already instead of leaving it")

	return cmd
}

func (c *ctl) restoreOne(cmd *cobra.Command, tenant, file, query string) error {
	data, err := os.ReadFile(file) //nolint:gosec // the operator names the directory
	if err != nil {
		return err
	}

	was, err := admin.ArchivedAccount(data)
	if err != nil {
		return err
	}

	at, n := account(tenant, was.Subject), map[string]any{"name": was.Name, "time_zone": was.TimeZone}

	switch was.Kind {
	case "", "person":
		n["attribute"] = was.Attribute
		if was.Invitations != "" {
			n["invitations"] = was.Invitations
		}
	default:
		at = path("tenants", tenant, "rooms", was.Name)
		n = map[string]any{"subject": was.Subject, "kind": was.Kind, "name": was.DisplayName, "description": was.Description, "time_zone": was.TimeZone}
	}

	var f *failure

	if _, err := c.call(cmd.Context(), http.MethodGet, account(tenant, was.Subject), nil); errors.As(err, &f) && f.Code == "not_found" {
		if _, err := c.call(cmd.Context(), http.MethodPut, at, n); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	raw, err := c.call(cmd.Context(), http.MethodPost, account(tenant, was.Subject, "archive")+query, data)
	if err != nil {
		return err
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), was.Subject); err != nil {
		return err
	}

	return c.report(cmd.OutOrStdout(), raw, true)
}
