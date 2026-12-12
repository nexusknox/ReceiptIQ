package database

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestLoadMigrationsSortsAndPairs(t *testing.T) {
	fsys := fstest.MapFS{
		"0002_second.up.sql":    {Data: []byte("SELECT 2;")},
		"0001_first.up.sql":     {Data: []byte("SELECT 1;")},
		"0001_first.down.sql":   {Data: []byte("SELECT -1;")},
		"README.md":             {Data: []byte("ignored")},
		"0003_not valid.up.sql": {Data: []byte("ignored, bad name")},
	}
	migs, err := LoadMigrations(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) != 2 {
		t.Fatalf("got %d migrations, want 2", len(migs))
	}
	if migs[0].Version != 1 || migs[0].Name != "first" || migs[0].Down != "SELECT -1;" {
		t.Errorf("unexpected first migration: %+v", migs[0])
	}
	if migs[1].Version != 2 || migs[1].Down != "" {
		t.Errorf("unexpected second migration: %+v", migs[1])
	}
	if migs[0].Checksum == "" || migs[0].Checksum == migs[1].Checksum {
		t.Error("checksums should be set and differ")
	}
}

func TestLoadMigrationsRequiresUp(t *testing.T) {
	fsys := fstest.MapFS{"0001_only_down.down.sql": {Data: []byte("SELECT 1;")}}
	_, err := LoadMigrations(fsys)
	if err == nil || !strings.Contains(err.Error(), "missing its .up.sql") {
		t.Fatalf("expected missing up error, got %v", err)
	}
}

func TestLoadMigrationsConflictingNames(t *testing.T) {
	fsys := fstest.MapFS{
		"0001_a.up.sql":   {Data: []byte("SELECT 1;")},
		"0001_b.down.sql": {Data: []byte("SELECT 1;")},
	}
	if _, err := LoadMigrations(fsys); err == nil {
		t.Fatal("expected conflicting names error")
	}
}
