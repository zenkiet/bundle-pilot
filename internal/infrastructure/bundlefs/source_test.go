package bundlefs

import (
	"log/slog"
	"testing"
	"time"

	"github.com/zenkiet/bundle-pilot/internal/domain"
)

func TestBatchRecordAndPruneTokenUse(t *testing.T) {
	s, err := New(t.TempDir(), slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	s.Record(domain.Event{Kind: "issue", Code: "a"}, domain.Event{Kind: "issue", Code: "b"})
	got := s.Events(0, 10)
	if len(got) != 2 || got[1].ID <= got[0].ID {
		t.Fatalf("unexpected events: %+v", got)
	}

	now := time.Now()
	s.TokenUsed("keep", now)
	s.TokenUsed("drop", now)
	s.pruneTokenUse([]domain.Token{{Name: "keep"}})
	used := s.TokensUsed()
	if _, ok := used["keep"]; !ok {
		t.Fatal("active token pruned")
	}
	if _, ok := used["drop"]; ok {
		t.Fatal("deleted token not pruned")
	}
}
