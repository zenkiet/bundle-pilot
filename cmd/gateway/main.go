package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/zenkiet/bundle-pilot/internal/domain"
	"github.com/zenkiet/bundle-pilot/internal/env"
	"github.com/zenkiet/bundle-pilot/internal/handler"
	"github.com/zenkiet/bundle-pilot/internal/infrastructure/bundlefs"
	"github.com/zenkiet/bundle-pilot/internal/usecase"
)

const usage = "usage: gateway [check [DIST] | setup [-url URL] [DIST] | health | version | help]"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "-v", "--version":
			fmt.Println(handler.Version())
			return
		case "help", "-h", "--help":
			fmt.Println(usage)
			return
		}
	}
	cfg, err := env.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "check":
			os.Exit(check(cfg, os.Args[2:]))
		case "setup":
			os.Exit(setup(cfg, os.Args[2:]))
		case "health":
			os.Exit(health(cfg))
		default:
			fmt.Fprintf(os.Stderr, "unknown command %q\n%s\n", os.Args[1], usage)
			os.Exit(2)
		}
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	if err := run(cfg, log); err != nil {
		log.Error("exit", "error", err)
		os.Exit(1)
	}
}

func run(cfg env.Config, log *slog.Logger) error {
	if err := os.MkdirAll(cfg.Dist, 0o750); err != nil {
		return err
	}
	cat, err := catalog(cfg, log)
	if err != nil {
		return err
	}
	defer func() { _ = cat.Close() }()
	if err := cat.Reload(); err != nil {
		return fmt.Errorf("load %s: %w", cfg.Dist, err)
	}
	if t := cat.Current().Setup; t != "" {
		log.Error("first-run setup: enter this token in the Bundle Pilot app (gateway setup shows the link), or send it as X-Setup-Token with UpdateConfig", "token", t)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	wg.Go(func() { cat.Watch(ctx, 5*time.Second) })

	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:           handler.New(cat, cfg.Origins, log, ctx.Done()),
		Protocols:         &protocols,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	cat.Record(domain.Event{Kind: "start"})
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Info("listening", "addr", cfg.Addr, "dist", cfg.Dist)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	stop()
	if cfg.ShutdownDelay > 0 {
		time.Sleep(cfg.ShutdownDelay)
	}
	drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(drain); !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	log.Warn("drain timed out, closing open connections")
	return srv.Close()
}

func check(cfg env.Config, args []string) int {
	if len(args) > 0 {
		cfg.Dist = args[0]
	}
	cat, err := catalog(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer func() { _ = cat.Close() }()
	if err := cat.Reload(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	snap := cat.Current()
	for _, e := range snap.Errors {
		fmt.Println("error:", e.Text)
	}
	for _, w := range snap.Issues {
		fmt.Println("warning:", w.Text)
	}
	fmt.Printf("%d bundles, default %s (%s), %d rules, %d backend steps\n",
		len(snap.Bundles()), snap.Default.Version, snap.DefaultFrom, len(snap.Config.Rules), len(snap.Config.Backend))
	if len(snap.Errors) > 0 {
		return 1
	}
	return 0
}

func setup(cfg env.Config, args []string) int {
	fl := flag.NewFlagSet("setup", flag.ContinueOnError)
	addr := fl.String("url", "", "the gateway's address, for the app to add")
	if fl.Parse(args) != nil {
		return 2
	}
	if fl.NArg() > 0 {
		cfg.Dist = fl.Arg(0)
	}
	token, err := bundlefs.ReadSetupToken(cfg.Dist)
	if err != nil {
		fmt.Fprintln(os.Stderr, "no setup running in "+cfg.Dist+": it runs while the gateway has no config.pb")
		return 1
	}
	query := "setup=" + url.QueryEscape(token)
	if *addr != "" {
		query = "url=" + url.QueryEscape(*addr) + "&" + query
	}
	fmt.Println("token:", token)
	fmt.Println("link: ", "bundlepilot://add?"+query)
	return 0
}

func health(cfg env.Config) int {
	client := &http.Client{Timeout: 2 * time.Second}
	res, err := client.Get("http://127.0.0.1" + cfg.Addr + "/healthz")
	if err != nil {
		return 1
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func catalog(cfg env.Config, log *slog.Logger) (*usecase.Catalog, error) {
	src, err := bundlefs.New(cfg.Dist, log, cfg.BundleKey)
	if err != nil {
		return nil, err
	}
	return usecase.NewCatalog(src, log), nil
}
