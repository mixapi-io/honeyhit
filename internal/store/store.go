// Package store persists baits, hits and counters in a single SQLite file.
//
// All writes are serialized through one mutex, so hit_id (AUTOINCREMENT) is
// allocated in commit order and an `after` cursor can never skip a row that
// commits late (docs/api.md §3.4).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"honeyhit/internal/model"
)

const (
	DefaultDedupeWindow = 10 * time.Second
	DefaultDailyCap     = 1000
	counterFlushPeriod  = 5 * time.Second
)

var ErrNotFound = errors.New("not found")

// ConflictError is returned when a registration collides with an existing bait.
type ConflictError struct{ Msg string }

func (e *ConflictError) Error() string { return e.Msg }

const schema = `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS baits (
	bait_id     TEXT PRIMARY KEY,
	kind        TEXT NOT NULL,
	value       TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	hit_count   INTEGER NOT NULL DEFAULT 0,
	last_hit_at INTEGER,
	UNIQUE (kind, value)
);
CREATE INDEX IF NOT EXISTS baits_created ON baits(created_at DESC, bait_id);
CREATE TABLE IF NOT EXISTS hits (
	hit_id      INTEGER PRIMARY KEY AUTOINCREMENT,
	bait_id     TEXT NOT NULL,
	kind        TEXT NOT NULL,
	channel     TEXT NOT NULL,
	observed_at INTEGER NOT NULL,
	source_ip   TEXT NOT NULL,
	source_port INTEGER NOT NULL,
	detail      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS hits_bait_observed ON hits(bait_id, observed_at);
CREATE TABLE IF NOT EXISTS bait_daily (
	day     TEXT NOT NULL,
	bait_id TEXT NOT NULL,
	count   INTEGER NOT NULL,
	PRIMARY KEY (day, bait_id)
);
CREATE TABLE IF NOT EXISTS daily_counters (
	day   TEXT NOT NULL,
	name  TEXT NOT NULL,
	value INTEGER NOT NULL,
	PRIMARY KEY (day, name)
);
CREATE TABLE IF NOT EXISTS counters (
	name  TEXT PRIMARY KEY,
	value INTEGER NOT NULL
);
`

type dedupeKey struct{ baitID, ip, channel string }

type dayCounter struct{ day, name string }

type Store struct {
	tokenKeyPath string
	db           *sql.DB

	// DedupeWindow and DailyCap may be changed before the store is used.
	DedupeWindow time.Duration
	DailyCap     int

	wmu    sync.Mutex // serializes every write transaction
	recent map[dedupeKey]time.Time

	// Noise counters are kept in memory and flushed periodically so that a
	// brute-force flood does not turn into one write transaction per attempt.
	cmu               sync.Mutex
	pendingDaily      map[dayCounter]int64
	pendingSuppressed int64

	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// Open opens (creating if needed) the SQLite database at path.
func Open(path string) (*Store, error) {
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	if err := migrateNamespaces(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate namespaces: %w", err)
	}
	s := &Store{
		tokenKeyPath: path + ".namespace.key",
		db:           db,
		DedupeWindow: DefaultDedupeWindow,
		DailyCap:     DefaultDailyCap,
		recent:       make(map[dedupeKey]time.Time),
		pendingDaily: make(map[dayCounter]int64),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
	}
	go s.loop()
	return s, nil
}

// Close flushes pending counters and closes the database.
func (s *Store) Close() error {
	var err error
	s.closeOnce.Do(func() {
		close(s.stop)
		<-s.done
		err = errors.Join(s.flushCounters(), s.db.Close())
	})
	return err
}

func (s *Store) loop() {
	defer close(s.done)
	t := time.NewTicker(counterFlushPeriod)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			_ = s.flushCounters()
			s.sweepRecent(time.Now())
		}
	}
}

func day(t time.Time) string { return t.UTC().Format("2006-01-02") }

// ---- meta ----

