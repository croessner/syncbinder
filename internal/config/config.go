// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package config reads the configuration of SyncBinder. A file with an unknown
// setting, a missing one or one that makes no sense is refused as a whole.
// Secrets stand in files of their own, which the configuration names.
package config

import (
	"errors"
	"net/netip"
	"os"
	"reflect"
	"time"

	"github.com/croessner/syncbinder/internal/yamlsrc"
)

// Duration is a time span, written like 30s.
type Duration time.Duration

// Std is the duration in Go's own type.
func (d Duration) Std() time.Duration { return time.Duration(d) }

// Bytes is a size, written like 25MiB.
type Bytes int64

// Config is the whole configuration.
type Config struct {
	Database   Database   `yaml:"database"`
	TimeZones  TimeZones  `yaml:"time_zones"`
	Logging    Logging    `yaml:"logging"`
	Metrics    Metrics    `yaml:"metrics"`
	Telemetry  Telemetry  `yaml:"telemetry"`
	Management Management `yaml:"management"`
	Retention  Retention  `yaml:"retention"`
	Tenants    []Tenant   `yaml:"tenants"`
}

// Database is the connection to PostgreSQL.
type Database struct {
	Host             string     `yaml:"host"`
	Port             int        `yaml:"port"`
	Name             string     `yaml:"name"`
	User             string     `yaml:"user"`
	PasswordFile     string     `yaml:"password_file"`
	TLS              *ClientTLS `yaml:"tls"`
	PoolSize         int        `yaml:"pool_size"`
	ConnectTimeout   Duration   `yaml:"connect_timeout"`
	StatementTimeout Duration   `yaml:"statement_timeout"`
}

// ClientTLS says how SyncBinder connects to another service.
type ClientTLS struct {
	CAFile     string `yaml:"ca_file"`
	ServerName string `yaml:"server_name"`
	CertFile   string `yaml:"cert_file"`
	KeyFile    string `yaml:"key_file"`
}

// ServerTLS is the certificate of a listener.
type ServerTLS struct {
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
	// ClientCAFile, if set, admits only clients with a certificate of it.
	ClientCAFile string `yaml:"client_ca_file"`
}

// TimeZones is about the rules of the time zones.
type TimeZones struct {
	// Activate uses a newer version that comes with the program by itself.
	Activate bool `yaml:"activate"`
}

// Logging is about the log.
type Logging struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// Metrics is the listener for Prometheus.
type Metrics struct {
	Listen string `yaml:"listen"`
}

// Telemetry sends metrics, traces and the log to a collector of OpenTelemetry
// over OTLP with HTTP.
type Telemetry struct {
	// Endpoint is where the collector listens, without /v1/traces.
	Endpoint  string     `yaml:"endpoint"`
	TLS       *ClientTLS `yaml:"tls"`
	TokenFile string     `yaml:"token_file"`
	Metrics   bool       `yaml:"metrics"`
	Traces    bool       `yaml:"traces"`
	Logs      bool       `yaml:"logs"`
	// Share of the requests that are followed, from 0 to 1. Where a Director
	// is in front, its decision counts.
	Share    float64           `yaml:"share"`
	Interval Duration          `yaml:"interval"`
	Service  string            `yaml:"service"`
	Resource map[string]string `yaml:"resource"`
}

// Management is the administration.
type Management struct {
	Listen string     `yaml:"listen"`
	TLS    *ServerTLS `yaml:"tls"`
	Tokens []Token    `yaml:"tokens"`
	// MCP offers the reading part to AI assistants.
	MCP bool `yaml:"mcp"`
}

// Token opens the administration.
type Token struct {
	Name string `yaml:"name"`
	File string `yaml:"file"`
	Role string `yaml:"role"`
}

// Retention says how long what is gone is remembered.
type Retention struct {
	Changes Duration `yaml:"changes"`
	Uploads Duration `yaml:"uploads"`
}

// Tenant is an organization.
type Tenant struct {
	Name            string   `yaml:"name"`
	TimeZone        string   `yaml:"time_zone"`
	CalendarName    string   `yaml:"calendar_name"`
	TaskListName    string   `yaml:"task_list_name"`
	AddressBookName string   `yaml:"address_book_name"`
	PublicURL       string   `yaml:"public_url"`
	Listen          []Listen `yaml:"listen"`
	// JMAPTasks offers the task lists over JMAP too, after a draft.
	JMAPTasks bool  `yaml:"jmap_tasks"`
	Links     Links `yaml:"links"`
	// Subscriptions are calendars elsewhere that the server reads for people.
	Subscriptions Subscriptions `yaml:"subscriptions"`
	People        People        `yaml:"people"`
	Login         Login         `yaml:"login"`
	MailStore     MailStore     `yaml:"mail_store"`
	Push          Push          `yaml:"push"`
	Mail          Mail          `yaml:"mail"`
	Directory     Directory     `yaml:"directory"`
	Limits        Limits        `yaml:"limits"`
}

