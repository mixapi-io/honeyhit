// Command honeyhit runs the bait service described in docs/api.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"honeyhit/internal/admin"
	"honeyhit/internal/config"
	"honeyhit/internal/health"
	"honeyhit/internal/httpbait"
	"honeyhit/internal/sshbait"
	"honeyhit/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(logger); err != nil {
		logger.Error("honeyhit: fatal", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: honeyhit (reads config.yml from the working directory)")
	}
	flag.Parse()
	if flag.NArg() != 0 {
		return errors.New("unexpected arguments: honeyhit reads config.yml from the working directory")
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.Database.Path)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer st.Close()

	instanceID, err := st.InstanceID(ctx)
	if err != nil {
		return err
	}
	logger.Info("honeyhit starting", "version", admin.Version, "instance_id", instanceID, "db_path", cfg.Database.Path)

	hl := health.New()
	quietLog := log.New(io.Discard, "", 0) // scanners make protocol errors pure noise
	var shutdowns []func(context.Context) error

	// serve runs fn in the background, recording an unexpected exit in /healthz.
	serve := func(name string, fn func() error) {
		go func() {
			if err := fn(); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				logger.Error("listener failed", "listener", name, "err", err)
				hl.Fail(name, err)
			}
		}()
	}
	listen := func(name, addr string) net.Listener {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			logger.Error("listen failed", "listener", name, "addr", addr, "err", err)
			hl.Fail(name, err)
			return nil
		}
		logger.Info("listening", "listener", name, "addr", addr)
		return l
	}

	web, ssh := cfg.Baits.HTTP, cfg.Baits.SSH
	surfaces := admin.NewSurfaces(web.AdvertisedHosts, ssh.AdvertisedHosts, port(ssh.Listen))

	// ---- HTTP bait (plain HTTP; nginx in front terminates HTTPS) ----
	if len(web.AdvertisedHosts) > 0 {
		baitSrv := &http.Server{
			Handler:           &httpbait.Handler{Store: st, Logger: logger, TrustedProxies: cfg.RealIPFrom},
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       60 * time.Second,
			WriteTimeout:      60 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    64 << 10,
			ErrorLog:          quietLog,
		}
		if l := listen("http", web.Listen); l != nil {
			serve("http", func() error { return baitSrv.Serve(l) })
		}
		shutdowns = append(shutdowns, baitSrv.Shutdown)
	} else {
		logger.Info("baits.http.advertised_hosts empty: HTTP bait disabled")
	}

	// ---- SSH bait ----
	if len(ssh.AdvertisedHosts) > 0 {
		keys, err := sshbait.LoadOrCreateHostKeys(ctx, st)
		if err != nil {
			return fmt.Errorf("ssh host keys: %w", err)
		}
		sshSrv := &sshbait.Server{Store: st, HostKeys: keys, Logger: logger}
		if l := listen("ssh", ssh.Listen); l != nil {
			serve("ssh", func() error { return sshSrv.Serve(l) })
			shutdowns = append(shutdowns, func(context.Context) error { return l.Close() })
		}
	} else {
		logger.Info("baits.ssh.advertised_hosts empty: SSH bait disabled")
	}

	// ---- admin ----
	adminSrv := &http.Server{
		Handler: (&admin.Server{
			Store: st, Health: hl, Token: cfg.Admin.Token, Surfaces: surfaces, Logger: logger,
		}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          quietLog,
	}
	al, err := net.Listen("tcp", cfg.Admin.Listen)
	if err != nil {
		return fmt.Errorf("admin listen: %w", err)
	}
	logger.Info("listening", "listener", "admin", "addr", cfg.Admin.Listen)
	allowed := &admin.AllowListener{Listener: al, Allow: cfg.AdminAllow, Logger: logger}
	// Plain HTTP: the admin port is meant to be reached only over a private
	// network such as Tailscale, which already encrypts and authenticates peers.
	serve("admin", func() error { return adminSrv.Serve(allowed) })
	shutdowns = append(shutdowns, adminSrv.Shutdown)

	<-ctx.Done()
	logger.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, fn := range shutdowns {
		_ = fn(sctx)
	}
	return nil
}

func port(addr string) int {
	_, p, _ := net.SplitHostPort(addr)
	n, _ := strconv.Atoi(p)
	return n
}
