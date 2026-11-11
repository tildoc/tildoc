// Command tildoc is the tildoc server, worker and admin CLI.
//
//	tildoc serve    REST API + web UI + WebDAV (HTTP), S3 gateway, SFTP gateway
//	tildoc worker   background jobs (maintenance, transfers, backups, pushing to plugins)
//	tildoc all      serve + worker in one process
//	tildoc migrate  apply database migrations
//	tildoc user create|passwd ...
//	tildoc export | import | backup | restore
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/tildoc/tildoc/internal/api"
	"github.com/tildoc/tildoc/internal/blob"
	"github.com/tildoc/tildoc/internal/config"
	"github.com/tildoc/tildoc/internal/core"
	"github.com/tildoc/tildoc/internal/dav"
	"github.com/tildoc/tildoc/internal/db"
	"github.com/tildoc/tildoc/internal/s3"
	"github.com/tildoc/tildoc/internal/sftpd"
	"github.com/tildoc/tildoc/internal/vfs"
	"github.com/tildoc/tildoc/internal/worker"
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage: tildoc <command>

commands:
  serve                 run HTTP (API, UI, WebDAV), S3 and SFTP servers
  worker                run the background worker
  all                   serve + worker in one process
  migrate               apply database migrations
  health                check the local HTTP server (container healthcheck)
  openapi               print the REST API contract (OpenAPI 3.1 JSON)
  user create -username NAME [-admin] [-display NAME]   (password from stdin)
  user passwd -username NAME                             (password from stdin)
  export -user NAME (-space ID|-folder ID|-collection ID) [-format zip|bundle] -o FILE
  import -user NAME [-space-name N] [-space-slug S] [-team ID] [-folder ID] FILE   (bundle or .zip)
  backup full|differential|list                          (to TILDOC_BACKUP_DIR)
  backup verify FULL [DIFFERENTIAL]
  restore FULL [DIFFERENTIAL]                            (into an empty instance)
  request approve ID    publish a change someone asked for, when its author can't

