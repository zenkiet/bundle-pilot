package usecase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenkiet/bundle-pilot/internal/domain"
	"github.com/zenkiet/bundle-pilot/internal/gen/configv1"
)

type Source interface {
	Stamp() uint64
	Load() (domain.Inventory, error)
	ReadConfig() (*configv1.Config, error)
	WriteConfig(pb *configv1.Config, by, note string) (revision string, err error)
	History() ([]domain.Revision, error)
	Revision(id string) (*configv1.Config, error)
	PutBundle(ctx context.Context, name string, r io.Reader) (files int, replaced bool, err error)
	DeleteBundle(ctx context.Context, name string) error
	SyncState() (at time.Time, objects int, lastErr string)
	CheckSource(ctx context.Context, src domain.Source) (zips, ignored, wouldRemove []string, err error)
	Record(es ...domain.Event)
	Events(after int64, limit int) []domain.Event
	TokenUsed(name string, now time.Time)
	TokensUsed() map[string]time.Time
	Close() error
}

var (
	errAdminRequired = errors.New("admin account required: set auth username and password")
	ErrDefaultBundle = errors.New("default bundle")
)

type Catalog struct {
	src       Source
	log       *slog.Logger
	reloading sync.Mutex
	writing   sync.Mutex
	notifyMu  sync.Mutex
	changed   chan struct{}
	seen      atomic.Uint64
	retry     atomic.Bool
	reloads   atomic.Uint64
	lastErr   atomic.Pointer[string]
	cur       atomic.Pointer[domain.Snapshot]
}

func NewCatalog(src Source, log *slog.Logger) *Catalog {
	return &Catalog{src: src, log: log, changed: make(chan struct{})}
}

func (c *Catalog) Changed() <-chan struct{} {
	c.notifyMu.Lock()
	ch := c.changed
	c.notifyMu.Unlock()
	return ch
}

func (c *Catalog) notify() {
	c.notifyMu.Lock()
	close(c.changed)
	c.changed = make(chan struct{})
	c.notifyMu.Unlock()
}

func (c *Catalog) Current() *domain.Snapshot { return c.cur.Load() }

func (c *Catalog) Stats() (reloads uint64, lastErr string) {
	if p := c.lastErr.Load(); p != nil {
		lastErr = *p
	}
	return c.reloads.Load(), lastErr
}

// Config includes secrets; it is empty before the first save.
func (c *Catalog) Config() (*configv1.Config, error) {
	pb, err := c.src.ReadConfig()
	if errors.Is(err, fs.ErrNotExist) {
		return &configv1.Config{}, nil
	}
	return pb, err
}

// UpdateConfig runs one at a time, so read-modify-writes cannot lose each other, and never
// overwrites an unreadable config.pb, which holds the admin account. It returns the revision id,
// "" when the save made none.
func (c *Catalog) UpdateConfig(by, note string, edit func(cur *configv1.Config) (*configv1.Config, error)) (string, error) {
	c.writing.Lock()
	defer c.writing.Unlock()
	cur, err := c.src.ReadConfig()
	firstSave := c.Current().Setup != ""
	switch {
	case errors.Is(err, fs.ErrNotExist) && firstSave:
		cur = &configv1.Config{}
	case errors.Is(err, fs.ErrNotExist):
		return "", errors.New("config.pb is missing: restore it, or restart the gateway to run setup again")
	case err != nil:
		return "", fmt.Errorf("config.pb is unreadable, so it is not overwritten: %w", err)
	}
	next, err := edit(cur)
	if err == nil {
		_, err = domain.ParseConfig(next)
	}
	if err != nil {
		return "", err
	}
	if next.GetAuth().GetUsername() == "" {
		return "", errAdminRequired
	}
	domain.HashAuth(next)
	rev, err := c.src.WriteConfig(next, by, note)
	if err != nil {
		return "", err
	}
	if err := c.Reload(); err != nil {
		c.log.Error("config saved, but the reload failed, keeping previous snapshot", "error", err)
	}
	return rev, nil
}

// History is newest first.
func (c *Catalog) History() ([]domain.Revision, error) { return c.src.History() }

func (c *Catalog) Revision(id string) (*configv1.Config, error) { return c.src.Revision(id) }

// PutBundle stores outside the reload lock, so a slow upload never blocks the watcher.
func (c *Catalog) PutBundle(ctx context.Context, name string, r io.Reader) (files int, replaced bool, err error) {
	if files, replaced, err = c.src.PutBundle(ctx, name, r); err == nil {
		err = c.Reload()
	}
	return files, replaced, err
}

