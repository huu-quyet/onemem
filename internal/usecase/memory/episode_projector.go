package memory

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

// episodeRebuildTimeout bounds one background rebuild. A session is at most a
// few thousand events, so a rebuild that takes longer is stuck, not slow.
const episodeRebuildTimeout = 30 * time.Second

// EpisodeProjector rebuilds episodes off the request path. POST /v1/events only
// hands it a session id; the rebuild runs on a background goroutine with a
// bounded number running at once, so a large session end no longer holds the
// receipt. Work is never dropped:
//   - a session already waiting is not queued twice;
//   - a session enqueued while its rebuild runs is rebuilt once more after it,
//     so events appended meanwhile are projected too;
//   - Wait drains everything enqueued before shutdown.
type EpisodeProjector struct {
	sem chan struct{}
	log *slog.Logger

	mu      sync.Mutex
	state   map[episodeKey]episodeState
	wg      sync.WaitGroup
	timeout time.Duration
}

type episodeKey struct{ tenant, user, session string }

type episodeState int

const (
	episodeQueued  episodeState = iota + 1 // waiting for a slot
	episodeRunning                         // rebuilding, no newer request
	episodeRerun                           // rebuilding, rebuild again after
)

// NewEpisodeProjector builds a projector that runs at most concurrency
// rebuilds at once (minimum 1).
func NewEpisodeProjector(concurrency int) *EpisodeProjector {
	if concurrency < 1 {
		concurrency = 1
	}
	return &EpisodeProjector{
		sem:     make(chan struct{}, concurrency),
		log:     slog.Default(),
		state:   make(map[episodeKey]episodeState),
		timeout: episodeRebuildTimeout,
	}
}

// Enqueue schedules a rebuild of one session and returns immediately.
func (p *EpisodeProjector) Enqueue(st EpisodeStore, scope domain.Scope, sessionID string) {
	if st == nil || sessionID == "" {
		return
	}
	key := episodeKey{scope.TenantID, scope.UserID, sessionID}
	p.mu.Lock()
	switch p.state[key] {
	case episodeQueued, episodeRerun:
		p.mu.Unlock()
		return // the pending rebuild will read the newest journal
	case episodeRunning:
		p.state[key] = episodeRerun
		p.mu.Unlock()
		return
	}
	p.state[key] = episodeQueued
	p.wg.Add(1)
	p.mu.Unlock()
	go p.run(st, scope, key)
}

// run waits for a slot, rebuilds, and repeats while a rerun was requested.
func (p *EpisodeProjector) run(st EpisodeStore, scope domain.Scope, key episodeKey) {
	defer p.wg.Done()
	p.sem <- struct{}{}
	defer func() { <-p.sem }()
	for {
		p.mu.Lock()
		p.state[key] = episodeRunning
		p.mu.Unlock()

		p.rebuild(st, scope, key.session)

		p.mu.Lock()
		if p.state[key] == episodeRerun {
			p.mu.Unlock()
			continue
		}
		delete(p.state, key)
		p.mu.Unlock()
		return
	}
}

// rebuild runs one projection. The journal stays the source of truth, so a
// failure is logged: the next session end or a manual rebuild reproduces the
// same rows from the same events.
func (p *EpisodeProjector) rebuild(st EpisodeStore, scope domain.Scope, sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()
	if _, err := RebuildEpisodes(ctx, st, scope, sessionID); err != nil {
		p.log.Warn("episode projection failed", "session", sessionID, "err", err)
	}
}

// Wait blocks until every enqueued rebuild finished or ctx ends.
func (p *EpisodeProjector) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
