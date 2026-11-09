package api_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/tildoc/tildoc/internal/api"
	"github.com/tildoc/tildoc/internal/core"
)

func TestStatusForEveryKind(t *testing.T) {
	for _, tc := range []struct {
		kind   error
		status int
		code   string
	}{
		{core.ErrNotFound, http.StatusNotFound, "not_found"},
		{core.ErrForbidden, http.StatusForbidden, "forbidden"},
		{core.ErrUnauthorized, http.StatusUnauthorized, "unauthorized"},
		{core.ErrConflict, http.StatusConflict, "conflict"},
		{core.ErrNotEmpty, http.StatusConflict, "conflict"},
		{core.ErrIsFolder, http.StatusConflict, "conflict"},
		{core.ErrNotFolder, http.StatusConflict, "conflict"},
		{core.ErrInvalid, http.StatusBadRequest, "invalid"},
		{core.ErrTooLarge, http.StatusRequestEntityTooLarge, "too_large"},
		{core.ErrHeld, http.StatusLocked, "held"},
		{core.ErrBlocked, http.StatusForbidden, "blocked"},
		{core.ErrPrecondition, http.StatusPreconditionFailed, "precondition_failed"},
		{core.ErrChecksum, http.StatusUnprocessableEntity, "checksum_mismatch"},
		{core.ErrTooMany, http.StatusTooManyRequests, "too_many"},
	} {
		for _, err := range []error{tc.kind, &core.Error{Kind: tc.kind, Msg: "m"}, fmt.Errorf("w: %w", &core.Error{Kind: tc.kind, Msg: "m"})} {
			if s, c := api.StatusFor(err); s != tc.status || c != tc.code {
				t.Errorf("%v: %d %s, want %d %s", err, s, c, tc.status, tc.code)
			}
		}
	}
	if s, c := api.StatusFor(errors.New("db down")); s != http.StatusInternalServerError || c != "internal" {
		t.Errorf("unknown: %d %s", s, c)
	}
}
