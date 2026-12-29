package pgpool

import (
	"crypto/tls"
	"testing"
)

func TestOnlyThisComputerNeedsNoTLS(t *testing.T) {
	verified := func(name string) *tls.Config { return &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12} }

	for _, c := range []struct {
		host string
		tls  *tls.Config
		ok   bool
	}{
		{"/run/postgresql", nil, true},
		{"localhost", nil, true},
		{"127.0.0.1", nil, true},
		{"::1", nil, true},
		{"db.example.com", nil, false},
		{"192.0.2.1", nil, false},
		{"db.example.com", verified("db.example.com"), true},
		{"db.example.com", verified("other.example.com"), false},
		{"localhost", verified("other.example.com"), false},
		{"/run/postgresql", verified("/run/postgresql"), false},
	} {
		_, err := Config{Host: c.host, Port: 5432, Database: "d", User: "u", TLS: c.tls, PoolSize: 1}.Pool()
		if (err == nil) != c.ok {
			t.Errorf("%s with TLS %v: %v", c.host, c.tls != nil, err)
		}
	}
}