// GetMeta returns the value stored under key, or ErrNotFound.
func (s *Store) GetMeta(ctx context.Context, key string) ([]byte, error) {
	var v []byte
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

func (s *Store) PutMeta(ctx context.Context, key string, value []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`, key, value)
	return err
}

func (s *Store) DeleteMeta(ctx context.Context, key string) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.db.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, key)
	return err
}

// MetaOrCreate returns the value under key, generating and storing it on
// first use.
func (s *Store) MetaOrCreate(ctx context.Context, key string, gen func() ([]byte, error)) ([]byte, error) {
	v, err := s.GetMeta(ctx, key)
	if !errors.Is(err, ErrNotFound) {
		return v, err
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	err = s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err == nil {
		return v, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if v, err = gen(); err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)`, key, v)
	return v, err
}

// InstanceID returns the persistent random instance identifier.
func (s *Store) InstanceID(ctx context.Context) (string, error) {
	v, err := s.MetaOrCreate(ctx, "instance_id", func() ([]byte, error) {
		b := make([]byte, 4)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		return []byte(hex.EncodeToString(b)), nil
	})
	return string(v), err
}

// ProbeWrite performs a real write to verify the database is writable.
func (s *Store) ProbeWrite(ctx context.Context) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO meta (key, value) VALUES ('healthz_probe', ?)`,
		[]byte(model.FormatTime(time.Now())))
	return err
}

// ---- baits ----

type BaitInput struct {
	BaitID string
	Kind   string
	Value  string
}

type BaitResult struct {
	BaitID    string
	Kind      string
	Created   bool
	CreatedAt time.Time
}

// RegisterBaits registers the batch atomically. Inputs must already be
// format-validated. Re-registering an identical bait is a no-op that reports
// the original created_at; any other collision fails the whole batch with a
// *ConflictError.
func (s *Store) RegisterBaits(ctx context.Context, in []BaitInput, now time.Time) ([]BaitResult, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// The namespace may have been deleted since request authentication.
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM namespaces WHERE id=?)", NamespaceID(ctx)).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}

	nowMs := now.UnixMilli()
	out := make([]BaitResult, 0, len(in))
	for _, b := range in {
		var kind, value, owner string
		var createdMs int64
		err := tx.QueryRowContext(ctx, `SELECT kind, value, created_at, namespace FROM baits WHERE bait_id = ?`, b.BaitID).
			Scan(&kind, &value, &createdMs, &owner)
		switch {
		case err == nil:
			if owner != NamespaceID(ctx) || kind != b.Kind || value != b.Value {
				return nil, &ConflictError{fmt.Sprintf("bait_id %s already registered with different value", b.BaitID)}
			}
			out = append(out, BaitResult{BaitID: b.BaitID, Kind: b.Kind, Created: false, CreatedAt: time.UnixMilli(createdMs)})
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return nil, err
		}

		var other string
		err = tx.QueryRowContext(ctx, `SELECT bait_id FROM baits WHERE kind = ? AND value = ?`, b.Kind, b.Value).Scan(&other)
		switch {
		case err == nil:
			return nil, &ConflictError{fmt.Sprintf("value of bait_id %s already registered under another bait_id", b.BaitID)}
		case !errors.Is(err, sql.ErrNoRows):
			return nil, err
		}

		if _, err := tx.ExecContext(ctx,
			`INSERT INTO baits (bait_id, kind, value, created_at, namespace) VALUES (?, ?, ?, ?, ?)`,
			b.BaitID, b.Kind, b.Value, nowMs, NamespaceID(ctx)); err != nil {
			return nil, err
		}
		out = append(out, BaitResult{BaitID: b.BaitID, Kind: b.Kind, Created: true, CreatedAt: time.UnixMilli(nowMs)})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

type BaitInfo struct {
	BaitID    string
	Kind      string
	CreatedAt time.Time
	HitCount  int64
	LastHitAt *time.Time
	LastHitIP *string
}

// Match the displayed timestamp even when hits commit out of order.
const selectBaitInfo = `SELECT bait_id, kind, created_at, hit_count, last_hit_at,
	(SELECT h.source_ip FROM hits h
	 WHERE h.bait_id = b.bait_id AND h.namespace = b.namespace AND h.observed_at = b.last_hit_at
	 ORDER BY h.hit_id DESC LIMIT 1)
	FROM baits b`

func (s *Store) GetBait(ctx context.Context, baitID string) (*BaitInfo, error) {
	return scanBait(s.db.QueryRowContext(ctx,
		selectBaitInfo+` WHERE bait_id = ? AND namespace = ?`, baitID, NamespaceID(ctx)))
}

// BaitValue reads one registered decoy for explicit display in the console.
func (s *Store) BaitValue(ctx context.Context, baitID string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM baits WHERE namespace = ? AND bait_id = ?`,
		NamespaceID(ctx), baitID).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return value, err
}

