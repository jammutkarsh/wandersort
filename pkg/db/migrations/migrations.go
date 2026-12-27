package migrations

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jmoiron/sqlx"
)

// sqlNowDefault is the SQL DEFAULT for timestamps: local wall-clock time,
// millisecond precision padded to db.TimeLayout's 9-digit fraction.
const sqlNowDefault = `(strftime('%Y-%m-%dT%H:%M:%f000000','now','localtime'))`

// Migration describes a single schema migration step
type Migration struct {
	Description string
	// Unless, when set, is a query answering whether the schema already has
	// what SQL makes; the version is then recorded without running SQL.
	Unless  string
	SQL     []string
	Version uint
}

// schemas is the ordered list of migrations. Append new migrations at the end;
// never reorder or mutate existing entries
var schemas = []Migration{schema001, schema002, schema003, schema004, schema005, schema006, schema007, schema008, schema009, schema010, schema011}

// ErrNewerSchema means a newer WanderSort wrote this database.
var ErrNewerSchema = errors.New("this library is from a newer version; update to open it")

// Pending reports how many migrations Run would apply, and how many are
// already applied (0 means a fresh database). It fails with ErrNewerSchema
// on a database carrying a version this build does not know.
func Pending(ctx context.Context, db *sqlx.DB) (pending, applied int, err error) {
	todo, done, err := plan(ctx, db)
	return len(todo), done, err
}

// plan reads the applied versions and returns the migrations still to run, in
// version order, and how many are already applied. It writes nothing: a
// database without schema_migrations has applied none.
func plan(ctx context.Context, db *sqlx.DB) ([]Migration, int, error) {
	var tracked bool
	if err := db.GetContext(ctx, &tracked, `SELECT EXISTS (
		SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations')`); err != nil {
		return nil, 0, fmt.Errorf("error checking for schema_migrations: %w", err)
	}
	var versions []uint
	if tracked {
		if err := db.SelectContext(ctx, &versions, `SELECT version FROM schema_migrations`); err != nil {
			return nil, 0, fmt.Errorf("error reading applied migration versions: %w", err)
		}
	}

	ordered := slices.Clone(schemas)
	slices.SortFunc(ordered, func(a, b Migration) int { return int(a.Version) - int(b.Version) })
	known := make(map[uint]bool, len(ordered))
	for i, m := range ordered {
		if i > 0 && m.Version == ordered[i-1].Version {
			return nil, 0, fmt.Errorf("duplicate migration version %d", m.Version)
		}
		known[m.Version] = true
	}
	applied := make(map[uint]bool, len(versions))
	for _, v := range versions {
		if !known[v] {
			return nil, 0, fmt.Errorf("%w (schema version %d)", ErrNewerSchema, v)
		}
		applied[v] = true
	}

	var todo []Migration
	for _, m := range ordered {
		if !applied[m.Version] {
			todo = append(todo, m)
		}
	}
	return todo, len(versions), nil
}

// Run applies any migrations not yet recorded in schema_migrations, in version
// order, each tracked individually. Refuses ErrNewerSchema first.
func Run(ctx context.Context, db *sqlx.DB) (int, error) {
	todo, _, err := plan(ctx, db)
	if err != nil {
		return 0, err
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			run_at  TEXT NOT NULL DEFAULT `+sqlNowDefault+`
		) STRICT`); err != nil {
		return 0, fmt.Errorf("error creating schema_migrations table: %w", err)
	}

	ran := 0
	for _, schema := range todo {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return 0, fmt.Errorf("migration v%d: error beginning transaction: %w", schema.Version, err)
		}

		statements := schema.SQL
		if schema.Unless != "" {
			var present bool
			if err := tx.QueryRowContext(ctx, schema.Unless).Scan(&present); err != nil {
				tx.Rollback()
				return 0, fmt.Errorf("migration v%d (%s): error checking the schema: %w", schema.Version, schema.Description, err)
			}
			if present {
				statements = nil
			}
		}
		for _, stmt := range statements {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				tx.Rollback()
				return 0, fmt.Errorf("migration v%d (%s): error executing SQL: %w", schema.Version, schema.Description, err)
			}
		}

		// run_at takes the column default: the same wall-clock form as every
		// other stored timestamp
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version) VALUES (?)`, schema.Version,
		); err != nil {
			tx.Rollback()
			return 0, fmt.Errorf("migration v%d: error recording version: %w", schema.Version, err)
		}

		if err := tx.Commit(); err != nil {
			return 0, fmt.Errorf("migration v%d: error committing transaction: %w", schema.Version, err)
		}
		ran++
	}

	if _, err := db.ExecContext(ctx, "PRAGMA optimize"); err != nil {
		return 0, fmt.Errorf("error optimizing database: %w", err)
	}

	return ran, nil
}
