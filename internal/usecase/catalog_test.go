package usecase

import (
	"log/slog"
	"testing"

	"github.com/zenkiet/bundle-pilot/internal/domain"
)

type stubSource struct{ Source }

func (stubSource) Record(...domain.Event) {}

func TestChangedNotifiesOnRecord(t *testing.T) {
	cat := NewCatalog(stubSource{}, slog.New(slog.DiscardHandler))
	ch := cat.Changed()
	cat.Record(domain.Event{Kind: "reload"})
	select {
	case <-ch:
	default:
		t.Fatal("Changed channel not closed after Record")
	}
	select {
	case <-cat.Changed():
		t.Fatal("next Changed channel already closed")
	default:
	}
}
