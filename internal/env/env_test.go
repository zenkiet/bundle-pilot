package env

import (
	"testing"
	"time"
)

func TestLoadShutdownDelayAndPort(t *testing.T) {
	from := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	cfg, err := Load(from(map[string]string{"SHUTDOWN_DELAY": "0s"}))
	if err != nil || cfg.ShutdownDelay != 0 {
		t.Fatalf("got delay %v, err %v", cfg.ShutdownDelay, err)
	}
	if cfg, err := Load(from(nil)); err != nil || cfg.ShutdownDelay != 6*time.Second {
		t.Fatalf("default delay %v, err %v", cfg.ShutdownDelay, err)
	}
	if _, err := Load(from(map[string]string{"SHUTDOWN_DELAY": "-1s"})); err == nil {
		t.Fatal("negative SHUTDOWN_DELAY accepted")
	}
	if _, err := Load(from(map[string]string{"PORT": "70000"})); err == nil {
		t.Fatal("invalid PORT accepted")
	}
}
