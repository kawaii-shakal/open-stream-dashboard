package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestSettingsPersistAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "settings.db")
	ctx := context.Background()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Get(ctx, db, "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing key error = %v, want sql.ErrNoRows", err)
	}
	if err := Set(ctx, db, "theme", "light"); err != nil {
		t.Fatal(err)
	}
	if err := Set(ctx, db, "theme", "dark"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	value, err := Get(ctx, db, "theme")
	if err != nil || value != "dark" {
		t.Fatalf("reopened value = %q, %v; want dark", value, err)
	}
}

func schemaVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

func TestMigrateAppliesIdempotentlyAndRollsBackOnError(t *testing.T) {
	ctx := context.Background()

	// Fresh DB starts at schema version 1.
	db, err := Open(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := schemaVersion(t, db); got != 1 {
		t.Fatalf("fresh version = %d, want 1", got)
	}

	// Sequential upgrade from v1 to v3.
	v1ToV3 := []Migration{
		baseMigrations[0],
		{Version: 2, SQL: `CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)`},
		{Version: 3, SQL: `INSERT INTO notes (body) VALUES ('hello')`},
	}
	if err := Migrate(ctx, db, v1ToV3); err != nil {
		t.Fatalf("upgrade to v3 failed: %v", err)
	}
	if got := schemaVersion(t, db); got != 3 {
		t.Fatalf("upgraded version = %d, want 3", got)
	}

	// Re-running v1..v3 is idempotent and preserves rows without duplicating inserts.
	if err := Migrate(ctx, db, v1ToV3); err != nil {
		t.Fatalf("re-run v3 failed: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("notes count = %d, err = %v; want 1", count, err)
	}

	// Failed migration rolls back schema version and DDL/DML changes.
	v1ToV4Bad := append(append([]Migration{}, v1ToV3...), Migration{
		Version: 4,
		SQL:     `INSERT INTO notes (body) VALUES ('partial'); INVALID SQL STATEMENT;`,
	})
	if err := Migrate(ctx, db, v1ToV4Bad); err == nil {
		t.Fatal("expected error for invalid v4 SQL")
	}
	if got := schemaVersion(t, db); got != 3 {
		t.Fatalf("version after failed v4 = %d, want 3", got)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("notes count after rollback = %d, err = %v; want 1", count, err)
	}

	// Downgrade is rejected.
	if err := Migrate(ctx, db, v1ToV3[:2]); err == nil {
		t.Fatal("expected error when database version is newer than supported migrations")
	}

	// Invalid migration list is rejected.
	for _, bad := range [][]Migration{
		nil,
		{{Version: 2, SQL: `SELECT 1`}},
		{{Version: 1, SQL: `   `}},
	} {
		if err := Migrate(ctx, db, bad); err == nil {
			t.Errorf("expected validation error for migrations %+v", bad)
		}
	}

	// Legacy v0 database keeps existing rows and bumps user_version to 1 on Open.
	legacyPath := filepath.Join(t.TempDir(), "legacy.db")
	legacyDB, err := sql.Open("sqlite", legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyDB.SetMaxOpenConns(1)
	if _, err := legacyDB.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL); INSERT INTO settings (key, value) VALUES ('fontSize', '24')`); err != nil {
		legacyDB.Close()
		t.Fatal(err)
	}
	if got := schemaVersion(t, legacyDB); got != 0 {
		legacyDB.Close()
		t.Fatalf("legacy initial version = %d, want 0", got)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(legacyPath)
	if err != nil {
		t.Fatalf("open legacy DB failed: %v", err)
	}
	defer reopened.Close()
	if got := schemaVersion(t, reopened); got != 1 {
		t.Fatalf("legacy migrated version = %d, want 1", got)
	}
	if val, err := Get(ctx, reopened, "fontSize"); err != nil || val != "24" {
		t.Fatalf("legacy setting = %q, %v; want 24", val, err)
	}
}