configuration: TILDOC_* environment variables, see deploy/.env.example`)
	os.Exit(2)
}

// printOpenAPI writes the REST API contract to stdout; it needs no configuration.
func printOpenAPI() int {
	spec, err := api.OpenAPI()
	if err == nil {
		_, err = os.Stdout.Write(spec)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// migrate brings the schema up to date as the database owner and sets up the
// restricted role everything else runs as. It needs no other configuration.
func migrate() int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		return 1
	}
	url, appPassword, err := config.Migration()
	if err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := db.Open(ctx, url)
	if err != nil {
		return fail(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return fail(err)
	}
	if appPassword != "" {
		if err := db.SetRuntimeRole(ctx, pool, appPassword); err != nil {
			return fail(err)
		}
	}
	return 0
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	if os.Args[1] == "health" {
		os.Exit(health())
	}
	if os.Args[1] == "openapi" {
		os.Exit(printOpenAPI())
	}
	if os.Args[1] == "migrate" {
		os.Exit(migrate())
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration error:\n"+err.Error())
		os.Exit(1)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch os.Args[1] {
	case "serve":
		err = run(ctx, cfg, log, true, false)
	case "worker":
		err = run(ctx, cfg, log, false, true)
	case "all":
		err = run(ctx, cfg, log, true, true)
	case "user":
		err = userCmd(ctx, cfg, log, os.Args[2:])
	case "export":
		err = exportCmd(ctx, cfg, log, os.Args[2:])
	case "import":
		err = importCmd(ctx, cfg, log, os.Args[2:])
	case "backup":
		err = backupCmd(ctx, cfg, log, os.Args[2:])
	case "restore":
		err = restoreCmd(ctx, cfg, log, os.Args[2:])
	case "request":
		err = requestCmd(ctx, cfg, log, os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func open(ctx context.Context, cfg *config.Config, log *slog.Logger) (*core.Service, error) {
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if err := db.CheckSchema(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	blobs, err := blob.NewLocal(filepath.Join(cfg.DataDir, "store"))
	if err != nil {
		pool.Close()
		return nil, err
	}
	return core.New(pool, blobs, cfg, log), nil
}

func run(ctx context.Context, cfg *config.Config, log *slog.Logger, serve, work bool) error {
	svc, err := open(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer svc.DB.Close()
	if err := svc.LoadPlugins(ctx, cfg.PluginDir); err != nil {
		return fmt.Errorf("plugins: %w", err)
	}
	errc := make(chan error, 4)

	if work {
		w := worker.New(svc, log)
		go func() { errc <- w.Run(ctx) }()
	}
	var shutdown []func(context.Context) error
	if serve {
		fsys := vfs.New(svc)
		apiSrv := api.New(svc, cfg, log)
		apiSrv.Mounts[dav.Prefix+"/"] = dav.New(fsys, log, cfg.TrustedProxies)
		go apiSrv.Events.Run(ctx)
		httpSrv := &http.Server{Addr: cfg.HTTPAddr, Handler: apiSrv.Handler(), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
		httpSrv.RegisterOnShutdown(apiSrv.StopStreams)
		s3Srv := &http.Server{Addr: cfg.S3Addr, Handler: s3.New(svc, fsys, log, cfg.S3Region, cfg.TrustedProxies),
			ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
		for _, hs := range []*http.Server{httpSrv, s3Srv} {
			hs := hs
			go func() {
				log.Info("listening", "addr", hs.Addr)
				if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					errc <- err
				}
			}()
			shutdown = append(shutdown, hs.Shutdown)
		}
		if cfg.SFTPAddr != "" && cfg.SFTPAddr != "off" {
			key, err := sftpd.LoadOrCreateHostKey(filepath.Join(cfg.DataDir, "ssh_host_ed25519_key"))
			if err != nil {
				return err
			}
			l, err := net.Listen("tcp", cfg.SFTPAddr)
			if err != nil {
				return err
			}
			sf := sftpd.New(fsys, log, key)
			log.Info("listening (sftp)", "addr", cfg.SFTPAddr, "host_key", ssh.FingerprintSHA256(key.PublicKey()))
			go func() { errc <- sf.Serve(l) }()
			shutdown = append(shutdown, func(context.Context) error { return sf.Close() })
		}
	}
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, f := range shutdown {
		f(sctx) //nolint:errcheck // shutting down
	}
	return err
}

func readPassword() (string, error) {
	fmt.Fprint(os.Stderr, "password: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// requestCmd: the maintainer grants a request for a change in place of its
// author (account disabled or gone). The id is shown to the requester.
func requestCmd(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string) error {
	if len(args) != 2 || args[0] != "approve" {
		usage()
	}
	svc, err := open(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer svc.DB.Close()
	if err := svc.ApproveChangeRequest(ctx, args[1]); err != nil {
		return err
	}
	fmt.Println("request granted: the change is published to the requester's space")
	return nil
}

func userCmd(ctx context.Context, cfg *config.Config, log *slog.Logger, args []string) error {
	if len(args) < 1 {
		usage()
	}
	fs := flag.NewFlagSet("user", flag.ExitOnError)
	username := fs.String("username", "", "username")
	admin := fs.Bool("admin", false, "grant admin rights")
	display := fs.String("display", "", "display name")
	fs.Parse(args[1:])
	if *username == "" {
		return errors.New("-username required")
	}
	svc, err := open(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer svc.DB.Close()
	pw, err := readPassword()
	if err != nil {
		return err
	}
	switch args[0] {
	case "create":
		u, err := svc.CreateUser(ctx, core.SystemPrincipal, *username, pw, *display, *admin)
		if err != nil {
			return err
		}
		fmt.Println("created user", u.Username, u.ID)
	case "passwd":
		u, err := svc.UserByName(ctx, *username)
		if err != nil {
			return err
		}
		adm := &core.Principal{UserID: core.SystemPrincipal.UserID, Inst: core.InstCap(^uint16(0)), Via: "system"}
		if _, err := svc.UpdateUser(ctx, adm, u.ID, core.UserUpdate{Password: &pw}); err != nil {
			return err
		}
		fmt.Println("password updated for", u.Username)
	default:
		usage()
	}
	return nil
}

// health checks the local HTTP listener; used as container healthcheck.
func health() int {
	addr := os.Getenv("TILDOC_HTTP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	c := &http.Client{Timeout: 4 * time.Second}
	resp, err := c.Get("http://" + addr + "/api/v1/health")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "status", resp.Status)
		return 1
	}
	return 0
}
