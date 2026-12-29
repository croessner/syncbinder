// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package webpush

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func decode(t *testing.T, s string) []byte {
	t.Helper()

	raw, err := encoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

// TestExample is the example of RFC 8291, appendix A.
func TestExample(t *testing.T) {
	k, err := ReadKeys("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", "BTBZMqHH6r4Tts7J_aSIgg")
	if err != nil {
		t.Fatal(err)
	}

	own, err := ecdh.P256().NewPrivateKey(decode(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}

	got, err := encrypt(k, []byte("When I grow up, I want to be a watermelon"), own, decode(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}

	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if s := encoding.EncodeToString(got); s != want {
		t.Error(s)
	}
}

func signer(t *testing.T) *Signer {
	t.Helper()

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	raw, _ := x509.MarshalPKCS8PrivateKey(key)

	s, err := ReadSigner(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})), "mailto:admin@example.org")
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func TestSend(t *testing.T) {
	var (
		status = 201
		got    *http.Request
	)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r

		w.Header().Set("Retry-After", "30")
		w.WriteHeader(status)
	}))
	defer srv.Close()

	c := NewClient(signer(t), []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		&tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs})
	defer c.Close()

	if r := c.Send(t.Context(), srv.URL+"/x", Keys{}, []byte("{}"), time.Hour, true); !r.Sent {
		t.Fatal(r)
	}

	if got.Header.Get("TTL") != "3600" || got.Header.Get("Content-Type") != "application/json" {
		t.Error(got.Header)
	}

	token, key, _ := strings.Cut(strings.TrimPrefix(got.Header.Get("Authorization"), "vapid t="), ", k=")
	parts := strings.Split(token, ".")
	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signature := decode(t, parts[2])

	if key != c.Signer.Public || !ecdsa.Verify(&c.Signer.key.PublicKey, hash[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Error(got.Header.Get("Authorization"))
	}

	var claims map[string]any
	if err := json.Unmarshal(decode(t, parts[1]), &claims); err != nil || claims["aud"] != srv.URL || claims["sub"] != "mailto:admin@example.org" {
		t.Error(claims, err)
	}

	for s, want := range map[int]Result{429: {After: 30 * time.Second, Cause: "429"}, 410: {Gone: true, Cause: "410"}, 302: {Gone: true, Cause: "302"}} {
		status = s

		if r := c.Send(t.Context(), srv.URL, Keys{}, nil, 0, false); r != want {
			t.Error(r)
		}
	}

	if r := NewClient(nil, nil, nil).Send(t.Context(), srv.URL, Keys{}, nil, 0, false); !r.Gone || r.Cause != "address" {
		t.Error("a local address is reached:", r)
	}
}

func TestChecks(t *testing.T) {
	for _, s := range []string{"http://example.org", "https://", "https://a:b@example.org/", "x", "https://example.org/#x"} {
		if CheckURL(s) == nil {
			t.Error(s)
		}
	}

	if _, err := ReadKeys("AAAA", "BTBZMqHH6r4Tts7J_aSIgg"); err == nil {
		t.Error("a key that is no point")
	}

	for a, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true, "10.0.0.1": false, "127.0.0.1": false, "169.254.169.254": false, "::1": false, "fd00::1": false,
		"100.64.0.1": false, "::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "fe80::1": false, "0.0.0.0": false, "224.0.0.1": false,
	} {
		if public(netip.MustParseAddr(a)) != want {
			t.Error(a)
		}
	}
}
