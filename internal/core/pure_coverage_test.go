package core

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/config"
)

func sealer(t *testing.T) *Service {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return &Service{Cfg: &config.Config{MasterKey: key}}
}

func TestSealRoundTrip(t *testing.T) {
	s := sealer(t)
	enc, err := s.sealSecret("secret value", "key-1")
	if err != nil {
		t.Fatal(err)
	}
	if enc[0] != masterKeyVersion {
		t.Fatalf("version byte %d", enc[0])
	}
	if bytes.Contains(enc, []byte("secret value")) {
		t.Fatal("plain text in the sealed value")
	}
	got, err := s.openSecret(enc, "key-1")
	if err != nil || got != "secret value" {
		t.Fatalf("%q %v", got, err)
	}
	again, _ := s.sealSecret("secret value", "key-1")
	if bytes.Equal(enc, again) {
		t.Fatal("the nonce repeats")
	}
}

func TestOpenSecretRefuses(t *testing.T) {
	s := sealer(t)
	enc, err := s.sealSecret("secret", "key-1")
	if err != nil {
		t.Fatal(err)
	}
	flip := func(i int) []byte {
		c := bytes.Clone(enc)
		c[i] ^= 1
		return c
	}
	for name, tc := range map[string]struct {
		enc []byte
		aad string
	}{
		"other key id": {enc, "key-2"},
		"version":      {flip(0), "key-1"},
		"nonce":        {flip(1), "key-1"},
		"ciphertext":   {flip(14), "key-1"},
		"tag":          {flip(len(enc) - 1), "key-1"},
		"truncated":    {enc[:len(enc)-1], "key-1"},
		"only a nonce": {enc[:13], "key-1"},
		"too short":    {enc[:12], "key-1"},
		"empty":        {nil, "key-1"},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := s.openSecret(tc.enc, tc.aad); err == nil {
				t.Fatalf("opened: %q", got)
			}
		})
	}
	if got, err := sealer(t).openSecret(enc, "key-1"); err == nil {
		t.Fatalf("opened with another master key: %q", got)
	}
}

func TestNoMasterKey(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33} {
		s := &Service{Cfg: &config.Config{MasterKey: make([]byte, n)}}
		if _, err := s.sealSecret("x", "a"); err == nil {
			t.Errorf("seal with a %d byte key", n)
		}
		if _, err := s.openSecret(make([]byte, 40), "a"); err == nil {
			t.Errorf("open with a %d byte key", n)
		}
	}
}

func TestVerifyPassword(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword("correct horse", h) {
		t.Fatal("right password refused")
	}
	other, _ := HashPassword("correct horse")
	if other == h {
		t.Fatal("the salt repeats")
	}
	for _, pw := range []string{"", "correct horse ", "Correct horse", "correct"} {
		if VerifyPassword(pw, h) {
			t.Errorf("accepted %q", pw)
		}
	}
	parts := strings.Split(h, "$")
	for name, enc := range map[string]string{
		"empty":       "",
		"plain text":  "correct horse",
		"bcrypt":      "$2a$10$abcdefghijklmnopqrstuv",
		"argon2i":     strings.Replace(h, "argon2id", "argon2i", 1),
		"bad params":  "$argon2id$" + parts[2] + "$nonsense$" + parts[4] + "$" + parts[5],
		"bad salt":    "$argon2id$" + parts[2] + "$" + parts[3] + "$***$" + parts[5],
		"bad digest":  "$argon2id$" + parts[2] + "$" + parts[3] + "$" + parts[4] + "$***",
		"extra field": h + "$x",
	} {
		t.Run(name, func(t *testing.T) {
			if VerifyPassword("correct horse", enc) {
				t.Fatal("accepted")
			}
		})
	}
}

func TestVerifyPasswordBadParameters(t *testing.T) {
	const salt = "AAAAAAAAAAAAAAAAAAAAAA"
	for _, enc := range []string{
		"$argon2id$v=19$m=8,t=0,p=1$" + salt + "$AAAA",
		"$argon2id$v=19$m=8,t=1,p=0$" + salt + "$AAAA",
		"$argon2id$v=19$m=8,t=1,p=1$" + salt + "$",
	} {
		if VerifyPassword("x", enc) {
			t.Errorf("accepted %q", enc)
		}
	}
}

