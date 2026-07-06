// Package pipeline is the middle of the system: it fans every feed into one
// channel, geofences and normalizes what arrives, keeps a live picture of the
// world (latest position per vehicle, stale entries evicted), and broadcasts
// snapshots to subscribers on a fixed cadence.
//
//	feeds ──▶ merge chan ──▶ [geofence + upsert] ──▶ world state
//	                                                     │
//	                          ticker ──▶ [evict + snapshot] ──▶ subscribers (SSE)
package pipeline

import (
	"context"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/nazanindev/crossings/internal/feed"
	"github.com/nazanindev/crossings/internal/model"
)

// Snapshot is one broadcast frame: every live vehicle plus per-feed health.
type Snapshot struct {
	T        int64           `json:"t"` // unix millis
	Vehicles []model.Vehicle `json:"vehicles"`
	Feeds    []FeedStatus    `json:"feeds"`
}

// FeedStatus is a small liveness readout surfaced in the UI's HUD.
type FeedStatus struct {
	Name   string `json:"name"`
	Count  int    `json:"count"`  // vehicles from this source last seen
	LastMs int64  `json:"lastMs"` // unix millis of last update, 0 = never
}

// Pipeline owns the live world and the subscriber set.
type Pipeline struct {
	fence     model.BBox
	ttl       time.Duration
	broadcast time.Duration

	mu    sync.RWMutex
	world map[string]model.Vehicle
	stats map[string]time.Time // source name → last update

	subMu sync.Mutex
	subs  map[chan Snapshot]struct{}
}

// New builds a pipeline. ttl is how long a vehicle survives without an update
// before it's dropped; broadcast is how often snapshots are pushed.
func New(fence model.BBox, ttl, broadcast time.Duration) *Pipeline {
	return &Pipeline{
		fence:     fence,
		ttl:       ttl,
		broadcast: broadcast,
		world:     make(map[string]model.Vehicle),
		stats:     make(map[string]time.Time),
		subs:      make(map[chan Snapshot]struct{}),
	}
}

// Run starts every feed and the broadcast loop, blocking until ctx is
// cancelled. Feeds run concurrently; their output is merged into one channel
// that a single ingest goroutine drains — so the world map has exactly one
// writer and needs no lock on the hot path beyond its own.
func (p *Pipeline) Run(ctx context.Context, feeds []feed.Feed) {
	merged := make(chan model.Vehicle, 256)

	var wg sync.WaitGroup
	for _, f := range feeds {
		wg.Add(1)
		go func(f feed.Feed) {
			defer wg.Done()
			log.Printf("pipeline: starting feed %q", f.Name())
			f.Run(ctx, merged)
		}(f)
	}

	// Close merged once all feeds have returned, so the ingest loop can end.
	go func() {
		wg.Wait()
		close(merged)
	}()

	go p.ingest(merged)
	p.broadcastLoop(ctx)
}

// ingest is the single writer of the world map: geofence, then upsert.
func (p *Pipeline) ingest(in <-chan model.Vehicle) {
	for v := range in {
		if !p.fence.Contains(v.Lat, v.Lon) {
			continue
		}
		if v.Updated.IsZero() {
			v.Updated = time.Now()
		}
		p.mu.Lock()
		p.world[v.ID] = v
		p.stats[v.Source] = v.Updated
		p.mu.Unlock()
	}
}

// broadcastLoop evicts stale vehicles and pushes a snapshot every tick.
func (p *Pipeline) broadcastLoop(ctx context.Context) {
	t := time.NewTicker(p.broadcast)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.evict()
			p.publish(p.Snapshot())
		}
	}
}

// evict drops vehicles not seen within the TTL, so departed planes and docked
// ferries fade off the map instead of lingering forever.
func (p *Pipeline) evict() {
	cutoff := time.Now().Add(-p.ttl)
	p.mu.Lock()
	for id, v := range p.world {
		if v.Updated.Before(cutoff) {
			delete(p.world, id)
		}
	}
	p.mu.Unlock()
}

// Snapshot returns the current world as a stable, sorted frame. Safe to call
// from HTTP handlers for a subscriber's initial state.
func (p *Pipeline) Snapshot() Snapshot {
	p.mu.RLock()
	defer p.mu.RUnlock()

	vehicles := make([]model.Vehicle, 0, len(p.world))
	counts := map[string]int{}
	for _, v := range p.world {
		vehicles = append(vehicles, v)
		counts[v.Source]++
	}
	sort.Slice(vehicles, func(i, j int) bool {
		return vehicles[i].ID < vehicles[j].ID
	})

	feeds := make([]FeedStatus, 0, len(p.stats))
	for name, last := range p.stats {
		feeds = append(feeds, FeedStatus{
			Name:   name,
			Count:  counts[name],
			LastMs: last.UnixMilli(),
		})
	}
	sort.Slice(feeds, func(i, j int) bool { return feeds[i].Name < feeds[j].Name })

	return Snapshot{
		T:        time.Now().UnixMilli(),
		Vehicles: vehicles,
		Feeds:    feeds,
	}
}

// Subscribe registers a channel that receives every broadcast snapshot. The
// caller must Unsubscribe when done. The channel is buffered and lossy: a slow
// consumer drops frames rather than stalling the broadcast loop.
func (p *Pipeline) Subscribe() chan Snapshot {
	ch := make(chan Snapshot, 4)
	p.subMu.Lock()
	p.subs[ch] = struct{}{}
	p.subMu.Unlock()
	return ch
}

// Unsubscribe removes and closes a subscription.
func (p *Pipeline) Unsubscribe(ch chan Snapshot) {
	p.subMu.Lock()
	if _, ok := p.subs[ch]; ok {
		delete(p.subs, ch)
		close(ch)
	}
	p.subMu.Unlock()
}

// publish sends a snapshot to every subscriber, skipping any whose buffer is
// full (they'll get the next frame).
func (p *Pipeline) publish(s Snapshot) {
	p.subMu.Lock()
	defer p.subMu.Unlock()
	for ch := range p.subs {
		select {
		case ch <- s:
		default: // drop for slow consumers
		}
	}
}