// ListBaits omits values even at the SQL boundary. instr treats underscores
// in a bait_id as literal characters and preserves case.
func (s *Store) ListBaits(ctx context.Context, search, kind string, hasHits *bool, limit, offset int) ([]BaitInfo, bool, error) {
	rows, err := s.db.QueryContext(ctx, selectBaitInfo+`
		WHERE namespace = ? AND (? = '' OR instr(bait_id, ?) > 0) AND (? = '' OR kind = ?)
			AND (? IS NULL OR (hit_count > 0) = ?)
		ORDER BY created_at DESC, bait_id LIMIT ? OFFSET ?`,
		NamespaceID(ctx), search, search, kind, kind, hasHits, hasHits, limit+1, offset)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	list := make([]BaitInfo, 0, limit)
	for rows.Next() {
		if len(list) == limit {
			return list, true, nil
		}
		b, err := scanBait(rows)
		if err != nil {
			return nil, false, err
		}
		list = append(list, *b)
	}
	return list, false, rows.Err()
}

func scanBait(row interface{ Scan(...any) error }) (*BaitInfo, error) {
	var b BaitInfo
	var createdMs int64
	var lastMs sql.NullInt64
	err := row.Scan(&b.BaitID, &b.Kind, &createdMs, &b.HitCount, &lastMs, &b.LastHitIP)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	b.CreatedAt = time.UnixMilli(createdMs)
	if lastMs.Valid {
		t := time.UnixMilli(lastMs.Int64)
		b.LastHitAt = &t
	}
	return &b, nil
}

// LookupBait returns the bait_id registered with exactly this kind and value.
func (s *Store) LookupBait(ctx context.Context, kind, value string) (string, bool, error) {
	id, _, ok, err := s.LookupBaitOwner(ctx, kind, value)
	return id, ok, err
}

// LookupBaitOwner is for the shared listener. A request may span namespaces.
func (s *Store) LookupBaitOwner(ctx context.Context, kind, value string) (id, owner string, found bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT bait_id,namespace FROM baits WHERE kind = ? AND value = ?`, kind, value).Scan(&id, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return id, owner, err == nil, err
}

// ---- hits ----

// RecordHit stores h unless it is suppressed by the dedupe window or the
// per-bait daily cap. On success h.HitID is set.
func (s *Store) RecordHit(ctx context.Context, h *model.Hit) (recorded bool, err error) {
	detail, err := hitDetail(h)
	if err != nil {
		return false, err
	}
	observed := time.Time(h.ObservedAt)
	key := dedupeKey{h.BaitID, h.SourceIP, h.Channel}
	d := day(observed)

	s.wmu.Lock()
	defer s.wmu.Unlock()

	if last, ok := s.recent[key]; ok && observed.Sub(last) < s.DedupeWindow {
		s.addSuppressed(1)
		return false, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var today int
	err = tx.QueryRowContext(ctx, `SELECT count FROM bait_daily WHERE day = ? AND bait_id = ?`, d, h.BaitID).Scan(&today)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if today >= s.DailyCap {
		s.addSuppressed(1)
		return false, nil
	}

	obsMs := observed.UnixMilli()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO hits (bait_id, kind, channel, observed_at, source_ip, source_port, detail, namespace) VALUES (?, ?, ?, ?, ?, ?, ?, (SELECT namespace FROM baits WHERE bait_id=?))`,
		h.BaitID, h.Kind, h.Channel, obsMs, h.SourceIP, h.SourcePort, detail, h.BaitID)
	if err != nil {
		return false, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO bait_daily (day, bait_id, count) VALUES (?, ?, 1)
		 ON CONFLICT (day, bait_id) DO UPDATE SET count = count + 1`, d, h.BaitID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE baits SET hit_count = hit_count + 1, last_hit_at = MAX(COALESCE(last_hit_at, 0), ?) WHERE bait_id = ?`,
		obsMs, h.BaitID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.recent[key] = observed
	h.HitID = id
	return true, nil
}

