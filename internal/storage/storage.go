// Package storage keeps uploaded receipt files on the local filesystem.
//
// Files are addressed by server-generated keys of the form
// "<user id>/<32 hex chars>". Client-supplied file names never reach the
// filesystem, and every key is validated before it is turned into a path,
// so a key cannot escape the storage root.
package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Errors returned by stores.
var (
	ErrNotFound   = errors.New("stored file not found")
	ErrInvalidKey = errors.New("invalid storage key")
)

// Object describes a stored file.
type Object struct {
	Key    string
	Size   int64
	SHA256 string // lower-case hex
}

// File is an open stored file. It supports seeking so it can be served with
// http.ServeContent (range requests).
type File interface {
	io.ReadSeekCloser
}

// Store saves, opens and deletes receipt files.
type Store interface {
	// Save writes the contents of r under a new key in the user's area and
	// returns the key, the number of bytes written and their SHA-256.
	Save(ctx context.Context, userID int64, r io.Reader) (Object, error)
	// Open returns ErrNotFound when no file has the key.
	Open(ctx context.Context, key string) (File, error)
	// Delete removes the file. Deleting a missing file is not an error.
	Delete(ctx context.Context, key string) error
}

var keyRe = regexp.MustCompile(`^[1-9][0-9]{0,18}/[0-9a-f]{32}$`)

// ValidKey reports whether key has the form produced by NewKey.
func ValidKey(key string) bool { return keyRe.MatchString(key) }

// NewKey returns a fresh random key in userID's area.
func NewKey(userID int64) (string, error) {
	if userID <= 0 {
		return "", fmt.Errorf("storage: invalid user id %d", userID)
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strconv.FormatInt(userID, 10) + "/" + hex.EncodeToString(b), nil
}

// Local stores files in a directory on the local disk.
type Local struct {
	root string
}

// NewLocal creates the root directory if needed and returns a store rooted
// there.
func NewLocal(root string) (*Local, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("storage root: %w", err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("create storage root: %w", err)
	}
	return &Local{root: abs}, nil
}

// Root returns the absolute storage directory.
func (l *Local) Root() string { return l.root }

// path maps a validated key to a path inside the root.
func (l *Local) path(key string) (string, error) {
	if !ValidKey(key) {
		return "", ErrInvalidKey
	}
	p := filepath.Join(l.root, filepath.FromSlash(key))
	// Defence in depth: the regexp already rules out "..", separators other
	// than the single "/", and absolute paths.
	rel, err := filepath.Rel(l.root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", ErrInvalidKey
	}
	return p, nil
}

// Save streams r to a temporary file in the user's directory, then renames
// it into place, so a partially written upload is never visible under a key.
func (l *Local) Save(ctx context.Context, userID int64, r io.Reader) (Object, error) {
	key, err := NewKey(userID)
	if err != nil {
		return Object{}, err
	}
	final, err := l.path(key)
	if err != nil {
		return Object{}, err
	}
	dir := filepath.Dir(final)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return Object{}, fmt.Errorf("create user directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return Object{}, fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), ctxReader{ctx: ctx, r: r})
	if err != nil {
		return Object{}, fmt.Errorf("write file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return Object{}, fmt.Errorf("sync file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Object{}, fmt.Errorf("close file: %w", err)
	}
	if err := os.Rename(tmpName, final); err != nil {
		return Object{}, fmt.Errorf("move file into place: %w", err)
	}
	ok = true
	return Object{Key: key, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// Open opens the file stored under key.
func (l *Local) Open(_ context.Context, key string) (File, error) {
	p, err := l.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("open stored file: %w", err)
	}
	return f, nil
}

// Delete removes the file stored under key.
func (l *Local) Delete(_ context.Context, key string) error {
	p, err := l.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete stored file: %w", err)
	}
	return nil
}

// ctxReader stops a copy when the request is cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
