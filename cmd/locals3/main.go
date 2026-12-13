package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aahemm/localS3/internal/config"
	"github.com/aahemm/localS3/internal/objects"
	"github.com/aahemm/localS3/internal/s3"
	"github.com/aahemm/localS3/internal/sigv4"
	"github.com/aahemm/localS3/internal/store"
)

func main() {
	cfg, err := config.FromEnv()
	if err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		slog.Error("data dir", "err", err)
		os.Exit(1)
	}
	svc := &objects.Service{Store: st}
	go sweep(ctx, svc, cfg.OrphanTTL)

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           &s3.Handler{Objects: svc, Keys: sigv4.Keys{cfg.AccessKey: cfg.SecretKey}, Region: cfg.Region, OwnerID: cfg.OwnerID},
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	slog.Info("listening", "addr", cfg.ListenAddr, "data_dir", st.Root)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("listen", "err", err)
		os.Exit(1)
	}
}

// sweep removes upload scratch files and blobs no record names. The TTL
// keeps blobs that a publish is still naming into a record.
func sweep(ctx context.Context, svc *objects.Service, ttl time.Duration) {
	tick := time.NewTicker(config.DefaultSweepEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := svc.Sweep(ttl); err != nil {
				slog.Error("sweep", "err", err)
			}
		}
	}
}
