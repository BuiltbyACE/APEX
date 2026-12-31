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

	"apex/backend/internal/domain"
	"apex/backend/internal/edge"
	"apex/backend/internal/logsafe"
)

func envBool(name string) bool {
	v := os.Getenv(name)
	return v == "1" || v == "true" || v == "TRUE"
}

func main() {
	os.Exit(run())
}

func run() int {
	logger := slog.New(logsafe.NewHandler(os.Stdout))
	slog.SetDefault(logger)

	devMode := flag.Bool("dev", envBool("APEX_DEV_MODE"), "explicit development mode (insecure local defaults; never use for candidates)")
	addr := flag.String("addr", ":8080", "listen address")
	dbPath := flag.String("db", "data/edge.sqlite", "edge SQLite database path")
	contractsDir := flag.String("contracts", "", "JSON Schema directory (default: auto-detect)")
	staffToken := flag.String("staff-token", os.Getenv("APEX_STAFF_TOKEN"), "dev-only shared staff token (rejected in non-dev mode)")
	staffCredsRaw := flag.String("staff-credentials", os.Getenv("APEX_STAFF_CREDENTIALS"), "JSON map of staff_id -> {secret, role, institution_id}")
	centralURL := flag.String("central-url", os.Getenv("APEX_CENTRAL_URL"), "central base URL for outbox sync")
	centralToken := flag.String("central-token", os.Getenv("APEX_CENTRAL_TOKEN"), "central sync bearer token")
	deviceID := flag.String("edge-device-id", "edge-1", "edge device identity")
	deviceSecret := flag.String("edge-device-secret", os.Getenv("APEX_EDGE_DEVICE_SECRET"), "per-device HMAC secret for central sync")
	sebConfigKey := flag.String("seb-config-key", os.Getenv("APEX_SEB_CONFIG_KEY"), "pinned SEB Config Key")
	sebCheckHTML := flag.String("seb-check-html", "apps/candidate-web/seb-check.html", "SEB early-check HTML page")
	syncInterval := flag.Duration("sync-interval", 5*time.Second, "background outbox send interval (0 disables)")
	deadlineInterval := flag.Duration("deadline-interval", time.Second, "deadline sweep interval (0 disables)")
	tlsCert := flag.String("tls-cert", "", "TLS certificate path (required in non-dev mode)")
	tlsKey := flag.String("tls-key", "", "TLS private key path (required in non-dev mode)")
	flag.Parse()

	staffCreds := map[string]domain.StaffAccount{}
	if *staffCredsRaw != "" {
		if err := json.Unmarshal([]byte(*staffCredsRaw), &staffCreds); err != nil {
			logger.Error("staff-credentials JSON invalid")
			return 1
		}
	}

	cfg := edge.Config{
		DBPath:           *dbPath,
		ContractsDir:     *contractsDir,
		StaffToken:       *staffToken,
		StaffCredentials: staffCreds,
		DevMode:          *devMode,
		CentralURL:       *centralURL,
		CentralToken:     *centralToken,
		EdgeDeviceID:     *deviceID,
		EdgeDeviceSecret: *deviceSecret,
		SEBConfigKey:     *sebConfigKey,
		SEBCheckHTML:     *sebCheckHTML,
		TLSCertPath:      *tlsCert,
		TLSKeyPath:       *tlsKey,
	}
	if err := edge.ValidateConfig(cfg); err != nil {
		logger.Error("edge startup configuration rejected", "dev_mode", cfg.DevMode)
		return 1
	}

	srv, err := edge.New(cfg)
	if err != nil {
		logger.Error("start edge", "error", err)
		return 1
	}
	defer srv.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sweepCtx, cancelSweep := context.WithCancel(ctx)
	done, err := srv.StartDeadlineWorker(sweepCtx, *deadlineInterval)
	if err != nil {
		logger.Error("deadline worker startup failed", "error", err)
		cancelSweep()
		return 1
	}
	defer func() {
		cancelSweep()
		<-done
	}()

	if *centralURL != "" && *syncInterval > 0 {
		go func() {
			ticker := time.NewTicker(*syncInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					n, err := srv.Sender.SendOnce(ctx)
					if err != nil {
						logger.Warn("outbox sync failed; answering remains unaffected", "error", err)
					} else if n > 0 {
						logger.Info("outbox synced", "items_sent", n)
					}
				}
			}
		}()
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

	logger.Info("edge listening", "addr", *addr, "tls", cfg.TLSCertPath != "", "dev_mode", cfg.DevMode)
	var errListen error
	if *tlsCert != "" && *tlsKey != "" {
		errListen = httpSrv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		errListen = httpSrv.ListenAndServe()
	}
	if errListen != nil && !errors.Is(errListen, http.ErrServerClosed) {
		logger.Error("http server", "error", errListen)
		return 1
	}
	return 0
}
