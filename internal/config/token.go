package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
)

// AdminToken reads the managed file or creates it once. An explicit legacy
// token can seed the file on first import, but must never overwrite it.
func AdminToken(seed string) (string, error) {
	const path = "admin.token"
	const size = 32
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return "", errors.New("admin.token must be a regular file accessible only to its owner (chmod 600 admin.token)")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		token := strings.TrimSuffix(string(data), "\n")
		if !ValidToken(token) {
			return "", errors.New("invalid admin.token: expected at least 32 printable ASCII characters without whitespace")
		}
		if seed != "" && token != seed {
			return "", errors.New("legacy admin token differs from admin.token: reconcile the two before importing")
		}
		return token, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	token := seed
	if token == "" {
		var key [size]byte
		rand.Read(key[:])
		token = hex.EncodeToString(key[:])
	} else if !ValidToken(token) {
		return "", errors.New("invalid legacy admin token")
	}
	// Never overwrite a token created by another process during startup.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, writeErr := f.WriteString(token + "\n")
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return "", err
	}
	return token, nil
}

func ValidToken(token string) bool {
	return len(token) >= 32 && strings.IndexFunc(token, func(r rune) bool { return r < 33 || r > 126 }) == -1
}

// ReplaceToken atomically replaces the owner-only file on the same filesystem.
func ReplaceToken(token string) error {
	if !ValidToken(token) {
		return errors.New("invalid admin token")
	}
	f, err := os.CreateTemp(".", ".admin.token-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(token + "\n")
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), "admin.token")
}
