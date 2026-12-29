// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package credfile reads the files with secrets and certificates that the
// configuration names.
package credfile

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/croessner/syncbinder/internal/config"
)

// MaxBytes bounds a file.
const MaxBytes = 1 << 20

// ReadFile reads a regular file. Its errors never carry the contents.
func ReadFile(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // the configuration names it
	if err != nil {
		return nil, errors.New("cannot open the file")
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > MaxBytes {
		return nil, errors.New("not a regular file within the size limit")
	}

	b := make([]byte, fi.Size())
	if _, err := f.ReadAt(b, 0); err != nil && fi.Size() > 0 {
		return nil, errors.New("cannot read the file")
	}

	return b, nil
}

// Secret reads a value of one line. setting is its name for the error.
func Secret(path, setting string) (string, error) {
	b, err := ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", setting, err)
	}

	v := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if v == "" || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", fmt.Errorf("%s: empty or not a single line", setting)
	}

	return v, nil
}

func pool(file string) (*x509.CertPool, error) {
	ca, err := ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("ca file: %w", err)
	}

	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(ca) {
		return nil, errors.New("ca file: no certificate")
	}

	return p, nil
}

// Client is the TLS configuration for connections to another service. Without
// settings it trusts the certificate authorities of the system.
func Client(c *config.ClientTLS, serverName string) (*tls.Config, error) {
	t := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
	if c == nil {
		return t, nil
	}

	if c.ServerName != "" {
		t.ServerName = c.ServerName
	}

	if c.CAFile != "" {
		p, err := pool(c.CAFile)
		if err != nil {
			return nil, err
		}

		t.RootCAs = p
	}

	if c.CertFile != "" {
		cert, err := LoadCertificate(c.CertFile, c.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("client certificate: %w", err)
		}

		t.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return cert.current(), nil }
	}

	return t, nil
}

// Server is the TLS configuration of a listener.
func Server(c *config.ServerTLS) (*tls.Config, error) {
	cert, err := LoadCertificate(c.CertFile, c.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("server certificate: %w", err)
	}

	t := &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return cert.current(), nil }}

	if c.ClientCAFile != "" {
		if t.ClientCAs, err = pool(c.ClientCAFile); err != nil {
			return nil, err
		}

		t.ClientAuth = tls.RequireAndVerifyClientCert
	}

	return t, nil
}