func TestTokensAndSecrets(t *testing.T) {
	if a, b := randomToken(32), randomToken(32); a == b || len(a) != 43 {
		t.Fatalf("%q %q", a, b)
	}
	if id := newAccessKeyID(); len(id) != 20 || !strings.HasPrefix(id, "DK") || strings.ToUpper(id) != id {
		t.Fatalf("%q", id)
	}
	for i := 0; i < 50; i++ {
		s := newSecret()
		if len(s) != 40 || strings.ContainsAny(s, "-_+/=") {
			t.Fatalf("%q", s)
		}
	}
	if bytes.Equal(tokenHash("a"), tokenHash("b")) || len(tokenHash("a")) != 32 {
		t.Fatal("token hash")
	}
}

func TestNormalizeName(t *testing.T) {
	long := strings.Repeat("a", 255)
	for name, tc := range map[string]struct {
		in, want string
		ok       bool
	}{
		"plain":          {"a.txt", "a.txt", true},
		"nfc":            {"ä.txt", "ä.txt", true},
		"max":            {long, long, true},
		"too long":       {long + "a", "", false},
		"multibyte long": {strings.Repeat("ä", 128), "", false},
		"dots in name":   {"..a", "..a", true},
		"three dots":     {"...", "...", true},
		"empty":          {"", "", false},
		"dot":            {".", "", false},
		"dotdot":         {"..", "", false},
		"slash":          {"a/b", "", false},
		"nul":            {"a\x00b", "", false},
		"newline":        {"a\nb", "", false},
		"tab":            {"a\tb", "", false},
		"del":            {"a\x7fb", "", false},
		"c1 control":     {"a\u0085b", "", false},
		"bad utf8":       {"a\xffb", "", false},
		"backslash":      {`a\b`, `a\b`, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := NormalizeName(tc.in)
			if tc.ok != (err == nil) || got != tc.want {
				t.Fatalf("%q %v", got, err)
			}
			if err != nil && !errors.Is(err, ErrInvalid) {
				t.Fatalf("kind: %v", err)
			}
		})
	}
}

