package blob

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func newStore(t *testing.T) *Local {
	t.Helper()
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func tmpCount(t *testing.T, l *Local) int {
	t.Helper()
	e, err := os.ReadDir(l.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return len(e)
}

func TestParseSHA256(t *testing.T) {
	good := strings.Repeat("ab", 32)
	for name, tc := range map[string]struct {
		in string
		ok bool
	}{
		"valid":      {good, true},
		"upper case": {strings.ToUpper(good), true},
		"short":      {good[:62], false},
		"long":       {good + "ab", false},
		"odd":        {good[:63], false},
		"not hex":    {strings.Repeat("zz", 32), false},
		"empty":      {"", false},
		"traversal":  {"../../etc/passwd", false},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := ParseSHA256(tc.in)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v", err)
			}
			if tc.ok && s.Hex() != good {
				t.Fatalf("hex %q: must be lower case", s.Hex())
			}
		})
	}
}

func TestSHA256JSON(t *testing.T) {
	var want SHA256
	want[0], want[31] = 0xab, 0xcd
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got SHA256
	if err := json.Unmarshal(b, &got); err != nil || got != want {
		t.Fatalf("%v %x", err, got)
	}
	if err := json.Unmarshal([]byte(`"abc"`), &got); err == nil {
		t.Fatal("bad hash accepted")
	}
}

func TestStageHashes(t *testing.T) {
	l := newStore(t)
	data := bytes.Repeat([]byte("x"), HeadSize+100)
	st, err := l.Stage(iotest.OneByteReader(bytes.NewReader(data)), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Discard(st)
	sh, md := sha256.Sum256(data), md5.Sum(data)
	if st.SHA256 != SHA256(sh) || st.MD5 != md || st.Size != int64(len(data)) {
		t.Fatalf("%+v", st)
	}
	if len(st.Head) != HeadSize || !bytes.Equal(st.Head, data[:HeadSize]) {
		t.Fatalf("head %d", len(st.Head))
	}
}

func TestStageLimitBoundary(t *testing.T) {
	l := newStore(t)
	st, err := l.Stage(strings.NewReader("12345"), 5)
	if err != nil {
		t.Fatal("exactly the limit must pass:", err)
	}
	l.Discard(st)
	if _, err := l.Stage(strings.NewReader("123456"), 5); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
	if n := tmpCount(t, l); n != 0 {
		t.Fatalf("%d staged files left behind", n)
	}
}

func TestStageReadErrorLeavesNothing(t *testing.T) {
	l := newStore(t)
	boom := errors.New("boom")
	if _, err := l.Stage(iotest.ErrReader(boom), 0); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	if n := tmpCount(t, l); n != 0 {
		t.Fatalf("%d staged files left behind", n)
	}
}

func TestStageFileLimit(t *testing.T) {
	l := newStore(t)
	f, err := l.TempFile("x-*")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("123456")
	f.Close()
	if _, err := l.StageFile(f.Name(), 5); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("%v", err)
	}
	if _, err := l.StageFile(filepath.Join(l.TempDir(), "missing"), 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
}

func TestCommitIsReadOnlyAndDeduplicates(t *testing.T) {
	l := newStore(t)
	commit := func() bool {
		st, err := l.Stage(strings.NewReader("same"), 0)
		if err != nil {
			t.Fatal(err)
		}
		isNew, err := l.Commit(st)
		if err != nil {
			t.Fatal(err)
		}
		return isNew
	}
	if !commit() {
		t.Fatal("first commit is new")
	}
	sum := SHA256(sha256.Sum256([]byte("same")))
	p, err := l.LocalPath(sum)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(p)
	if info.Mode().Perm() != 0o440 {
		t.Fatalf("mode %v: blobs are immutable", info.Mode().Perm())
	}
	if want := filepath.Join("blobs", sum.Hex()[:2], sum.Hex()[2:4], sum.Hex()); !strings.HasSuffix(p, want) {
		t.Fatalf("layout changed: %s", p)
	}
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(p, old, old)
	if commit() {
		t.Fatal("second commit of the same content is not new")
	}
	if n := tmpCount(t, l); n != 0 {
		t.Fatalf("%d staged files left behind", n)
	}
	info, _ = os.Stat(p)
	if time.Since(info.ModTime()) > time.Hour {
		t.Fatal("a re-commit must refresh the time, or the sweeper can delete the blob")
	}
}

func TestDiscard(t *testing.T) {
	l := newStore(t)
	l.Discard(nil)
	st, err := l.Stage(strings.NewReader("x"), 0)
	if err != nil {
		t.Fatal(err)
	}
	l.Discard(st)
	if n := tmpCount(t, l); n != 0 {
		t.Fatalf("%d left", n)
	}
}

func TestUnknownBlobs(t *testing.T) {
	l := newStore(t)
	var sha SHA256
	if _, err := l.Open(sha); !errors.Is(err, ErrNotFound) {
		t.Errorf("open: %v", err)
	}
	if _, err := l.LocalPath(sha); !errors.Is(err, ErrNotFound) {
		t.Errorf("local path: %v", err)
	}
	if l.Exists(sha) {
		t.Error("exists")
	}
	if err := l.Delete(sha); err != nil {
		t.Errorf("deleting nothing is fine: %v", err)
	}
}

func TestWalkSkipsForeignFilesAndStops(t *testing.T) {
	l := newStore(t)
	var want SHA256
	for _, s := range []string{"a", "b"} {
		st, err := l.Stage(strings.NewReader(s), 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.Commit(st); err != nil {
			t.Fatal(err)
		}
		want = st.SHA256
	}
	if err := os.WriteFile(filepath.Join(l.root, "blobs", hex.EncodeToString([]byte("x"))), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	seen := map[SHA256]bool{}
	if err := l.Walk(func(sha SHA256, mod time.Time) error {
		seen[sha] = true
		if mod.IsZero() {
			t.Error("no modification time")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || !seen[want] {
		t.Fatalf("%v", seen)
	}
	stop := errors.New("stop")
	calls := 0
	if err := l.Walk(func(SHA256, time.Time) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("%v after %d calls", err, calls)
	}
}