func hitDetail(h *model.Hit) (string, error) {
	var v any
	switch h.Channel {
	case model.ChannelSSH:
		v = h.SSH
	case model.ChannelHTTP:
		v = h.HTTP
	default:
		return "", fmt.Errorf("unknown channel %q", h.Channel)
	}
	b, err := json.Marshal(v)
	return string(b), err
}

func (s *Store) sweepRecent(now time.Time) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	for k, t := range s.recent {
		if now.Sub(t) >= s.DedupeWindow {
			delete(s.recent, k)
		}
	}
}

const selectHits = `SELECT hit_id, bait_id, kind, channel, observed_at, source_ip, source_port, detail
	FROM hits WHERE namespace = ?`

// ListHits returns up to limit hits with hit_id > after, in hit_id order.
func (s *Store) ListHits(ctx context.Context, after int64, limit int) ([]model.Hit, bool, error) {
	return s.queryHits(ctx, limit, selectHits+` AND hit_id > ? ORDER BY hit_id`, NamespaceID(ctx), after)
}

// ListBaitHits pages backwards by observation time, breaking ties by hit ID.
func (s *Store) ListBaitHits(ctx context.Context, baitID string, before int64, limit int) ([]model.Hit, bool, error) {
	query := selectHits + ` AND bait_id = ?`
	args := []any{NamespaceID(ctx), baitID}
	if before != 0 {
		query += ` AND (observed_at, hit_id) < (
			SELECT observed_at, hit_id FROM hits WHERE namespace = ? AND bait_id = ? AND hit_id = ?)`
		args = append(args, NamespaceID(ctx), baitID, before)
	}
	return s.queryHits(ctx, limit, query+` ORDER BY observed_at DESC, hit_id DESC`, args...)
}

