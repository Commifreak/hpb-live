// Command hpb-live is a live dashboard for the Nextcloud Talk High
// Performance Backend (AIO Talk container: signaling server, Janus, eturnal,
// NATS).
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // allow TZ=Europe/Berlin in a scratch image

	_ "golang.org/x/crypto/x509roots/fallback" // CA roots for TLS checks in a scratch image

	"github.com/commifreak/hpb-live/internal/collector"
	"github.com/commifreak/hpb-live/internal/config"
	"github.com/commifreak/hpb-live/internal/logx"
	"github.com/commifreak/hpb-live/internal/store"
	"github.com/commifreak/hpb-live/internal/web"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	if len(os.Args) > 1 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Println(version)
		return
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration error:", err)
		os.Exit(2)
	}
	logx.SetDebug(cfg.Debug)
	logx.Infof("hpb-live %s starting (uid=%d)", version, os.Getuid())
	if cfg.Debug {
		logx.Infof("debug mode enabled; configuration: %v", cfg.Summary())
	}
	if cfg.AuthDisabled {
		logx.Warnf("authentication is disabled (AUTH_DISABLED=true)")
	}

	st, err := store.Open(cfg.DataDir, collector.MetricKeys, cfg.RetentionRaw, cfg.RetentionMinute, cfg.RetentionHour,
		store.DailyFromAverage(collector.DailyAverageKeys...))
	if err != nil {
		logx.Errorf("database: %v", err)
		os.Exit(1)
	}
	defer st.Close()
	salt, err := st.Secret("hash_salt", 16)
	if err != nil {
		logx.Errorf("database: %v", err)
		os.Exit(1)
	}
	cookieKey, err := st.Secret("cookie_key", 32)
	if err != nil {
		logx.Errorf("database: %v", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	col := collector.New(cfg, version, salt)
	go col.Run(ctx, func(s *collector.Snapshot) {
		if err := st.Insert(s.Time, s.Metrics); err != nil {
			logx.Errorf("store: %v", err)
		}
	})

	srv := web.New(cfg, col, st, cookieKey, version)
	if err := srv.ListenAndServe(ctx); err != nil {
		logx.Errorf("http: %v", err)
		os.Exit(1)
	}
	logx.Infof("shutting down")
	time.Sleep(100 * time.Millisecond)
}
