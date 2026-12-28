// Command gemini-usage-hub runs the lightweight Jetson Orin Nano smart hub
// for multi-account Google AI One quota aggregation, math-based recommendations,
// remote collector trigger dispatch, and reset-event sentinel monitoring.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"gemini-usage-hub/internal/notify"
	"gemini-usage-hub/internal/sentinel"
	"gemini-usage-hub/internal/server"
	"gemini-usage-hub/internal/store"
)

func main() {
	defaultData := filepath.Join("data", "hub-state.json")
	addr := flag.String("addr", envOr("HUB_ADDR", "0.0.0.0:8787"), "HTTP listen address")
	dataPath := flag.String("data", envOr("HUB_DATA", defaultData), "Persistent JSON state path")
	token := flag.String("token", os.Getenv("HUB_TOKEN"), "Optional shared secret (X-Hub-Token)")
	flag.Parse()

	st, err := store.Open(*dataPath)
	if err != nil {
		log.Fatalf("open store %s: %v", *dataPath, err)
	}

	srv, err := server.New(st, notify.New(), sentinel.New(), *token)
	if err != nil {
		log.Fatalf("init server: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Outbound official QQ Bot API v2 WebSocket gateway supervisor (hot-reloads on settings save)
	go srv.StartQQBot(ctx)

	// Local headless WSL2 official agy CLI multi-account quota collector & heartbeat loop
	go srv.StartWSLCollector(ctx)

	// Low-frequency transient headless Chrome CDP collector for Google Flow video credits
	go srv.StartFlowCollector(ctx)

	// Background quota-reset public RSS sentinel loop
	go func() {
		// Initial check 5 seconds after boot
		select {
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
			return
		}
		for {
			cfg := st.Settings().Sentinel
			if cfg.Enabled && len(cfg.FeedURLs) > 0 {
				if _, status, err := srv.RunSentinelOnce(ctx); err != nil {
					log.Printf("[sentinel] error: %v", err)
				} else {
					log.Printf("[sentinel] %s", status)
				}
			}
			interval := cfg.IntervalMinutes
			if interval < 10 {
				interval = 30
			}
			select {
			case <-time.After(time.Duration(interval) * time.Minute):
			case <-ctx.Done():
				return
			}
		}
	}()

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("GeminiUsage Hub listening on http://%s (data: %s, auth: %v)", *addr, *dataPath, *token != "")
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down hub...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutCtx)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