func TestSplitAndJoinPath(t *testing.T) {
	segs, err := SplitPath("//a///b/")
	if err != nil || strings.Join(segs, "|") != "a|b" {
		t.Fatalf("%v %v", segs, err)
	}
	if segs, err := SplitPath("/"); err != nil || len(segs) != 0 {
		t.Fatalf("%v %v", segs, err)
	}
	for _, bad := range []string{"/a/../b", "/./a", "/a/\x00"} {
		if _, err := SplitPath(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	for want, in := range map[string][]string{"/": nil, "/a/b": {"a", "", "/b/"}} {
		if got := JoinPath(in...); got != want {
			t.Errorf("%v: %q", in, got)
		}
	}
}

func TestValidateSlug(t *testing.T) {
	for s, ok := range map[string]bool{
		"abc": true, "a-b": true, "a1b": true, strings.Repeat("a", 63): true,
		"ab": false, strings.Repeat("a", 64): false, "api": false, "dav": false,
		"-ab": false, "ab-": false, "a--b": false, "Abc": false, "a_b": false, "a.b": false, "abc\n": false, "": false,
	} {
		if err := ValidateSlug(s); (err == nil) != ok {
			t.Errorf("%q: %v", s, err)
		}
	}
}

func TestValidateUsername(t *testing.T) {
	for s, ok := range map[string]bool{
		"ab": true, "a.b-c_d": true, strings.Repeat("a", 32): true, "9a": true,
		"a": false, strings.Repeat("a", 33): false, "Ab": false, ".ab": false, "-ab": false, "a b": false, "a@b": false, "ab\n": false, "": false,
	} {
		if err := ValidateUsername(s); (err == nil) != ok {
			t.Errorf("%q: %v", s, err)
		}
	}
}

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"Hello World": "hello-world",
		"  --a--b-- ": "a-b",
		"a":           "axx",
		"":            "xxx",
		"äöü":         "xxx",
	} {
		if got := slugify(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	got := slugify(strings.Repeat("a", 54) + "-b" + strings.Repeat("c", 20))
	if len(got) > 55 || strings.HasSuffix(got, "-") {
		t.Errorf("%q", got)
	}
	for _, in := range []string{"Hello World", "a", strings.Repeat("x ", 80)} {
		if err := ValidateSlug(slugify(in)); err != nil {
			t.Errorf("slugify(%q) is not a valid slug: %v", in, err)
		}
	}
}

func TestKindOf(t *testing.T) {
	kinds := []error{ErrNotFound, ErrForbidden, ErrUnauthorized, ErrConflict, ErrInvalid, ErrNotEmpty, ErrIsFolder,
		ErrNotFolder, ErrTooLarge, ErrTooMany, ErrPrecondition, ErrChecksum, ErrHeld, ErrBlocked}
	for _, k := range kinds {
		if KindOf(errf(k, "x")) != k || KindOf(fmt.Errorf("w: %w", errf(k, "x"))) != k {
			t.Errorf("%v lost", k)
		}
	}
	if KindOf(errors.New("other")) != nil || KindOf(nil) != nil {
		t.Error("no kind expected")
	}
	if e := errf(ErrInvalid, "n=%d", 3); e.Error() != "n=3" {
		t.Errorf("%q", e)
	}
}

func TestEffectiveCaps(t *testing.T) {
	const sp, other = "space-a", "space-b"
	all := capAll
	for name, tc := range map[string]struct {
		p    *Principal
		in   Cap
		want Cap
	}{
		"session keeps everything": {&Principal{Via: "session"}, all, all},
		"session gets no extra":    {&Principal{Via: "session"}, CapView, CapView},
		"export needs download":    {&Principal{Via: "session"}, CapView | CapExport, CapView},
		"purge needs delete":       {&Principal{Via: "session"}, CapView | CapPurge, CapView},
		"everything needs view":    {&Principal{Via: "session"}, CapWrite | CapDownload, 0},
		"drop-in stands alone":     {&Principal{Via: "session"}, CapDropIn, CapDropIn},
		"system is unlimited":      {&Principal{Via: "system"}, 0, capAll},
		"read only strips writes":  {&Principal{Via: "accesskey", Limit: &KeyLimit{Caps: capRead, AllSpaces: true}}, all, capRead},
		"read only without view":   {&Principal{Via: "accesskey", Limit: &KeyLimit{Caps: capRead, AllSpaces: true}}, CapWrite, 0},
		"scoped to this space":     {&Principal{Via: "accesskey", Limit: &KeyLimit{Caps: capAll, Spaces: []string{sp}}}, all, all},
		"scoped to another":        {&Principal{Via: "accesskey", Limit: &KeyLimit{Caps: capAll, Spaces: []string{other}}}, all, 0},
		"key limited to its caps":  {&Principal{Via: "apikey", Limit: &KeyLimit{Caps: CapView | CapWrite, AllSpaces: true}}, all, CapView | CapWrite},
		"key never exceeds user":   {&Principal{Via: "apikey", Limit: &KeyLimit{Caps: CapView | CapWrite, AllSpaces: true}}, CapView, CapView},
		"key on a listed space":    {&Principal{Via: "apikey", Limit: &KeyLimit{Caps: CapView, Spaces: []string{sp}}}, all, CapView},
		"key on an unlisted space": {&Principal{Via: "apikey", Limit: &KeyLimit{Caps: CapView, Spaces: []string{other}}}, all, 0},
		"key without any space":    {&Principal{Via: "apikey", Limit: &KeyLimit{Caps: CapView}}, all, 0},
		"read only key":            {&Principal{Via: "apikey", Limit: &KeyLimit{Caps: capRead &^ CapDownload, AllSpaces: true}}, all, CapView},
		"scope beats system-like":  {&Principal{Via: "ssh", Limit: &KeyLimit{Caps: capAll, Spaces: []string{other}}}, all, 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := effectiveCaps(tc.p, sp, tc.in); got != tc.want {
				t.Fatalf("%v, want %v", got.Names(), tc.want.Names())
			}
		})
	}
}

func TestCapNames(t *testing.T) {
	seen := map[string]bool{}
	var union Cap
	for _, x := range capNames {
		if seen[x.n] {
			t.Errorf("%s twice", x.n)
		}
		seen[x.n] = true
		if got := capsFromNames([]string{x.n}); got != x.c {
			t.Errorf("%s = %b", x.n, got)
		}
		union |= x.c
	}
	if union != capAll {
		t.Errorf("capAll and capNames differ: %b %b", union, capAll)
	}
	if capsFromNames([]string{"view", "no-such", "VIEW", ""}) != CapView {
		t.Error("unknown names must add nothing")
	}
	if got := fmt.Sprint(capAll.Names()); len(capAll.Names()) != len(capNames) {
		t.Error(got)
	}
	if !(CapView | CapWrite).Has(CapView) || CapView.Has(CapView|CapWrite) || !CapView.Has(0) {
		t.Error("Has")
	}
	if capRead&(CapWrite|CapDelete|CapPurge|CapManage) != 0 {
		t.Error("capRead holds a writing permission")
	}
	if capFile&^(CapView|CapDownload|CapWrite) != 0 {
		t.Error("a file grant can give more than it should")
	}
}

func TestInstCaps(t *testing.T) {
	var union InstCap
	for _, x := range instNames {
		if got := instFromNames([]string{x.n}); got != x.c {
			t.Errorf("%s = %b", x.n, got)
		}
		union |= x.c
	}
	if len(union.Names()) != len(instNames) {
		t.Error("names")
	}
	if instFromNames([]string{"view", "nope"}) != 0 {
		t.Error("space permissions are no instance permissions")
	}
	var nobody *Principal
	if nobody.Can(InstUsers) {
		t.Error("nil principal")
	}
	if (&Principal{Via: "session"}).Can(InstUsers) {
		t.Error("nothing held")
	}
	if !(&Principal{Via: "session", Inst: InstUsers | InstTags}).Can(InstUsers) {
		t.Error("held")
	}
	if (&Principal{Via: "session", Inst: InstUsers}).Can(InstUsers | InstTags) {
		t.Error("a part is not enough")
	}
	if !SystemPrincipal.Can(InstRoles) {
		t.Error("system")
	}
	if !errors.Is(requireInst(nil, InstUsers), ErrUnauthorized) {
		t.Error("nil must be unauthorized")
	}
	if !errors.Is(requireInst(&Principal{Via: "session"}, InstUsers), ErrForbidden) {
		t.Error("must be forbidden")
	}
}

func TestPermSummaries(t *testing.T) {
	for c, want := range map[Cap]string{0: "", capAll: "owner", CapView: "restricted_viewer", capRead: "viewer",
		capRead | CapWrite | CapAdd | CapTag | CapDropIn: "editor", capAll &^ CapTransfer: "manager", CapView | CapPurge: "custom"} {
		if got := roleLabel(c); got != want {
			t.Errorf("%v: %q, want %q", c.Names(), got, want)
		}
	}
}

func TestSharePresets(t *testing.T) {
	for preset, want := range map[string]Cap{"restricted": CapView, "view": CapView | CapDownload, "drop": CapWrite, "": 0, "admin": 0} {
		if got := presetNeed(preset); got != want {
			t.Errorf("%q: %v", preset, got.Names())
		}
	}
	if presetColumn("drop") != nil {
		t.Error("a drop link stores no preset")
	}
	if v := presetColumn("view"); v == nil || *v != "view" {
		t.Error("preset lost")
	}
}

func TestInlineSafe(t *testing.T) {
	for mt, want := range map[string]bool{
		"application/pdf": true, "text/plain": true, "text/plain; charset=utf-8": true, "image/png": true, "image/webp": true,
		"image/svg+xml": false, "application/xhtml+xml": false, "application/octet-stream": false, "application/x-msdownload": false, "": false,
	} {
		if got := InlineSafe(mt); got != want {
			t.Errorf("%q: %v", mt, got)
		}
	}
}

func TestCheckSetting(t *testing.T) {
	sel := SettingDef{Key: "k", Type: "select", Options: []string{"a", "b"}}
	multi := SettingDef{Key: "k", Type: "multiselect", Options: []string{"a", "b"}}
	flag := SettingDef{Key: "k", Type: "bool"}
	for name, tc := range map[string]struct {
		d  SettingDef
		v  any
		ok bool
	}{
		"bool":             {flag, true, true},
		"bool as string":   {flag, "true", false},
		"bool nil":         {flag, nil, false},
		"select":           {sel, "a", true},
		"select unknown":   {sel, "c", false},
		"select number":    {sel, 1, false},
		"multi":            {multi, []any{"a", "b"}, true},
		"multi empty":      {multi, []any{}, true},
		"multi unknown":    {multi, []any{"a", "c"}, false},
		"multi wrong item": {multi, []any{"a", 1}, false},
		"multi scalar":     {multi, "a", false},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkSetting(tc.d, tc.v)
			if (err == nil) != tc.ok {
				t.Fatal(err)
			}
			if err != nil && !errors.Is(err, ErrInvalid) {
				t.Fatalf("kind: %v", err)
			}
		})
	}
}

func TestSanitizeText(t *testing.T) {
	for in, want := range map[string]string{"plain": "plain", "a\x00b": "ab", "a\xffb": "a�b"} {
		if got := sanitizeText(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if got := sanitizeText(strings.Repeat("a", MaxTextBytes+5)); len(got) != MaxTextBytes {
		t.Errorf("not limited: %d", len(got))
	}
}

func TestLooksLikeUUID(t *testing.T) {
	for s, want := range map[string]bool{
		"00000000-0000-0000-0000-000000000000":  true,
		"ABCDEF00-0000-0000-0000-000000000000":  true,
		"00000000-0000-0000-0000-00000000000":   false,
		"0000000000000000000000000000000000000": false,
		"g0000000-0000-0000-0000-000000000000":  false,
		"":                                      false,
		"'; DROP TABLE users; --":               false,
	} {
		if got := looksLikeUUID(s); got != want {
			t.Errorf("%q: %v", s, got)
		}
	}
}
