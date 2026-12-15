package keyfile

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

func TestConformance(t *testing.T) {
	coretest.KeyStore(t, func(t *testing.T) coretest.KeyStoreEnv {
		return coretest.KeyStoreEnv{K: New(filepath.Join(t.TempDir(), "identity.json"))}
	})
}

func TestFileIsPrivateAndErrorsAreReported(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "identity.json")
	s := New(path)
	if err := s.Save(context.Background(), []byte("secret")); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("left over: %v", entries)
	}
	// Overwrite.
	if err := s.Save(context.Background(), []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, ok, _ := s.Load(context.Background()); !ok || string(b) != "new" {
		t.Fatal("overwrite")
	}
	// An empty file is no identity.
	_ = os.WriteFile(path, nil, 0o600)
	if _, ok, err := s.Load(context.Background()); ok || err != nil {
		t.Fatal("empty file")
	}
	// A directory in place of the file, and a directory that is not there.
	if _, _, err := New(dir).Load(context.Background()); err == nil {
		t.Fatal("reading a directory")
	}
	if err := New(filepath.Join(dir, "no", "such", "identity")).Save(context.Background(), nil); err == nil {
		t.Fatal("saving into a missing directory")
	}
	if err := New(dir).Save(context.Background(), []byte("x")); err == nil {
		t.Fatal("renaming over a directory")
	}
}
