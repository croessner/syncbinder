package nauthilus

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/testpki"
)

var testNow = time.Unix(1_800_000_000, 0)

// startIntrospection serves body with status at /introspect over TLS and
// records the last request's form and Authorization header.
func startIntrospection(t *testing.T, status int, body string) (*OAuth, *http.Request, *atomic.Int32) {
	t.Helper()

	ca := testpki.NewCA(t, "id CA")
	leaf := ca.Server(t, "id.example.test")
	seen := &http.Request{}
	redirected := &atomic.Int32{}

	mux := http.NewServeMux()
	mux.HandleFunc("/introspect", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		*seen = *r.Clone(context.Background())

		if status == http.StatusFound {
			http.Redirect(w, r, "/elsewhere", status)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { redirected.Add(1) })

	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{leaf.Cert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	o, err := NewOAuth(OAuthConfig{
		URL: srv.URL + "/introspect", TLS: &tls.Config{RootCAs: ca.Pool(), ServerName: "id.example.test", MinVersion: tls.VersionTLS12},
		ClientID: "switch post", ClientSecret: "s:ecret", AccountClaim: "username",
		Issuer: "https://id.example.test", Resources: []string{"https://dav.example.test/", "submission"},
		Now: func() time.Time { return testNow },
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(o.Close)

	return o, seen, redirected
}

func introspect(o *OAuth) Verdict {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	return o.Check(ctx, "tok-123")
}

const goodClaims = `"active":true,"token_type":"Bearer","sub":"u-anna","username":"anna@example.test","iss":"https://id.example.test","aud":"submission","scope":"openid mail.submit","exp":1800000600,"nbf":1799999000`

func TestOAuthDecisions(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   Verdict
	}{
		"active":                {200, "{" + goodClaims + "}", Verdict{Result: OK, Account: "anna@example.test", UniqueID: "u-anna", Cause: CauseOK}},
		"audience array":        {200, "{" + strings.Replace(goodClaims, `"aud":"submission"`, `"aud":["api","submission"]`, 1) + "}", Verdict{Result: OK, Account: "anna@example.test", UniqueID: "u-anna", Cause: CauseOK}},
		"inactive":              {200, `{"active":false}`, Verdict{Result: Invalid, Cause: CauseInactive}},
		"expired":               {200, "{" + strings.Replace(goodClaims, "1800000600", "1800000000", 1) + "}", Verdict{Result: Invalid, Cause: CauseExpired}},
		"not yet valid":         {200, "{" + strings.Replace(goodClaims, "1799999000", "1800000001", 1) + "}", Verdict{Result: Invalid, Cause: CauseNotYetValid}},
		"other issuer":          {200, "{" + strings.Replace(goodClaims, "https://id.example.test", "https://evil.example", 1) + "}", Verdict{Result: Invalid, Cause: CauseWrongIssuer}},
		"no issuer":             {200, "{" + strings.Replace(goodClaims, `"iss":"https://id.example.test",`, "", 1) + "}", Verdict{Result: OK, Account: "anna@example.test", UniqueID: "u-anna", Cause: CauseOK}},
		"other audience":        {200, "{" + strings.Replace(goodClaims, `"aud":"submission"`, `"aud":"api"`, 1) + "}", Verdict{Result: Invalid, Cause: CauseWrongAudience}},
		"other token type":      {200, "{" + strings.Replace(goodClaims, `"Bearer"`, `"refresh_token"`, 1) + "}", Verdict{Result: Invalid, Cause: CauseWrongTokenType}},
		"no subject":            {200, "{" + strings.Replace(goodClaims, `"sub":"u-anna",`, "", 1) + "}", Verdict{Result: Invalid, Cause: CauseNoUniqueID}},
		"no account claim":      {200, "{" + strings.Replace(goodClaims, `"username":"anna@example.test",`, "", 1) + "}", Verdict{Result: Unavailable, Cause: CauseContract}},
		"numeric account claim": {200, "{" + strings.Replace(goodClaims, `"anna@example.test"`, `42`, 1) + "}", Verdict{Result: Unavailable, Cause: CauseContract}},
		"no active member":      {200, `{"sub":"u-anna"}`, Verdict{Result: Unavailable, Cause: CauseContract}},
		"not JSON":              {200, `<html>`, Verdict{Result: Unavailable, Cause: CauseContract}},
		"oversized":             {200, `{"active":true,"x":"` + strings.Repeat("a", maxIntrospectionBytes) + `"}`, Verdict{Result: Unavailable, Cause: CauseContract}},
		"server error":          {500, `{}`, Verdict{Result: Unavailable, Cause: CauseUnavailable}},
		"client refused":        {401, `{"error":"invalid_client"}`, Verdict{Result: Unavailable, Cause: CauseServiceAuth}},
	} {
		o, _, _ := startIntrospection(t, tc.status, tc.body)
		if got := introspect(o); !same(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestOAuthWithoutResource(t *testing.T) {
	const aud = `"aud":"submission"`

	for name, tc := range map[string]struct {
		claims string
		ok     bool
	}{
		"only audience":          {`"aud":"app"`, true},
		"program in azp":         {`"aud":["app"],"azp":"app"`, true},
		"own resource":           {`"aud":["app","submission"],"azp":"app"`, true},
		"other resource":         {`"aud":["app","https://other.example.test/"],"azp":"app"`, false},
		"other resource, no azp": {`"aud":["app","https://other.example.test/"]`, false},
		"resource alone":         {`"aud":"https://other.example.test/","azp":"app"`, false},
		"resource claim":         {`"aud":"app","azp":"app","resource":"https://other.example.test/"`, false},
		"service":                {`"aud":"app","azp":"app","client_id":"app"`, false},
		"empty program":          {`"aud":"app","azp":""`, false},
		"empty audience":         {`"aud":""`, false},
		"no audience":            {`"azp":"app"`, false},
		"empty list":             {`"aud":[],"azp":"app"`, false},
	} {
		o, _, _ := startIntrospection(t, 200, "{"+strings.Replace(goodClaims, aud, tc.claims, 1)+"}")
		o.c.WithoutResource = true

		if got := introspect(o); (got.Result == OK) != tc.ok || !tc.ok && got.Cause != CauseWrongAudience {
			t.Errorf("%s: %+v, want ok %v", name, got, tc.ok)
		}
	}

	// Without the switch, no such token is good.
	o, _, _ := startIntrospection(t, 200, "{"+strings.Replace(goodClaims, aud, `"aud":"app","azp":"app"`, 1)+"}")
	if got := introspect(o); got.Cause != CauseWrongAudience {
		t.Errorf("switched off: %+v", got)
	}
}

func TestOAuthRequest(t *testing.T) {
	o, seen, _ := startIntrospection(t, 200, "{"+goodClaims+"}")
	introspect(o)

	if seen.Method != http.MethodPost || seen.PostForm.Get("token") != "tok-123" || seen.PostForm.Get("token_type_hint") != "access_token" ||
		seen.URL.RawQuery != "" {
		t.Fatalf("request: %s %v %q", seen.Method, seen.PostForm, seen.URL.RawQuery)
	}

	// RFC 6749 §2.3.1: id and secret form-encoded, then Basic.
	if u, p, ok := seen.BasicAuth(); !ok || u != "switch+post" || p != "s%3Aecret" {
		t.Fatalf("client authentication: %q %q", u, p)
	}

	o, _, redirected := startIntrospection(t, http.StatusFound, "")
	if got := introspect(o); got.Result != Unavailable || redirected.Load() != 0 {
		t.Fatalf("redirect followed: %+v %d", got, redirected.Load())
	}
}

func TestOAuthOutages(t *testing.T) {
	o, _, _ := startIntrospection(t, 200, "{}")

	// A foreign CA is never trusted.
	o.client.Transport.(*http.Transport).TLSClientConfig.RootCAs = testpki.NewCA(t, "other").Pool()
	if got := introspect(o); got.Result != Unavailable {
		t.Fatalf("foreign certificate: %+v", got)
	}

	for name, c := range map[string]OAuthConfig{
		"plaintext":   {URL: "http://id.example.test/i", ClientID: "c", ClientSecret: "s", AccountClaim: "sub", Resources: []string{"r"}},
		"no secret":   {URL: "https://id.example.test/i", ClientID: "c", AccountClaim: "sub", Resources: []string{"r"}},
		"no claim":    {URL: "https://id.example.test/i", ClientID: "c", ClientSecret: "s"},
		"no resource": {URL: "https://id.example.test/i", ClientID: "c", ClientSecret: "s", AccountClaim: "sub"},
		"bad URL":     {URL: "://", ClientID: "c", ClientSecret: "s", AccountClaim: "sub", Resources: []string{"r"}},
		"empty conf":  {},
	} {
		if _, err := NewOAuth(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	slow := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(time.Second) }))
	defer slow.Close()

	so, err := NewOAuth(OAuthConfig{URL: slow.URL, TLS: slow.Client().Transport.(*http.Transport).TLSClientConfig, ClientID: "c", ClientSecret: "s", AccountClaim: "sub", Resources: []string{"r"}})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	if got := so.Check(ctx, "t"); !same(got, Verdict{Result: Unavailable, Cause: CauseTimeout}) {
		t.Fatalf("slow: %+v", got)
	}
}

func TestOAuthScopes(t *testing.T) {
	o, _, _ := startIntrospection(t, 200, "{"+goodClaims+"}")

	if v := introspect(o); len(v.Scopes) != 2 || v.Scopes[1] != "mail.submit" || v.Expires.Unix() != 1800000600 {
		t.Fatalf("token facts: %+v", v)
	}
}
