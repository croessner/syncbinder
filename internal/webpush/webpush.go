// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package webpush sends messages to push services: Generic Event Delivery Using
// HTTP Push (RFC 8030), its encryption (RFC 8291) and the identification of the
// sender (VAPID, RFC 8292).
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Errors of the package.
var (
	ErrURL  = errors.New("the address of a push service has to be an https URL without a user")
	ErrKeys = errors.New("the keys are not those of a push subscription")
	ErrKey  = errors.New("the key has to be a private key for P-256 in PEM")
	// ErrAddress is a push service that lies in a network of its own.
	ErrAddress = errors.New("the address of the push service is not public")
)

// MaxMessage is the most octets of a message (RFC 8291, section 4).
const MaxMessage = 3993

const (
	maxURL     = 2048
	recordSize = 4096
	tokenLife  = 12 * time.Hour // at most a day (RFC 8292, section 2)
	sendTime   = 20 * time.Second
	maxRead    = 1 << 12
)

var encoding = base64.RawURLEncoding

// CheckURL refuses what cannot be the address of a push service.
func CheckURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || len(s) > maxURL || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.ContainsFunc(u.Host, func(r rune) bool { return r > 126 }) {
		return ErrURL
	}

	return nil
}

// Keys are those of a subscription; the zero value means no encryption.
type Keys struct{ Public, Auth []byte }

// ReadKeys reads keys in their usual form.
func ReadKeys(p256dh, auth string) (k Keys, err error) {
	trim := func(s string) string { return strings.TrimRight(s, "=") }

	var err1, err2, err3 error

	k.Public, err1 = encoding.DecodeString(trim(p256dh))
	k.Auth, err2 = encoding.DecodeString(trim(auth))
	_, err3 = ecdh.P256().NewPublicKey(k.Public)

	if errors.Join(err1, err2, err3) != nil || len(k.Auth) != 16 {
		return Keys{}, ErrKeys
	}

	return k, nil
}

// Encrypt encrypts a message for a subscription as one record of aes128gcm.
func Encrypt(k Keys, message []byte) ([]byte, error) {
	own, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}

	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // it never fails

	return encrypt(k, message, own, salt)
}

func encrypt(k Keys, message []byte, own *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(message) > MaxMessage {
		return nil, fmt.Errorf("a message has at most %d bytes", MaxMessage)
	}

	theirs, err := ecdh.P256().NewPublicKey(k.Public)
	if err != nil {
		return nil, ErrKeys
	}

	shared, err := own.ECDH(theirs)
	if err != nil {
		return nil, err
	}

	public := own.PublicKey().Bytes()
	info := slices.Concat([]byte("WebPush: info\x00"), k.Public, public)

	secret, err1 := hkdf.Key(sha256.New, shared, k.Auth, string(info), 32)
	key, err2 := hkdf.Key(sha256.New, secret, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, err3 := hkdf.Key(sha256.New, secret, salt, "Content-Encoding: nonce\x00", 12)

	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	out := slices.Clone(salt)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, byte(len(public))) //nolint:gosec // 65
	out = append(out, public...)

	return gcm.Seal(out, nonce, append(slices.Clone(message), 2), nil), nil // 2 ends the last record
}

// Signer identifies this server to push services.
type Signer struct {
	key *ecdsa.PrivateKey
	// Public is the key in the form in which clients need it.
	Public  string
	contact string
	private []byte
}

// ReadSigner reads the private key. contact is a mailto or https URL for the
// people who run push services; it may be empty.
func ReadSigner(data, contact string) (*Signer, error) {
	block, _ := pem.Decode([]byte(data))
	if block == nil {
		return nil, ErrKey
	}

	var key *ecdsa.PrivateKey

	if any, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		key, _ = any.(*ecdsa.PrivateKey)
	} else if key, err = x509.ParseECPrivateKey(block.Bytes); err != nil {
		return nil, ErrKey
	}

	if key == nil || key.Curve != elliptic.P256() {
		return nil, ErrKey
	}

	public, err := key.PublicKey.Bytes()
	if err != nil {
		return nil, ErrKey
	}

	private, err := key.Bytes()
	if err != nil {
		return nil, ErrKey
	}

	return &Signer{key: key, Public: encoding.EncodeToString(public), contact: contact, private: private}, nil
}

// Derive makes another key from the private one.
func (s *Signer) Derive(purpose string) []byte {
	k, _ := hkdf.Key(sha256.New, s.private, nil, "syncbinder "+purpose, 32) // it fails for longer keys only

	return k
}

// origin is the text form of an origin (RFC 6454, section 6.2).
func origin(u *url.URL) string {
	return "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443")
}

