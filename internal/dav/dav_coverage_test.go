package dav

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/tildoc/tildoc/internal/core"
)

func TestStatusFor(t *testing.T) {
	for _, tc := range []struct {
		kind error
		want int
	}{
		{core.ErrNotFound, http.StatusConflict},
		{core.ErrHeld, http.StatusLocked},
		{core.ErrForbidden, http.StatusForbidden},
		{core.ErrUnauthorized, http.StatusForbidden},
		{core.ErrBlocked, http.StatusForbidden},
		{core.ErrConflict, http.StatusMethodNotAllowed},
		{core.ErrIsFolder, http.StatusMethodNotAllowed},
		{core.ErrNotFolder, http.StatusMethodNotAllowed},
		{core.ErrInvalid, http.StatusBadRequest},
		{core.ErrTooLarge, http.StatusRequestEntityTooLarge},
		{core.ErrNotEmpty, http.StatusConflict},
		{errors.New("db down"), http.StatusInternalServerError},
	} {
		if got := statusFor(fmt.Errorf("wrap: %w", tc.kind)); got != tc.want {
			t.Errorf("%v: %d, want %d", tc.kind, got, tc.want)
		}
	}
}

func TestClientIPTrust(t *testing.T) {
	proxy := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	for name, tc := range map[string]struct {
		remote, xff string
		trusted     []netip.Prefix
		want        string
	}{
		"direct":            {"192.0.2.9:1", "", nil, "192.0.2.9"},
		"spoofed":           {"192.0.2.9:1", "1.1.1.1", proxy, "192.0.2.9"},
		"trusted":           {"10.1.1.1:1", "6.6.6.6, 1.1.1.1", proxy, "1.1.1.1"},
		"proxy without xff": {"10.1.1.1:1", "", proxy, "10.1.1.1"},
		"mapped proxy":      {"[::ffff:10.1.1.1]:1", "1.1.1.1", proxy, "1.1.1.1"},
		"ipv6":              {"[2001:db8::1]:1", "", nil, "2001:db8::1"},
		"unparsable":        {"pipe", "1.1.1.1", proxy, "pipe"},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.remote
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := clientIP(r, tc.trusted); got != tc.want {
				t.Fatalf("%q, want %q", got, tc.want)
			}
		})
	}
}

func TestFailHidesInternals(t *testing.T) {
	h := &Handler{Log: discardLog()}
	w := httptest.NewRecorder()
	h.fail(w, httptest.NewRequest("GET", "/", nil), errors.New("pq: secret dsn"), http.StatusInternalServerError)
	if got := w.Body.String(); got != "internal error\n" {
		t.Fatalf("%q", got)
	}
	w = httptest.NewRecorder()
	h.fail(w, httptest.NewRequest("GET", "/", nil), &core.Error{Kind: core.ErrInvalid, Msg: "bad name"}, http.StatusBadRequest)
	if got := w.Body.String(); got != "bad name\n" {
		t.Fatalf("%q", got)
	}
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
