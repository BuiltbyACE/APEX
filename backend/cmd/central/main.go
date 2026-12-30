package main

import (
	"context"
	"encoding/json"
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
	"apex/backend/internal/domain"
	"apex/backend/internal/logsafe"
	"apex/backend/internal/store"
)

func envBool(name string) bool {
	v := os.Getenv(name)
	return v == "1" || v == "true" || v == "TRUE"
}

func main() {
	logger := slog.New(logsafe.NewHandler(os.Stdout))
	slog.SetDefault(logger)

	devMode := flag.Bool("dev", envBool("APEX_DEV_MODE"), "explicit development mode (disables HMAC/TLS enforcement; local use only)")
	addr := flag.String("addr", ":8081", "listen address")
	dbPath := flag.String("db", "data/central.sqlite", "central SQLite database path")
	contractsDir := flag.String("contracts", "", "JSON Schema directory (default: auto-detect)")
	authToken := flag.String("auth-token", os.Getenv("APEX_CENTRAL_TOKEN"), "edge sync bearer token")
	tlsCert := flag.String("tls-cert", "", "TLS certificate path (required in non-dev mode)")
	tlsKey := flag.String("tls-key", "", "TLS private key path (required in non-dev mode)")
	staffCredsRaw := flag.String("staff-credentials", os.Getenv("APEX_STAFF_CREDENTIALS"), "JSON map of staff_id -> {secret, role, institution_id}")
	edgeDevicesRaw := flag.String("edge-devices", os.Getenv("APEX_EDGE_DEVICES"), "JSON map of edge_device_id -> HMAC secret")
	flag.Parse()

	// Fail fast on non-dev config before opening/creating a database file.
	if err := central.ValidateConfig(central.Config{
		AuthToken: *authToken, TLSCertPath: *tlsCert, TLSKeyPath: *tlsKey, DevMode: *devMode,
	}); err != nil {
		logger.Error("central startup configuration rejected", "dev_mode", *devMode)
		os.Exit(1)
	}

	staffCreds := map[string]domain.StaffAccount{}
	if *staffCredsRaw != "" {
		if err := json.Unmarshal([]byte(*staffCredsRaw), &staffCreds); err != nil {
			logger.Error("staff-credentials JSON invalid")
			os.Exit(1)
		}
	}
	edgeDevices := map[string]string{}
	if *edgeDevicesRaw != "" {
		if err := json.Unmarshal([]byte(*edgeDevicesRaw), &edgeDevices); err != nil {
			logger.Error("edge-devices JSON invalid")
			os.Exit(1)
		}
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := db.Migrate(ctx, store.CentralMigrations); err != nil {
		logger.Error("migrate central db", "error", err)
		os.Exit(1)
	}

	srv := central.New(db, v, *authToken)
	srv.DevMode = *devMode
	for id, acct := range staffCreds {
		srv.StaffCredentials[id] = acct
	}
	for id, secret := range edgeDevices {
		if err := srv.ConfigureDeviceSecret(ctx, id, secret); err != nil {
			logger.Error("configure edge device", "error", err)
			os.Exit(1)
		}
	}

	httpSrv := &http.Server{
		Addr: *addr, Handler: srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	logger.Info("central listening", "addr", *addr, "tls", *tlsCert != "", "dev_mode", *devMode)
	var errListen error
	if *tlsCert != "" && *tlsKey != "" {
		errListen = httpSrv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		errListen = httpSrv.ListenAndServe()
	}
	if errListen != nil && !errors.Is(errListen, http.ErrServerClosed) {
		logger.Error("http server", "error", errListen)
		os.Exit(1)
	}
}
