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

	"github.com/aahemm/SoloS3/internal/config"
	"github.com/aahemm/SoloS3/internal/meta"
	"github.com/aahemm/SoloS3/internal/objects"
	"github.com/aahemm/SoloS3/internal/s3"
	"github.com/aahemm/SoloS3/internal/sigv4"
	"github.com/aahemm/SoloS3/internal/weed"
)

func main() {
	cfg, err := config.FromEnv()
	if err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := meta.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("database", "err", err)
		os.Exit(1)
	}
	defer db.Close()

	blobs := weed.New(cfg.WeedMaster, cfg.Replication, cfg.UsePublicURL)
	svc := &objects.Service{Meta: db, Weed: blobs, ChunkSize: cfg.ChunkBytes}
	go sweep(ctx, svc, cfg.PendingTTL)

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
	slog.Info("listening", "addr", cfg.ListenAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("listen", "err", err)
		os.Exit(1)
	}
}

func sweep(ctx context.Context, svc *objects.Service, ttl time.Duration) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := svc.Sweep(ctx, ttl); err != nil {
				slog.Error("sweep", "err", err)
			}
		}
	}
}