// authorization makes the header for a push service.
func (s *Signer) authorization(to *url.URL, now time.Time) (string, error) {
	claims := map[string]any{"aud": origin(to), "exp": now.Add(tokenLife).Unix()}
	if s.contact != "" {
		claims["sub"] = s.contact
	}

	body, err := json.Marshal(claims, json.Deterministic(true))
	if err != nil {
		return "", err
	}

	text := encoding.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + encoding.EncodeToString(body)
	hash := sha256.Sum256([]byte(text))

	r, t, err := ecdsa.Sign(rand.Reader, s.key, hash[:])
	if err != nil {
		return "", err
	}

	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	t.FillBytes(signature[32:])

	return "vapid t=" + text + "." + encoding.EncodeToString(signature) + ", k=" + s.Public, nil
}

// Client sends messages.
type Client struct {
	Signer *Signer // nil without identification
	Now    func() time.Time
	http   *http.Client
}

// NewClient returns a client that connects to public addresses only, and to
// those in the given networks.
func NewClient(s *Signer, networks []netip.Prefix, t *tls.Config) *Client {
	d := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		a, err := netip.ParseAddrPort(address)
		if err != nil || !public(a.Addr()) && !slices.ContainsFunc(networks, func(p netip.Prefix) bool { return p.Contains(a.Addr().Unmap()) }) {
			return ErrAddress
		}

		return nil
	}}

	return &Client{Signer: s, Now: time.Now, http: &http.Client{
		Timeout: sendTime,
		// No proxy: it would connect to where this server must not.
		Transport: &http.Transport{DialContext: d.DialContext, TLSClientConfig: t, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 4, IdleConnTimeout: time.Minute, TLSHandshakeTimeout: 10 * time.Second},
		// A push service does not redirect.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// special are networks that lead to nobody on the internet, or to somebody
// else than it seems.
var special = func() (all []netip.Prefix) {
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "fec0::/10",
	} {
		all = append(all, netip.MustParsePrefix(p))
	}

	return all
}()

func public(a netip.Addr) bool {
	a = a.Unmap()

	return a.IsGlobalUnicast() && !a.IsPrivate() && a.Zone() == "" && !slices.ContainsFunc(special, func(p netip.Prefix) bool { return p.Contains(a) })
}

// Close ends the connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// Result is what became of a message.
type Result struct {
	// Sent says that the push service took it, Gone that the subscription ended
	// or cannot work.
	Sent, Gone bool
	// After is how long the push service wants to be left alone.
	After time.Duration
	// Cause is for the log; it has nothing of the address.
	Cause string
}

// Send sends a message, which the push service keeps for a while. An urgent one
// reaches a device that sleeps, too.
func (c *Client) Send(ctx context.Context, to string, k Keys, message []byte, life time.Duration, urgent bool) Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, nil)
	if err != nil || CheckURL(to) != nil {
		return Result{Gone: true, Cause: "address"}
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("TTL", strconv.Itoa(int(life/time.Second)))
	req.Header.Set("Urgency", "normal")

	if urgent {
		req.Header.Set("Urgency", "high")
	}

	if len(k.Public) > 0 {
		if message, err = Encrypt(k, message); err != nil {
			return Result{Gone: true, Cause: "encryption"}
		}

		req.Header.Set("Content-Encoding", "aes128gcm")
	}

	if c.Signer != nil {
		a, err := c.Signer.authorization(req.URL, c.Now())
		if err != nil {
			return Result{Cause: "signature"}
		}

		req.Header.Set("Authorization", a)
	}

	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(message)), int64(len(message))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(message)), nil }

	res, err := c.http.Do(req)

	switch {
	case errors.Is(err, ErrAddress):
		return Result{Gone: true, Cause: "address"}
	case err != nil:
		return Result{Cause: "connection"}
	}

	defer func() { _ = res.Body.Close() }()

	_, _ = io.CopyN(io.Discard, res.Body, maxRead)

	return resultOf(res, c.Now())
}

func resultOf(res *http.Response, now time.Time) Result {
	out := Result{Cause: strconv.Itoa(res.StatusCode)}

	switch s := res.StatusCode; {
	case s >= 200 && s < 300:
		out.Sent = true
	case s == http.StatusTooManyRequests || s == http.StatusRequestTimeout || s >= 500:
		v := res.Header.Get("Retry-After")
		if n, err := strconv.ParseUint(v, 10, 31); err == nil {
			out.After = time.Duration(n) * time.Second
		} else if at, err := http.ParseTime(v); err == nil {
			out.After = max(0, at.Sub(now))
		}
	default:
		out.Gone = true
	}

	return out
}
