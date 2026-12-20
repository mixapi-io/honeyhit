package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"os"
)

const namespaceKeySize = 32

// Only issuance can create the key, under wmu. A missing key must never
// invalidate existing API clients or silently orphan encrypted copies.
func (s *Store) namespaceCipher(ctx context.Context, create bool) (cipher.AEAD, error) {
	info, err := os.Lstat(s.tokenKeyPath)
	var key []byte
	switch {
	case errors.Is(err, os.ErrNotExist) && create:
		var existing bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM namespaces WHERE token_ciphertext IS NOT NULL)").Scan(&existing); err != nil {
			return nil, err
		}
		if existing {
			return nil, errors.New("restore the namespace key before issuing more tokens")
		}
		key = make([]byte, namespaceKeySize)
		rand.Read(key)
		f, err := os.OpenFile(s.tokenKeyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return nil, err
		}
		_, writeErr := f.Write(key)
		if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
			os.Remove(s.tokenKeyPath)
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() != namespaceKeySize {
			return nil, errors.New("invalid namespace key file or permissions (expected 0600)")
		}
		key, err = os.ReadFile(s.tokenKeyPath)
		if err != nil {
			return nil, err
		}
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}
