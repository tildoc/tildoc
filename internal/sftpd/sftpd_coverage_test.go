package sftpd

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/core"
)

func TestToOS(t *testing.T) {
	if toOS(nil) != nil {
		t.Fatal("nil must stay nil")
	}
	for _, tc := range []struct {
		kind error
		want error
	}{
		{core.ErrNotFound, os.ErrNotExist},
		{core.ErrForbidden, os.ErrPermission},
		{core.ErrUnauthorized, os.ErrPermission},
		{core.ErrHeld, os.ErrPermission},
		{core.ErrBlocked, os.ErrPermission},
		{core.ErrConflict, os.ErrExist},
	} {
		if got := toOS(fmt.Errorf("wrap: %w", tc.kind)); !errors.Is(got, tc.want) {
			t.Errorf("%v: %v, want %v", tc.kind, got, tc.want)
		}
	}
	if got := toOS(&core.Error{Kind: core.ErrNotEmpty, Msg: "x"}); got.Error() != "directory not empty" {
		t.Errorf("not empty: %v", got)
	}
	if got := toOS(&core.Error{Kind: core.ErrInvalid, Msg: "bad name"}); got.Error() != "bad name" {
		t.Errorf("invalid: %v", got)
	}
	raw := errors.New("raw")
	if got := toOS(raw); !errors.Is(got, raw) || strings.Contains(got.Error(), "wrap") {
		t.Errorf("unknown: %v", got)
	}
}