func (c *Catalog) DeleteBundle(ctx context.Context, name string) error {
	c.writing.Lock()
	defer c.writing.Unlock()
	if c.Current().Default.Version == name {
		return ErrDefaultBundle
	}
	if err := c.src.DeleteBundle(ctx, name); err != nil {
		return err
	}
	return c.Reload()
}

func (c *Catalog) Close() error {
	c.reloading.Lock()
	defer c.reloading.Unlock()
	return c.src.Close()
}

func (c *Catalog) SyncState() (at time.Time, objects int, lastErr string) { return c.src.SyncState() }

func (c *Catalog) CheckSource(ctx context.Context, src domain.Source) (zips, ignored, wouldRemove []string, err error) {
	return c.src.CheckSource(ctx, src)
}

func (c *Catalog) TokenUsed(name string, now time.Time) { c.src.TokenUsed(name, now) }

func (c *Catalog) TokensUsed() map[string]time.Time { return c.src.TokensUsed() }

func (c *Catalog) Record(es ...domain.Event) {
	if len(es) == 0 {
		return
	}
	c.src.Record(es...)
	c.notify()
}

// Events is oldest first; after 0 gives the newest.
func (c *Catalog) Events(after int64, limit int) []domain.Event { return c.src.Events(after, limit) }

// Reload keeps the current snapshot serving on error.
func (c *Catalog) Reload() error {
	c.reloading.Lock()
	defer c.reloading.Unlock()
	err := c.reload()
	if err == nil {
		c.reloads.Add(1)
		c.lastErr.Store(nil)
	} else {
		c.lastErr.Store(new(err.Error()))
	}
	return err
}

// reload records the stamp before loading, so a change that lands mid-load leaves a different
// stamp and triggers the next reload.
func (c *Catalog) reload() error {
	start := time.Now()
	c.seen.Store(c.src.Stamp())
	inv, err := c.src.Load()
	c.retry.Store(err != nil || inv.Retry)
	if err != nil {
		return err
	}
	prev, prevDefault := c.cur.Load(), ""
	if prev != nil {
		prevDefault = prev.Default.Version
	}
	snap := domain.NewSnapshot(inv, time.Now(), prevDefault)
	c.cur.Store(snap)
	if prev != nil {
		var batch []domain.Event
		batch = appendMissing(batch, "issue", snap, prev)
		batch = appendMissing(batch, "issue_cleared", prev, snap)
		if len(batch) > 0 {
			c.src.Record(batch...)
		}
	}
	c.notify()
	for _, e := range snap.Errors {
		c.log.Error(e.Text, "code", e.Code)
	}
	for _, issue := range snap.Issues {
		c.log.Warn(issue.Text, "code", issue.Code)
	}
	versions := make([]string, 0, len(snap.Bundles()))
	for _, b := range snap.Bundles() {
		versions = append(versions, b.Version)
	}
	c.log.Info("snapshot ready",
		"bundles", versions,
		"default", snap.Default.Version,
		"default_from", snap.DefaultFrom,
		"base_path", snap.BasePath,
		"rules", len(snap.Config.Rules),
		"steps", len(snap.Config.Backend),
		"took", time.Since(start).Round(time.Millisecond).String())
	if prev == nil || !slices.Equal(prev.Bundles(), snap.Bundles()) {
		debug.FreeOSMemory() // checking zips leaves tens of MiB of decoder garbage behind
	}
	return nil
}

func appendMissing(dst []domain.Event, kind string, from, other *domain.Snapshot) []domain.Event {
	key := func(i domain.Issue) domain.Issue {
		return domain.Issue{Code: i.Code, Rule: i.Rule, Bundle: i.Bundle, Token: i.Token}
	}
	seen := map[domain.Issue]bool{}
	for _, i := range slices.Concat(other.Errors, other.Issues) {
		seen[key(i)] = true
	}
	for _, i := range slices.Concat(from.Errors, from.Issues) {
		if seen[key(i)] {
			continue
		}
		seen[key(i)] = true
		dst = append(dst, domain.Event{Kind: kind, Code: i.Code, Rule: i.Rule, Bundle: i.Bundle, Token: i.Token, Reason: i.Reason})
	}
	return dst
}

// Watch retries a failure that may clear by itself, backing off up to a minute.
func (c *Catalog) Watch(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	backoff, waited := every, time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if c.src.Stamp() == c.seen.Load() {
			if !c.retry.Load() {
				continue
			}
			waited += every
			if waited < backoff {
				continue
			}
		}
		if err := c.Reload(); err != nil {
			c.log.Error("reload failed, keeping previous snapshot", "error", err)
		}
		waited, backoff = 0, min(2*backoff, time.Minute)
		if !c.retry.Load() {
			backoff = every
		}
	}
}