// People is how far the people of a tenant can find each other, share and appoint
// delegates at most. Within that the administration allows it for domains.
type People struct {
	Sharing   string `yaml:"sharing"`
	Delegates bool   `yaml:"delegates"`
}

// The values of People.Sharing.
const (
	ShareNone   = "none"
	ShareDomain = "domain"
	ShareTenant = "tenant"
)

// Links are addresses under which people without an account read a calendar that
// its owner shows them. Without a public URL there are none.
type Links struct {
	PublicURL string   `yaml:"public_url"`
	Listen    []Listen `yaml:"listen"`
}

// Subscriptions are calendars elsewhere that people subscribe to. With none per
// person nobody can.
type Subscriptions struct {
	PerPerson int      `yaml:"per_person"`
	Refresh   Duration `yaml:"refresh"`
	FileSize  Bytes    `yaml:"file_size"`
	// Networks are those of servers that are not on the internet.
	Networks []string   `yaml:"networks"`
	TLS      *ClientTLS `yaml:"tls"`
}

// Prefixes returns the networks, which are checked.
func (s Subscriptions) Prefixes() []netip.Prefix { return prefixes(s.Networks) }

// Directory is the address book of the organization. Without a name there is
// none.
type Directory struct {
	Name    string   `yaml:"name"`
	Refresh Duration `yaml:"refresh"`
	// Attributes are the names of what Nauthilus says about a person.
	Attributes DirectoryAttributes `yaml:"attributes"`
}

// DirectoryAttributes are the attributes by what they become.
type DirectoryAttributes struct {
	Mail         string `yaml:"mail"`
	Phone        string `yaml:"phone"`
	Mobile       string `yaml:"mobile"`
	GivenName    string `yaml:"given_name"`
	Surname      string `yaml:"surname"`
	Organization string `yaml:"organization"`
	Department   string `yaml:"department"`
	Title        string `yaml:"title"`
}

