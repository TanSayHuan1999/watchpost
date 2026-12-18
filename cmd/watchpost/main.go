// watchpost — a watchdog for live services.
//
// It exists because the failures that hurt are silent: a nightly
// backup that never ran, a service wiped by a server rebuild and
// found days later. watchpost polls every target's health endpoint
// every minute, its certificate expiry hourly and its backup
// freshness every 10 minutes, debounces the blips, records every
// transition, and (in later stages) shouts when something stops
// being fine.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/TanSayHuan1999/watchpost/internal/config"
	"github.com/TanSayHuan1999/watchpost/internal/httpapi"
	"github.com/TanSayHuan1999/watchpost/internal/monitor"
	"github.com/TanSayHuan1999/watchpost/internal/store"
	"github.com/TanSayHuan1999/watchpost/migrations"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("parsing DATABASE_URL: %v", err)
	}
	poolCfg.MaxConns = 10
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		log.Fatalf("connecting to postgres: %v", err)
	}
	defer pool.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if _, err := pool.Exec(ctx, migrations.InitSQL); err != nil {
		log.Fatalf("applying migrations: %v", err)
	}
	if _, err := pool.Exec(ctx, migrations.Stage2SQL); err != nil {
		log.Fatalf("applying stage 2 migrations: %v", err)
	}
	st := &store.PostgresStore{Pool: pool}
	seeds := make([]monitor.Target, len(cfg.Targets))
	for i, t := range cfg.Targets {
		maxAge := t.FreshMaxAgeSeconds
		if t.FreshURL != "" && maxAge <= 0 {
			maxAge = monitor.DefaultFreshMaxAgeSeconds
		}
		seeds[i] = monitor.Target{
			Name: t.Name, HealthURL: t.HealthURL,
			FreshURL: t.FreshURL, FreshMaxAgeSeconds: maxAge,
		}
	}
	if err := st.SeedTargets(ctx, seeds); err != nil {
		log.Fatalf("seeding targets: %v", err)
	}

	checker := &monitor.Checker{Store: st, Logf: log.Printf}
	go func() {
		if err := checker.Run(ctx); err != nil {
			log.Printf("checker stopped: %v", err)
		}
	}()

	srv := &httpapi.Server{Store: st}
	addr := ":" + cfg.Port
	log.Printf("watchpost listening on %s (targets=%d)", addr, len(seeds))
	httpSrv := &http.Server{Addr: addr, Handler: srv.Routes()}
	go func() {
		<-ctx.Done()
		_ = httpSrv.Close()
	}()
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
