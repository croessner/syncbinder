package nauthilus

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// OAuthConfig configures the introspection path.
type OAuthConfig struct {
	// URL is the https introspection endpoint.
	URL string
	// TLS verifies the server; nil uses the system roots.
	TLS *tls.Config
	// ClientID and ClientSecret authenticate SyncBinder with
	// client_secret_basic (RFC 6749 §2.3.1).
	ClientID, ClientSecret string
	// AccountClaim names the claim that holds the account ID.
	AccountClaim string
	// Issuer, when set, must match the one that the answer names. It may name
	// none (RFC 7662 section 2.2): then it is the word of the login server alone.
	Issuer string
	// Resources are the audiences the token may be meant for; one of them must
	// be in it.
	Resources []string
	// WithoutResource also accepts the token of a person that is bound to no
	// resource at all. The login server then decides alone which programs' tokens
	// it reports as active to ClientID.
	WithoutResource bool
	// Now is the clock; default time.Now.
	Now func() time.Time
}

// OAuth checks access tokens.
type OAuth struct {
	c      OAuthConfig
	client *http.Client
	auth   string
}

// maxIntrospectionBytes bounds an introspection response.
const maxIntrospectionBytes = 64 << 10

// NewOAuth prepares the introspection client.
func NewOAuth(c OAuthConfig) (*OAuth, error) {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" {
		return nil, errors.New("nauthilus: the introspection URL must use https")
	}

	if c.ClientID == "" || c.ClientSecret == "" || c.AccountClaim == "" || len(c.Resources) == 0 {
		return nil, errors.New("nauthilus: introspection needs a client ID, a client secret, an account claim and a resource")
	}

	if c.Now == nil {
		c.Now = time.Now
	}

	tr := &http.Transport{
		TLSClientConfig: c.TLS, Proxy: nil, ForceAttemptHTTP2: true,
		MaxIdleConnsPerHost: 8, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
	}
	if tr.TLSClientConfig != nil {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	}

	// RFC 6749 §2.3.1: both parts are form-encoded before Basic encoding.
	req := &http.Request{Header: http.Header{}}
	req.SetBasicAuth(url.QueryEscape(c.ClientID), url.QueryEscape(c.ClientSecret))

	return &OAuth{
		c:    c,
		auth: req.Header.Get("Authorization"),
		client: &http.Client{
			Transport: tr,
			// A redirect could carry the token elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Close releases idle connections.
func (o *OAuth) Close() { o.client.CloseIdleConnections() }

// Check introspects token; ctx bounds the call. The caller decides about the
// scopes, which it finds in the Verdict.
func (o *OAuth) Check(ctx context.Context, token string) Verdict {
	body := url.Values{"token": {token}, "token_type_hint": {"access_token"}}.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.c.URL, strings.NewReader(body))
	if err != nil {
		return unavailable(CauseUnavailable)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", o.auth)

	resp, err := o.client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return unavailable(CauseTimeout)
		}

		return unavailable(CauseUnavailable)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return unavailable(CauseServiceAuth)
	case resp.StatusCode != http.StatusOK:
		return unavailable(CauseUnavailable)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxIntrospectionBytes+1))
	if err != nil {
		return unavailable(CauseUnavailable)
	}

	if len(raw) > maxIntrospectionBytes {
		return unavailable(CauseContract)
	}

	return o.decide(raw)
}

// claims are the RFC 7662 §2.2 members SyncBinder reads.
type claims struct {
	Active    *bool           `json:"active"`
	TokenType string          `json:"token_type"`
	Exp       *json.Number    `json:"exp"`
	Nbf       *json.Number    `json:"nbf"`
	Iss       string          `json:"iss"`
	Aud       json.RawMessage `json:"aud"`
	Azp       *string         `json:"azp"`
	ClientID  json.RawMessage `json:"client_id"`
	Resource  json.RawMessage `json:"resource"`
	Scope     string          `json:"scope"`
}

