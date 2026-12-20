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
	"syscall"
	"time"

	"honeyhit/internal/admin"
	"honeyhit/internal/config"
	"honeyhit/internal/health"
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
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: honeyhit (reads app.yaml from the working directory)")
	}
	flag.Parse()
	if flag.NArg() != 0 {
		return errors.New("unexpected arguments: honeyhit reads app.yaml from the working directory")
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

	// Reserve the admin port first so a conflicting bait cannot prevent recovery.
	al, err := net.Listen("tcp", cfg.Admin.Listen)
	if err != nil {
		return fmt.Errorf("admin listen: %w", err)
	}
	defer al.Close()
	hl := health.New()
	manager, err := admin.NewManager(ctx, cfg, st, hl, logger)
	if err != nil {
		return err
	}
	defer manager.Close()
	adminSrv := &http.Server{
		Handler:           (&admin.Server{Store: st, Health: hl, Manager: manager, Logger: logger}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	logger.Info("listening", "listener", "admin", "addr", al.Addr().String())
	allowed := &admin.AllowListener{Listener: al, Manager: manager, Logger: logger}
	done := make(chan error, 1)
	go func() { done <- adminSrv.Serve(allowed) }()
	select {
	case err := <-done:
		return fmt.Errorf("admin serve: %w", err)
	case <-ctx.Done():
		logger.Info("shutting down")
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return adminSrv.Shutdown(sctx)
	}
}
