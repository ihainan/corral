// Command corral runs the Corral web SSH gateway.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/web"
	webui "github.com/ihainan/corral/web"
)

var (
	version = "dev"
	commit  = ""
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "genkey":
			syscall.Umask(0o077)
			if err := runGenkey(os.Args[2:], os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case "version":
			fmt.Println(version)
			return
		case "rekey":
			syscall.Umask(0o077)
			log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
			if err := runRekey(context.Background(), os.Stdout, log); err != nil {
				log.Error("rekey failed", "err", err)
				os.Exit(1)
			}
			return
		case "backup":
			syscall.Umask(0o077)
			if err := runBackup(context.Background(), os.Args[2:], os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case "reset-password":
			syscall.Umask(0o077)
			if err := runResetPassword(context.Background(), os.Args[2:], os.Stdin, os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case "reset-vapid":
			syscall.Umask(0o077)
			if err := runResetVAPID(context.Background(), os.Args[2:], os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case "serve":
		default:
			fmt.Fprintf(os.Stderr, "usage: corral [serve|genkey|rekey|backup|reset-password|reset-vapid|version]\n")
			os.Exit(2)
		}
	}
	syscall.Umask(0o077)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(log); err != nil {
		log.Error("corral stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.SSHMaxSessions > 0 {
		sshx.SetMaxSessionChannels(cfg.SSHMaxSessions)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	store.TightenDataDirPermissions(cfg.DataDir, log)
	unlock, err := acquireServerLock(cfg.DataDir)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()
	store.TightenDataDirPermissions(cfg.DataDir, log)

	v, err := newVault(cfg.MasterKey, cfg.PreviousMasterKey)
	if err != nil {
		return err
	}
	auditSecretsAtStartup(context.Background(), st, v, log)
	if err := notify.MigrateWebhookConfigs(context.Background(), st, v, log); err != nil {
		return fmt.Errorf("migrate webhook configs: %w", err)
	}
	if err := notify.MigratePushSecrets(context.Background(), st, v, log); err != nil {
		return fmt.Errorf("migrate push secrets: %w", err)
	}
	authSvc := auth.NewService(st, cfg.LoginIdleTimeout, cfg.LoginAbsoluteLimit)
	terms := term.NewManager(cfg.DetachTimeout, cfg.MaxSessionsPerUser)
	terms.OnEnd = func(s *term.Session, state string, d time.Duration) {
		uid := s.OwnerID
		// (Bounded: the stop waits for these.)
		actx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = st.Audit(actx, &uid, "", "session.end", s.HostName,
			"", map[string]any{"session": s.ID, "state": state, "seconds": int(d.Seconds())})
	}
	web.Version = version
	web.Commit = commit

	static := webui.FS()
	// For frontend development: serve files straight from a build directory.
	if dir := os.Getenv("CORRAL_STATIC_DIR"); dir != "" {
		static = os.DirFS(dir)
	}

	notifier, err := notify.New(context.Background(), st, log, notify.Options{
		Subscriber:      cfg.Origin(),
		PublicURL:       cfg.Origin(),
		Vault:           v,
		ExtraPushHosts:  splitList(os.Getenv("CORRAL_PUSH_HOSTS")),
		WebhookPrefixes: splitList(os.Getenv("CORRAL_WEBHOOK_PREFIXES")),
		LoginValid:      authSvc.LoginValid,
		WebhookChinese:  strings.HasPrefix(cfg.DefaultLanguage, "zh"),
	})
	if err != nil {
		return fmt.Errorf("notifications: %w", err)
	}

	srv := web.New(web.Deps{
		Config: cfg, Store: st, Auth: authSvc, Vault: v,
		Guard: netguard.New(cfg.AllowedNetworks, cfg.DeniedNetworks),
		Terms: terms, Log: log, Static: static, Notifier: notifier,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if tok, err := authSvc.PrepareSetup(ctx); err != nil {
		return err
	} else if tok != "" {
		log.Info("no accounts yet: open this link to create the first administrator (valid until restart)",
			"url", cfg.Origin()+"/setup#"+tok)
	}

	go pruneLogins(ctx, st, authSvc)

	// The sessions kept open over a restart (see internal/web/tabs.go):
	// turned off, the ones kept are forgotten before anyone can connect.
	// Read before anyone can connect: what is opened meanwhile is not among them.
	var reopen []*store.OpenTab
	if os.Getenv("CORRAL_RESTORE_SESSIONS") == "off" {
		if err := st.ClearTabs(ctx); err != nil {
			return fmt.Errorf("forget the sessions kept over the restart: %w", err)
		}
	} else if reopen, err = st.OpenTabs(ctx, web.RestoreMax); err != nil {
		return fmt.Errorf("read the sessions kept over the restart: %w", err)
	}
	hbCtx, stopHeartbeat := context.WithCancel(context.Background())
	defer stopHeartbeat()
	hbDone := make(chan struct{})
	go func() {
		srv.RunTabHeartbeat(hbCtx)
		close(hbDone)
	}()

	// ReadTimeout is intentionally unset: WebSockets, accepted file uploads,
	// speech transcription, and proxied forwarded-port requests manage their
	// own connection lifetimes and deadlines, while Server.Handler arms a
	// per-request body read deadline at the outermost layer for every request
	// carrying a body before any route or auth check runs.
	hs := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	// Bound before serving: a port taken fails the start here.
	addr := cfg.Listen
	if addr == "" {
		addr = ":http"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	errc := make(chan error, 1)
	go func() {
		log.Info("corral listening", "addr", cfg.Listen, "public_url", cfg.Origin(), "version", version)
		errc <- hs.Serve(ln)
	}()
	srv.StartRestore(reopen)
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	log.Info("shutting down")
	// One budget for the whole stop. Nothing opens sessions any more; then
	// requests drain, and restores and starts under way finish, together; the heartbeat
	// stops; the terminals close, as stopped (their records kept), and what
	// is written as they end is waited for; then forwards, recordings and
	// background work. The budget spent: left as after a crash.
	stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	srv.BeginShutdown(stopCtx)
	var drain sync.WaitGroup
	drain.Add(2)
	go func() {
		defer drain.Done()
		hctx, hcancel := context.WithTimeout(stopCtx, 8*time.Second)
		defer hcancel()
		_ = hs.Shutdown(hctx)
	}()
	go func() {
		defer drain.Done()
		srv.WaitRestores(stopCtx)
		srv.WaitReconnects(stopCtx)
		terms.WaitStarts(stopCtx)
	}()
	drain.Wait()
	stopHeartbeat()
	select {
	case <-hbDone:
	case <-stopCtx.Done():
	}
	// Terminals first: closing their SSH connections cannot block and unblocks
	// anything still waiting on them (forwards borrowing them included).
	done := make(chan struct{})
	go func() {
		terms.Shutdown()
		if !terms.WaitEnds(stopCtx) {
			log.Warn("gave up waiting for the ends of sessions to be recorded")
		}
		srv.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-stopCtx.Done():
		log.Warn("gave up waiting for connections to close")
	}
	return nil
}

func acquireServerLock(dataDir string) (func(), error) {
	lockPath := filepath.Join(dataDir, "corral.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open server lock %s: %w", lockPath, err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("another corral server is already running for data directory %q (%s): %w", dataDir, lockPath, err)
		}
		return nil, fmt.Errorf("lock data directory %q (%s): %w", dataDir, lockPath, err)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())

	var once sync.Once
	return func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func pruneLogins(ctx context.Context, st *store.Store, authSvc *auth.Service) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		now := time.Now()
		idle, maxAge := authSvc.Timeouts()
		_ = st.PruneLoginSessions(ctx, now.Add(-idle).Unix(), now.Add(-maxAge).Unix())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