func (o *OAuth) decide(raw []byte) Verdict {
	var c claims

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	if err := dec.Decode(&c); err != nil || c.Active == nil {
		return unavailable(CauseContract)
	}

	if !*c.Active {
		return invalid(CauseInactive)
	}

	if v := o.checkClaims(c); v != nil {
		return *v
	}

	account, ok := claimString(raw, o.c.AccountClaim)
	if !ok || !validAccount(account) {
		return unavailable(CauseContract)
	}

	// The subject is the stable identifier at the time of the login. A token
	// without one belongs to no person.
	subject, ok := claimString(raw, "sub")
	if !ok || !validAccount(subject) {
		return invalid(CauseNoUniqueID)
	}

	client, ok := claimString(raw, "client_id")
	if !ok {
		client, _ = claimString(raw, "azp")
	}

	v := Verdict{Result: OK, Account: account, UniqueID: subject, Client: client, Scopes: strings.Fields(c.Scope), Cause: CauseOK}

	if c.Exp != nil {
		if at, err := c.Exp.Float64(); err == nil {
			v.Expires = time.Unix(int64(at), 0)
		}
	}

	return v
}

// checkClaims checks type, validity period, issuer and audience.
func (o *OAuth) checkClaims(c claims) *Verdict {
	now := o.c.Now().Unix()

	fail := func(r Result, cause string) *Verdict { return &Verdict{Result: r, Cause: cause} }

	switch {
	case c.TokenType != "" && !strings.EqualFold(c.TokenType, "Bearer"):
		return fail(Invalid, CauseWrongTokenType)
	case c.Exp != nil && !before(now, *c.Exp, true):
		return fail(Invalid, CauseExpired)
	case c.Nbf != nil && before(now, *c.Nbf, false):
		return fail(Invalid, CauseNotYetValid)
	case o.c.Issuer != "" && c.Iss != "" && c.Iss != o.c.Issuer:
		return fail(Invalid, CauseWrongIssuer)
	case !audience(c.Aud, o.c.Resources) && (!o.c.WithoutResource || !unbound(c)):
		return fail(Invalid, CauseWrongAudience)
	}

	return nil
}

// before reports now < t; a malformed time counts as expired (exp) or
// not yet valid (nbf).
func before(now int64, t json.Number, exp bool) bool {
	v, err := t.Float64()
	if err != nil {
		return !exp
	}

	return float64(now) < v
}

// audiences reads a string or an array of strings; anything else has none.
func audiences(raw json.RawMessage) []string {
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return []string{one}
	}

	var many []string
	if json.Unmarshal(raw, &many) != nil {
		return nil
	}

	return many
}

// audience tells whether one of want is among the audiences.
func audience(raw json.RawMessage, want []string) bool {
	return slices.ContainsFunc(audiences(raw), func(a string) bool { return slices.Contains(want, a) })
}

// unbound tells whether a person's token is meant for no resource (RFC 8707):
// its only audience is the program that got it, named in azp. Nauthilus gives
// the tokens of services a client_id and those of persons none. A token for
// another resource names it and is never unbound.
func unbound(c claims) bool {
	aud := audiences(c.Aud)
	if len(aud) == 0 || aud[0] == "" || len(c.ClientID) > 0 || len(c.Resource) > 0 {
		return false
	}

	program := aud[0]
	if c.Azp != nil {
		program = *c.Azp
	} else if len(aud) > 1 {
		return false
	}

	return !slices.ContainsFunc(aud, func(a string) bool { return a != program })
}

// claimString returns a string claim by name.
func claimString(raw []byte, name string) (string, bool) {
	var all map[string]json.RawMessage
	if json.Unmarshal(raw, &all) != nil {
		return "", false
	}

	var s string
	if v, ok := all[name]; !ok || json.Unmarshal(v, &s) != nil {
		return "", false
	}

	return s, true
}
