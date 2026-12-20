// Package env reads settings from environment variables; routing lives in config.pb.
package env

import (
	"cmp"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Addr          string
	Dist          string
	LogLevel      slog.Level
	BundleKey     ed25519.PublicKey
	Origins       []string
	ShutdownDelay time.Duration
}

func Load(getenv func(string) string) (Config, error) {
	env := func(key, fallback string) string { return cmp.Or(strings.TrimSpace(getenv(key)), fallback) }
	port := env("PORT", "8080")
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return Config{}, fmt.Errorf("PORT: %q is not a port between 1 and 65535", port)
	}
	delay, err := time.ParseDuration(env("SHUTDOWN_DELAY", "6s"))
	if err != nil || delay < 0 {
		return Config{}, fmt.Errorf("SHUTDOWN_DELAY: want a non-negative duration like 6s or 0s")
	}
	cfg := Config{Addr: ":" + port, Dist: env("DIST", "./dist"), ShutdownDelay: delay}
	if err := cfg.LogLevel.UnmarshalText([]byte(env("LOG_LEVEL", "info"))); err != nil {
		return cfg, fmt.Errorf("LOG_LEVEL: want debug, info, warn or error")
	}
	if k := env("BUNDLE_PUBKEY", ""); k != "" {
		key, err := hex.DecodeString(k)
		if err != nil {
			key, err = base64.StdEncoding.DecodeString(k)
		}
		if err != nil || len(key) != ed25519.PublicKeySize {
			return cfg, fmt.Errorf("BUNDLE_PUBKEY: want a 32-byte Ed25519 public key as hex or base64")
		}
		cfg.BundleKey = key
	}
	// The default lets the Bundle Pilot app in: its iOS WebView is capacitor://localhost, its
	// Android one https://localhost.
	for o := range strings.SplitSeq(env("CORS_ORIGINS", "capacitor://localhost,https://localhost"), ",") {
		if o = strings.TrimSpace(o); o == "" {
			continue
		}
		if o == "*" { // every origin, which the handler honors only once an admin password is set
			cfg.Origins = append(cfg.Origins, o)
			continue
		}
		u, err := url.Parse(o)
		if err != nil || u.Scheme == "" || u.Host == "" || strings.Trim(u.Path, "/") != "" {
			return cfg, fmt.Errorf("CORS_ORIGINS: %q is not an origin like https://portal.example.com", o)
		}
		cfg.Origins = append(cfg.Origins, u.Scheme+"://"+strings.ToLower(u.Host)) // as browsers send it
	}
	return cfg, nil
}
