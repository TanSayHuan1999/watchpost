// watchpost — a watchdog for live services.
//
// It exists because the failures that hurt are silent: a nightly
// backup that never ran, a service wiped by a server rebuild and
// found days later. watchpost polls every target's health endpoint
// every minute, its certificate expiry hourly, its backup freshness
// every 10 minutes and its deployed version against GitHub main
// every 30 minutes, debounces the blips, records every transition,
// and pushes an ntfy alert for every change that matters.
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
	if _, err := pool.Exec(ctx, migrations.Stage3SQL); err != nil {
		log.Fatalf("applying stage 3 migrations: %v", err)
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
			VersionURL: t.VersionURL, VersionRepo: t.VersionRepo,
		}
	}
	if err := st.SeedTargets(ctx, seeds); err != nil {
		log.Fatalf("seeding targets: %v", err)
	}

	// The dispatcher is wired even when NTFY_TOPIC is unset: every
	// alert-worthy event then records its 'ntfy not configured'
	// attempt instead of vanishing silently.
	dispatcher := &monitor.Dispatcher{
		Sender:   &monitor.NtfySender{Server: cfg.NtfyServer, Topic: cfg.NtfyTopic},
		Recorder: st,
		Logf:     log.Printf,
	}
	checker := &monitor.Checker{
		Store: st, Logf: log.Printf,
		GitHubAPIBase: cfg.GitHubAPIBase, GitHubToken: cfg.GitHubToken,
		Alerter: dispatcher,
	}
	go func() {
		if err := checker.Run(ctx); err != nil {
			log.Printf("checker stopped: %v", err)
		}
	}()

	srv := &httpapi.Server{Store: st}
	addr := ":" + cfg.Port
	if cfg.NtfyTopic == "" {
		log.Printf("watchpost listening on %s (targets=%d, ntfy NOT configured — alert attempts will be recorded as such)", addr, len(seeds))
	} else {
		log.Printf("watchpost listening on %s (targets=%d, ntfy topic set on %s)", addr, len(seeds), cfg.NtfyServer)
	}
	httpSrv := &http.Server{Addr: addr, Handler: srv.Routes()}
	go func() {
		<-ctx.Done()
		_ = httpSrv.Close()
	}()
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
