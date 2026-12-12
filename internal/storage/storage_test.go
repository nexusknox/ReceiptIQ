package storage_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexusknox/receiptiq/internal/storage"
)

func newLocal(t *testing.T) *storage.Local {
	t.Helper()
	s, err := storage.NewLocal(filepath.Join(t.TempDir(), "receipts"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLocalSaveOpenDelete(t *testing.T) {
	s := newLocal(t)
	ctx := context.Background()
	content := []byte("%PDF-1.7 hello")

	obj, err := s.Save(ctx, 42, bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	if obj.Size != int64(len(content)) || obj.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("object = %+v", obj)
	}
	if !strings.HasPrefix(obj.Key, "42/") || !storage.ValidKey(obj.Key) {
		t.Errorf("key %q", obj.Key)
	}

	// The file lives in the user's subdirectory and nothing else is left over.
	entries, _ := os.ReadDir(filepath.Join(s.Root(), "42"))
	if len(entries) != 1 || entries[0].Name() != strings.TrimPrefix(obj.Key, "42/") {
		t.Errorf("unexpected directory contents: %v", entries)
	}

	f, err := s.Open(ctx, obj.Key)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	f.Close()
	if !bytes.Equal(got, content) {
		t.Errorf("read back %q", got)
	}

	if err := s.Delete(ctx, obj.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, obj.Key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("open after delete: %v", err)
	}
	if err := s.Delete(ctx, obj.Key); err != nil {
		t.Errorf("deleting a missing file: %v", err)
	}
}

func TestLocalKeysAreUnique(t *testing.T) {
	s := newLocal(t)
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		obj, err := s.Save(context.Background(), 1, strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		if seen[obj.Key] {
			t.Fatalf("duplicate key %s", obj.Key)
		}
		seen[obj.Key] = true
	}
}

func TestLocalRejectsUnsafeKeys(t *testing.T) {
	s := newLocal(t)
	// A file outside the root that a traversal would reach.
	outside := filepath.Join(filepath.Dir(s.Root()), "secret.txt")
	os.WriteFile(outside, []byte("secret"), 0o600)

	ctx := context.Background()
	for _, key := range []string{
		"", "../secret.txt", "1/../../secret.txt", "1/..", "/etc/passwd", `1\0123456789abcdef0123456789abcdef`,
		"C:/Windows/win.ini", "1/0123456789ABCDEF0123456789ABCDEF", "0/0123456789abcdef0123456789abcdef",
		"1/0123456789abcdef0123456789abcdef/x", "1/receipt.pdf", "1/0123456789abcdef0123456789abcdef\x00",
		`1/..\..\secret.txt`, "1/%2e%2e%2fsecret.txt", "1//0123456789abcdef0123456789abcdef",
		" 1/0123456789abcdef0123456789abcdef", "01/0123456789abcdef0123456789abcdef",
	} {
		if _, err := s.Open(ctx, key); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("Open(%q) = %v, want ErrInvalidKey", key, err)
		}
		if err := s.Delete(ctx, key); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidKey", key, err)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("file outside the root was touched")
	}
	if _, err := s.Save(ctx, 0, strings.NewReader("x")); err == nil {
		t.Error("Save with user id 0 should fail")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestLocalSaveCleansUpOnError(t *testing.T) {
	s := newLocal(t)
	ctx := context.Background()
	if _, err := s.Save(ctx, 7, io.MultiReader(strings.NewReader("partial"), failingReader{})); err == nil {
		t.Fatal("expected error")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Save(cancelled, 7, strings.NewReader("data")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled save: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Root(), "7"))
	if len(entries) != 0 {
		t.Errorf("temp files left behind: %v", entries)
	}
}
