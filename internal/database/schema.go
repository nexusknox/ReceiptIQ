package database

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"strings"
)

// CheckSchema returns an error if any migration has not been applied, so the
// server never runs new code against an old schema.
func CheckSchema(ctx context.Context, db *sql.DB, migrations fs.FS) error {
	m, err := NewMigrator(db, migrations)
	if err != nil {
		return err
	}
	status, err := m.Status(ctx)
	if err != nil {
		return err
	}
	var pending []string
	for _, s := range status {
		if s.AppliedAt == nil {
			pending = append(pending, fmt.Sprintf("%04d_%s", s.Version, s.Name))
		}
	}
	if len(pending) > 0 {
		return fmt.Errorf("database has pending migrations (%s); run `go run ./cmd/migrate up` first",
			strings.Join(pending, ", "))
	}
	return nil
}
