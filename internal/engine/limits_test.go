package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// managed returns a torrent's engine state.
func (h *harness) managed(hash string) *managed {
	h.t.Helper()
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	m, err := h.engine.get(hash)
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

// TestPerTorrentDownloadLimit checks that a torrent's own download limit
// slows it down, and that limits are kept across a restart.
func TestPerTorrentDownloadLimit(t *testing.T) {
	ctx := context.Background()
	// The limiter lets its burst (1 MiB) through at once, then 128 KiB a
	// second: the remaining 512 KiB take about 4 seconds. Unlimited, the
	// download takes a fraction of a second on loopback.
	const limit = 128 << 10
	s := newSeeder(t, map[string]int{"x.bin": 3 << 19})
	h := newHarness(t)

	if _, err := h.engine.Add(ctx, AddParams{Metainfo: s.Metainfo, DownloadLimit: -1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a negative limit: %v", err)
	}
	hash, err := h.engine.Add(ctx, AddParams{Metainfo: s.Metainfo, DownloadLimit: limit, UploadLimit: 2 * limit})
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := h.engine.Get(hash); st.DownloadLimit != limit || st.UploadLimit != 2*limit {
		t.Fatalf("limits after add: %d, %d", st.DownloadLimit, st.UploadLimit)
	}
	start := time.Now()
	if err := h.engine.AddPeers(ctx, []string{s.Addr}, hash); err != nil {
		t.Fatal(err)
	}
	h.waitFor(hash, "download", func(st Torrent) bool { return st.Complete })
	if took := time.Since(start); took < 3*time.Second {
		t.Fatalf("1.5 MiB at %d B/s took %v", limit, took)
	}
	h.checkContent(s, "payload")

	// Only the limit given changes.
	up := int64(0)
	if err := h.engine.SetLimits(ctx, nil, &up, hash); err != nil {
		t.Fatal(err)
	}
	if m := h.managed(hash); m.up.Limit() != rate.Inf || m.down.Limit() != limit {
		t.Fatalf("limiters: down %v, up %v", m.down.Limit(), m.up.Limit())
	}
	neg := int64(-5)
	if err := h.engine.SetLimits(ctx, &neg, nil, hash); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a negative limit: %v", err)
	}

	if err := h.engine.Close(); err != nil {
		t.Fatal(err)
	}
	h.start()
	if st, _ := h.engine.Get(hash); st.DownloadLimit != limit || st.UploadLimit != 0 {
		t.Fatalf("limits after restart: %d, %d", st.DownloadLimit, st.UploadLimit)
	}
	if m := h.managed(hash); m.down == nil || m.down.Limit() != limit {
		t.Fatal("the download limiter wasn't set again after the restart")
	}
}

// TestSuperSeeding checks that super seeding is kept, and set on the
// anacrolix torrent whenever it's loaded.
func TestSuperSeeding(t *testing.T) {
	ctx := context.Background()
	s := newSeeder(t, map[string]int{"x.bin": 64 << 10})
	h := newHarness(t)
	hash, err := h.engine.Add(ctx, AddParams{Metainfo: s.Metainfo})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.engine.AddPeers(ctx, []string{s.Addr}, hash); err != nil {
		t.Fatal(err)
	}
	h.waitFor(hash, "download", func(st Torrent) bool { return st.Complete })

	if err := h.engine.SetSuperSeeding(ctx, true, hash); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.engine.Get(hash); !st.SuperSeeding {
		t.Fatal("status doesn't show super seeding")
	}
	if !h.managed(hash).t.SuperSeeding() {
		t.Fatal("the anacrolix torrent isn't super seeding")
	}
	// A stop and start loads a new anacrolix torrent.
	if err := h.engine.Stop(ctx, hash); err != nil {
		t.Fatal(err)
	}
	if err := h.engine.Start(ctx, hash); err != nil {
		t.Fatal(err)
	}
	if m := h.managed(hash); m.t == nil || !m.t.SuperSeeding() {
		t.Fatal("not super seeding after a stop and start")
	}
	if err := h.engine.Close(); err != nil {
		t.Fatal(err)
	}
	h.start()
	if st, _ := h.engine.Get(hash); !st.SuperSeeding {
		t.Fatal("super seeding not kept across a restart")
	}
	if m := h.managed(hash); m.t == nil || !m.t.SuperSeeding() {
		t.Fatal("not super seeding after a restart")
	}
	if err := h.engine.SetSuperSeeding(ctx, false, hash); err != nil {
		t.Fatal(err)
	}
	if h.managed(hash).t.SuperSeeding() {
		t.Fatal("still super seeding after turning it off")
	}
}

// TestSeedGoalSuperSeeds checks the superSeed action: a torrent that
// reaches its goals turns on super seeding and keeps seeding.
func TestSeedGoalSuperSeeds(t *testing.T) {
	ctx := context.Background()
	s := newSeeder(t, map[string]int{"x.bin": 64 << 10})
	h := newHarness(t)
	if _, err := h.settings.Set(ctx, map[string]any{"seedingTimeLimit": 0, "seedGoalAction": ActionSuperSeed}); err != nil {
		t.Fatal(err)
	}
	hash, err := h.engine.Add(ctx, AddParams{Metainfo: s.Metainfo})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.engine.AddPeers(ctx, []string{s.Addr}, hash); err != nil {
		t.Fatal(err)
	}
	h.waitFor(hash, "super seeding at the seeding goal", func(st Torrent) bool { return st.Complete && st.SuperSeeding })
	// Seed goals are enforced every tick; the torrent keeps running.
	time.Sleep(200 * time.Millisecond)
	if st, _ := h.engine.Get(hash); st.State == StateStopped {
		t.Fatalf("state %s, want seeding", st.State)
	}
}
