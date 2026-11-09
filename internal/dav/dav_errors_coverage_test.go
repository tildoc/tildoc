package dav_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/core"
	"github.com/tildoc/tildoc/internal/dav"
	"github.com/tildoc/tildoc/internal/testutil"
	"github.com/tildoc/tildoc/internal/vfs"
)

type davFix struct {
	env  *testutil.Env
	p    *core.Principal
	ts   *httptest.Server
	c    *dc
	ctx  context.Context
	host string
}

func newDavFix(t *testing.T) *davFix {
	t.Helper()
	env := testutil.New(t)
	ctx := context.Background()
	if _, err := env.Svc.SetupAdmin(ctx, "alice", "alicepass", ""); err != nil {
		t.Fatal(err)
	}
	p, err := env.Svc.Authenticate(ctx, "alice", "alicepass")
	if err != nil {
		t.Fatal(err)
	}
	p.Via = "session"
	_, secret, err := env.Svc.CreateAccessKey(ctx, p, "dav", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := dav.New(vfs.New(env.Svc), slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	mux := http.NewServeMux()
	mux.Handle(dav.Prefix+"/", h)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return &davFix{env: env, p: p, ts: ts, ctx: ctx, c: &dc{t: t, base: ts.URL, user: "alice", pass: secret},
		host: strings.TrimPrefix(ts.URL, "http://")}
}

func TestMoveCopyDestinationRules(t *testing.T) {
	t.Parallel()
	f := newDavFix(t)
	f.c.want("PUT", "/alice/a.txt", "a", nil, 201)
	f.c.want("PUT", "/alice/b.txt", "b", nil, 201)
	local := f.ts.URL + dav.Prefix
	for name, tc := range map[string]struct {
		method, src string
		hdr         map[string]string
		want        int
	}{
		"no destination":   {"MOVE", "/alice/a.txt", nil, 400},
		"bad url":          {"MOVE", "/alice/a.txt", map[string]string{"Destination": "http://[bad"}, 400},
		"another server":   {"MOVE", "/alice/a.txt", map[string]string{"Destination": "http://evil.example" + dav.Prefix + "/alice/x"}, 502},
		"outside the root": {"COPY", "/alice/a.txt", map[string]string{"Destination": f.ts.URL + "/other/x"}, 502},
		"same path":        {"MOVE", "/alice/a.txt", map[string]string{"Destination": local + "/alice/a.txt"}, 403},
		"same after clean": {"COPY", "/alice/a.txt", map[string]string{"Destination": local + "/alice//a.txt"}, 403},
		"source missing":   {"MOVE", "/alice/none.txt", map[string]string{"Destination": local + "/alice/x"}, 404},
		"no overwrite":     {"MOVE", "/alice/a.txt", map[string]string{"Destination": local + "/alice/b.txt", "Overwrite": "F"}, 412},
		"traversal":        {"COPY", "/alice/a.txt", map[string]string{"Destination": local + "/alice/../x"}, 400},
		"no parent":        {"COPY", "/alice/a.txt", map[string]string{"Destination": local + "/alice/no/such/x"}, 409},
	} {
		t.Run(name, func(t *testing.T) {
			f.c.t = t
			f.c.want(tc.method, tc.src, "", tc.hdr, tc.want)
		})
	}
	f.c.t = t
	if got := f.c.want("GET", "/alice/a.txt", "", nil, 200); got != "a" {
		t.Fatalf("%q", got)
	}
	if got := f.c.want("GET", "/alice/b.txt", "", nil, 200); got != "b" {
		t.Fatalf("%q", got)
	}
	f.c.want("COPY", "/alice/a.txt", "", map[string]string{"Destination": local + "/alice/c.txt"}, 201)
	f.c.want("COPY", "/alice/a.txt", "", map[string]string{"Destination": local + "/alice/c.txt"}, 204)
}

func TestAuthFailuresAreLimited(t *testing.T) {
	t.Parallel()
	f := newDavFix(t)
	bad := &dc{t: t, base: f.ts.URL, user: "alice", pass: "wrong"}
	for i := 0; i < 10; i++ {
		bad.want("PROPFIND", "/", "", map[string]string{"Depth": "0"}, 401)
	}
	bad.want("PROPFIND", "/", "", map[string]string{"Depth": "0"}, 429)
	// the right password does not get through either: same login and address
	f.c.want("PROPFIND", "/", "", map[string]string{"Depth": "0"}, 429)
}

func TestNoCredentialsAsksForThem(t *testing.T) {
	t.Parallel()
	f := newDavFix(t)
	r, _ := http.NewRequest("PROPFIND", f.ts.URL+dav.Prefix+"/", nil)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
}

func TestRestrictedKeys(t *testing.T) {
	t.Parallel()
	f := newDavFix(t)
	f.c.want("PUT", "/alice/a.txt", "a", nil, 201)
	sp, err := f.env.Svc.GetSpace(f.ctx, f.p, "alice")
	if err != nil {
		t.Fatal(err)
	}
	_, ro, err := f.env.Svc.CreateAccessKey(f.ctx, f.p, "ro", sp.ID, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &dc{t: t, base: f.ts.URL, user: "alice", pass: ro}
	if got := c.want("GET", "/alice/a.txt", "", nil, 200); got != "a" {
		t.Fatalf("%q", got)
	}
	c.want("PUT", "/alice/a.txt", "changed", nil, 403)
	c.want("PUT", "/alice/n.txt", "new", nil, 403)
	c.want("DELETE", "/alice/a.txt", "", nil, 403)
	c.want("MKCOL", "/alice/d", "", nil, 405)
	c.want("MOVE", "/alice/a.txt", "", map[string]string{"Destination": f.ts.URL + dav.Prefix + "/alice/z.txt"}, 403)
	if got := f.c.want("GET", "/alice/a.txt", "", nil, 200); got != "a" {
		t.Fatalf("%q", got)
	}
	if status, _, _ := f.c.do("GET", "/alice/z.txt", "", nil); status != 404 {
		t.Fatalf("%d", status)
	}
}

func TestPathsTheModelRefuses(t *testing.T) {
	t.Parallel()
	f := newDavFix(t)
	f.c.want("PUT", "/alice/no/parent.txt", "x", nil, 409)
	f.c.want("PUT", "/alice", "x", nil, 403)
	f.c.want("DELETE", "/alice", "", nil, 403)
	f.c.want("MKCOL", "/newspace", "", nil, 405)
	f.c.want("GET", "/alice/none.txt", "", nil, 404)
}
