package db

import (
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrate applies all not-yet-applied migration files in filename order.
// Each file runs in its own transaction; a failure rolls that file back
// and aborts. Re-running is a no-op: applied versions are recorded in
// schema_migrations.
func (d *DB) Migrate() error {
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
  version TEXT PRIMARY KEY,
  applied_at TEXT NOT NULL
)`); err != nil {
		return fmt.Errorf("db: ensure schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("db: read migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	for _, name := range names {
		version := strings.TrimSuffix(name, ".sql")
		applied, err := d.migrationApplied(version)
		if err != nil {
			return err
		}
		if applied {
			continue
		}
		sqlBytes, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("db: read migration %s: %w", name, err)
		}
		if err := d.applyMigration(version, string(sqlBytes)); err != nil {
			return err
		}
		slog.Info("migration applied", slog.String("version", version))
	}

	// Seed the reserved + censored slug lists (idempotent — part of
	// every Migrate call so server, migrate-cmd and tests all see them).
	n, err := d.SeedReservedSlugs()
	if err != nil {
		return fmt.Errorf("db: seed reserved slugs: %w", err)
	}
	slog.Info("reserved slugs seeded", slog.Int("total", n))
	return nil
}

func (d *DB) migrationApplied(version string) (bool, error) {
	var one int
	err := d.QueryRow(`SELECT 1 FROM schema_migrations WHERE version = ?`, version).Scan(&one)
	switch {
	case err == nil:
		return true, nil
	case err == sql.ErrNoRows:
		return false, nil
	default:
		return false, fmt.Errorf("db: check migration %s: %w", version, err)
	}
}

// applyMigration runs one migration file inside a single transaction.
func (d *DB) applyMigration(version, sqlText string) error {
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("db: begin migration %s: %w", version, err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(sqlText); err != nil {
		return fmt.Errorf("db: exec migration %s: %w", version, err)
	}
	if _, err := tx.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
		version, nowUTC()); err != nil {
		return fmt.Errorf("db: record migration %s: %w", version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit migration %s: %w", version, err)
	}
	return nil
}
