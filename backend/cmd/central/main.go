package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"apex/backend/internal/central"
	"apex/backend/internal/contracts"
	"apex/backend/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	addr := flag.String("addr", ":8081", "HTTP listen address")
	dbPath := flag.String("db", "data/central.sqlite", "central SQLite stub database path")
	contractsDir := flag.String("contracts", "", "JSON Schema directory (default: auto-detect)")
	authToken := flag.String("auth-token", os.Getenv("APEX_CENTRAL_TOKEN"), "required edge sync bearer token")
	flag.Parse()

	if *authToken == "" {
		logger.Error("auth-token or APEX_CENTRAL_TOKEN is required")
		os.Exit(1)
	}
	dir := *contractsDir
	if dir == "" {
		dir = contracts.DefaultDir()
	}
	v, err := contracts.Load(dir)
	if err != nil {
		logger.Error("load contracts", "error", err)
		os.Exit(1)
	}
	db, err := store.Open(*dbPath)
	if err != nil {
		logger.Error("open central db", "error", err)
		os.Exit(1)
	}
	defer db.Close()
	if err := db.Migrate(context.Background(), store.CentralMigrations); err != nil {
		logger.Error("migrate central db", "error", err)
		os.Exit(1)
	}

	srv := central.New(db, v, *authToken)
	httpSrv := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	logger.Info("central stub listening", "addr", *addr, "db", db.Path())
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("http server", "error", err)
		os.Exit(1)
	}
}
