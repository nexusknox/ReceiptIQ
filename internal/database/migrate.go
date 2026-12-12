package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// migrationLockID is an arbitrary constant used with pg_advisory_lock so that
// two processes never apply migrations at the same time.
const migrationLockID = 727_270_004

var migrationFileRe = regexp.MustCompile(`^(\d+)_([a-z0-9_]+)\.(up|down)\.sql$`)

// Migration is one versioned schema change loaded from SQL files.
type Migration struct {
	Version  int64
	Name     string
	Up       string
	Down     string
	Checksum string
}

// MigrationStatus describes whether a migration has been applied.
type MigrationStatus struct {
	Migration
	AppliedAt *time.Time
}

// Migrator applies SQL migrations stored in an fs.FS. Files are named
// NNNN_description.up.sql and NNNN_description.down.sql.
type Migrator struct {
	db         *sql.DB
	migrations []Migration
}

// NewMigrator parses the migration files found at the root of fsys.
func NewMigrator(db *sql.DB, fsys fs.FS) (*Migrator, error) {
	migrations, err := LoadMigrations(fsys)
	if err != nil {
		return nil, err
	}
	return &Migrator{db: db, migrations: migrations}, nil
}

// LoadMigrations reads and validates migration files, sorted by version.
func LoadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}

	byVersion := map[int64]*Migration{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := migrationFileRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		version, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("migration %s: bad version: %w", e.Name(), err)
		}
		body, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", e.Name(), err)
		}

		mig, ok := byVersion[version]
		if !ok {
			mig = &Migration{Version: version, Name: m[2]}
			byVersion[version] = mig
		} else if mig.Name != m[2] {
			return nil, fmt.Errorf("migration version %d has conflicting names %q and %q", version, mig.Name, m[2])
		}
		if m[3] == "up" {
			mig.Up = string(body)
		} else {
			mig.Down = string(body)
		}
	}

	out := make([]Migration, 0, len(byVersion))
	for _, m := range byVersion {
		if m.Up == "" {
			return nil, fmt.Errorf("migration %d_%s is missing its .up.sql file", m.Version, m.Name)
		}
		sum := sha256.Sum256([]byte(m.Up))
		m.Checksum = hex.EncodeToString(sum[:])
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// Up applies every pending migration in order and returns those applied.
func (m *Migrator) Up(ctx context.Context) ([]Migration, error) {
	var applied []Migration
	err := m.withLock(ctx, func(conn *sql.Conn) error {
		done, err := appliedVersions(ctx, conn)
		if err != nil {
			return err
		}
		for _, mig := range m.migrations {
			if sum, ok := done[mig.Version]; ok {
				if sum != mig.Checksum {
					return fmt.Errorf("migration %d_%s was modified after being applied; add a new migration instead", mig.Version, mig.Name)
				}
				continue
			}
			if err := runInTx(ctx, conn, mig.Up, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx,
					`INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
					mig.Version, mig.Name, mig.Checksum)
				return err
			}); err != nil {
				return fmt.Errorf("apply migration %d_%s: %w", mig.Version, mig.Name, err)
			}
			applied = append(applied, mig)
		}
		return nil
	})
	return applied, err
}

// Down rolls back the most recently applied migration. It returns nil and no
// error when there is nothing to roll back.
func (m *Migrator) Down(ctx context.Context) (*Migration, error) {
	var rolledBack *Migration
	err := m.withLock(ctx, func(conn *sql.Conn) error {
		var version int64
		err := conn.QueryRowContext(ctx, `SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1`).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		mig := m.find(version)
		if mig == nil {
			return fmt.Errorf("applied migration %d has no matching file", version)
		}
		if mig.Down == "" {
			return fmt.Errorf("migration %d_%s has no .down.sql file", mig.Version, mig.Name)
		}
		if err := runInTx(ctx, conn, mig.Down, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version = $1`, mig.Version)
			return err
		}); err != nil {
			return fmt.Errorf("roll back migration %d_%s: %w", mig.Version, mig.Name, err)
		}
		rolledBack = mig
		return nil
	})
	return rolledBack, err
}

// Status lists all known migrations and when each was applied.
func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error) {
	var out []MigrationStatus
	err := m.withLock(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT version, applied_at FROM schema_migrations`)
		if err != nil {
			return err
		}
		defer rows.Close()
		appliedAt := map[int64]time.Time{}
		for rows.Next() {
			var v int64
			var t time.Time
			if err := rows.Scan(&v, &t); err != nil {
				return err
			}
			appliedAt[v] = t
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, mig := range m.migrations {
			s := MigrationStatus{Migration: mig}
			if t, ok := appliedAt[mig.Version]; ok {
				s.AppliedAt = &t
			}
			out = append(out, s)
		}
		return nil
	})
	return out, err
}

func (m *Migrator) find(version int64) *Migration {
	for i := range m.migrations {
		if m.migrations[i].Version == version {
			return &m.migrations[i]
		}
	}
	return nil
}

// withLock runs fn on a single connection holding a session-level advisory
// lock, after making sure the bookkeeping table exists.
func (m *Migrator) withLock(ctx context.Context, fn func(*sql.Conn) error) (err error) {
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, migrationLockID); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		// Use a fresh context so the lock is released even if ctx was cancelled.
		_, unlockErr := conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationLockID)
		if err == nil && unlockErr != nil {
			err = fmt.Errorf("release migration lock: %w", unlockErr)
		}
	}()

	if _, err := conn.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    BIGINT PRIMARY KEY,
			name       TEXT NOT NULL,
			checksum   TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	return fn(conn)
}

func appliedVersions(ctx context.Context, conn *sql.Conn) (map[int64]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var v int64
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, err
		}
		out[v] = sum
	}
	return out, rows.Err()
}

// runInTx executes a migration script and its bookkeeping statement in one
// transaction, so a failed migration leaves no partial changes behind.
func runInTx(ctx context.Context, conn *sql.Conn, script string, record func(*sql.Tx) error) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit

	if _, err := tx.ExecContext(ctx, script); err != nil {
		return err
	}
	if err := record(tx); err != nil {
		return err
	}
	return tx.Commit()
}
