package main

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/zenkiet/bundle-pilot/internal/domain"
	"github.com/zenkiet/bundle-pilot/internal/env"
	"github.com/zenkiet/bundle-pilot/internal/infrastructure/bundlefs"
)

func TestRunRecordsOneStart(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	log := slog.New(slog.DiscardHandler)
	cfg := env.Config{Dist: t.TempDir(), Addr: ln.Addr().String()}

	if err := run(cfg, log); err == nil {
		t.Fatal("run on a busy port succeeded")
	}
	if got := recorded(t, cfg.Dist); len(got) != 0 {
		t.Fatalf("events after a failed start: %+v", got)
	}

	_ = ln.Close()
	for i := range 2 {
		before := time.Now()
		done := make(chan error, 1)
		go func() { done <- run(cfg, log) }()
		waitHealthy(t, "http://"+cfg.Addr+"/healthz", done)
		if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		got := recorded(t, cfg.Dist)
		if len(got) != i+1 || got[i].Kind != "start" || got[i].At.Before(before) {
			t.Fatalf("events after run %d: %+v", i+1, got)
		}
	}
}

func waitHealthy(t *testing.T, url string, done <-chan error) {
	t.Helper()
	for range 250 {
		if res, err := http.DefaultClient.Get(url); err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			return
		}
		select {
		case err := <-done:
			t.Fatalf("run ended early: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Fatal("gateway did not start")
}

func recorded(t *testing.T, dist string) []domain.Event {
	t.Helper()
	src, err := bundlefs.New(dist, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	return src.Events(0, 10)
}
