package store

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"honeyhit/internal/model"
)

func TestLegacyMigrationAndScopedPagination(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(schema + `
 INSERT INTO meta VALUES('instance_id','legacy-id');
 INSERT INTO baits VALUES('old','url_token','1234567890abcdef',100,1,100);
 INSERT INTO hits VALUES(79,'old','url_token','http',100,'127.0.0.1',80,'{}');`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	other := WithNamespace(ctx, "merchant")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveNamespace(ctx, "merchant", "商户"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RegisterBaits(other, []BaitInput{{"new", "url_token", "abcdef1234567890"}}, t0); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"new", "old", "new"} {
		h := &model.Hit{BaitID: id, Kind: model.KindURLToken, Channel: model.ChannelHTTP, ObservedAt: model.Time(t0.Add(time.Duration(i) * time.Minute)), HTTP: &model.HTTPDetail{}}
		if ok, err := s.RecordHit(ctx, h); err != nil || !ok || h.HitID != int64(80+i) {
			t.Fatalf("record %d: %v %v", i, ok, err)
		}
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if id, err := s.InstanceID(ctx); err != nil || id != "legacy-id" {
		t.Fatalf("instance: %s %v", id, err)
	}
	if hits, more, err := s.ListHits(ctx, 79, 1); err != nil || more || len(hits) != 1 || hits[0].HitID != 81 {
		t.Fatalf("legacy: %v %v %v", hits, more, err)
	}
	if hits, more, err := s.ListHits(other, 0, 1); err != nil || !more || len(hits) != 1 || hits[0].HitID != 80 {
		t.Fatalf("merchant: %v %v %v", hits, more, err)
	}
	if hits, more, err := s.ListHits(other, 80, 1); err != nil || more || len(hits) != 1 || hits[0].HitID != 82 {
		t.Fatalf("merchant page 2: %v %v %v", hits, more, err)
	}
	if counts, err := s.Counters(ctx, t0); err != nil || counts.BaitsTotal != 1 || counts.HitsTotal != 2 {
		t.Fatalf("counts: %+v %v", counts, err)
	}
}

func TestDeleteNamespaceBlocksStaleRegistration(t *testing.T) {
	s := openTest(t)
	ctx := WithNamespace(t.Context(), "merchant")
	token, err := s.SaveNamespace(ctx, "merchant", "商户")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.NamespaceToken(ctx, "merchant"); err != nil || got != token {
		t.Fatal("saved token is not copyable", err)
	}
	if err := s.DeleteNamespace(ctx, "merchant"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterBaits(ctx, []BaitInput{{"new", "url_token", "abcdef1234567890"}}, t0); !errors.Is(err, ErrNotFound) {
		t.Fatal("registration after deletion", err)
	}
	if _, err := s.NamespaceToken(ctx, "merchant"); !errors.Is(err, ErrNotFound) {
		t.Fatal("deleted token is still available", err)
	}
}

func TestNamespaceTokenEncryptedCopy(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "tokens.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := "hhb_" + strings.Repeat("b", 64)
	digest := sha256.Sum256([]byte(legacy))
	if _, err = db.Exec("CREATE TABLE namespaces(id TEXT PRIMARY KEY,label TEXT NOT NULL,token_hash BLOB UNIQUE)"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO namespaces VALUES('merchant','商户',?)", digest[:]); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	open := func() *Store {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	defer func() { s.Close() }()
	if token, err := s.SaveNamespace(ctx, "merchant", "旧商户"); err != nil || token != "" {
		t.Fatal("rename replaced legacy token", err)
	}
	if _, err = s.NamespaceToken(ctx, "merchant"); !errors.Is(err, ErrTokenUnavailable) {
		t.Fatal("legacy token is not recoverable")
	}
	if id, err := s.NamespaceByToken(ctx, legacy); err != nil || id != "merchant" {
		t.Fatal("legacy token stopped working")
	}
	rows, err := s.Namespaces(ctx)
	if err != nil || len(rows) != 2 || !rows[1].TokenSet || rows[1].TokenCopyable {
		t.Fatal("legacy flags")
	}
	secret, err := s.RotateNamespaceToken(ctx, "merchant", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.NamespaceByToken(ctx, legacy); !errors.Is(err, ErrNotFound) {
		t.Fatal("old token still works")
	}
	var encrypted []byte
	if err := s.db.QueryRow("SELECT token_ciphertext FROM namespaces WHERE id='merchant'").Scan(&encrypted); err != nil || len(encrypted) == 0 || bytes.Contains(encrypted, []byte(secret)) {
		t.Fatal("expected encrypted copy")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if got, err := s.NamespaceToken(ctx, "merchant"); err != nil || got != secret {
		t.Fatal("copy after restart", err)
	}
	if _, err := s.db.Exec("UPDATE namespaces SET token_ciphertext=? WHERE id='merchant'", append(encrypted, 1)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.NamespaceToken(ctx, "merchant"); err == nil || got != "" {
		t.Fatal("damaged ciphertext accepted")
	}
	if _, err := s.db.Exec("UPDATE namespaces SET token_ciphertext=? WHERE id='merchant'", encrypted); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(s.tokenKeyPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("key permissions")
	}
	if err = os.Rename(s.tokenKeyPath, s.tokenKeyPath+".bak"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.NamespaceToken(ctx, "merchant"); err == nil || got != "" {
		t.Fatal("missing key")
	}
	if _, err := s.RotateNamespaceToken(ctx, "merchant", false); err == nil {
		t.Fatal("overwrote missing key")
	}
	if token, err := s.SaveNamespace(ctx, "merchant", "商户"); err != nil || token != "" {
		t.Fatal("rename required the missing key", err)
	}
	if _, err := s.SaveNamespace(ctx, "new", "新业务"); err == nil {
		t.Fatal("saved without a key")
	}
	if found, err := s.HasNamespace(ctx, "new"); err != nil || found {
		t.Fatal("failed save left a namespace", err)
	}
	if id, err := s.NamespaceByToken(ctx, secret); err != nil || id != "merchant" {
		t.Fatal("lost authentication")
	}
	if err = os.Rename(s.tokenKeyPath+".bak", s.tokenKeyPath); err != nil {
		t.Fatal(err)
	}
	next, err := s.RotateNamespaceToken(ctx, "merchant", false)
	if err != nil || next == secret {
		t.Fatal("rotation", err)
	}
	if got, err := s.NamespaceToken(ctx, "merchant"); err != nil || got != next {
		t.Fatal("copy after rotation")
	}
	if _, err := s.RotateNamespaceToken(ctx, "merchant", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NamespaceToken(ctx, "merchant"); !errors.Is(err, ErrTokenUnavailable) {
		t.Fatal("revoked token recoverable")
	}
	var cleared bool
	if err := s.db.QueryRow("SELECT token_ciphertext IS NULL AND token_hash IS NULL FROM namespaces WHERE id='merchant'").Scan(&cleared); err != nil || !cleared {
		t.Fatal("revoke did not clear both columns")
	}
}
