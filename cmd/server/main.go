// Command server runs the misskey-files-proxy HTTP daemon: it answers /files/*
// requests, either streaming a storedInternal file straight off local disk or, once
// a key has been migrated, issuing a 302 to its R2 location.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nananek/misskey-files-proxy/internal/config"
	"github.com/nananek/misskey-files-proxy/internal/driveindex"
	"github.com/nananek/misskey-files-proxy/internal/httpapi"
	"github.com/nananek/misskey-files-proxy/internal/netutil"
	"github.com/nananek/misskey-files-proxy/internal/state"
)

func main() {
	configPath := flag.String("config", "config.yaml", "path to config file")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("load config", "err", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	idx, err := driveindex.Open(ctx, cfg.Postgres.DSN)
	if err != nil {
		logger.Error("open drive index", "err", err)
		os.Exit(1)
	}
	defer idx.Close()

	st, err := state.Open(cfg.StatePath)
	if err != nil {
		logger.Error("open state store", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	srv := &httpapi.Server{
		FilesDir:      cfg.FilesDir,
		Index:         idx,
		State:         st,
		PublicBaseURL: cfg.R2.PublicBaseURL,
		Logger:        logger,
	}
	if cfg.Upstream != "" {
		srv.Upstream = httpapi.NewUpstreamProxy(cfg.Upstream, logger)
		logger.Info("passing unowned keys to upstream", "upstream", cfg.Upstream)
	}

	ln, err := netutil.Listen(cfg.ListenAddr, cfg.ListenSocketMode)
	if err != nil {
		logger.Error("listen", "err", err)
		os.Exit(1)
	}

	httpServer := &http.Server{
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
		<-stop
		logger.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	logger.Info("listening", "addr", cfg.ListenAddr)
	if err := httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
		logger.Error("server error", "err", err)
		os.Exit(1)
	}
}
