package oidc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const testClient = "client-1"

var (
	keyOnce       sync.Once
	signKey, evil *rsa.PrivateKey
)

func keys(t *testing.T) (*rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	keyOnce.Do(func() {
		signKey, _ = rsa.GenerateKey(rand.Reader, 2048)
		evil, _ = rsa.GenerateKey(rand.Reader, 2048)
	})
	return signKey, evil
}

type issuer struct {
	srv   *httptest.Server
	key   *rsa.PrivateKey
	mu    sync.Mutex
	form  url.Values
	basic [2]string
	token func() (int, map[string]any)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func signed(t *testing.T, key *rsa.PrivateKey, alg string, claims map[string]any) string {
	t.Helper()
	head, _ := json.Marshal(map[string]string{"alg": alg, "kid": "k1", "typ": "JWT"})
	body, _ := json.Marshal(claims)
	msg := b64(head) + "." + b64(body)
	if alg == "none" {
		return msg + "."
	}
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return msg + "." + b64(sig)
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	k, _ := keys(t)
	i := &issuer{key: k}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"issuer": i.srv.URL, "authorization_endpoint": i.srv.URL + "/auth",
			"token_endpoint": i.srv.URL + "/token", "jwks_uri": i.srv.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": b64(k.N.Bytes()), "e": b64(big.NewInt(int64(k.E)).Bytes())}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		u, p, _ := r.BasicAuth()
		i.mu.Lock()
		i.form, i.basic = r.PostForm, [2]string{u, p}
		i.mu.Unlock()
		status, body := i.token()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body)
	})
	i.srv = httptest.NewServer(mux)
	t.Cleanup(i.srv.Close)
	return i
}

func (i *issuer) claims() map[string]any {
	return map[string]any{"iss": i.srv.URL, "aud": testClient, "sub": "sub-1", "exp": time.Now().Add(time.Hour).Unix(),
		"iat": time.Now().Unix(), "nonce": "n1", "email": "a@example.org", "name": "A"}
}

func (i *issuer) provider(t *testing.T) *Provider {
	t.Helper()
	p, err := New(context.Background(), "test", "Test", i.srv.URL, testClient, "secret-1", "https://app.example/cb")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (i *issuer) answer(tok string) {
	i.token = func() (int, map[string]any) {
		return 200, map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": tok}
	}
}

func TestNewRefusesBadIssuers(t *testing.T) {
	i := newIssuer(t)
	if _, err := New(context.Background(), "t", "T", i.srv.URL+"/missing", "c", "s", "r"); err == nil {
		t.Error("issuer without discovery accepted")
	}
	// the document names another issuer than the URL it came from
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"issuer": "https://evil.example", "authorization_endpoint": "x", "token_endpoint": "y", "jwks_uri": "z"})
	}))
	defer other.Close()
	if _, err := New(context.Background(), "t", "T", other.URL, "c", "s", "r"); err == nil {
		t.Error("issuer mismatch accepted")
	}
}

func TestAuthURLCarriesPKCE(t *testing.T) {
	i := newIssuer(t)
	p := i.provider(t)
	v := NewVerifier()
	u, err := url.Parse(p.AuthURL("state-1", "nonce-1", v))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	sum := sha256.Sum256([]byte(v))
	for k, want := range map[string]string{"state": "state-1", "nonce": "nonce-1", "client_id": testClient, "response_type": "code",
		"redirect_uri": "https://app.example/cb", "code_challenge_method": "S256", "code_challenge": b64(sum[:])} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	if !strings.Contains(q.Get("scope"), "openid") {
		t.Errorf("scope %q", q.Get("scope"))
	}
	if strings.Contains(u.String(), v) || strings.Contains(u.String(), "secret-1") {
		t.Error("the verifier or client secret leaks into the browser URL")
	}
}

func TestNewVerifierIsRandom(t *testing.T) {
	a, b := NewVerifier(), NewVerifier()
	if a == b || len(a) < 43 {
		t.Fatalf("%q %q", a, b)
	}
}

func TestExchangeSendsVerifier(t *testing.T) {
	i := newIssuer(t)
	p := i.provider(t)
	i.answer(signed(t, i.key, "RS256", i.claims()))
	c, err := p.Exchange(context.Background(), "code-1", "verifier-1", "n1")
	if err != nil {
		t.Fatal(err)
	}
	if *c != (Claims{Issuer: i.srv.URL, Subject: "sub-1", Email: "a@example.org", Name: "A"}) {
		t.Fatalf("%+v", c)
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.form.Get("code") != "code-1" || i.form.Get("code_verifier") != "verifier-1" {
		t.Fatalf("form %v", i.form)
	}
	if i.basic != [2]string{testClient, "secret-1"} && i.form.Get("client_secret") != "secret-1" {
		t.Fatalf("client not authenticated: %v %v", i.basic, i.form)
	}
}

func TestExchangeRefusesBadTokens(t *testing.T) {
	i := newIssuer(t)
	p := i.provider(t)
	_, other := keys(t)
	mod := func(k string, v any) map[string]any {
		c := i.claims()
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
		return c
	}
	for name, tok := range map[string]string{
		"wrong key":      signed(t, other, "RS256", i.claims()),
		"alg none":       signed(t, i.key, "none", i.claims()),
		"other audience": signed(t, i.key, "RS256", mod("aud", "someone-else")),
		"other issuer":   signed(t, i.key, "RS256", mod("iss", "https://evil.example")),
		"expired":        signed(t, i.key, "RS256", mod("exp", time.Now().Add(-time.Hour).Unix())),
		"nonce differs":  signed(t, i.key, "RS256", mod("nonce", "n2")),
		"nonce missing":  signed(t, i.key, "RS256", mod("nonce", nil)),
		"email a number": signed(t, i.key, "RS256", mod("email", 7)),
		"garbage":        "not.a.jwt",
	} {
		t.Run(name, func(t *testing.T) {
			i.answer(tok)
			if c, err := p.Exchange(context.Background(), "c", "v", "n1"); err == nil {
				t.Fatalf("accepted: %+v", c)
			}
		})
	}
}

func TestExchangeTokenEndpointFailures(t *testing.T) {
	i := newIssuer(t)
	p := i.provider(t)
	i.token = func() (int, map[string]any) { return 400, map[string]any{"error": "invalid_grant"} }
	if _, err := p.Exchange(context.Background(), "c", "v", "n"); err == nil || !strings.Contains(err.Error(), "oidc exchange") {
		t.Errorf("rejected code: %v", err)
	}
	i.token = func() (int, map[string]any) {
		return 200, map[string]any{"access_token": "at", "token_type": "Bearer"}
	}
	if _, err := p.Exchange(context.Background(), "c", "v", "n"); err == nil || !strings.Contains(err.Error(), "no id_token") {
		t.Errorf("missing id_token: %v", err)
	}
}
