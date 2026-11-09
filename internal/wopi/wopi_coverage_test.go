package wopi

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	proofOnce sync.Once
	cur, old  *rsa.PrivateKey
)

func proofKeys(t *testing.T) (*rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	proofOnce.Do(func() {
		cur, _ = rsa.GenerateKey(rand.Reader, 2048)
		old, _ = rsa.GenerateKey(rand.Reader, 2048)
	})
	return cur, old
}

func ticksOf(at time.Time) int64 { return ticksAtUnix + at.UnixMicro()*10 }

func sign(t *testing.T, k *rsa.PrivateKey, token, url string, ticks int64) string {
	t.Helper()
	sum := sha256.Sum256(Message(token, url, ticks))
	b, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestMessageFormat(t *testing.T) {
	m := Message("tok", "https://x/Wopi", 7)
	if got := binary.BigEndian.Uint32(m); got != 3 || string(m[4:7]) != "tok" {
		t.Fatalf("token part: %x", m)
	}
	const u = "HTTPS://X/WOPI"
	if got := binary.BigEndian.Uint32(m[7:]); int(got) != len(u) || string(m[11:11+len(u)]) != u {
		t.Fatalf("url must be upper case: %s", m[11:])
	}
	rest := m[11+len(u):]
	if binary.BigEndian.Uint32(rest) != 8 || binary.BigEndian.Uint64(rest[4:]) != 7 {
		t.Fatalf("ticks part: %x", rest)
	}
}

func TestVerifyWithoutKeysPasses(t *testing.T) {
	if err := (&Discovery{}).Verify("t", "u", "garbage", "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyProof(t *testing.T) {
	k1, k2 := proofKeys(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	const token, url = "access-token", "https://tildoc.example/wopi/files/1"
	d := &Discovery{keys: []*rsa.PublicKey{&k1.PublicKey, &k2.PublicKey}}
	one := &Discovery{keys: []*rsa.PublicKey{&k1.PublicKey}}
	ts := ticksOf(now)
	stamp := strconv.FormatInt(ts, 10)

	for name, tc := range map[string]struct {
		d                 *Discovery
		token, url, stamp string
		proof, proofOld   string
		now               time.Time
		ok                bool
	}{
		"current key":          {d, token, url, stamp, sign(t, k1, token, url, ts), "", now, true},
		"url case ignored":     {d, token, "HTTPS://TILDOC.EXAMPLE/WOPI/FILES/1", stamp, sign(t, k1, token, url, ts), "", now, true},
		"sender rotated: old":  {d, token, url, stamp, "", sign(t, k1, token, url, ts), now, true},
		"we are behind":        {d, token, url, stamp, sign(t, k2, token, url, ts), "", now, true},
		"old in the old slot":  {d, token, url, stamp, "", sign(t, k2, token, url, ts), now, false},
		"second key absent":    {one, token, url, stamp, sign(t, k2, token, url, ts), "", now, false},
		"other token":          {d, "other", url, stamp, sign(t, k1, token, url, ts), "", now, false},
		"other url":            {d, token, url + "/contents", stamp, sign(t, k1, token, url, ts), "", now, false},
		"signature not base64": {d, token, url, stamp, "***", "", now, false},
		"empty signatures":     {d, token, url, stamp, "", "", now, false},
		"bad timestamp":        {d, token, url, "soon", sign(t, k1, token, url, ts), "", now, false},
		"before the epoch":     {d, token, url, "5", sign(t, k1, token, url, 5), "", now, false},
		"edge of the window":   {d, token, url, stamp, sign(t, k1, token, url, ts), "", now.Add(proofWindow), true},
		"too old":              {d, token, url, stamp, sign(t, k1, token, url, ts), "", now.Add(proofWindow + time.Second), false},
		"from the future":      {d, token, url, stamp, sign(t, k1, token, url, ts), "", now.Add(-proofWindow - time.Second), false},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.d.Verify(tc.token, tc.url, tc.stamp, tc.proof, tc.proofOld, tc.now)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok = %v", err, tc.ok)
			}
		})
	}
}

const miniDiscovery = `<wopi-discovery><net-zone><app>
<action ext="DOCX" name="edit" urlsrc="https://attacker.example/edit?x=1"/>
<action ext="docx" name="view" urlsrc="https://attacker.example/view"/>
<action ext="" name="edit" urlsrc="https://x/none"/>
<action ext="bad" name="edit" urlsrc="not-absolute"/>
</app></net-zone></wopi-discovery>`

func TestParseKeepsOnlyPaths(t *testing.T) {
	d, err := Parse([]byte(miniDiscovery))
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := d.ActionPath("docx", true, false); !ok || p != "/edit" {
		t.Fatalf("%q %v: origin and query must be dropped", p, ok)
	}
	if _, ok := d.ActionPath("bad", true, false); ok {
		t.Fatal("relative url accepted")
	}
	if got := fmt.Sprint(d.Extensions()); got != "[docx]" {
		t.Fatalf("extensions %s", got)
	}
}

