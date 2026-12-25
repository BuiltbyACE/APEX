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

	"apex/backend/internal/edge"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	addr := flag.String("addr", ":8080", "HTTP listen address")
	dbPath := flag.String("db", "data/edge.sqlite", "edge SQLite database path")
	contractsDir := flag.String("contracts", "", "JSON Schema directory (default: auto-detect)")
	staffToken := flag.String("staff-token", os.Getenv("APEX_STAFF_TOKEN"), "stub invigilator/operator token")
	centralURL := flag.String("central-url", os.Getenv("APEX_CENTRAL_URL"), "central base URL for outbox sync")
	centralToken := flag.String("central-token", os.Getenv("APEX_CENTRAL_TOKEN"), "central sync bearer token")
	deviceID := flag.String("edge-device-id", "edge-1", "edge device identity")
	sebConfigKey := flag.String("seb-config-key", os.Getenv("APEX_SEB_CONFIG_KEY"), "pinned SEB Config Key")
	sebCheckHTML := flag.String("seb-check-html", "apps/candidate-web/seb-check.html", "SEB early-check HTML page")
	syncInterval := flag.Duration("sync-interval", 5*time.Second, "background outbox send interval (0 disables)")
	tlsCert := flag.String("tls-cert", "", "TLS certificate path (HTTPS for SEB)")
	tlsKey := flag.String("tls-key", "", "TLS private key path")
	flag.Parse()

	if *sebConfigKey == "" {
		logger.Warn("SEB Config Key not set: development mode only, do not use with candidates")
	}
	if *staffToken == "" {
		logger.Warn("staff token not set: transfer and operator close are disabled")
	}

	srv, err := edge.New(edge.Config{
		DBPath:        *dbPath,
		ContractsDir:  *contractsDir,
		StaffToken:    *staffToken,
		CentralURL:    *centralURL,
		CentralToken:  *centralToken,
		EdgeDeviceID:  *deviceID,
		SEBConfigKey:  *sebConfigKey,
		SEBCheckHTML:  *sebCheckHTML,
	})
	if err != nil {
		logger.Error("start edge", "error", err)
		os.Exit(1)
	}
	defer srv.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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
						logger.Info("outbox synced", "items", n)
					}
				}
			}
		}()
	}

	httpSrv := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	logger.Info("edge listening", "addr", *addr, "db", srv.Service.DB.Path(), "tls", *tlsCert != "")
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