func (s *Store) queryHits(ctx context.Context, limit int, query string, args ...any) ([]model.Hit, bool, error) {
	rows, err := s.db.QueryContext(ctx, query+` LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	hits := []model.Hit{}
	for rows.Next() {
		var h model.Hit
		var obsMs int64
		var detail string
		if err := rows.Scan(&h.HitID, &h.BaitID, &h.Kind, &h.Channel, &obsMs, &h.SourceIP, &h.SourcePort, &detail); err != nil {
			return nil, false, err
		}
		h.ObservedAt = model.Time(time.UnixMilli(obsMs))
		switch h.Channel {
		case model.ChannelSSH:
			h.SSH = new(model.SSHDetail)
			err = json.Unmarshal([]byte(detail), h.SSH)
		case model.ChannelHTTP:
			h.HTTP = new(model.HTTPDetail)
			err = json.Unmarshal([]byte(detail), h.HTTP)
		}
		if err != nil {
			return nil, false, fmt.Errorf("hit %d: decode detail: %w", h.HitID, err)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(hits) > limit {
		return hits[:limit], true, nil
	}
	return hits, false, nil
}

// ---- counters ----

const (
	counterUnmatchedSSH  = "unmatched_ssh"
	counterUnmatchedHTTP = "unmatched_http"
	counterSuppressed    = "suppressed_total"
)

// IncUnmatched counts one access that matched no bait on the given channel.
func (s *Store) IncUnmatched(channel string, at time.Time) {
	name := counterUnmatchedHTTP
	if channel == model.ChannelSSH {
		name = counterUnmatchedSSH
	}
	s.cmu.Lock()
	s.pendingDaily[dayCounter{day(at), name}]++
	s.cmu.Unlock()
}

func (s *Store) addSuppressed(n int64) {
	s.cmu.Lock()
	s.pendingSuppressed += n
	s.cmu.Unlock()
}

func (s *Store) flushCounters() error {
	s.cmu.Lock()
	daily, suppressed := s.pendingDaily, s.pendingSuppressed
	s.pendingDaily, s.pendingSuppressed = make(map[dayCounter]int64), 0
	s.cmu.Unlock()
	if len(daily) == 0 && suppressed == 0 {
		return nil
	}

	err := s.writeCounters(daily, suppressed)
	if err != nil {
		// Put them back so the next flush retries.
		s.cmu.Lock()
		for k, v := range daily {
			s.pendingDaily[k] += v
		}
		s.pendingSuppressed += suppressed
		s.cmu.Unlock()
	}
	return err
}

func (s *Store) writeCounters(daily map[dayCounter]int64, suppressed int64) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range daily {
		if _, err := tx.Exec(`INSERT INTO daily_counters (day, name, value) VALUES (?, ?, ?)
			ON CONFLICT (day, name) DO UPDATE SET value = value + excluded.value`, k.day, k.name, v); err != nil {
			return err
		}
	}
	if suppressed != 0 {
		if _, err := tx.Exec(`INSERT INTO counters (name, value) VALUES (?, ?)
			ON CONFLICT (name) DO UPDATE SET value = value + excluded.value`, counterSuppressed, suppressed); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type Counters struct {
	BaitsTotal                 int64 `json:"baits_total"`
	HitsTotal                  int64 `json:"hits_total"`
	UnmatchedSSHAttemptsToday  int64 `json:"unmatched_ssh_attempts_today"`
	UnmatchedHTTPRequestsToday int64 `json:"unmatched_http_requests_today"`
	SuppressedTotal            int64 `json:"suppressed_total"`
}

// Counters returns the /info counters; "today" is the UTC day of now.
func (s *Store) Counters(ctx context.Context, now time.Time) (Counters, error) {
	var c Counters
	d := day(now)
	q := func(dst *int64, query string, args ...any) error {
		return s.db.QueryRowContext(ctx, query, args...).Scan(dst)
	}
	if err := errors.Join(
		q(&c.BaitsTotal, `SELECT COUNT(*) FROM baits WHERE namespace=?`, NamespaceID(ctx)),
		q(&c.HitsTotal, `SELECT COUNT(*) FROM hits WHERE namespace=?`, NamespaceID(ctx)),
		q(&c.UnmatchedSSHAttemptsToday, `SELECT COALESCE(SUM(value), 0) FROM daily_counters WHERE day = ? AND name = ?`, d, counterUnmatchedSSH),
		q(&c.UnmatchedHTTPRequestsToday, `SELECT COALESCE(SUM(value), 0) FROM daily_counters WHERE day = ? AND name = ?`, d, counterUnmatchedHTTP),
		q(&c.SuppressedTotal, `SELECT COALESCE(SUM(value), 0) FROM counters WHERE name = ?`, counterSuppressed),
	); err != nil {
		return c, err
	}
	s.cmu.Lock()
	c.UnmatchedSSHAttemptsToday += s.pendingDaily[dayCounter{d, counterUnmatchedSSH}]
	c.UnmatchedHTTPRequestsToday += s.pendingDaily[dayCounter{d, counterUnmatchedHTTP}]
	c.SuppressedTotal += s.pendingSuppressed
	s.cmu.Unlock()
	return c, nil
}
