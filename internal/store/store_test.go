package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"honeyhit/internal/model"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var t0 = time.Date(2026, 10, 1, 8, 30, 12, 345_000_000, time.UTC)

func TestRegisterIdempotentAndAtomic(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	a := BaitInput{"b_a", model.KindSSHPassword, "Nginx@2026xk7"}
	b := BaitInput{"b_b", model.KindURLToken, "q7Hn2xV9cK4mP1sT8wZ3bA"}

	res, err := s.RegisterBaits(ctx, []BaitInput{a, b}, t0)
	if err != nil || !res[0].Created || !res[1].Created {
		t.Fatalf("first register: %v %+v", err, res)
	}

	res, err = s.RegisterBaits(ctx, []BaitInput{a}, t0.Add(time.Hour))
	if err != nil || res[0].Created || !res[0].CreatedAt.Equal(t0) {
		t.Fatalf("re-register should be a no-op keeping created_at: %v %+v", err, res)
	}

	// Batch with a fresh bait plus a conflicting one: nothing must land.
	c := BaitInput{"b_c", model.KindAPIKey, "sk-0123456789abcdef0123"}
	conflict := BaitInput{"b_a", model.KindSSHPassword, "Different@2026"}
	_, err = s.RegisterBaits(ctx, []BaitInput{c, conflict}, t0)
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("want conflict, got %v", err)
	}
	if _, err := s.GetBait(ctx, "b_c"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("b_c must not be stored after a failed batch, got %v", err)
	}

	// Same kind+value under another bait_id is a conflict.
	_, err = s.RegisterBaits(ctx, []BaitInput{{"b_d", model.KindSSHPassword, "Nginx@2026xk7"}}, t0)
	if !errors.As(err, &ce) {
		t.Fatalf("want value conflict, got %v", err)
	}
	// Matching is case-sensitive: a value differing only in case is distinct.
	if _, err = s.RegisterBaits(ctx, []BaitInput{{"b_e", model.KindSSHPassword, "nginx@2026xk7"}}, t0); err != nil {
		t.Fatalf("case-different value should register: %v", err)
	}
}

func hit(bait, ip string, at time.Time) *model.Hit {
	return &model.Hit{
		BaitID: bait, Kind: model.KindSSHPassword, Channel: model.ChannelSSH,
		ObservedAt: model.Time(at), SourceIP: ip, SourcePort: 1234,
		SSH: &model.SSHDetail{Username: "root", ClientVersion: "SSH-2.0-x", AttemptInConn: 1},
	}
}

func TestRecordHitDedupeCapAndPaging(t *testing.T) {
	s := openTest(t)
	s.DailyCap = 3
	ctx := context.Background()
	if _, err := s.RegisterBaits(ctx, []BaitInput{{"b_a", model.KindSSHPassword, "Nginx@2026xk7"}}, t0); err != nil {
		t.Fatal(err)
	}

	record := func(h *model.Hit) bool {
		t.Helper()
		ok, err := s.RecordHit(ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !record(hit("b_a", "1.1.1.1", t0)) {
		t.Fatal("first hit should be recorded")
	}
	if record(hit("b_a", "1.1.1.1", t0.Add(9*time.Second))) {
		t.Fatal("same bait/ip/channel within 10s must be suppressed")
	}
	if !record(hit("b_a", "2.2.2.2", t0.Add(time.Second))) {
		t.Fatal("different ip should be recorded")
	}
	if !record(hit("b_a", "1.1.1.1", t0.Add(10*time.Second))) {
		t.Fatal("after the window the hit should be recorded")
	}
	if record(hit("b_a", "3.3.3.3", t0.Add(20*time.Second))) {
		t.Fatal("daily cap of 3 reached; must be dropped")
	}
	if !record(hit("b_a", "3.3.3.3", t0.Add(24*time.Hour))) {
		t.Fatal("cap resets on the next UTC day")
	}

	c, err := s.Counters(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	if c.HitsTotal != 4 || c.SuppressedTotal != 2 || c.BaitsTotal != 1 {
		t.Fatalf("counters: %+v", c)
	}

	b, err := s.GetBait(ctx, "b_a")
	if err != nil || b.HitCount != 4 || !b.LastHitAt.Equal(t0.Add(24*time.Hour)) {
		t.Fatalf("bait info: %v %+v", err, b)
	}

	page, more, err := s.ListHits(ctx, 0, 3)
	if err != nil || len(page) != 3 || !more {
		t.Fatalf("page 1: %v %d %v", err, len(page), more)
	}
	for i := 1; i < len(page); i++ {
		if page[i].HitID <= page[i-1].HitID {
			t.Fatal("hit ids must be strictly increasing")
		}
	}
	if page[0].SSH == nil || page[0].SSH.Username != "root" {
		t.Fatalf("detail not round-tripped: %+v", page[0])
	}
	page, more, err = s.ListHits(ctx, page[2].HitID, 3)
	if err != nil || len(page) != 1 || more {
		t.Fatalf("page 2: %v %d %v", err, len(page), more)
	}
}

func TestUnmatchedCountersSurviveFlush(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	s.IncUnmatched(model.ChannelSSH, t0)
	s.IncUnmatched(model.ChannelSSH, t0)
	s.IncUnmatched(model.ChannelHTTP, t0)
	s.IncUnmatched(model.ChannelHTTP, t0.Add(-24*time.Hour)) // yesterday
	c, _ := s.Counters(ctx, t0)
	if c.UnmatchedSSHAttemptsToday != 2 || c.UnmatchedHTTPRequestsToday != 1 {
		t.Fatalf("pending counters: %+v", c)
	}
	if err := s.flushCounters(); err != nil {
		t.Fatal(err)
	}
	c, _ = s.Counters(ctx, t0)
	if c.UnmatchedSSHAttemptsToday != 2 || c.UnmatchedHTTPRequestsToday != 1 {
		t.Fatalf("flushed counters: %+v", c)
	}
}

func TestInstanceIDStable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "id.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id1, _ := s.InstanceID(context.Background())
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id2, _ := s.InstanceID(context.Background())
	if id1 == "" || id1 != id2 || len(id1) != 8 {
		t.Fatalf("instance id not stable: %q %q", id1, id2)
	}
}
