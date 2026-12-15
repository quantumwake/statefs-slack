// Package keyfile is the driven adapter that keeps the bridge's identity
// file on disk (docs/SPEC.md §5). It implements core.KeyStore for
// `statefs-slack enroll --out identity.json`.
package keyfile

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Store keeps the identity in one file, readable by its owner only.
type Store struct{ path string }

// New builds a Store on a path.
func New(path string) *Store { return &Store{path: path} }

// Load implements core.KeyStore. A missing file is no identity; an empty
// one too.
func (s *Store) Load(context.Context) ([]byte, bool, error) {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", s.path, err)
	}
	return b, len(b) > 0, nil
}

// Save implements core.KeyStore. It writes a temporary file in the same
// directory with mode 0600 and renames it, so a reader never sees half an
// identity.
func (s *Store) Save(_ context.Context, identity []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".identity-*")
	if err != nil {
		return fmt.Errorf("save %s: %w", s.path, err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("save %s: %w", s.path, err)
	}
	if _, err := tmp.Write(identity); err != nil {
		tmp.Close()
		return fmt.Errorf("save %s: %w", s.path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("save %s: %w", s.path, err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("save %s: %w", s.path, err)
	}
	return nil
}