// Listen is an address that serves a tenant.
type Listen struct {
	Address string     `yaml:"address"`
	TLS     *ServerTLS `yaml:"tls"`
	// Proxy is the version of the PROXY header, v1 or v2, that TrustedProxies
	// send. Without it nobody sends one.
	Proxy          string   `yaml:"proxy_protocol"`
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// Login is how the users of a tenant log in.
type Login struct {
	Nauthilus Nauthilus `yaml:"nauthilus"`
	Tokens    Tokens    `yaml:"tokens"`
	// Passwords and tokens are accepted for these protocols: caldav, carddav
	// and jmap.
	Passwords []string `yaml:"passwords"`
	Timeout   Duration `yaml:"timeout"`
}

// Nauthilus is the login server.
type Nauthilus struct {
	Endpoint string     `yaml:"endpoint"`
	TLS      *ClientTLS `yaml:"tls"`
	Tenant   string     `yaml:"tenant"`
	// One of the following proves to Nauthilus who asks.
	User         string  `yaml:"user"`
	PasswordFile string  `yaml:"password_file"`
	TokenFile    string  `yaml:"token_file"`
	Client       *Client `yaml:"client"`
}

// Client gets SyncBinder an access token of its own.
type Client struct {
	TokenURL   string     `yaml:"token_url"`
	ID         string     `yaml:"id"`
	SecretFile string     `yaml:"secret_file"`
	Scopes     []string   `yaml:"scopes"`
	TLS        *ClientTLS `yaml:"tls"`
}

// Tokens is how access tokens are checked.
type Tokens struct {
	Protocols        []string   `yaml:"protocols"`
	Issuer           string     `yaml:"issuer"`
	IntrospectionURL string     `yaml:"introspection_url"`
	ClientID         string     `yaml:"client_id"`
	ClientSecretFile string     `yaml:"client_secret_file"`
	TLS              *ClientTLS `yaml:"tls"`
	AccountClaim     string     `yaml:"account_claim"`
	// Resource is good for all protocols, those of Resources for one each.
	Resource  string    `yaml:"resource"`
	Resources Resources `yaml:"resources"`
	// WithoutResource also takes tokens that are bound to no resource.
	WithoutResource bool     `yaml:"without_resource"`
	CalendarScopes  []string `yaml:"calendar_scopes"`
	ContactScopes   []string `yaml:"contact_scopes"`
	Cache           Duration `yaml:"cache"`
}

// Resources names a resource for each protocol.
type Resources struct {
	JMAP    string `yaml:"jmap"`
	CalDAV  string `yaml:"caldav"`
	CardDAV string `yaml:"carddav"`
}

// MailStore is the JMAP server that keeps the mail, for files that a user
// takes from there.
type MailStore struct {
	SessionURL string     `yaml:"session_url"`
	TLS        *ClientTLS `yaml:"tls"`
	Timeout    Duration   `yaml:"timeout"`
}

// Push tells programs of changes while they do not run (RFC 8620, section 7.2).
type Push struct {
	// KeyFile holds the private key that names this server to push services
	// (VAPID, RFC 8292). Without it there is no push.
	KeyFile string `yaml:"key_file"`
	Contact string `yaml:"contact"`
	// Networks are those of push services that are not on the internet.
	Networks []string   `yaml:"networks"`
	TLS      *ClientTLS `yaml:"tls"`
}

// Mail is how people outside learn of events, and how their answers get here.
type Mail struct {
	SwitchPost SwitchPost `yaml:"switchpost"`
	Language   string     `yaml:"language"`
	PerDay     int        `yaml:"messages_per_day"`
	// Invitations says what happens to one that arrives: enter or ignore.
	Invitations string `yaml:"invitations"`
}

// What happens to invitations that arrive.
const (
	Enter  = "enter"
	Ignore = "ignore"
)

// SwitchPost sends the mails. Without an endpoint there are none.
type SwitchPost struct {
	Endpoint string     `yaml:"endpoint"`
	Instance string     `yaml:"instance"`
	TLS      *ClientTLS `yaml:"tls"`
	Timeout  Duration   `yaml:"timeout"`
}

// Prefixes returns the networks, which are checked.
func (p Push) Prefixes() []netip.Prefix { return prefixes(p.Networks) }

func prefixes(networks []string) (all []netip.Prefix) {
	for _, n := range networks {
		if v, err := netip.ParsePrefix(n); err == nil {
			all = append(all, v)
		}
	}

	return all
}

// Limits bound what one user can hold and do.
type Limits struct {
	ItemSize            Bytes    `yaml:"item_size"`
	FileSize            Bytes    `yaml:"file_size"`
	Items               int      `yaml:"items"`
	Storage             Bytes    `yaml:"storage"`
	Collections         int      `yaml:"collections"`
	Participants        int      `yaml:"participants"`
	Occurrences         int      `yaml:"occurrences"`
	SearchPeriod        Duration `yaml:"search_period"`
	Concurrent          int      `yaml:"concurrent"`
	ConcurrentPerUser   int      `yaml:"concurrent_per_user"`
	EventStreams        int      `yaml:"event_streams"`
	EventStreamsPerUser int      `yaml:"event_streams_per_user"`
}

const day = Duration(24 * time.Hour)

func defaults() *Config {
	return &Config{
		Database:  Database{Port: 5432, Name: "syncbinder", User: "syncbinder", PoolSize: 20, ConnectTimeout: Duration(5 * time.Second), StatementTimeout: Duration(30 * time.Second)},
		TimeZones: TimeZones{Activate: true},
		Logging:   Logging{Level: "info", Format: "json"},
		Telemetry: Telemetry{Metrics: true, Traces: true, Share: 0.01, Interval: Duration(30 * time.Second), Service: "syncbinder"},
		Retention: Retention{Changes: 90 * day, Uploads: day},
	}
}

func (t *Tenant) defaults() {
	*t = Tenant{
		CalendarName: "Calendar", TaskListName: "Tasks", AddressBookName: "Contacts", JMAPTasks: true,
		Login:         Login{Timeout: Duration(10 * time.Second), Tokens: Tokens{AccountClaim: "username", Cache: Duration(30 * time.Second)}},
		MailStore:     MailStore{Timeout: Duration(20 * time.Second)},
		People:        People{Sharing: ShareNone},
		Mail:          Mail{Language: "en", PerDay: 1000, Invitations: Enter, SwitchPost: SwitchPost{Timeout: Duration(30 * time.Second)}},
		Directory:     Directory{Refresh: Duration(6 * time.Hour)},
		Subscriptions: Subscriptions{Refresh: Duration(time.Hour), FileSize: 10 << 20},
		Limits: Limits{
			ItemSize: 1 << 20, FileSize: 25 << 20, Items: 100_000, Storage: 1 << 30, Collections: 250, Participants: 1000, Occurrences: 10_000,
			SearchPeriod: 1098 * day, Concurrent: 64, ConcurrentPerUser: 8, EventStreams: 10_000, EventStreamsPerUser: 16,
		},
	}
}

// Read reads and checks the file.
func Read(file string) (*Config, error) {
	data, err := os.ReadFile(file) //nolint:gosec // the operator names it
	if err != nil {
		return nil, err
	}

	return Parse(data)
}

// Parse checks the text of a configuration.
func Parse(data []byte) (*Config, error) {
	root, bad := yamlsrc.Parse(data, yamlsrc.Limits{})
	if len(bad) > 0 {
		errs := make([]error, len(bad))
		for i, e := range bad {
			errs[i] = e
		}

		return nil, errors.Join(errs...)
	}

	if root == nil {
		return nil, errors.New("the configuration is empty")
	}

	d := decoder{}
	c := defaults()

	d.value(root, reflect.ValueOf(c).Elem(), "")

	if len(d.errs) > 0 {
		return nil, errors.Join(d.errs...)
	}

	if err := c.check(); err != nil {
		return nil, err
	}

	return c, nil
}