func TestParseRefuses(t *testing.T) {
	for name, in := range map[string]string{
		"not xml":    "{",
		"no actions": `<wopi-discovery></wopi-discovery>`,
		"only bad":   `<wopi-discovery><net-zone><app><action ext="" name="edit" urlsrc="https://x/y"/></app></net-zone></wopi-discovery>`,
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestPublicKeyRefuses(t *testing.T) {
	enc := func(b ...byte) string { return base64.StdEncoding.EncodeToString(b) }
	for name, tc := range map[string][2]string{
		"empty":        {"", ""},
		"bad modulus":  {"***", enc(1, 0, 1)},
		"bad exponent": {enc(1), "***"},
		"exponent 1":   {enc(1), enc(1)},
		"huge":         {enc(1), base64.StdEncoding.EncodeToString(new(big.Int).Lsh(big.NewInt(1), 40).Bytes())},
	} {
		if _, err := publicKey(tc[0], tc[1]); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	k, err := publicKey(enc(1, 2), enc(1, 0, 1))
	if err != nil || k.E != 65537 {
		t.Fatalf("%v %+v", err, k)
	}
}

func TestActionPathPrefersTheRightAction(t *testing.T) {
	d := &Discovery{actions: map[string]map[string]string{
		"all":  {"edit": "/e", "view": "/v", "editnew": "/n"},
		"view": {"view": "/v"},
		"edit": {"edit": "/e"},
	}}
	for _, tc := range []struct {
		ext          string
		write, empty bool
		want         string
		ok           bool
	}{
		{"all", true, false, "/e", true},
		{"all", true, true, "/n", true},
		{"all", false, true, "/v", true},
		{"all", false, false, "/v", true},
		{"view", true, false, "/v", true},
		{"edit", false, false, "/e", true},
		{"none", true, false, "", false},
	} {
		if got, ok := d.ActionPath(tc.ext, tc.write, tc.empty); got != tc.want || ok != tc.ok {
			t.Errorf("%+v: %q %v", tc, got, ok)
		}
	}
}

// fakeServer serves the discovery and counts the requests.
type fakeServer struct {
	srv    *httptest.Server
	hits   atomic.Int32
	status atomic.Int32
	path   atomic.Value
}

func newServer(t *testing.T) *fakeServer {
	t.Helper()
	f := &fakeServer{}
	f.status.Store(200)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.path.Store(r.URL.Path)
		if s := int(f.status.Load()); s != 200 {
			w.WriteHeader(s)
			return
		}
		fmt.Fprint(w, miniDiscovery)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestClientCachesAndRefreshes(t *testing.T) {
	f := newServer(t)
	c := NewClient(f.srv.URL + "/")
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	ctx := context.Background()
	if _, err := c.Get(ctx); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.path.Load().(string); p != "/hosting/discovery" {
		t.Fatalf("path %q", p)
	}
	now = now.Add(refreshAfter - time.Second)
	if _, err := c.Get(ctx); err != nil || f.hits.Load() != 1 {
		t.Fatalf("not cached: %v, %d hits", err, f.hits.Load())
	}
	now = now.Add(2 * time.Second)
	if _, err := c.Get(ctx); err != nil || f.hits.Load() != 2 {
		t.Fatalf("not refreshed: %v, %d hits", err, f.hits.Load())
	}
}

func TestClientRefreshIsThrottled(t *testing.T) {
	f := newServer(t)
	c := NewClient(f.srv.URL)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	ctx := context.Background()
	c.Get(ctx)
	if _, err := c.Refresh(ctx); err != nil || f.hits.Load() != 1 {
		t.Fatalf("%v, %d hits: forged proofs must not cause a fetch per request", err, f.hits.Load())
	}
	now = now.Add(retryAfter + time.Second)
	if _, err := c.Refresh(ctx); err != nil || f.hits.Load() != 2 {
		t.Fatalf("%v, %d hits", err, f.hits.Load())
	}
}

func TestClientKeepsLastKnownState(t *testing.T) {
	f := newServer(t)
	c := NewClient(f.srv.URL)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	ctx := context.Background()
	first, err := c.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.status.Store(500)
	now = now.Add(2 * refreshAfter)
	got, err := c.Get(ctx)
	if err != nil || got != first {
		t.Fatalf("%v: last state must stay in use", err)
	}
}

func TestClientWithoutStateReportsFailure(t *testing.T) {
	f := newServer(t)
	f.status.Store(503)
	c := NewClient(f.srv.URL)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	ctx := context.Background()
	if _, err := c.Get(ctx); err == nil {
		t.Fatal("no error")
	}
	if _, err := c.Get(ctx); err == nil || f.hits.Load() != 1 {
		t.Fatalf("%v, %d hits: retries must wait", err, f.hits.Load())
	}
	f.status.Store(200)
	now = now.Add(retryAfter + time.Second)
	if _, err := c.Get(ctx); err != nil {
		t.Fatal(err)
	}
}
