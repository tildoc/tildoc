package sftpd_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/tildoc/tildoc/internal/core"
	"github.com/tildoc/tildoc/internal/sftpd"
	"github.com/tildoc/tildoc/internal/testutil"
	"github.com/tildoc/tildoc/internal/vfs"
)

type sftpFix struct {
	env  *testutil.Env
	p    *core.Principal
	addr string
	host ssh.PublicKey
}

func newSFTP(t *testing.T) *sftpFix {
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
	key, err := sftpd.LoadOrCreateHostKey(filepath.Join(env.DataDir, "host"))
	if err != nil {
		t.Fatal(err)
	}
	srv := sftpd.New(vfs.New(env.Svc), slog.New(slog.NewTextHandler(io.Discard, nil)), key)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return &sftpFix{env: env, p: p, addr: l.Addr().String(), host: key.PublicKey()}
}

func (f *sftpFix) dial(t *testing.T, user, pass string) (*sftp.Client, error) {
	t.Helper()
	conn, err := ssh.Dial("tcp", f.addr, &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.Password(pass)}, HostKeyCallback: ssh.FixedHostKey(f.host)})
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { conn.Close() })
	return sftp.NewClient(conn)
}

func (f *sftpFix) client(t *testing.T, label, space string, ro bool) *sftp.Client {
	t.Helper()
	_, secret, err := f.env.Svc.CreateAccessKey(context.Background(), f.p, label, space, ro, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := f.dial(t, "alice", secret)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeFile(t *testing.T, c *sftp.Client, path, data string) {
	t.Helper()
	w, err := c.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	if _, err := w.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, c *sftp.Client, path string) string {
	t.Helper()
	r, err := c.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadOnlyKey(t *testing.T) {
	t.Parallel()
	f := newSFTP(t)
	full := f.client(t, "full", "", false)
	writeFile(t, full, "/alice/a.txt", "a")
	sp, err := f.env.Svc.GetSpace(context.Background(), f.p, "alice")
	if err != nil {
		t.Fatal(err)
	}
	ro := f.client(t, "ro", sp.ID, true)
	if got := readFile(t, ro, "/alice/a.txt"); got != "a" {
		t.Fatalf("%q", got)
	}
	w, err := ro.Create("/alice/n.txt")
	if err == nil {
		w.Write([]byte("x"))
		err = w.Close()
	}
	if err == nil {
		t.Fatal("read-only key wrote a file")
	}
	if err := ro.Remove("/alice/a.txt"); err == nil {
		t.Fatal("read-only key removed a file")
	}
	if err := ro.Mkdir("/alice/d"); err == nil {
		t.Fatal("read-only key made a folder")
	}
	if err := ro.Rename("/alice/a.txt", "/alice/b.txt"); err == nil {
		t.Fatal("read-only key renamed a file")
	}
	if got := readFile(t, full, "/alice/a.txt"); got != "a" {
		t.Fatalf("%q", got)
	}
	if _, err := full.Stat("/alice/n.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%v", err)
	}
}

func TestErrorsMapToSFTP(t *testing.T) {
	t.Parallel()
	f := newSFTP(t)
	c := f.client(t, "k", "", false)
	writeFile(t, c, "/alice/a.txt", "a")
	if _, err := c.Stat("/alice/none"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat: %v", err)
	}
	if _, err := c.Open("/alice/none"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("open: %v", err)
	}
	if err := c.Mkdir("/alice/x/y"); err == nil {
		t.Error("mkdir without parent")
	}
	if err := c.Mkdir("/alice/d"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, c, "/alice/d/in.txt", "i")
	if err := c.RemoveDirectory("/alice/d"); err == nil {
		t.Error("removed a full directory")
	}
	if got := readFile(t, c, "/alice/d/in.txt"); got != "i" {
		t.Errorf("%q", got)
	}
}

func TestWrongSecretRefused(t *testing.T) {
	t.Parallel()
	f := newSFTP(t)
	if _, err := f.dial(t, "alice", "wrong"); err == nil {
		t.Fatal("wrong secret accepted")
	}
	if _, err := f.dial(t, "nobody", "wrong"); err == nil {
		t.Fatal("unknown user accepted")
	}
}
