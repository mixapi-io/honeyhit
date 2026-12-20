package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
)

const DefaultNamespace = "renwang"

type namespaceKey struct{}

// WithNamespace scopes management operations. Public listeners resolve ownership
// from the registered bait, never from a visitor's request.
func WithNamespace(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, namespaceKey{}, id)
}

func NamespaceID(ctx context.Context) string {
	id, _ := ctx.Value(namespaceKey{}).(string)
	return cmp.Or(id, DefaultNamespace)
}

func migrateNamespaces(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"baits", "hits"} {
		var exists bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name='namespace')", table).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := tx.Exec("ALTER TABLE " + table + " ADD COLUMN namespace TEXT NOT NULL DEFAULT 'renwang'"); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS namespaces (
    id TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    token_hash BLOB UNIQUE
);
INSERT INTO namespaces(id,label) VALUES ('renwang','仁王盾') ON CONFLICT(id) DO NOTHING;
CREATE INDEX IF NOT EXISTS baits_namespace_created ON baits(namespace, created_at DESC, bait_id);
CREATE INDEX IF NOT EXISTS hits_namespace_id ON hits(namespace, hit_id);`); err != nil {
		return err
	}
	var encrypted bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('namespaces') WHERE name='token_ciphertext')").Scan(&encrypted); err != nil {
		return err
	}
	if !encrypted {
		if _, err := tx.Exec("ALTER TABLE namespaces ADD COLUMN token_ciphertext BLOB"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type Namespace struct {
	ID            string `json:"namespace"`
	Label         string `json:"label"`
	TokenSet      bool   `json:"token_set"`
	TokenCopyable bool   `json:"token_copyable"`
	Baits         int64  `json:"baits_total"`
	Hits          int64  `json:"hits_total"`
}

func (s *Store) Namespaces(ctx context.Context) ([]Namespace, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,label,token_hash IS NOT NULL, token_ciphertext IS NOT NULL AND token_hash IS NOT NULL,
	(SELECT count(*) FROM baits WHERE namespace=n.id),
	(SELECT count(*) FROM hits WHERE namespace=n.id)
	FROM namespaces n ORDER BY id='renwang' DESC,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Namespace
	for rows.Next() {
		var ns Namespace
		if err := rows.Scan(&ns.ID, &ns.Label, &ns.TokenSet, &ns.TokenCopyable, &ns.Baits, &ns.Hits); err != nil {
			return nil, err
		}
		result = append(result, ns)
	}
	return result, rows.Err()
}

// SaveNamespace returns a token only when it issues one. Renaming a business
// with an existing token requires neither the plaintext nor the encryption key.
func (s *Store) SaveNamespace(ctx context.Context, id, label string) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()

	res, err := s.db.ExecContext(ctx, "UPDATE namespaces SET label=? WHERE id=? AND token_hash IS NOT NULL", label, id)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n != 0 {
		return "", err
	}

	token, err := s.newNamespaceToken(ctx, id)
	if err != nil {
		return "", err
	}
	// Persist the label and both token fields in one statement. A concurrent
	// issuer must never have its token replaced by a save.
	res, err = s.db.ExecContext(ctx, `INSERT INTO namespaces(id,label,token_hash,token_ciphertext) VALUES(?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET label=excluded.label, token_hash=excluded.token_hash,
		token_ciphertext=excluded.token_ciphertext WHERE namespaces.token_hash IS NULL`,
		id, label, token.digest, token.encrypted)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", errors.New("namespace token changed during save")
	}
	return token.value, nil
}

var (
	ErrDefaultNamespace  = errors.New("cannot delete default namespace")
	ErrNamespaceNotEmpty = errors.New("namespace contains baits or hits")
)

func (s *Store) DeleteNamespace(ctx context.Context, id string) error {
	if id == DefaultNamespace {
		return ErrDefaultNamespace
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM namespaces WHERE id=?
		AND NOT EXISTS (SELECT 1 FROM baits WHERE namespace=?)
		AND NOT EXISTS (SELECT 1 FROM hits WHERE namespace=?)`, id, id, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 0 {
		return err
	}
	found, err := s.HasNamespace(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	return ErrNamespaceNotEmpty
}

type namespaceToken struct {
	value             string
	digest, encrypted []byte
}

func (s *Store) newNamespaceToken(ctx context.Context, id string) (namespaceToken, error) {
	aead, err := s.namespaceCipher(ctx, true)
	if err != nil {
		return namespaceToken{}, err
	}
	var buf [32]byte
	rand.Read(buf[:])
	value := "hhb_" + hex.EncodeToString(buf[:])
	sum := sha256.Sum256([]byte(value))
	return namespaceToken{value: value, digest: sum[:], encrypted: aead.Seal(nil, nil, []byte(value), []byte(id))}, nil
}

// RotateNamespaceToken changes the authentication digest and encrypted copy together.
func (s *Store) RotateNamespaceToken(ctx context.Context, id string, revoke bool) (string, error) {
	var token namespaceToken
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if !revoke {
		var err error
		token, err = s.newNamespaceToken(ctx, id)
		if err != nil {
			return "", err
		}
	}
	res, err := s.db.ExecContext(ctx, "UPDATE namespaces SET token_hash=?, token_ciphertext=? WHERE id=?", token.digest, token.encrypted, id)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", ErrNotFound
	}
	return token.value, nil
}

func (s *Store) NamespaceByToken(ctx context.Context, token string) (string, error) {
	sum := sha256.Sum256([]byte(token))
	var id string
	err := s.db.QueryRowContext(ctx, "SELECT id FROM namespaces WHERE token_hash=?", sum[:]).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

func (s *Store) HasNamespace(ctx context.Context, id string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM namespaces WHERE id=?)", id).Scan(&found)
	return found, err
}

var ErrTokenUnavailable = errors.New("no encrypted token available")

// NamespaceToken only serves explicit requests from an authenticated console.
// Legacy digest-only records continue to authenticate without being rotated.
func (s *Store) NamespaceToken(ctx context.Context, id string) (string, error) {
	var encrypted, digest []byte
	err := s.db.QueryRowContext(ctx, "SELECT token_ciphertext,token_hash FROM namespaces WHERE id=?", id).Scan(&encrypted, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if len(encrypted) == 0 || len(digest) == 0 {
		return "", ErrTokenUnavailable
	}
	aead, err := s.namespaceCipher(ctx, false)
	if err != nil {
		return "", err
	}
	clear, err := aead.Open(nil, nil, encrypted, []byte(id))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(clear)
	if !bytes.Equal(sum[:], digest) {
		return "", ErrTokenUnavailable
	}
	return string(clear), nil
}
