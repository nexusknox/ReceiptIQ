package database_test

import (
	"context"
	"testing"

	"github.com/nexusknox/receiptiq/internal/database"
	"github.com/nexusknox/receiptiq/internal/testutil"
	"github.com/nexusknox/receiptiq/migrations"
)

func TestMigrationsRoundTrip(t *testing.T) {
	db := testutil.TestDB(t) // already migrated up
	ctx := context.Background()
	m, err := database.NewMigrator(db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}

	applied, err := m.Up(ctx)
	if err != nil || len(applied) != 0 {
		t.Fatalf("second Up applied %d migrations (%v), want 0", len(applied), err)
	}

	// Roll everything back, then forward again.
	for {
		mig, err := m.Down(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if mig == nil {
			break
		}
	}
	for _, table := range []string{"users", "sessions", "receipts", "receipt_texts"} {
		var exists bool
		db.QueryRowContext(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, table).Scan(&exists)
		if exists {
			t.Errorf("%s table should be dropped after rolling back", table)
		}
	}

	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := m.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range status {
		if s.AppliedAt == nil {
			t.Errorf("migration %d not applied", s.Version)
		}
	}
}

func TestMigrationChecksumMismatch(t *testing.T) {
	db := testutil.TestDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `UPDATE schema_migrations SET checksum = 'tampered' WHERE version = 1`); err != nil {
		t.Fatal(err)
	}
	m, _ := database.NewMigrator(db, migrations.FS)
	if _, err := m.Up(ctx); err == nil {
		t.Error("expected error for modified migration")
	}
}

func TestCheckSchemaReportsPendingMigrations(t *testing.T) {
	db := testutil.TestDB(t)
	ctx := context.Background()
	if err := database.CheckSchema(ctx, db, migrations.FS); err != nil {
		t.Fatalf("fully migrated schema reported pending: %v", err)
	}
	m, _ := database.NewMigrator(db, migrations.FS)
	if _, err := m.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if err := database.CheckSchema(ctx, db, migrations.FS); err == nil {
		t.Error("expected pending migration error")
	}
}
