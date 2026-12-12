package testutil

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/nexusknox/receiptiq/internal/database"
	"github.com/nexusknox/receiptiq/migrations"
)

// TestDBEnv names the environment variable holding the test database DSN.
const TestDBEnv = "RECEIPTIQ_TEST_DATABASE_URL"

// TestDB connects to the database named by RECEIPTIQ_TEST_DATABASE_URL, wipes
// its public schema and applies all migrations. Tests are skipped when the
// variable is unset. The database name must contain "test" as a guard
// against pointing the suite at real data.
func TestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv(TestDBEnv)
	if dsn == "" {
		t.Skipf("%s not set; skipping database integration test", TestDBEnv)
	}
	ctx := context.Background()
	db, err := database.Open(ctx, database.Options{DSN: dsn, MaxOpenConns: 10, MaxIdleConns: 2})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	var name string
	if err := db.QueryRowContext(ctx, `SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(name, "test") {
		t.Fatalf("refusing to reset database %q: name must contain \"test\"", name)
	}

	if _, err := db.ExecContext(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	m, err := database.NewMigrator(db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}
